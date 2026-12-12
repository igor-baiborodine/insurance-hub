"""E15 fake-provider evidence; these tests never publish remotely."""

from __future__ import annotations

import io
import json
import re
import time
from pathlib import Path

import pytest
import yaml

import library_tooling
import shared_release as release
from shared_support import MODULE, REPOSITORY, WORKFLOW, SharedError, library_config

SHA = "a" * 40
SUM = "h1:" + "A" * 43 + "="


class Provider:
    def __init__(self, has_history: bool = True, directory: str = "libs/servicekit"):
        self.sha = None
        self.creates = 0
        self.has_history = has_history
        self.directory = directory

    def tag_sha(self, _tag):
        return self.sha

    def api(self, path, method="GET", body=None, absent=False):
        if path == f"git/matching-refs/tags/{self.directory}/":
            return [{"ref": f"refs/tags/{self.directory}/v0.2.2"}] if self.has_history else []
        if method == "POST":
            assert path == "git/refs"
            assert self.sha is None
            self.sha = body["sha"]
            self.creates += 1
            return None
        raise AssertionError(path)


def test_release_source_requires_main_push_at_exact_sha(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # given: the canonical repository, main ref and triggering push SHA.
    monkeypatch.setenv("GITHUB_REPOSITORY", REPOSITORY)
    monkeypatch.setenv("GITHUB_REF", "refs/heads/main")
    monkeypatch.setenv("GITHUB_EVENT_NAME", "push")
    monkeypatch.setenv("GITHUB_SHA", SHA)
    monkeypatch.setenv("RELEASE_SHA", SHA)

    # when / then: a main push passes; other triggers and sources do not.
    assert release.release_source() == SHA
    monkeypatch.setenv("GITHUB_EVENT_NAME", "workflow_dispatch")
    with pytest.raises(SharedError, match="main push"):
        release.release_source()
    monkeypatch.setenv("GITHUB_EVENT_NAME", "push")
    monkeypatch.setenv("GITHUB_REF", "refs/heads/release")
    with pytest.raises(SharedError, match="main push"):
        release.release_source()
    monkeypatch.setenv("GITHUB_REF", "refs/heads/main")
    monkeypatch.setenv("GITHUB_REPOSITORY", "example/other")
    with pytest.raises(SharedError, match="main push"):
        release.release_source()
    monkeypatch.setenv("GITHUB_REPOSITORY", REPOSITORY)
    monkeypatch.setenv("RELEASE_SHA", "b" * 40)
    with pytest.raises(SharedError, match="push revision"):
        release.release_source()


def test_tag_create_and_same_sha_resume_never_move_tag() -> None:
    # given
    provider = Provider()
    # when
    release.publish_tag(provider, "v1.0.0", SHA)
    release.publish_tag(provider, "v1.0.0", SHA)
    # then
    assert provider.creates == 1
    with pytest.raises(SharedError, match="collision"):
        release.publish_tag(provider, "v1.0.0", "c" * 40)
    assert provider.sha == SHA


def test_mvel_first_release_starts_at_v1_0_0_and_later_release_requires_history() -> None:
    # given
    mvel = library_config("libs/mvel")
    provider = Provider(has_history=False, directory=mvel["directory"])

    # when / then
    release.publish_tag(provider, "v1.0.0", SHA, mvel)
    provider.sha = None
    with pytest.raises(SharedError, match="existing library release history"):
        release.publish_tag(provider, "v1.0.1", SHA, mvel)


def test_existing_servicekit_release_history_remains_required() -> None:
    with pytest.raises(SharedError, match="existing library release history"):
        release.publish_tag(Provider(has_history=False), "v1.0.0", SHA)


def test_mvel_release_identity_and_smoke_are_module_scoped() -> None:
    # given
    mvel = library_config("libs/mvel")

    # when
    identity = release.release_identity("v1.0.0", SHA, mvel)
    source = release.smoke_source(mvel)

    # then
    assert identity == "libs/mvel/v1.0.0"
    assert f'mvel "{mvel["module"]}"' in source
    assert 'CompileDecimal("10B")' in source
    assert 'result.String() != "10"' in source


def test_servicekit_smoke_imports_every_public_package() -> None:
    # given: every public ServiceKit root that an external module can import.
    servicekit = library_config("libs/servicekit")
    public = library_tooling.PUBLIC_PACKAGES[servicekit["module"]] - {"internal"}

    # when
    source = release.smoke_source(servicekit)

    # then
    imported = set(re.findall(rf'_ "{re.escape(servicekit["module"])}/([a-z]+)"', source))
    assert imported == public


@pytest.mark.parametrize(
    "version", ["v0.2.2", "v1.01.0", "v1.0.0-rc1", "1.0.0", "v2.0.0", "v1.0.0/evil"]
)
def test_release_version_rejects_unapproved_forms(version: str) -> None:
    with pytest.raises(SharedError):
        release.release_identity(version, SHA)


@pytest.mark.parametrize("defect", [None, "checksum", "source", "container", "timeout"])
def test_public_verification_bounds_failure_and_cleans_owned_image(
    tmp_path: Path, monkeypatch, defect: str | None
) -> None:
    # given
    commands = []
    requests = []

    class Commands:
        def __init__(self, seconds=900):
            self.deadline = time.monotonic() + (0 if defect == "timeout" else seconds)

        def run(self, arguments, *_args, **_kwargs):
            commands.append(arguments)
            if arguments[:3] == ["go", "mod", "download"]:
                if defect == "checksum":
                    raise SharedError("checksum mismatch")
                return json.dumps(
                    {
                        "Path": MODULE,
                        "Version": "v1.0.0",
                        "Dir": str(tmp_path),
                        "Sum": SUM,
                        "GoModSum": SUM,
                    }
                )
            if arguments[:2] == ["go", "list"]:
                return json.dumps({"Version": "v1.0.0"})
            if arguments[:2] == ["docker", "build"] and defect == "container":
                raise SharedError("container failure")
            return ""

    def open_proxy(url, timeout):
        requests.append((url, timeout))
        return io.BytesIO(b'{"Version":"v1.0.0"}')

    monkeypatch.setattr(release, "Budget", Commands)
    monkeypatch.setattr(release.urllib.request, "urlopen", open_proxy)
    monkeypatch.setattr(release, "manifest_digest", lambda _path: "d" * 64)
    # when / then
    if defect:
        with pytest.raises(SharedError):
            release.public_verify(
                tmp_path, "v1.0.0", SHA, ("e" if defect == "source" else "d") * 64
            )
    else:
        assert release.public_verify(tmp_path, "v1.0.0", SHA, "d" * 64) is None
        assert any(command[:3] == ["go", "mod", "download"] for command in commands)
        assert any(command[:2] == ["docker", "build"] for command in commands)
    assert len(requests) == (0 if defect == "timeout" else 1)
    assert all(timeout <= 30 for _, timeout in requests)
    if defect in {None, "container"}:
        assert commands[-1][:4] == ["docker", "image", "rm", "-f"]
    else:
        assert not any(command[0] == "docker" for command in commands)


def test_library_release_uses_service_release_settings_after_public_verification() -> None:
    # given: the service release publishes with a non-draft, Latest action.
    root = Path(__file__).resolve().parents[2]
    service = yaml.safe_load((root / ".github/workflows/go-release-svc.yml").read_text())
    service_action = service["jobs"]["release"]["steps"][-1]
    library = yaml.safe_load((root / WORKFLOW).read_text())
    assert list(library["jobs"]) == ["plan", "validate", "publish"]
    steps = library["jobs"]["publish"]["steps"]
    calculation = next(step["run"] for step in steps if step.get("id") == "monotag")

    # when: the library workflow publishes after checking public module resolution.
    action = steps[-1]

    # then: release creation uses the approved settings and an immutable action reference.
    assert steps[-2]["run"] == "make go-library-release-verify"
    assert "--min-version 1.0.0" in calculation
    assert "--max-version 1.999.999" in calculation
    assert '--path "$RELEASE_MODULE"' in calculation
    assert '--prefix "$RELEASE_TAG_PREFIX"' in calculation
    assert '[[ "$release_version" =~ ^1\\.' in calculation
    assert action["uses"] == ("ncipollo/release-action@339a81892b84b4eeb0f6e744e4574d79d0d9b8dd")
    for setting in ("allowUpdates", "draft", "makeLatest", "name", "tag", "bodyFile"):
        assert action["with"][setting] == service_action["with"][setting]
    assert "artifacts" not in action["with"]
    assert not any(step.get("uses", "").startswith("actions/attest@") for step in steps)
    assert action["with"]["tag"] == action["with"]["name"]
