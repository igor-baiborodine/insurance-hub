#!/usr/bin/env python3
"""Chat deployment guards and service-owned lifecycle hooks."""

from __future__ import annotations

import argparse
import json
import os
import re
import sys
import time
import urllib.error
import urllib.request
from contextlib import ExitStack
from pathlib import Path
from typing import Any

import yaml

ROOT = Path(os.environ.get("INSURANCE_HUB_ROOT", Path(__file__).resolve().parents[3])).resolve()
sys.path.insert(0, str(ROOT))

from scripts.go.service import deployment as lifecycle  # noqa: E402
from scripts.go.service.configuration import service_record, target_record  # noqa: E402
from scripts.go.service.deployment import (  # noqa: E402
    DeploymentError as SharedDeploymentError,
)
from scripts.go.service.tooling_contracts import (  # noqa: E402
    AdministrationError,
    OwnedPortForward,
    PortForwardSpec,
    loopback_port,
)
from scripts.python.process_runner import CommandError, run_command  # noqa: E402

SERVICE = "chat"
EXPECTED_KINDS = {"ConfigMap", "Deployment", "Service", "NetworkPolicy"}
ROLLOUT_TIMEOUT_SECONDS = {"local-dev": 180, "qa": 600}
PLACEHOLDER_VERSION = "git-000000000000"
# Before replacement, live objects need only these ownership labels; the rest may be added.
OWNERSHIP_LABELS = {"app.kubernetes.io/name", "app.kubernetes.io/component", "environment"}
QA_REGISTRY = "ghcr.io/igor-baiborodine/insurance-hub/chat-api"
QA_IMAGE = re.compile(re.escape(QA_REGISTRY) + r":1\.[0-9]+\.[0-9]+@sha256:[0-9a-f]{64}")
# The QA overlay commits the variable that its release bundle substitutes.
RELEASE_VERSION = "${CHAT_SERVICE_VERSION}"
LOCAL_IMAGE = re.compile(r"insurance-hub-chat-api:1\.0\.0-local\.[0-9a-f]{12}")
EXPECTED_CHAT_ROUTES = {
    "local-dev": "http://local-dev-chat-api.local-dev-all.svc.cluster.local",
    "qa": "http://qa-chat-api.qa-svc.svc.cluster.local",
}


class DeploymentError(RuntimeError):
    """Chat deployment state differs from the accepted contract."""


def require(condition: object, message: str) -> None:
    if not condition:
        raise DeploymentError(message)


def safe_environment() -> dict[str, str]:
    allowed = ("HOME", "KUBECONFIG", "PATH", "SSL_CERT_DIR", "SSL_CERT_FILE", "TERM", "TMPDIR")
    return {name: os.environ[name] for name in allowed if name in os.environ}


def run(argv: list[str], *, input_text: str | None = None, timeout: int = 30) -> str:
    result = run_command(
        argv,
        cwd=ROOT,
        env=safe_environment(),
        timeout_seconds=timeout,
        teardown_seconds=10,
        activity="Chat deployment command",
        input_text=input_text,
    )
    return result.stdout


def documents(text: str) -> list[dict[str, Any]]:
    return [item for item in yaml.safe_load_all(text) if isinstance(item, dict)]


def resource(items: list[dict[str, Any]], kind: str, name: str) -> dict[str, Any]:
    matches = [
        item
        for item in items
        if item.get("kind") == kind and item.get("metadata", {}).get("name") == name
    ]
    require(len(matches) == 1, f"expected exactly one {kind}/{name}")
    return matches[0]


def config_map(items: list[dict[str, Any]], prefix: str) -> dict[str, Any]:
    """Resolve the one generated ConfigMap, whose name carries a content hash."""
    pattern = re.compile(re.escape(prefix + "chat-config-") + r"[a-z0-9]{10}")
    matches = [
        item
        for item in items
        if item.get("kind") == "ConfigMap"
        and pattern.fullmatch(str(item.get("metadata", {}).get("name", "")))
    ]
    require(len(matches) == 1, "expected exactly one generated Chat ConfigMap")
    return matches[0]


def labels_include(actual: Any, expected: dict[str, str]) -> bool:
    return isinstance(actual, dict) and all(
        actual.get(key) == value for key, value in expected.items()
    )


def matching_probe(actual: Any, expected: Any) -> bool:
    if actual == expected:
        return True
    if not isinstance(actual, dict) or not isinstance(expected, dict):
        return False
    normalized = dict(expected)
    normalized.setdefault("successThreshold", 1)
    return actual == normalized


def normalized_policy_spec(value: Any) -> Any:
    if not isinstance(value, dict):
        return value
    result = dict(value)
    for field in ("ingress", "egress"):
        if result.get(field) == []:
            result.pop(field)
    return result


def render(environment: str) -> str:
    record = service_record(ROOT, SERVICE)
    target = target_record(ROOT, record, environment)
    return run([os.environ.get("KUBECTL", "kubectl"), "kustomize", str(ROOT / target["overlay"])])


def expected_ingress(environment: str) -> list[dict[str, Any]]:
    namespace = "local-dev-all" if environment == "local-dev" else "qa-svc"
    return [
        {
            "from": [
                {
                    "namespaceSelector": {
                        "matchLabels": {"kubernetes.io/metadata.name": namespace}
                    },
                    "podSelector": {
                        "matchLabels": {
                            "app.kubernetes.io/name": "web-vue-legacy",
                            "app.kubernetes.io/instance": ("insurance-hub-web-vue-legacy"),
                            "app.kubernetes.io/component": "web",
                            "environment": environment,
                        }
                    },
                }
            ],
            "ports": [{"port": 8080, "protocol": "TCP"}],
        }
    ]


def expected_egress(environment: str) -> list[dict[str, Any]]:
    if environment == "local-dev":
        return []
    return [
        {
            "to": [
                {
                    "namespaceSelector": {
                        "matchLabels": {"kubernetes.io/metadata.name": "kube-system"}
                    },
                    "podSelector": {"matchLabels": {"k8s-app": "kube-dns"}},
                }
            ],
            "ports": [
                {"port": 53, "protocol": "UDP"},
                {"port": 53, "protocol": "TCP"},
            ],
        },
        {
            "to": [
                {
                    "namespaceSelector": {
                        "matchLabels": {"kubernetes.io/metadata.name": "qa-monitoring"}
                    },
                    "podSelector": {
                        "matchLabels": {
                            "app.kubernetes.io/name": "alloy",
                            "app.kubernetes.io/instance": "qa-alloy",
                        }
                    },
                }
            ],
            "ports": [{"port": 4317, "protocol": "TCP"}],
        },
    ]


def validate_render(environment: str, text: str) -> list[dict[str, Any]]:
    require(environment in {"local-dev", "qa"}, "deployment environment is invalid")
    items = documents(text)
    require(bool(items), "render produced no resources")
    require({item.get("kind") for item in items} == EXPECTED_KINDS, "resource kinds differ")
    require(len(items) == 5, "Chat resource inventory differs")
    prefix = f"{environment}-"
    config = config_map(items, prefix)
    expected_names = {
        "ConfigMap": {config["metadata"]["name"]},
        "Deployment": {prefix + "chat-api"},
        "Service": {prefix + "chat-api", prefix + "chat-api-management"},
        "NetworkPolicy": {prefix + "chat-api"},
    }
    namespace = "local-dev-all" if environment == "local-dev" else "qa-svc"
    for kind, names in expected_names.items():
        actual = {
            item.get("metadata", {}).get("name") for item in items if item.get("kind") == kind
        }
        require(actual == names, f"{kind} identity differs")
    for item in items:
        metadata = item.get("metadata", {})
        require(metadata.get("namespace") in (None, namespace), "resource namespace differs")
        require(
            labels_include(
                metadata.get("labels"),
                {
                    "app.kubernetes.io/name": "chat-api",
                    "app.kubernetes.io/part-of": "insurance-hub",
                },
            ),
            "resource labels differ",
        )

    data = config.get("data", {})
    expected_config = {
        "SERVICE_NAME": "chat-service",
        "HTTP_ADDR": "0.0.0.0:8080",
        "HEALTH_ADDR": "0.0.0.0:8081",
        "HTTP_READ_HEADER_TIMEOUT": "5s",
        "HTTP_READ_TIMEOUT": "10s",
        "HTTP_WRITE_TIMEOUT": "10s",
        "HTTP_IDLE_TIMEOUT": "30s",
        "HTTP_MAX_HEADER_BYTES": "16384",
        "PROBE_TIMEOUT": "2s",
        "SHUTDOWN_TIMEOUT": "10s",
        "LOG_LEVEL": "info",
        "OTEL_ENABLED": "false" if environment == "local-dev" else "true",
        "DEPLOYMENT_ENVIRONMENT": environment,
        "SERVICE_VERSION": data.get("SERVICE_VERSION"),
    }
    if environment == "qa":
        expected_config["OTEL_EXPORTER_OTLP_ENDPOINT"] = (
            "http://qa-alloy.qa-monitoring.svc.cluster.local:4317"
        )
    require(
        "OTEL_EXPORTER_OTLP_TIMEOUT" not in data,
        "exporter timeout must use the application default",
    )
    require(data == expected_config, "runtime configuration differs")
    version = data.get("SERVICE_VERSION", "")
    if environment == "local-dev":
        # The direct deploy path injects the source-derived version and image.
        require(version == PLACEHOLDER_VERSION, "local-dev must commit the placeholder version")
    else:
        require(
            version == RELEASE_VERSION
            or (
                bool(re.fullmatch(r"git-[0-9a-f]{12}", version)) and version != PLACEHOLDER_VERSION
            ),
            "runtime version is unresolved",
        )

    deployment = resource(items, "Deployment", prefix + "chat-api")
    spec = deployment.get("spec", {})
    require(
        spec.get("replicas") == 1
        and spec.get("minReadySeconds") == 5
        and spec.get("progressDeadlineSeconds") == 180
        and spec.get("strategy") == {"type": "Recreate"},
        "rollout settings differ",
    )
    selector = {"app.kubernetes.io/name": "chat-api", "app.kubernetes.io/component": "api"}
    require(spec.get("selector", {}).get("matchLabels") == selector, "workload selector differs")
    template = spec.get("template", {})
    workload_labels = {
        **selector,
        "app.kubernetes.io/instance": "insurance-hub-chat-api",
        "app.kubernetes.io/part-of": "insurance-hub",
        "app.kubernetes.io/managed-by": "kustomize",
        "environment": environment,
    }
    require(
        labels_include(template.get("metadata", {}).get("labels"), workload_labels)
        and deployment.get("metadata", {}).get("labels", {}).get("app.kubernetes.io/version")
        == version
        and template.get("metadata", {}).get("labels", {}).get("app.kubernetes.io/version")
        == version,
        "workload identity or version differs",
    )
    pod = template.get("spec", {})
    require(
        pod.get("automountServiceAccountToken") is False
        and pod.get("enableServiceLinks") is False
        and pod.get("terminationGracePeriodSeconds") == 30
        and pod.get("securityContext")
        == {
            "runAsNonRoot": True,
            "runAsUser": 65532,
            "runAsGroup": 65532,
            "fsGroup": 65532,
            "seccompProfile": {"type": "RuntimeDefault"},
        }
        and not pod.get("initContainers")
        and not pod.get("volumes"),
        "Pod security differs",
    )
    containers = pod.get("containers", [])
    require(
        len(containers) == 1 and containers[0].get("name") == "chat-api",
        "container inventory differs",
    )
    container = containers[0]
    image = container.get("image", "")
    if environment == "local-dev":
        require(
            image == f"insurance-hub-chat-api:1.0.0-local.{version[4:]}",
            "image identity differs",
        )
    elif version == RELEASE_VERSION:
        require(image == f"{QA_REGISTRY}:{RELEASE_VERSION}", "image identity differs")
    else:
        # A pinned release renders either its committed tag and digest or its substituted tag;
        # the bundle's image then selects the published version and digest.
        require(
            bool(QA_IMAGE.fullmatch(image)) or image == f"{QA_REGISTRY}:{version}",
            "image identity differs",
        )
    require(
        container.get("imagePullPolicy")
        == ("Never" if environment == "local-dev" else "IfNotPresent")
        and container.get("securityContext")
        == {
            "allowPrivilegeEscalation": False,
            "readOnlyRootFilesystem": True,
            "capabilities": {"drop": ["ALL"]},
        }
        and container.get("ports")
        == [
            {"name": "http", "containerPort": 8080, "protocol": "TCP"},
            {"name": "management", "containerPort": 8081, "protocol": "TCP"},
        ]
        and container.get("env")
        == [
            {
                "name": "SERVICE_INSTANCE_ID",
                "valueFrom": {"fieldRef": {"apiVersion": "v1", "fieldPath": "metadata.uid"}},
            }
        ]
        and container.get("envFrom") == [{"configMapRef": {"name": config["metadata"]["name"]}}],
        "container security, ports or configuration differs",
    )
    expected_probes = {
        "startupProbe": ({"path": "/livez", "port": "management", "scheme": "HTTP"}, 2, 3, 30),
        "livenessProbe": ({"path": "/livez", "port": "management", "scheme": "HTTP"}, 10, 3, 3),
        "readinessProbe": ({"path": "/readyz", "port": "management", "scheme": "HTTP"}, 5, 3, 2),
    }
    for name, (http_get, period, timeout, failures) in expected_probes.items():
        require(
            container.get(name)
            == {
                "httpGet": http_get,
                "periodSeconds": period,
                "timeoutSeconds": timeout,
                "failureThreshold": failures,
            },
            f"{name} differs",
        )

    business = resource(items, "Service", prefix + "chat-api")
    management = resource(items, "Service", prefix + "chat-api-management")
    for service, component in ((business, "api"), (management, "management")):
        require(
            labels_include(
                service.get("metadata", {}).get("labels"),
                {
                    "app.kubernetes.io/name": "chat-api",
                    "app.kubernetes.io/instance": "insurance-hub-chat-api",
                    "app.kubernetes.io/component": component,
                },
            ),
            "Service labels differ",
        )
    require(
        business.get("spec", {}).get("type") == "ClusterIP"
        and business.get("spec", {}).get("selector") == selector
        and business.get("spec", {}).get("ports")
        == [{"name": "http", "port": 80, "protocol": "TCP", "targetPort": "http"}]
        and management.get("spec", {}).get("type") == "ClusterIP"
        and management.get("spec", {}).get("selector") == selector
        and management.get("spec", {}).get("ports")
        == [{"name": "management", "port": 8081, "protocol": "TCP", "targetPort": "management"}],
        "Service contract differs",
    )
    policy = resource(items, "NetworkPolicy", prefix + "chat-api")
    policy_spec = policy.get("spec", {})
    require(
        policy_spec.get("podSelector", {}).get("matchLabels") == selector
        and policy_spec.get("policyTypes") == ["Ingress", "Egress"]
        and policy_spec.get("ingress", []) == expected_ingress(environment)
        and policy_spec.get("egress", []) == expected_egress(environment),
        "NetworkPolicy differs",
    )
    return items


class Target:
    """Exact catalog target selected before cluster access."""

    def __init__(self) -> None:
        self.service = SERVICE
        self.record = service_record(ROOT, SERVICE)
        self.environment = os.environ.get("DEPLOY_ENV", "")
        require(self.environment in self.record.get("environments", []), "DEPLOY_ENV is invalid")
        self.configuration = target_record(ROOT, self.record, self.environment)
        expected = {
            "DEPLOY_CONTEXT": self.configuration["context"],
            "DEPLOY_SVC_NS": self.configuration["namespace"],
            "DEPLOY_DATA_NS": self.configuration["dataNamespace"],
        }
        for name, value in expected.items():
            require(os.environ.get(name, "") == value, f"{name} differs from the catalog")
        self.context = expected["DEPLOY_CONTEXT"]
        self.namespace = expected["DEPLOY_SVC_NS"]
        self.data_namespace = expected["DEPLOY_DATA_NS"]
        self.deployment = f"{self.environment}-chat-api"
        self.business = f"{self.environment}-chat-api"
        self.management = f"{self.environment}-chat-api-management"
        self.kubectl_binary = os.environ.get("KUBECTL", "kubectl")

    def kubectl(self, *args: str, input_text: str | None = None, timeout: int = 30) -> str:
        return run(
            [self.kubectl_binary, "--context", self.context, "--namespace", self.namespace, *args],
            input_text=input_text,
            timeout=timeout,
        )

    def json(self, *args: str) -> dict[str, Any]:
        return json.loads(self.kubectl(*args, "-o", "json") or "{}")

    def coordinates(self) -> None:
        require(
            run([self.kubectl_binary, "config", "current-context"]).strip() == self.context,
            "active Kubernetes context differs",
        )
        namespace = self.json("get", "namespace", self.namespace)
        require(namespace.get("metadata", {}).get("name") == self.namespace, "namespace differs")

    def rendered(self) -> tuple[str, list[dict[str, Any]], str]:
        requested = os.environ.get("DEPLOY_IMAGE_REF", "")
        if self.configuration["mode"] == "flux":
            require(bool(QA_IMAGE.fullmatch(requested)), "select the immutable reviewed QA image")
            # Flux applies the overlay at the bundle's configuration revision.
            text = lifecycle.release_render(
                self,
                lambda overlay: run(
                    [os.environ.get("KUBECTL", "kubectl"), "kustomize", str(overlay)]
                ),
            )
            items = validate_render(self.environment, text)
            container = resource(items, "Deployment", self.deployment)["spec"]["template"]["spec"][
                "containers"
            ][0]
            container["image"] = lifecycle.release_image(self)
            require(container["image"] == requested, "QA image differs from the reviewed release")
            text = yaml.safe_dump_all(items, explicit_start=True, sort_keys=False)
            return text, items, requested
        text = render(self.environment)
        items = validate_render(self.environment, text)
        deployment = resource(items, "Deployment", self.deployment)
        image = deployment["spec"]["template"]["spec"]["containers"][0]["image"]
        require(
            bool(LOCAL_IMAGE.fullmatch(requested))
            and not requested.endswith("." + PLACEHOLDER_VERSION[4:]),
            "select the exact local Chat image for the source revision",
        )
        if requested:
            version = "git-" + requested.rsplit(".", 1)[1]
            deployment["spec"]["template"]["spec"]["containers"][0]["image"] = requested
            deployment["metadata"]["labels"]["app.kubernetes.io/version"] = version
            deployment["spec"]["template"]["metadata"]["labels"]["app.kubernetes.io/version"] = (
                version
            )
            config_map(items, f"{self.environment}-")["data"]["SERVICE_VERSION"] = version
            text = yaml.safe_dump_all(items, explicit_start=True, sort_keys=False)
            image = requested
        return text, items, image

    def live(self, items: list[dict[str, Any]], *, require_deployment: bool) -> None:
        """Check ownership before replacement and the complete desired contract after it."""

        def required(labels: dict[str, str]) -> dict[str, str]:
            if require_deployment:
                return labels
            return {key: value for key, value in labels.items() if key in OWNERSHIP_LABELS}

        desired_deployment = resource(items, "Deployment", self.deployment)
        desired_config = config_map(items, f"{self.environment}-")
        desired_image = desired_deployment["spec"]["template"]["spec"]["containers"][0]["image"]
        desired_version = desired_config["data"]["SERVICE_VERSION"]
        previous_image = os.environ.get("DEPLOY_PREVIOUS_IMAGE_REF", "")
        if previous_image:
            require(
                self.configuration["mode"] == "direct"
                and bool(
                    re.fullmatch(
                        r"insurance-hub-chat-api:1\.0\.0-local\.[0-9a-f]{12}", previous_image
                    )
                ),
                "DEPLOY_PREVIOUS_IMAGE_REF is valid only for a direct local rollout",
            )
        allowed_image_versions = {desired_image: desired_version}
        if previous_image and not require_deployment:
            allowed_image_versions[previous_image] = "git-" + previous_image.rsplit(".", 1)[1]
        observed_image = ""
        observed_versions: set[str] = set()

        for desired in items:
            kind = str(desired["kind"])
            name = str(desired["metadata"]["name"])
            actual = self.json("get", kind.lower(), name, "--ignore-not-found")
            if not actual:
                require(not require_deployment, f"{kind}/{name} is absent")
                continue
            desired_labels = desired.get("metadata", {}).get("labels", {})
            stable_labels = {
                key: value
                for key, value in desired_labels.items()
                if key != "app.kubernetes.io/version"
            }
            require(
                actual.get("kind") == kind
                and actual.get("metadata", {}).get("name") == name
                and actual.get("metadata", {}).get("namespace") == self.namespace
                and labels_include(
                    actual.get("metadata", {}).get("labels"), required(stable_labels)
                )
                and not actual.get("metadata", {}).get("ownerReferences")
                and not actual.get("metadata", {}).get("deletionTimestamp"),
                f"live {kind}/{name} identity differs",
            )
            if kind == "Deployment":
                observed_version = (
                    actual.get("metadata", {})
                    .get("labels", {})
                    .get("app.kubernetes.io/version", "")
                )
                require(
                    observed_version in allowed_image_versions.values(),
                    f"live Deployment/{name} version differs",
                )
                observed_versions.add(observed_version)
                expected = desired.get("spec", {})
                observed = actual.get("spec", {})
                require(
                    observed.get("replicas") in ({1} if require_deployment else {0, 1})
                    and observed.get("selector") == expected.get("selector")
                    and (
                        not require_deployment
                        or (
                            observed.get("strategy") == expected.get("strategy")
                            and observed.get("minReadySeconds") == expected.get("minReadySeconds")
                            and observed.get("progressDeadlineSeconds")
                            == expected.get("progressDeadlineSeconds")
                        )
                    ),
                    f"live Deployment/{name} rollout settings differ",
                )
                expected_template = expected.get("template", {})
                observed_template = observed.get("template", {})
                expected_labels = {
                    key: value
                    for key, value in expected_template.get("metadata", {})
                    .get("labels", {})
                    .items()
                    if key != "app.kubernetes.io/version"
                }
                require(
                    labels_include(
                        observed_template.get("metadata", {}).get("labels"),
                        required(expected_labels),
                    ),
                    f"live Deployment/{name} workload labels differ",
                )
                observed_workload_version = (
                    observed_template.get("metadata", {})
                    .get("labels", {})
                    .get("app.kubernetes.io/version", "")
                )
                require(
                    observed_workload_version in allowed_image_versions.values(),
                    f"live Deployment/{name} workload version differs",
                )
                observed_versions.add(observed_workload_version)
                expected_pod = expected_template.get("spec", {})
                observed_pod = observed_template.get("spec", {})
                require(
                    observed_pod.get("automountServiceAccountToken") is False
                    and observed_pod.get("enableServiceLinks") is False
                    and observed_pod.get("terminationGracePeriodSeconds")
                    == expected_pod.get("terminationGracePeriodSeconds")
                    and observed_pod.get("securityContext") == expected_pod.get("securityContext")
                    and observed_pod.get("serviceAccountName") in (None, "default")
                    and observed_pod.get("hostNetwork") is not True
                    and observed_pod.get("hostPID") is not True
                    and observed_pod.get("hostIPC") is not True
                    and not observed_pod.get("initContainers")
                    and not observed_pod.get("volumes"),
                    f"live Deployment/{name} pod security settings differ",
                )
                expected_containers = expected_pod.get("containers", [])
                observed_containers = observed_pod.get("containers", [])
                require(
                    len(expected_containers) == len(observed_containers) == 1,
                    f"live Deployment/{name} container inventory differs",
                )
                expected_container = expected_containers[0]
                observed_container = observed_containers[0]
                observed_image = observed_container.get("image", "")
                for field in (
                    "name",
                    "image",
                    "imagePullPolicy",
                    "securityContext",
                    "ports",
                    "env",
                    "envFrom",
                    "resources",
                    "command",
                    "args",
                    "workingDir",
                    "volumeMounts",
                    "lifecycle",
                ):
                    if field == "image":
                        require(
                            observed_container.get(field) in allowed_image_versions,
                            f"live Deployment/{name} container image differs",
                        )
                    elif require_deployment:
                        require(
                            observed_container.get(field) == expected_container.get(field),
                            f"live Deployment/{name} container {field} differs",
                        )
                for field in ("startupProbe", "livenessProbe", "readinessProbe"):
                    require(
                        not require_deployment
                        or matching_probe(
                            observed_container.get(field), expected_container.get(field)
                        ),
                        f"live Deployment/{name} container {field} differs",
                    )
                if require_deployment:
                    require(
                        actual.get("status", {}).get("availableReplicas") == 1,
                        f"live Deployment/{name} is not available",
                    )
            elif kind == "Service":
                observed = actual.get("spec", {})
                expected = desired.get("spec", {})
                require(
                    observed.get("type") == "ClusterIP"
                    and observed.get("selector") == expected.get("selector")
                    and (not require_deployment or observed.get("ports") == expected.get("ports"))
                    and not any(
                        field in observed
                        for field in ("externalIPs", "loadBalancerIP", "externalName")
                    ),
                    f"live Service/{name} differs or is externally exposed",
                )
            elif kind == "ConfigMap":
                actual_data = actual.get("data", {})
                desired_data = desired.get("data", {})
                actual_stable_data = {
                    key: value for key, value in actual_data.items() if key != "SERVICE_VERSION"
                }
                desired_stable_data = {
                    key: value for key, value in desired_data.items() if key != "SERVICE_VERSION"
                }
                observed_version = actual_data.get("SERVICE_VERSION", "")
                require(
                    (not require_deployment or actual_stable_data == desired_stable_data)
                    and observed_version in allowed_image_versions.values()
                    and not actual.get("binaryData")
                    and actual.get("immutable") in (None, False),
                    f"live ConfigMap/{name} differs",
                )
                observed_versions.add(observed_version)
            else:
                require(
                    kind == "NetworkPolicy"
                    and (
                        not require_deployment
                        or normalized_policy_spec(actual.get("spec"))
                        == normalized_policy_spec(desired.get("spec"))
                    ),
                    f"live {kind}/{name} differs",
                )

        if observed_image:
            require(
                observed_versions == {allowed_image_versions[observed_image]},
                "live Chat image and version identities differ",
            )


def check_render() -> None:
    environment = os.environ.get("DEPLOY_ENV", "")
    validate_render(environment, render(environment))


def secret_and_image(target: Target, image: str) -> None:
    require(not os.environ.get("DEPLOY_SECRET"), "Chat accepts no deployment Secret")
    if target.configuration["mode"] == "flux":
        require(
            bool(QA_IMAGE.fullmatch(image)),
            "QA image tag differs",
        )
        return
    require(
        bool(re.fullmatch(r"insurance-hub-chat-api:1\.0\.0-local\.[0-9a-f]{12}", image)),
        "local image tag differs",
    )
    details = json.loads(run([os.environ.get("DOCKER", "docker"), "image", "inspect", image]))
    require(len(details) == 1, "local image inspect differs")
    revision = (
        details[0].get("Config", {}).get("Labels", {}).get("org.opencontainers.image.revision", "")
    )
    require(
        bool(re.fullmatch(r"[0-9a-f]{40}", revision)) and revision[:12] == image.rsplit(".", 1)[1],
        "image source revision differs",
    )


def rollout(target: Target) -> None:
    seconds = ROLLOUT_TIMEOUT_SECONDS[target.environment]
    target.kubectl(
        "rollout",
        "status",
        f"deployment/{target.deployment}",
        f"--timeout={seconds}s",
        timeout=seconds + 30,
    )


def check_requested_route(target: Target) -> None:
    resources = run(
        [
            target.kubectl_binary,
            "--context",
            target.context,
            "api-resources",
            "--verbs=list",
            "-o",
            "name",
        ]
    )
    for kind in ("ingresses.networking.k8s.io", "httproutes.gateway.networking.k8s.io"):
        if kind not in resources.splitlines():
            continue
        listing = run(
            [
                target.kubectl_binary,
                "--context",
                target.context,
                "get",
                kind,
                "--all-namespaces",
                "-o",
                "json",
            ]
        )
        require(
            target.business not in listing and target.management not in listing,
            "public route references Go Chat",
        )


def _http(url: str) -> tuple[int, bytes]:
    try:
        with urllib.request.urlopen(url, timeout=3) as response:
            return response.status, response.read()
    except urllib.error.HTTPError as error:
        return error.code, error.read()


def validate_deployed_responses(
    liveness: tuple[int, bytes],
    readiness: tuple[int, bytes],
    non_upgrade: tuple[int, bytes],
    wrong_path: tuple[int, bytes],
) -> None:
    require(liveness == (200, b"live\n"), "deployed liveness contract differs")
    require(readiness == (200, b"ready\n"), "deployed readiness contract differs")
    require(non_upgrade[0] == 400, "deployed non-upgrade Chat contract differs")
    require(wrong_path == (404, b"404 page not found\n"), "deployed wrong-path contract differs")


def wait_for_readiness(url: str, timeout_seconds: float = 20, retry_seconds: float = 0.2) -> None:
    deadline = time.monotonic() + timeout_seconds
    while time.monotonic() < deadline:
        try:
            if _http(url) == (200, b"ready\n"):
                return
        except OSError:
            pass
        time.sleep(retry_seconds)
    raise DeploymentError("deployed readiness was not reachable")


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
    config = config_map(items, f"{target.environment}-")
    selector = deployment["spec"]["selector"]["matchLabels"]
    listing = target.json(
        "get", "pods", "-l", ",".join(f"{key}={value}" for key, value in sorted(selector.items()))
    )
    pods = [
        pod
        for pod in listing.get("items", [])
        if not pod.get("metadata", {}).get("deletionTimestamp")
    ]
    require(bool(pods), "no running Chat Pod to verify")
    container = deployment["spec"]["template"]["spec"]["containers"][0]["name"]
    expected: dict[str, str] = {}
    for pod in pods:
        expected = {
            "service_name": "chat-service",
            "service_namespace": "insurance-hub",
            "service_version": config["data"]["SERVICE_VERSION"],
            "service_instance_id": pod["metadata"]["uid"],
            "deployment_environment_name": target.environment,
            "service_implementation": "go",
        }
        logs = target.kubectl("logs", f"pod/{pod['metadata']['name']}", "-c", container)
        require(startup_identity_matches(logs, expected), "Chat runtime identity differs")
    return expected


def verify(target: Target, items: list[dict[str, Any]]) -> None:
    target.live(items, require_deployment=True)
    business_port, management_port = loopback_port(), loopback_port()
    with ExitStack() as forwards:
        for service, local_port, remote_port in (
            (target.business, business_port, 80),
            (target.management, management_port, 8081),
        ):
            try:
                forwards.enter_context(
                    OwnedPortForward(
                        PortForwardSpec(
                            context=target.context,
                            namespace=target.namespace,
                            resource=f"service/{service}",
                            local_port=local_port,
                            remote_port=remote_port,
                        ),
                        cwd=ROOT,
                        env=safe_environment(),
                        startup_seconds=20,
                        teardown_seconds=5,
                        kubectl=target.kubectl_binary,
                    )
                )
            except AdministrationError as error:
                raise DeploymentError(str(error)) from error
        wait_for_readiness(f"http://127.0.0.1:{management_port}/readyz")
        validate_deployed_responses(
            _http(f"http://127.0.0.1:{management_port}/livez"),
            _http(f"http://127.0.0.1:{management_port}/readyz"),
            _http(f"http://127.0.0.1:{business_port}/ws/chat/main/test"),
            _http(f"http://127.0.0.1:{business_port}/ws/chat/main"),
        )
    identity = verify_runtime_identity(target, items)
    print(f"Chat runtime identity passed: {identity}")


def stop(target: Target, _items: list[dict[str, Any]]) -> None:
    target.kubectl("scale", f"deployment/{target.deployment}", "--replicas=0", "--timeout=60s")
    deadline = time.monotonic() + 90
    while time.monotonic() < deadline:
        if (
            target.json("get", "deployment", target.deployment).get("status", {}).get("replicas", 0)
            == 0
        ):
            return
        time.sleep(1)
    raise DeploymentError("Chat stop exceeded 90 seconds")


def qa_release_ownership() -> None:
    """Require Chat's QA workload to be owned only by its release bundle."""
    resources = yaml.safe_load((ROOT / "k8s/overlays/qa/svc/kustomization.yaml").read_text())[
        "resources"
    ]
    require(
        isinstance(resources, list) and all(isinstance(item, str) for item in resources),
        "QA service aggregate resources are invalid",
    )
    require(
        "./chat" not in resources
        and not [item for item in resources if item.startswith("./chat/")],
        "shared QA ownership must not activate Chat",
    )
    flux_resources = yaml.safe_load((ROOT / "k8s/flux/qa/kustomization.yaml").read_text())[
        "resources"
    ]
    require(
        flux_resources.count("./releases/chat/release.yaml") == 1,
        "QA Chat release owner must be included exactly once",
    )
    bundle = list(yaml.safe_load_all((ROOT / "k8s/flux/qa/releases/chat/release.yaml").read_text()))
    owners = [item for item in bundle if item.get("kind") == "Kustomization"]
    sources = [item for item in bundle if item.get("kind") == "GitRepository"]
    require(
        len(bundle) == 2
        and len(owners) == 1
        and len(sources) == 1
        and owners[0]["metadata"]["name"] == "qa-chat-api"
        and owners[0]["spec"]["sourceRef"]
        == {"kind": "GitRepository", "name": sources[0]["metadata"]["name"]}
        and not owners[0]["spec"].get("dependsOn"),
        "QA Chat release bundle must contain one source and its API owner",
    )


def validate_route_authority(environment: str) -> None:
    vue = yaml.safe_load(
        (ROOT / f"k8s/overlays/{environment}/svc/web-vue/legacy/kustomization.yaml").read_text()
    )
    generators = vue.get("configMapGenerator", [])
    values = [
        literal
        for generator in generators
        for literal in generator.get("literals", [])
        if literal.startswith("CHAT_URL=")
    ]
    require(
        values == [f"CHAT_URL={EXPECTED_CHAT_ROUTES[environment]}"],
        "Vue Chat route authority differs",
    )


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Validate Chat deployment manifests")
    parser.add_argument("operation", choices=("render", "check"))
    operation = parser.parse_args(argv).operation
    environments = (
        [os.environ.get("DEPLOY_ENV", "")] if operation == "render" else ["local-dev", "qa"]
    )
    for environment in environments:
        require(environment in {"local-dev", "qa"}, "DEPLOY_ENV is invalid")
        text = render(environment)
        validate_render(environment, text)
        if operation == "render":
            sys.stdout.write(text)
    if operation == "check":
        qa_release_ownership()
        for environment in ("local-dev", "qa"):
            validate_route_authority(environment)
        print("chat-deployment-check: local-dev/QA renders and QA release ownership passed")
    return 0


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except (
        DeploymentError,
        SharedDeploymentError,
        AdministrationError,
        CommandError,
        OSError,
        ValueError,
    ) as error:
        print(f"chat-deployment-check: {error}", file=sys.stderr)
        raise SystemExit(1) from error
