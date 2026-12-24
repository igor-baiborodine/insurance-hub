"""Tests for generic Go release selection and QA semantic-tag updates."""

from __future__ import annotations

import hashlib
import json
import subprocess
from pathlib import Path

import pytest
import yaml

import release

REPOSITORY = "igor-baiborodine/insurance-hub"
SOURCE_COMMIT = "6c4669c81d3a" + "a" * 28
IMAGE_DIGEST = "sha256:" + "b" * 64
NEXT_SOURCE_COMMIT = "c" * 40


def create_service(
    root: Path,
    service: str,
    *,
    qa_entry: bool = True,
    environment: str = "qa",
    initialization: bool = False,
    bundle: bool | None = None,
) -> None:
    module = root / "services" / f"{service}-service"
    module.mkdir(parents=True, exist_ok=True)
    (module / "Dockerfile").write_text("FROM scratch\n")
    overlay = root / "k8s" / "overlays" / environment / "svc" / service
    overlay.mkdir(parents=True, exist_ok=True)
    image = service if qa_entry else "other"
    (overlay / "kustomization.yaml").write_text(
        "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nimages:\n"
        f"  - name: insurance-hub-{image}-api\n    newName: ghcr.io/{REPOSITORY}/{image}-api\n"
        "    newTag: sha-unpublished\n"
    )
    target = {
        "mode": "flux",
        "context": environment + "-cluster",
        "namespace": environment + "-apps",
        "dataNamespace": environment + "-data",
        "overlay": str(overlay.relative_to(root)),
        "flux": {
            "namespace": "flux-system",
            "sourcePrefix": environment + "-" + service + "-release",
            "apiName": environment + "-" + service + "-api",
            "sharedSource": "repository",
            "sharedOwner": environment + "-apps",
            "sharedPath": f"./k8s/overlays/{environment}/svc",
            "branch": "main",
            "initializationTimeout": "6m",
            "apiTimeout": "5m",
        },
    }
    record = {
        "modulePath": str(module.relative_to(root)),
        "localImage": f"insurance-hub-{service}-api",
        "registryImage": f"ghcr.io/{REPOSITORY}/{service}-api",
        "releaseTargets": [environment],
        "deploymentTargets": {environment: target},
    }
    if initialization:
        asset = module / "migration.sql"
        asset.write_text("-- independent fixture migration\n")
        record["administration"] = {
            "assets": {"migration": str(asset.relative_to(root))},
            "maxMigrationSeconds": 180,
            "seedSeconds": 60,
            "minimumJobReserveSeconds": 60,
            "jobDeadlineSeconds": 300,
            "migrationContainer": "migrate",
        }
        target["initialization"] = {
            "overlay": str(overlay.relative_to(root)) + "/administration",
            "jobName": environment + "-" + service + "-init",
            "migrationTimeout": "120s",
            "targetRevision": "1",
            "credentialRevision": "1",
            "attempt": 1,
            "waitSeconds": 420,
        }
    if bundle is None:
        bundle = initialization
    if bundle:
        variable = service.upper().replace("-", "_") + "_SERVICE_VERSION"
        target["flux"]["bundle"] = f"k8s/flux/{environment}/releases/{service}/release.yaml"
        target["flux"]["runtimeVersionVariable"] = variable
        (overlay / "kustomization.yaml").write_text(
            (overlay / "kustomization.yaml").read_text()
            + "configMapGenerator:\n"
            + f"  - name: {service}-config\n"
            + "    literals:\n"
            + f"      - SERVICE_VERSION=${{{variable}}}\n"
        )
    path = root / "scripts/go/service/catalog.json"
    path.parent.mkdir(parents=True, exist_ok=True)
    catalog = (
        json.loads(path.read_text()) if path.exists() else {"schemaVersion": 1, "services": {}}
    )
    catalog["services"][service] = record
    path.write_text(json.dumps(catalog))


def configure(root: Path, service: str, environment: str, **changes) -> dict:
    path = root / "scripts/go/service/catalog.json"
    catalog = json.loads(path.read_text())
    record = catalog["services"][service]
    record["deploymentTargets"][environment]["initialization"].update(changes)
    path.write_text(json.dumps(catalog))
    return record


@pytest.mark.parametrize("service", ["product", "claims"])
def test_services_use_the_same_release_convention(tmp_path: Path, service: str) -> None:
    # given
    create_service(tmp_path, service)

    # when
    selected = release.select_service(
        [f"services/{service}-service/internal/app.go"], tmp_path, REPOSITORY
    )

    # then
    assert selected.service == service
    assert selected.module_path == f"services/{service}-service"
    assert selected.registry_image == f"ghcr.io/{REPOSITORY}/{service}-api"


@pytest.mark.parametrize(
    "relative",
    [
        "Dockerfile",
        ".dockerignore",
        "go.mod",
        "go.sum",
        "cmd/server/main.go",
        "cmd/server/assets/defaults.json",
        "gen/example/v1/example.pb.go",
        "internal/application/catalog.go",
        "internal/application/assets/catalog.json",
        "internal/postgres/dbgen/queries.sql.go",
    ],
)
def test_release_input_classifies_image_build_inputs(relative: str) -> None:
    assert release.release_module(f"services/product-service/{relative}") == "product-service"


@pytest.mark.parametrize(
    "relative",
    [
        ".gitignore",
        ".golangci.yml",
        "Makefile",
        "README.md",
        "api/example/v1/example.proto",
        "buf.gen.yaml",
        "buf.lock",
        "buf.yaml",
        "cmd/server/main_test.go",
        "internal/application/catalog_test.go",
        "internal/postgres/sql/queries.sql",
        "internal/testing/fixture.go",
        "local-tooling.json",
        "scripts/local_check.py",
        "sqlc.yaml",
        "testdata/contract-baseline/buf.yaml",
    ],
)
def test_release_input_excludes_non_image_inputs(relative: str) -> None:
    assert release.release_module(f"services/product-service/{relative}") is None


def test_selection_ignores_non_release_changes_in_other_services(tmp_path: Path) -> None:
    # given
    create_service(tmp_path, "product")
    create_service(tmp_path, "claims")

    # when
    selected = release.select_service(
        [
            "services/product-service/internal/application/catalog.go",
            "services/claims-service/README.md",
            "services/claims-service/scripts/local_check.py",
        ],
        tmp_path,
        REPOSITORY,
    )

    # then
    assert selected.service == "product"


@pytest.mark.parametrize(
    "paths",
    [
        [],
        ["services/product-service/Makefile", "services/product-service/README.md"],
        [
            "services/product-service/internal/app.go",
            "services/claims-service/internal/app.go",
        ],
    ],
)
def test_zero_and_multiple_service_selections_fail(tmp_path: Path, paths: list[str]) -> None:
    # given
    create_service(tmp_path, "product")
    create_service(tmp_path, "claims")

    # when / then
    with pytest.raises(release.ReleaseSelectionError):
        release.select_service(paths, tmp_path, REPOSITORY)


def test_missing_standard_qa_entry_fails(tmp_path: Path) -> None:
    # given
    create_service(tmp_path, "product", qa_entry=False)

    # when / then
    with pytest.raises(release.ReleaseSelectionError, match="exactly one"):
        release.select_service(
            ["services/product-service/internal/application/catalog.go"], tmp_path, REPOSITORY
        )


@pytest.mark.parametrize(("service", "environment"), [("product", "qa"), ("claims", "staging")])
@pytest.mark.parametrize("initialization", [False, True])
def test_prepare_respects_target_capabilities(
    tmp_path: Path, service: str, environment: str, initialization: bool
) -> None:
    # given
    create_service(tmp_path, service, environment=environment, initialization=initialization)
    overlay = tmp_path / f"k8s/overlays/{environment}/svc/{service}/kustomization.yaml"
    before = overlay.read_bytes()

    # when
    paths = release.prepare_release(
        tmp_path, service, REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST
    )

    # then
    assert len(paths) == 1
    if not initialization:
        assert paths == [overlay]
        assert "newTag: 1.2.3" in overlay.read_text()
    else:
        assert overlay.read_bytes() == before  # An active owner cannot bypass initialization.
        source, initialize, api = yaml.safe_load_all(paths[0].read_text())
        assert source["spec"]["ref"] == {"commit": SOURCE_COMMIT}
        assert source["metadata"]["name"].startswith(f"{environment}-{service}-release-")
        assert api["spec"]["dependsOn"] == [{"name": initialize["metadata"]["name"]}]
        assert api["metadata"]["name"] == f"{environment}-{service}-api"
        assert api["spec"]["sourceRef"] == initialize["spec"]["sourceRef"]
        assert api["spec"]["images"] == initialize["spec"]["images"]
        assert api["spec"]["images"] == [
            {
                "name": f"insurance-hub-{service}-api",
                "newName": f"ghcr.io/{REPOSITORY}/{service}-api",
                "newTag": "1.2.3",
                "digest": IMAGE_DIGEST,
            }
        ]
        assert (
            initialize["spec"]["path"]
            == f"./k8s/overlays/{environment}/svc/{service}/administration"
        )
        assert initialize["spec"]["postBuild"]["substitute"] == {"MIGRATION_TIMEOUT": "120s"}
        assert api["spec"]["postBuild"]["substitute"] == {
            f"{service.upper()}_SERVICE_VERSION": "git-6c4669c81d3a"
        }
        assert initialize["spec"]["healthChecks"][0]["namespace"] == environment + "-apps"


@pytest.mark.parametrize("source_commit", ["0" * 40, "0" * 12 + "a" * 28])
def test_product_release_rejects_zero_runtime_version(tmp_path: Path, source_commit: str) -> None:
    # given
    create_service(tmp_path, "product", initialization=True)

    # when / then
    with pytest.raises(release.ReleaseSelectionError, match="canonical runtime version"):
        release.prepare_release(
            tmp_path, "product", REPOSITORY, "1.2.3", source_commit, IMAGE_DIGEST
        )


@pytest.mark.parametrize("initialization", [False, True])
def test_bundle_target_requires_its_runtime_version_substitution(
    tmp_path: Path, initialization: bool
) -> None:
    # given an overlay placeholder that no bundle substitution would resolve
    create_service(tmp_path, "product", initialization=initialization, bundle=True)
    catalog_path = tmp_path / "scripts/go/service/catalog.json"
    catalog = json.loads(catalog_path.read_text())
    del catalog["services"]["product"]["deploymentTargets"]["qa"]["flux"]["runtimeVersionVariable"]
    catalog_path.write_text(json.dumps(catalog))

    # when / then
    with pytest.raises(release.ConfigurationError, match="requires runtimeVersionVariable"):
        release.prepare_release(
            tmp_path, "product", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST
        )
    assert not (tmp_path / "k8s/flux").exists()


def test_overlay_release_rejects_an_unresolved_placeholder(tmp_path: Path) -> None:
    # given
    create_service(tmp_path, "chat")
    overlay = tmp_path / "k8s/overlays/qa/svc/chat/kustomization.yaml"
    overlay.write_text(overlay.read_text() + "# ${CHAT_SERVICE_VERSION}\n")
    before = overlay.read_bytes()

    # when / then
    with pytest.raises(release.ReleaseSelectionError, match="unresolved release variable"):
        release.prepare_release(tmp_path, "chat", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST)
    assert overlay.read_bytes() == before


def test_dashboard_release_uses_the_no_initialization_path(tmp_path: Path) -> None:
    # given
    create_service(tmp_path, "dashboard", initialization=False)
    catalog_path = tmp_path / "scripts/go/service/catalog.json"
    catalog = json.loads(catalog_path.read_text())
    record = catalog["services"]["dashboard"]
    overlay = tmp_path / "k8s/overlays/qa/svc/dashboard/kustomization.yaml"

    # when
    selected = release.select_service(
        ["services/dashboard-service/internal/service/echo.go"], tmp_path, REPOSITORY
    )
    paths = release.prepare_release(
        tmp_path, "dashboard", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST
    )

    # then
    assert selected.service == "dashboard"
    assert selected.module_path == "services/dashboard-service"
    assert selected.registry_image == f"ghcr.io/{REPOSITORY}/dashboard-api"
    assert "administration" not in record
    assert "initialization" not in record["deploymentTargets"]["qa"]
    assert paths == [overlay]
    assert "newTag: 1.2.3" in overlay.read_text()


@pytest.mark.parametrize("pin_digest", [False, True])
def test_no_initialization_release_pins_digest_only_when_selected(
    tmp_path: Path, pin_digest: bool
) -> None:
    # given
    create_service(tmp_path, "policy", initialization=False)
    catalog_path = tmp_path / "scripts/go/service/catalog.json"
    catalog = json.loads(catalog_path.read_text())
    if pin_digest:
        catalog["services"]["policy"]["deploymentTargets"]["qa"]["flux"]["pinDigest"] = True
    catalog_path.write_text(json.dumps(catalog))
    overlay = tmp_path / "k8s/overlays/qa/svc/policy/kustomization.yaml"
    release.prepare_release(
        tmp_path, "policy", REPOSITORY, "1.2.2", SOURCE_COMMIT, "sha256:" + "e" * 64
    )

    # when
    release.prepare_release(tmp_path, "policy", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST)

    # then
    image = yaml.safe_load(overlay.read_text())["images"][0]
    expected = {"newTag": "1.2.3", "digest": IMAGE_DIGEST} if pin_digest else {"newTag": "1.2.3"}
    assert {key: image[key] for key in ("newTag", "digest") if key in image} == expected


def test_document_release_updates_identity_without_reactivating_legacy(tmp_path: Path) -> None:
    # given
    create_service(tmp_path, "document", initialization=False)
    catalog_path = tmp_path / "scripts/go/service/catalog.json"
    catalog = json.loads(catalog_path.read_text())
    flux = catalog["services"]["document"]["deploymentTargets"]["qa"]["flux"]
    flux["activationKustomization"] = "k8s/overlays/qa/svc/kustomization.yaml"
    flux["activationResource"] = "./document"
    catalog_path.write_text(json.dumps(catalog))
    parent = tmp_path / "k8s/overlays/qa/svc/kustomization.yaml"
    parent.parent.mkdir(parents=True, exist_ok=True)
    parent.write_text(
        "apiVersion: kustomize.config.k8s.io/v1beta1\n"
        "kind: Kustomization\n"
        "resources:\n"
        "  - ./product\n"
    )
    overlay = tmp_path / "k8s/overlays/qa/svc/document/kustomization.yaml"
    overlay.write_text(
        overlay.read_text()
        + "configMapGenerator:\n"
        + "  - name: document-config\n"
        + "    literals:\n"
        + "      - SERVICE_VERSION=git-111111111111\n"
    )

    # when
    paths = release.prepare_release(
        tmp_path, "document", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST
    )

    # then
    assert paths == [parent, overlay]
    assert "newTag: 1.2.3" in overlay.read_text()
    assert f"SERVICE_VERSION=git-{SOURCE_COMMIT[:12]}" in overlay.read_text()
    assert yaml.safe_load(parent.read_text())["resources"] == [
        "./document",
        "./product",
    ]


def test_document_release_rejects_incomplete_activation_configuration(tmp_path: Path) -> None:
    # given
    create_service(tmp_path, "document", initialization=False)
    catalog_path = tmp_path / "scripts/go/service/catalog.json"
    catalog = json.loads(catalog_path.read_text())
    catalog["services"]["document"]["deploymentTargets"]["qa"]["flux"][
        "activationKustomization"
    ] = "k8s/overlays/qa/svc/kustomization.yaml"
    catalog_path.write_text(json.dumps(catalog))

    # when / then
    with pytest.raises(release.ConfigurationError, match="configured together"):
        release.prepare_release(
            tmp_path, "document", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST
        )


def test_chat_release_uses_generic_selection_activation_and_runtime_identity(
    tmp_path: Path,
) -> None:
    # given
    create_service(tmp_path, "chat", initialization=False)
    catalog_path = tmp_path / "scripts/go/service/catalog.json"
    catalog = json.loads(catalog_path.read_text())
    flux = catalog["services"]["chat"]["deploymentTargets"]["qa"]["flux"]
    flux["activationKustomization"] = "k8s/overlays/qa/svc/kustomization.yaml"
    flux["activationResource"] = "./chat"
    catalog_path.write_text(json.dumps(catalog))
    parent = tmp_path / "k8s/overlays/qa/svc/kustomization.yaml"
    parent.parent.mkdir(parents=True, exist_ok=True)
    parent.write_text(
        "apiVersion: kustomize.config.k8s.io/v1beta1\n"
        "kind: Kustomization\n"
        "resources:\n"
        "  - ./product\n"
    )
    overlay = tmp_path / "k8s/overlays/qa/svc/chat/kustomization.yaml"
    overlay.write_text(
        overlay.read_text()
        + "configMapGenerator:\n"
        + "  - name: chat-config\n"
        + "    literals:\n"
        + "      - SERVICE_VERSION=git-111111111111\n"
    )

    # when
    selected = release.select_service(
        ["services/chat-service/internal/service/service.go"], tmp_path, REPOSITORY
    )
    paths = release.prepare_release(
        tmp_path, "chat", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST
    )

    # then
    assert selected.service == "chat"
    assert selected.module_path == "services/chat-service"
    assert selected.registry_image == f"ghcr.io/{REPOSITORY}/chat-api"
    assert paths == [parent, overlay]
    assert "newTag: 1.2.3" in overlay.read_text()
    assert "SERVICE_VERSION=git-6c4669c81d3a" in overlay.read_text()
    assert yaml.safe_load(parent.read_text())["resources"] == ["./chat", "./product"]


def test_release_leaves_an_already_active_aggregate_unchanged(tmp_path: Path) -> None:
    # given
    create_service(tmp_path, "dashboard", initialization=False)
    catalog_path = tmp_path / "scripts/go/service/catalog.json"
    catalog = json.loads(catalog_path.read_text())
    flux = catalog["services"]["dashboard"]["deploymentTargets"]["qa"]["flux"]
    flux["activationKustomization"] = "k8s/overlays/qa/svc/kustomization.yaml"
    flux["activationResource"] = "./dashboard"
    catalog_path.write_text(json.dumps(catalog))
    parent = tmp_path / "k8s/overlays/qa/svc/kustomization.yaml"
    content = (
        "apiVersion: kustomize.config.k8s.io/v1beta1\n"
        "kind: Kustomization\n"
        "resources:\n"
        "- ./dashboard\n"
        "- ./dashboard/legacy\n"
        "- ./product\n"
    )
    parent.write_text(content)

    # when
    release.prepare_release(tmp_path, "dashboard", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST)

    # then
    assert parent.read_text() == content
    assert not (tmp_path / "k8s/flux").exists()


@pytest.mark.parametrize("source_commit", ["0" * 40, "0" * 12 + "a" * 28])
def test_chat_release_rejects_placeholder_runtime_version(
    tmp_path: Path, source_commit: str
) -> None:
    # given
    create_service(tmp_path, "chat", initialization=False)
    overlay = tmp_path / "k8s/overlays/qa/svc/chat/kustomization.yaml"
    overlay.write_text(
        overlay.read_text()
        + "configMapGenerator:\n"
        + "  - name: chat-config\n"
        + "    literals:\n"
        + "      - SERVICE_VERSION=git-111111111111\n"
    )
    original = overlay.read_text()

    # when / then
    with pytest.raises(release.ReleaseSelectionError, match="canonical runtime version"):
        release.prepare_release(tmp_path, "chat", REPOSITORY, "1.2.3", source_commit, IMAGE_DIGEST)

    # then
    assert overlay.read_text() == original


def test_prepare_updates_optional_runtime_version_with_source_commit(tmp_path: Path) -> None:
    # given
    create_service(tmp_path, "policy-search")
    overlay = tmp_path / "k8s/overlays/qa/svc/policy-search/kustomization.yaml"
    overlay.write_text(
        overlay.read_text()
        + "configMapGenerator:\n"
        + "  - name: policy-search-config\n"
        + "    literals:\n"
        + "      - SERVICE_VERSION=1.0.0\n"
    )

    # when
    release.prepare_release(
        tmp_path, "policy-search", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST
    )

    # then
    rendered = overlay.read_text()
    assert "newTag: 1.2.3" in rendered
    assert "SERVICE_VERSION=git-6c4669c81d3a" in rendered


def test_prepare_retains_prior_release_prerequisites_and_replaces_only_api(
    tmp_path: Path,
) -> None:
    # given
    create_service(tmp_path, "claims", environment="staging", initialization=True)
    [bundle] = release.prepare_release(
        tmp_path, "claims", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST
    )
    initial = list(yaml.safe_load_all(bundle.read_text()))
    initial_source, initial_prerequisite, initial_api = initial

    # when
    release.prepare_release(
        tmp_path, "claims", REPOSITORY, "1.2.4", NEXT_SOURCE_COMMIT, IMAGE_DIGEST
    )

    # then
    documents = list(yaml.safe_load_all(bundle.read_text()))
    assert len(documents) == 5
    assert documents[:2] == [initial_source, initial_prerequisite]
    assert documents[-1]["metadata"]["name"] == initial_api["metadata"]["name"]
    assert documents[-1] != initial_api
    assert documents[-1]["spec"]["dependsOn"] == [{"name": documents[-2]["metadata"]["name"]}]
    assert {
        item["metadata"]["annotations"]["insurance-hub.io/source-revision"]
        for item in documents[:-1]
    } == {SOURCE_COMMIT, NEXT_SOURCE_COMMIT}


def test_prepare_retains_failed_attempt_and_is_idempotent(tmp_path: Path) -> None:
    # given
    create_service(tmp_path, "claims", environment="staging", initialization=True)
    [bundle] = release.prepare_release(
        tmp_path, "claims", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST
    )
    initial = list(yaml.safe_load_all(bundle.read_text()))
    configure(tmp_path, "claims", "staging", attempt=2)

    # when
    release.prepare_release(tmp_path, "claims", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST)
    first_retry = bundle.read_bytes()
    release.prepare_release(tmp_path, "claims", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST)

    # then
    documents = list(yaml.safe_load_all(bundle.read_text()))
    assert bundle.read_bytes() == first_retry
    assert len(documents) == 4
    assert documents[0] == initial[0]
    assert documents[1] == initial[1]
    assert documents[2]["metadata"]["name"].endswith("-a2")
    assert documents[3]["spec"]["dependsOn"] == [{"name": documents[2]["metadata"]["name"]}]


@pytest.mark.parametrize("corruption", ["unmanaged", "missing-source", "missing-api"])
def test_prepare_rejects_corrupt_retained_bundle_without_writing(
    tmp_path: Path, corruption: str
) -> None:
    # given
    create_service(tmp_path, "claims", environment="staging", initialization=True)
    [bundle] = release.prepare_release(
        tmp_path, "claims", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST
    )
    documents = list(yaml.safe_load_all(bundle.read_text()))
    if corruption == "unmanaged":
        documents.insert(
            -1,
            {
                "apiVersion": "v1",
                "kind": "ConfigMap",
                "metadata": {"name": "manual", "namespace": "flux-system"},
            },
        )
    elif corruption == "missing-source":
        documents.pop(0)
    else:
        documents.pop()
    bundle.write_text(yaml.safe_dump_all(documents, explicit_start=True, sort_keys=False))
    before = bundle.read_bytes()

    # when / then
    with pytest.raises(release.ReleaseSelectionError):
        release.prepare_release(
            tmp_path, "claims", REPOSITORY, "1.2.4", NEXT_SOURCE_COMMIT, IMAGE_DIGEST
        )
    assert bundle.read_bytes() == before


def test_release_normalizes_timeout_and_retry_changes_only_attempt(tmp_path: Path) -> None:
    # given
    create_service(tmp_path, "claims", environment="staging", initialization=True)

    def identity():
        return release.service_release(tmp_path, "claims", "staging", SOURCE_COMMIT, IMAGE_DIGEST)

    initial = identity()

    # when / then
    for duration in ("2m", "120000000000ns"):
        configure(tmp_path, "claims", "staging", migrationTimeout=duration)
        assert identity() == initial
    configure(tmp_path, "claims", "staging", attempt=2)
    assert identity() == initial
    configure(tmp_path, "claims", "staging", migrationTimeout="90s")
    assert identity().release_id != initial.release_id


@pytest.mark.parametrize(
    "value", ["", "0s", "-1s", "181s", "forever", "0.0000000001s", "0.5ns0.5ns"]
)
def test_invalid_timeout_fails_before_output(tmp_path: Path, value: str) -> None:
    # given
    create_service(tmp_path, "claims", environment="staging", initialization=True)
    configure(tmp_path, "claims", "staging", migrationTimeout=value)

    # when / then
    with pytest.raises(release.ReleaseSelectionError):
        release.prepare_release(
            tmp_path, "claims", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST
        )
    assert not (tmp_path / "k8s/flux").exists()


def test_combined_job_budget_rejects_valid_maximum_timeout(tmp_path: Path) -> None:
    # given
    create_service(tmp_path, "claims", environment="staging", initialization=True)
    configure(tmp_path, "claims", "staging", migrationTimeout="180s")
    path = tmp_path / "scripts/go/service/catalog.json"
    catalog = json.loads(path.read_text())
    catalog["services"]["claims"]["administration"]["jobDeadlineSeconds"] = 299
    path.write_text(json.dumps(catalog))

    # when / then
    with pytest.raises(
        release.ConfigurationError,
        match="migration, seed and minimum reserve budgets exceed the Job deadline",
    ):
        release.prepare_release(
            tmp_path, "claims", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST
        )
    assert not (tmp_path / "k8s/flux").exists()


def test_normalized_timeout_rejects_combined_job_budget() -> None:
    # given
    policy = {
        "maxMigrationSeconds": 180,
        "seedSeconds": 60,
        "minimumJobReserveSeconds": 60,
        "jobDeadlineSeconds": 299,
    }

    # when / then
    with pytest.raises(
        release.ReleaseSelectionError,
        match="migration, seed and minimum reserve budgets exceed the Job deadline",
    ):
        release.normalized_timeout("180s", policy)


def test_target_validation_precedes_all_writes(tmp_path: Path) -> None:
    # given
    create_service(tmp_path, "claims", environment="staging")
    path = tmp_path / "scripts/go/service/catalog.json"
    catalog = json.loads(path.read_text())
    catalog["services"]["claims"]["releaseTargets"].append("unknown")
    path.write_text(json.dumps(catalog))
    overlay = tmp_path / "k8s/overlays/staging/svc/claims/kustomization.yaml"
    before = overlay.read_bytes()

    # when / then
    with pytest.raises(release.ConfigurationError, match="not registered"):
        release.prepare_release(
            tmp_path, "claims", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST
        )
    assert overlay.read_bytes() == before


def test_collision_rejected_and_read_only_identity_cli(tmp_path: Path, monkeypatch, capsys) -> None:
    # given
    create_service(tmp_path, "claims", environment="staging", initialization=True)
    monkeypatch.setattr(release, "ROOT", tmp_path)
    expected = release.service_release(tmp_path, "claims", "staging", SOURCE_COMMIT, IMAGE_DIGEST)

    # when
    status = release.main(
        [
            "identity",
            "--service=claims",
            "--target=staging",
            f"--source-commit={SOURCE_COMMIT}",
            f"--image-digest={IMAGE_DIGEST}",
        ]
    )

    # then
    assert status == 0
    assert capsys.readouterr().out.strip() == expected.identity_sha256
    assert not (tmp_path / "k8s/flux").exists()
    paths = release.prepare_release(
        tmp_path, "claims", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST
    )
    docs = list(yaml.safe_load_all(paths[0].read_text()))
    docs[0]["metadata"]["annotations"]["insurance-hub.io/release-identity"] = "f" * 64
    paths[0].write_text(yaml.safe_dump_all(docs))
    with pytest.raises(release.ReleaseSelectionError, match="collision"):
        release.prepare_release(
            tmp_path, "claims", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST
        )


def staging_flux(root: Path, change) -> None:
    path = root / "scripts/go/service/catalog.json"
    catalog = json.loads(path.read_text())
    change(catalog["services"]["claims"]["deploymentTargets"]["staging"]["flux"])
    path.write_text(json.dumps(catalog))


def test_catalog_rejects_initialization_without_bundle(tmp_path: Path) -> None:
    # given
    create_service(tmp_path, "claims", environment="staging", initialization=True)
    staging_flux(tmp_path, lambda flux: flux.pop("bundle"))

    # when / then
    with pytest.raises(release.ConfigurationError, match="initialization requires a bundle"):
        release.prepare_release(
            tmp_path, "claims", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST
        )
    assert not (tmp_path / "k8s/flux").exists()


def test_catalog_accepts_bundle_without_initialization(tmp_path: Path) -> None:
    # given
    create_service(tmp_path, "claims", environment="staging", bundle=True)
    bundle = "k8s/flux/staging/releases/claims/release.yaml"

    # when
    target = release.target_record(tmp_path, release.service_record(tmp_path, "claims"), "staging")

    # then
    assert target["flux"]["bundle"] == bundle
    assert "initialization" not in target


def test_catalog_rejects_activated_bundle_target(tmp_path: Path) -> None:
    # given
    create_service(tmp_path, "claims", environment="staging", bundle=True)
    staging_flux(
        tmp_path,
        lambda flux: flux.update(
            activationKustomization="k8s/overlays/staging/svc/kustomization.yaml",
            activationResource="./claims",
        ),
    )

    # when / then
    with pytest.raises(release.ConfigurationError, match="cannot be activated"):
        release.target_record(tmp_path, release.service_record(tmp_path, "claims"), "staging")


def expected_identity(service: str, target: str, source_commit: str) -> str:
    payload = {
        "service": service,
        "target": target,
        "sourceCommit": source_commit,
        "imageDigest": IMAGE_DIGEST,
    }
    return hashlib.sha256(
        json.dumps(payload, sort_keys=True, separators=(",", ":")).encode()
    ).hexdigest()


def test_image_release_writes_a_bundle_without_initialization(tmp_path: Path) -> None:
    # given
    create_service(tmp_path, "chat", bundle=True)
    overlay = tmp_path / "k8s/overlays/qa/svc/chat/kustomization.yaml"
    before = overlay.read_bytes()
    identity = expected_identity("chat", "qa", SOURCE_COMMIT)

    # when
    paths = release.prepare_release(
        tmp_path,
        "chat",
        REPOSITORY,
        "1.2.3",
        SOURCE_COMMIT,
        IMAGE_DIGEST,
        image_revision=lambda reference: SOURCE_COMMIT,
    )

    # then
    assert paths == [tmp_path / "k8s/flux/qa/releases/chat/release.yaml"]
    assert overlay.read_bytes() == before
    source, api = yaml.safe_load_all(paths[0].read_text())
    assert source["kind"] == "GitRepository"
    assert source["metadata"]["name"] == f"qa-chat-release-{identity[:16]}"
    assert source["spec"]["ref"] == {"commit": SOURCE_COMMIT}
    assert api["metadata"]["name"] == "qa-chat-api"
    assert api["spec"]["sourceRef"] == {
        "kind": "GitRepository",
        "name": f"qa-chat-release-{identity[:16]}",
    }
    assert api["spec"]["path"] == "./k8s/overlays/qa/svc/chat"
    assert "dependsOn" not in api["spec"]
    assert api["spec"]["images"] == [
        {
            "name": "insurance-hub-chat-api",
            "newName": f"ghcr.io/{REPOSITORY}/chat-api",
            "newTag": "1.2.3",
            "digest": IMAGE_DIGEST,
        }
    ]
    assert api["spec"]["postBuild"] == {"substitute": {"CHAT_SERVICE_VERSION": "git-6c4669c81d3a"}}
    for document in (source, api):
        assert document["metadata"]["annotations"] == {
            "insurance-hub.io/release-identity": identity,
            "insurance-hub.io/source-revision": SOURCE_COMMIT,
            "insurance-hub.io/image-digest": IMAGE_DIGEST,
            "insurance-hub.io/image-source-revision": SOURCE_COMMIT,
        }


@pytest.mark.parametrize("initialization", [False, True])
def test_promotion_keeps_the_image_source_as_runtime_version(
    tmp_path: Path, initialization: bool
) -> None:
    # given a published image from SOURCE_COMMIT and later manifests at NEXT_SOURCE_COMMIT
    create_service(tmp_path, "claims", initialization=initialization, bundle=True)
    inspected: list[str] = []

    # when
    [bundle] = release.prepare_release(
        tmp_path,
        "claims",
        REPOSITORY,
        "1.2.3",
        NEXT_SOURCE_COMMIT,
        IMAGE_DIGEST,
        image_source_commit=SOURCE_COMMIT,
        image_revision=lambda reference: inspected.append(reference) or SOURCE_COMMIT,
    )

    # then
    documents = list(yaml.safe_load_all(bundle.read_text()))
    source, api = documents[0], documents[-1]
    assert inspected == [f"ghcr.io/{REPOSITORY}/claims-api@{IMAGE_DIGEST}"]
    assert source["spec"]["ref"] == {"commit": NEXT_SOURCE_COMMIT}
    assert api["spec"]["images"][0]["digest"] == IMAGE_DIGEST
    assert api["spec"]["postBuild"]["substitute"] == {"CLAIMS_SERVICE_VERSION": "git-6c4669c81d3a"}
    for document in documents:
        annotations = document["metadata"]["annotations"]
        assert annotations["insurance-hub.io/source-revision"] == NEXT_SOURCE_COMMIT
        assert annotations["insurance-hub.io/image-source-revision"] == SOURCE_COMMIT
    if not initialization:
        assert source["metadata"]["name"] == (
            "qa-claims-release-" + expected_identity("claims", "qa", NEXT_SOURCE_COMMIT)[:16]
        )


@pytest.mark.parametrize("initialization", [False, True])
def test_promotion_rejects_an_image_source_that_differs_from_the_oci_revision(
    tmp_path: Path, initialization: bool
) -> None:
    # given
    create_service(tmp_path, "claims", initialization=initialization, bundle=True)

    # when / then
    with pytest.raises(release.ReleaseSelectionError, match="OCI revision"):
        release.prepare_release(
            tmp_path,
            "claims",
            REPOSITORY,
            "1.2.3",
            NEXT_SOURCE_COMMIT,
            IMAGE_DIGEST,
            image_source_commit=SOURCE_COMMIT,
            image_revision=lambda reference: NEXT_SOURCE_COMMIT,
        )
    assert not (tmp_path / "k8s/flux").exists()


@pytest.mark.parametrize(
    ("version", "digest", "image_source", "message"),
    [
        ("1.2.3", IMAGE_DIGEST, "0" * 12 + "a" * 28, "canonical runtime version"),
        ("", IMAGE_DIGEST, SOURCE_COMMIT, "semantic version"),
        ("1.2.3", "", SOURCE_COMMIT, "image digest is invalid"),
    ],
    ids=["placeholder-version", "digest-only", "tag-only"],
)
def test_bundle_release_rejects_placeholder_and_partial_pins(
    tmp_path: Path, version: str, digest: str, image_source: str, message: str
) -> None:
    # given
    create_service(tmp_path, "chat", bundle=True)

    # when / then
    with pytest.raises(release.ReleaseSelectionError, match=message):
        release.prepare_release(
            tmp_path,
            "chat",
            REPOSITORY,
            version,
            SOURCE_COMMIT,
            digest,
            image_source_commit=image_source,
        )
    assert not (tmp_path / "k8s/flux").exists()


def test_bundle_without_initialization_replaces_its_previous_release(tmp_path: Path) -> None:
    # given
    create_service(tmp_path, "chat", bundle=True)
    [bundle] = release.prepare_release(
        tmp_path, "chat", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST
    )
    first = bundle.read_bytes()

    # when
    release.prepare_release(tmp_path, "chat", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST)
    repeated = bundle.read_bytes()
    release.prepare_release(
        tmp_path,
        "chat",
        REPOSITORY,
        "1.2.3",
        NEXT_SOURCE_COMMIT,
        IMAGE_DIGEST,
        image_source_commit=SOURCE_COMMIT,
    )

    # then
    assert repeated == first
    source, api = yaml.safe_load_all(bundle.read_text())
    assert source["spec"]["ref"] == {"commit": NEXT_SOURCE_COMMIT}
    assert api["spec"]["sourceRef"]["name"] == source["metadata"]["name"]


def test_bundle_without_initialization_rejects_an_unmanaged_document(tmp_path: Path) -> None:
    # given
    create_service(tmp_path, "chat", bundle=True)
    [bundle] = release.prepare_release(
        tmp_path, "chat", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST
    )
    documents = list(yaml.safe_load_all(bundle.read_text()))
    documents.append(
        {"kind": "Kustomization", "metadata": {"name": "other", "namespace": "flux-system"}}
    )
    bundle.write_text(yaml.safe_dump_all(documents, explicit_start=True, sort_keys=False))
    before = bundle.read_bytes()

    # when / then
    with pytest.raises(release.ReleaseSelectionError, match="unmanaged document"):
        release.prepare_release(
            tmp_path, "chat", REPOSITORY, "1.2.3", NEXT_SOURCE_COMMIT, IMAGE_DIGEST
        )
    assert bundle.read_bytes() == before


@pytest.mark.parametrize(
    ("image", "expected"),
    [
        (
            {"config": {"Labels": {"org.opencontainers.image.revision": SOURCE_COMMIT}}},
            SOURCE_COMMIT,
        ),
        ({"config": {}}, ""),
    ],
)
def test_registry_image_revision_reads_the_oci_label(
    monkeypatch, image: dict, expected: str
) -> None:
    # given
    calls: list[list[str]] = []

    def run(command, **options):
        calls.append(command)
        return subprocess.CompletedProcess(command, 0, stdout=json.dumps(image))

    monkeypatch.setattr(release.subprocess, "run", run)

    # when
    revision = release.registry_image_revision(f"ghcr.io/{REPOSITORY}/chat-api@{IMAGE_DIGEST}")

    # then
    assert revision == expected
    assert calls[0][:4] == ["docker", "buildx", "imagetools", "inspect"]


def test_registry_image_revision_rejects_a_multi_platform_index(monkeypatch) -> None:
    # given
    platforms = {"linux/amd64": {"config": {}}, "linux/arm64": {"config": {}}}
    monkeypatch.setattr(
        release.subprocess,
        "run",
        lambda command, **options: subprocess.CompletedProcess(
            command, 0, stdout=json.dumps(platforms)
        ),
    )

    # when / then
    with pytest.raises(release.ReleaseSelectionError, match="one platform"):
        release.registry_image_revision(f"ghcr.io/{REPOSITORY}/chat-api@{IMAGE_DIGEST}")


@pytest.mark.parametrize(
    ("stderr", "detail"),
    [
        ("#1 resolving\nERROR: failed to authorize: 401 Unauthorized\n", "401 Unauthorized"),
        ("", "no error output"),
    ],
    ids=["registry-reason", "no-output"],
)
def test_registry_image_revision_reports_a_failed_inspection(
    monkeypatch, stderr: str, detail: str
) -> None:
    # given
    reference = f"ghcr.io/{REPOSITORY}/chat-api@{IMAGE_DIGEST}"
    monkeypatch.setattr(
        release.subprocess,
        "run",
        lambda command, **options: subprocess.CompletedProcess(command, 1, "", stderr),
    )

    # when / then
    with pytest.raises(release.ReleaseSelectionError) as error:
        release.registry_image_revision(reference)
    assert str(error.value).startswith(f"registry inspection of {reference} failed: ")
    assert str(error.value).endswith(detail)


@pytest.mark.parametrize("bad", ["../outside.yaml", "/tmp/outside.yaml"])
def test_catalog_output_path_cannot_escape_checkout(tmp_path: Path, bad: str) -> None:
    # given
    create_service(tmp_path, "claims", environment="staging", initialization=True)
    path = tmp_path / "scripts/go/service/catalog.json"
    catalog = json.loads(path.read_text())
    catalog["services"]["claims"]["deploymentTargets"]["staging"]["flux"]["bundle"] = bad
    path.write_text(json.dumps(catalog))

    # when / then
    with pytest.raises(release.ConfigurationError, match="relative"):
        release.prepare_release(
            tmp_path, "claims", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST
        )


def test_prepare_cli_emits_only_selected_paths(tmp_path, monkeypatch):
    # given
    create_service(tmp_path, "claims", environment="staging", initialization=True)
    create_service(tmp_path, "product", initialization=False)
    output = tmp_path / "paths"
    other = tmp_path / "k8s/overlays/qa/svc/product/kustomization.yaml"
    before = other.read_bytes()
    monkeypatch.setattr(release, "ROOT", tmp_path)
    inspected: list[str] = []
    monkeypatch.setattr(
        release,
        "registry_image_revision",
        lambda reference: inspected.append(reference) or SOURCE_COMMIT,
    )

    # when
    result = release.main(
        [
            "prepare",
            "--service=claims",
            f"--repository={REPOSITORY}",
            "--version=1.2.3",
            f"--source-commit={SOURCE_COMMIT}",
            f"--image-digest={IMAGE_DIGEST}",
            f"--output={output}",
        ]
    )

    # then
    assert result == 0
    assert output.read_bytes() == b"k8s/flux/staging/releases/claims/release.yaml\0"
    assert other.read_bytes() == before
    assert inspected == [f"ghcr.io/{REPOSITORY}/claims-api@{IMAGE_DIGEST}"]
