"""Behavior tests for the committed identity placeholder check."""

from __future__ import annotations

import json
from pathlib import Path

import pytest
import yaml

import identity_check
from release import prepare_release
from test_release import IMAGE_DIGEST, REPOSITORY, SOURCE_COMMIT, create_service

ROOT = Path(__file__).resolve().parents[3]
CATALOG = json.loads((ROOT / "scripts/go/service/catalog.json").read_text(encoding="utf-8"))
RESOLVED = "1a2b3c4d5e6f"

BASE = """\
configMapGenerator:
  - name: sample-config
    literals:
      - SERVICE_NAME=sample-service
      - DEPLOYMENT_ENVIRONMENT=unconfigured
      - SERVICE_VERSION=git-000000000000
"""
LOCAL = """\
images:
  - name: insurance-hub-sample-api
    newName: insurance-hub-sample-api
    newTag: 1.0.0-local.000000000000
configMapGenerator:
  - name: sample-config
    behavior: merge
    literals:
      - DEPLOYMENT_ENVIRONMENT=local-dev
      - SERVICE_VERSION=git-000000000000
"""


def write_service(root: Path, base: str = BASE, local: str = LOCAL, overlays: bool = True) -> None:
    (root / "services/sample-service").mkdir(parents=True)
    for relative, text in (("k8s/base/sample", base), ("k8s/local-dev/sample", local)):
        (root / relative).mkdir(parents=True)
        (root / relative / "kustomization.yaml").write_text(text, encoding="utf-8")
    record = {
        "modulePath": "services/sample-service",
        "localImage": "insurance-hub-sample-api",
        "registryImage": "example.org/sample-api",
        "kustomizeBase": "k8s/base/sample",
    }
    if overlays:
        record["overlays"] = {"local-dev": "k8s/local-dev/sample", "qa": "k8s/qa/sample"}
    catalog = root / "scripts/go/service/catalog.json"
    catalog.parent.mkdir(parents=True)
    catalog.write_text(
        json.dumps({"schemaVersion": 1, "services": {"sample": record}}), encoding="utf-8"
    )


@pytest.mark.parametrize("service", sorted(CATALOG["services"]))
def test_every_cataloged_service_commits_only_placeholders(service: str) -> None:
    # when / then
    identity_check.check_service(ROOT, service)


def test_aligned_service_passes(tmp_path: Path) -> None:
    # given
    write_service(tmp_path)

    # when / then
    identity_check.check_service(tmp_path, "sample")


@pytest.mark.parametrize(
    ("base", "local", "reason"),
    [
        (
            BASE.replace("git-000000000000", f"git-{RESOLVED}"),
            LOCAL,
            "base: must commit SERVICE_VERSION=git-000000000000",
        ),
        (
            BASE.replace("=unconfigured", "=development"),
            LOCAL,
            "base: must commit DEPLOYMENT_ENVIRONMENT=unconfigured",
        ),
        (
            BASE.replace("      - SERVICE_VERSION=git-000000000000\n", ""),
            LOCAL,
            "base: must commit SERVICE_VERSION=git-000000000000",
        ),
        (
            BASE,
            LOCAL.replace("SERVICE_VERSION=git-000000000000", f"SERVICE_VERSION=git-{RESOLVED}"),
            "local-dev overlay: must commit SERVICE_VERSION=git-000000000000",
        ),
        (
            BASE,
            LOCAL.replace("1.0.0-local.000000000000", f"1.0.0-local.{RESOLVED}"),
            "local-dev overlay: must commit image tag 1.0.0-local.000000000000",
        ),
        (
            BASE,
            LOCAL + "      - SERVICE_VERSION=git-000000000000\n",
            "local-dev overlay: must commit SERVICE_VERSION=git-000000000000 exactly once",
        ),
        (
            BASE,
            LOCAL.replace("=local-dev", "=qa"),
            "local-dev overlay: must commit DEPLOYMENT_ENVIRONMENT=local-dev",
        ),
    ],
    ids=(
        "base-resolved-version",
        "base-development-environment",
        "base-missing-version",
        "local-resolved-version",
        "local-resolved-tag",
        "local-duplicate-version",
        "local-wrong-environment",
    ),
)
def test_committed_resolved_or_missing_identity_is_rejected(
    tmp_path: Path, base: str, local: str, reason: str
) -> None:
    # given
    write_service(tmp_path, base, local)

    # when / then
    with pytest.raises(identity_check.IdentityError) as raised:
        identity_check.check_service(tmp_path, "sample")

    # then
    assert reason in str(raised.value)
    assert RESOLVED not in str(raised.value)


def test_service_without_local_dev_overlay_is_rejected(tmp_path: Path) -> None:
    # given
    write_service(tmp_path, overlays=False)

    # when / then
    with pytest.raises(identity_check.IdentityError, match="local-dev overlay is not registered"):
        identity_check.check_service(tmp_path, "sample")


def test_cli_reports_role_and_reason_without_the_committed_value(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    # given
    write_service(tmp_path, local=LOCAL.replace("000000000000\n", f"{RESOLVED}\n", 1))
    monkeypatch.setattr(identity_check, "ROOT", tmp_path)
    monkeypatch.setenv("SVC_NAME", "sample")

    # when
    status = identity_check.main([])

    # then
    diagnostic = capsys.readouterr().err
    assert status == 1
    assert "local-dev overlay: must commit image tag" in diagnostic
    assert RESOLVED not in diagnostic


def test_cli_requires_a_service(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    # given
    monkeypatch.delenv("SVC_NAME", raising=False)

    # when
    status = identity_check.main([])

    # then
    assert status == 2
    assert "SVC_NAME is required" in capsys.readouterr().err


def prepared_bundle(root: Path, *, initialization: bool) -> dict:
    create_service(root, "claims", initialization=initialization, bundle=True)
    prepare_release(root, "claims", REPOSITORY, "1.2.3", SOURCE_COMMIT, IMAGE_DIGEST)
    return identity_check.service_record(root, "claims")


@pytest.mark.parametrize("initialization", [False, True])
def test_release_target_with_matching_substitution_passes(
    tmp_path: Path, initialization: bool
) -> None:
    # given
    record = prepared_bundle(tmp_path, initialization=initialization)

    # when / then
    identity_check.check_release_targets(tmp_path, record)


@pytest.mark.parametrize(
    ("change", "reason"),
    [
        ("drop", "must substitute the runtime version variable"),
        ("placeholder", "must substitute the runtime version variable"),
        ("rename", "must substitute the runtime version variable"),
        ("extra-overlay-placeholder", "must commit only the runtime version variable"),
        ("missing-bundle", "bundle: is unreadable"),
    ],
)
def test_release_target_placeholder_without_substitution_is_rejected(
    tmp_path: Path, change: str, reason: str
) -> None:
    # given
    record = prepared_bundle(tmp_path, initialization=False)
    bundle = tmp_path / "k8s/flux/qa/releases/claims/release.yaml"
    overlay = tmp_path / "k8s/overlays/qa/svc/claims/kustomization.yaml"
    documents = list(yaml.safe_load_all(bundle.read_text()))
    substitute = documents[-1]["spec"]["postBuild"]["substitute"]
    if change == "drop":
        del documents[-1]["spec"]["postBuild"]
    elif change == "placeholder":
        substitute["CLAIMS_SERVICE_VERSION"] = "git-000000000000"
    elif change == "rename":
        substitute["OTHER_SERVICE_VERSION"] = substitute.pop("CLAIMS_SERVICE_VERSION")
    elif change == "extra-overlay-placeholder":
        overlay.write_text(overlay.read_text() + "      - SERVICE_NAME=${SERVICE_NAME}\n")
    bundle.write_text(yaml.safe_dump_all(documents))
    if change == "missing-bundle":
        bundle.unlink()

    # when / then
    with pytest.raises(identity_check.IdentityError, match=reason):
        identity_check.check_release_targets(tmp_path, record)


def test_overlay_placeholder_without_a_bundle_is_rejected(tmp_path: Path) -> None:
    # given
    create_service(tmp_path, "chat")
    overlay = tmp_path / "k8s/overlays/qa/svc/chat/kustomization.yaml"
    overlay.write_text(overlay.read_text() + "# ${CHAT_SERVICE_VERSION}\n")

    # when / then
    with pytest.raises(
        identity_check.IdentityError, match="placeholder has no bundle substitution"
    ):
        identity_check.check_release_targets(
            tmp_path, identity_check.service_record(tmp_path, "chat")
        )
