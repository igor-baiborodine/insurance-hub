"""Shared deployment lifecycle with catalog policy and service-owned verification hooks."""

from __future__ import annotations

import io
import json
import os
import re
import subprocess
import sys
import tarfile
import tempfile
import time
from collections.abc import Callable
from pathlib import Path
from typing import Any

import yaml

from .configuration import checkout_path
from .release import GIT_TIMEOUT_SECONDS, release_annotations, service_release

ROOT = Path(__file__).resolve().parents[3]
OPERATIONS = {"deploy-preflight", "deploy-status", "image-load", "deploy", "deploy-verify", "stop"}


class DeploymentError(RuntimeError):
    """Deployment prerequisites or observed state do not satisfy the selected target."""


def require(condition: bool, message: str) -> None:
    if not condition:
        raise DeploymentError(message)


def ready(item: dict) -> bool:
    return any(
        condition.get("type") == "Ready" and condition.get("status") == "True"
        for condition in item.get("status", {}).get("conditions", [])
    )


def validate_flux_source(target: Any, *, require_release: bool) -> str | None:
    """Validate the Flux owners; for a bundle release, return its pinned source commit."""
    configuration = target.configuration
    flux = configuration["flux"]
    namespace = flux["namespace"]
    source = target.json("get", "gitrepository", flux["sharedSource"], "-n", namespace)
    shared = target.json("get", "kustomization", flux["sharedOwner"], "-n", namespace)
    require(
        source.get("spec", {}).get("ref", {}).get("branch") == flux["branch"],
        "shared source must track the configured branch",
    )
    spec = shared.get("spec", {})
    require(
        spec.get("path") == flux["sharedPath"]
        and spec.get("sourceRef") == {"kind": "GitRepository", "name": flux["sharedSource"]}
        and spec.get("prune") is True
        and spec.get("wait") is True
        and spec.get("suspend") is not True
        and ready(source)
        and ready(shared),
        "shared Flux ownership or readiness differs",
    )
    revision = source.get("status", {}).get("artifact", {}).get("revision", "")
    require(
        shared.get("status", {}).get("lastAppliedRevision") == revision,
        "shared Flux revisions differ",
    )
    expected = os.environ.get("DEPLOY_SOURCE_REVISION", "")
    require(bool(re.fullmatch(r"[0-9a-f]{40}", expected)), "DEPLOY_SOURCE_REVISION is required")
    if not require_release or flux.get("bundle") is None:
        require(revision.endswith(expected), "Flux source revision differs from requested revision")
        return None
    api = target.json(
        "get", "kustomization", flux["apiName"], "-n", namespace, "--ignore-not-found"
    )
    spec = api.get("spec", {})
    source_name = spec.get("sourceRef", {}).get("name", "")
    require(
        bool(re.fullmatch(re.escape(flux["sourcePrefix"]) + r"-[0-9a-f]{16}", source_name)),
        "release source identity differs",
    )
    release_id = source_name[-16:]
    source = target.json("get", "gitrepository", source_name, "-n", namespace)
    dependencies = spec.get("dependsOn", [])
    initialization = configuration.get("initialization")
    prerequisites: list[dict] = []
    if initialization is None:
        require(not dependencies, "release prerequisite dependency differs")
    else:
        require(len(dependencies) == 1, "release prerequisite dependency differs")
        init_name = dependencies[0].get("name", "")
        require(
            bool(
                re.fullmatch(
                    re.escape(initialization["jobName"] + "-" + release_id) + r"-a[1-9][0-9]?",
                    init_name,
                )
            ),
            "release prerequisite identity differs",
        )
        prerequisites.append(target.json("get", "kustomization", init_name, "-n", namespace))
    identity = (
        api.get("metadata", {}).get("annotations", {}).get("insurance-hub.io/release-identity", "")
    )
    require(
        bool(re.fullmatch(r"[0-9a-f]{64}", identity))
        and identity.startswith(release_id)
        and all(
            item.get("metadata", {}).get("annotations", {}).get("insurance-hub.io/release-identity")
            == identity
            for item in (source, *prerequisites)
        ),
        "release annotations differ",
    )
    images = spec.get("images", [])
    require(
        source.get("spec", {}).get("ref", {}).get("commit") == expected
        and source.get("status", {}).get("artifact", {}).get("revision", "").endswith(expected)
        and len(images) == 1
        and bool(re.fullmatch(r"sha256:[0-9a-f]{64}", images[0].get("digest", "")))
        and images[0].get("name") == target.record["localImage"]
        and images[0].get("newName") == target.record["registryImage"]
        and all(
            [image_content(item) for item in initialize.get("spec", {}).get("images", [])]
            == [image_content(item) for item in images]
            and initialize.get("spec", {}).get("sourceRef") == spec.get("sourceRef")
            and initialize.get("spec", {}).get("path") == "./" + initialization["overlay"]
            for initialize in prerequisites
        )
        and spec.get("path") == "./" + configuration["overlay"]
        and all(
            ready(item) and item.get("spec", {}).get("suspend") is not True
            for item in (source, *prerequisites, api)
        ),
        "release source, prerequisite or workload is not ready at the selected revision",
    )
    return expected


def local_administration_job(target: Any, image: str, run: Any) -> tuple[str, str]:
    require(
        target.configuration["mode"] == "direct",
        "direct initialization is forbidden for this target",
    )
    initialization = target.configuration["initialization"]
    try:
        details = json.loads(run(["docker", "image", "inspect", image]))[0]
        source = details["Config"]["Labels"]["org.opencontainers.image.revision"]
        digest = details["Id"]
    except (ValueError, IndexError, KeyError, TypeError) as error:
        raise DeploymentError("local administration image inspection failed") from error
    release = service_release(ROOT, target.service, target.environment, source, digest)
    overlay = checkout_path(ROOT, initialization["overlay"])
    # Resolve configured substitutions before YAML parsing; no shell interpolation is involved.
    rendered = target.kubectl("kustomize", str(overlay)).replace(
        "${MIGRATION_TIMEOUT}", release.migration_timeout
    )
    jobs = list(yaml.safe_load_all(rendered))
    require(len(jobs) == 1 and jobs[0].get("kind") == "Job", "administration render differs")
    job = jobs[0]
    require(job["metadata"]["name"] == initialization["jobName"], "initialization Job name differs")
    name = f"{initialization['jobName']}-{release.release_id}-a{initialization['attempt']}"
    job["metadata"]["name"] = name
    job["metadata"].setdefault("annotations", {}).update(release_annotations(release))
    pod = job["spec"]["template"]["spec"]
    containers = pod.get("initContainers", []) + pod.get("containers", [])
    # An overlay may keep the unselected local tag; select the inspected image as the API render does.
    placeholder = re.sub(r"\.[0-9a-f]{12}$", ".000000000000", image)
    for item in containers:
        if placeholder != image and item.get("image") == placeholder:
            item["image"] = image
    require(
        bool(containers) and all(item["image"] == image for item in containers),
        "administration Job image differs from the API release",
    )
    migrators = [
        item
        for item in containers
        if item["name"] == target.record["administration"]["migrationContainer"]
    ]
    require(len(migrators) == 1, "migration container is missing")
    args = migrators[0]["args"]
    indexes = [index for index, value in enumerate(args) if value.startswith("--timeout=")]
    require(len(indexes) == 1, "migration timeout argument is missing or duplicated")
    args[indexes[0]] = f"--timeout={release.migration_timeout}"
    require(
        job["spec"].get("activeDeadlineSeconds")
        == target.record["administration"]["jobDeadlineSeconds"]
        and job["spec"].get("backoffLimit") == 0
        and "ttlSecondsAfterFinished" not in job["spec"],
        "Job lifecycle differs from configured budget",
    )
    return name, yaml.safe_dump(job, sort_keys=False)


def wait_for_job(target: Any, name: str) -> None:
    seconds = target.configuration["initialization"]["waitSeconds"]
    deadline = time.monotonic() + seconds
    heartbeat = time.monotonic() + 30
    while time.monotonic() < deadline:
        job = target.json("get", "job", name)
        conditions = job.get("status", {}).get("conditions", [])
        if any(
            item.get("type") == "Complete" and item.get("status") == "True" for item in conditions
        ):
            return
        if any(
            item.get("type") == "Failed" and item.get("status") == "True" for item in conditions
        ):
            raise DeploymentError(f"initialization Job/{name} failed and was retained")
        if time.monotonic() >= heartbeat:
            print(f"service-deployment: waiting for Job/{name}", file=sys.stderr)
            heartbeat = time.monotonic() + 30
        time.sleep(min(2, max(0, deadline - time.monotonic())))
    raise DeploymentError(f"initialization Job/{name} exceeded the {seconds}-second wait")


def apply(target: Any, rendered: str, manager: str) -> None:
    for dry_run in (("--dry-run=server",), ()):
        target.kubectl(
            "apply",
            "--server-side",
            *dry_run,
            f"--field-manager={manager}",
            "-f",
            "-",
            input_text=rendered,
            timeout=60,
        )


def execute(checks: Any, argv: list[str] | None = None) -> int:
    arguments = sys.argv[1:] if argv is None else argv
    require(len(arguments) == 1 and arguments[0] in OPERATIONS, "unsupported operation")
    operation = arguments[0]
    target = checks.Target()
    configuration = target.configuration
    if operation in {"image-load", "deploy", "stop"}:
        require(
            configuration["mode"] == "direct",
            "direct mutation is forbidden; use reviewed Flux state",
        )
    target.coordinates()
    checks.check_render()
    rendered, items, image = target.rendered()
    if configuration["mode"] == "flux":
        release_commit = validate_flux_source(
            target, require_release=operation in {"deploy-status", "deploy-verify"}
        )
        if release_commit is not None:
            flux = configuration["flux"]
            version = release_substitutions(target)[flux["runtimeVersionVariable"]]
            print(
                f"service-deployment: {flux['apiName']} source={release_commit} "
                f"image={release_image(target)} version={version}"
            )
    if operation in {"deploy-preflight", "image-load", "deploy"}:
        checks.secret_and_image(target, image)
        target.live(items, require_deployment=False)
    if operation == "deploy-preflight":
        print("service-deployment: target and prerequisites passed")
    elif operation == "deploy-status":
        target.live(items, require_deployment=True)
        checks.check_requested_route(target)
    elif operation == "image-load":
        checks.run(
            ["kind", "load", "docker-image", image, "--name", configuration["kindCluster"]],
            timeout=120,
        )
    elif operation == "deploy":
        if configuration.get("initialization") is not None:
            checks.initialization_check(target)
            checks.record_snapshot("before initialization", checks.administration_snapshot(target))
            name, job = local_administration_job(target, image, checks.run)
            apply(target, job, f"insurance-hub-go-{target.service}-init")
            wait_for_job(target, name)
            checks.initialization_complete(target)
            checks.record_snapshot("after initialization", checks.administration_snapshot(target))
        snapshot = getattr(checks, "role_snapshot", None)
        before = snapshot(target) if snapshot is not None else None
        if snapshot is not None:
            checks.record_snapshot("before API deployment", before)
        apply(target, rendered, f"insurance-hub-go-{target.service}")
        checks.rollout(target)
        target.live(items, require_deployment=True)
        if snapshot is not None:
            after = snapshot(target)
            checks.record_snapshot("after API deployment", after)
            require(after == before, "protected state changed during API deployment")
    elif operation == "deploy-verify":
        checks.verify(target, items)
        checks.check_requested_route(target)
    elif operation == "stop":
        checks.stop(target, items)
    return 0


def release_owner(target: Any) -> dict[str, Any]:
    """Resolve the reviewed bundle's stable API owner."""
    configuration = target.configuration
    flux = configuration["flux"]
    path = checkout_path(ROOT, flux["bundle"])
    require(path.is_file(), "selected release bundle is absent")
    documents = list(yaml.safe_load_all(path.read_text()))
    apis = [
        item
        for item in documents
        if isinstance(item, dict)
        and item.get("kind") == "Kustomization"
        and item.get("metadata", {}).get("name") == flux["apiName"]
    ]
    require(len(apis) == 1, "release bundle must have exactly one API owner")
    api = apis[0]
    expected = os.environ.get("DEPLOY_SOURCE_REVISION", "")
    require(
        bool(re.fullmatch(r"[0-9a-f]{40}", expected))
        and api.get("metadata", {}).get("annotations", {}).get("insurance-hub.io/source-revision")
        == expected,
        "release bundle source differs from DEPLOY_SOURCE_REVISION",
    )
    return api


def image_content(image: dict) -> dict:
    """Identify image content; a retained prerequisite may predate the semantic tag."""
    return {key: image.get(key) for key in ("name", "newName", "digest")}


def release_image(target: Any) -> str:
    """Resolve the reviewed bundle's image when observing a Flux release."""
    api = release_owner(target)
    images = api.get("spec", {}).get("images", [])
    require(
        len(images) == 1
        and images[0].get("name") == target.record["localImage"]
        and images[0].get("newName") == target.record["registryImage"]
        and bool(re.fullmatch(r"sha256:[0-9a-f]{64}", images[0].get("digest", ""))),
        "release bundle image differs from the selected service",
    )
    # Flux keeps the published semantic tag beside the digest.
    tag = images[0].get("newTag")
    require(
        bool(re.fullmatch(r"1\.[0-9]+\.[0-9]+", str(tag))),
        "release bundle image tag is not a published version",
    )
    return f"{images[0]['newName']}:{tag}@{images[0]['digest']}"


def release_substitutions(target: Any) -> dict[str, str]:
    """Resolve and validate the stable API owner's Flux substitutions."""
    api = release_owner(target)
    substitutions = api.get("spec", {}).get("postBuild", {}).get("substitute", {})
    require(
        isinstance(substitutions, dict)
        and all(
            isinstance(key, str) and isinstance(value, str) for key, value in substitutions.items()
        ),
        "release bundle substitutions are malformed",
    )
    # The runtime version identifies the image, whichever commit the bundle promotes.
    image_source = os.environ.get("DEPLOY_IMAGE_SOURCE_REVISION", "")
    variable = target.configuration["flux"]["runtimeVersionVariable"]
    require(
        bool(re.fullmatch(r"[0-9a-f]{40}", image_source))
        and api.get("metadata", {})
        .get("annotations", {})
        .get("insurance-hub.io/image-source-revision")
        == image_source
        and substitutions.get(variable) == f"git-{image_source[:12]}",
        "release runtime version differs from DEPLOY_IMAGE_SOURCE_REVISION",
    )
    return substitutions


def release_render(target: Any, render: Callable[[Path], str]) -> str:
    """Render the API overlay at the bundle's configuration revision, as its Flux owner does.

    The checkout may hold later, unpromoted manifests, so the overlay is read from the pinned
    commit. Flux also applies the owner's images; callers select release_image for that.
    """
    api = release_owner(target)
    overlay = target.configuration["overlay"]
    require(
        api.get("spec", {}).get("path") == "./" + overlay and overlay.startswith("k8s/"),
        "release bundle path differs from the selected overlay",
    )
    revision = api["metadata"]["annotations"]["insurance-hub.io/source-revision"]
    archive = subprocess.run(
        ["git", "archive", "--format=tar", revision, "k8s"],
        cwd=ROOT,
        check=False,
        capture_output=True,
        timeout=GIT_TIMEOUT_SECONDS,
        env={"PATH": os.environ.get("PATH", ""), "GIT_CONFIG_NOSYSTEM": "1"},
    )
    require(
        archive.returncode == 0,
        "release configuration revision is not available locally; fetch it first",
    )
    with tempfile.TemporaryDirectory(prefix="go-service-release-") as directory:
        with tarfile.open(fileobj=io.BytesIO(archive.stdout)) as tree:
            tree.extractall(directory, filter="data")
        rendered = render(Path(directory) / overlay)
    for key, value in release_substitutions(target).items():
        rendered = rendered.replace(f"${{{key}}}", value)
    return rendered
