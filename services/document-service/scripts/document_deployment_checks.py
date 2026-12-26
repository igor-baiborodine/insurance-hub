#!/usr/bin/env python3
"""Document deployment guards and service-owned verification hooks."""

from __future__ import annotations

import json
import os
import re
import socket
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
from scripts.go.service import release  # noqa: E402
from scripts.go.service.configuration import service_record, target_record  # noqa: E402
from scripts.go.service.deployment import (  # noqa: E402
    DeploymentError as SharedDeploymentError,
)
from scripts.go.service.tooling_contracts import (  # noqa: E402
    OwnedPortForward,
    PortForwardSpec,
    loopback_port,
)
from scripts.python.process_runner import CommandError, run_command  # noqa: E402

SERVICE = "document"
EXPECTED_KINDS = {"ConfigMap", "Deployment", "Service", "NetworkPolicy"}
QUALIFICATION_CLIENT_LABEL = "insurance-hub.io/document-qualification-client"
BUSINESS_CLIENT_LABEL = "insurance-hub.io/document-business-client"
PROBE_IMAGE = (
    "docker.io/curlimages/curl:8.16.0@"
    "sha256:463eaf6072688fe96ac64fa623fe73e1dbe25d8ad6c34404a669ad3ce1f104b6"
)
FORBIDDEN_TEXT = (
    "persistentvolumeclaim",
    "elasticsearch",
    "insecure_skip_verify",
    "migrator-creds",
    "admin-target",
)
ROLLOUT_TIMEOUT_SECONDS = {"local-dev": 180, "qa": 600}
PLACEHOLDER_VERSION = "git-000000000000"
# Before replacement, live objects need only these ownership labels; the rest may be added.
OWNERSHIP_LABELS = {"app.kubernetes.io/name", "app.kubernetes.io/component", "environment"}
QA_REGISTRY = "ghcr.io/igor-baiborodine/insurance-hub/document-api"
QA_IMAGE = re.compile(re.escape(QA_REGISTRY) + r":1\.[0-9]+\.[0-9]+@sha256:[0-9a-f]{64}")
# The QA overlay commits the variable that its release bundle substitutes.
RELEASE_VERSION = "${DOCUMENT_SERVICE_VERSION}"
LOCAL_IMAGE = re.compile(r"insurance-hub-document-api:1\.[0-9]+\.[0-9]+-local\.[0-9a-f]{12}")
NETWORK_POLICY_CONVERGENCE_SECONDS = 4
# The initialization Job migrates with the enrolled target and the migrator credential only.
INIT_SELECTOR = {
    "app.kubernetes.io/name": "document-init",
    "app.kubernetes.io/component": "administration",
}
ADMIN_DIRECTORY = "/etc/document-admin"
QA_ADMINISTRATION_PATH = "./k8s/overlays/qa/svc/document/administration"
HISTORY_STATES = {"uninitialized", "pending", "version=1", "version=2"}
# resource-verify reads this fixed synthetic object; the target must already hold it.
RESOURCE_PROBE_KEY = "2026/02/SYN-362.pdf"
DNS_EGRESS = {
    "to": [
        {
            "namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "kube-system"}},
            "podSelector": {"matchLabels": {"k8s-app": "kube-dns"}},
        }
    ],
    "ports": [
        {"port": 53, "protocol": "UDP"},
        {"port": 53, "protocol": "TCP"},
    ],
}
EXPECTED_SYNTHETIC_LOOKUP = sorted(
    [
        ("SYN-362", "JVBERi0zNjI="),
        ("SYN-362", "JVBERi0zNjI="),
        ("SYN-362", "JVBERi1PQkpFQ1QtMzYy"),
    ]
)


class DeploymentError(RuntimeError):
    """Document deployment state differs from the accepted contract."""


def require(condition: object, message: str) -> None:
    if not condition:
        raise DeploymentError(message)


def accepted_shared_lookup(payload: Any) -> bool:
    if not isinstance(payload, dict) or not isinstance(payload.get("documents"), list):
        return False
    records = payload["documents"]
    if not records:
        return True
    if not all(isinstance(item, dict) for item in records):
        return False
    pairs = [(item.get("policyNumber"), item.get("content")) for item in records]
    if not all(isinstance(policy, str) and isinstance(content, str) for policy, content in pairs):
        return False
    return sorted(pairs) == EXPECTED_SYNTHETIC_LOOKUP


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
        activity="Document deployment command",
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
    pattern = re.compile(re.escape(prefix + "document-config-") + r"[a-z0-9]{10}")
    matches = [
        item
        for item in items
        if item.get("kind") == "ConfigMap"
        and pattern.fullmatch(str(item.get("metadata", {}).get("name", "")))
    ]
    require(len(matches) == 1, "expected exactly one generated Document ConfigMap")
    return matches[0]


def labels_include(actual: Any, expected: Any) -> bool:
    return (
        isinstance(actual, dict)
        and isinstance(expected, dict)
        and all(actual.get(key) == value for key, value in expected.items())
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


def image_revision(image: str) -> str:
    details = json.loads(run([os.environ.get("DOCKER", "docker"), "image", "inspect", image]))
    require(len(details) == 1, "local image inspect differs")
    revision = (
        details[0].get("Config", {}).get("Labels", {}).get("org.opencontainers.image.revision", "")
    )
    require(
        bool(re.fullmatch(r"[0-9a-f]{40}", revision)) and revision[:12] == image.rsplit(".", 1)[1],
        "image source revision differs",
    )
    return revision


def expected_ingress(environment: str) -> list[dict[str, Any]]:
    namespace = "local-dev-all" if environment == "local-dev" else "qa-svc"
    client_labels = {
        "app.kubernetes.io/name": "agent-portal-gateway-legacy",
        "app.kubernetes.io/instance": "insurance-hub-agent-portal-gateway-legacy",
        "app.kubernetes.io/component": "gateway",
        "environment": environment,
        BUSINESS_CLIENT_LABEL: "true",
    }
    return [
        {
            "from": [
                {
                    "namespaceSelector": {
                        "matchLabels": {"kubernetes.io/metadata.name": namespace}
                    },
                    "podSelector": {"matchLabels": client_labels},
                }
            ],
            "ports": [{"port": 8080, "protocol": "TCP"}],
        }
    ]


def database_egress(environment: str) -> dict[str, Any]:
    data_namespace = "local-dev-all" if environment == "local-dev" else "qa-data"
    return {
        "to": [
            {
                "namespaceSelector": {
                    "matchLabels": {"kubernetes.io/metadata.name": data_namespace}
                },
                "podSelector": {
                    "matchLabels": {"cnpg.io/cluster": f"{environment}-postgres-document"}
                },
            }
        ],
        "ports": [{"port": 5432, "protocol": "TCP"}],
    }


def expected_egress(environment: str) -> list[dict[str, Any]]:
    service_namespace = "local-dev-all" if environment == "local-dev" else "qa-svc"
    data_namespace = "local-dev-all" if environment == "local-dev" else "qa-data"
    minio_namespace = f"{environment}-minio-document"
    result = [
        DNS_EGRESS,
        database_egress(environment),
        {
            "to": [
                {
                    "namespaceSelector": {
                        "matchLabels": {"kubernetes.io/metadata.name": minio_namespace}
                    }
                }
            ],
            "ports": [{"port": 9000, "protocol": "TCP"}],
        },
    ]
    if environment == "qa":
        result.append(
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
            }
        )
    result.extend(
        [
            {
                "to": [
                    {
                        "namespaceSelector": {
                            "matchLabels": {"kubernetes.io/metadata.name": data_namespace}
                        },
                        "podSelector": {
                            "matchLabels": {
                                "strimzi.io/cluster": f"{environment}-kafka",
                                "strimzi.io/component-type": "kafka",
                            }
                        },
                    }
                ],
                "ports": [{"port": 9093, "protocol": "TCP"}],
            },
            {
                "to": [
                    {
                        "namespaceSelector": {
                            "matchLabels": {"kubernetes.io/metadata.name": service_namespace}
                        },
                        "podSelector": {"matchLabels": {"app": "jsreport"}},
                    }
                ],
                "ports": [{"port": 5488, "protocol": "TCP"}],
            },
        ]
    )
    require(bool(service_namespace), "service namespace is unresolved")
    return result


def expected_init_policy(environment: str) -> dict[str, Any]:
    """The Job admits no ingress and reaches only DNS and its own PostgreSQL cluster."""
    return {
        "podSelector": {"matchLabels": INIT_SELECTOR},
        "policyTypes": ["Ingress", "Egress"],
        "ingress": [],
        "egress": [DNS_EGRESS, database_egress(environment)],
    }


def render_administration(environment: str) -> str:
    record = service_record(ROOT, SERVICE)
    target = target_record(ROOT, record, environment)
    return run(
        [
            os.environ.get("KUBECTL", "kubectl"),
            "kustomize",
            str(ROOT / target["initialization"]["overlay"]),
        ]
    )


def validate_administration(environment: str, text: str) -> dict[str, Any]:
    """Check the migrate-only initialization Job and the egress policy that confines it."""
    record = service_record(ROOT, SERVICE)
    target = target_record(ROOT, record, environment)
    try:
        job, network = release.administration_documents(text, record, target)
    except release.ReleaseSelectionError as error:
        raise DeploymentError(str(error)) from error
    pod = job["spec"]["template"]["spec"]
    require(
        job["metadata"]["namespace"] == target["namespace"]
        and pod.get("automountServiceAccountToken") is False
        and pod.get("enableServiceLinks") is False
        and pod.get("restartPolicy") == "Never"
        and pod.get("securityContext", {}).get("runAsNonRoot") is True,
        "Document administration Pod isolation differs",
    )
    [migrate] = pod["containers"]
    expected_timeout = "${MIGRATION_TIMEOUT}" if environment == "qa" else "120s"
    require(
        migrate["command"] == ["/document-migrate"]
        and migrate["args"]
        == [
            "--operation=migrate",
            f"--environment={environment}",
            f"--context={target['context']}",
            f"--target-file={ADMIN_DIRECTORY}/target/target.json",
            f"--database-url-file={ADMIN_DIRECTORY}/migrator/database-url",
            f"--ca-file={ADMIN_DIRECTORY}/migrator/ca.crt",
            f"--timeout={expected_timeout}",
        ]
        and migrate.get("securityContext", {}).get("readOnlyRootFilesystem") is True
        and migrate.get("securityContext", {}).get("allowPrivilegeEscalation") is False,
        "Document administration migrator command or arguments differ",
    )
    mounts = {
        mount["name"]: (mount["mountPath"], mount.get("readOnly"))
        for mount in migrate.get("volumeMounts", [])
    }
    secrets = {volume["name"]: volume["secret"]["secretName"] for volume in pod["volumes"]}
    require(
        mounts
        == {
            "target": (f"{ADMIN_DIRECTORY}/target", True),
            "migrator": (f"{ADMIN_DIRECTORY}/migrator", True),
        }
        and secrets
        == {
            "target": f"{environment}-document-postgres-admin-target",
            "migrator": f"{environment}-document-postgres-migrator-creds",
        },
        "Document administration Secret binding differs",
    )
    require(
        network is not None
        and {"ingress": [], "egress": [], **network["spec"]} == expected_init_policy(environment),
        "Document initialization egress must allow only DNS and the Document PostgreSQL cluster",
    )
    return job


def validate_render(environment: str, text: str) -> list[dict[str, Any]]:
    require(environment in {"local-dev", "qa"}, "deployment environment is invalid")
    lower = text.lower()
    require(not any(value in lower for value in FORBIDDEN_TEXT), "forbidden dependency is present")
    items = documents(text)
    require(bool(items), "render produced no resources")
    require({item.get("kind") for item in items} == EXPECTED_KINDS, "resource kinds differ")
    require(len(items) == 5, "Document resource inventory differs")
    prefix = f"{environment}-"
    config = config_map(items, prefix)
    expected_names = {
        "ConfigMap": {config["metadata"]["name"]},
        "Deployment": {prefix + "document-api"},
        "Service": {prefix + "document-api", prefix + "document-api-management"},
        "NetworkPolicy": {prefix + "document-api"},
    }
    for kind, names in expected_names.items():
        actual = {
            item.get("metadata", {}).get("name") for item in items if item.get("kind") == kind
        }
        require(actual == names, f"{kind} identity differs")
    namespace = "local-dev-all" if environment == "local-dev" else "qa-svc"
    for item in items:
        metadata = item.get("metadata", {})
        require(metadata.get("namespace") in (None, namespace), "resource namespace differs")
        require(
            labels_include(
                metadata.get("labels", {}),
                {
                    "app.kubernetes.io/name": "document-api",
                    "app.kubernetes.io/part-of": "insurance-hub",
                },
            ),
            "resource labels differ",
        )

    data = config.get("data", {})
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
    expected_config = {
        "SERVICE_NAME": "document-service",
        "DEPLOYMENT_ENVIRONMENT": environment,
        "HTTP_ADDR": "0.0.0.0:8080",
        "GRPC_ADDR": "127.0.0.1:9090",
        "HEALTH_ADDR": "0.0.0.0:8081",
        "REQUEST_TIMEOUT": "4s",
        "PROBE_TIMEOUT": "2s",
        "SHUTDOWN_TIMEOUT": "10s",
        "HTTP_READ_HEADER_TIMEOUT": "5s",
        "HTTP_READ_TIMEOUT": "10s",
        "HTTP_WRITE_TIMEOUT": "10s",
        "HTTP_IDLE_TIMEOUT": "30s",
        "HTTP_MAX_HEADER_BYTES": "16384",
        "HTTP_MAX_BODY_BYTES": "4096",
        "GRPC_MAX_RECV_BYTES": "25165824",
        "GRPC_MAX_SEND_BYTES": "25165824",
        "DB_MAX_CONNS": "4",
        "DB_CONNECT_TIMEOUT": "3s",
        "DB_ACQUIRE_TIMEOUT": "1s",
        "DB_QUERY_TIMEOUT": "2s",
        "STARTUP_TIMEOUT": "10s",
        "MINIO_BUCKET": "policies",
        "MINIO_FETCH_TIMEOUT": "3s",
        "DOCUMENT_MAX_BYTES": "8388608",
        "DOCUMENT_RESPONSE_MAX_BYTES": "16777216",
        "HTTP_RESPONSE_MAX_BYTES": "25165824",
        "DOCUMENT_MAX_CONCURRENT_LOOKUPS": "2",
        "LOG_LEVEL": "info",
        "OTEL_ENABLED": "false" if environment == "local-dev" else "true",
        "EVENT_WORKERS_ENABLED": "true",
        "SERVICE_VERSION": version,
    }
    expected_config.update(
        {
            "KAFKA_BROKERS": (
                "local-dev-kafka-kafka-bootstrap:9093"
                if environment == "local-dev"
                else "qa-kafka-kafka-bootstrap.qa-data.svc:9093"
            ),
            "KAFKA_GROUP": "document-service",
            "KAFKA_REGISTERED_TOPIC": "policy-registered",
            "KAFKA_CA_FILE": "/etc/document-service/kafka/ca.crt",
            "JSREPORT_URL": (
                "http://local-dev-jsreport.local-dev-all.svc.cluster.local:5488"
                if environment == "local-dev"
                else "http://qa-jsreport.qa-svc.svc.cluster.local:5488"
            ),
        }
    )
    if environment == "qa":
        expected_config["OTEL_EXPORTER_OTLP_ENDPOINT"] = (
            "http://qa-alloy.qa-monitoring.svc.cluster.local:4317"
        )
        expected_config["MINIO_CA_FILE"] = "/etc/document-service/minio/ca.crt"
    require(data == expected_config, "runtime configuration differs")

    deployment = resource(items, "Deployment", prefix + "document-api")
    spec = deployment.get("spec", {})
    require(
        spec.get("replicas") == 1
        and spec.get("minReadySeconds") == 5
        and spec.get("progressDeadlineSeconds") == 180
        and spec.get("strategy") == {"type": "Recreate"},
        "rollout settings differ",
    )
    selector = {
        "app.kubernetes.io/name": "document-api",
        "app.kubernetes.io/component": "api",
    }
    require(spec.get("selector", {}).get("matchLabels") == selector, "workload selector differs")
    template = spec.get("template", {})
    template_labels = template.get("metadata", {}).get("labels")
    require(
        labels_include(
            template_labels,
            {
                **selector,
                "app.kubernetes.io/instance": "insurance-hub-document-api",
                "app.kubernetes.io/part-of": "insurance-hub",
                "app.kubernetes.io/managed-by": "kustomize",
                "environment": environment,
            },
        )
        and deployment.get("metadata", {}).get("labels", {}).get("app.kubernetes.io/version")
        == version
        and labels_include(template_labels, {"app.kubernetes.io/version": version}),
        "workload identity or version differs",
    )
    pod = template.get("spec", {})
    expected_volumes = [
        {
            "name": "postgres-ca",
            "secret": {
                "secretName": prefix + "document-postgres-reader-creds",
                "items": [{"key": "ca.crt", "path": "ca.crt"}],
                "defaultMode": 420,
            },
        },
        {
            "name": "minio-ca",
            "secret": {
                "secretName": prefix + "document-minio-reader-creds",
                "items": [{"key": "ca.crt", "path": "ca.crt"}],
                "defaultMode": 420,
            },
        },
    ]
    expected_volumes.extend(
        [
            {
                "name": "postgres-writer-ca",
                "secret": {
                    "secretName": prefix + "document-postgres-writer-creds",
                    "items": [{"key": "ca.crt", "path": "ca.crt"}],
                    "defaultMode": 292,
                },
            },
            {
                "name": "kafka-ca",
                "secret": {
                    "secretName": prefix + "document-kafka-ca",
                    "items": [{"key": "ca.crt", "path": "ca.crt"}],
                    "defaultMode": 292,
                },
            },
        ]
    )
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
        and pod.get("volumes") == expected_volumes
        and not pod.get("initContainers")
        and pod.get("serviceAccountName") in (None, "default"),
        "Pod security or data boundary differs",
    )
    containers = pod.get("containers", [])
    require(len(containers) == 1, "container inventory differs")
    container = containers[0]
    image = container.get("image", "")
    if environment == "local-dev":
        require(
            image == "insurance-hub-document-api:1.0.0-local.000000000000",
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
    expected_mounts = [
        {
            "name": "postgres-ca",
            "mountPath": "/etc/document-service/postgres",
            "readOnly": True,
        },
        {
            "name": "minio-ca",
            "mountPath": "/etc/document-service/minio",
            "readOnly": True,
        },
    ]
    expected_mounts = [
        {
            "name": "postgres-writer-ca",
            "mountPath": "/etc/document-service/postgres-writer",
            "readOnly": True,
        },
        {
            "name": "kafka-ca",
            "mountPath": "/etc/document-service/kafka",
            "readOnly": True,
        },
        *expected_mounts,
    ]
    require(
        container.get("name") == "document-api"
        and container.get("imagePullPolicy")
        == ("Never" if environment == "local-dev" else "IfNotPresent")
        and container.get("securityContext")
        == {
            "allowPrivilegeEscalation": False,
            "readOnlyRootFilesystem": True,
            "capabilities": {"drop": ["ALL"]},
        }
        and container.get("resources")
        == {
            "requests": {"cpu": "100m", "memory": "64Mi"},
            "limits": {"cpu": "300m", "memory": "256Mi"},
        }
        and container.get("volumeMounts") == expected_mounts,
        "container security or resources differ",
    )
    expected_environment = [
        {
            "name": "DOCUMENT_DATABASE_URL",
            "valueFrom": {
                "secretKeyRef": {
                    "name": prefix + "document-postgres-reader-creds",
                    "key": "database-url",
                }
            },
        },
        {
            "name": "MINIO_ENDPOINT",
            "valueFrom": {
                "secretKeyRef": {
                    "name": prefix + "document-minio-reader-creds",
                    "key": "endpoint",
                }
            },
        },
        {
            "name": "MINIO_ACCESS_KEY",
            "valueFrom": {
                "secretKeyRef": {
                    "name": prefix + "document-minio-reader-creds",
                    "key": "access-key",
                }
            },
        },
        {
            "name": "MINIO_SECRET_KEY",
            "valueFrom": {
                "secretKeyRef": {
                    "name": prefix + "document-minio-reader-creds",
                    "key": "secret-key",
                }
            },
        },
    ]
    expected_environment.extend(
        [
            {
                "name": "DOCUMENT_WRITER_DATABASE_URL",
                "valueFrom": {
                    "secretKeyRef": {
                        "name": prefix + "document-postgres-writer-creds",
                        "key": "database-url",
                    }
                },
            },
            {
                "name": "MINIO_WRITER_ACCESS_KEY",
                "valueFrom": {
                    "secretKeyRef": {
                        "name": prefix + "document-minio-writer-creds",
                        "key": "access-key",
                    }
                },
            },
            {
                "name": "MINIO_WRITER_SECRET_KEY",
                "valueFrom": {
                    "secretKeyRef": {
                        "name": prefix + "document-minio-writer-creds",
                        "key": "secret-key",
                    }
                },
            },
        ]
    )
    expected_environment.append(
        {
            "name": "SERVICE_INSTANCE_ID",
            "valueFrom": {"fieldRef": {"apiVersion": "v1", "fieldPath": "metadata.uid"}},
        }
    )
    require(
        container.get("env") == expected_environment
        and container.get("envFrom") == [{"configMapRef": {"name": config["metadata"]["name"]}}],
        "runtime identity or configuration linkage differs",
    )
    ports = {(item.get("name"), item.get("containerPort")) for item in container.get("ports", [])}
    require(
        ports == {("http", 8080), ("management", 8081)},
        "container ports differ",
    )
    probes = {
        "startupProbe": ({"path": "/livez", "port": "management", "scheme": "HTTP"}, 2, 3, 30),
        "livenessProbe": ({"path": "/livez", "port": "management", "scheme": "HTTP"}, 10, 3, 3),
        "readinessProbe": ({"path": "/readyz", "port": "management", "scheme": "HTTP"}, 5, 3, 2),
    }
    for name, (http_get, period, timeout, failures) in probes.items():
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

    business = resource(items, "Service", prefix + "document-api")
    management = resource(items, "Service", prefix + "document-api-management")
    for service, component in ((business, "api"), (management, "management")):
        require(
            labels_include(
                service.get("metadata", {}).get("labels"),
                {
                    "app.kubernetes.io/name": "document-api",
                    "app.kubernetes.io/instance": "insurance-hub-document-api",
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
        "management Service differs",
    )
    policy = resource(items, "NetworkPolicy", prefix + "document-api")
    require(
        policy.get("spec", {}).get("podSelector", {}).get("matchLabels") == selector
        and policy.get("spec", {}).get("policyTypes") == ["Ingress", "Egress"]
        and policy.get("spec", {}).get("ingress", []) == expected_ingress(environment)
        and policy.get("spec", {}).get("egress", []) == expected_egress(environment),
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
        self.deployment = f"{self.environment}-document-api"
        self.business = f"{self.environment}-document-api"
        self.management = f"{self.environment}-document-api-management"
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
            "select the exact local Document image for the source revision",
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
        desired_image = desired_deployment["spec"]["template"]["spec"]["containers"][0]["image"]
        desired_config = config_map(items, f"{self.environment}-")
        previous_image = os.environ.get("DEPLOY_PREVIOUS_IMAGE_REF", "")
        if previous_image:
            require(
                self.configuration["mode"] == "direct"
                and bool(LOCAL_IMAGE.fullmatch(previous_image)),
                "DEPLOY_PREVIOUS_IMAGE_REF is valid only for a direct local rollout",
            )
        allowed_images = {desired_image}
        allowed_versions = {
            desired_deployment.get("metadata", {})
            .get("labels", {})
            .get("app.kubernetes.io/version"),
            desired_config.get("data", {}).get("SERVICE_VERSION"),
        }
        if previous_image and not require_deployment:
            allowed_images.add(previous_image)
            allowed_versions.add("git-" + previous_image.rsplit(".", 1)[1])
        allowed_versions.discard(None)

        for desired in items:
            kind = str(desired.get("kind", ""))
            metadata = desired.get("metadata", {})
            name = metadata.get("name", "")
            actual = self.json("get", kind.lower(), name, "--ignore-not-found")
            if not actual:
                require(not require_deployment, f"{kind}/{name} is absent")
                continue
            expected_labels = {
                key: value
                for key, value in metadata.get("labels", {}).items()
                if key != "app.kubernetes.io/version"
            }
            require(
                actual.get("kind") == kind
                and actual.get("metadata", {}).get("name") == name
                and actual.get("metadata", {}).get("namespace") == self.namespace
                and labels_include(
                    actual.get("metadata", {}).get("labels"), required(expected_labels)
                )
                and not actual.get("metadata", {}).get("ownerReferences")
                and not actual.get("metadata", {}).get("deletionTimestamp"),
                f"live {kind}/{name} identity differs",
            )
            if kind == "ConfigMap":
                desired_data = desired.get("data", {})
                actual_data = actual.get("data", {})
                require(
                    {key: value for key, value in actual_data.items() if key != "SERVICE_VERSION"}
                    == {
                        key: value
                        for key, value in desired_data.items()
                        if key != "SERVICE_VERSION"
                    }
                    and actual_data.get("SERVICE_VERSION") in allowed_versions,
                    f"live ConfigMap/{name} differs",
                )
            elif kind == "Service":
                actual_spec = actual.get("spec", {})
                desired_spec = desired.get("spec", {})
                require(
                    actual_spec.get("type") == "ClusterIP"
                    and actual_spec.get("selector") == desired_spec.get("selector")
                    and (
                        not require_deployment
                        or actual_spec.get("ports") == desired_spec.get("ports")
                    )
                    and not any(
                        field in actual_spec
                        for field in ("externalIPs", "loadBalancerIP", "externalName")
                    ),
                    f"live Service/{name} differs or is externally exposed",
                )
            elif kind == "NetworkPolicy":
                require(
                    not require_deployment
                    or normalized_policy_spec(actual.get("spec"))
                    == normalized_policy_spec(desired.get("spec")),
                    f"live NetworkPolicy/{name} differs",
                )
            else:
                require(kind == "Deployment", f"unsupported live resource kind: {kind}")
                desired_spec = desired.get("spec", {})
                actual_spec = actual.get("spec", {})
                desired_template = desired_spec.get("template", {})
                actual_template = actual_spec.get("template", {})
                desired_pod = desired_template.get("spec", {})
                actual_pod = actual_template.get("spec", {})
                desired_template_labels = desired_template.get("metadata", {}).get("labels", {})
                require(
                    actual_spec.get("selector") == desired_spec.get("selector")
                    and (
                        not require_deployment
                        or (
                            actual_spec.get("strategy") == desired_spec.get("strategy")
                            and actual_spec.get("minReadySeconds")
                            == desired_spec.get("minReadySeconds")
                            and actual_spec.get("progressDeadlineSeconds")
                            == desired_spec.get("progressDeadlineSeconds")
                        )
                    )
                    and actual_spec.get("replicas")
                    in ({desired_spec.get("replicas")} if require_deployment else {0, 1})
                    and labels_include(
                        actual_template.get("metadata", {}).get("labels"),
                        required(
                            {
                                key: value
                                for key, value in desired_template_labels.items()
                                if key != "app.kubernetes.io/version"
                            }
                        ),
                    )
                    and actual.get("metadata", {})
                    .get("labels", {})
                    .get("app.kubernetes.io/version")
                    in allowed_versions
                    and actual_template.get("metadata", {})
                    .get("labels", {})
                    .get("app.kubernetes.io/version")
                    in allowed_versions
                    and actual_pod.get("automountServiceAccountToken") is False
                    and actual_pod.get("enableServiceLinks") is False
                    and actual_pod.get("terminationGracePeriodSeconds") == 30
                    and actual_pod.get("securityContext") == desired_pod.get("securityContext")
                    and actual_pod.get("serviceAccountName") in (None, "default")
                    and not actual_pod.get("initContainers")
                    and (
                        # A direct replacement may move the workload to other Secret references.
                        not (require_deployment or self.configuration["mode"] == "flux")
                        or actual_pod.get("volumes", []) == desired_pod.get("volumes", [])
                    ),
                    f"live Deployment/{name} differs",
                )
                desired_containers = desired_pod.get("containers", [])
                actual_containers = actual_pod.get("containers", [])
                require(
                    len(desired_containers) == len(actual_containers) == 1,
                    f"live Deployment/{name} container inventory differs",
                )
                desired_container = desired_containers[0]
                actual_container = actual_containers[0]
                for field in (
                    "name",
                    "image",
                    "imagePullPolicy",
                    "securityContext",
                    "ports",
                    "env",
                    "envFrom",
                    "resources",
                    "volumeMounts",
                ):
                    if field == "image":
                        require(
                            actual_container.get(field) in allowed_images,
                            f"live Deployment/{name} container image differs",
                        )
                    elif require_deployment:
                        require(
                            actual_container.get(field) == desired_container.get(field),
                            f"live Deployment/{name} container {field} differs",
                        )
                for field in ("startupProbe", "livenessProbe", "readinessProbe"):
                    require(
                        not require_deployment
                        or matching_probe(
                            actual_container.get(field), desired_container.get(field)
                        ),
                        f"live Deployment/{name} container {field} differs",
                    )
                if require_deployment:
                    require(
                        actual.get("status", {}).get("availableReplicas")
                        == desired_spec.get("replicas"),
                        f"live Deployment/{name} is not available",
                    )
        if require_deployment and self.configuration["mode"] == "flux":
            self.require_running_image_digest(resource(items, "Deployment", self.deployment))

    def require_running_image_digest(self, desired: dict[str, Any]) -> None:
        expected = os.environ.get("DEPLOY_IMAGE_DIGEST", "")
        require(
            bool(re.fullmatch(r"sha256:[0-9a-f]{64}", expected)),
            "DEPLOY_IMAGE_DIGEST is required for QA live verification",
        )
        selector = desired["spec"]["selector"]["matchLabels"]
        listing = self.json(
            "get",
            "pods",
            "-l",
            ",".join(f"{key}={value}" for key, value in sorted(selector.items())),
        )
        pods = [
            item
            for item in listing.get("items", [])
            if not item.get("metadata", {}).get("deletionTimestamp")
        ]
        require(len(pods) == desired["spec"]["replicas"], "running Document Pod inventory differs")
        for pod in pods:
            statuses = pod.get("status", {}).get("containerStatuses", [])
            matches = [item for item in statuses if item.get("name") == "document-api"]
            require(
                pod.get("status", {}).get("phase") == "Running"
                and len(matches) == 1
                and (
                    matches[0].get("imageID") == expected
                    or matches[0].get("imageID", "").endswith("@" + expected)
                ),
                "running Document Pod image digest differs",
            )


def check_render() -> None:
    environment = os.environ.get("DEPLOY_ENV", "")
    validate_render(environment, render(environment))
    validate_administration(environment, render_administration(environment))


def secret_and_image(target: Target, image: str) -> None:
    require(not os.environ.get("DEPLOY_SECRET"), "Document accepts no deployment Secret")
    if target.configuration["mode"] == "flux":
        require(bool(QA_IMAGE.fullmatch(image)), "QA image tag differs")
        return
    require(bool(LOCAL_IMAGE.fullmatch(image)), "local image tag differs")
    image_revision(image)


def record_snapshot(stage: str, value: dict[str, Any]) -> None:
    print(f"document-deployment: {stage}: {json.dumps(value, sort_keys=True)}", file=sys.stderr)


def resource_environment(target: Target) -> dict[str, str]:
    values = safe_environment()
    values.update(
        {
            "DOCUMENT_RESOURCE_ENV": target.environment,
            "DOCUMENT_RESOURCE_CONTEXT": target.context,
            "DOCUMENT_RESOURCE_DATA_NS": target.data_namespace,
            "DOCUMENT_RESOURCE_SVC_NS": target.namespace,
            "DOCUMENT_RESOURCE_PROBE_KEY": RESOURCE_PROBE_KEY,
            "PYTHONPATH": str(ROOT),
            "PYTHONDONTWRITEBYTECODE": "1",
        }
    )
    return values


def resource_action(target: Target, action: str) -> str:
    require(action in {"inspect", "verify"}, "unsupported read-only resource action")
    result = run_command(
        [
            os.environ.get("MAKE_COMMAND", "make"),
            "--no-print-directory",
            "-C",
            str(ROOT / "services/document-service"),
            f"resource-{action}",
        ],
        cwd=ROOT,
        env=resource_environment(target),
        timeout_seconds=180,
        teardown_seconds=10,
        activity=f"Document resource {action}",
    )
    return result.stdout.strip()


def resource_snapshot(target: Target) -> dict[str, Any]:
    try:
        value = json.loads(resource_action(target, "inspect"))
    except ValueError as error:
        raise DeploymentError("resource inspection is malformed") from error
    require(
        isinstance(value, dict)
        and set(value) == {"environment", "jsreport", "kafka", "minio", "postgres"}
        and value["environment"] == target.environment
        and isinstance(value["postgres"], dict)
        and set(value["postgres"]) == {"history", "historyState", "memberships", "roles", "table"}
        and isinstance(value["postgres"]["table"], bool)
        and isinstance(value["postgres"]["history"], bool)
        and value["postgres"]["historyState"] in HISTORY_STATES
        and isinstance(value["postgres"]["roles"], list)
        and isinstance(value["minio"], dict)
        and isinstance(value["jsreport"], dict)
        and isinstance(value["kafka"], dict),
        "resource inspection has unexpected state",
    )
    return value


def administration_snapshot(target: Target) -> dict[str, Any]:
    return resource_snapshot(target)


def role_snapshot(target: Target) -> dict[str, Any]:
    return resource_snapshot(target)


def initialization_check(target: Target) -> None:
    resource_action(target, "verify")


def initialization_complete(target: Target) -> None:
    initialization_check(target)
    state = resource_snapshot(target)["postgres"]
    require(
        state["table"] is True and state["historyState"] == "version=2",
        "Document initialization is absent or differs from target enrollment",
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
        ).lower()
        require(
            target.business not in listing and target.management not in listing,
            "public route references Go Document",
        )


def _http(url: str, body: bytes | None = None) -> tuple[int, bytes]:
    request = urllib.request.Request(
        url,
        data=body,
        headers={"Content-Type": "application/json", "Accept": "application/json"},
    )
    try:
        with urllib.request.urlopen(request, timeout=3) as response:
            return response.status, response.read()
    except urllib.error.HTTPError as error:
        return error.code, error.read()


def _wait_for_port(port: int, name: str) -> None:
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline:
        try:
            with socket.create_connection(("127.0.0.1", port), timeout=1):
                return
        except OSError:
            time.sleep(0.2)
    raise DeploymentError(f"{name} port-forward did not become ready")


def verify_untrusted_endpoint_denied(target: Target, name: str, url: str) -> None:
    require(
        not target.json("get", "pod", name, "--ignore-not-found"),
        f"unowned Pod/{name} already exists",
    )
    created = False
    try:
        target.kubectl(
            "run",
            name,
            "--restart=Never",
            f"--image={PROBE_IMAGE}",
            "--labels=insurance-hub.io/document-probe=untrusted",
            "--command",
            "--",
            "curl",
            "--fail",
            "--max-time",
            "3",
            url,
        )
        created = True
        deadline = time.monotonic() + 45
        while time.monotonic() < deadline:
            pod = target.json("get", "pod", name)
            statuses = pod.get("status", {}).get("containerStatuses", [])
            terminated = statuses[0].get("state", {}).get("terminated", {}) if statuses else {}
            if terminated:
                require(
                    terminated.get("exitCode") in {7, 28},
                    "untrusted Pod failed for a reason other than denied network access",
                )
                return
            time.sleep(1)
        raise DeploymentError("untrusted Pod denial probe exceeded 45 seconds")
    finally:
        if created:
            target.kubectl(
                "delete",
                "pod",
                name,
                "--ignore-not-found",
                "--wait=true",
                "--timeout=30s",
                timeout=40,
            )


def verify_untrusted_access_denied(target: Target) -> None:
    for name, url in (
        ("document-untrusted-http", f"http://{target.business}:80/documents/SYN-362"),
        ("document-untrusted-rpc", f"http://{target.business}:9090"),
        ("document-untrusted-management", f"http://{target.management}:8081/livez"),
    ):
        verify_untrusted_endpoint_denied(target, name, url)


def verify_qualification_access(target: Target) -> None:
    name = "document-qualified-http"
    trusted_labels = {
        "app.kubernetes.io/name": "agent-portal-gateway-legacy",
        "app.kubernetes.io/instance": "insurance-hub-agent-portal-gateway-legacy",
        "app.kubernetes.io/component": "gateway",
        "environment": target.environment,
        BUSINESS_CLIENT_LABEL: "true",
    }
    encoded_labels = ",".join(f"{key}={value}" for key, value in trusted_labels.items())
    require(
        not target.json("get", "pod", name, "--ignore-not-found"),
        f"unowned Pod/{name} already exists",
    )
    created = False
    try:
        target.kubectl(
            "run",
            name,
            "--restart=Never",
            f"--image={PROBE_IMAGE}",
            f"--labels={encoded_labels}",
            "--command",
            "--",
            "/bin/sh",
            "-ec",
            (
                f"sleep {NETWORK_POLICY_CONVERGENCE_SECONDS}\n"
                'exec curl --fail --silent --max-time 5 "$1"'
            ),
            name,
            f"http://{target.business}:80/documents/SYN-362",
        )
        created = True
        deadline = time.monotonic() + 45
        while time.monotonic() < deadline:
            pod = target.json("get", "pod", name)
            statuses = pod.get("status", {}).get("containerStatuses", [])
            terminated = statuses[0].get("state", {}).get("terminated", {}) if statuses else {}
            if terminated:
                require(
                    terminated.get("exitCode") == 0, "qualified Pod could not reach Document HTTP"
                )
                payload = json.loads(target.kubectl("logs", name))
                require(
                    accepted_shared_lookup(payload),
                    "qualified Pod Document lookup differs",
                )
                return
            time.sleep(1)
        raise DeploymentError("qualified Pod access probe exceeded 45 seconds")
    finally:
        if created:
            target.kubectl(
                "delete",
                "pod",
                name,
                "--ignore-not-found",
                "--wait=true",
                "--timeout=30s",
                timeout=40,
            )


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
    require(bool(pods), "no running Document Pod to verify")
    container = deployment["spec"]["template"]["spec"]["containers"][0]["name"]
    expected: dict[str, str] = {}
    for pod in pods:
        expected = {
            "service_name": "document-service",
            "service_namespace": "insurance-hub",
            "service_version": config["data"]["SERVICE_VERSION"],
            "service_instance_id": pod["metadata"]["uid"],
            "deployment_environment_name": target.environment,
            "service_implementation": "go",
        }
        logs = target.kubectl("logs", f"pod/{pod['metadata']['name']}", "-c", container)
        require(startup_identity_matches(logs, expected), "Document runtime identity differs")
    return expected


def verify(target: Target, items: list[dict[str, Any]]) -> None:
    target.live(items, require_deployment=True)
    http_port, management_port, grpc_port = loopback_port(), loopback_port(), loopback_port()
    with ExitStack() as forwards:
        for resource_ref, local_port, remote_port in (
            (f"service/{target.business}", http_port, 80),
            (f"service/{target.management}", management_port, 8081),
            # gRPC binds Pod loopback and has no Service port; port-forward reaches it in the Pod.
            (f"deployment/{target.deployment}", grpc_port, 9090),
        ):
            forwards.enter_context(
                OwnedPortForward(
                    PortForwardSpec(
                        context=target.context,
                        namespace=target.namespace,
                        resource=resource_ref,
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
        _wait_for_port(http_port, "Document HTTP")
        _wait_for_port(management_port, "management")
        _wait_for_port(grpc_port, "Document RPC")
        require(
            _http(f"http://127.0.0.1:{management_port}/livez") == (200, b"live\n")
            and _http(f"http://127.0.0.1:{management_port}/readyz") == (200, b"ready\n"),
            "deployed management health differs",
        )
        status, body = _http(f"http://127.0.0.1:{http_port}/documents/SYN-362")
        try:
            payload = json.loads(body)
        except json.JSONDecodeError as error:
            raise DeploymentError("Document lookup response is malformed") from error
        require(
            status == 200 and accepted_shared_lookup(payload),
            "Document lookup differs",
        )
    verify_qualification_access(target)
    verify_untrusted_access_denied(target)
    identity = verify_runtime_identity(target, items)
    print(f"Document runtime identity passed: {identity}")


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
    raise DeploymentError("Document stop exceeded 90 seconds")


def qa_release_ownership() -> None:
    """Require Document's QA workload to be owned only by its release bundle."""
    resources = yaml.safe_load((ROOT / "k8s/overlays/qa/svc/kustomization.yaml").read_text())[
        "resources"
    ]
    require(
        isinstance(resources, list) and all(isinstance(item, str) for item in resources),
        "QA service aggregate resources are invalid",
    )
    require(resources.count("./document/legacy") == 0, "Java Document must not be active")
    require(
        "./document" not in resources
        and not [item for item in resources if item.startswith("./document/")],
        "shared QA ownership must not activate Document",
    )
    flux_resources = yaml.safe_load((ROOT / "k8s/flux/qa/kustomization.yaml").read_text())[
        "resources"
    ]
    require(
        flux_resources.count("./releases/document/release.yaml") == 1,
        "QA Document release owner must be included exactly once",
    )
    bundle = list(
        yaml.safe_load_all((ROOT / "k8s/flux/qa/releases/document/release.yaml").read_text())
    )
    sources = {item["metadata"]["name"] for item in bundle if item.get("kind") == "GitRepository"}
    owners = {
        item["metadata"]["name"]: item for item in bundle if item.get("kind") == "Kustomization"
    }
    api = owners.pop("qa-document-api", None)
    require(
        api is not None
        and len(sources) + len(owners) + 1 == len(bundle)
        and api["spec"]["sourceRef"].get("kind") == "GitRepository"
        and api["spec"]["sourceRef"].get("name") in sources,
        "QA Document release bundle must contain its sources and one API owner",
    )
    require(
        all(
            item["spec"].get("path") == QA_ADMINISTRATION_PATH
            and item["spec"].get("sourceRef", {}).get("name") in sources
            for item in owners.values()
        ),
        "QA Document initialization owners must apply the administration overlay of their source",
    )
    # Only the one-source bundle prepared before Document declared initialization may lack a
    # prerequisite. The first initialized release replaces it, and the exception then goes.
    dependencies = api["spec"].get("dependsOn", [])
    prerequisite = owners.get(dependencies[0].get("name")) if len(dependencies) == 1 else None
    require(
        (not owners and not dependencies and len(sources) == 1)
        or (
            prerequisite is not None
            and prerequisite["spec"].get("suspend") is not True
            and prerequisite["spec"]["sourceRef"] == api["spec"]["sourceRef"]
        ),
        "QA Document API must depend on its own release initialization",
    )


def validate_legacy_identity(environment: str) -> None:
    overlay = ROOT / f"k8s/overlays/{environment}/svc/document/legacy"
    text = run([os.environ.get("KUBECTL", "kubectl"), "kustomize", str(overlay)])
    items = documents(text)
    deployment = resource(items, "Deployment", f"{environment}-document-api-legacy")
    service = resource(items, "Service", f"{environment}-document-api-legacy")
    config_maps = [
        item
        for item in items
        if item.get("kind") == "ConfigMap"
        and str(item.get("metadata", {}).get("name", "")).startswith(
            f"{environment}-document-config-legacy-"
        )
    ]
    require(
        len(items) == 3 and len(config_maps) == 1,
        "retained Java Document manifest inventory differs",
    )
    selector = deployment.get("spec", {}).get("selector", {}).get("matchLabels", {})
    service_selector = service.get("spec", {}).get("selector", {})
    require(
        selector.get("app.kubernetes.io/name") == "document-api-legacy"
        and selector.get("app.kubernetes.io/name") != "document-api",
        "Java Document selector is not disjoint",
    )
    require(service_selector == selector, "Java Document Service selector differs")
    require(
        deployment.get("spec", {}).get("replicas") == 0,
        "retained Java Document Deployment must remain quiesced",
    )


def validate_ordinary_gateway_route(environment: str) -> None:
    gateway = yaml.safe_load(
        (ROOT / "k8s/apps/svc/agent-portal-gateway/base/legacy/deployment.yaml").read_text()
    )
    labels = gateway.get("spec", {}).get("template", {}).get("metadata", {}).get("labels", {})
    require(
        QUALIFICATION_CLIENT_LABEL not in labels and BUSINESS_CLIENT_LABEL not in labels,
        "base Java gateway has Document access labels",
    )
    configuration = yaml.safe_load(
        (
            ROOT / f"legacy/agent-portal-gateway/src/main/resources/application-{environment}.yml"
        ).read_text()
    )
    urls = (
        configuration.get("micronaut", {})
        .get("http", {})
        .get("services", {})
        .get("document-service", {})
        .get("urls")
    )
    require(
        urls == [f"http://{environment}-document-api-legacy:80"],
        "baked Java gateway Document destination differs",
    )
    overlay = ROOT / f"k8s/overlays/{environment}/svc/agent-portal-gateway/legacy"
    rendered = documents(run([os.environ.get("KUBECTL", "kubectl"), "kustomize", str(overlay)]))
    deployment = resource(rendered, "Deployment", f"{environment}-agent-portal-gateway-legacy")
    template = deployment.get("spec", {}).get("template", {})
    labels = template.get("metadata", {}).get("labels", {})
    require(
        labels.get(BUSINESS_CLIENT_LABEL) == "true",
        "Java gateway Document business-client phase differs",
    )
    config_maps = [
        item
        for item in rendered
        if item.get("kind") == "ConfigMap"
        and str(item.get("metadata", {}).get("name", "")).startswith(
            f"{environment}-gateway-product-route-config-"
        )
    ]
    require(len(config_maps) == 1, "Java gateway route ConfigMap identity differs")
    volumes = template.get("spec", {}).get("volumes", [])
    mounts = template.get("spec", {}).get("containers", [{}])[0].get("volumeMounts", [])
    require(
        volumes
        == [
            {
                "name": "product-route-config",
                "configMap": {"name": config_maps[0]["metadata"]["name"]},
            }
        ]
        and mounts
        == [
            {
                "name": "product-route-config",
                "mountPath": "/etc/product-route",
                "readOnly": True,
            }
        ],
        "Java gateway route mount differs",
    )
    override = yaml.safe_load(config_maps[0].get("data", {}).get("application.yml", ""))
    override_urls = (
        override.get("micronaut", {})
        .get("http", {})
        .get("services", {})
        .get("document-service", {})
        .get("urls")
    )
    namespace = "local-dev-all" if environment == "local-dev" else "qa-svc"
    expected_override = [f"http://{environment}-document-api.{namespace}.svc.cluster.local:80"]
    require(override_urls == expected_override, "Java gateway Document route phase differs")


def main(argv: list[str] | None = None) -> int:
    arguments = sys.argv[1:] if argv is None else argv
    require(
        len(arguments) == 1 and arguments[0] in {"render", "check"}, "unsupported check operation"
    )
    environments = (
        [os.environ.get("DEPLOY_ENV", "")] if arguments[0] == "render" else ["local-dev", "qa"]
    )
    for environment in environments:
        require(environment in {"local-dev", "qa"}, "DEPLOY_ENV is invalid")
        text = render(environment)
        validate_render(environment, text)
        if arguments[0] == "render":
            sys.stdout.write(text)
        else:
            validate_administration(environment, render_administration(environment))
    if arguments[0] == "check":
        qa_release_ownership()
        for environment in ("local-dev", "qa"):
            validate_legacy_identity(environment)
            validate_ordinary_gateway_route(environment)
        print(
            "document-deployment-check: local-dev/QA renders, administration renders, "
            "QA release ownership and legacy separation passed"
        )
    return 0


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except (DeploymentError, SharedDeploymentError, CommandError, OSError, ValueError) as error:
        print(f"document-deployment-check: {error}", file=sys.stderr)
        raise SystemExit(1) from error
