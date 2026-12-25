"""Policy Search deployment guards; unit cases never contact a cluster."""

from __future__ import annotations  # noqa: I001

import os
import shutil
import signal
from copy import deepcopy
from unittest.mock import Mock, patch

import policy_search_deployment_checks as checks
import pytest
import yaml
from scripts.go.service import deployment as lifecycle
from scripts.go.service import release as release_owner
from scripts.go.service import tooling_contracts

import deployment


def test_projection_requires_an_advanced_sequence_number() -> None:
    import disposable_deployment

    expected = {"number": "SYN-230-001", "dateTo": "2026-12-31"}

    advanced, seq_no = disposable_deployment.projection_advanced(
        {"_source": expected, "_seq_no": 1}, expected, 0
    )
    stale, stale_seq_no = disposable_deployment.projection_advanced(
        {"_source": expected, "_seq_no": 1}, expected, seq_no
    )

    assert advanced and seq_no == 1
    assert not stale and stale_seq_no == seq_no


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


def rendered_items(environment: str = "local-dev") -> list[dict]:
    return checks.documents(checks.render(environment))


def test_target_rejects_wrong_coordinates_before_cluster_access() -> None:
    for name, value in (("DEPLOY_ENV", "unknown"), ("DEPLOY_CONTEXT", "qa-insurance-hub")):
        environment = target_environment()
        environment[name] = value
        with (
            patch.dict(os.environ, environment, clear=True),
            patch.object(checks, "run") as command,
        ):
            with pytest.raises(checks.DeploymentError):
                checks.Target()
            command.assert_not_called()


def test_qa_mutation_is_rejected_before_coordinates() -> None:
    with patch.dict(os.environ, target_environment("qa"), clear=True):
        fake = Mock()
        fake.configuration = {"mode": "flux"}
        with patch.object(checks, "Target", return_value=fake):
            for operation in ("image-load", "deploy", "stop"):
                with pytest.raises(lifecycle.DeploymentError, match="forbidden"):
                    lifecycle.execute(checks, [operation])
        fake.coordinates.assert_not_called()


def test_render_rejects_java_ownership() -> None:
    items = rendered_items()
    checks.validate_render(
        "local-dev", "\n---\n".join(checks.yaml.safe_dump(item) for item in items)
    )
    java = deepcopy(items)
    java[0]["metadata"]["name"] = "local-dev-policy-search-api-legacy"
    with pytest.raises(checks.DeploymentError, match="Java"):
        checks.validate_render(
            "local-dev", "\n---\n".join(checks.yaml.safe_dump(item) for item in java)
        )


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
def test_render_requires_recreate_rollout(environment: str) -> None:
    # Given: the rendered overlay with a rolling update in place of Recreate
    items = rendered_items(environment)
    assert next(item for item in items if item["kind"] == "Deployment")["spec"]["strategy"] == {
        "type": "Recreate"
    }
    rolling = deepcopy(items)
    deployment = next(item for item in rolling if item["kind"] == "Deployment")
    deployment["spec"]["strategy"] = {
        "type": "RollingUpdate",
        "rollingUpdate": {"maxSurge": 1, "maxUnavailable": 0},
    }

    # When / Then: the render check rejects it
    with pytest.raises(checks.DeploymentError, match="rollout strategy differs"):
        checks.validate_render(
            environment, "\n---\n".join(checks.yaml.safe_dump(item) for item in rolling)
        )


@pytest.mark.parametrize(("environment", "egress_count"), [("local-dev", 3), ("qa", 4)])
def test_steady_state_render_uses_canonical_resources(environment: str, egress_count: int) -> None:
    items = checks.validate_render(environment, checks.render(environment))
    config = next(item for item in items if item["kind"] == "ConfigMap")
    deployment = next(item for item in items if item["kind"] == "Deployment")
    policy = next(item for item in items if item["kind"] == "NetworkPolicy")
    pod = deployment["spec"]["template"]["spec"]
    env = {item["name"]: item for item in pod["containers"][0]["env"]}

    assert (
        config["data"]
        | {
            "ELASTICSEARCH_INDEX": "policy-views",
            "EVENT_WORKERS_ENABLED": "true",
            "KAFKA_GROUP": "policy-search-service",
            "KAFKA_REGISTERED_TOPIC": "policy-registered",
            "KAFKA_TERMINATED_TOPIC": "policy-terminated",
        }
        == config["data"]
    )
    assert env["ELASTICSEARCH_USERNAME"]["valueFrom"]["secretKeyRef"]["name"] == (
        f"{environment}-policy-search-elasticsearch-reader-creds"
    )
    assert env["ELASTICSEARCH_WRITER_USERNAME"]["valueFrom"]["secretKeyRef"]["name"] == (
        f"{environment}-policy-search-elasticsearch-writer-creds"
    )
    assert any(volume["name"] == "kafka-ca" for volume in pod["volumes"])
    assert len(policy["spec"]["egress"]) == egress_count
    assert policy["spec"]["egress"][-1] == checks.expected_kafka_egress(environment)


def test_render_entrypoint_returns_steady_state(capsys) -> None:
    with patch.dict(os.environ, {"DEPLOY_ENV": "qa", "PATH": os.environ["PATH"]}, clear=True):
        assert checks.main(["render"]) == 0

    items = checks.documents(capsys.readouterr().out)
    config = next(item for item in items if item["kind"] == "ConfigMap")
    assert config["data"]["EVENT_WORKERS_ENABLED"] == "true"
    assert config["data"]["KAFKA_GROUP"] == "policy-search-service"


def test_qa_render_accepts_the_committed_variable_and_pinned_release_forms() -> None:
    # given the committed overlay and the two forms a pinned release renders
    committed = checks.render("qa")
    image = f"{checks.QA_REGISTRY}:{checks.RELEASE_VERSION}"
    substituted = committed.replace(checks.RELEASE_VERSION, "git-b489e16e6c46")
    pinned = substituted.replace(
        f"{checks.QA_REGISTRY}:git-b489e16e6c46", f"{checks.QA_REGISTRY}:1.4.14@sha256:{'e' * 64}"
    )
    invalid_release = substituted.replace(
        f"{checks.QA_REGISTRY}:git-b489e16e6c46",
        f"{checks.QA_REGISTRY}:2.0.0@sha256:{'e' * 64}",
    )
    tag_only = substituted.replace(
        f"{checks.QA_REGISTRY}:git-b489e16e6c46", f"{checks.QA_REGISTRY}:1.4.14"
    )
    other_version = substituted.replace(
        f"{checks.QA_REGISTRY}:git-b489e16e6c46", f"{checks.QA_REGISTRY}:git-aaaaaaaaaaaa"
    )
    variable_with_release_image = committed.replace(image, f"{checks.QA_REGISTRY}:1.4.14")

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
    "k8s/flux/qa/releases/policy-search/release.yaml",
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


@pytest.mark.parametrize(
    "resource", ["./policy-search", "./policy-search/nested"], ids=["go", "nested"]
)
def test_qa_release_ownership_rejects_shared_activation(tmp_path, monkeypatch, resource) -> None:
    # given
    copy_ownership_files(tmp_path, monkeypatch)
    path = tmp_path / "k8s/overlays/qa/svc/kustomization.yaml"
    shared = yaml.safe_load(path.read_text())
    shared["resources"].append(resource)
    path.write_text(yaml.safe_dump(shared))

    # when / then
    with pytest.raises(checks.DeploymentError, match="must not activate Policy Search"):
        checks.qa_release_ownership()


def test_qa_release_ownership_rejects_the_legacy_overlay(tmp_path, monkeypatch) -> None:
    # given
    copy_ownership_files(tmp_path, monkeypatch)
    path = tmp_path / "k8s/overlays/qa/svc/kustomization.yaml"
    shared = yaml.safe_load(path.read_text())
    shared["resources"].append("./policy-search/legacy")
    path.write_text(yaml.safe_dump(shared))

    # when / then
    with pytest.raises(checks.DeploymentError, match="legacy overlay remains active"):
        checks.qa_release_ownership()


@pytest.mark.parametrize("count", [0, 2], ids=["missing", "duplicate"])
def test_qa_release_ownership_requires_the_bundle_once(tmp_path, monkeypatch, count) -> None:
    # given
    copy_ownership_files(tmp_path, monkeypatch)
    path = tmp_path / "k8s/flux/qa/kustomization.yaml"
    root = yaml.safe_load(path.read_text())
    root["resources"] = [item for item in root["resources"] if "policy-search" not in item] + [
        "./releases/policy-search/release.yaml"
    ] * count
    path.write_text(yaml.safe_dump(root))

    # when / then
    with pytest.raises(checks.DeploymentError, match="included exactly once"):
        checks.qa_release_ownership()


def test_qa_release_ownership_rejects_a_dependent_api_owner(tmp_path, monkeypatch) -> None:
    # given a bundle whose API owner waits for an initialization Policy Search does not have
    copy_ownership_files(tmp_path, monkeypatch)
    path = tmp_path / "k8s/flux/qa/releases/policy-search/release.yaml"
    documents = list(yaml.safe_load_all(path.read_text()))
    documents[-1]["spec"]["dependsOn"] = [{"name": "qa-policy-search-init"}]
    path.write_text(yaml.safe_dump_all(documents))

    # when / then
    with pytest.raises(checks.DeploymentError, match="one source and its API owner"):
        checks.qa_release_ownership()


def test_qa_rendered_uses_the_pinned_release_configuration(monkeypatch) -> None:
    # given a QA status that selects the reviewed digest-pinned release
    image = f"{checks.QA_REGISTRY}:1.4.14@sha256:{'b' * 64}"
    committed = checks.render("qa")
    pinned = checks.Path("/pinned/k8s/overlays/qa/svc/policy-search")
    calls: list[list[str]] = []
    with patch.dict(os.environ, {**target_environment("qa"), "DEPLOY_IMAGE_REF": image}):
        target = checks.Target()

        def release_render(selected_target, render) -> str:
            assert selected_target is target
            with patch.object(
                checks, "run", lambda arguments: calls.append(arguments) or committed
            ):
                assert render(pinned) == committed
            return committed.replace(checks.RELEASE_VERSION, "git-b489e16e6c46")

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
        os.environ["DEPLOY_IMAGE_REF"] = f"{checks.QA_REGISTRY}:1.4.14"
        with pytest.raises(checks.DeploymentError, match="immutable reviewed QA image"):
            target.rendered()

    # then the pinned overlay is rendered with Policy Search's own kustomize call
    assert calls and all(
        call == [os.environ.get("KUBECTL", "kubectl"), "kustomize", str(pinned)] for call in calls
    )
    assert selected == image
    deployment_item = checks.resource(items, "Deployment", "qa-policy-search-api")
    assert deployment_item["spec"]["template"]["spec"]["containers"][0]["image"] == image
    config = next(item for item in items if item["kind"] == "ConfigMap")
    assert config["data"]["SERVICE_VERSION"] == "git-b489e16e6c46"


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
def test_gateway_routes_policy_search_to_the_go_service(environment: str) -> None:
    # given the committed gateway override and one that keeps the Java upstream.
    overlay = checks.ROOT / f"k8s/overlays/{environment}/svc/agent-portal-gateway/legacy"
    committed = (overlay / "application.yml").read_text(encoding="utf-8")
    java = committed.replace(
        f"{environment}-policy-search-api.", f"{environment}-policy-search-api-legacy.", 1
    )

    # when / then
    checks.validate_gateway_business_admission(environment)
    with (
        patch.object(checks.Path, "read_text", return_value=java),
        pytest.raises(checks.DeploymentError, match="gateway Policy Search route differs"),
    ):
        checks.validate_gateway_business_admission(environment)


def test_deployed_search_requires_nonempty_canonical_results() -> None:
    checks.validate_deployed_search(200, b'{"policies":[{"number":"SYN-236"}]}')

    for body in (b"{}", b'{"policies":[]}'):
        with pytest.raises(checks.DeploymentError, match="deployed search differs"):
            checks.validate_deployed_search(200, body)


def test_live_search_accepts_an_empty_index_but_not_a_broken_response() -> None:
    # given: the service omits an empty result list, so an empty index answers {}
    empty_bodies = (b"{}", b'{"policies":[]}')

    # when
    for body in empty_bodies:
        checks.validate_deployed_search(200, body, require_results=False)

    # then
    for status, body in (
        (500, b"{}"),
        (200, b"[]"),
        (200, b'{"policies":{}}'),
        (200, b'{"policies":null}'),
    ):
        with pytest.raises(checks.DeploymentError, match="deployed search differs"):
            checks.validate_deployed_search(status, body, require_results=False)


def test_target_renders_steady_state_contract() -> None:
    target = object.__new__(checks.Target)
    target.environment = "local-dev"

    text, items, image = target.render_contract(
        "insurance-hub-policy-search-api:1.0.0-local.123456789abc"
    )

    assert image == "insurance-hub-policy-search-api:1.0.0-local.123456789abc"
    config = next(item for item in items if item["kind"] == "ConfigMap")
    deployment = next(item for item in items if item["kind"] == "Deployment")
    assert config["data"]["SERVICE_VERSION"] == "git-123456789abc"
    assert config["data"]["DEPLOYMENT_ENVIRONMENT"] == "local-dev"
    assert config["data"]["EVENT_WORKERS_ENABLED"] == "true"
    assert config["data"]["KAFKA_GROUP"] == "policy-search-service"
    for labels in (
        deployment["metadata"]["labels"],
        deployment["spec"]["template"]["metadata"]["labels"],
    ):
        assert labels["app.kubernetes.io/version"] == "git-123456789abc"
    assert "git-123456789abc" in text


@pytest.mark.parametrize(
    ("environment", "image", "message"),
    [
        ("local-dev", "", "exact local Policy Search image"),
        (
            "local-dev",
            "insurance-hub-policy-search-api:1.0.0-local.000000000000",
            "exact local Policy Search image",
        ),
        ("qa", "insurance-hub-policy-search-api:1.0.0-local.123456789abc", "direct-local only"),
    ],
)
def test_target_requires_exact_image_only_for_local_dev(
    environment: str, image: str, message: str
) -> None:
    # given
    target = object.__new__(checks.Target)
    target.environment = environment

    # when / then
    with pytest.raises(checks.DeploymentError, match=message):
        target.render_contract(image)


def test_render_requires_committed_placeholders_and_matching_versions() -> None:
    # given
    local = checks.render("local-dev")
    qa = checks.render("qa")
    committed = local.replace("git-000000000000", "git-1a2b3c4d5e6f")
    qa_items = checks.documents(qa)
    qa_version = next(item for item in qa_items if item["kind"] == "ConfigMap")["data"][
        "SERVICE_VERSION"
    ]

    # when / then
    checks.validate_render("local-dev", local)
    with pytest.raises(checks.DeploymentError, match="placeholder version"):
        checks.validate_render("local-dev", committed)
    with pytest.raises(checks.DeploymentError, match="runtime version is unresolved"):
        checks.validate_render("qa", qa.replace(qa_version, "git-000000000000"))
    with pytest.raises(checks.DeploymentError, match="deployment identity differs"):
        checks.validate_render(
            "local-dev",
            local.replace(
                "app.kubernetes.io/version: git-000000000000",
                "app.kubernetes.io/version: git-1a2b3c4d5e6f",
                1,
            ),
        )


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
@pytest.mark.parametrize(
    "label", ["app.kubernetes.io/instance", "app.kubernetes.io/part-of", "environment"]
)
def test_render_requires_common_template_labels(environment: str, label: str) -> None:
    # given
    items = rendered_items(environment)
    deployment = next(item for item in items if item["kind"] == "Deployment")
    deployment["spec"]["template"]["metadata"]["labels"].pop(label)

    # when / then
    with pytest.raises(checks.DeploymentError, match="pod identity differs"):
        checks.validate_render(environment, checks.yaml.safe_dump_all(items))


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
def test_render_keeps_grpc_on_loopback_and_probe_margin(environment: str) -> None:
    # given
    rendered = checks.render(environment)
    exposed = rendered.replace("GRPC_ADDR: 127.0.0.1:9090", "GRPC_ADDR: 0.0.0.0:9090")
    tight = rendered.replace("timeoutSeconds: 3", "timeoutSeconds: 2", 1)
    items = checks.documents(rendered)
    business = next(
        item
        for item in items
        if item["kind"] == "Service" and item["metadata"]["name"].endswith("policy-search-api")
    )
    business["spec"]["ports"].append(
        {"name": "grpc", "port": 9090, "targetPort": "grpc", "protocol": "TCP"}
    )
    service_grpc = checks.yaml.safe_dump_all(items)
    items = checks.documents(rendered)
    policy = next(item for item in items if item["kind"] == "NetworkPolicy")
    policy["spec"]["ingress"][0]["ports"].append({"port": 9090, "protocol": "TCP"})
    ingress_grpc = checks.yaml.safe_dump_all(items)

    # when / then
    with pytest.raises(checks.DeploymentError, match="runtime budgets"):
        checks.validate_render(environment, exposed)
    with pytest.raises(checks.DeploymentError, match="Probe differs"):
        checks.validate_render(environment, tight)
    with pytest.raises(checks.DeploymentError, match="ports or selector differ"):
        checks.validate_render(environment, service_grpc)
    with pytest.raises(checks.DeploymentError, match="caller selectors differ"):
        checks.validate_render(environment, ingress_grpc)


def test_render_rejects_wrong_elasticsearch_secret_and_egress() -> None:
    items = rendered_items()
    deployment = next(item for item in items if item["kind"] == "Deployment")
    username = next(
        item
        for item in deployment["spec"]["template"]["spec"]["containers"][0]["env"]
        if item["name"] == "ELASTICSEARCH_USERNAME"
    )
    username["valueFrom"]["secretKeyRef"]["name"] = "foreign-secret"
    with pytest.raises(checks.DeploymentError, match="Secret reference"):
        checks.validate_render(
            "local-dev", "\n---\n".join(checks.yaml.safe_dump(item) for item in items)
        )

    items = rendered_items()
    policy = next(item for item in items if item["kind"] == "NetworkPolicy")
    policy["spec"]["egress"] = policy["spec"]["egress"][:1]
    with pytest.raises(checks.DeploymentError, match="Elasticsearch egress"):
        checks.validate_render(
            "local-dev", "\n---\n".join(checks.yaml.safe_dump(item) for item in items)
        )


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
def test_render_rejects_a_foreign_secret_reference(environment: str) -> None:
    items = rendered_items(environment)
    deployment = next(item for item in items if item["kind"] == "Deployment")
    username = next(
        item
        for item in deployment["spec"]["template"]["spec"]["containers"][0]["env"]
        if item["name"] == "ELASTICSEARCH_USERNAME"
    )
    username["valueFrom"]["secretKeyRef"]["name"] = (
        f"{environment}-policy-search-other-elasticsearch"
    )

    with pytest.raises(checks.DeploymentError, match="Secret reference"):
        checks.validate_render(environment, checks.yaml.safe_dump_all(items))


@pytest.mark.parametrize(
    ("field", "value"),
    [
        ("ELASTICSEARCH_INDEX", "foreign-index"),
        ("KAFKA_GROUP", "foreign-group"),
        ("KAFKA_REGISTERED_TOPIC", "foreign-topic"),
    ],
)
def test_render_rejects_noncanonical_state_coordinates(field: str, value: str) -> None:
    items = rendered_items()
    config = next(item for item in items if item["kind"] == "ConfigMap")
    config["data"][field] = value

    with pytest.raises(checks.DeploymentError, match="runtime budgets"):
        checks.validate_render("local-dev", checks.yaml.safe_dump_all(items))


def test_render_rejects_wrong_kafka_egress() -> None:
    items = rendered_items()
    policy = next(item for item in items if item["kind"] == "NetworkPolicy")
    policy["spec"]["egress"][-1]["ports"][0]["port"] = 9092

    with pytest.raises(checks.DeploymentError, match="Kafka egress"):
        checks.validate_render("local-dev", checks.yaml.safe_dump_all(items))


def test_render_rejects_missing_network_policy() -> None:
    items = [item for item in rendered_items() if item["kind"] != "NetworkPolicy"]
    with pytest.raises(checks.DeploymentError, match="required resource kind"):
        checks.validate_render(
            "local-dev", "\n---\n".join(checks.yaml.safe_dump(item) for item in items)
        )


@pytest.mark.parametrize(
    ("kind", "field", "value", "message"),
    [
        ("Service", "type", "NodePort", "exposure"),
        ("ConfigMap", "HTTP_ADDR", "127.0.0.1:8080", "runtime budgets"),
    ],
)
def test_render_rejects_weakened_service_or_runtime_boundary(
    kind: str, field: str, value: str, message: str
) -> None:
    items = rendered_items()
    item = next(candidate for candidate in items if candidate["kind"] == kind)
    owner = item["data"] if kind == "ConfigMap" else item["spec"]
    owner[field] = value
    with pytest.raises(checks.DeploymentError, match=message):
        checks.validate_render(
            "local-dev", "\n---\n".join(checks.yaml.safe_dump(candidate) for candidate in items)
        )


def test_render_rejects_weakened_termination_budget() -> None:
    items = rendered_items()
    deployment = next(item for item in items if item["kind"] == "Deployment")
    deployment["spec"]["template"]["spec"]["terminationGracePeriodSeconds"] = 5
    with pytest.raises(checks.DeploymentError, match="termination grace"):
        checks.validate_render(
            "local-dev", "\n---\n".join(checks.yaml.safe_dump(item) for item in items)
        )


def test_image_source_guard_rejects_mismatched_revision() -> None:
    target = Mock(configuration={"mode": "direct"}, environment="local-dev")
    with (
        patch.dict(os.environ, {"DOCKER": "docker"}, clear=True),
        patch.object(
            checks,
            "run",
            return_value='[{"Config":{"Labels":{"org.opencontainers.image.revision":"ffffffffffffffffffffffffffffffffffffffff"}}}]',
        ),
    ):
        with pytest.raises(checks.DeploymentError, match="source revision"):
            checks.secret_and_image(
                target, "insurance-hub-policy-search-api:1.0.0-local.123456789abc"
            )


def test_qa_preflight_accepts_staged_registry_image_without_local_inspection() -> None:
    # given
    target = Mock(configuration={"mode": "flux"}, environment="qa")
    command = Mock()

    # when
    with patch.object(checks, "run", command):
        checks.secret_and_image(
            target,
            "ghcr.io/igor-baiborodine/insurance-hub/policy-search-api:1.0.0@sha256:" + "a" * 64,
        )

    # then
    command.assert_not_called()


def test_qa_preflight_rejects_unreleased_registry_image() -> None:
    # given
    target = Mock(configuration={"mode": "flux"}, environment="qa")

    # when / then
    with pytest.raises(checks.DeploymentError, match="image tag differs"):
        checks.secret_and_image(
            target, "ghcr.io/igor-baiborodine/insurance-hub/policy-search-api:latest"
        )


@pytest.mark.parametrize(
    ("image", "accepted"),
    [
        (
            "ghcr.io/igor-baiborodine/insurance-hub/policy-search-api:1.27.305@sha256:" + "a" * 64,
            True,
        ),
        ("ghcr.io/igor-baiborodine/insurance-hub/policy-search-api:1.27.305", False),
        (
            "ghcr.io/igor-baiborodine/insurance-hub/policy-search-api:2.0.0@sha256:" + "a" * 64,
            False,
        ),
        ("ghcr.io/igor-baiborodine/insurance-hub/policy-search-api:1.2.3-rc.1", False),
        ("ghcr.io/igor-baiborodine/insurance-hub/policy-search-api:latest", False),
    ],
)
def test_qa_render_image_guard_accepts_release_owner_semver(image: str, accepted: bool) -> None:
    # when
    actual = checks.staged_image_matches("qa", image)

    # then
    assert actual is accepted


def test_release_preparation_writes_the_pinned_bundle(tmp_path) -> None:
    # given the committed Policy Search QA overlay, bundle and release catalog entry.
    catalog = tmp_path / "scripts/go/service/catalog.json"
    catalog.parent.mkdir(parents=True)
    shutil.copy2(checks.ROOT / "scripts/go/service/catalog.json", catalog)
    for relative in (
        "k8s/apps/svc/policy-search/base",
        "k8s/overlays/qa/svc/policy-search",
        "k8s/flux/qa/releases/policy-search",
    ):
        shutil.copytree(checks.ROOT / relative, tmp_path / relative)
    overlay = tmp_path / "k8s/overlays/qa/svc/policy-search/kustomization.yaml"
    committed = overlay.read_bytes()
    bundle = tmp_path / "k8s/flux/qa/releases/policy-search/release.yaml"

    # when
    paths = release_owner.prepare_release(
        tmp_path,
        "policy-search",
        "igor-baiborodine/insurance-hub",
        "1.27.305",
        "a" * 40,
        "sha256:" + "b" * 64,
    )

    # then only the bundle changes: one source and the stable API owner without a prerequisite
    assert paths == [bundle]
    assert overlay.read_bytes() == committed
    source, api = list(yaml.safe_load_all(bundle.read_text()))
    assert source["spec"]["ref"] == {"commit": "a" * 40}
    assert api["metadata"]["name"] == "qa-policy-search-api"
    assert api["spec"]["sourceRef"]["name"] == source["metadata"]["name"]
    assert "dependsOn" not in api["spec"]
    assert api["spec"]["images"][0]["newTag"] == "1.27.305"
    assert api["spec"]["images"][0]["digest"] == "sha256:" + "b" * 64
    assert api["spec"]["postBuild"]["substitute"] == {
        "POLICY_SEARCH_SERVICE_VERSION": "git-aaaaaaaaaaaa"
    }
    # and the substituted render satisfies the QA render contract.
    rendered = checks.run(
        [os.environ.get("KUBECTL", "kubectl"), "kustomize", str(overlay.parent)]
    ).replace(checks.RELEASE_VERSION, "git-aaaaaaaaaaaa")
    items = checks.validate_render("qa", rendered)
    config = next(item for item in items if item["kind"] == "ConfigMap")
    assert config["data"]["SERVICE_VERSION"] == "git-aaaaaaaaaaaa"
    assert config["data"]["ELASTICSEARCH_INDEX"] == "policy-views"
    assert config["data"]["EVENT_WORKERS_ENABLED"] == "true"


def test_live_state_accepts_api_server_normalized_resources() -> None:
    # given API server output with omitted empty lists and explicit defaults.
    items = rendered_items()
    actual = {(item["kind"].lower(), item["metadata"]["name"]): deepcopy(item) for item in items}
    policy = next(item for item in items if item["kind"] == "NetworkPolicy")
    deployment = next(item for item in items if item["kind"] == "Deployment")
    live_pod = actual[("deployment", deployment["metadata"]["name"])]["spec"]["template"]["spec"]
    live_pod["serviceAccountName"] = "default"
    for probe_name in ("startupProbe", "livenessProbe", "readinessProbe"):
        live_pod["containers"][0][probe_name]["successThreshold"] = 1
    target = object.__new__(checks.Target)
    target.deployment = deployment["metadata"]["name"]
    target.configuration = {"mode": "direct"}
    target.json = Mock(side_effect=lambda _, kind, name, _ignore: actual[(kind, name)])

    # when live state is compared to the rendered contract.
    with patch.dict(os.environ, {}, clear=True):
        # then normalization preserves semantic equality.
        target.live(items, require_deployment=True)

        # given a security-relevant selector differs after normalization.
        actual[("networkpolicy", policy["metadata"]["name"])]["spec"]["ingress"][0]["from"][0][
            "podSelector"
        ]["matchLabels"][checks.BUSINESS_CLIENT_LABEL] = "false"

        # when / then the live-state guard still rejects the drift.
        with pytest.raises(checks.DeploymentError, match="differs from rendered policy"):
            target.live(items, require_deployment=True)


def test_qa_live_state_accepts_required_ca_volume_and_rejects_drift() -> None:
    # given the QA render and an identical live resource inventory.
    items = rendered_items("qa")
    deployment = next(item for item in items if item["kind"] == "Deployment")
    actual = {(item["kind"].lower(), item["metadata"]["name"]): deepcopy(item) for item in items}
    target = object.__new__(checks.Target)
    target.deployment = deployment["metadata"]["name"]
    target.configuration = {"mode": "flux"}

    def live_json(_operation, kind, *arguments):
        if kind == "pods":
            return {"items": []}
        return actual[(kind, arguments[0])]

    target.json = Mock(side_effect=live_json)

    # when live state is checked before rollout digest verification.
    with patch.dict(os.environ, {}, clear=True):
        # then the exact required CA volume passes.
        target.live(items, require_deployment=False)

        # given the mounted Secret drifts from the rendered contract.
        actual[("deployment", deployment["metadata"]["name"])]["spec"]["template"]["spec"][
            "volumes"
        ][0]["secret"]["secretName"] = "foreign-ca"

        # when / then the live-state guard rejects the drift.
        with pytest.raises(checks.DeploymentError, match="pod security settings differ"):
            target.live(items, require_deployment=False)


@pytest.mark.parametrize(
    ("expected", "image_id", "message"),
    [
        (
            "sha256:" + "a" * 64,
            "ghcr.io/igor-baiborodine/insurance-hub/policy-search-api@sha256:" + "a" * 64,
            "",
        ),
        (
            "sha256:" + "a" * 64,
            "ghcr.io/igor-baiborodine/insurance-hub/policy-search-api@sha256:" + "b" * 64,
            "image digest differs",
        ),
        (
            "",
            "ghcr.io/igor-baiborodine/insurance-hub/policy-search-api@sha256:" + "a" * 64,
            "DEPLOY_IMAGE_DIGEST is required",
        ),
    ],
)
def test_qa_live_state_requires_running_pod_digest(
    expected: str, image_id: str, message: str
) -> None:
    # given a ready QA Pod selected by the rendered Deployment.
    items = rendered_items()
    deployment = next(item for item in items if item["kind"] == "Deployment")
    actual = {(item["kind"].lower(), item["metadata"]["name"]): deepcopy(item) for item in items}
    pod = {
        "metadata": {"name": "qa-policy-search-api-abc"},
        "status": {
            "phase": "Running",
            "conditions": [{"type": "Ready", "status": "True"}],
            "containerStatuses": [
                {"name": "policy-search-api", "imageID": image_id},
            ],
        },
    }

    def live_json(_operation, kind, *arguments):
        if kind == "pods":
            return {"items": [pod]}
        return actual[(kind, arguments[0])]

    target = object.__new__(checks.Target)
    target.deployment = deployment["metadata"]["name"]
    target.configuration = {"mode": "flux"}
    target.json = Mock(side_effect=live_json)
    environment = {"DEPLOY_IMAGE_DIGEST": expected} if expected else {}

    # when / then live verification checks the runtime-resolved image identity.
    with patch.dict(os.environ, environment, clear=True):
        if message:
            with pytest.raises(checks.DeploymentError, match=message):
                target.live(items, require_deployment=True)
        else:
            target.live(items, require_deployment=True)
            target.json.assert_any_call(
                "get",
                "pods",
                "-l",
                "app.kubernetes.io/component=api,app.kubernetes.io/name=policy-search-api",
            )


def test_live_state_rejects_stale_deployment_after_rollout() -> None:
    # given
    items = rendered_items()
    deployment = next(item for item in items if item["kind"] == "Deployment")
    actual = {(item["kind"].lower(), item["metadata"]["name"]): deepcopy(item) for item in items}
    actual[("deployment", deployment["metadata"]["name"])]["spec"]["template"]["spec"][
        "containers"
    ][0]["image"] = "insurance-hub-policy-search-api:1.0.0-local.ffffffffffff"
    target = object.__new__(checks.Target)
    target.deployment = deployment["metadata"]["name"]
    target.configuration = {"mode": "direct"}
    target.json = Mock(side_effect=lambda _, kind, name, _ignore: actual[(kind, name)])

    # when / then
    with (
        patch.dict(os.environ, {}, clear=True),
        pytest.raises(checks.DeploymentError, match="image differs"),
    ):
        target.live(items, require_deployment=True)


def test_live_state_allows_version_label_enrollment_only_before_rollout() -> None:
    # given a previously accepted Deployment that predates the required source-version labels.
    items = rendered_items()
    deployment = next(item for item in items if item["kind"] == "Deployment")
    config = next(item for item in items if item["kind"] == "ConfigMap")
    version = "git-123456789abc"
    deployment["metadata"].setdefault("labels", {})["app.kubernetes.io/version"] = version
    deployment["spec"]["template"]["metadata"].setdefault("labels", {})[
        "app.kubernetes.io/version"
    ] = version
    config["data"]["SERVICE_VERSION"] = version
    actual = {(item["kind"].lower(), item["metadata"]["name"]): deepcopy(item) for item in items}
    live_deployment = actual[("deployment", deployment["metadata"]["name"])]
    live_deployment["metadata"]["labels"].pop("app.kubernetes.io/version")
    live_deployment["spec"]["template"]["metadata"]["labels"].pop("app.kubernetes.io/version")
    target = object.__new__(checks.Target)
    target.deployment = deployment["metadata"]["name"]
    target.configuration = {"mode": "direct"}
    target.json = Mock(side_effect=lambda _, kind, name, _ignore: actual[(kind, name)])

    with patch.dict(os.environ, {}, clear=True):
        # when / then the missing labels may be repaired, but cannot pass post-rollout status.
        target.live(items, require_deployment=False)
        with pytest.raises(checks.DeploymentError, match="version identity differs"):
            target.live(items, require_deployment=True)


def test_live_state_allows_container_identity_enrollment_only_before_rollout() -> None:
    # given the previously accepted container name and otherwise identical desired state.
    items = rendered_items()
    deployment = next(item for item in items if item["kind"] == "Deployment")
    actual = {(item["kind"].lower(), item["metadata"]["name"]): deepcopy(item) for item in items}
    live_deployment = actual[("deployment", deployment["metadata"]["name"])]
    live_deployment["spec"]["template"]["spec"]["containers"][0]["name"] = "policy-search-service"
    target = object.__new__(checks.Target)
    target.deployment = deployment["metadata"]["name"]
    target.configuration = {"mode": "direct"}
    target.json = Mock(side_effect=lambda _, kind, name, _ignore: actual[(kind, name)])

    with patch.dict(os.environ, {}, clear=True):
        # when / then the old name may be repaired, but cannot pass post-rollout status.
        target.live(items, require_deployment=False)
        with pytest.raises(checks.DeploymentError, match="container name differs"):
            target.live(items, require_deployment=True)


def test_live_state_allows_generated_config_transition_only_before_rollout() -> None:
    # given the prior generated ConfigMap reference and otherwise identical desired state.
    items = rendered_items()
    deployment = next(item for item in items if item["kind"] == "Deployment")
    actual = {(item["kind"].lower(), item["metadata"]["name"]): deepcopy(item) for item in items}
    live_deployment = actual[("deployment", deployment["metadata"]["name"])]
    live_deployment["spec"]["template"]["spec"]["containers"][0]["envFrom"][0]["configMapRef"][
        "name"
    ] = "local-dev-policy-search-config-aaaaaaaaaa"
    target = object.__new__(checks.Target)
    target.deployment = deployment["metadata"]["name"]
    target.configuration = {"mode": "direct"}
    target.json = Mock(side_effect=lambda _, kind, name, _ignore: actual[(kind, name)])

    with patch.dict(os.environ, {}, clear=True):
        # when / then only the generated name may transition before the rollout.
        target.live(items, require_deployment=False)
        with pytest.raises(checks.DeploymentError, match="container envFrom differs"):
            target.live(items, require_deployment=True)


def test_live_state_allows_environment_label_enrollment_only_before_rollout() -> None:
    # given a previously accepted Pod template that predates the QA discovery label.
    items = rendered_items()
    deployment = next(item for item in items if item["kind"] == "Deployment")
    deployment["spec"]["template"]["metadata"].setdefault("labels", {})["environment"] = "qa"
    actual = {(item["kind"].lower(), item["metadata"]["name"]): deepcopy(item) for item in items}
    live_deployment = actual[("deployment", deployment["metadata"]["name"])]
    live_deployment["spec"]["template"]["metadata"]["labels"].pop("environment")
    target = object.__new__(checks.Target)
    target.deployment = deployment["metadata"]["name"]
    target.configuration = {"mode": "direct"}
    target.json = Mock(side_effect=lambda _, kind, name, _ignore: actual[(kind, name)])

    with patch.dict(os.environ, {}, clear=True):
        # when / then the missing label may be repaired, but cannot pass post-rollout status.
        target.live(items, require_deployment=False)
        with pytest.raises(checks.DeploymentError, match="pod identity differs"):
            target.live(items, require_deployment=True)


def test_live_state_accepts_declared_predecessor_only_before_rollout() -> None:
    # given
    items = rendered_items()
    deployment = next(item for item in items if item["kind"] == "Deployment")
    config = next(item for item in items if item["kind"] == "ConfigMap")
    desired_image = "insurance-hub-policy-search-api:1.0.0-local.123456789abc"
    previous_image = "insurance-hub-policy-search-api:1.0.0-local.abcdef123456"
    deployment["metadata"].setdefault("labels", {})["app.kubernetes.io/version"] = (
        "git-123456789abc"
    )
    deployment["spec"]["template"]["metadata"].setdefault("labels", {})[
        "app.kubernetes.io/version"
    ] = "git-123456789abc"
    deployment["spec"]["template"]["spec"]["containers"][0]["image"] = desired_image
    config["data"]["SERVICE_VERSION"] = "git-123456789abc"
    actual = {(item["kind"].lower(), item["metadata"]["name"]): deepcopy(item) for item in items}
    live_deployment = actual[("deployment", deployment["metadata"]["name"])]
    live_deployment["metadata"]["labels"]["app.kubernetes.io/version"] = "git-abcdef123456"
    live_deployment["spec"]["template"]["metadata"]["labels"]["app.kubernetes.io/version"] = (
        "git-abcdef123456"
    )
    live_deployment["spec"]["template"]["spec"]["containers"][0]["image"] = previous_image
    actual[("configmap", config["metadata"]["name"])]["data"]["SERVICE_VERSION"] = (
        "git-abcdef123456"
    )
    target = object.__new__(checks.Target)
    target.deployment = deployment["metadata"]["name"]
    target.configuration = {"mode": "direct"}
    target.json = Mock(side_effect=lambda _, kind, name, _ignore: actual[(kind, name)])

    with patch.dict(os.environ, {"DEPLOY_PREVIOUS_IMAGE_REF": previous_image}, clear=True):
        # when / then the declared predecessor is accepted only before apply.
        target.live(items, require_deployment=False)

        # when / then post-rollout verification requires the desired state.
        with pytest.raises(checks.DeploymentError, match="differs from rendered configuration"):
            target.live(items, require_deployment=True)


def test_live_state_accepts_changed_environment_and_egress_only_before_rollout() -> None:
    items = rendered_items()
    deployment = next(item for item in items if item["kind"] == "Deployment")
    policy = next(item for item in items if item["kind"] == "NetworkPolicy")
    actual = {(item["kind"].lower(), item["metadata"]["name"]): deepcopy(item) for item in items}
    target = object.__new__(checks.Target)
    target.deployment = deployment["metadata"]["name"]
    target.configuration = {"mode": "direct"}
    target.json = Mock(side_effect=lambda _, kind, name, _ignore: actual[(kind, name)])
    previous_image = "insurance-hub-policy-search-api:1.0.0-local.abcdef123456"
    container = actual[("deployment", deployment["metadata"]["name"])]["spec"]["template"]["spec"][
        "containers"
    ][0]
    container["image"] = previous_image
    container["env"] = [item for item in container["env"] if item["name"] == "SERVICE_INSTANCE_ID"]
    template = actual[("deployment", deployment["metadata"]["name"])]["spec"]["template"]
    template["spec"]["volumes"] = []

    with patch.dict(os.environ, {"DEPLOY_PREVIOUS_IMAGE_REF": previous_image}, clear=True):
        # the replacement may change the Secret references and volumes; only the result is verified.
        target.live(items, require_deployment=False)
        container["image"] = deployment["spec"]["template"]["spec"]["containers"][0]["image"]
        with pytest.raises(checks.DeploymentError, match="pod security settings differ"):
            target.live(items, require_deployment=True)
        template["spec"]["volumes"] = deployment["spec"]["template"]["spec"]["volumes"]
        with pytest.raises(checks.DeploymentError, match="container env differs"):
            target.live(items, require_deployment=True)

    container["image"] = previous_image
    container["env"] = deployment["spec"]["template"]["spec"]["containers"][0]["env"]
    actual[("networkpolicy", policy["metadata"]["name"])]["spec"].pop("egress")
    with patch.dict(os.environ, {"DEPLOY_PREVIOUS_IMAGE_REF": previous_image}, clear=True):
        # the replacement applies the rendered policy; only the result is verified.
        target.live(items, require_deployment=False)
        container["image"] = deployment["spec"]["template"]["spec"]["containers"][0]["image"]
        with pytest.raises(checks.DeploymentError, match="NetworkPolicy/.+ differs"):
            target.live(items, require_deployment=True)


def test_live_state_accepts_spec_changes_only_before_replacement() -> None:
    # given the previous manifests: no Service instance label, no common template labels,
    # a gRPC Service port, gRPC ingress and 2s probe timeouts.
    items = rendered_items()
    deployment = next(item for item in items if item["kind"] == "Deployment")
    policy = next(item for item in items if item["kind"] == "NetworkPolicy")
    actual = {(item["kind"].lower(), item["metadata"]["name"]): deepcopy(item) for item in items}
    service = actual[("service", "local-dev-policy-search-api")]
    service["metadata"]["labels"].pop("app.kubernetes.io/instance")
    service["spec"]["ports"].append(
        {"name": "grpc", "port": 9090, "targetPort": "grpc", "protocol": "TCP"}
    )
    actual[("networkpolicy", policy["metadata"]["name"])]["spec"]["ingress"][0]["ports"].append(
        {"port": 9090, "protocol": "TCP"}
    )
    live_policy = actual[("networkpolicy", policy["metadata"]["name"])]
    live_policy["metadata"]["labels"].pop("app.kubernetes.io/name")
    template = actual[("deployment", deployment["metadata"]["name"])]["spec"]["template"]
    template["metadata"]["labels"].pop("app.kubernetes.io/part-of")
    template["spec"]["containers"][0]["readinessProbe"]["timeoutSeconds"] = 2
    target = object.__new__(checks.Target)
    target.deployment = deployment["metadata"]["name"]
    target.configuration = {"mode": "direct"}
    target.json = Mock(side_effect=lambda _, kind, name, _ignore: actual[(kind, name)])

    with patch.dict(os.environ, {}, clear=True):
        # when / then the replacement may change them, but status requires the new contract.
        target.live(items, require_deployment=False)
        with pytest.raises(checks.DeploymentError, match="identity differs"):
            target.live(items, require_deployment=True)
        service["metadata"]["labels"]["app.kubernetes.io/instance"] = (
            "insurance-hub-policy-search-api"
        )
        with pytest.raises(checks.DeploymentError, match="drift or external exposure"):
            target.live(items, require_deployment=True)

        # given same-name objects owned by another component or environment.
        service["metadata"]["labels"]["app.kubernetes.io/name"] = "foreign-api"

        # when / then ownership is still required before replacement.
        with pytest.raises(checks.DeploymentError, match="identity differs"):
            target.live(items, require_deployment=False)
        service["metadata"]["labels"]["app.kubernetes.io/name"] = "policy-search-api"
        live_policy["metadata"]["labels"].pop("environment")
        with pytest.raises(checks.DeploymentError, match="NetworkPolicy/.+ identity differs"):
            target.live(items, require_deployment=False)


def test_deploy_rejects_foreign_same_name_resource_before_apply() -> None:
    # given
    items = rendered_items()
    deployment = next(item for item in items if item["kind"] == "Deployment")
    actual = {(item["kind"].lower(), item["metadata"]["name"]): deepcopy(item) for item in items}
    actual[("deployment", deployment["metadata"]["name"])]["metadata"]["labels"][
        "app.kubernetes.io/name"
    ] = "foreign-policy-search"
    target = object.__new__(checks.Target)
    target.service = "policy-search"
    target.environment = "local-dev"
    target.deployment = deployment["metadata"]["name"]
    target.configuration = {"mode": "direct"}
    target.coordinates = Mock()
    target.rendered = Mock(return_value=("rendered", items, "image"))
    target.json = Mock(side_effect=lambda _, kind, name, _ignore: actual[(kind, name)])

    # when / then
    with (
        patch.dict(os.environ, {}, clear=True),
        patch.object(checks, "Target", return_value=target),
        patch.object(checks, "check_render"),
        patch.object(checks, "secret_and_image"),
        patch.object(lifecycle, "apply") as apply,
        pytest.raises(checks.DeploymentError, match="identity differs"),
    ):
        lifecycle.execute(checks, ["deploy"])

    # then
    apply.assert_not_called()


def test_cli_preserves_interrupt_status() -> None:
    for requested, expected in ((signal.SIGINT, 130), (signal.SIGTERM, 143)):

        def interrupted(_argv=None, selected=requested):
            os.kill(os.getpid(), selected)
            return 0

        with patch.object(deployment, "main", interrupted):
            assert deployment.cli([]) == expected


def test_cli_maps_port_forward_startup_failure(capsys: pytest.CaptureFixture[str]) -> None:
    # given
    target = Mock()
    target.business = "policy-search-api"
    target.management = "policy-search-management"
    target.context = "kind-local-dev-insurance-hub"
    target.namespace = "local-dev-all"
    target.kubectl_binary = "kubectl"
    owned = Mock()
    owned.process.poll.return_value = 1
    owned.diagnostics.return_value = "controlled failure"

    # when
    with (
        patch.object(tooling_contracts.OwnedProcess, "start", return_value=owned),
        patch.object(deployment, "main", side_effect=lambda _argv: checks.verify(target, [])),
    ):
        status = deployment.cli([])

    # then
    assert status == 1
    owned.close.assert_called_once_with()
    assert capsys.readouterr().err == (
        "policy-search-deployment: port-forward stopped early: controlled failure\n"
    )


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
@pytest.mark.parametrize(
    "wiring",
    [
        None,
        {"name": "SERVICE_INSTANCE_ID", "value": "fixed-instance"},
        {
            "name": "SERVICE_INSTANCE_ID",
            "valueFrom": {"fieldRef": {"apiVersion": "v1", "fieldPath": "metadata.name"}},
        },
    ],
)
def test_render_requires_the_pod_uid_instance(environment: str, wiring: dict | None) -> None:
    # given: the rendered overlay with the instance missing or not taken from the Pod UID
    items = rendered_items(environment)
    deployment = next(item for item in items if item["kind"] == "Deployment")
    container = deployment["spec"]["template"]["spec"]["containers"][0]
    container["env"] = [item for item in container["env"] if item["name"] != "SERVICE_INSTANCE_ID"]
    if wiring is not None:
        container["env"].append(wiring)

    # when / then
    with pytest.raises(
        checks.DeploymentError, match="SERVICE_INSTANCE_ID must come from the Pod UID"
    ):
        checks.validate_render(environment, checks.yaml.safe_dump_all(items))


def identity_target(logs: str, pod_uid: str = "0f1e2d3c-4b5a-4968-8776-655443322110") -> Mock:
    target = Mock()
    target.environment = "qa"
    target.deployment = "qa-policy-search-api"
    target.json.return_value = {
        "items": [{"metadata": {"name": "qa-policy-search-api-abc", "uid": pod_uid}}]
    }
    target.kubectl.return_value = logs
    return target


def startup_record(**changes: str) -> str:
    record = {
        "msg": "service started",
        "service_name": "policy-search-service",
        "service_namespace": "insurance-hub",
        "service_version": "git-4079e433eff3",
        "service_instance_id": "0f1e2d3c-4b5a-4968-8776-655443322110",
        "deployment_environment_name": "qa",
        "service_implementation": "go",
    }
    return checks.json.dumps(record | changes)


def identity_items() -> list[dict]:
    items = rendered_items("qa")
    next(item for item in items if item["kind"] == "ConfigMap")["data"]["SERVICE_VERSION"] = (
        "git-4079e433eff3"
    )
    return items


def test_live_identity_accepts_the_startup_record_of_the_running_pod() -> None:
    # given: a Pod whose startup record carries its UID and the deployed version
    target = identity_target("not json\n" + startup_record() + "\n")

    # when
    identity = checks.verify_runtime_identity(target, identity_items())

    # then
    assert identity["service_instance_id"] == "0f1e2d3c-4b5a-4968-8776-655443322110"
    assert identity["service_version"] == "git-4079e433eff3"
    target.kubectl.assert_called_once_with(
        "logs", "pod/qa-policy-search-api-abc", "-c", "policy-search-api"
    )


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
