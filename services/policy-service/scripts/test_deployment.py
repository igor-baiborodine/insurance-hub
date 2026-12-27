"""Policy render, release, target, and disposable deployment checks."""

from __future__ import annotations

import copy
import json
import os
import shutil
import uuid
from pathlib import Path

import pytest
import yaml

# isort: split
from scripts.go.service import release
from scripts.go.service.deployment import DeploymentError, apply

# isort: split
import deployment as policy

QA = Path("k8s/overlays/qa/svc")
SMOKE_LABEL = "insurance-hub.io/policy-disposable"


def test_wrong_target_is_rejected_before_access(monkeypatch: pytest.MonkeyPatch) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "qa")
    monkeypatch.setenv("DEPLOY_CONTEXT", "kind-local-dev-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "qa-svc")
    monkeypatch.setattr(policy, "run", lambda *_args, **_kwargs: pytest.fail("unexpected access"))

    # when / then
    with pytest.raises(DeploymentError, match="coordinates"):
        policy.Target()


@pytest.mark.parametrize("defect", ["wrong selector", "extra service port", "overbroad ingress"])
def test_render_rejects_access_or_selector_defects(defect: str) -> None:
    # given
    items = policy.validate_render("qa", policy.render("qa"))
    if defect == "wrong selector":
        items["Service"]["spec"]["selector"] = {"app.kubernetes.io/name": "other-api"}
    elif defect == "extra service port":
        items["Service"]["spec"]["ports"].append(
            {"name": "grpc", "port": 9090, "targetPort": "grpc", "protocol": "TCP"}
        )
    else:
        del items["NetworkPolicy"]["spec"]["ingress"][0]["from"][0]["podSelector"]

    # when / then
    with pytest.raises(DeploymentError):
        policy.validate_render("qa", yaml.safe_dump_all(items.values()))


def test_local_egress_rejects_broad_dns() -> None:
    # given
    items = policy.validate_render("local-dev", policy.render("local-dev"))
    dns = items["NetworkPolicy"]["spec"]["egress"][0]
    del dns["to"][0]["podSelector"]

    # when / then
    with pytest.raises(DeploymentError, match="NetworkPolicy"):
        policy.validate_render("local-dev", yaml.safe_dump_all(items.values()))


def without_database(items: dict[str, dict]) -> dict[str, dict]:
    """Remove local-dev database wiring for a namespace that has no Policy database."""
    pod = items["Deployment"]["spec"]["template"]["spec"]
    container = pod["containers"][0]
    container["env"] = [item for item in container["env"] if item["name"] != "POLICY_DATABASE_URL"]
    container["volumeMounts"] = [
        item for item in container["volumeMounts"] if item["name"] != "postgres-ca"
    ]
    pod["volumes"] = [item for item in pod["volumes"] if item["name"] != "postgres-ca"]
    for key in policy.DATABASE_CONFIG:
        items["ConfigMap"]["data"].pop(key)
    items["NetworkPolicy"]["spec"]["egress"] = items["NetworkPolicy"]["spec"]["egress"][:1]
    return items


@pytest.mark.parametrize(
    "defect", ["migrator credential", "extra mount", "missing database egress"]
)
def test_local_render_mounts_only_the_writer_database_path(defect: str) -> None:
    # given
    items = policy.validate_render("local-dev", policy.render("local-dev"))
    pod = items["Deployment"]["spec"]["template"]["spec"]
    if defect == "migrator credential":
        pod["volumes"][0]["secret"]["secretName"] = "local-dev-policy-postgres-migrator-creds"
    elif defect == "extra mount":
        pod["containers"][0]["volumeMounts"].append({"name": "admin", "mountPath": "/admin"})
    else:
        items["NetworkPolicy"]["spec"]["egress"] = [
            rule
            for rule in items["NetworkPolicy"]["spec"]["egress"]
            if rule["ports"] != [{"port": policy.DATABASE_PORT, "protocol": "TCP"}]
        ]

    # when / then
    with pytest.raises(DeploymentError):
        policy.validate_render("local-dev", yaml.safe_dump_all(items.values()))


@pytest.mark.parametrize(
    "environment,pull_policy", [("local-dev", "Never"), ("qa", "IfNotPresent")]
)
def test_render_follows_the_common_conventions(environment: str, pull_policy: str) -> None:
    # given / when
    items = policy.validate_render(environment, policy.render(environment))

    # then
    config_name = items["ConfigMap"]["metadata"]["name"]
    assert config_name.startswith(f"{environment}-policy-config-")
    assert len(config_name) == len(f"{environment}-policy-config-") + 10
    template = items["Deployment"]["spec"]["template"]
    container = template["spec"]["containers"][0]
    assert container["envFrom"] == [{"configMapRef": {"name": config_name}}]
    assert container["imagePullPolicy"] == pull_policy
    assert {
        container[probe]["timeoutSeconds"]
        for probe in ("startupProbe", "livenessProbe", "readinessProbe")
    } == {3}
    assert items["ConfigMap"]["data"]["PROBE_TIMEOUT"] == "2s"
    assert template["metadata"]["labels"]["app.kubernetes.io/part-of"] == "insurance-hub"
    assert template["metadata"]["labels"]["environment"] == environment
    assert items["Deployment"]["spec"]["strategy"] == {
        "type": "RollingUpdate",
        "rollingUpdate": {"maxSurge": 1, "maxUnavailable": 0},
    }
    management = items["ManagementService"]
    assert management["metadata"]["name"] == f"{environment}-policy-api-management"
    assert management["spec"]["ports"] == [
        {"name": "management", "port": 8081, "targetPort": "management", "protocol": "TCP"}
    ]


@pytest.mark.parametrize(
    "defect",
    [
        "resolved local version",
        "missing template label",
        "management port",
        "fixed ConfigMap name",
        "probe margin",
        "pull policy",
        "Recreate rollout",
    ],
)
def test_local_render_rejects_common_convention_defects(defect: str) -> None:
    # given
    items = policy.validate_render("local-dev", policy.render("local-dev"))
    deployment = items["Deployment"]
    template = deployment["spec"]["template"]
    container = template["spec"]["containers"][0]
    if defect == "resolved local version":
        items["ConfigMap"]["data"]["SERVICE_VERSION"] = "git-1a2b3c4d5e6f"
        for metadata in (deployment["metadata"], template["metadata"]):
            metadata["labels"][policy.VERSION_LABEL] = "git-1a2b3c4d5e6f"
        container["image"] = "insurance-hub-policy-api:1.0.0-local.1a2b3c4d5e6f"
    elif defect == "missing template label":
        del template["metadata"]["labels"]["app.kubernetes.io/part-of"]
    elif defect == "management port":
        items["ManagementService"]["spec"]["ports"][0]["port"] = 9090
    elif defect == "fixed ConfigMap name":
        items["ConfigMap"]["metadata"]["name"] = "local-dev-policy-config"
        container["envFrom"][0]["configMapRef"]["name"] = "local-dev-policy-config"
    elif defect == "probe margin":
        container["readinessProbe"]["timeoutSeconds"] = 2
    elif defect == "pull policy":
        container["imagePullPolicy"] = "IfNotPresent"
    else:
        deployment["spec"]["strategy"] = {"type": "Recreate"}

    # when / then
    with pytest.raises(DeploymentError):
        policy.validate_render("local-dev", yaml.safe_dump_all(items.values()))


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
@pytest.mark.parametrize(
    "defect", ["wrong topic", "wrong CA Secret", "namespace-wide Kafka egress"]
)
def test_render_scopes_the_policy_kafka_producer(environment: str, defect: str) -> None:
    # given
    items = policy.validate_render(environment, policy.render(environment))
    pod = items["Deployment"]["spec"]["template"]["spec"]
    kafka_egress = next(
        rule
        for rule in items["NetworkPolicy"]["spec"]["egress"]
        if rule["to"][0]
        .get("podSelector", {})
        .get("matchLabels", {})
        .get("strimzi.io/component-type")
        == "kafka"
    )
    if defect == "wrong topic":
        items["ConfigMap"]["data"]["KAFKA_REGISTERED_TOPIC"] = "shared-business-events"
    elif defect == "wrong CA Secret":
        next(volume for volume in pod["volumes"] if volume["name"] == "kafka-ca")["secret"][
            "secretName"
        ] = "unrelated-kafka-ca"
    else:
        del kafka_egress["to"][0]["podSelector"]

    # when / then
    with pytest.raises(DeploymentError):
        policy.validate_render(environment, yaml.safe_dump_all(items.values()))


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
@pytest.mark.parametrize(
    "defect",
    ["namespace-wide provider egress", "provider HTTP port", "missing provider target"],
)
def test_render_allows_only_the_provider_gRPC_identities(environment: str, defect: str) -> None:
    # given
    items = policy.validate_render(environment, policy.render(environment))
    egress = items["NetworkPolicy"]["spec"]["egress"]
    product = next(
        rule
        for rule in egress
        if rule["to"][0]["podSelector"]["matchLabels"].get("app.kubernetes.io/name")
        == "product-api"
    )
    if defect == "namespace-wide provider egress":
        del product["to"][0]["podSelector"]
    elif defect == "provider HTTP port":
        product["ports"] = [{"port": 8080, "protocol": "TCP"}]
    else:
        del items["ConfigMap"]["data"]["PRICING_GRPC_TARGET"]

    # when / then
    with pytest.raises(DeploymentError):
        policy.validate_render(environment, yaml.safe_dump_all(items.values()))


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
def test_service_specific_namespace_is_rejected(
    monkeypatch: pytest.MonkeyPatch, environment: str
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", environment)
    monkeypatch.setenv(
        "DEPLOY_CONTEXT", f"{'kind-' if environment != 'qa' else ''}{environment}-insurance-hub"
    )
    monkeypatch.setenv("DEPLOY_SVC_NS", "policy-specific-namespace")

    # when / then
    with pytest.raises(DeploymentError, match="coordinates"):
        policy.Target()


QA_OWNERSHIP_FILES = (
    "k8s/overlays/qa/svc/kustomization.yaml",
    "k8s/flux/qa/kustomization.yaml",
    "k8s/flux/qa/releases/policy/release.yaml",
)
REGISTRY = "ghcr.io/igor-baiborodine/insurance-hub/policy-api"


def copy_ownership_files(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    for relative in QA_OWNERSHIP_FILES:
        target = tmp_path / relative
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text((policy.ROOT / relative).read_text())
    monkeypatch.setattr(policy, "ROOT", tmp_path)


def test_qa_release_ownership_accepts_the_current_repository_state(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # given
    copy_ownership_files(tmp_path, monkeypatch)

    # when / then
    policy.qa_release_ownership()


@pytest.mark.parametrize("resource", ["./policy", "./policy/legacy"], ids=["go", "nested"])
def test_qa_release_ownership_rejects_shared_activation(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, resource: str
) -> None:
    # given
    copy_ownership_files(tmp_path, monkeypatch)
    path = tmp_path / "k8s/overlays/qa/svc/kustomization.yaml"
    shared = yaml.safe_load(path.read_text())
    shared["resources"].append(resource)
    path.write_text(yaml.safe_dump(shared))

    # when / then
    with pytest.raises(DeploymentError, match="must not activate Policy"):
        policy.qa_release_ownership()


@pytest.mark.parametrize("count", [0, 2], ids=["missing", "duplicate"])
def test_qa_release_ownership_requires_the_bundle_once(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, count: int
) -> None:
    # given
    copy_ownership_files(tmp_path, monkeypatch)
    path = tmp_path / "k8s/flux/qa/kustomization.yaml"
    root = yaml.safe_load(path.read_text())
    root["resources"] = [item for item in root["resources"] if "/policy/" not in item] + [
        "./releases/policy/release.yaml"
    ] * count
    path.write_text(yaml.safe_dump(root))

    # when / then
    with pytest.raises(DeploymentError, match="included exactly once"):
        policy.qa_release_ownership()


def test_qa_release_ownership_rejects_an_api_owner_waiting_for_an_absent_initialization(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # given a bundle whose API owner waits for an initialization owner the bundle does not hold
    copy_ownership_files(tmp_path, monkeypatch)
    path = tmp_path / "k8s/flux/qa/releases/policy/release.yaml"
    documents = list(yaml.safe_load_all(path.read_text()))
    documents[-1]["spec"]["dependsOn"] = [{"name": "qa-policy-init"}]
    path.write_text(yaml.safe_dump_all(documents))

    # when / then
    with pytest.raises(DeploymentError, match="own release initialization"):
        policy.qa_release_ownership()


def pre_initialization_bundle(documents: list[dict]) -> list[dict]:
    """Return a synthetic one-source bundle whose API owner has no initialization prerequisite."""
    [api] = [item for item in documents if item["metadata"]["name"] == "qa-policy-api"]
    [source] = [
        item
        for item in documents
        if item.get("kind") == "GitRepository"
        and item["metadata"]["name"] == api["spec"]["sourceRef"]["name"]
    ]
    api = copy.deepcopy(api)
    api["spec"].pop("dependsOn", None)
    return [copy.deepcopy(source), api]


def api_without_dependency(documents: list[dict]) -> list[dict]:
    for item in documents:
        if item["metadata"]["name"] == "qa-policy-api":
            item["spec"].pop("dependsOn", None)
    return documents


@pytest.mark.parametrize(
    "defect",
    [pre_initialization_bundle, api_without_dependency],
    ids=["pre-initialization-bundle", "initialized-api-without-dependency"],
)
def test_qa_release_ownership_rejects_an_api_owner_without_a_prerequisite(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, defect
) -> None:
    # given a bundle whose API owner does not wait for any initialization
    copy_ownership_files(tmp_path, monkeypatch)
    path = tmp_path / "k8s/flux/qa/releases/policy/release.yaml"
    path.write_text(yaml.safe_dump_all(defect(list(yaml.safe_load_all(path.read_text())))))

    # when / then the API owner must wait for its own release initialization
    with pytest.raises(DeploymentError, match="own release initialization"):
        policy.qa_release_ownership()


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
def test_administration_render_migrates_under_its_egress_policy(environment: str) -> None:
    # given
    text = policy.render_administration(environment)

    # when
    job = policy.validate_administration(environment, text)

    # then the Job runs only the migrator, and its policy allows only DNS and Policy PostgreSQL
    [migrate] = job["spec"]["template"]["spec"]["containers"]
    assert migrate["command"] == ["/policy-migrate"]
    network = next(item for item in yaml.safe_load_all(text) if item.get("kind") == "NetworkPolicy")
    peers = [rule["to"][0]["podSelector"]["matchLabels"] for rule in network["spec"]["egress"]]
    assert peers == [{"k8s-app": "kube-dns"}, {"cnpg.io/cluster": f"{environment}-postgres-policy"}]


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
        "insurance-hub-policy-api:unconfigured"
    )


def missing_policy(documents: list[dict]) -> None:
    documents.pop()


@pytest.mark.parametrize(
    ("defect", "message"),
    [
        (foreign_target, "Secret binding"),
        (foreign_database, "only DNS and the Policy PostgreSQL cluster"),
        (broad_egress, "only DNS and the Policy PostgreSQL cluster"),
        (unconfigured_image, "unconfigured"),
        (missing_policy, "only DNS and the Policy PostgreSQL cluster"),
    ],
    ids=["foreign-target", "foreign-database", "broad-egress", "unconfigured", "no-policy"],
)
def test_administration_render_rejects_access_defects(defect, message: str) -> None:
    # given
    documents = list(yaml.safe_load_all(policy.render_administration("local-dev")))
    assert [item["kind"] for item in documents] == ["Job", "NetworkPolicy"]
    defect(documents)

    # when / then
    with pytest.raises(DeploymentError, match=message):
        policy.validate_administration("local-dev", yaml.safe_dump_all(documents))


MIGRATED_STATE = {
    "accessMatches": True,
    "credentials": {"go_policy_migrator": "present", "go_policy_writer": "present"},
    "databaseCompatible": True,
    "kafkaCA": "matches",
    "marker": "matches",
    "migrated": True,
    "roles": ["go_policy_migrator", "go_policy_writer"],
    "targetSecret": "present",
    "statementTimeouts": {"go_policy_writer": "2s"},
}


@pytest.mark.parametrize(
    "change",
    [{}, {"migrated": False}, {"marker": "differs"}, {"unexpected": True}],
    ids=["migrated", "unmigrated", "foreign-marker", "unexpected-state"],
)
def test_initialization_completes_only_on_the_migrated_enrolled_target(
    monkeypatch: pytest.MonkeyPatch, change: dict
) -> None:
    # given the read-only resource actions after the Job
    actions: list[str] = []

    def resource_action(_target, action: str) -> str:
        actions.append(action)
        return json.dumps({**MIGRATED_STATE, **change}) if action == "inspect" else "verified"

    monkeypatch.setattr(policy, "resource_action", resource_action)

    # when / then
    if change:
        with pytest.raises(DeploymentError):
            policy.initialization_complete(object())
    else:
        policy.initialization_complete(object())
    assert actions == ["verify", "inspect"]


def test_qa_render_accepts_the_committed_variable_and_pinned_release_forms() -> None:
    # given the committed overlay and the two forms a pinned release renders
    committed = policy.render("qa")
    substituted = committed.replace(policy.RELEASE_VERSION, "git-9ed677a580f8")
    pinned = substituted.replace(
        f"{REGISTRY}:git-9ed677a580f8", f"{REGISTRY}:1.6.3@sha256:{'e' * 64}"
    )
    placeholder = committed.replace(policy.RELEASE_VERSION, policy.PLACEHOLDER)
    variable_with_release_image = committed.replace(
        f"{REGISTRY}:{policy.RELEASE_VERSION}", f"{REGISTRY}:1.6.3"
    )
    other_version = substituted.replace(
        f"{REGISTRY}:git-9ed677a580f8", f"{REGISTRY}:git-aaaaaaaaaaaa"
    )

    # when / then
    assert f"{REGISTRY}:{policy.RELEASE_VERSION}" in committed
    for release_render in (committed, substituted, pinned):
        policy.validate_render("qa", release_render)
    for release_render in (placeholder, other_version, variable_with_release_image):
        with pytest.raises(DeploymentError, match="digest-pinned release"):
            policy.validate_render("qa", release_render)


def test_qa_rendered_uses_the_pinned_release_configuration(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # given a QA status that selects the reviewed digest-pinned release
    revision = "9ed677a580f8" + "a" * 28
    image = f"{REGISTRY}:1.6.3@sha256:{'b' * 64}"
    committed = policy.render("qa")
    pinned = Path("/pinned/k8s/overlays/qa/svc/policy")
    calls: list[list[str]] = []
    monkeypatch.setenv("DEPLOY_ENV", "qa")
    monkeypatch.setenv("DEPLOY_CONTEXT", "qa-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "qa-svc")
    monkeypatch.setenv("DEPLOY_IMAGE_SOURCE_REVISION", revision)
    monkeypatch.setenv("DEPLOY_IMAGE_REF", image)
    target = policy.Target()

    def release_render(selected_target: object, render: object) -> str:
        assert selected_target is target
        with monkeypatch.context() as scoped:
            scoped.setattr(policy, "run", lambda arguments: calls.append(arguments) or committed)
            assert render(pinned) == committed
        return committed.replace(policy.RELEASE_VERSION, "git-" + revision[:12])

    monkeypatch.setattr(policy.lifecycle, "release_render", release_render)
    monkeypatch.setattr(policy.lifecycle, "release_image", lambda _target: image)

    # when
    _, items, selected = target.rendered()

    # then the pinned overlay is rendered with Policy's own kustomize call
    assert calls == [[os.environ.get("KUBECTL", "kubectl"), "kustomize", str(pinned)]]
    assert selected == image
    assert items["Deployment"]["spec"]["template"]["spec"]["containers"][0]["image"] == image
    assert items["ConfigMap"]["data"]["SERVICE_VERSION"] == "git-" + revision[:12]
    # and a different reviewed image, a mutable reference or another source is rejected
    monkeypatch.setattr(
        policy.lifecycle, "release_image", lambda _target: image.replace("b" * 64, "c" * 64)
    )
    with pytest.raises(DeploymentError, match="differs from the reviewed"):
        target.rendered()
    monkeypatch.setattr(policy.lifecycle, "release_image", lambda _target: image)
    monkeypatch.setenv("DEPLOY_IMAGE_REF", f"{REGISTRY}:1.6.3")
    with pytest.raises(DeploymentError, match="immutable reviewed QA image"):
        target.rendered()
    monkeypatch.setenv("DEPLOY_IMAGE_REF", image)
    monkeypatch.setenv("DEPLOY_IMAGE_SOURCE_REVISION", "c" * 40)
    with pytest.raises(DeploymentError, match="release version differs"):
        target.rendered()


@pytest.mark.parametrize("revision_matches", [True, False])
def test_qa_image_requires_published_digest_and_matching_oci_labels(
    monkeypatch: pytest.MonkeyPatch, revision_matches: bool
) -> None:
    # given
    revision = "a" * 40
    digest = "sha256:" + "b" * 64
    monkeypatch.setenv("DEPLOY_ENV", "qa")
    monkeypatch.setenv("DEPLOY_CONTEXT", "qa-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "qa-svc")
    monkeypatch.setenv("DEPLOY_IMAGE_SOURCE_REVISION", revision)
    monkeypatch.setenv("DEPLOY_IMAGE_DIGEST", digest)
    target = policy.Target()
    registry = target.record["registryImage"]

    def inspect(arguments: list[str]) -> str:
        assert arguments[1:] == ["image", "inspect", f"{registry}@{digest}"]
        return json.dumps(
            [
                {
                    "RepoDigests": [f"{registry}@{digest}"],
                    "Config": {
                        "Labels": {
                            "org.opencontainers.image.revision": revision
                            if revision_matches
                            else "c" * 40,
                            "org.opencontainers.image.version": "git-" + revision[:12],
                        }
                    },
                }
            ]
        )

    monkeypatch.setattr(policy, "run", inspect)

    # when / then
    if revision_matches:
        assert policy.image_id(target, f"{registry}:1.0.0@{digest}") == digest
    else:
        with pytest.raises(DeploymentError, match="OCI labels"):
            policy.image_id(target, f"{registry}:1.0.0@{digest}")


def test_qa_rejects_desired_state_without_publication_digest(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "qa")
    monkeypatch.setenv("DEPLOY_CONTEXT", "qa-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "qa-svc")
    monkeypatch.setenv("DEPLOY_IMAGE_DIGEST", "sha256:" + "b" * 64)
    target = policy.Target()
    registry = target.record["registryImage"]
    items = policy.validate_render("qa", policy.render("qa"))
    monkeypatch.setattr(policy, "run", lambda *_args, **_kwargs: pytest.fail("unexpected access"))
    items["ConfigMap"]["data"]["SERVICE_VERSION"] = "git-0123456789ab"
    deployment = items["Deployment"]
    template = deployment["spec"]["template"]
    for metadata in (deployment["metadata"], template["metadata"]):
        metadata["labels"][policy.VERSION_LABEL] = "git-0123456789ab"
    template["spec"]["containers"][0]["image"] = f"{registry}:1.0.0"

    # when / then
    with pytest.raises(DeploymentError, match="digest-pinned release"):
        policy.validate_render("qa", yaml.safe_dump_all(items.values()))
    with pytest.raises(DeploymentError, match="not pinned to the publication digest"):
        policy.image_id(target, f"{registry}:1.0.0@sha256:" + "c" * 64)


def test_qa_requires_exact_flux_inventory(monkeypatch: pytest.MonkeyPatch) -> None:
    # given
    revision = "a" * 40
    monkeypatch.setenv("DEPLOY_ENV", "qa")
    monkeypatch.setenv("DEPLOY_CONTEXT", "qa-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "qa-svc")
    monkeypatch.setenv("DEPLOY_SOURCE_REVISION", revision)
    target = policy.Target()
    items = policy.validate_render("qa", policy.render("qa"))
    config_name = items["ConfigMap"]["metadata"]["name"]
    entries = [
        {"id": "qa-svc_qa-policy-api_apps_Deployment", "v": "v1"},
        {"id": "qa-svc_qa-policy-api__Service", "v": "v1"},
        {"id": "qa-svc_qa-policy-api-management__Service", "v": "v1"},
        {"id": "qa-svc_qa-policy-api_networking.k8s.io_NetworkPolicy", "v": "v1"},
        {"id": f"qa-svc_{config_name}__ConfigMap", "v": "v1"},
    ]

    def owner(*args: str) -> dict:
        assert args == ("get", "kustomization", "qa-policy-api", "-n", "flux-system")
        return {
            "status": {
                "conditions": [{"type": "Ready", "status": "True"}],
                "lastAppliedRevision": f"sha1:{revision}",
                "inventory": {"entries": entries},
            }
        }

    monkeypatch.setattr(target, "json", owner)

    # when / then
    target.verify_flux_inventory(items)
    entries.pop()
    with pytest.raises(DeploymentError, match="does not own"):
        target.verify_flux_inventory(items)


def test_release_prepares_the_pinned_bundle(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # given
    source = policy.ROOT
    for relative in ("k8s/apps", "k8s/overlays/qa", "k8s/flux/qa/releases/policy"):
        shutil.copytree(source / relative, tmp_path / relative)
    for relative in (
        "scripts/go/service/catalog.json",
        "services/policy-service/Dockerfile",
        "services/policy-service/internal/administration/migrations/00001_policy.sql",
        "k8s/flux/qa/kustomization.yaml",
    ):
        target = tmp_path / relative
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(source / relative, target)
    repository = "igor-baiborodine/insurance-hub"
    sha = "0123456789ab" + "c" * 28
    bundle = tmp_path / "k8s/flux/qa/releases/policy/release.yaml"
    # Start from a synthetic pre-initialization bundle, independent of the committed one.
    bundle.write_text(
        yaml.safe_dump_all(pre_initialization_bundle(list(yaml.safe_load_all(bundle.read_text()))))
    )
    overlay = tmp_path / QA / "policy/kustomization.yaml"
    before = bundle.read_bytes()
    committed = overlay.read_bytes()
    selection = release.select_service(["services/policy-service/Dockerfile"], tmp_path, repository)
    assert selection.service == "policy"
    with pytest.raises(release.ReleaseSelectionError, match="digest"):
        release.prepare_release(tmp_path, "policy", repository, "1.0.0", sha, "unpublished")
    assert bundle.read_bytes() == before

    # when
    paths = release.prepare_release(
        tmp_path, "policy", repository, "1.0.0", sha, "sha256:" + "d" * 64
    )

    # then only the bundle changes: one source, its initialization and the API waiting for it
    assert paths == [bundle]
    assert overlay.read_bytes() == committed
    source_owner, initialize, api = list(yaml.safe_load_all(bundle.read_text()))
    assert source_owner["spec"]["ref"] == {"commit": sha}
    assert initialize["metadata"]["name"].startswith("qa-policy-init-")
    assert initialize["spec"]["path"] == "./k8s/overlays/qa/svc/policy/administration"
    assert initialize["spec"]["sourceRef"]["name"] == source_owner["metadata"]["name"]
    assert initialize["spec"]["images"] == api["spec"]["images"]
    assert api["metadata"]["name"] == "qa-policy-api"
    assert api["spec"]["sourceRef"]["name"] == source_owner["metadata"]["name"]
    assert api["spec"]["dependsOn"] == [{"name": initialize["metadata"]["name"]}]
    assert api["spec"]["path"] == "./k8s/overlays/qa/svc/policy"
    assert api["spec"]["postBuild"]["substitute"] == {"POLICY_SERVICE_VERSION": "git-0123456789ab"}
    assert api["spec"]["images"][0]["newTag"] == "1.0.0"
    assert api["spec"]["images"][0]["digest"] == "sha256:" + "d" * 64
    monkeypatch.setattr(policy, "ROOT", tmp_path)
    policy.qa_release_ownership()
    rendered = policy.render("qa").replace(policy.RELEASE_VERSION, "git-0123456789ab")
    items = policy.validate_render("qa", rendered)
    assert items["ConfigMap"]["data"]["SERVICE_VERSION"] == "git-0123456789ab"


def test_denial_cleanup_preserves_primary_error(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "local-dev")
    monkeypatch.setenv("DEPLOY_CONTEXT", "kind-local-dev-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "local-dev-all")
    target = policy.Target()
    reads = iter(({}, {"metadata": {"labels": {}}}))

    def create(*_args: str, **_kwargs: object) -> str:
        raise DeploymentError("probe creation failed")

    monkeypatch.setattr(target, "json", lambda *_args: next(reads))
    monkeypatch.setattr(target, "kubectl", create)

    # when / then
    with pytest.raises(DeploymentError, match="probe creation failed"):
        policy.verify_denial(target, {"status": {"podIP": "192.0.2.10"}})
    assert "cleanup failed: Policy denial probe ownership differs" in capsys.readouterr().err


@pytest.mark.parametrize("denied_output", [True, False])
def test_provider_access_requires_identity_allow_and_ordinary_denial(
    monkeypatch: pytest.MonkeyPatch, denied_output: bool
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "local-dev")
    monkeypatch.setenv("DEPLOY_CONTEXT", "kind-local-dev-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "local-dev-all")
    target = policy.Target()
    items = policy.validate_render("local-dev", policy.render("local-dev"))
    addresses = [
        "local-dev-product-api.local-dev-all.svc.cluster.local:9090",
        "local-dev-pricing-api.local-dev-all.svc.cluster.local:9090",
    ]
    probes: list[tuple[str, list[str], dict | None]] = []

    def probe(_target: object, name: str, _description: str, args: list[str], labels=None):
        probes.append((name, args[1:], labels))
        verb = "allowed" if labels else ("denied" if denied_output else "reached")
        return [f"{verb} {address}" for address in addresses]

    monkeypatch.setattr(policy, "run_probe", probe)

    # when / then
    if denied_output:
        policy.verify_provider_access(target, items)
    else:
        with pytest.raises(DeploymentError, match="unrelated workload reaches a provider"):
            policy.verify_provider_access(target, items)
    assert probes[0] == (
        "policy-provider-allowed",
        addresses,
        {
            "app.kubernetes.io/name": "policy-api",
            "app.kubernetes.io/component": "api",
            "environment": "local-dev",
        },
    )
    assert probes[1][:2] == ("policy-provider-denied", addresses) and probes[1][2] is None


@pytest.mark.parametrize("denied_output", [True, False])
def test_policy_http_requires_gateway_identity_and_ordinary_denial(
    monkeypatch: pytest.MonkeyPatch, denied_output: bool
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "local-dev")
    monkeypatch.setenv("DEPLOY_CONTEXT", "kind-local-dev-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "local-dev-all")
    target = policy.Target()
    address = "local-dev-policy-api:80"
    probes: list[tuple[str, list[str], dict | None]] = []

    def probe(_target: object, name: str, _description: str, args: list[str], labels=None):
        probes.append((name, args[1:], labels))
        verb = "allowed" if labels else ("denied" if denied_output else "reached")
        return [f"{verb} {address}"]

    monkeypatch.setattr(policy, "run_probe", probe)

    # when / then
    if denied_output:
        policy.verify_business_access(target)
    else:
        with pytest.raises(DeploymentError, match="unrelated workload reaches Policy HTTP"):
            policy.verify_business_access(target)
    assert probes[0] == (
        "policy-gateway-allowed",
        [address],
        policy.gateway_selector("local-dev"),
    )
    assert probes[1] == ("policy-http-denied", [address], None)


@pytest.mark.parametrize("management", [True, False])
def test_requested_route_supports_shared_runner_hook(
    monkeypatch: pytest.MonkeyPatch, management: bool
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "local-dev")
    monkeypatch.setenv("DEPLOY_CONTEXT", "kind-local-dev-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "local-dev-all")
    target = policy.Target()
    names = [target.deployment, *([f"{target.deployment}-management"] if management else [])]
    monkeypatch.setattr(
        target,
        "json",
        lambda *_args, **_kwargs: {
            "items": [
                {"metadata": {"name": name}, "spec": {"selector": dict(policy.SELECTOR)}}
                for name in names
            ]
        },
    )
    target.template_labels = dict(policy.SELECTOR)

    # when / then
    policy.check_requested_route(target, required=False)
    if management:
        policy.check_requested_route(target)
    else:
        with pytest.raises(DeploymentError, match="management Services"):
            policy.check_requested_route(target)


def test_denial_probe_waits_for_network_policy_convergence(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "local-dev")
    monkeypatch.setenv("DEPLOY_CONTEXT", "kind-local-dev-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "local-dev-all")
    target = policy.Target()
    created: dict = {}
    deleted: list[str] = []

    def kubectl(*args: str, input_text: str | None = None, **_kwargs: object) -> str:
        if args[0] == "create":
            created.update(json.loads(input_text or "{}"))
        elif args[0] == "delete":
            deleted.append(args[2])
        return "\n".join(f"Policy port {port} denied" for port in policy.PORTS.values())

    def read(*args: str, **_kwargs: object) -> dict:
        if not created or "--ignore-not-found" not in args:
            return {"status": {"phase": "Succeeded"}} if created else {}
        return {"metadata": created["metadata"]}

    monkeypatch.setattr(target, "kubectl", kubectl)
    monkeypatch.setattr(target, "json", read)

    # when
    policy.verify_denial(target, {"status": {"podIP": "192.0.2.10"}})

    # then
    script = created["spec"]["containers"][0]["args"][0]
    assert script.startswith(f"sleep {policy.NETWORK_POLICY_CONVERGENCE_SECONDS}; ")
    assert "Established connection" in script
    assert created["spec"]["containers"][0]["args"][-3:] == ["8080", "9090", "8081"]
    assert deleted == ["policy-access-denied"]


@pytest.mark.parametrize("extra_endpoint", [False, True])
def test_go_service_selects_only_the_ready_go_pod(
    monkeypatch: pytest.MonkeyPatch, extra_endpoint: bool
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "qa")
    monkeypatch.setenv("DEPLOY_CONTEXT", "qa-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "qa-svc")
    target = policy.Target()
    endpoints = [{"conditions": {"ready": True}, "targetRef": {"kind": "Pod", "name": "go-0"}}]
    if extra_endpoint:
        endpoints.append(
            {"conditions": {"ready": True}, "targetRef": {"kind": "Pod", "name": "other-0"}}
        )

    services: list[str] = []

    def read(*args: str, **_kwargs: object) -> dict:
        if args[:2] == ("get", "endpointslices"):
            assert args[2] == "-l"
            services.append(args[3])
            return {"items": [{"endpoints": endpoints}]}
        assert args == ("get", "pod", "go-0")
        return {"metadata": {"labels": policy.SELECTOR}}

    monkeypatch.setattr(target, "json", read)
    go_pod = {"metadata": {"name": "go-0"}}

    # when / then
    if extra_endpoint:
        with pytest.raises(DeploymentError, match="ready endpoints differ"):
            policy.verify_go_service(target, go_pod)
    else:
        policy.verify_go_service(target, go_pod)
        assert services == [
            "kubernetes.io/service-name=qa-policy-api",
            "kubernetes.io/service-name=qa-policy-api-management",
        ]


@pytest.mark.parametrize(
    ("database", "logged", "accepted"),
    [(False, False, True), (True, True, True), (True, False, False)],
    ids=["no-database", "database-ready", "database-unverified"],
)
def test_workload_verification_checks_database_readiness(
    monkeypatch: pytest.MonkeyPatch, database: bool, logged: bool, accepted: bool
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "local-dev")
    monkeypatch.setenv("DEPLOY_CONTEXT", "kind-local-dev-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "local-dev-all")
    monkeypatch.setenv("DEPLOY_DENIAL_PROBE", "0")
    target = policy.Target()
    target.namespace = "policy-smoke-0123456789ab"
    items = policy.validate_render("local-dev", policy.render("local-dev"))
    if not database:
        items = without_database(items)
    items["ConfigMap"]["data"]["SERVICE_VERSION"] = "git-0123456789ab"
    pod = {"metadata": {"name": "go-0", "uid": "uid-0"}}
    started = {
        "msg": "service started",
        "service_name": "policy-service",
        "service_namespace": "insurance-hub",
        "service_version": "git-0123456789ab",
        "service_instance_id": "uid-0",
        "deployment_environment_name": "local-dev",
        "service_implementation": "go",
    }

    class Forward:
        def __init__(self, spec: object, **_kwargs: object) -> None:
            self.port = spec.remote_port

        def __enter__(self) -> int:
            return self.port

        def __exit__(self, *_args: object) -> None:
            return None

    def answer(port: int, path: str, payload: bytes | None = None) -> tuple[int, bytes]:
        if path == "/offers" and payload == b"{}":
            return 400, b'{"code":3,"message":"invalid request","details":[]}'
        return 200, b"live\n" if path == "/livez" else b"ready\n"

    monkeypatch.setattr(target, "live", lambda *_args, **_kwargs: pod)
    ready = {"msg": "policy database ready", "database_role": "go_policy_writer"}
    logs = "\n".join(json.dumps(record) for record in [started, *([ready] if logged else [])])
    monkeypatch.setattr(target, "kubectl", lambda *_args, **_kwargs: logs)
    monkeypatch.setattr(
        target, "json", lambda *_args, **_kwargs: pytest.fail("unexpected Kubernetes lookup")
    )
    monkeypatch.setattr(policy, "OwnedPortForward", Forward)
    monkeypatch.setattr(policy, "response", answer)
    monkeypatch.setattr(policy, "verify_direct_rpc", lambda *_args: None)
    verified_pods = []
    monkeypatch.setattr(
        policy, "verify_go_service", lambda _target, value: verified_pods.append(value)
    )

    if not accepted:
        # when / then
        with pytest.raises(DeploymentError, match="writer database connection"):
            policy.verify_workload(target, items)
        return

    # when
    workload = policy.verify_workload(target, items)
    policy.verify(target, items)

    # then
    assert workload == pod
    assert verified_pods == [pod]


@pytest.mark.parametrize(
    "output",
    [
        "PASS\n",
        json.dumps({"Action": "pass", "Test": policy.DIRECT_RPC_SMOKE}),
        "\n".join(
            json.dumps({"Action": action, "Test": "TestRenamedDirectRPC"})
            for action in ("run", "pass")
        ),
    ],
    ids=["no-json", "missing-run", "renamed"],
)
def test_direct_rpc_smoke_requires_named_test_to_pass(output: str) -> None:
    with pytest.raises(DeploymentError, match="did not execute and pass exactly once"):
        policy.validate_direct_rpc_output(output)


@pytest.mark.parametrize("error, status", [(KeyboardInterrupt, 130), (policy.Terminated, 143)])
def test_cli_signal_exit_status(
    monkeypatch: pytest.MonkeyPatch, error: type[KeyboardInterrupt], status: int
) -> None:
    # given
    def interrupted() -> int:
        raise error

    monkeypatch.setattr(policy, "main", interrupted)

    # when / then
    assert policy.cli() == status


def test_stop_uses_remaining_poll_budget(monkeypatch: pytest.MonkeyPatch) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "local-dev")
    monkeypatch.setenv("DEPLOY_CONTEXT", "kind-local-dev-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "local-dev-all")
    target = policy.Target()
    time_values = iter((100.0, 185.0))
    monkeypatch.setattr(policy.time, "monotonic", lambda: next(time_values))
    monkeypatch.setattr(target, "live", lambda *_args, **_kwargs: {})
    scale_timeouts: list[float] = []
    poll_timeouts: list[float] = []

    def scale(*_args: str, timeout: float) -> None:
        scale_timeouts.append(timeout)

    def poll(*_args: str, timeout: float) -> dict:
        poll_timeouts.append(timeout)
        return {"metadata": {"generation": 1}, "status": {"observedGeneration": 1}}

    monkeypatch.setattr(target, "kubectl", scale)
    monkeypatch.setattr(target, "json", poll)

    # when
    policy.stop(target, {})

    # then
    assert scale_timeouts == [65]
    assert poll_timeouts == [5]


@pytest.mark.integration
def test_policy_in_owned_disposable_kind_namespace(monkeypatch: pytest.MonkeyPatch) -> None:
    # given

    monkeypatch.setenv("DEPLOY_ENV", "local-dev")
    monkeypatch.setenv("DEPLOY_CONTEXT", "kind-local-dev-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "local-dev-all")
    target = policy.Target()
    require = policy.require
    require(
        target.configuration["kindCluster"] == "local-dev-insurance-hub"
        and target.context == "kind-local-dev-insurance-hub",
        "unexpected disposable cluster",
    )
    image = os.environ.get("DEPLOY_IMAGE_REF", "")
    policy.image_id(target, image)
    require(
        target.configuration["kindCluster"] in policy.run(["kind", "get", "clusters"]).split(),
        "configured Kind cluster is missing",
    )
    _, items, selected = target.rendered()
    require(selected == image, "disposable image differs")
    writer_secret_name = f"{target.environment}-policy-postgres-writer-creds"
    source_secret = target.json("get", "secret", writer_secret_name)
    secret_data = source_secret.get("data")
    require(
        source_secret.get("type") == "Opaque"
        and isinstance(secret_data, dict)
        and set(secret_data) == {"database-url", "ca.crt"},
        "disposable smoke requires the exact Policy writer Secret",
    )
    kafka_secret_name = f"{target.environment}-policy-kafka-ca"
    source_kafka_secret = target.json("get", "secret", kafka_secret_name)
    kafka_secret_data = source_kafka_secret.get("data")
    require(
        source_kafka_secret.get("type") == "Opaque"
        and isinstance(kafka_secret_data, dict)
        and set(kafka_secret_data) == {"ca.crt"},
        "disposable smoke requires the exact Policy Kafka CA Secret",
    )
    token = uuid.uuid4().hex[:12]
    target.namespace = f"policy-smoke-{token}"
    namespace = {
        "apiVersion": "v1",
        "kind": "Namespace",
        "metadata": {"name": target.namespace, "labels": {SMOKE_LABEL: token}},
    }
    # The writer and public Kafka CA Secrets are copied into the owned namespace and removed with
    # it. The workload only runs its read-only readiness query; the invalid-offer probes write
    # nothing. The fully qualified broker name preserves the ordinary cluster while DNS originates
    # in the disposable namespace.
    writer_secret = {
        "apiVersion": "v1",
        "kind": "Secret",
        "metadata": {"name": writer_secret_name, "namespace": target.namespace},
        "type": "Opaque",
        "data": secret_data,
    }
    kafka_secret = {
        "apiVersion": "v1",
        "kind": "Secret",
        "metadata": {"name": kafka_secret_name, "namespace": target.namespace},
        "type": "Opaque",
        "data": kafka_secret_data,
    }
    for item in items.values():
        item["metadata"]["namespace"] = target.namespace
    ingress_peer = items["NetworkPolicy"]["spec"]["ingress"][0]["from"][0]
    ingress_peer["namespaceSelector"]["matchLabels"]["kubernetes.io/metadata.name"] = (
        target.namespace
    )
    items["ConfigMap"]["data"]["KAFKA_BROKERS"] = (
        "local-dev-kafka-kafka-bootstrap.local-dev-all.svc:9093"
    )

    try:
        # when
        target.kubectl("create", "-f", "-", input_text=json.dumps(namespace))
        target.kubectl("create", "-f", "-", input_text=json.dumps(writer_secret))
        target.kubectl("create", "-f", "-", input_text=json.dumps(kafka_secret))
        policy.run(
            ["kind", "load", "docker-image", image, "--name", target.configuration["kindCluster"]],
            timeout=120,
        )
        apply(target, yaml.safe_dump_all(items.values()), "insurance-hub-policy-smoke")
        policy.rollout(target)

        # then
        # Provider ingress policy intentionally trusts only the real environment namespace.
        # This disposable namespace qualifies Policy's own HTTP allow/deny boundary; the direct
        # environment verification still owns provider access checks.
        monkeypatch.setenv("DEPLOY_DENIAL_PROBE", "0")
        pod = policy.verify_workload(target, items)
        policy.verify_go_service(target, pod)
        policy.verify_denial(target, pod)
        policy.verify_business_access(target)
        policy.stop(target, items)
        assert target.json("get", "deployment", target.deployment)["spec"]["replicas"] == 0
    finally:
        actual = target.json("get", "namespace", target.namespace, "--ignore-not-found")
        if actual:
            require(
                actual["metadata"]["labels"].get(SMOKE_LABEL) == token,
                "disposable namespace ownership differs",
            )
            target.kubectl("delete", "namespace", target.namespace, "--timeout=100s", timeout=110)
            assert not target.json("get", "namespace", target.namespace, "--ignore-not-found")
            print(f"Removed disposable namespace {target.namespace}")
