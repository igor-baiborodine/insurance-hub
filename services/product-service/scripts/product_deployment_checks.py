#!/usr/bin/env python3
"""Product-owned SQL, gateway and workload checks for shared deployment orchestration."""

from __future__ import annotations

import json
import os
import re
import socket
import subprocess
import sys
import time
from collections.abc import Iterator
from contextlib import contextmanager
from pathlib import Path
from typing import Any

import yaml

ROOT = Path(__file__).resolve().parents[3]
if str(ROOT) not in sys.path:
    sys.path.insert(0, str(ROOT))
from scripts.go.service import deployment as engine  # noqa: E402
from scripts.go.service.configuration import service_record, target_record  # noqa: E402
from scripts.go.service.tooling_process import run_cli  # noqa: E402

IDENTITY = "product-api"
LOCAL_IMAGE = re.compile(r"insurance-hub-product-api:1\.[0-9]+\.[0-9]+-local\.([0-9a-f]{12})")
PLACEHOLDER_VERSION = "git-000000000000"
VERSION_LABEL = "app.kubernetes.io/version"


DeploymentError = engine.DeploymentError


def require(condition: bool, message: str) -> None:
    if not condition:
        raise DeploymentError(message)


def run(argv: list[str], *, input_text: str | None = None, timeout: int = 30) -> str:
    try:
        result = subprocess.run(
            argv, input=input_text, text=True, capture_output=True, timeout=timeout, check=False
        )
    except (OSError, subprocess.TimeoutExpired) as error:
        raise DeploymentError(f"command unavailable or timed out: {argv[0]}") from error
    # A CLI error may contain a credential-bearing URL from a resource. Never relay it.
    require(result.returncode == 0, f"command failed: {argv[0]} (exit {result.returncode})")
    return result.stdout


def documents(text: str) -> list[dict[str, Any]]:
    try:
        output = list(yaml.safe_load_all(text))
    except yaml.YAMLError as error:
        raise DeploymentError("rendered resources are malformed") from error
    require(
        bool(output)
        and isinstance(output, list)
        and all(isinstance(item, dict) for item in output),
        "rendered resources are missing or malformed",
    )
    return output


def resource(items: list[dict[str, Any]], kind: str, name: str) -> dict[str, Any]:
    matches = [
        item
        for item in items
        if item.get("kind") == kind and item.get("metadata", {}).get("name") == name
    ]
    require(len(matches) == 1, f"expected exactly one {kind}/{name}")
    return matches[0]


def labels_match(selector: dict[str, str], labels: dict[str, str]) -> bool:
    return bool(selector) and all(labels.get(key) == value for key, value in selector.items())


def matching_volumes(actual: Any, expected: Any) -> bool:
    if (
        not isinstance(actual, list)
        or not isinstance(expected, list)
        or len(actual) != len(expected)
    ):
        return False
    for current, declared in zip(actual, expected, strict=False):
        if not isinstance(current, dict) or not isinstance(declared, dict):
            return False
        secret = current.get("secret", {})
        desired_secret = declared.get("secret", {})
        if not isinstance(secret, dict) or not isinstance(desired_secret, dict):
            return False
        if (
            current.get("name") != declared.get("name")
            or secret.get("secretName") != desired_secret.get("secretName")
            or secret.get("items") != desired_secret.get("items")
            or secret.get("defaultMode", 420) != desired_secret.get("defaultMode", 420)
            or secret.get("optional") not in (None, False)
            or set(current) != {"name", "secret"}
        ):
            return False
    return True


def matching_probe(actual: Any, expected: Any) -> bool:
    if actual == expected:
        return True
    if not isinstance(actual, dict) or not isinstance(expected, dict):
        return False
    declared_with_defaults = dict(expected)
    declared_with_defaults.setdefault("successThreshold", 1)
    return actual == declared_with_defaults


def pod_image_allowed(
    pod: dict[str, Any], desired: str, previous: str, environment: str, require_deployment: bool
) -> bool:
    images = [container.get("image") for container in pod.get("spec", {}).get("containers", [])]
    if images and all(image == desired for image in images):
        return True
    return bool(
        images
        and environment == "local-dev"
        and previous
        and all(image == previous for image in images)
        and (not require_deployment or pod.get("metadata", {}).get("deletionTimestamp"))
    )


def published_image_digest(mode: str) -> str:
    """Return the QA release digest the running Pods must report, or "" outside QA."""
    if mode != "flux":
        return ""
    digest = os.environ.get("DEPLOY_IMAGE_DIGEST", "")
    require(
        bool(re.fullmatch(r"sha256:[0-9a-f]{64}", digest)),
        "DEPLOY_IMAGE_DIGEST is required for QA live verification",
    )
    return digest


def require_running_image_digest(pods: list[dict[str, Any]], digest: str) -> None:
    # Same rule as the other Go services: the published digest, optionally repository-qualified.
    for pod in pods:
        if pod.get("metadata", {}).get("deletionTimestamp"):
            continue
        statuses = pod.get("status", {}).get("containerStatuses", [])
        require(
            bool(statuses)
            and all(
                status.get("imageID") == digest or status.get("imageID", "").endswith("@" + digest)
                for status in statuses
            ),
            "running Product Pod image digest differs",
        )


class Target:
    def __init__(self) -> None:
        self.environment = os.environ.get("DEPLOY_ENV", "")
        require(bool(self.environment), "DEPLOY_ENV is required")
        self.service = "product"
        self.record = service_record(ROOT, self.service)
        self.configuration = target_record(ROOT, self.record, self.environment)
        self.mode = self.configuration["mode"]
        self.context = self.configuration["context"]
        self.namespace = self.configuration["namespace"]
        self.data_namespace = self.configuration["dataNamespace"]
        for key, expected in (
            ("DEPLOY_CONTEXT", self.context),
            ("DEPLOY_SVC_NS", self.namespace),
            ("DEPLOY_DATA_NS", self.data_namespace),
        ):
            require(os.environ.get(key) == expected, f"{key} must explicitly equal {expected}")
        self.prefix = f"{self.environment}-"
        self.deployment = self.prefix + IDENTITY
        self.business = self.deployment
        self.management = self.deployment + "-management"
        self.secret = self.prefix + "product-postgres-reader-creds"
        self.overlay = ROOT / self.configuration["overlay"]
        self.administration_overlay = ROOT / self.configuration["initialization"]["overlay"]

    def kubectl(self, *arguments: str, input_text: str | None = None, timeout: int = 30) -> str:
        return run(
            ["kubectl", "--context", self.context, "--namespace", self.namespace, *arguments],
            input_text=input_text,
            timeout=timeout,
        )

    def json(self, *arguments: str) -> dict[str, Any]:
        try:
            raw = self.kubectl(*arguments, "-o", "json").strip()
            value = json.loads(raw) if raw else {}
        except (ValueError, TypeError) as error:
            raise DeploymentError("Kubernetes JSON response is malformed") from error
        require(isinstance(value, dict), "Kubernetes JSON response is malformed")
        return value

    def coordinates(self) -> None:
        require(
            run(["kubectl", "config", "current-context"]).strip() == self.context,
            "active Kubernetes context differs from the requested target",
        )
        namespace = (
            run(["kubectl", "config", "view", "--minify", "-o", "jsonpath={..namespace}"]).strip()
            or "default"
        )
        require(
            namespace == self.namespace,
            "active Kubernetes namespace differs from the requested target",
        )
        self.json("get", "namespace", self.namespace)
        self.json("get", "namespace", self.data_namespace)

    def rendered(self) -> tuple[str, list[dict[str, Any]], str]:
        if self.mode == "flux" and "@sha256:" in os.environ.get("DEPLOY_IMAGE_REF", ""):
            rendered = engine.release_render(
                self, lambda overlay: self.kubectl("kustomize", str(overlay))
            )
        else:
            rendered = self.kubectl("kustomize", str(self.overlay))
        items = documents(rendered)
        names = {(item.get("kind"), item.get("metadata", {}).get("name")) for item in items}
        expected = {
            ("Deployment", self.deployment),
            ("Service", self.business),
            ("Service", self.management),
            ("NetworkPolicy", self.deployment),
        }
        config_maps = [
            name
            for kind, name in names
            if kind == "ConfigMap"
            and re.fullmatch(re.escape(self.prefix + "product-config-") + r"[a-z0-9]+", name)
        ]
        require(
            expected.issubset(names)
            and len(config_maps) == 1
            and len(items) == 5
            and all(item.get("metadata", {}).get("namespace") == self.namespace for item in items),
            "rendered resources differ from the selected Product Go inventory",
        )
        deployment = resource(items, "Deployment", self.deployment)
        container = deployment["spec"]["template"]["spec"]["containers"][0]
        if self.mode == "flux" and "@sha256:" in os.environ.get("DEPLOY_IMAGE_REF", ""):
            container["image"] = engine.release_image(self)
            rendered = yaml.safe_dump_all(items, sort_keys=False)
        elif self.mode == "direct":
            # The direct deploy path injects the source-derived version and image.
            requested = os.environ.get("DEPLOY_IMAGE_REF", "")
            match = LOCAL_IMAGE.fullmatch(requested)
            require(
                bool(match) and match.group(1) != PLACEHOLDER_VERSION[4:],
                "select the exact local Product image for the source revision",
            )
            version = f"git-{match.group(1)}"
            container["image"] = requested
            for metadata in (deployment["metadata"], deployment["spec"]["template"]["metadata"]):
                metadata.setdefault("labels", {})[VERSION_LABEL] = version
            next(item for item in items if item.get("kind") == "ConfigMap")["data"][
                "SERVICE_VERSION"
            ] = version
            rendered = yaml.safe_dump_all(items, sort_keys=False)
        image = container["image"]
        require(
            os.environ.get("DEPLOY_IMAGE_REF") == image,
            "DEPLOY_IMAGE_REF must equal the rendered image",
        )
        if self.mode == "flux":
            require(
                bool(
                    re.fullmatch(
                        re.escape(self.record["registryImage"])
                        + r":1\.[0-9]+\.[0-9]+@sha256:[0-9a-f]{64}",
                        image,
                    )
                ),
                "Flux image must use the release-owned semantic tag with its immutable digest",
            )
        else:
            require(
                bool(LOCAL_IMAGE.fullmatch(image)),
                "local image must use a versioned tag with its source revision",
            )
        return rendered, items, image

    def flux_source(self) -> None:
        engine.validate_flux_source(self)

    def live(self, items: list[dict[str, Any]], *, require_deployment: bool) -> None:
        digest = published_image_digest(self.mode) if require_deployment else ""
        go = self.json("get", "deployment", self.deployment, "--ignore-not-found")
        if go.get("kind") == "Deployment":
            desired = resource(items, "Deployment", self.deployment)
            require(
                go.get("metadata", {}).get("labels", {}).get("app.kubernetes.io/instance")
                == desired["metadata"]["labels"]["app.kubernetes.io/instance"],
                "live Go Deployment identity differs from rendered identity",
            )
            require(
                go.get("spec", {}).get("selector") == desired["spec"]["selector"],
                "live Go Deployment selector differs from rendered selector",
            )
            live_template = go.get("spec", {}).get("template", {}).get("spec", {})
            desired_template = desired["spec"]["template"]["spec"]
            # A direct replacement may move the workload to other Secret references.
            exact_references = require_deployment or self.mode == "flux"
            require(
                live_template.get("automountServiceAccountToken") is False
                and live_template.get("securityContext") == desired_template.get("securityContext")
                and live_template.get("hostNetwork") is not True,
                "live Go Deployment security settings differ from rendered settings",
            )
            for field in ("enableServiceLinks", "terminationGracePeriodSeconds"):
                require(
                    live_template.get(field) == desired_template.get(field),
                    f"live Go Deployment {field} differs from rendered settings",
                )
            require(
                not exact_references
                or matching_volumes(live_template.get("volumes"), desired_template.get("volumes")),
                "live Go Deployment CA volume differs from rendered settings",
            )
            live_containers = live_template.get("containers", [])
            require(
                len(live_containers) == 1,
                "live Go Deployment has an unexpected container inventory",
            )
            for field in (
                "name",
                "securityContext",
                "ports",
                "env",
                "volumeMounts",
                "resources",
                "imagePullPolicy",
            ):
                if field == "env" and not exact_references:
                    continue
                require(
                    live_containers[0].get(field) == desired_template["containers"][0].get(field),
                    f"live Go Deployment container {field} differs from rendered settings",
                )
            for field in ("startupProbe", "livenessProbe", "readinessProbe"):
                require(
                    matching_probe(
                        live_containers[0].get(field), desired_template["containers"][0].get(field)
                    ),
                    f"live Go Deployment container {field} differs from rendered settings",
                )
            actual_env_from = live_containers[0].get("envFrom")
            desired_env_from = desired_template["containers"][0].get("envFrom")
            previous_config = os.environ.get("DEPLOY_PREVIOUS_CONFIG_MAP", "")
            allowed_previous = (
                not require_deployment
                and self.mode == "direct"
                and re.fullmatch(
                    re.escape(self.prefix + "product-config-") + r"[a-z0-9]+", previous_config
                )
                and actual_env_from == [{"configMapRef": {"name": previous_config}}]
            )
            require(
                actual_env_from == desired_env_from or allowed_previous,
                "live Go ConfigMap reference differs; declare DEPLOY_PREVIOUS_CONFIG_MAP for a local rollout",
            )
            actual_image = (
                go.get("spec", {})
                .get("template", {})
                .get("spec", {})
                .get("containers", [{}])[0]
                .get("image")
            )
            expected_image = desired["spec"]["template"]["spec"]["containers"][0]["image"]
            require(
                actual_image == expected_image
                or (
                    not require_deployment
                    and self.mode == "direct"
                    and os.environ.get("DEPLOY_PREVIOUS_IMAGE_REF") == actual_image
                    and actual_image
                ),
                "live Go image differs from rendered image; declare DEPLOY_PREVIOUS_IMAGE_REF for a local rollout",
            )
        else:
            require(not require_deployment, "Go Deployment is absent")
        expected_config = next(item for item in items if item.get("kind") == "ConfigMap")
        config = self.json(
            "get", "configmap", expected_config["metadata"]["name"], "--ignore-not-found"
        )
        if config.get("kind") == "ConfigMap":
            live_data = dict(config.get("data") or {})
            previous = os.environ.get("DEPLOY_PREVIOUS_IMAGE_REF", "")
            # The name hashes the placeholder version, so the declared predecessor's
            # ConfigMap may still carry its own runtime version until the apply.
            if (
                previous
                and not require_deployment
                and self.mode == "direct"
                and live_data.get("SERVICE_VERSION") == "git-" + previous.rsplit(".", 1)[-1]
            ):
                live_data["SERVICE_VERSION"] = expected_config.get("data", {}).get(
                    "SERVICE_VERSION"
                )
            require(
                live_data == expected_config.get("data"),
                "live Go ConfigMap differs from rendered configuration",
            )
        else:
            require(not require_deployment, "Go ConfigMap is absent")
        for name in (self.business, self.management):
            service = self.json("get", "service", name, "--ignore-not-found")
            if service.get("kind") != "Service":
                require(not require_deployment, f"Service/{name} is absent")
                continue
            spec = service.get("spec", {})
            expected = resource(items, "Service", name)["spec"]
            require(
                service.get("metadata", {}).get("labels", {}).get("app.kubernetes.io/instance")
                == resource(items, "Service", name)["metadata"]["labels"][
                    "app.kubernetes.io/instance"
                ],
                f"Service/{name} has a different workload identity",
            )
            # Before apply, only ownership and exposure are checked; apply sets the selector and ports.
            require(
                spec.get("type") == "ClusterIP"
                and (
                    not require_deployment
                    or (
                        spec.get("selector") == expected["selector"]
                        and spec.get("ports") == expected["ports"]
                    )
                )
                and not any(
                    field in spec for field in ("externalIPs", "loadBalancerIP", "externalName")
                )
                and all("nodePort" not in port for port in spec.get("ports", [])),
                f"Service/{name} has drift or external exposure",
            )
        go_labels = resource(items, "Deployment", self.deployment)["spec"]["template"]["metadata"][
            "labels"
        ]
        all_services = self.json("get", "services")
        for service in all_services.get("items", []):
            selector = service.get("spec", {}).get("selector", {})
            if labels_match(selector, go_labels):
                require(
                    service.get("metadata", {}).get("name") in {self.business, self.management},
                    "an unexpected Service selects Go Pods",
                )
        pods = self.json("get", "pods", "-l", "app.kubernetes.io/name=product-api")
        if require_deployment:
            require(bool(pods.get("items")), "Go Pods are absent")
        for pod in pods.get("items", []):
            spec = pod.get("spec", {})
            desired_spec = resource(items, "Deployment", self.deployment)["spec"]["template"][
                "spec"
            ]
            pod_image = desired_spec["containers"][0]["image"]
            previous = os.environ.get("DEPLOY_PREVIOUS_IMAGE_REF", "")
            require(
                pod_image_allowed(pod, pod_image, previous, self.environment, require_deployment),
                "Go Pod image differs from rendered image or is not a declared terminating predecessor",
            )
            require(
                not spec.get("hostNetwork")
                and not any(
                    "hostPort" in port
                    for container in spec.get("containers", [])
                    for port in container.get("ports", [])
                ),
                "Go Pod has host networking or a host port",
            )
            require(
                pod.get("metadata", {}).get("labels", {}).get("app.kubernetes.io/instance")
                == go_labels["app.kubernetes.io/instance"],
                "Go Pod workload identity differs from rendered identity",
            )
            # A Pod of the declared predecessor, running or terminating, still uses its own
            # Secret references; pod_image_allowed limits when such a Pod may exist.
            exact_references = self.mode == "flux" or not (
                previous
                and all(
                    container.get("image") == previous for container in spec.get("containers", [])
                )
            )
            require(
                spec.get("automountServiceAccountToken") is False
                and spec.get("securityContext") == desired_spec["securityContext"]
                and (
                    not exact_references
                    or matching_volumes(spec.get("volumes"), desired_spec["volumes"])
                ),
                "Go Pod security settings differ from rendered settings",
            )
            containers = spec.get("containers", [])
            require(len(containers) == 1, "Go Pod has an unexpected container inventory")
            for field in (
                "securityContext",
                "ports",
                "env",
                "volumeMounts",
                "resources",
                "imagePullPolicy",
            ):
                if field == "env" and not exact_references:
                    continue
                require(
                    containers[0].get(field) == desired_spec["containers"][0].get(field),
                    f"Go Pod {field} differs from rendered settings",
                )
            for field in ("startupProbe", "livenessProbe", "readinessProbe"):
                require(
                    matching_probe(
                        containers[0].get(field), desired_spec["containers"][0].get(field)
                    ),
                    f"Go Pod {field} differs from rendered settings",
                )
            if require_deployment:
                statuses = pod.get("status", {}).get("containerStatuses", [])
                require(
                    all(status.get("imageID") for status in statuses) and bool(statuses),
                    "Go Pod image ID is unavailable",
                )
                print(
                    "product-deployment: pod image IDs "
                    + ", ".join(status["imageID"] for status in statuses)
                )
        if digest:
            require_running_image_digest(pods.get("items", []), digest)
        slices = self.json(
            "get", "endpointslices", "-l", f"kubernetes.io/service-name={self.business}"
        )
        if require_deployment:
            require(
                any(
                    endpoint.get("conditions", {}).get("ready") is True
                    for item in slices.get("items", [])
                    for endpoint in (item.get("endpoints") or [])
                ),
                "Go business Service has no ready endpoint",
            )
        gateway = self.json("get", "deployment", self.prefix + "agent-portal-gateway-legacy")
        gateway_spec = gateway.get("spec", {}).get("template", {}).get("spec", {})
        require(
            gateway.get("status", {}).get("readyReplicas", 0) > 0
            and any(
                variable.get("name") == "MICRONAUT_ENVIRONMENTS"
                and variable.get("value") == self.environment
                for container in gateway_spec.get("containers", [])
                for variable in container.get("env", [])
            ),
            "Java gateway deployment is not ready in the selected environment",
        )
        self.routes()
        print("product-deployment: Go resources, gateway identity and cluster routes checked")

    def gateway_route(self) -> dict[str, Any]:
        """Verify the effective mounted Product override in every serving gateway Pod."""
        gateway_name = self.prefix + "agent-portal-gateway-legacy"
        gateway = self.json("get", "deployment", gateway_name)
        desired = gateway.get("spec", {}).get("replicas", 1)
        state = gateway.get("status", {})
        require(
            isinstance(desired, int)
            and desired > 0
            and state.get("readyReplicas") == desired
            and state.get("updatedReplicas") == desired
            and state.get("observedGeneration", -1)
            >= gateway.get("metadata", {}).get("generation", 0),
            "gateway rollout is not complete",
        )
        template = gateway["spec"]["template"]["spec"]
        containers = template.get("containers", [])
        require(len(containers) == 1, "gateway container inventory differs")
        container = containers[0]
        path = "/etc/product-route/application.yml"
        mounts = [
            item
            for item in container.get("volumeMounts", [])
            if item.get("name") == "product-route-config"
        ]
        require(
            any(
                item.get("name") == "MICRONAUT_CONFIG_FILES" and item.get("value") == path
                for item in container.get("env", [])
            )
            and len(mounts) == 1
            and mounts[0].get("mountPath") == "/etc/product-route"
            and mounts[0].get("readOnly") is True
            and "subPath" not in mounts[0],
            "effective gateway Product override mount is missing",
        )
        volumes = [
            item
            for item in template.get("volumes", [])
            if item.get("name") == "product-route-config"
        ]
        require(len(volumes) == 1, "gateway Product override volume is missing")
        config_name = volumes[0].get("configMap", {}).get("name", "")
        require(
            bool(
                re.fullmatch(
                    re.escape(self.prefix + "gateway-product-route-config-") + r"[a-z0-9]+",
                    config_name,
                )
            ),
            "gateway Product override is not generated",
        )
        config = self.json("get", "configmap", config_name)
        data = config.get("data", {})
        require(set(data) == {"application.yml"}, "gateway Product override data differs")
        try:
            parsed = yaml.safe_load(data["application.yml"])
            urls = parsed["micronaut"]["http"]["services"]["product-service"]["urls"]
        except (yaml.YAMLError, KeyError, TypeError) as error:
            raise DeploymentError("gateway Product override is malformed") from error
        expected = f"http://{self.business}.{self.namespace}.svc.cluster.local:80"
        require(urls == [expected], "gateway Product override does not select the Product API")
        pods = self.json("get", "pods", "-l", "app.kubernetes.io/name=agent-portal-gateway-legacy")
        slices = self.json(
            "get", "endpointslices", "-l", f"kubernetes.io/service-name={gateway_name}"
        )
        addresses = {
            address
            for item in slices.get("items", [])
            for endpoint in item.get("endpoints", [])
            if endpoint.get("conditions", {}).get("ready") is True
            for address in endpoint.get("addresses", [])
        }
        serving = []
        for pod in pods.get("items", []):
            status = pod.get("status", {})
            if status.get("podIP") not in addresses:
                continue
            pod_spec = pod.get("spec", {})
            pod_containers = pod_spec.get("containers", [])
            pod_volumes = [
                item
                for item in pod_spec.get("volumes", [])
                if item.get("name") == "product-route-config"
            ]
            pod_mounts = (
                [
                    item
                    for item in pod_containers[0].get("volumeMounts", [])
                    if item.get("name") == "product-route-config"
                ]
                if len(pod_containers) == 1
                else []
            )
            require(
                status.get("phase") == "Running"
                and len(status.get("containerStatuses", [])) == 1
                and status["containerStatuses"][0].get("ready")
                and status["containerStatuses"][0].get("imageID")
                and pod_volumes == volumes
                and len(pod_containers) == 1
                and pod_containers[0].get("env") == container.get("env")
                and pod_mounts == mounts,
                "serving gateway Pod has stale override or is not Ready",
            )
            name = pod["metadata"]["name"]
            require(
                self.kubectl("exec", name, "--", "cat", path, timeout=8) == data["application.yml"],
                "serving gateway mounted Product override differs",
            )
            serving.append(
                {
                    "pod": name,
                    "uid": pod["metadata"]["uid"],
                    "ip": status["podIP"],
                    "image_id": status["containerStatuses"][0]["imageID"],
                }
            )
        require(
            len(serving) == desired and {pod["ip"] for pod in serving} == addresses,
            "serving gateway endpoints do not match Ready replacement Pods",
        )
        return {
            "product_url": expected,
            "config_map": config_name,
            "gateway_pods": serving,
        }

    def routes(self) -> None:
        available = run(["kubectl", "--context", self.context, "api-resources", "-o", "name"])
        for kind, plural in (
            ("ingress", "ingresses"),
            ("gateway", "gateways"),
            ("httproute", "httproutes"),
            ("grpcroute", "grpcroutes"),
        ):
            # Skip optional CRDs only when the API itself is unavailable.
            if not any(line.split(".")[0] == plural for line in available.splitlines()):
                continue
            listing = self.json("get", plural, "--all-namespaces")
            for item in listing.get("items", []):
                require(
                    not refers_to_go(item.get("spec", {}), {self.business, self.management}),
                    f"{kind} routes a Product Go listener",
                )


def refers_to_go(value: Any, names: set[str]) -> bool:
    if isinstance(value, dict):
        return any(
            key in {"name", "serviceName"}
            and isinstance(child, str)
            and child in names
            or refers_to_go(child, names)
            for key, child in value.items()
        )
    if isinstance(value, list):
        return any(refers_to_go(child, names) for child in value)
    return False


def secret_and_image(target: Target, image: str) -> None:
    secret = target.json("get", "secret", target.secret)
    require(
        secret.get("kind") == "Secret"
        and set(secret.get("data", {})) == {"database-url", "ca.crt"},
        "reader Secret is absent or has unexpected keys",
    )
    if target.environment == "local-dev":
        match = LOCAL_IMAGE.fullmatch(image)
        require(bool(match), "local image must use a versioned tag with its source revision")
        try:
            details = json.loads(run(["docker", "image", "inspect", image]))[0]
        except (ValueError, IndexError, KeyError) as error:
            raise DeploymentError("local image inspection failed") from error
        source = (
            details.get("Config", {}).get("Labels", {}).get("org.opencontainers.image.revision", "")
        )
        require(
            source.startswith(match.group(1)) and len(source) == 40,
            "local image source revision differs from the rendered tag",
        )


def rollout(target: Target) -> None:
    target.kubectl(
        "rollout", "status", f"deployment/{target.deployment}", "--timeout=180s", timeout=195
    )


@contextmanager
def forwards(target: Target) -> Iterator[dict[str, int]]:
    children: list[subprocess.Popen[str]] = []
    ports: dict[str, int] = {}
    try:
        for name, service, remote in (
            ("http", target.business, 80),
            ("grpc", target.business, 9090),
            ("health", target.management, 8081),
        ):
            with socket.socket() as reservation:
                reservation.bind(("127.0.0.1", 0))
                local = reservation.getsockname()[1]
            child = subprocess.Popen(
                [
                    "kubectl",
                    "--context",
                    target.context,
                    "--namespace",
                    target.namespace,
                    "port-forward",
                    "--address",
                    "127.0.0.1",
                    f"service/{service}",
                    f"{local}:{remote}",
                ],
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
                text=True,
            )
            children.append(child)
            deadline = time.monotonic() + 15
            while time.monotonic() < deadline:
                require(child.poll() is None, f"port-forward for {name} exited")
                try:
                    with socket.create_connection(("127.0.0.1", local), timeout=0.2):
                        ports[name] = local
                        break
                except OSError:
                    time.sleep(0.1)
            require(name in ports, f"port-forward for {name} timed out")
        yield ports
    finally:
        for child in children:
            if child.poll() is None:
                child.terminate()
        for child in children:
            try:
                child.wait(timeout=5)
            except subprocess.TimeoutExpired:
                child.kill()
                child.wait(timeout=5)


def resource_environment(target: Target) -> dict[str, str]:
    resource_env = {
        "PRODUCT_RESOURCE_ENV": target.environment,
        "PRODUCT_RESOURCE_CONTEXT": target.context,
        "PRODUCT_RESOURCE_DATA_NS": target.data_namespace,
        "PRODUCT_RESOURCE_SVC_NS": target.namespace,
    }
    environment = os.environ.copy()
    environment.update(resource_env)
    return environment


def resource_action(target: Target, action: str) -> str:
    require(action in {"inspect", "verify"}, "unsupported read-only resource action")
    try:
        result = subprocess.run(
            [
                "make",
                "--no-print-directory",
                "-C",
                str(ROOT / "services" / "product-service"),
                f"resource-{action}",
            ],
            cwd=ROOT,
            env=resource_environment(target),
            capture_output=True,
            text=True,
            timeout=180,
            check=False,
        )
    except (OSError, subprocess.TimeoutExpired) as error:
        raise DeploymentError(f"resource {action} unavailable or timed out") from error
    require(result.returncode == 0, f"resource {action} failed; inspect Product safely")
    return result.stdout.strip()


def resource_snapshot(target: Target) -> dict[str, Any]:
    try:
        value = json.loads(resource_action(target, "inspect"))
    except ValueError as error:
        raise DeploymentError("resource inspection is malformed") from error
    require(
        isinstance(value, dict)
        and set(value).issubset(
            {"roles", "secrets", "productTable", "product", "statementTimeouts"}
        )
        and set(value).issuperset({"roles", "secrets", "productTable", "statementTimeouts"})
        and isinstance(value["roles"], dict)
        and isinstance(value["secrets"], dict)
        and isinstance(value["productTable"], bool)
        and isinstance(value["statementTimeouts"], dict)
        and all(isinstance(item, str) for item in value["statementTimeouts"].values())
        and (value["productTable"] == ("product" in value)),
        "resource inspection has unexpected state",
    )
    return value


def administration_snapshot(target: Target) -> dict[str, Any]:
    return resource_snapshot(target)


def role_snapshot(target: Target) -> dict[str, Any]:
    return resource_snapshot(target)


def record_snapshot(stage: str, value: dict[str, Any]) -> None:
    print(f"product-deployment: {stage} catalog identity " + json.dumps(value, sort_keys=True))


def startup_identity_matches(logs: str, expected: dict[str, str]) -> bool:
    """Return whether the log holds a startup record that carries the expected identity."""
    for line in logs.splitlines():
        try:
            record = json.loads(line)
        except json.JSONDecodeError:
            continue
        if (
            isinstance(record, dict)
            and record.get("msg") == "service started"
            and expected.items() <= record.items()
        ):
            return True
    return False


def verify_runtime_identity(target: Target, items: list[dict[str, Any]]) -> dict[str, str]:
    """Require every running Pod to have started with its deployed runtime identity."""
    deployment = resource(items, "Deployment", target.deployment)
    config = next(item for item in items if item.get("kind") == "ConfigMap")
    selector = deployment["spec"]["selector"]["matchLabels"]
    listing = target.json(
        "get", "pods", "-l", ",".join(f"{key}={value}" for key, value in sorted(selector.items()))
    )
    pods = [
        pod
        for pod in listing.get("items", [])
        if not pod.get("metadata", {}).get("deletionTimestamp")
    ]
    require(bool(pods), "no running Product Pod to verify")
    container = deployment["spec"]["template"]["spec"]["containers"][0]["name"]
    expected: dict[str, str] = {}
    for pod in pods:
        expected = {
            "service_name": "product-service",
            "service_namespace": "insurance-hub",
            "service_version": config["data"]["SERVICE_VERSION"],
            "service_instance_id": pod["metadata"]["uid"],
            "deployment_environment_name": target.environment,
            "service_implementation": "go",
        }
        logs = target.kubectl("logs", f"pod/{pod['metadata']['name']}", "-c", container)
        require(startup_identity_matches(logs, expected), "Product runtime identity differs")
    return expected


def verify(target: Target, items: list[dict[str, Any]]) -> None:
    target.live(items, require_deployment=True)
    before = resource_snapshot(target)
    record_snapshot("before verification", before)
    resource_action(target, "verify")
    environment = resource_environment(target)
    with forwards(target) as ports:
        environment.update(
            {
                "PRODUCT_SECURITY_TARGET_CONTEXT": target.context,
                "PRODUCT_SECURITY_TARGET_NAMESPACE": target.namespace,
                "PRODUCT_SECURITY_EXPECTED_ENV": target.environment,
                "PRODUCT_SECURITY_HTTP_ENDPOINT": f"http://127.0.0.1:{ports['http']}",
                "PRODUCT_SECURITY_GRPC_ENDPOINT": f"127.0.0.1:{ports['grpc']}",
                "PRODUCT_SECURITY_HEALTH_ENDPOINT": f"http://127.0.0.1:{ports['health']}",
            }
        )
        environment.pop("PRODUCT_DATABASE_URL", None)
        try:
            result = subprocess.run(
                [
                    "make",
                    "-C",
                    "services/product-service",
                    "security-verify",
                ],
                cwd=ROOT,
                env=environment,
                capture_output=True,
                text=True,
                timeout=180,
                check=False,
            )
        except (OSError, subprocess.TimeoutExpired) as error:
            raise DeploymentError("Product access verification unavailable or timed out") from error
        require(result.returncode == 0, "Product access verification failed")
    after = resource_snapshot(target)
    record_snapshot("after verification", after)
    require(after == before, "catalog/schema identity changed during verification")
    identity = verify_runtime_identity(target, items)
    print("product-deployment: reader identity, safe SQL probes and Go HTTP/gRPC reads passed")
    print(f"Product runtime identity passed: {identity}")


def check_render() -> None:
    run(["make", "-C", str(ROOT / "services" / "product-service"), "deploy-check"], timeout=90)


def initialization_check(target: Target) -> None:
    resource_action(target, "verify")


def initialization_complete(target: Target) -> None:
    initialization_check(target)
    require(resource_snapshot(target)["productTable"] is True, "Product initialization is absent")


def check_requested_route(target: Target) -> None:
    print("product-deployment: gateway route " + json.dumps(target.gateway_route()))


def stop(target: Target, items: list[dict[str, Any]]) -> None:
    target.live(items, require_deployment=True)
    before = resource_snapshot(target)
    record_snapshot("before stop", before)
    deployment = target.json("get", "deployment", target.deployment)
    version = deployment.get("metadata", {}).get("resourceVersion", "")
    require(
        deployment.get("spec", {}).get("replicas") == 1
        and isinstance(version, str)
        and version.isdigit(),
        "Go Deployment replicas or resource version changed before stop",
    )
    target.kubectl(
        "scale",
        f"deployment/{target.deployment}",
        "--current-replicas=1",
        f"--resource-version={version}",
        "--replicas=0",
        timeout=30,
    )
    target.kubectl(
        "rollout", "status", f"deployment/{target.deployment}", "--timeout=180s", timeout=195
    )
    stopped = target.json("get", "deployment", target.deployment)
    require(
        stopped.get("spec", {}).get("replicas") == 0
        and stopped.get("status", {}).get("readyReplicas", 0) == 0,
        "Go Deployment did not stop",
    )
    endpoints = target.json(
        "get", "endpointslices", "-l", f"kubernetes.io/service-name={target.business}"
    )
    require(
        not any(
            endpoint.get("conditions", {}).get("ready") is True
            for item in endpoints.get("items", [])
            for endpoint in (item.get("endpoints") or [])
        ),
        "Go Service still has a ready endpoint after stop",
    )
    after = resource_snapshot(target)
    record_snapshot("after stop", after)
    require(after == before, "catalog/schema identity changed during local stop")
    print("product-deployment: local Go Deployment scaled to zero; Product data preserved")


def main(argv: list[str] | None = None) -> int:
    return engine.execute(sys.modules[__name__], argv)


def cli(argv: list[str] | None = None) -> int:
    def execute() -> int:
        try:
            return main(argv)
        except (DeploymentError, KeyError, TypeError, ValueError) as error:
            print(f"product-deployment: {error}", file=sys.stderr)
            return 1

    return run_cli(execute, name="product-deployment")


if __name__ == "__main__":
    raise SystemExit(cli())
