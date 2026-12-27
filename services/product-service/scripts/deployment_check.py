#!/usr/bin/env python3
"""Render and validate Product deployment overlays without cluster contact."""

from __future__ import annotations

import json
import os
import re
import sys
import tempfile
from collections.abc import Sequence
from pathlib import Path

import yaml

import check_render

REPOSITORY_ROOT = Path(__file__).resolve().parents[3]
if str(REPOSITORY_ROOT) not in sys.path:
    sys.path.insert(0, str(REPOSITORY_ROOT))

from scripts.go.service import release  # noqa: E402
from scripts.go.service.configuration import service_record, target_record  # noqa: E402
from scripts.python.process_runner import CommandError, run_command  # noqa: E402

OVERLAYS = {
    "local-go": "k8s/overlays/local-dev/svc/product",
    "qa-go": "k8s/overlays/qa/svc/product",
    "qa-aggregate": "k8s/overlays/qa/svc",
    "local-gateway": "k8s/overlays/local-dev/svc/agent-portal-gateway/legacy",
    "qa-gateway": "k8s/overlays/qa/svc/agent-portal-gateway/legacy",
}
INIT_SELECTOR = {
    "app.kubernetes.io/name": "product-init",
    "app.kubernetes.io/component": "administration",
}
QA_FLUX_ROOT = REPOSITORY_ROOT / "k8s/flux/qa/kustomization.yaml"
QA_RELEASE_BUNDLE = "./releases/product/release.yaml"
SOURCE_REVISION = re.compile(r"[0-9a-f]{40}")


class DeploymentCheckError(RuntimeError):
    """The offline Product deployment gate could not be completed."""


def render_text(kubectl: str, source: Path) -> str:
    try:
        return run_command(
            [kubectl, "kustomize", str(source)],
            cwd=REPOSITORY_ROOT,
            env=os.environ,
            timeout_seconds=60,
            teardown_seconds=5,
            activity=f"render {source.relative_to(REPOSITORY_ROOT)}",
        ).stdout
    except (CommandError, OSError) as error:
        raise DeploymentCheckError(f"could not render {source.name}: {error}") from error


def render(kubectl: str, source: Path) -> list[dict[str, object]]:
    try:
        documents = [item for item in yaml.safe_load_all(render_text(kubectl, source)) if item]
    except yaml.YAMLError as error:
        raise DeploymentCheckError(f"could not parse rendered overlay {source.name}") from error
    if not documents or not all(isinstance(item, dict) for item in documents):
        raise DeploymentCheckError(f"rendered resources are missing or malformed: {source}")
    return documents


def render_selected(kubectl: str, environment: str) -> None:
    selections = {
        "local-dev": REPOSITORY_ROOT / OVERLAYS["local-go"],
        "qa": REPOSITORY_ROOT / OVERLAYS["qa-go"],
    }
    if environment:
        if environment not in selections:
            raise DeploymentCheckError("DEPLOY_ENV must be empty, local-dev, or qa")
        requested = ((environment, selections[environment]),)
    else:
        requested = tuple(selections.items())
    for index, (name, source) in enumerate(requested):
        if index:
            print("---")
        print(f"# Product Go overlay: {name}")
        print(render_text(kubectl, source).rstrip())


def expected_init_policy(data_namespace: str, cluster: str) -> dict[str, object]:
    """The Job admits no ingress and reaches only DNS and its own PostgreSQL cluster."""
    return {
        "podSelector": {"matchLabels": INIT_SELECTOR},
        "policyTypes": ["Ingress", "Egress"],
        "ingress": [],
        "egress": [
            {
                "to": [
                    {
                        "namespaceSelector": {
                            "matchLabels": {"kubernetes.io/metadata.name": "kube-system"}
                        },
                        "podSelector": {"matchLabels": {"k8s-app": "kube-dns"}},
                    }
                ],
                "ports": [{"port": 53, "protocol": "UDP"}, {"port": 53, "protocol": "TCP"}],
            },
            {
                "to": [
                    {
                        "namespaceSelector": {
                            "matchLabels": {"kubernetes.io/metadata.name": data_namespace}
                        },
                        "podSelector": {"matchLabels": {"cnpg.io/cluster": cluster}},
                    }
                ],
                "ports": [{"port": 5432, "protocol": "TCP"}],
            },
        ],
    }


def validate_administration(environment: str, text: str) -> None:
    """Require the initialization Job's egress policy to allow only DNS and the Product cluster."""
    record = service_record(REPOSITORY_ROOT, "product")
    target = target_record(REPOSITORY_ROOT, record, environment)
    try:
        _job, network = release.administration_documents(text, record, target)
    except release.ReleaseSelectionError as error:
        raise DeploymentCheckError(f"{environment} administration: {error}") from error
    cluster = target["resourceAdministration"]["postgresCluster"]
    if network is None or {"ingress": [], "egress": [], **network["spec"]} != (
        expected_init_policy(target["dataNamespace"], cluster)
    ):
        raise DeploymentCheckError(
            f"{environment} initialization egress must allow only DNS and the Product "
            "PostgreSQL cluster"
        )


def validate_release_identity(bundle: Path, qa_documents: list[dict[str, object]]) -> None:
    documents = [item for item in yaml.safe_load_all(bundle.read_text()) if item is not None]
    api = [
        item
        for item in documents
        if item.get("kind") == "Kustomization"
        and item.get("metadata", {}).get("name") == "qa-product-api"
    ]
    if len(api) != 1:
        raise DeploymentCheckError("active QA Product release must contain one API owner")
    # The runtime version identifies the image, whichever commit the bundle promotes.
    image_source = (
        api[0]
        .get("metadata", {})
        .get("annotations", {})
        .get("insurance-hub.io/image-source-revision", "")
    )
    if not SOURCE_REVISION.fullmatch(image_source) or set(image_source[:12]) == {"0"}:
        raise DeploymentCheckError("active QA Product image source revision is not canonical")
    version = f"git-{image_source[:12]}"
    substitutions = api[0].get("spec", {}).get("postBuild", {}).get("substitute", {})
    if substitutions != {"PRODUCT_SERVICE_VERSION": version}:
        raise DeploymentCheckError("active QA Product runtime version substitution is incorrect")

    rendered = json.dumps(qa_documents, sort_keys=True)
    if "${PRODUCT_SERVICE_VERSION}" not in rendered:
        raise DeploymentCheckError("QA Product overlay is missing its runtime version variable")
    substituted = rendered.replace("${PRODUCT_SERVICE_VERSION}", version)
    if "${" in substituted:
        raise DeploymentCheckError("QA Product release contains an unresolved variable")
    final = json.loads(substituted)
    deployment = check_render.one(final, "Deployment", "qa-product-api")
    config = check_render.one(final, "ConfigMap", re.compile(r"qa-product-config-[a-z0-9]{10}"))
    if (
        config.get("data", {}).get("SERVICE_VERSION") != version
        or deployment.get("metadata", {}).get("labels", {}).get("app.kubernetes.io/version")
        != version
        or deployment.get("spec", {})
        .get("template", {})
        .get("metadata", {})
        .get("labels", {})
        .get("app.kubernetes.io/version")
        != version
    ):
        raise DeploymentCheckError("QA Product runtime version surfaces do not agree")


def main(argv: Sequence[str] | None = None) -> int:
    kubectl = os.environ.get("KUBECTL", "kubectl")
    arguments = list(argv if argv is not None else sys.argv[1:])
    action = arguments[0] if arguments else "check"
    try:
        if len(arguments) > 1 or action not in {"check", "render"}:
            raise DeploymentCheckError("expected action check or render")
        if action == "render":
            render_selected(kubectl, os.environ.get("DEPLOY_ENV", ""))
            return 0
        with tempfile.TemporaryDirectory(prefix="product-deploy-check-") as directory:
            temporary = Path(directory)
            paths: dict[str, Path] = {}
            rendered: dict[str, list[dict[str, object]]] = {}
            for name, relative in OVERLAYS.items():
                path = temporary / f"{name}.json"
                rendered[name] = render(kubectl, REPOSITORY_ROOT / relative)
                path.write_text(json.dumps(rendered[name]), encoding="utf-8")
                paths[name] = path
            arguments = [
                "--local-go",
                str(paths["local-go"]),
                "--qa-go",
                str(paths["qa-go"]),
                "--qa-aggregate",
                str(paths["qa-aggregate"]),
                "--local-gateway",
                str(paths["local-gateway"]),
                "--qa-gateway",
                str(paths["qa-gateway"]),
            ]
            flux_root = yaml.safe_load(QA_FLUX_ROOT.read_text(encoding="utf-8"))
            resources = flux_root.get("resources", []) if isinstance(flux_root, dict) else []
            if QA_RELEASE_BUNDLE not in resources:
                raise DeploymentCheckError("QA Product release bundle is not active")
            bundle = QA_FLUX_ROOT.parent / QA_RELEASE_BUNDLE
            if not bundle.is_file():
                raise DeploymentCheckError("active QA Product release bundle is missing")
            validate_release_identity(bundle, rendered["qa-go"])
            for environment in ("local-dev", "qa"):
                record = service_record(REPOSITORY_ROOT, "product")
                overlay = target_record(REPOSITORY_ROOT, record, environment)["initialization"]
                validate_administration(
                    environment, render_text(kubectl, REPOSITORY_ROOT / overlay["overlay"])
                )
            if check_render.main(arguments) != 0:
                return 1
    except (DeploymentCheckError, OSError, TypeError, ValueError) as error:
        print(f"product-deploy-check: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
