"""Validated service and deployment target metadata shared by release and deployment."""

from __future__ import annotations

import json
import re
from collections.abc import Mapping
from dataclasses import dataclass
from pathlib import Path
from typing import Any


class ConfigurationError(ValueError):
    """The selected service or target has invalid configuration."""


def require(condition: bool, message: str) -> None:
    if not condition:
        raise ConfigurationError(message)


def checkout_path(root: Path, value: str) -> Path:
    require(
        isinstance(value, str) and bool(re.fullmatch(r"[A-Za-z0-9_./-]+", value)),
        "catalog path is invalid",
    )
    path = Path(value)
    require(not path.is_absolute() and ".." not in path.parts, "catalog path must be relative")
    result = root / path
    require(result.resolve().is_relative_to(root.resolve()), "catalog path escapes checkout")
    return result


def service_record(root: Path, service: str) -> dict[str, Any]:
    require(bool(re.fullmatch(r"[a-z][a-z0-9-]*", service)), "service name is invalid")
    data = json.loads((root / "scripts/go/service/catalog.json").read_text())
    require(data.get("schemaVersion") == 1, "unsupported service catalog version")
    record = data.get("services", {}).get(service)
    require(isinstance(record, dict), "service is not registered")
    for field in ("modulePath", "localImage", "registryImage"):
        require(isinstance(record.get(field), str) and bool(record[field]), f"missing {field}")
    checkout_path(root, record["modulePath"])
    for field in ("localImage", "registryImage"):
        require(
            bool(re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9./_-]*", record[field])), f"invalid {field}"
        )
    administration = record.get("administration")
    if administration is not None:
        require(isinstance(administration, dict), "invalid administration configuration")
        assets = administration.get("assets")
        if assets is not None:
            require(isinstance(assets, dict) and bool(assets), "administration assets are missing")
            for label, value in assets.items():
                require(bool(re.fullmatch(r"[a-z][a-z0-9-]*", label)), "invalid asset label")
                require(checkout_path(root, value).is_file(), "administration asset is missing")
    return record


def target_record(root: Path, record: dict[str, Any], name: str) -> dict[str, Any]:
    require(bool(re.fullmatch(r"[a-z][a-z0-9-]*", name)), "target name is invalid")
    target = record.get("deploymentTargets", {}).get(name)
    require(isinstance(target, dict), "deployment target is not registered")
    require(target.get("mode") in {"direct", "flux"}, "unsupported deployment ownership mode")
    for field in ("context", "namespace", "dataNamespace"):
        require(isinstance(target.get(field), str) and bool(target[field]), f"missing {field}")
    checkout_path(root, target.get("overlay", ""))
    initialization = target.get("initialization")
    if initialization is not None:
        require(isinstance(initialization, dict), "invalid initialization configuration")
        checkout_path(root, initialization.get("overlay", ""))
        require(
            bool(re.fullmatch(r"[a-z][a-z0-9-]{0,35}", initialization.get("jobName", ""))),
            "invalid initialization Job name",
        )
        require(
            type(initialization.get("attempt")) is int and 1 <= initialization["attempt"] <= 99,
            "initialization attempt must be between 1 and 99",
        )
        require(
            type(initialization.get("waitSeconds")) is int and initialization["waitSeconds"] > 0,
            "initialization wait must be positive",
        )
        for field in ("targetRevision", "credentialRevision"):
            require(
                bool(
                    re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]{0,63}", initialization.get(field, ""))
                ),
                f"invalid {field}",
            )
        administration = record.get("administration", {})
        assets = administration.get("assets")
        require(isinstance(assets, dict) and bool(assets), "administration assets are missing")
        for label, value in assets.items():
            require(bool(re.fullmatch(r"[a-z][a-z0-9-]*", label)), "invalid asset label")
            require(checkout_path(root, value).is_file(), "administration asset is missing")
        for field in ("maxMigrationSeconds", "minimumJobReserveSeconds", "jobDeadlineSeconds"):
            require(
                type(administration.get(field)) is int and administration[field] > 0,
                f"invalid {field}",
            )
        # A migrate-only Job declares no seed budget.
        require(
            "seedSeconds" not in administration
            or (type(administration["seedSeconds"]) is int and administration["seedSeconds"] > 0),
            "invalid seedSeconds",
        )
        require(
            administration["maxMigrationSeconds"]
            + administration.get("seedSeconds", 0)
            + administration["minimumJobReserveSeconds"]
            <= administration["jobDeadlineSeconds"],
            "migration, seed and minimum reserve budgets exceed the Job deadline",
        )
    resource_coordinates(target)
    if target["mode"] == "flux":
        flux = target.get("flux", {})
        for field in ("namespace", "sourcePrefix", "apiName"):
            require(
                bool(re.fullmatch(r"[a-z][a-z0-9-]{0,40}", flux.get(field, ""))), f"invalid {field}"
            )
        # Every Flux target is released through its own pinned bundle, with or without
        # initialization.
        bundle = flux.get("bundle")
        require(bundle is not None, "a Flux target requires a bundle")
        checkout_path(root, bundle)
        # The bundle substitutes the runtime version, so the overlay never commits one.
        runtime_version_variable = flux.get("runtimeVersionVariable")
        require(
            runtime_version_variable is not None,
            "a bundle target requires runtimeVersionVariable",
        )
        require(
            bool(re.fullmatch(r"[A-Z][A-Z0-9_]{0,63}", runtime_version_variable)),
            "invalid runtimeVersionVariable",
        )
        require(
            bool(re.fullmatch(r"[1-9][0-9]*[smh]", str(flux.get("apiTimeout", "")))),
            "invalid apiTimeout",
        )
    else:
        require(
            bool(re.fullmatch(r"[a-z][a-z0-9-]*", target.get("kindCluster", ""))),
            "direct target requires a Kind cluster",
        )
    return target


def resource_coordinates(target: dict[str, Any]) -> dict[str, Any]:
    """Return a target's dependency coordinates; each service requires its own keys."""
    coordinates = target.get("resourceAdministration", {})
    require(isinstance(coordinates, dict), "invalid resource administration configuration")
    for key, value in coordinates.items():
        require(
            bool(re.fullmatch(r"[a-z][A-Za-z0-9]{0,62}", key)),
            "invalid resource administration key",
        )
        require(
            (type(value) is int and value > 0)
            or (
                isinstance(value, str)
                and (
                    value == ""
                    or bool(re.fullmatch(r"[A-Za-z0-9](?:[A-Za-z0-9.:/_-]*[A-Za-z0-9])?", value))
                )
            ),
            f"invalid resource administration {key}",
        )
    return coordinates


def resource_variable(service: str, suffix: str) -> str:
    """Name a resource administration input, such as POLICY_SEARCH_RESOURCE_ENV."""
    return f"{service.upper().replace('-', '_')}_RESOURCE_{suffix}"


@dataclass(frozen=True)
class ResourceTarget:
    """One explicitly selected and catalog-checked resource administration target."""

    service: str
    environment: str
    context: str
    namespace: str
    data_namespace: str
    coordinates: dict[str, Any]

    def coordinate(self, key: str) -> Any:
        value = self.coordinates.get(key)
        require(value not in (None, ""), f"resource administration is missing {key}")
        return value

    def credential_secret(self, dependency: str, access: str) -> str:
        return f"{self.environment}-{self.service}-{dependency}-{access}-creds"

    def trust_secret(self, dependency: str) -> str:
        return f"{self.environment}-{self.service}-{dependency}-ca"

    def enrollment_secret(self) -> str:
        return f"{self.environment}-{self.service}-postgres-admin-target"


def resource_target(root: Path, service: str, environ: Mapping[str, str]) -> ResourceTarget:
    """Select the target named by the operator and require its coordinates to equal the catalog."""
    record = service_record(root, service)
    variable = resource_variable(service, "ENV")
    environment = environ.get(variable, "")
    require(environment in record.get("environments", []), f"{variable} is invalid")
    target = target_record(root, record, environment)
    for suffix, field in (
        ("CONTEXT", "context"),
        ("SVC_NS", "namespace"),
        ("DATA_NS", "dataNamespace"),
    ):
        variable = resource_variable(service, suffix)
        require(environ.get(variable, "") == target[field], f"{variable} differs from the catalog")
    return ResourceTarget(
        service,
        environment,
        target["context"],
        target["namespace"],
        target["dataNamespace"],
        resource_coordinates(target),
    )


def require_resource_confirmation(service: str, operation: str, environ: Mapping[str, str]) -> None:
    """Require <operation>-<environment>-<service>-resources before any target contact."""
    variable = resource_variable(service, "CONFIRM")
    environment = environ.get(resource_variable(service, "ENV"), "")
    require(
        bool(environment)
        and environ.get(variable) == f"{operation}-{environment}-{service}-resources",
        f"{variable} must equal {operation}-<environment>-{service}-resources",
    )
