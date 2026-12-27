"""Document deployment guard tests; unit cases never contact a cluster."""

from __future__ import annotations

import json
import os
import re
import signal
from copy import deepcopy
from types import SimpleNamespace
from unittest.mock import Mock, patch

import document_deployment_checks as checks
import pytest
import yaml
from scripts.go.service import deployment as lifecycle

import deployment


def target_environment(name: str = "local-dev") -> dict[str, str]:
    if name == "local-dev":
        return {
            "DEPLOY_ENV": name,
            "DEPLOY_CONTEXT": "kind-local-dev-insurance-hub",
            "DEPLOY_SVC_NS": "local-dev-all",
            "DEPLOY_DATA_NS": "local-dev-all",
        }
    return {
        "DEPLOY_ENV": name,
        "DEPLOY_CONTEXT": "qa-insurance-hub",
        "DEPLOY_SVC_NS": "qa-svc",
        "DEPLOY_DATA_NS": "qa-data",
    }


def test_target_rejects_wrong_coordinates_before_cluster_access() -> None:
    for name, value in (("DEPLOY_ENV", "unknown"), ("DEPLOY_CONTEXT", "qa-insurance-hub")):
        # given
        environment = target_environment()
        environment[name] = value

        # when / then
        with patch.dict(os.environ, environment, clear=True), patch.object(checks, "run") as run:
            with pytest.raises(checks.DeploymentError):
                checks.Target()
            run.assert_not_called()


def test_qa_mutation_is_rejected_before_coordinates() -> None:
    # given
    with patch.dict(os.environ, target_environment("qa"), clear=True):
        fake = Mock()
        fake.configuration = {"mode": "flux"}

        # when / then
        with patch.object(checks, "Target", return_value=fake):
            for operation in ("image-load", "deploy", "stop"):
                with pytest.raises(lifecycle.DeploymentError, match="forbidden"):
                    lifecycle.execute(checks, [operation])
        fake.coordinates.assert_not_called()


def test_unknown_operation_fails_before_target_selection() -> None:
    # when / then
    with patch.object(checks, "Target") as target:
        with pytest.raises(lifecycle.DeploymentError, match="unsupported operation"):
            lifecycle.execute(checks, ["initialize"])
        target.assert_not_called()


MIGRATED_STATE = {
    "environment": "local-dev",
    "jsreport": {"template": True},
    "kafka": {"caSecret": True},
    "minio": {"reader": {"bucket": True}, "writer": {"bucket": True}},
    "postgres": {
        "history": True,
        "historyState": "version=2",
        "memberships": [],
        "roles": ["go_document_migrator", "go_document_reader", "go_document_writer"],
        "statementTimeouts": {"go_document_reader": "3s", "go_document_writer": "3s"},
        "table": True,
    },
}


@pytest.mark.parametrize(
    "change",
    [
        {},
        {"postgres": {**MIGRATED_STATE["postgres"], "historyState": "version=1"}},
        {"postgres": {**MIGRATED_STATE["postgres"], "historyState": "invalid"}},
        {"environment": "qa"},
        {"unexpected": True},
    ],
    ids=["migrated", "unmigrated", "invalid-history", "foreign-environment", "unexpected-state"],
)
def test_initialization_completes_only_on_the_migrated_enrolled_target(change: dict) -> None:
    # given the read-only resource actions after the Job
    actions: list[str] = []

    def resource_action(_target, action: str) -> str:
        actions.append(action)
        return json.dumps({**MIGRATED_STATE, **change}) if action == "inspect" else "verified"

    target = SimpleNamespace(environment="local-dev")

    # when / then
    with patch.object(checks, "resource_action", resource_action):
        if change:
            with pytest.raises(checks.DeploymentError):
                checks.initialization_complete(target)
        else:
            checks.initialization_complete(target)
    assert actions == ["verify", "inspect"]


def test_secret_is_rejected_before_image_inspection() -> None:
    # given
    target = SimpleNamespace(configuration={"mode": "direct"})

    # when / then
    with (
        patch.dict(os.environ, {"DEPLOY_SECRET": "invented"}, clear=True),
        patch.object(checks, "run") as run,
        pytest.raises(checks.DeploymentError, match="no deployment Secret"),
    ):
        checks.secret_and_image(target, "insurance-hub-document-api:1.0.0-local." + "a" * 12)
    run.assert_not_called()


def test_local_image_requires_exact_source_identity() -> None:
    # given
    image = "insurance-hub-document-api:1.0.0-local." + "a" * 12
    target = SimpleNamespace(configuration={"mode": "direct"})
    inspected = json.dumps(
        [{"Config": {"Labels": {"org.opencontainers.image.revision": "b" * 40}}}]
    )

    # when / then
    with (
        patch.dict(os.environ, {}, clear=True),
        patch.object(checks, "run", return_value=inspected),
        pytest.raises(checks.DeploymentError, match="source revision"),
    ):
        checks.secret_and_image(target, image)


def test_runbook_requires_the_source_derived_local_image() -> None:
    # given
    runbook = (checks.ROOT / "services/document-service/deployment-runbook.md").read_text()

    # when
    exported = re.findall(r"^export DEPLOY_IMAGE_REF=.*$", runbook, re.MULTILINE)
    required = re.findall(r'^: "\$\{DEPLOY_IMAGE_REF:\?', runbook, re.MULTILINE)

    # then local-dev requires the source-derived image, and QA exports only the image composed
    # from its release bundle values, so no fixed image is exported.
    assert exported == [
        "export DEPLOY_IMAGE_REF="
        '"ghcr.io/igor-baiborodine/insurance-hub/document-api:$RELEASE_VERSION@$DEPLOY_IMAGE_DIGEST"'
    ]
    assert len(required) == 1


@pytest.mark.parametrize(
    "image",
    [
        "insurance-hub-document-api:1.0.0-local.aaaaaaaaaaaa",
        "ghcr.io/igor-baiborodine/insurance-hub/document-api:1.2.3@sha256:" + "a" * 64,
    ],
)
def test_image_shape_is_bound_to_target_ownership(image: str) -> None:
    # given
    local = image.startswith("insurance-hub-")
    target = SimpleNamespace(configuration={"mode": "direct" if local else "flux"})
    inspected = json.dumps(
        [{"Config": {"Labels": {"org.opencontainers.image.revision": "a" * 40}}}]
    )

    # when / then
    with (
        patch.dict(os.environ, {}, clear=True),
        patch.object(checks, "run", return_value=inspected),
    ):
        checks.secret_and_image(target, image)


def test_render_rejects_admin_credentials_incomplete_inventory_and_placeholder_version() -> None:
    # when / then
    with pytest.raises(checks.DeploymentError, match="forbidden"):
        checks.validate_render("local-dev", "kind: Secret\nmetadata:\n  name: migrator-creds\n")
    with pytest.raises(checks.DeploymentError, match="resource kinds"):
        checks.validate_render(
            "local-dev",
            "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: local-dev-document-config\n",
        )
    rendered = checks.render("qa")
    with pytest.raises(checks.DeploymentError, match="runtime version"):
        checks.validate_render("qa", rendered.replace(checks.RELEASE_VERSION, "git-000000000000"))


def test_render_rejects_weakened_target_security() -> None:
    # given
    rendered = checks.render("local-dev")
    weakened = rendered.replace(
        "automountServiceAccountToken: false", "automountServiceAccountToken: true"
    )

    # when / then
    with pytest.raises(checks.DeploymentError, match="Pod security"):
        checks.validate_render("local-dev", weakened)


@pytest.mark.parametrize(
    "mutation",
    [
        lambda rendered: rendered.replace(
            'EVENT_WORKERS_ENABLED: "true"', 'EVENT_WORKERS_ENABLED: "false"'
        ),
        lambda rendered: rendered.replace(
            "KAFKA_GROUP: document-service", "KAFKA_GROUP: documents-service"
        ),
        lambda rendered: rendered.replace(
            "name: qa-document-postgres-writer-creds",
            "name: qa-document-postgres-reader-creds",
        ),
        lambda rendered: rendered.replace(
            "http://qa-jsreport.qa-svc.svc.cluster.local:5488",
            "http://foreign-jsreport.qa-svc.svc.cluster.local:5488",
        ),
        lambda rendered: rendered.replace(
            'insurance-hub.io/document-business-client: "true"',
            'insurance-hub.io/document-qualification-client: "true"',
        ),
    ],
)
def test_qa_render_rejects_wrong_transfer_authority(mutation) -> None:
    # QA final state requires the same single worker and writer authority as local-dev.
    rendered = checks.render("qa")

    with pytest.raises(checks.DeploymentError):
        checks.validate_render("qa", mutation(rendered))


@pytest.mark.parametrize(
    "mutation",
    [
        lambda rendered: rendered.replace(
            'EVENT_WORKERS_ENABLED: "true"', 'EVENT_WORKERS_ENABLED: "false"'
        ),
        lambda rendered: rendered.replace(
            "KAFKA_GROUP: document-service", "KAFKA_GROUP: documents-service"
        ),
        lambda rendered: rendered.replace(
            "name: local-dev-document-postgres-writer-creds",
            "name: local-dev-document-postgres-reader-creds",
        ),
        lambda rendered: rendered.replace(
            "http://local-dev-jsreport.local-dev-all.svc.cluster.local:5488",
            "http://foreign-jsreport.local-dev-all.svc.cluster.local:5488",
        ),
        lambda rendered: rendered.replace(
            'insurance-hub.io/document-business-client: "true"',
            'insurance-hub.io/document-qualification-client: "true"',
        ),
    ],
)
def test_local_render_rejects_wrong_transfer_authority(mutation) -> None:
    # given
    rendered = checks.render("local-dev")

    # when / then
    with pytest.raises(checks.DeploymentError):
        checks.validate_render("local-dev", mutation(rendered))


def test_qa_render_accepts_the_committed_variable_and_pinned_release_forms() -> None:
    # given the committed overlay and the two forms a pinned release renders
    committed = checks.render("qa")
    image = f"{checks.QA_REGISTRY}:{checks.RELEASE_VERSION}"
    substituted = committed.replace(checks.RELEASE_VERSION, "git-a6ce9eea4fc1")
    pinned = substituted.replace(
        f"{checks.QA_REGISTRY}:git-a6ce9eea4fc1", f"{checks.QA_REGISTRY}:1.5.7@sha256:{'e' * 64}"
    )
    invalid_release = substituted.replace(
        f"{checks.QA_REGISTRY}:git-a6ce9eea4fc1", f"{checks.QA_REGISTRY}:2.0.0@sha256:{'e' * 64}"
    )
    tag_only = substituted.replace(
        f"{checks.QA_REGISTRY}:git-a6ce9eea4fc1", f"{checks.QA_REGISTRY}:1.5.7"
    )
    other_version = substituted.replace(
        f"{checks.QA_REGISTRY}:git-a6ce9eea4fc1", f"{checks.QA_REGISTRY}:git-aaaaaaaaaaaa"
    )
    variable_with_release_image = committed.replace(image, f"{checks.QA_REGISTRY}:1.5.7")

    # when / then
    assert image in committed
    for release in (committed, substituted, pinned):
        checks.validate_render("qa", release)
    for release in (invalid_release, tag_only, other_version, variable_with_release_image):
        with pytest.raises(checks.DeploymentError, match="image identity"):
            checks.validate_render("qa", release)


QA_OWNERSHIP_FILES = (
    "k8s/overlays/qa/svc/kustomization.yaml",
    "k8s/flux/qa/kustomization.yaml",
    "k8s/flux/qa/releases/document/release.yaml",
)


def copy_ownership_files(tmp_path, monkeypatch) -> None:
    for relative in QA_OWNERSHIP_FILES:
        target = tmp_path / relative
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text((checks.ROOT / relative).read_text())
    monkeypatch.setattr(checks, "ROOT", tmp_path)


def test_qa_release_ownership_accepts_the_current_repository_state(tmp_path, monkeypatch) -> None:
    # given
    copy_ownership_files(tmp_path, monkeypatch)

    # when / then
    checks.qa_release_ownership()


@pytest.mark.parametrize("resource", ["./document", "./document/nested"], ids=["go", "nested"])
def test_qa_release_ownership_rejects_shared_activation(tmp_path, monkeypatch, resource) -> None:
    # given
    copy_ownership_files(tmp_path, monkeypatch)
    path = tmp_path / "k8s/overlays/qa/svc/kustomization.yaml"
    shared = yaml.safe_load(path.read_text())
    shared["resources"].append(resource)
    path.write_text(yaml.safe_dump(shared))

    # when / then
    with pytest.raises(checks.DeploymentError, match="must not activate Document"):
        checks.qa_release_ownership()


def test_qa_release_ownership_rejects_the_java_overlay(tmp_path, monkeypatch) -> None:
    # given
    copy_ownership_files(tmp_path, monkeypatch)
    path = tmp_path / "k8s/overlays/qa/svc/kustomization.yaml"
    shared = yaml.safe_load(path.read_text())
    shared["resources"].append("./document/legacy")
    path.write_text(yaml.safe_dump(shared))

    # when / then
    with pytest.raises(checks.DeploymentError, match="Java Document must not be active"):
        checks.qa_release_ownership()


@pytest.mark.parametrize("count", [0, 2], ids=["missing", "duplicate"])
def test_qa_release_ownership_requires_the_bundle_once(tmp_path, monkeypatch, count) -> None:
    # given
    copy_ownership_files(tmp_path, monkeypatch)
    path = tmp_path / "k8s/flux/qa/kustomization.yaml"
    root = yaml.safe_load(path.read_text())
    root["resources"] = [item for item in root["resources"] if "document" not in item] + [
        "./releases/document/release.yaml"
    ] * count
    path.write_text(yaml.safe_dump(root))

    # when / then
    with pytest.raises(checks.DeploymentError, match="included exactly once"):
        checks.qa_release_ownership()


def test_qa_release_ownership_rejects_an_api_owner_waiting_for_an_absent_initialization(
    tmp_path, monkeypatch
) -> None:
    # given a bundle whose API owner waits for an initialization owner the bundle does not hold
    copy_ownership_files(tmp_path, monkeypatch)
    path = tmp_path / "k8s/flux/qa/releases/document/release.yaml"
    documents = list(yaml.safe_load_all(path.read_text()))
    documents[-1]["spec"]["dependsOn"] = [{"name": "qa-document-init"}]
    path.write_text(yaml.safe_dump_all(documents))

    # when / then
    with pytest.raises(checks.DeploymentError, match="own release initialization"):
        checks.qa_release_ownership()


def pre_initialization_bundle(documents: list[dict]) -> list[dict]:
    """Return a synthetic one-source bundle whose API owner has no initialization prerequisite."""
    [api] = [item for item in documents if item["metadata"]["name"] == "qa-document-api"]
    [source] = [
        item
        for item in documents
        if item.get("kind") == "GitRepository"
        and item["metadata"]["name"] == api["spec"]["sourceRef"]["name"]
    ]
    api = deepcopy(api)
    api["spec"].pop("dependsOn", None)
    return [deepcopy(source), api]


def api_without_dependency(documents: list[dict]) -> list[dict]:
    for item in documents:
        if item["metadata"]["name"] == "qa-document-api":
            item["spec"].pop("dependsOn", None)
    return documents


@pytest.mark.parametrize(
    "defect",
    [pre_initialization_bundle, api_without_dependency],
    ids=["pre-initialization-bundle", "initialized-api-without-dependency"],
)
def test_qa_release_ownership_rejects_an_api_owner_without_a_prerequisite(
    tmp_path, monkeypatch, defect
) -> None:
    # given a bundle whose API owner does not wait for any initialization
    copy_ownership_files(tmp_path, monkeypatch)
    path = tmp_path / "k8s/flux/qa/releases/document/release.yaml"
    path.write_text(yaml.safe_dump_all(defect(list(yaml.safe_load_all(path.read_text())))))

    # when / then the API owner must wait for its own release initialization
    with pytest.raises(checks.DeploymentError, match="own release initialization"):
        checks.qa_release_ownership()


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
def test_administration_render_migrates_under_its_egress_policy(environment: str) -> None:
    # given
    text = checks.render_administration(environment)

    # when
    job = checks.validate_administration(environment, text)

    # then the Job runs only the migrator, and its policy allows only DNS and Document PostgreSQL
    [migrate] = job["spec"]["template"]["spec"]["containers"]
    assert migrate["command"] == ["/document-migrate"]
    network = next(item for item in yaml.safe_load_all(text) if item.get("kind") == "NetworkPolicy")
    peers = [rule["to"][0]["podSelector"]["matchLabels"] for rule in network["spec"]["egress"]]
    assert peers == [
        {"k8s-app": "kube-dns"},
        {"cnpg.io/cluster": f"{environment}-postgres-document"},
    ]


def foreign_target(documents: list[dict]) -> None:
    documents[0]["spec"]["template"]["spec"]["volumes"][0]["secret"]["secretName"] = (
        "local-dev-product-postgres-admin-target"
    )


def foreign_database(documents: list[dict]) -> None:
    documents[1]["spec"]["egress"][1]["to"][0]["podSelector"]["matchLabels"] = {
        "cnpg.io/cluster": "local-dev-postgres-product"
    }


def broad_egress(documents: list[dict]) -> None:
    documents[1]["spec"]["egress"].append({"to": [{"namespaceSelector": {}}]})


def unconfigured_image(documents: list[dict]) -> None:
    documents[0]["spec"]["template"]["spec"]["containers"][0]["image"] = (
        "insurance-hub-document-api:unconfigured"
    )


def missing_policy(documents: list[dict]) -> None:
    documents.pop()


@pytest.mark.parametrize(
    ("defect", "message"),
    [
        (foreign_target, "Secret binding"),
        (foreign_database, "only DNS and the Document PostgreSQL cluster"),
        (broad_egress, "only DNS and the Document PostgreSQL cluster"),
        (unconfigured_image, "unconfigured"),
        (missing_policy, "only DNS and the Document PostgreSQL cluster"),
    ],
    ids=["foreign-target", "foreign-database", "broad-egress", "unconfigured", "no-policy"],
)
def test_administration_render_rejects_access_defects(defect, message: str) -> None:
    # given
    documents = list(yaml.safe_load_all(checks.render_administration("local-dev")))
    assert [item["kind"] for item in documents] == ["Job", "NetworkPolicy"]
    defect(documents)

    # when / then
    with pytest.raises(checks.DeploymentError, match=message):
        checks.validate_administration("local-dev", yaml.safe_dump_all(documents))


def test_qa_rendered_uses_the_pinned_release_configuration(monkeypatch) -> None:
    # given a QA status that selects the reviewed digest-pinned release
    image = f"{checks.QA_REGISTRY}:1.5.7@sha256:{'b' * 64}"
    committed = checks.render("qa")
    pinned = checks.Path("/pinned/k8s/overlays/qa/svc/document")
    calls: list[list[str]] = []
    with patch.dict(os.environ, {**target_environment("qa"), "DEPLOY_IMAGE_REF": image}):
        target = checks.Target()

        def release_render(selected_target, render) -> str:
            assert selected_target is target
            with patch.object(
                checks, "run", lambda arguments: calls.append(arguments) or committed
            ):
                assert render(pinned) == committed
            return committed.replace(checks.RELEASE_VERSION, "git-a6ce9eea4fc1")

        with (
            patch.object(checks.lifecycle, "release_render", release_render),
            patch.object(checks.lifecycle, "release_image", return_value=image),
        ):
            # when
            _, items, selected = target.rendered()
            # then a different reviewed image is rejected
            with patch.object(
                checks.lifecycle, "release_image", return_value=image.replace("b" * 64, "c" * 64)
            ):
                with pytest.raises(checks.DeploymentError, match="differs from the reviewed"):
                    target.rendered()
        os.environ["DEPLOY_IMAGE_REF"] = f"{checks.QA_REGISTRY}:1.5.7"
        with pytest.raises(checks.DeploymentError, match="immutable reviewed QA image"):
            target.rendered()

    # then the pinned overlay is rendered with Document's own kustomize call
    assert calls and all(
        call == [os.environ.get("KUBECTL", "kubectl"), "kustomize", str(pinned)] for call in calls
    )
    assert selected == image
    deployment_item = checks.resource(items, "Deployment", "qa-document-api")
    assert deployment_item["spec"]["template"]["spec"]["containers"][0]["image"] == image
    assert checks.config_map(items, "qa-")["data"]["SERVICE_VERSION"] == "git-a6ce9eea4fc1"


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
def test_legacy_document_manifests_remain_renderable_and_quiesced(environment: str) -> None:
    # given
    overlay = checks.ROOT / f"k8s/overlays/{environment}/svc/document/legacy"
    rendered = checks.run([os.environ.get("KUBECTL", "kubectl"), "kustomize", str(overlay)])
    deployment = checks.resource(
        checks.documents(rendered), "Deployment", f"{environment}-document-api-legacy"
    )

    # when
    checks.validate_legacy_identity(environment)

    # then
    assert deployment["spec"]["replicas"] == 0

    # when / then
    active_render = rendered.replace("replicas: 0", "replicas: 1", 1)
    with (
        patch.object(checks, "run", return_value=active_render),
        pytest.raises(checks.DeploymentError, match="must remain quiesced"),
    ):
        checks.validate_legacy_identity(environment)

    # when / then
    incomplete_render = "---\n".join(
        document for document in rendered.split("---\n") if "kind: Service\n" not in document
    )
    with (
        patch.object(checks, "run", return_value=incomplete_render),
        pytest.raises(checks.DeploymentError, match="Service"),
    ):
        checks.validate_legacy_identity(environment)


def rendered_resources() -> list[dict[str, object]]:
    return checks.validate_render("local-dev", checks.render("local-dev"))


def target_with_live_resources(
    items: list[dict[str, object]],
) -> tuple[checks.Target, dict[tuple[str, str], dict[str, object]]]:
    actual = {
        (str(item["kind"]).lower(), str(item["metadata"]["name"])): deepcopy(item) for item in items
    }
    target = object.__new__(checks.Target)
    target.environment = "local-dev"
    target.namespace = "local-dev-all"
    target.deployment = "local-dev-document-api"
    target.configuration = {"mode": "direct"}
    target.json = Mock(side_effect=lambda _get, kind, name, _ignore: actual[(kind, name)])
    return target, actual


def use_previous_identity(
    actual: dict[tuple[str, str], dict[str, object]], previous_image: str
) -> None:
    previous_version = "git-" + previous_image.rsplit(".", 1)[1]
    config = next(value for (kind, _name), value in actual.items() if kind == "configmap")
    config["data"]["SERVICE_VERSION"] = previous_version
    deployment = actual[("deployment", "local-dev-document-api")]
    deployment["metadata"]["labels"]["app.kubernetes.io/version"] = previous_version
    deployment["spec"]["template"]["metadata"]["labels"]["app.kubernetes.io/version"] = (
        previous_version
    )
    deployment["spec"]["template"]["spec"]["containers"][0]["image"] = previous_image


def test_live_state_rejects_wrong_resource_identity() -> None:
    # given
    items = rendered_resources()
    target, actual = target_with_live_resources(items)
    config_name = checks.config_map(items, "local-dev-")["metadata"]["name"]
    actual[("configmap", config_name)]["metadata"]["name"] = "foreign"

    # when / then
    with pytest.raises(checks.DeploymentError, match="identity differs"):
        target.live(items, require_deployment=True)


def test_preflight_accepts_declared_previous_document_identity() -> None:
    # given
    items = rendered_resources()
    target, actual = target_with_live_resources(items)
    previous_image = "insurance-hub-document-api:1.0.0-local.abcdef123456"
    use_previous_identity(actual, previous_image)

    # when / then
    with patch.dict(os.environ, {"DEPLOY_PREVIOUS_IMAGE_REF": previous_image}, clear=True):
        target.live(items, require_deployment=False)


def test_final_status_rejects_declared_previous_document_identity() -> None:
    # given
    items = rendered_resources()
    target, actual = target_with_live_resources(items)
    previous_image = "insurance-hub-document-api:1.0.0-local.abcdef123456"
    use_previous_identity(actual, previous_image)

    # when / then
    with (
        patch.dict(os.environ, {"DEPLOY_PREVIOUS_IMAGE_REF": previous_image}, clear=True),
        pytest.raises(checks.DeploymentError, match="ConfigMap"),
    ):
        target.live(items, require_deployment=True)


@pytest.mark.parametrize(
    "previous_image",
    [
        "insurance-hub-document-api:latest",
        "insurance-hub-dashboard-api:1.0.0-local.abcdef123456",
    ],
)
def test_live_state_rejects_invalid_predecessor(previous_image: str) -> None:
    # given
    items = rendered_resources()
    target, _actual = target_with_live_resources(items)

    # when / then
    with (
        patch.dict(os.environ, {"DEPLOY_PREVIOUS_IMAGE_REF": previous_image}, clear=True),
        pytest.raises(checks.DeploymentError, match="valid only for a direct local rollout"),
    ):
        target.live(items, require_deployment=False)


@pytest.mark.parametrize("exit_code", [7, 28])
def test_untrusted_access_probe_accepts_network_denial_and_cleans_up(exit_code: int) -> None:
    # given
    target = Mock()
    target.business = "local-dev-document-api"
    target.management = "local-dev-document-api-management"
    terminated = {
        "status": {
            "containerStatuses": [
                {"state": {"terminated": {"exitCode": exit_code}}},
            ]
        }
    }
    target.json.side_effect = [{}, terminated, {}, terminated, {}, terminated]

    # when
    checks.verify_untrusted_access_denied(target)

    # then
    assert target.kubectl.call_count == 6
    assert target.kubectl.call_args_list[-1].args == (
        "delete",
        "pod",
        "document-untrusted-management",
        "--ignore-not-found",
        "--wait=true",
        "--timeout=30s",
    )
    assert target.kubectl.call_args_list[-1].kwargs == {"timeout": 40}


def test_untrusted_access_probe_rejects_unrelated_failure_and_cleans_up() -> None:
    # given
    target = Mock()
    target.business = "local-dev-document-api"
    target.management = "local-dev-document-api-management"
    target.json.side_effect = [
        {},
        {"status": {"containerStatuses": [{"state": {"terminated": {"exitCode": 6}}}]}},
    ]

    # when / then
    with pytest.raises(checks.DeploymentError, match="other than denied network access"):
        checks.verify_untrusted_access_denied(target)

    # then
    assert target.kubectl.call_args_list[-1].args[:3] == (
        "delete",
        "pod",
        "document-untrusted-http",
    )


def test_untrusted_access_probe_never_deletes_preexisting_pod() -> None:
    # given
    target = Mock()
    target.json.return_value = {"metadata": {"name": "document-untrusted-http"}}

    # when / then
    with pytest.raises(checks.DeploymentError, match="unowned"):
        checks.verify_untrusted_endpoint_denied(
            target, "document-untrusted-http", "http://local-dev-document-api:80/documents/SYN-362"
        )

    # then
    target.kubectl.assert_not_called()


@pytest.mark.parametrize(
    ("environment", "business", "expected_labels"),
    [
        (
            "local-dev",
            "local-dev-document-api",
            (
                "app.kubernetes.io/name=agent-portal-gateway-legacy,"
                "app.kubernetes.io/instance=insurance-hub-agent-portal-gateway-legacy,"
                "app.kubernetes.io/component=gateway,environment=local-dev,"
                "insurance-hub.io/document-business-client=true"
            ),
        ),
        (
            "qa",
            "qa-document-api",
            (
                "app.kubernetes.io/name=agent-portal-gateway-legacy,"
                "app.kubernetes.io/instance=insurance-hub-agent-portal-gateway-legacy,"
                "app.kubernetes.io/component=gateway,environment=qa,"
                "insurance-hub.io/document-business-client=true"
            ),
        ),
    ],
)
@pytest.mark.parametrize(
    "payload",
    [
        {"documents": []},
        {
            "documents": [
                {"policyNumber": "SYN-362", "content": "JVBERi0zNjI="},
                {"policyNumber": "SYN-362", "content": "JVBERi0zNjI="},
                {"policyNumber": "SYN-362", "content": "JVBERi1PQkpFQ1QtMzYy"},
            ]
        },
    ],
)
def test_qualified_access_probe_accepts_empty_or_owned_fixture_and_waits_for_policy(
    environment: str,
    business: str,
    expected_labels: str,
    payload: dict,
) -> None:
    # given
    target = Mock()
    target.environment = environment
    target.business = business
    target.json.side_effect = [
        {},
        {"status": {"containerStatuses": [{"state": {"terminated": {"exitCode": 0}}}]}},
    ]
    target.kubectl.side_effect = [
        None,
        json.dumps(payload),
        None,
    ]

    # when
    checks.verify_qualification_access(target)

    # then
    assert target.kubectl.call_args_list[0].args[4] == f"--labels={expected_labels}"
    assert target.kubectl.call_args_list[0].args[-5:] == (
        "/bin/sh",
        "-ec",
        (
            f"sleep {checks.NETWORK_POLICY_CONVERGENCE_SECONDS}\n"
            'exec curl --fail --silent --max-time 5 "$1"'
        ),
        "document-qualified-http",
        f"http://{business}:80/documents/SYN-362",
    )
    assert target.kubectl.call_args_list[-1].args[:3] == (
        "delete",
        "pod",
        "document-qualified-http",
    )


@pytest.mark.parametrize(
    "payload",
    [
        {},
        {"documents": "invalid"},
        {"documents": [{"policyNumber": "FOREIGN", "content": "JVBERi0zNjI="}]},
    ],
)
def test_shared_lookup_rejects_malformed_or_foreign_results(payload: object) -> None:
    # when
    accepted = checks.accepted_shared_lookup(payload)

    # then
    assert not accepted


def test_deployment_adapter_reports_a_failed_child_command(monkeypatch, capsys) -> None:
    # given a resource action whose child command fails
    def failed(_arguments=None):
        raise checks.CommandError("Document resource verify failed with status 2")

    monkeypatch.setattr(deployment, "main", failed)

    # when
    status = deployment.cli([])

    # then the adapter reports one line instead of a traceback
    assert status == 1
    assert capsys.readouterr().err == (
        "document-deployment: Document resource verify failed with status 2\n"
    )


def test_resource_actions_select_the_catalog_target_and_the_synthetic_probe() -> None:
    # given
    with patch.dict(os.environ, target_environment("local-dev"), clear=True):
        target = checks.Target()

    # when
    values = checks.resource_environment(target)

    # then
    assert {name: values[name] for name in values if name.startswith("DOCUMENT_RESOURCE_")} == {
        "DOCUMENT_RESOURCE_ENV": "local-dev",
        "DOCUMENT_RESOURCE_CONTEXT": "kind-local-dev-insurance-hub",
        "DOCUMENT_RESOURCE_DATA_NS": "local-dev-all",
        "DOCUMENT_RESOURCE_SVC_NS": "local-dev-all",
        "DOCUMENT_RESOURCE_PROBE_KEY": "2026/02/SYN-362.pdf",
    }


def test_deployment_adapter_maps_interrupt_to_shell_status(monkeypatch) -> None:
    # given
    def interrupted(_arguments=None):
        os.kill(os.getpid(), signal.SIGINT)
        return 0

    monkeypatch.setattr(deployment, "main", interrupted)

    # when
    status = deployment.cli([])

    # then
    assert status == 128 + signal.SIGINT


@pytest.mark.parametrize(
    ("environment", "image", "message"),
    [
        ("local-dev", "", "exact local Document image"),
        (
            "local-dev",
            "insurance-hub-document-api:1.0.0-local.000000000000",
            "exact local Document image",
        ),
        (
            "qa",
            "insurance-hub-document-api:1.0.0-local.123456789abc",
            "immutable reviewed QA image",
        ),
    ],
)
def test_rendered_requires_exact_image_only_for_local_dev(
    environment: str, image: str, message: str
) -> None:
    # given
    target = object.__new__(checks.Target)
    target.environment = environment
    target.deployment = f"{environment}-document-api"
    target.configuration = {"mode": "flux" if environment == "qa" else "direct"}

    # when / then
    with (
        patch.dict(os.environ, {"DEPLOY_IMAGE_REF": image}),
        pytest.raises(checks.DeploymentError, match=message),
    ):
        target.rendered()


def test_rendered_injects_the_local_source_identity() -> None:
    # given
    target = object.__new__(checks.Target)
    target.environment = "local-dev"
    target.deployment = "local-dev-document-api"
    target.configuration = {"mode": "direct"}
    image = "insurance-hub-document-api:1.0.0-local.123456789abc"

    # when
    with patch.dict(os.environ, {"DEPLOY_IMAGE_REF": image}):
        _text, items, rendered_image = target.rendered()

    # then
    deployment = checks.resource(items, "Deployment", "local-dev-document-api")
    assert rendered_image == image
    assert checks.config_map(items, "local-dev-")["data"]["SERVICE_VERSION"] == "git-123456789abc"
    for labels in (
        deployment["metadata"]["labels"],
        deployment["spec"]["template"]["metadata"]["labels"],
    ):
        assert labels["app.kubernetes.io/version"] == "git-123456789abc"


def test_render_requires_committed_placeholders_and_resolved_qa_identity() -> None:
    # given
    local = checks.render("local-dev")
    qa = checks.render("qa")
    committed = local.replace("git-000000000000", "git-1a2b3c4d5e6f").replace(
        "1.0.0-local.000000000000", "1.0.0-local.1a2b3c4d5e6f"
    )
    qa_items = checks.documents(qa)
    qa_version = checks.config_map(qa_items, "qa-")["data"]["SERVICE_VERSION"]
    qa_image = checks.resource(qa_items, "Deployment", "qa-document-api")["spec"]["template"][
        "spec"
    ]["containers"][0]["image"]

    # when / then
    checks.validate_render("local-dev", local)
    with pytest.raises(checks.DeploymentError, match="placeholder version"):
        checks.validate_render("local-dev", committed)
    with pytest.raises(checks.DeploymentError, match="runtime version is unresolved"):
        checks.validate_render("qa", qa.replace(qa_version, "git-000000000000"))
    with pytest.raises(checks.DeploymentError, match="image identity"):
        checks.validate_render("qa", qa.replace(qa_image, f"{checks.QA_REGISTRY}:1.5.7", 1))


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
@pytest.mark.parametrize("label", ["app.kubernetes.io/part-of", "environment"])
def test_render_requires_common_template_labels(environment: str, label: str) -> None:
    # given
    items = checks.documents(checks.render(environment))
    deployment = checks.resource(items, "Deployment", f"{environment}-document-api")
    deployment["spec"]["template"]["metadata"]["labels"].pop(label)

    # when / then
    with pytest.raises(checks.DeploymentError, match="workload identity or version"):
        checks.validate_render(environment, yaml.safe_dump_all(items))


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
def test_render_keeps_grpc_on_loopback_with_hashed_config_and_probe_margin(
    environment: str,
) -> None:
    # given
    rendered = checks.render(environment)
    name = checks.config_map(checks.documents(rendered), f"{environment}-")["metadata"]["name"]
    fixed = rendered.replace(name, f"{environment}-document-config")
    tight = rendered.replace("timeoutSeconds: 3", "timeoutSeconds: 2", 1)
    exposed = rendered.replace("GRPC_ADDR: 127.0.0.1:9090", "GRPC_ADDR: 0.0.0.0:9090")
    items = checks.documents(rendered)
    checks.resource(items, "Service", f"{environment}-document-api")["spec"]["ports"].append(
        {"name": "grpc", "port": 9090, "protocol": "TCP", "targetPort": "grpc"}
    )
    service_grpc = yaml.safe_dump_all(items)
    items = checks.documents(rendered)
    checks.resource(items, "NetworkPolicy", f"{environment}-document-api")["spec"]["ingress"][0][
        "ports"
    ].append({"port": 9090, "protocol": "TCP"})
    ingress_grpc = yaml.safe_dump_all(items)

    # when / then
    with pytest.raises(checks.DeploymentError, match="generated Document ConfigMap"):
        checks.validate_render(environment, fixed)
    with pytest.raises(checks.DeploymentError, match="Probe differs"):
        checks.validate_render(environment, tight)
    with pytest.raises(checks.DeploymentError, match="runtime configuration differs"):
        checks.validate_render(environment, exposed)
    with pytest.raises(checks.DeploymentError, match="Service differs"):
        checks.validate_render(environment, service_grpc)
    with pytest.raises(checks.DeploymentError, match="NetworkPolicy differs"):
        checks.validate_render(environment, ingress_grpc)


def test_live_state_accepts_spec_changes_only_before_replacement() -> None:
    # given the previous manifests: no Service instance label, no common template labels,
    # a gRPC Service port, gRPC ingress and 2s probe timeouts.
    items = rendered_resources()
    target, actual = target_with_live_resources(items)
    service = actual[("service", "local-dev-document-api")]
    service["metadata"]["labels"].pop("app.kubernetes.io/instance")
    service["spec"]["ports"].append(
        {"name": "grpc", "port": 9090, "protocol": "TCP", "targetPort": "grpc"}
    )
    actual[("networkpolicy", "local-dev-document-api")]["spec"]["ingress"][0]["ports"].append(
        {"port": 9090, "protocol": "TCP"}
    )
    template = actual[("deployment", "local-dev-document-api")]["spec"]["template"]
    template["metadata"]["labels"].pop("app.kubernetes.io/part-of")
    template["spec"]["containers"][0]["readinessProbe"]["timeoutSeconds"] = 2
    actual[("deployment", "local-dev-document-api")]["status"] = {"availableReplicas": 1}

    with patch.dict(os.environ, {}, clear=True):
        # when / then the replacement may change them, but status requires the new contract.
        target.live(items, require_deployment=False)
        with pytest.raises(checks.DeploymentError, match="identity differs"):
            target.live(items, require_deployment=True)
        service["metadata"]["labels"]["app.kubernetes.io/instance"] = "insurance-hub-document-api"
        with pytest.raises(checks.DeploymentError, match="externally exposed"):
            target.live(items, require_deployment=True)

        # given a same-name Service owned by another component.
        service["metadata"]["labels"]["app.kubernetes.io/name"] = "foreign-api"

        # when / then ownership is still required before replacement.
        with pytest.raises(checks.DeploymentError, match="identity differs"):
            target.live(items, require_deployment=False)


def test_live_state_accepts_other_secret_volumes_only_before_replacement() -> None:
    # given a live Deployment whose Secret volumes still use other names
    items = rendered_resources()
    target, actual = target_with_live_resources(items)
    deployment = actual[("deployment", "local-dev-document-api")]
    deployment["status"] = {"availableReplicas": 1}
    for volume in deployment["spec"]["template"]["spec"]["volumes"]:
        if volume.get("secret"):
            volume["secret"]["secretName"] = "local-dev-previous-creds"

    with patch.dict(os.environ, {}, clear=True):
        # when / then the replacement may switch them, but status requires the rendered ones
        target.live(items, require_deployment=False)
        with pytest.raises(checks.DeploymentError, match="live Deployment/.+ differs"):
            target.live(items, require_deployment=True)


def test_verify_reaches_loopback_grpc_through_the_deployment() -> None:
    # given
    target = SimpleNamespace(
        context="kind-local-dev-insurance-hub",
        namespace="local-dev-all",
        business="local-dev-document-api",
        management="local-dev-document-api-management",
        deployment="local-dev-document-api",
        kubectl_binary="kubectl",
        live=Mock(),
    )
    lookup = {"documents": []}

    # when
    with (
        patch.object(checks, "loopback_port", side_effect=[18080, 18081, 19090]),
        patch.object(checks, "OwnedPortForward") as owner,
        patch.object(checks, "_wait_for_port"),
        patch.object(
            checks,
            "_http",
            side_effect=[(200, b"live\n"), (200, b"ready\n"), (200, json.dumps(lookup).encode())],
        ),
        patch.object(checks, "verify_qualification_access"),
        patch.object(checks, "verify_untrusted_access_denied"),
        patch.object(checks, "verify_runtime_identity", return_value={}) as identity,
    ):
        checks.verify(target, [])

    identity.assert_called_once_with(target, [])

    # then
    resources = [call.args[0].resource for call in owner.call_args_list]
    assert resources == [
        "service/local-dev-document-api",
        "service/local-dev-document-api-management",
        "deployment/local-dev-document-api",
    ]
    assert owner.call_args_list[2].args[0].remote_port == 9090


def identity_target(logs: str, pod_uid: str = "0f1e2d3c-4b5a-4968-8776-655443322110") -> Mock:
    target = Mock()
    target.environment = "qa"
    target.deployment = "qa-document-api"
    target.json.return_value = {
        "items": [{"metadata": {"name": "qa-document-api-abc", "uid": pod_uid}}]
    }
    target.kubectl.return_value = logs
    return target


def startup_record(**changes: str) -> str:
    record = {
        "msg": "service started",
        "service_name": "document-service",
        "service_namespace": "insurance-hub",
        "service_version": "git-4079e433eff3",
        "service_instance_id": "0f1e2d3c-4b5a-4968-8776-655443322110",
        "deployment_environment_name": "qa",
        "service_implementation": "go",
    }
    return json.dumps(record | changes)


def identity_items() -> list[dict]:
    items = checks.documents(checks.render("qa"))
    checks.config_map(items, "qa-")["data"]["SERVICE_VERSION"] = "git-4079e433eff3"
    return items


def test_live_identity_accepts_the_startup_record_of_the_running_pod() -> None:
    # given: a Pod whose startup record carries its UID and the deployed version
    target = identity_target("not json\n" + startup_record() + "\n")

    # when
    identity = checks.verify_runtime_identity(target, identity_items())

    # then
    assert identity["service_instance_id"] == "0f1e2d3c-4b5a-4968-8776-655443322110"
    assert identity["service_version"] == "git-4079e433eff3"
    target.kubectl.assert_called_once_with("logs", "pod/qa-document-api-abc", "-c", "document-api")


@pytest.mark.parametrize(
    "logs",
    [
        startup_record(service_instance_id="local-1234"),
        startup_record(service_version="git-000000000001"),
        startup_record(deployment_environment_name="local-dev"),
        startup_record(msg="request completed"),
        "",
    ],
)
def test_live_identity_rejects_a_pod_without_its_deployed_identity(logs: str) -> None:
    # given / when / then
    with pytest.raises(checks.DeploymentError, match="runtime identity differs"):
        checks.verify_runtime_identity(identity_target(logs), identity_items())
