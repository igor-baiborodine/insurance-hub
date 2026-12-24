#!/usr/bin/env python3
"""Check that a cataloged Go service commits only its identity placeholders.

Usage: SVC_NAME=<service> identity_check.py

The base kustomization must commit DEPLOYMENT_ENVIRONMENT=unconfigured and
SERVICE_VERSION=git-000000000000. The local-dev overlay must commit DEPLOYMENT_ENVIRONMENT=local-dev,
SERVICE_VERSION=git-000000000000 and the image tag 1.0.0-local.000000000000. The deploy path
injects the resolved values, so a committed resolved value is stale by construction.

A Flux target's overlay may commit only the runtime version variable that its bundle
substitutes, and the committed bundle must substitute it with a resolved runtime version: Flux
would otherwise render the placeholder empty.

Reads only committed files. Exit status: 0 passed, 1 a value differs or a file is
unreadable, 2 usage error. Diagnostics name the file role and a fixed reason, never the value.
"""

from __future__ import annotations

import argparse
import os
import re
import sys
from pathlib import Path
from typing import Any

import yaml

try:
    from .configuration import ConfigurationError, checkout_path, service_record, target_record
except ImportError:
    from configuration import ConfigurationError, checkout_path, service_record, target_record

ROOT = Path(__file__).resolve().parents[3]
PLACEHOLDER_VERSION = "git-000000000000"
PLACEHOLDER_LOCAL_TAG = "1.0.0-local.000000000000"
BASE_IDENTITY = {"DEPLOYMENT_ENVIRONMENT": "unconfigured", "SERVICE_VERSION": PLACEHOLDER_VERSION}
LOCAL_IDENTITY = {"DEPLOYMENT_ENVIRONMENT": "local-dev", "SERVICE_VERSION": PLACEHOLDER_VERSION}


class IdentityError(ValueError):
    """A committed identity value differs from its placeholder."""


def require(condition: bool, message: str) -> None:
    if not condition:
        raise IdentityError(message)


def load_kustomization(path: Path, role: str) -> dict[str, Any]:
    try:
        document = yaml.safe_load((path / "kustomization.yaml").read_text(encoding="utf-8"))
    except (OSError, yaml.YAMLError) as error:
        raise IdentityError(f"{role}: kustomization is unreadable") from error
    require(isinstance(document, dict), f"{role}: kustomization is malformed")
    return document


def literals(document: dict[str, Any], role: str) -> list[str]:
    generators = document.get("configMapGenerator") or []
    require(isinstance(generators, list), f"{role}: configMapGenerator is malformed")
    values: list[str] = []
    for generator in generators:
        require(isinstance(generator, dict), f"{role}: configMapGenerator is malformed")
        entries = generator.get("literals") or []
        require(
            isinstance(entries, list) and all(isinstance(item, str) for item in entries),
            f"{role}: configMapGenerator literals are malformed",
        )
        values.extend(entries)
    return values


def check_literals(document: dict[str, Any], role: str, expected: dict[str, str]) -> None:
    entries = literals(document, role)
    for key, value in expected.items():
        committed = [item for item in entries if item.split("=", 1)[0] == key]
        require(committed == [f"{key}={value}"], f"{role}: must commit {key}={value} exactly once")


def check_local_tag(document: dict[str, Any], role: str, image: str) -> None:
    images = document.get("images") or []
    require(isinstance(images, list), f"{role}: images are malformed")
    selected = [item for item in images if isinstance(item, dict) and item.get("name") == image]
    require(
        len(selected) == 1 and selected[0].get("newTag") == PLACEHOLDER_LOCAL_TAG,
        f"{role}: must commit image tag {PLACEHOLDER_LOCAL_TAG}",
    )


def check_release_targets(root: Path, record: dict[str, Any]) -> None:
    """Match each Flux overlay placeholder with its bundle's runtime version substitution."""
    for name in record.get("deploymentTargets", {}):
        target = target_record(root, record, name)
        if target["mode"] != "flux":
            continue
        flux = target["flux"]
        role = f"{name} overlay"
        try:
            text = (checkout_path(root, target["overlay"]) / "kustomization.yaml").read_text(
                encoding="utf-8"
            )
        except OSError as error:
            raise IdentityError(f"{role}: kustomization is unreadable") from error
        placeholders = set(re.findall(r"\$\{([A-Za-z_][A-Za-z0-9_]*)", text))
        if flux.get("bundle") is None:
            require(not placeholders, f"{role}: placeholder has no bundle substitution")
            continue
        variable = flux["runtimeVersionVariable"]
        require(
            placeholders == {variable}, f"{role}: must commit only the runtime version variable"
        )
        try:
            documents = list(
                yaml.safe_load_all(checkout_path(root, flux["bundle"]).read_text(encoding="utf-8"))
            )
        except (OSError, yaml.YAMLError) as error:
            raise IdentityError(f"{name} bundle: is unreadable") from error
        apis = [
            item
            for item in documents
            if isinstance(item, dict)
            and item.get("kind") == "Kustomization"
            and isinstance(item.get("metadata"), dict)
            and item["metadata"].get("name") == flux["apiName"]
        ]
        require(len(apis) == 1, f"{name} bundle: must contain one API owner")
        substitute = (apis[0].get("spec") or {}).get("postBuild", {}).get("substitute") or {}
        value = substitute.get(variable) if isinstance(substitute, dict) else None
        require(
            isinstance(value, str)
            and bool(re.fullmatch(r"git-[0-9a-f]{12}", value))
            and value != PLACEHOLDER_VERSION,
            f"{name} bundle: must substitute the runtime version variable with a runtime version",
        )


def check_service(root: Path, service: str) -> None:
    """Raise IdentityError or ConfigurationError when a committed identity value differs."""
    record = service_record(root, service)
    overlays = record.get("overlays")
    require(
        isinstance(overlays, dict) and "local-dev" in overlays,
        "catalog: local-dev overlay is not registered",
    )
    base = load_kustomization(checkout_path(root, record.get("kustomizeBase", "")), "base")
    check_literals(base, "base", BASE_IDENTITY)
    local = load_kustomization(checkout_path(root, overlays["local-dev"]), "local-dev overlay")
    check_literals(local, "local-dev overlay", LOCAL_IDENTITY)
    check_local_tag(local, "local-dev overlay", record["localImage"])
    check_release_targets(root, record)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.parse_args(argv)
    service = os.environ.get("SVC_NAME", "")
    if not service:
        print("go-service-identity: SVC_NAME is required", file=sys.stderr)
        return 2
    try:
        check_service(ROOT, service)
    except (IdentityError, ConfigurationError) as error:
        print(f"go-service-identity: {service}: {error}", file=sys.stderr)
        return 1
    print(f"go-service-identity: {service} commits only identity placeholders")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
