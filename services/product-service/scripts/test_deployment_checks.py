"""Pytest scenarios for the Product deployment render checker."""

from __future__ import annotations

import copy
import json
import os
from collections.abc import Callable
from pathlib import Path
from typing import Any

import deployment_check
import pytest
import yaml

import check_render

KEYS = tuple(deployment_check.OVERLAYS)
QA_GO_URL = "http://qa-product-api.qa-svc.svc.cluster.local:80"
Documents = dict[str, list[dict[str, Any]]]
Mutation = Callable[[Documents], None]


def find(documents: list[dict[str, Any]], kind: str, name: str) -> dict[str, Any]:
    for document in documents:
        if document.get("kind") == kind and document.get("metadata", {}).get("name") == name:
            return document
    raise AssertionError(f"fixture does not contain {kind}/{name}")


def find_prefix(documents: list[dict[str, Any]], kind: str, prefix: str) -> dict[str, Any]:
    matches = [
        document
        for document in documents
        if document.get("kind") == kind
        and document.get("metadata", {}).get("name", "").startswith(prefix)
    ]
    if len(matches) != 1:
        raise AssertionError(f"fixture does not contain exactly one {kind} with prefix {prefix}")
    return matches[0]


def write_documents(root: Path, values: Documents, prefix: str) -> list[str]:
    arguments: list[str] = []
    for key in KEYS:
        path = root / f"{prefix}-{key}.json"
        path.write_text(json.dumps(values[key]), encoding="utf-8")
        arguments.extend((f"--{key}", str(path)))
    return arguments


def active_documents(baseline: Documents) -> Documents:
    return copy.deepcopy(baseline)


def test_render_action_selects_only_the_requested_overlay(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "qa")
    monkeypatch.setattr(deployment_check, "render_text", lambda _kubectl, source: str(source))

    # when
    status = deployment_check.main(["render"])

    # then
    output = capsys.readouterr().out
    assert status == 0
    assert "# Product Go overlay: qa" in output
    assert deployment_check.OVERLAYS["qa-go"] in output
    assert deployment_check.OVERLAYS["local-go"] not in output


@pytest.fixture(scope="module")
def rendered_documents() -> Documents:
    kubectl = os.environ.get("KUBECTL", "kubectl")
    return {
        name: deployment_check.render(kubectl, deployment_check.REPOSITORY_ROOT / source)
        for name, source in deployment_check.OVERLAYS.items()
    }


def bad_selector(values: Documents) -> None:
    service = find(values["local-go"], "Service", "local-dev-product-api")
    service["spec"]["selector"]["app.kubernetes.io/name"] = "other-product-api"


def wrong_port(values: Documents) -> None:
    deployment = find(values["local-go"], "Deployment", "local-dev-product-api")
    deployment["spec"]["template"]["spec"]["containers"][0]["ports"][0]["containerPort"] = 8082


def wrong_business_service_port(values: Documents) -> None:
    service = find(values["local-go"], "Service", "local-dev-product-api")
    service["spec"]["ports"][0]["port"] = 8081


def wrong_management_service_port(values: Documents) -> None:
    service = find(values["qa-go"], "Service", "qa-product-api-management")
    service["spec"]["ports"][0]["port"] = 8080


def missing_secret(values: Documents) -> None:
    deployment = find(values["local-go"], "Deployment", "local-dev-product-api")
    deployment["spec"]["template"]["spec"]["containers"][0]["env"] = []


def external_exposure(values: Documents) -> None:
    service = find(values["local-go"], "Service", "local-dev-product-api")
    service["spec"]["type"] = "LoadBalancer"


def duplicate_qa_ownership(values: Documents) -> None:
    values["qa-aggregate"].extend(copy.deepcopy(values["qa-go"]))


def unreleased_qa_tag(values: Documents) -> None:
    deployment = find(values["qa-go"], "Deployment", "qa-product-api")
    deployment["spec"]["template"]["spec"]["containers"][0]["image"] = (
        "ghcr.io/igor-baiborodine/insurance-hub/product-api:sha-unpublished"
    )


def invalid_qa_tag(values: Documents) -> None:
    deployment = find(values["qa-go"], "Deployment", "qa-product-api")
    deployment["spec"]["template"]["spec"]["containers"][0]["image"] = (
        "ghcr.io/igor-baiborodine/insurance-hub/product-api:latest"
    )


def old_qa_tag(values: Documents) -> None:
    deployment = find(values["qa-go"], "Deployment", "qa-product-api")
    deployment["spec"]["template"]["spec"]["containers"][0]["image"] = (
        "ghcr.io/igor-baiborodine/insurance-hub/product-api:1.10.0"
    )


def mismatched_qa_version_label(values: Documents) -> None:
    deployment = find(values["qa-go"], "Deployment", "qa-product-api")
    deployment["spec"]["template"]["metadata"]["labels"]["app.kubernetes.io/version"] = (
        "git-6c4669c81d3a"
    )


def unversioned_local_tag(values: Documents) -> None:
    deployment = find(values["local-go"], "Deployment", "local-dev-product-api")
    deployment["spec"]["template"]["spec"]["containers"][0]["image"] = (
        "insurance-hub-product-api:git-c977bbcd879d"
    )


def resolved_local_tag(values: Documents) -> None:
    deployment = find(values["local-go"], "Deployment", "local-dev-product-api")
    deployment["spec"]["template"]["spec"]["containers"][0]["image"] = (
        "insurance-hub-product-api:1.0.0-local.1a2b3c4d5e6f"
    )


def resolved_local_version(values: Documents) -> None:
    config = find_prefix(values["local-go"], "ConfigMap", "local-dev-product-config-")
    config["data"]["SERVICE_VERSION"] = "git-1a2b3c4d5e6f"


def widened_selector(values: Documents) -> None:
    deployment = find(values["qa-go"], "Deployment", "qa-product-api")
    deployment["spec"]["selector"]["matchLabels"]["app.kubernetes.io/part-of"] = "insurance-hub"


def template_without_common_labels(values: Documents) -> None:
    deployment = find(values["local-go"], "Deployment", "local-dev-product-api")
    del deployment["spec"]["template"]["metadata"]["labels"]["app.kubernetes.io/part-of"]


def service_without_instance(values: Documents) -> None:
    service = find(values["qa-go"], "Service", "qa-product-api-management")
    del service["metadata"]["labels"]["app.kubernetes.io/instance"]


def gateway_grpc_ingress(values: Documents) -> None:
    policy = find(values["qa-go"], "NetworkPolicy", "qa-product-api")
    policy["spec"]["ingress"][0]["ports"].append({"port": 9090, "protocol": "TCP"})


def qa_always_pull(values: Documents) -> None:
    deployment = find(values["qa-go"], "Deployment", "qa-product-api")
    deployment["spec"]["template"]["spec"]["containers"][0]["imagePullPolicy"] = "Always"


def disabled_qa_telemetry(values: Documents) -> None:
    config = find_prefix(values["qa-go"], "ConfigMap", "qa-product-config-")
    config["data"]["OTEL_ENABLED"] = "false"


def missing_qa_instance(values: Documents) -> None:
    deployment = find(values["qa-go"], "Deployment", "qa-product-api")
    container = deployment["spec"]["template"]["spec"]["containers"][0]
    container["env"] = [
        item for item in container["env"] if item.get("name") != "SERVICE_INSTANCE_ID"
    ]


def broaden_network_ingress(values: Documents) -> None:
    policy = find(values["local-go"], "NetworkPolicy", "local-dev-product-api")
    del policy["spec"]["ingress"][0]["from"][0]["podSelector"]


def broaden_policy_ingress(values: Documents) -> None:
    policy = find(values["qa-go"], "NetworkPolicy", "qa-product-api")
    del policy["spec"]["ingress"][1]["from"][0]["podSelector"]["matchLabels"]["environment"]


def expose_product_http_to_policy(values: Documents) -> None:
    policy = find(values["local-go"], "NetworkPolicy", "local-dev-product-api")
    policy["spec"]["ingress"][1]["ports"].append({"port": 8080, "protocol": "TCP"})


def allow_world_egress(values: Documents) -> None:
    policy = find(values["qa-go"], "NetworkPolicy", "qa-product-api")
    policy["spec"]["egress"].append({"to": [{}]})


def missing_gateway_product_label(values: Documents) -> None:
    deployment = find(values["qa-gateway"], "Deployment", "qa-agent-portal-gateway-legacy")
    del deployment["spec"]["template"]["metadata"]["labels"][
        "insurance-hub.io/product-business-client"
    ]


def qa_gateway_uses_management_port(values: Documents) -> None:
    config = find_prefix(values["qa-gateway"], "ConfigMap", "qa-gateway-product-route-config-")
    config["data"]["application.yml"] = config["data"]["application.yml"].replace(
        ".svc.cluster.local:80",
        ".svc.cluster.local:8081",
    )


def replace_qa_gateway_backend(values: Documents, selected_url: str) -> None:
    for key in ("qa-gateway", "qa-aggregate"):
        config = find_prefix(values[key], "ConfigMap", "qa-gateway-product-route-config-")
        current = config["data"]["application.yml"]
        assert QA_GO_URL in current
        config["data"]["application.yml"] = current.replace(QA_GO_URL, selected_url)


def local_gateway_has_second_url(values: Documents) -> None:
    config = find_prefix(
        values["local-gateway"], "ConfigMap", "local-dev-gateway-product-route-config-"
    )
    config["data"]["application.yml"] += (
        "          - http://local-dev-product-api.local-dev-all.svc.cluster.local:80\n"
    )


def gateway_mount_uses_subpath(values: Documents) -> None:
    deployment = find(values["qa-gateway"], "Deployment", "qa-agent-portal-gateway-legacy")
    deployment["spec"]["template"]["spec"]["containers"][0]["volumeMounts"][0]["subPath"] = (
        "application.yml"
    )


def gateway_references_stale_config(values: Documents) -> None:
    deployment = find(
        values["local-gateway"], "Deployment", "local-dev-agent-portal-gateway-legacy"
    )
    deployment["spec"]["template"]["spec"]["volumes"][0]["configMap"]["name"] = (
        "local-dev-gateway-product-route-config-stale0000"
    )


def qa_aggregate_changes_gateway_route(values: Documents) -> None:
    config = find_prefix(values["qa-aggregate"], "ConfigMap", "qa-gateway-product-route-config-")
    current = config["data"]["application.yml"]
    assert QA_GO_URL in current
    config["data"]["application.yml"] = current.replace(QA_GO_URL, QA_GO_URL + "/changed")


CASES: list[tuple[str, Mutation, str]] = [
    ("bad selector", bad_selector, "selector"),
    ("wrong port", wrong_port, "named container ports"),
    ("wrong business Service port", wrong_business_service_port, "Product contract"),
    ("wrong management Service port", wrong_management_service_port, "Product contract"),
    ("missing Secret reference", missing_secret, "PRODUCT_DATABASE_URL"),
    ("external exposure", external_exposure, "must remain ClusterIP"),
    (
        "duplicate QA Product ownership",
        duplicate_qa_ownership,
        "must not contain Product release objects",
    ),
    ("unreleased QA image tag", unreleased_qa_tag, "qa image reference is invalid"),
    ("invalid QA image tag", invalid_qa_tag, "qa image reference is invalid"),
    ("old QA image tag", old_qa_tag, "qa image reference is invalid"),
    (
        "mismatched QA version label",
        mismatched_qa_version_label,
        "version label",
    ),
    ("unversioned local image tag", unversioned_local_tag, "local-dev image reference is invalid"),
    ("resolved local image tag", resolved_local_tag, "local-dev image reference is invalid"),
    ("resolved local version", resolved_local_version, "local-dev Product ConfigMap"),
    ("selector with common labels", widened_selector, "qa Deployment selector is incorrect"),
    ("template without common labels", template_without_common_labels, "version label"),
    ("Service without instance label", service_without_instance, "Service labels"),
    ("gateway gRPC ingress", gateway_grpc_ingress, "approved peers and ports"),
    ("QA always pulls", qa_always_pull, "qa imagePullPolicy"),
    ("disabled QA telemetry", disabled_qa_telemetry, "qa Product ConfigMap"),
    ("missing QA Pod identity", missing_qa_instance, "PRODUCT_DATABASE_URL"),
    ("namespace-only Product ingress", broaden_network_ingress, "approved peers and ports"),
    ("world Product egress", allow_world_egress, "approved peers and ports"),
    ("unscoped Policy ingress", broaden_policy_ingress, "approved peers and ports"),
    ("Product HTTP exposed to Policy", expose_product_http_to_policy, "approved peers and ports"),
    (
        "missing Product gateway admission label",
        missing_gateway_product_label,
        "Product admission label",
    ),
    ("QA gateway uses management port", qa_gateway_uses_management_port, "current Product URL"),
    ("multiple local-dev gateway URLs", local_gateway_has_second_url, "current Product URL"),
    ("gateway subPath mount", gateway_mount_uses_subpath, "without subPath"),
    (
        "stale gateway ConfigMap mount",
        gateway_references_stale_config,
        "generated Product ConfigMap",
    ),
    (
        "QA aggregate changes gateway route",
        qa_aggregate_changes_gateway_route,
        "QA aggregate changed gateway object",
    ),
]


@pytest.mark.integration
def test_canonical_qa_source_tag_is_accepted(
    rendered_documents: Documents,
    tmp_path: Path,
) -> None:
    # given
    values = active_documents(rendered_documents)
    deployment = find(values["qa-go"], "Deployment", "qa-product-api")
    deployment["spec"]["template"]["spec"]["containers"][0]["image"] = (
        "ghcr.io/igor-baiborodine/insurance-hub/product-api:git-6c4669c81d3a"
    )

    # when
    status = check_render.main(write_documents(tmp_path, values, "canonical"))

    # then
    assert status == 0


@pytest.mark.integration
def test_unexpected_gateway_backend_is_rejected(
    rendered_documents: Documents,
    tmp_path: Path,
    capsys: pytest.CaptureFixture[str],
) -> None:
    # given
    values = active_documents(rendered_documents)
    replace_qa_gateway_backend(values, "http://qa-other-product-api.qa-svc.svc.cluster.local:80")

    # when
    status = check_render.main(write_documents(tmp_path, values, "unexpected-backend"))

    # then
    assert status == 1
    assert "current Product URL" in capsys.readouterr().err


@pytest.mark.integration
def test_go_gateway_route_is_accepted(
    rendered_documents: Documents,
    tmp_path: Path,
) -> None:
    # given
    values = active_documents(rendered_documents)
    # when
    status = check_render.main(write_documents(tmp_path, values, "go-route"))

    # then
    assert status == 0


@pytest.mark.integration
@pytest.mark.parametrize(
    ("description", "mutation", "expected_error"),
    CASES,
    ids=[case[0] for case in CASES],
)
def test_contract_defect_is_rejected(
    rendered_documents: Documents,
    tmp_path: Path,
    capsys: pytest.CaptureFixture[str],
    description: str,
    mutation: Mutation,
    expected_error: str,
) -> None:
    # given
    values = active_documents(rendered_documents)
    mutation(values)

    # when
    status = check_render.main(write_documents(tmp_path, values, description.replace(" ", "-")))

    # then
    assert status == 1
    assert expected_error in capsys.readouterr().err


@pytest.mark.parametrize(
    ("document", "expected_error"),
    [
        (
            {"apiVersion": "v1", "kind": "Service", "metadata": None},
            "metadata must be an object",
        ),
        (
            {"apiVersion": "v1", "kind": "Service", "metadata": {}},
            "spec must be an object",
        ),
        (
            {
                "apiVersion": "apps/v1",
                "kind": "Deployment",
                "metadata": {},
                "spec": {"template": []},
            },
            "spec.template must be an object",
        ),
        (
            {
                "apiVersion": "apps/v1",
                "kind": "Deployment",
                "metadata": {},
                "spec": {"template": {"metadata": {}, "spec": {"containers": None}}},
            },
            "spec.template.spec.containers must be an array",
        ),
        (
            {
                "apiVersion": "v1",
                "kind": "Service",
                "metadata": {},
                "spec": {"ports": [None]},
            },
            "spec.ports has a non-object item",
        ),
        (
            {"apiVersion": "v1", "kind": "ConfigMap", "metadata": {}, "data": []},
            "data must be an object",
        ),
    ],
    ids=(
        "null-metadata",
        "missing-spec",
        "list-template",
        "null-containers",
        "malformed-port",
        "list-data",
    ),
)
def test_malformed_nested_render_is_reported_through_cli(
    tmp_path: Path,
    capsys: pytest.CaptureFixture[str],
    document: dict[str, Any],
    expected_error: str,
) -> None:
    # given
    values: Documents = {key: [] for key in KEYS}
    values["local-go"] = [document]

    # when
    status = check_render.main(write_documents(tmp_path, values, "malformed"))

    # then
    diagnostic = capsys.readouterr().err
    assert status == 1
    assert expected_error in diagnostic
    assert "Traceback" not in diagnostic


PROMOTED = "c" * 40
IMAGE_SOURCE = "a" * 40


def release_bundle(root: Path, version: str, image_source: str | None = IMAGE_SOURCE) -> Path:
    annotations = {"insurance-hub.io/source-revision": PROMOTED}
    if image_source is not None:
        annotations["insurance-hub.io/image-source-revision"] = image_source
    api = {
        "kind": "Kustomization",
        "metadata": {"name": "qa-product-api", "annotations": annotations},
        "spec": {"postBuild": {"substitute": {"PRODUCT_SERVICE_VERSION": version}}},
    }
    path = root / "release.yaml"
    path.write_text(yaml.safe_dump_all([api]), encoding="utf-8")
    return path


def qa_workload() -> list[dict[str, Any]]:
    labels = {"app.kubernetes.io/version": "${PRODUCT_SERVICE_VERSION}"}
    return [
        {
            "apiVersion": "apps/v1",
            "kind": "Deployment",
            "metadata": {"name": "qa-product-api", "namespace": "qa-svc", "labels": labels},
            "spec": {"template": {"metadata": {"labels": labels}}},
        },
        {
            "apiVersion": "v1",
            "kind": "ConfigMap",
            "metadata": {"name": "qa-product-config-1a2b3c4d5e", "namespace": "qa-svc"},
            "data": {"SERVICE_VERSION": "${PRODUCT_SERVICE_VERSION}"},
        },
    ]


def test_promoted_release_keeps_the_image_source_as_runtime_version(tmp_path: Path) -> None:
    # when / then
    deployment_check.validate_release_identity(
        release_bundle(tmp_path, "git-aaaaaaaaaaaa"), qa_workload()
    )


@pytest.mark.parametrize(
    ("version", "image_source", "reason"),
    [
        ("git-cccccccccccc", IMAGE_SOURCE, "substitution is incorrect"),
        ("git-cccccccccccc", None, "image source revision is not canonical"),
    ],
    ids=["promoted-commit-version", "missing-image-source"],
)
def test_runtime_version_other_than_the_image_source_is_rejected(
    tmp_path: Path, version: str, image_source: str | None, reason: str
) -> None:
    # when / then
    with pytest.raises(deployment_check.DeploymentCheckError, match=reason):
        deployment_check.validate_release_identity(
            release_bundle(tmp_path, version, image_source), qa_workload()
        )
