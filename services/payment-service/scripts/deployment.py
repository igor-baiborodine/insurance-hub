"""Guarded deployment and private verification for the Go Payment foundation."""

from __future__ import annotations

import argparse
import http.client
import json
import os
import posixpath
import re
import signal
import sys
import time
import uuid
from contextlib import ExitStack
from ipaddress import IPv4Address
from pathlib import Path
from typing import Any

import yaml

# isort: split
from scripts.go.service import deployment as lifecycle
from scripts.go.service import release
from scripts.go.service.configuration import service_record, target_record
from scripts.go.service.tooling_contracts import (
    MAX_RESPONSE_BYTES,
    AdministrationError,
    OwnedPortForward,
    PortForwardSpec,
    loopback_port,
)
from scripts.python.process_runner import CommandError, run_command

ROOT = Path(os.environ.get("INSURANCE_HUB_ROOT", Path(__file__).resolve().parents[3])).resolve()
SELECTOR = {"app.kubernetes.io/name": "payment-api", "app.kubernetes.io/component": "api"}
COMMON_LABELS = {
    **SELECTOR,
    "app.kubernetes.io/instance": "insurance-hub-payment-api",
    "app.kubernetes.io/part-of": "insurance-hub",
    "app.kubernetes.io/managed-by": "kustomize",
}
VERSION_LABEL = "app.kubernetes.io/version"
PLACEHOLDER = "git-000000000000"
# The QA overlay commits the variable that its release bundle substitutes.
RELEASE_VERSION = "${PAYMENT_SERVICE_VERSION}"
# Rendered resources by role, with their kind and unprefixed name. The ConfigMap name is hashed.
RESOURCES = {
    "ConfigMap": ("ConfigMap", "payment-config"),
    "Deployment": ("Deployment", "payment-api"),
    "Service": ("Service", "payment-api"),
    "ManagementService": ("Service", "payment-api-management"),
    "NetworkPolicy": ("NetworkPolicy", "payment-api"),
}
PORTS = {"http": 8080, "grpc": 9090, "management": 8081}
# gRPC binds Pod loopback, so the container declares only the HTTP and management ports.
CONTAINER_PORTS = {name: port for name, port in PORTS.items() if name != "grpc"}
DNS_EGRESS = ("kube-system", {"k8s-app": "kube-dns"}, [(53, "UDP"), (53, "TCP")])
ALLOY_EGRESS = (
    "qa-monitoring",
    {"app.kubernetes.io/name": "alloy", "app.kubernetes.io/instance": "qa-alloy"},
    [(4317, "TCP")],
)
# Each environment reaches its Payment CNPG cluster and its Payment MinIO tenant as the writer, and
# Kafka for topic metadata.
DATABASE_PORT = 5432
MINIO_PORT = 9000
KAFKA_PORT = 9093
BUSINESS_CLIENT_LABEL = "insurance-hub.io/payment-business-client"
# The common settings equal their code defaults.
COMMON_CONFIG = {
    "LOG_LEVEL": "info",
    "HTTP_READ_HEADER_TIMEOUT": "5s",
    "HTTP_READ_TIMEOUT": "10s",
    "HTTP_WRITE_TIMEOUT": "10s",
    "HTTP_IDLE_TIMEOUT": "30s",
    "HTTP_MAX_HEADER_BYTES": "16384",
    "HTTP_MAX_BODY_BYTES": "4096",
    "REQUEST_TIMEOUT": "8s",
    "PROBE_TIMEOUT": "2s",
    "SHUTDOWN_TIMEOUT": "10s",
    "GRPC_MAX_RECV_BYTES": "1048576",
    "GRPC_MAX_SEND_BYTES": "8388608",
}
DATABASE_CONFIG = {
    "DB_MAX_CONNS": "4",
    "DB_CONNECT_TIMEOUT": "3s",
    "DB_ACQUIRE_TIMEOUT": "1s",
    "DB_QUERY_TIMEOUT": "1s",
}
STARTUP_CONFIG = {"STARTUP_TIMEOUT": "10s"}
MINIO_CONFIG = {"MINIO_BUCKET": "payments-import", "MINIO_FETCH_TIMEOUT": "3s"}
WORKER_FLAGS = ("EVENT_WORKERS_ENABLED", "STATEMENT_IMPORTS_ENABLED")
WRITER_CA_DIRECTORY = "/etc/payment-service/postgres"
MINIO_CA_DIRECTORY = "/etc/payment-service/minio"
KAFKA_CA_DIRECTORY = "/etc/payment-service/kafka"
# The initialization Job migrates with the enrolled target and the migrator credential only.
INIT_SELECTOR = {
    "app.kubernetes.io/name": "payment-init",
    "app.kubernetes.io/component": "administration",
}
ADMIN_DIRECTORY = "/etc/payment-admin"
QA_ADMINISTRATION_PATH = "./k8s/overlays/qa/svc/payment/administration"
RESOURCE_STATES = {"missing", "present", "CA differs"}
PROBE_IMAGE = (
    "docker.io/curlimages/curl:8.16.0@"
    "sha256:463eaf6072688fe96ac64fa623fe73e1dbe25d8ad6c34404a669ad3ce1f104b6"
)
PROBE_OWNER_LABEL = "insurance-hub.io/payment-denial-owner"
DIRECT_RPC_SMOKE = "TestDeployedDirectRPC_ListAccounts"
NETWORK_POLICY_CONVERGENCE_SECONDS = 4
# curl reports a completed TCP handshake as either message, depending on its version.
PROBE_SHELL_FUNCTIONS = (
    'connected() { case "$1" in *"Connected to"*|*"Established connection"*) return 0;; esac; '
    "return 1; }; "
    "denied() { status=0; output=$(curl --verbose --connect-timeout 2 --max-time 3 "
    '"telnet://$1" 2>&1) || status=$?; ! connected "$output" '
    '&& { [ "$status" = 7 ] || [ "$status" = 28 ]; }; }; '
    'allowed() { output=$(curl --verbose --connect-timeout 2 --max-time 3 "telnet://$1" 2>&1) '
    '|| true; connected "$output"; }; '
)
BUSINESS_HTTP_PROBE = r"""address=$1
missing_account=$2
list=$(curl --fail --silent --show-error --max-time 5 \
    "http://$address/payment/accounts") || exit 1
account=$(printf "%s" "$list" | sed -n \
    's/.*"policyAccountNumber"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p')
[ -n "$account" ] || exit 1
case "$account" in *[!A-Za-z0-9._~-]*) exit 1;; esac
echo "Payment account list passed"
detail=$(curl --fail --silent --show-error --max-time 5 \
    "http://$address/payment/accounts/$account") || exit 1
printf "%s" "$detail" | grep -Fq \
    "\"policyAccountNumber\":\"$account\"" || exit 1
echo "Payment account detail passed"
status=$(curl --silent --show-error --max-time 5 --output /dev/null \
    --write-out "%{http_code}" \
    "http://$address/payment/accounts/$missing_account") || exit 1
[ "$status" = 500 ] || exit 1
echo "Payment missing account response passed"
"""
GATEWAY_PROFILE = "legacy/agent-portal-gateway/src/main/resources/application-{environment}.yml"
GATEWAY_OVERRIDE = "k8s/overlays/{environment}/svc/agent-portal-gateway/legacy/application.yml"
require = lifecycle.require


def safe_environment() -> dict[str, str]:
    return {
        key: os.environ[key]
        for key in ("HOME", "PATH", "KUBECONFIG", "DOCKER_CONFIG", "SSL_CERT_DIR", "SSL_CERT_FILE")
        if key in os.environ
    }


def run(argv: list[str], *, input_text: str | None = None, timeout: float = 30) -> str:
    return run_command(
        argv,
        cwd=ROOT,
        env=safe_environment(),
        timeout_seconds=timeout,
        teardown_seconds=10,
        activity="Payment deployment command",
        input_text=input_text,
    ).stdout


def source_version(revision: str) -> str:
    require(bool(re.fullmatch(r"[0-9a-f]{40}", revision)), "full image source revision is required")
    version = f"git-{revision[:12]}"
    require(version != PLACEHOLDER, "placeholder source revision is forbidden")
    return version


def database_egress(environment: str, namespace: str) -> tuple:
    return (
        namespace,
        {"cnpg.io/cluster": f"{environment}-postgres-payment"},
        [(DATABASE_PORT, "TCP")],
    )


def minio_egress(environment: str) -> tuple:
    return (f"{environment}-minio-payment", None, [(MINIO_PORT, "TCP")])


def kafka_egress(environment: str, namespace: str) -> tuple:
    return (
        namespace,
        {"strimzi.io/cluster": f"{environment}-kafka", "strimzi.io/component-type": "kafka"},
        [(KAFKA_PORT, "TCP")],
    )


def gateway_selector(environment: str) -> dict[str, str]:
    return {
        "app.kubernetes.io/name": "agent-portal-gateway-legacy",
        "app.kubernetes.io/instance": "insurance-hub-agent-portal-gateway-legacy",
        "app.kubernetes.io/component": "gateway",
        "environment": environment,
        BUSINESS_CLIENT_LABEL: "true",
    }


def gateway_ingress(environment: str, namespace: str) -> dict:
    return {
        "from": [
            {
                "namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": namespace}},
                "podSelector": {"matchLabels": gateway_selector(environment)},
            }
        ],
        "ports": [{"port": PORTS["http"], "protocol": "TCP"}],
    }


def egress_rules(destinations: tuple) -> list[dict]:
    return [
        {
            "to": [
                {
                    "namespaceSelector": {
                        "matchLabels": {"kubernetes.io/metadata.name": namespace}
                    },
                    # The MinIO tenant is selected by its own namespace, as for Document.
                    **({"podSelector": {"matchLabels": labels}} if labels is not None else {}),
                }
            ],
            "ports": [{"port": port, "protocol": protocol} for port, protocol in ports],
        }
        for namespace, labels, ports in destinations
    ]


def expected_policy(environment: str, data_namespace: str, service_namespace: str) -> dict:
    destinations = (
        DNS_EGRESS,
        *((ALLOY_EGRESS,) if environment == "qa" else ()),
        database_egress(environment, data_namespace),
        minio_egress(environment),
        kafka_egress(environment, data_namespace),
    )
    return {
        "podSelector": {"matchLabels": SELECTOR},
        "policyTypes": ["Ingress", "Egress"],
        "ingress": [gateway_ingress(environment, service_namespace)],
        "egress": egress_rules(destinations),
    }


def expected_init_policy(environment: str, data_namespace: str) -> dict:
    """The Job admits no ingress and reaches only DNS and its own PostgreSQL cluster."""
    return {
        "podSelector": {"matchLabels": INIT_SELECTOR},
        "policyTypes": ["Ingress", "Egress"],
        "ingress": [],
        "egress": egress_rules((DNS_EGRESS, database_egress(environment, data_namespace))),
    }


def policy_spec(spec: dict) -> dict:
    return {"ingress": [], "egress": [], **spec}


def render(environment: str) -> str:
    record = service_record(ROOT, "payment")
    target = target_record(ROOT, record, environment)
    return render_overlay(target["overlay"])


def render_overlay(overlay: str) -> str:
    return run([os.environ.get("KUBECTL", "kubectl"), "kustomize", str(ROOT / overlay)])


def render_administration(environment: str) -> str:
    record = service_record(ROOT, "payment")
    target = target_record(ROOT, record, environment)
    return render_overlay(target["initialization"]["overlay"])


def validate_administration(environment: str, text: str) -> dict:
    """Check the migrate-only initialization Job and the egress policy that confines it."""
    record = service_record(ROOT, "payment")
    target = target_record(ROOT, record, environment)
    try:
        job, network = release.administration_documents(text, record, target)
    except release.ReleaseSelectionError as error:
        raise lifecycle.DeploymentError(str(error)) from error
    pod = job["spec"]["template"]["spec"]
    require(
        job["metadata"]["namespace"] == target["namespace"]
        and pod.get("automountServiceAccountToken") is False
        and pod.get("enableServiceLinks") is False
        and pod.get("restartPolicy") == "Never"
        and pod.get("securityContext", {}).get("runAsNonRoot") is True,
        "Payment administration Pod isolation differs",
    )
    [migrate] = pod["containers"]
    expected_timeout = "${MIGRATION_TIMEOUT}" if environment == "qa" else "120s"
    require(
        migrate["command"] == ["/payment-migrate"]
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
        "Payment administration migrator command or arguments differ",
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
            "target": f"{environment}-payment-postgres-admin-target",
            "migrator": f"{environment}-payment-postgres-migrator-creds",
        },
        "Payment administration Secret binding differs",
    )
    require(
        network is not None
        and policy_spec(network["spec"])
        == expected_init_policy(environment, target["dataNamespace"]),
        "Payment initialization egress must allow only DNS and the Payment PostgreSQL cluster",
    )
    return job


def validate_render(environment: str, text: str) -> dict[str, dict]:
    target = target_record(ROOT, service_record(ROOT, "payment"), environment)
    documents = list(yaml.safe_load_all(text))
    require(
        len(documents) == len(RESOURCES) and all(isinstance(item, dict) for item in documents),
        "Payment render must contain exactly its Deployment, Services, ConfigMap and NetworkPolicy",
    )
    items = {}
    for role, (kind, suffix) in RESOURCES.items():
        name = re.escape(f"{environment}-{suffix}") + (
            r"-[a-z0-9]{10}" if kind == "ConfigMap" else ""
        )
        matches = [
            item
            for item in documents
            if item.get("kind") == kind
            and re.fullmatch(name, str(item.get("metadata", {}).get("name", "")))
        ]
        require(len(matches) == 1, "Payment resource name or inventory differs")
        require(
            matches[0]["metadata"].get("namespace") == target["namespace"],
            "Payment resource name or namespace differs",
        )
        items[role] = matches[0]

    writer_secret = f"{environment}-payment-postgres-writer-creds"
    minio_secret = f"{environment}-payment-minio-writer-creds"
    kafka_ca_secret = f"{environment}-payment-kafka-ca"
    deployment = items["Deployment"]
    spec = deployment["spec"]
    template = spec["template"]
    pod = template["spec"]
    labels = {**COMMON_LABELS, "environment": environment}
    require(
        spec["selector"] == {"matchLabels": SELECTOR}
        and all(
            {key: value for key, value in metadata["labels"].items() if key != VERSION_LABEL}
            == labels
            for metadata in (deployment["metadata"], template["metadata"])
        )
        and spec["replicas"] == 1
        and spec["strategy"] == {"type": "Recreate"},
        "Payment selector, labels or rollout policy differs",
    )
    require(
        set(pod)
        == {
            "automountServiceAccountToken",
            "enableServiceLinks",
            "terminationGracePeriodSeconds",
            "securityContext",
            "containers",
            "volumes",
        }
        and pod["automountServiceAccountToken"] is False
        and pod["enableServiceLinks"] is False
        and pod["terminationGracePeriodSeconds"] == 30
        and pod["securityContext"]
        == {
            "runAsNonRoot": True,
            "runAsUser": 65532,
            "runAsGroup": 65532,
            "fsGroup": 65532,
            "seccompProfile": {"type": "RuntimeDefault"},
        }
        and len(pod["containers"]) == 1,
        "Payment Pod isolation or security context differs",
    )
    container = pod["containers"][0]
    require(
        set(container)
        == {
            "name",
            "image",
            "imagePullPolicy",
            "securityContext",
            "ports",
            "env",
            "envFrom",
            "resources",
            "startupProbe",
            "livenessProbe",
            "readinessProbe",
            "volumeMounts",
        }
        and container["name"] == "payment-api"
        and container["imagePullPolicy"]
        == ("Never" if environment == "local-dev" else "IfNotPresent")
        and container["securityContext"]
        == {
            "allowPrivilegeEscalation": False,
            "readOnlyRootFilesystem": True,
            "capabilities": {"drop": ["ALL"]},
        }
        and container["ports"]
        == [
            {"name": name, "containerPort": port, "protocol": "TCP"}
            for name, port in CONTAINER_PORTS.items()
        ]
        and container["env"]
        == [
            {
                "name": "PAYMENT_DATABASE_URL",
                "valueFrom": {"secretKeyRef": {"name": writer_secret, "key": "database-url"}},
            },
            *(
                {
                    "name": name,
                    "valueFrom": {"secretKeyRef": {"name": minio_secret, "key": key}},
                }
                for name, key in (
                    ("MINIO_ENDPOINT", "endpoint"),
                    ("MINIO_ACCESS_KEY", "access-key"),
                    ("MINIO_SECRET_KEY", "secret-key"),
                )
            ),
            {
                "name": "SERVICE_INSTANCE_ID",
                "valueFrom": {"fieldRef": {"apiVersion": "v1", "fieldPath": "metadata.uid"}},
            },
        ]
        and container["envFrom"]
        == [{"configMapRef": {"name": items["ConfigMap"]["metadata"]["name"]}}]
        and container["resources"]
        == {
            "requests": {"cpu": "50m", "memory": "32Mi"},
            "limits": {"cpu": "200m", "memory": "128Mi"},
        },
        "Payment container security, ports, resources or identity binding differs",
    )
    # Only the two writer credentials and the three public trust roots reach the Pod.
    require(
        container["volumeMounts"]
        == [
            {"name": "postgres-ca", "mountPath": WRITER_CA_DIRECTORY, "readOnly": True},
            {"name": "minio-ca", "mountPath": MINIO_CA_DIRECTORY, "readOnly": True},
            {"name": "kafka-ca", "mountPath": KAFKA_CA_DIRECTORY, "readOnly": True},
        ]
        and pod["volumes"]
        == [
            {
                "name": "postgres-ca",
                "secret": {
                    "secretName": writer_secret,
                    "items": [{"key": "ca.crt", "path": "ca.crt"}],
                    "defaultMode": 292,
                },
            },
            {
                "name": "minio-ca",
                "secret": {
                    "secretName": minio_secret,
                    "items": [{"key": "ca.crt", "path": "ca.crt"}],
                    "defaultMode": 292,
                },
            },
            {
                "name": "kafka-ca",
                "secret": {
                    "secretName": kafka_ca_secret,
                    "items": [{"key": "ca.crt", "path": "ca.crt"}],
                    "defaultMode": 292,
                },
            },
        ],
        "Payment credential or trust-root mount differs",
    )
    for name, path, period, failures in (
        ("startupProbe", "/livez", 2, 30),
        ("livenessProbe", "/livez", 10, 3),
        ("readinessProbe", "/readyz", 5, 2),
    ):
        require(
            container[name]
            == {
                "httpGet": {"path": path, "port": "management", "scheme": "HTTP"},
                "periodSeconds": period,
                "timeoutSeconds": 3,
                "failureThreshold": failures,
            },
            "Payment management probe differs",
        )
    data = items["ConfigMap"]["data"]
    version = data.get("SERVICE_VERSION", "")
    expected_data = {
        "SERVICE_NAME": "payment-service",
        "DEPLOYMENT_ENVIRONMENT": environment,
        "HTTP_ADDR": "0.0.0.0:8080",
        "GRPC_ADDR": "127.0.0.1:9090",
        "HEALTH_ADDR": "0.0.0.0:8081",
        "SERVICE_VERSION": version,
        "OTEL_ENABLED": "true" if environment == "qa" else "false",
    }
    expected_data.update(COMMON_CONFIG)
    expected_data.update(DATABASE_CONFIG)
    expected_data.update(STARTUP_CONFIG)
    expected_data.update(MINIO_CONFIG)
    expected_data[WORKER_FLAGS[1]] = "true" if workers_enabled(data) else "false"
    if WORKER_FLAGS[0] in data:
        expected_data[WORKER_FLAGS[0]] = expected_data[WORKER_FLAGS[1]]
    expected_data["STATEMENT_IMPORT_INTERVAL"] = "3m" if environment == "local-dev" else "8h"
    expected_data.update(
        {
            "KAFKA_BROKERS": (
                "local-dev-kafka-kafka-bootstrap.local-dev-all.svc.cluster.local:9093"
                if environment == "local-dev"
                else "qa-kafka-kafka-bootstrap.qa-data.svc.cluster.local:9093"
            ),
            "KAFKA_GROUP": "payment-service",
            "KAFKA_REGISTERED_TOPIC": "policy-registered",
            "KAFKA_CA_FILE": f"{KAFKA_CA_DIRECTORY}/ca.crt",
        }
    )
    if environment == "qa":
        # Local-dev MinIO serves HTTP; QA verifies the tenant hostname against its enrolled CA.
        expected_data["MINIO_CA_FILE"] = f"{MINIO_CA_DIRECTORY}/ca.crt"
        expected_data["OTEL_EXPORTER_OTLP_ENDPOINT"] = (
            "http://qa-alloy.qa-monitoring.svc.cluster.local:4317"
        )
    require(
        data == expected_data
        and (
            (environment == "qa" and version == RELEASE_VERSION)
            or bool(re.fullmatch(r"git-[0-9a-f]{12}", version))
        )
        and all(
            metadata["labels"].get(VERSION_LABEL) == version
            for metadata in (deployment["metadata"], template["metadata"])
        ),
        "Payment runtime config or version labels differ",
    )
    image = container["image"]
    if environment == "qa":
        registry = "ghcr.io/igor-baiborodine/insurance-hub/payment-api"
        # A pinned release renders either its committed tag and digest or its substituted tag;
        # the bundle's image then selects the published version and digest.
        require(
            (version == RELEASE_VERSION and image == f"{registry}:{RELEASE_VERSION}")
            or (
                version not in {RELEASE_VERSION, PLACEHOLDER}
                and (
                    bool(
                        re.fullmatch(
                            rf"{re.escape(registry)}:1\.[0-9]+\.[0-9]+@sha256:[0-9a-f]{{64}}",
                            image,
                        )
                    )
                    or image == f"{registry}:{version}"
                )
            ),
            "QA image must be the release variable or a digest-pinned release",
        )
    else:
        # The direct deploy path injects the source-derived version and image.
        require(version == PLACEHOLDER, "local-dev must commit the placeholder version")
        require(
            image == f"insurance-hub-payment-api:1.0.0-local.{version[4:]}",
            "local image and release version differ",
        )
    for role, component, port, number in (
        ("Service", "api", "http", 80),
        ("ManagementService", "management", "management", PORTS["management"]),
    ):
        service = items[role]
        require(
            service["metadata"].get("labels")
            == {**labels, "app.kubernetes.io/component": component},
            "Payment Service labels differ",
        )
        require(
            service["spec"]
            == {
                "type": "ClusterIP",
                "selector": SELECTOR,
                "ports": [
                    {
                        "name": port,
                        "port": number,
                        "targetPort": port,
                        "protocol": "TCP",
                    }
                ],
            },
            "Payment Services must expose only business HTTP and management to the Go Payment selector",
        )
    require(
        policy_spec(items["NetworkPolicy"]["spec"])
        == expected_policy(environment, target["dataNamespace"], target["namespace"]),
        "Payment NetworkPolicy must deny Pod ingress and allow only the accepted egress",
    )
    return items


def qa_release_ownership() -> None:
    """Require Payment's QA workload to be owned only by its release bundle."""
    resources = yaml.safe_load((ROOT / "k8s/overlays/qa/svc/kustomization.yaml").read_text())[
        "resources"
    ]
    require(
        isinstance(resources, list) and all(isinstance(item, str) for item in resources),
        "QA service aggregate resources are invalid",
    )
    paths = [posixpath.normpath(resource) for resource in resources]
    require(
        not any(path.startswith("payment/") for path in paths),
        "QA must not include nested Payment resources such as the legacy overlay",
    )
    require("payment" not in paths, "shared QA ownership must not activate Payment")
    flux_resources = yaml.safe_load((ROOT / "k8s/flux/qa/kustomization.yaml").read_text())[
        "resources"
    ]
    require(
        flux_resources.count("./releases/payment/release.yaml") == 1,
        "QA Payment release owner must be included exactly once",
    )
    bundle = list(
        yaml.safe_load_all((ROOT / "k8s/flux/qa/releases/payment/release.yaml").read_text())
    )
    sources = {item["metadata"]["name"] for item in bundle if item.get("kind") == "GitRepository"}
    owners = {
        item["metadata"]["name"]: item for item in bundle if item.get("kind") == "Kustomization"
    }
    api = owners.pop("qa-payment-api", None)
    require(
        api is not None
        and len(sources) + len(owners) + 1 == len(bundle)
        and api["spec"]["sourceRef"].get("kind") == "GitRepository"
        and api["spec"]["sourceRef"].get("name") in sources,
        "QA Payment release bundle must contain its sources and one API owner",
    )
    require(
        all(
            item["spec"].get("path") == QA_ADMINISTRATION_PATH
            and item["spec"].get("sourceRef", {}).get("name") in sources
            for item in owners.values()
        ),
        "QA Payment initialization owners must apply the administration overlay of their source",
    )
    dependencies = api["spec"].get("dependsOn", [])
    prerequisite = owners.get(dependencies[0].get("name")) if len(dependencies) == 1 else None
    require(
        prerequisite is not None
        and prerequisite["spec"].get("suspend") is not True
        and prerequisite["spec"]["sourceRef"] == api["spec"]["sourceRef"],
        "QA Payment API must depend on its own release initialization",
    )


def gateway_services(relative: str) -> dict:
    document = yaml.safe_load((ROOT / relative).read_text()) or {}
    return document.get("micronaut", {}).get("http", {}).get("services", {})


def workers_enabled(data: dict) -> bool:
    flags = tuple(data.get(flag, "false") for flag in WORKER_FLAGS)
    require(
        flags in (("false", "false"), ("true", "true")),
        "Payment worker flags must both be off or both be on",
    )
    return flags == ("true", "true")


def payment_upstream(environment: str, namespace: str) -> dict:
    return {"urls": [f"http://{environment}-payment-api.{namespace}.svc.cluster.local:80"]}


def check_gateway_route(environment: str) -> None:
    profile = gateway_services(GATEWAY_PROFILE.format(environment=environment))
    override = gateway_services(GATEWAY_OVERRIDE.format(environment=environment))
    require("payment-service" not in profile, "gateway profile defines a Payment upstream")
    namespace = target_record(ROOT, service_record(ROOT, "payment"), environment)["namespace"]
    require(
        override.get("payment-service") == payment_upstream(environment, namespace),
        "gateway Payment upstream must select only the private Go Service",
    )


def check_render() -> None:
    for environment in ("local-dev", "qa"):
        validate_render(environment, render(environment))
        validate_administration(environment, render_administration(environment))
        check_gateway_route(environment)
    qa_release_ownership()


class Target:
    service = "payment"

    def __init__(self) -> None:
        self.record = service_record(ROOT, self.service)
        self.environment = os.environ.get("DEPLOY_ENV", "")
        self.configuration = target_record(ROOT, self.record, self.environment)
        self.context = self.configuration["context"]
        self.namespace = self.configuration["namespace"]
        # Resource administration keeps the catalog namespaces when a smoke moves the workload.
        self.resource_service_namespace = self.namespace
        self.data_namespace = self.configuration["dataNamespace"]
        requested = os.environ.get("DEPLOY_SVC_NS")
        require(
            os.environ.get("DEPLOY_CONTEXT") == self.context and requested == self.namespace,
            "deployment coordinates differ from the catalog",
        )
        self.deployment = f"{self.environment}-payment-api"
        self.kubectl_binary = os.environ.get("KUBECTL", "kubectl")

    def kubectl(self, *args: str, input_text: str | None = None, timeout: float = 30) -> str:
        return run(
            [self.kubectl_binary, "--context", self.context, "--namespace", self.namespace, *args],
            input_text=input_text,
            timeout=timeout,
        )

    def json(self, *args: str, timeout: float = 30) -> dict:
        return json.loads(self.kubectl(*args, "-o", "json", timeout=timeout) or "{}")

    def coordinates(self) -> None:
        require(
            run([self.kubectl_binary, "config", "current-context"]).strip() == self.context,
            "active Kubernetes context differs",
        )
        namespace = self.json("get", "namespace", self.namespace)
        require(
            namespace.get("metadata", {}).get("name") == self.namespace
            and namespace.get("status", {}).get("phase") == "Active",
            "target namespace is not active",
        )

    def rendered(self) -> tuple[str, dict[str, dict], str]:
        if self.configuration["mode"] == "flux":
            # Flux applies the overlay at the bundle's configuration revision.
            text = lifecycle.release_render(
                self,
                lambda overlay: run(
                    [os.environ.get("KUBECTL", "kubectl"), "kustomize", str(overlay)]
                ),
            )
        else:
            text = render(self.environment)
        items = validate_render(self.environment, text)
        version = source_version(os.environ.get("DEPLOY_IMAGE_SOURCE_REVISION", ""))
        deployment = items["Deployment"]
        template = deployment["spec"]["template"]
        container = template["spec"]["containers"][0]
        config = items["ConfigMap"]["data"]
        if self.configuration["mode"] == "direct":
            image = os.environ.get("DEPLOY_IMAGE_REF", "")
            require(
                image == f"{self.record['localImage']}:1.0.0-local.{version[4:]}",
                "select the exact local Payment image for the source revision",
            )
            container["image"] = image
            config["SERVICE_VERSION"] = version
            for metadata in (deployment["metadata"], template["metadata"]):
                metadata["labels"][VERSION_LABEL] = version
        else:
            requested = os.environ.get("DEPLOY_IMAGE_REF", "")
            require("@sha256:" in requested, "select the immutable reviewed QA image")
            container["image"] = lifecycle.release_image(self)
            require(container["image"] == requested, "QA image differs from the reviewed release")
            require(config["SERVICE_VERSION"] == version, "QA Payment release version differs")
        self.template_labels = template["metadata"]["labels"]
        return yaml.safe_dump_all(items.values(), explicit_start=True), items, container["image"]

    def live(self, items: dict[str, dict], *, require_deployment: bool) -> dict:
        deployment = self.json("get", "deployment", self.deployment, "--ignore-not-found")
        for role in ("Deployment", "Service", "ManagementService", "ConfigMap", "NetworkPolicy"):
            desired = items[role]
            kind = desired["kind"]
            actual = (
                deployment
                if kind == "Deployment"
                else self.json(
                    "get", kind.lower(), desired["metadata"]["name"], "--ignore-not-found"
                )
            )
            require(actual or not require_deployment, f"Payment {kind} is missing")
            if not actual:
                continue
            metadata = actual.get("metadata", {})
            require(
                metadata.get("namespace") == self.namespace
                and metadata.get("labels", {}).get("app.kubernetes.io/name") == "payment-api"
                and metadata.get("labels", {}).get("app.kubernetes.io/managed-by") == "kustomize",
                f"existing {kind} is outside Payment ownership",
            )
            if kind == "Deployment":
                require(
                    actual["spec"]["selector"] == {"matchLabels": SELECTOR}, "live selector differs"
                )
            if kind == "Service":
                actual_spec = actual.get("spec", {})
                require(
                    actual_spec.get("type") == "ClusterIP"
                    and actual_spec.get("selector") == desired["spec"]["selector"]
                    and actual_spec.get("ports") == desired["spec"]["ports"]
                    and not any(
                        field in actual_spec
                        for field in ("externalIPs", "loadBalancerIP", "externalName")
                    ),
                    "live Payment Service differs or is externally exposed",
                )
            if require_deployment and kind == "ConfigMap":
                require(actual.get("data") == desired["data"], "live Payment configuration differs")
            if require_deployment and kind == "NetworkPolicy":
                require(
                    policy_spec(actual["spec"]) == desired["spec"],
                    "live Payment NetworkPolicy differs",
                )
        check_requested_route(self, required=require_deployment)
        for network_policy in self.json("get", "networkpolicies").get("items", []):
            if network_policy["metadata"]["name"] == self.deployment:
                continue
            selector = network_policy["spec"]["podSelector"].get("matchLabels", {})
            require(
                not selector.items() <= self.template_labels.items(),
                "unexpected NetworkPolicy may permit Payment access",
            )
        if not require_deployment:
            return {}
        if self.configuration["mode"] == "flux":
            self.verify_flux_inventory(items)
        desired = items["Deployment"]["spec"]["template"]
        actual = deployment["spec"]["template"]
        version = desired["metadata"]["labels"][VERSION_LABEL]
        image = desired["spec"]["containers"][0]["image"]
        require(
            deployment["metadata"]["labels"].get(VERSION_LABEL) == version
            and actual["metadata"]["labels"].get(VERSION_LABEL) == version
            and actual["spec"]["containers"][0]["image"] == image
            and deployment["status"].get("observedGeneration")
            == deployment["metadata"]["generation"]
            and deployment["status"].get("readyReplicas") == 1,
            "Payment Deployment release identity or readiness differs",
        )
        selector = ",".join(f"{key}={value}" for key, value in SELECTOR.items())
        pods = [
            pod
            for pod in self.json("get", "pods", "-l", selector).get("items", [])
            if not pod["metadata"].get("deletionTimestamp")
        ]
        require(len(pods) == 1, "expected exactly one selected Payment Pod")
        pod = pods[0]
        statuses = pod["status"].get("containerStatuses", [])
        if workers_enabled(items["ConfigMap"]["data"]):
            running_container = pod["spec"]["containers"][0]
            desired_container = desired["spec"]["containers"][0]
            require(
                running_container.get("envFrom") == desired_container.get("envFrom")
                and not any(
                    entry.get("name") in WORKER_FLAGS for entry in running_container.get("env", [])
                ),
                "Payment Pod worker configuration differs",
            )
        digest = image_id(self, image)
        require(
            pod["metadata"]["labels"].get(VERSION_LABEL) == version
            and pod["spec"]["containers"][0]["image"] == image
            and len(statuses) == 1
            and statuses[0].get("name") == "payment-api"
            and statuses[0].get("ready") is True
            and running_image_matches(
                self.configuration["mode"], image, digest, statuses[0].get("imageID", "")
            ),
            "Payment Pod image identity or readiness differs",
        )
        print(
            f"Payment Pod {pod['metadata']['name']} UID={pod['metadata']['uid']} "
            f"version={version} image={image} imageID={statuses[0]['imageID']}"
        )
        return pod

    def verify_flux_inventory(self, items: dict[str, dict]) -> None:
        flux = self.configuration["flux"]
        owner = self.json("get", "kustomization", flux["apiName"], "-n", flux["namespace"])
        status = owner.get("status", {})
        revision = os.environ.get("DEPLOY_SOURCE_REVISION", "")
        require(
            lifecycle.ready(owner)
            and bool(re.fullmatch(r"[0-9a-f]{40}", revision))
            and status.get("lastAppliedRevision", "").rsplit(":", 1)[-1] == revision,
            "release Flux inventory is not ready at the selected revision",
        )
        observed = {
            (entry["id"], entry["v"]) for entry in status.get("inventory", {}).get("entries", [])
        }
        expected = set()
        for item in items.values():
            group, _, version = item["apiVersion"].rpartition("/")
            metadata = item["metadata"]
            identity = f"{metadata['namespace']}_{metadata['name']}_{group}_{item['kind']}"
            expected.add((identity, version))
        require(expected <= observed, "release Flux inventory does not own all Payment resources")


def running_image_matches(mode: str, image: str, digest: str, running: str) -> bool:
    if mode == "flux":
        # Same rule as the other Go services: the published digest, optionally repository-qualified.
        return running == digest or running.endswith("@" + digest)
    return running in {digest, f"{image.split(':', 1)[0]}@{digest}", f"containerd://{digest}"}


def image_id(target: Target, image: str) -> str:
    flux = target.configuration["mode"] == "flux"
    digest = os.environ.get("DEPLOY_IMAGE_DIGEST", "") if flux else ""
    if flux:
        require(valid_digest(digest), "recorded publication digest is required")
        require(
            image.endswith(f"@{digest}"), "QA desired state is not pinned to the publication digest"
        )
        image = f"{target.record['registryImage']}@{digest}"
    records = json.loads(run([os.environ.get("DOCKER", "docker"), "image", "inspect", image]))
    require(len(records) == 1, "Payment image inspection differs")
    labels = records[0]["Config"]["Labels"]
    revision = os.environ.get("DEPLOY_IMAGE_SOURCE_REVISION", "")
    require(
        labels.get("org.opencontainers.image.revision") == revision
        and labels.get("org.opencontainers.image.version") == source_version(revision),
        "Payment OCI labels differ from the selected source",
    )
    if flux:
        require(image in records[0].get("RepoDigests", []), "Payment publication digest differs")
        return digest
    result = records[0]["Id"]
    require(valid_digest(result), "exact Payment image ID is required")
    return result


def valid_digest(value: str) -> bool:
    return bool(re.fullmatch(r"sha256:[0-9a-f]{64}", value)) and value != "sha256:" + "0" * 64


def secret_and_image(target: Target, image: str) -> None:
    image_id(target, image)


def resource_environment(target: Target) -> dict[str, str]:
    values = safe_environment()
    values.update(
        {
            "PAYMENT_RESOURCE_ENV": target.environment,
            "PAYMENT_RESOURCE_CONTEXT": target.context,
            "PAYMENT_RESOURCE_DATA_NS": target.data_namespace,
            "PAYMENT_RESOURCE_SVC_NS": target.resource_service_namespace,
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
            str(ROOT / "services/payment-service"),
            f"resource-{action}",
        ],
        cwd=ROOT,
        env=resource_environment(target),
        timeout_seconds=180,
        teardown_seconds=10,
        activity=f"Payment resource {action}",
    )
    return result.stdout.strip()


def resource_snapshot(target: Target) -> dict[str, Any]:
    try:
        value = json.loads(resource_action(target, "inspect"))
    except ValueError as error:
        raise lifecycle.DeploymentError("resource inspection is malformed") from error
    require(
        isinstance(value, dict)
        and set(value)
        == {
            "accessMatches",
            "credentials",
            "databaseCompatible",
            "kafkaCA",
            "marker",
            "migrated",
            "minio",
            "roles",
            "targetSecret",
            "statementTimeouts",
        }
        and isinstance(value["statementTimeouts"], dict)
        and all(isinstance(item, str) for item in value["statementTimeouts"].values())
        and all(
            isinstance(value[key], bool)
            for key in ("accessMatches", "databaseCompatible", "migrated")
        )
        and isinstance(value["roles"], list)
        and isinstance(value["minio"], dict)
        and isinstance(value["credentials"], dict)
        and set(value["credentials"]) == {"go_payment_migrator", "go_payment_writer"}
        and set(value["credentials"].values()) <= RESOURCE_STATES
        and value["marker"] in {"missing", "matches", "differs"}
        and value["kafkaCA"] in {"missing", "matches", "differs"}
        and value["targetSecret"] in {"missing", "present"},
        "resource inspection has unexpected state",
    )
    return value


def administration_snapshot(target: Target) -> dict[str, Any]:
    return resource_snapshot(target)


def role_snapshot(target: Target) -> dict[str, Any]:
    return resource_snapshot(target)


def record_snapshot(stage: str, value: dict[str, Any]) -> None:
    print(f"payment-deployment: {stage} resource state " + json.dumps(value, sort_keys=True))


def initialization_check(target: Target) -> None:
    resource_action(target, "verify")


def initialization_complete(target: Target) -> None:
    initialization_check(target)
    state = resource_snapshot(target)
    require(
        state["databaseCompatible"] is True
        and state["marker"] == "matches"
        and state["migrated"] is True,
        "Payment initialization is absent or differs from target enrollment",
    )


def check_requested_route(target: Target, *, required: bool = True) -> None:
    selected = []
    for service in target.json("get", "services").get("items", []):
        selector = service.get("spec", {}).get("selector") or {}
        if selector and selector.items() <= target.template_labels.items():
            selected.append(service)
    names = {service["metadata"]["name"] for service in selected}
    expected = {target.deployment, f"{target.deployment}-management"}
    require(
        len(names) == len(selected) and (names == expected if required else names <= expected),
        "Go Payment must have exactly its intended private HTTP and management Services",
    )


def rollout(target: Target) -> None:
    target.kubectl(
        "rollout", "status", f"deployment/{target.deployment}", "--timeout=180s", timeout=195
    )


def stop(target: Target, items: dict[str, dict]) -> None:
    target.live(items, require_deployment=False)
    target.kubectl(
        "scale", f"deployment/{target.deployment}", "--replicas=0", "--timeout=60s", timeout=65
    )
    deadline = time.monotonic() + 90
    while (remaining := deadline - time.monotonic()) > 0:
        deployment = target.json("get", "deployment", target.deployment, timeout=min(30, remaining))
        status = deployment.get("status", {})
        if (
            status.get("observedGeneration") == deployment["metadata"]["generation"]
            and status.get("replicas", 0) == 0
        ):
            return
        time.sleep(max(0, min(1, deadline - time.monotonic())))
    raise lifecycle.DeploymentError("Payment stop exceeded 90 seconds")


def response(port: int, path: str, payload: bytes | None = None) -> tuple[int, bytes]:
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=5)
    try:
        conn.request(
            "POST" if payload else "GET", path, payload, {"Content-Type": "application/json"}
        )
        result = conn.getresponse()
        status, body = result.status, result.read(MAX_RESPONSE_BYTES + 1)
    finally:
        conn.close()
    require(len(body) <= MAX_RESPONSE_BYTES, f"Payment {path} response exceeds the read limit")
    return status, body


def validate_direct_rpc_output(output: str) -> None:
    selected_runs = 0
    selected_passes = 0
    selected_failed = False
    for line in output.splitlines():
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            continue
        if not isinstance(event, dict) or event.get("Test") != DIRECT_RPC_SMOKE:
            continue
        if event.get("Action") == "run":
            selected_runs += 1
        elif event.get("Action") == "pass":
            selected_passes += 1
        elif event.get("Action") == "fail":
            selected_failed = True
    require(
        selected_runs == 1 and selected_passes == 1 and not selected_failed,
        "Payment direct RPC smoke did not execute and pass exactly once",
    )


def verify_direct_rpc(module_path: str, port: int) -> None:
    try:
        output = run(
            [
                os.environ.get("MAKE_COMMAND", "make"),
                "--no-print-directory",
                "-C",
                str(ROOT / module_path),
                "_deploy-smoke-rpc",
                f"GO={os.environ.get('GO', 'go')}",
                f"PAYMENT_SMOKE_GRPC_ADDR=127.0.0.1:{port}",
            ],
            timeout=120,
        )
    except CommandError as error:
        raise lifecycle.DeploymentError("Payment direct RPC account-list smoke failed") from error
    validate_direct_rpc_output(output)


def verify(target: Target, items: dict[str, dict]) -> None:
    pod = verify_workload(target, items)
    verify_gateway_route(target)
    verify_go_service(target, pod)


def verify_workload(target: Target, items: dict[str, dict]) -> dict:
    """Check the Go workload without requiring a gateway in disposable namespaces."""
    probe = os.environ.get("DEPLOY_DENIAL_PROBE", "0")
    require(probe in {"0", "1"}, "DEPLOY_DENIAL_PROBE must be 0 or 1")
    pod = target.live(items, require_deployment=True)
    with ExitStack() as forwards:
        ports = {
            name: forwards.enter_context(
                OwnedPortForward(
                    PortForwardSpec(
                        target.context,
                        target.namespace,
                        f"pod/{pod['metadata']['name']}",
                        loopback_port(),
                        port,
                    ),
                    cwd=ROOT,
                    env=safe_environment(),
                    startup_seconds=20,
                    kubectl=target.kubectl_binary,
                )
            )
            for name, port in PORTS.items()
        }
        require(
            response(ports["management"], "/livez") == (200, b"live\n")
            and response(ports["management"], "/readyz") == (200, b"ready\n"),
            "Payment liveness or readiness response differs",
        )
        status, body = response(ports["http"], "/payment/accounts")
        require(
            status == 200 and isinstance(json.loads(body), list), "Payment account list differs"
        )
        verify_direct_rpc(target.record["modulePath"], ports["grpc"])
    logs = target.kubectl("logs", pod["metadata"]["name"], "-c", "payment-api")
    records = [json.loads(line) for line in logs.splitlines()]
    expected = {
        "service_name": "payment-service",
        "service_namespace": "insurance-hub",
        "service_version": items["ConfigMap"]["data"]["SERVICE_VERSION"],
        "service_instance_id": pod["metadata"]["uid"],
        "deployment_environment_name": target.environment,
        "service_implementation": "go",
    }
    startups = [
        record
        for record in records
        if record.get("msg") == "service started" and expected.items() <= record.items()
    ]
    require(startups, "Payment runtime identity differs")
    if workers_enabled(items["ConfigMap"]["data"]):
        require(
            all(startups[-1].get(flag.lower()) is True for flag in WORKER_FLAGS),
            "Payment Pod did not start with both workers enabled",
        )
    # Startup checked PostgreSQL, MinIO and Kafka metadata before readiness from inside this Pod.
    require(
        any(
            record.get("msg") == "payment database ready"
            and record.get("database_role") == "go_payment_writer"
            for record in records
        ),
        "Payment Pod did not verify its writer database connection",
    )
    print("Payment database readiness passed through the writer role and verified TLS")
    print(
        f"Payment HTTP and direct gRPC account lists, liveness, readiness and identity passed: {expected}"
    )
    if probe == "1":
        verify_denial(target, pod)
        verify_business_access(target)
    return pod


def ready_endpoint_pods(target: Target, service: str) -> list[str]:
    slices = target.json(
        "get", "endpointslices", "-l", f"kubernetes.io/service-name={service}"
    ).get("items", [])
    references = [
        endpoint.get("targetRef", {})
        for item in slices
        for endpoint in item.get("endpoints") or []
        if endpoint.get("conditions", {}).get("ready") is True
    ]
    require(
        all(reference.get("kind") == "Pod" for reference in references),
        f"{service} endpoint is not a Pod",
    )
    return sorted({reference.get("name", "") for reference in references})


def mounted_config(target: Target, pod: dict, path: str) -> dict:
    spec = pod["spec"]
    mounts = [
        mount
        for mount in spec["containers"][0].get("volumeMounts", [])
        if path.startswith(mount.get("mountPath", "").rstrip("/") + "/")
    ]
    require(
        len(mounts) == 1 and "subPath" not in mounts[0],
        f"gateway config file {path} is not one mounted ConfigMap",
    )
    volumes = [item for item in spec.get("volumes", []) if item.get("name") == mounts[0]["name"]]
    require(
        len(volumes) == 1 and "configMap" in volumes[0],
        f"gateway config file {path} is not one mounted ConfigMap",
    )
    config = target.json("get", "configmap", volumes[0]["configMap"]["name"])
    key = path[len(mounts[0]["mountPath"].rstrip("/")) + 1 :]
    try:
        return yaml.safe_load(config.get("data", {})[key]) or {}
    except (KeyError, yaml.YAMLError) as error:
        raise lifecycle.DeploymentError(f"gateway config file {path} is unreadable") from error


def verify_gateway_route(target: Target) -> None:
    """Observe each serving gateway Pod's effective Payment destination without mutation."""
    service = f"{target.environment}-agent-portal-gateway-legacy"
    names = ready_endpoint_pods(target, service)
    require(bool(names), "gateway has no ready Pods")
    for name in names:
        pod = target.json("get", "pod", name)
        containers = pod.get("spec", {}).get("containers", [])
        require(len(containers) == 1, "gateway container inventory differs")
        container = containers[0]
        env = {item["name"]: item.get("value") for item in container.get("env", [])}
        require(
            not container.get("envFrom")
            and env.get("MICRONAUT_ENVIRONMENTS") == target.environment
            and not any(
                "PAYMENT_SERVICE" in key or "payment-service" in (value or "")
                for key, value in env.items()
            ),
            "gateway environment may override the Payment upstream",
        )
        upstreams = []
        for path in filter(None, (env.get("MICRONAUT_CONFIG_FILES") or "").split(",")):
            services = mounted_config(target, pod, path.strip())
            services = services.get("micronaut", {}).get("http", {}).get("services", {})
            if "payment-service" in services:
                upstreams.append(services["payment-service"])
        require(
            pod.get("metadata", {}).get("labels", {}).get(BUSINESS_CLIENT_LABEL) == "true"
            and upstreams == [payment_upstream(target.environment, target.namespace)],
            "gateway Payment upstream or private caller identity differs",
        )
    print(f"Gateway Pods {names} match the expected Payment route configuration")


def verify_go_service(target: Target, pod: dict) -> None:
    names = ready_endpoint_pods(target, target.deployment)
    require(names == [pod["metadata"]["name"]], "Go Payment Service ready endpoints differ")
    require(
        ready_endpoint_pods(target, f"{target.deployment}-management") == names,
        "Go Payment management Service ready endpoints differ",
    )
    labels = target.json("get", "pod", names[0]).get("metadata", {}).get("labels", {})
    require(SELECTOR.items() <= labels.items(), "Go Payment Service endpoint is not Go Payment")


def run_probe(
    target: Target,
    name: str,
    description: str,
    args: list[str],
    labels: dict[str, str] | None = None,
) -> list[str]:
    token = uuid.uuid4().hex
    require(
        not target.json("get", "pod", name, "--ignore-not-found"), "Payment probe name is occupied"
    )
    probe = {
        "apiVersion": "v1",
        "kind": "Pod",
        "metadata": {
            "name": name,
            "namespace": target.namespace,
            "labels": {**(labels or {}), PROBE_OWNER_LABEL: token},
        },
        "spec": {
            "restartPolicy": "Never",
            "activeDeadlineSeconds": 90,
            "automountServiceAccountToken": False,
            "enableServiceLinks": False,
            "securityContext": {
                "runAsNonRoot": True,
                "runAsUser": 65532,
                "runAsGroup": 65532,
                "seccompProfile": {"type": "RuntimeDefault"},
            },
            "containers": [
                {
                    "name": "probe",
                    "image": PROBE_IMAGE,
                    "securityContext": {
                        "allowPrivilegeEscalation": False,
                        "readOnlyRootFilesystem": True,
                        "capabilities": {"drop": ["ALL"]},
                    },
                    "command": ["sh", "-ec"],
                    "args": [
                        f"sleep {NETWORK_POLICY_CONVERGENCE_SECONDS}; "
                        + PROBE_SHELL_FUNCTIONS
                        + args[0],
                        "probe",
                        *args[1:],
                    ],
                }
            ],
        },
    }
    try:
        target.kubectl("create", "-f", "-", input_text=json.dumps(probe))
        deadline = time.monotonic() + 90
        actual: dict = {}
        while (remaining := deadline - time.monotonic()) > 0:
            actual = target.json("get", "pod", name, timeout=min(30, remaining))
            if actual.get("status", {}).get("phase") in {"Succeeded", "Failed"}:
                break
            time.sleep(max(0, min(1, deadline - time.monotonic())))
        logs = target.kubectl("logs", name)
        require(
            actual.get("status", {}).get("phase") == "Succeeded",
            f"Payment {description} probe failed: {logs}",
        )
        return logs.splitlines()
    finally:
        primary_failure = sys.exception()
        try:
            actual = target.json("get", "pod", name, "--ignore-not-found")
            if actual:
                require(
                    actual["metadata"].get("labels", {}).get(PROBE_OWNER_LABEL) == token,
                    f"Payment {description} probe ownership differs",
                )
                target.kubectl("delete", "pod", name, "--timeout=45s", timeout=55)
        except Exception as cleanup_error:
            if primary_failure is None:
                raise
            print(
                f"payment-deployment: {description} probe cleanup failed: {cleanup_error}",
                file=sys.stderr,
            )


def verify_denial(target: Target, pod: dict) -> None:
    ip = str(IPv4Address(pod["status"]["podIP"]))
    observed = run_probe(
        target,
        "payment-access-denied",
        "denial",
        [
            'address=$1; shift; for port do denied "$address:$port" || exit 1; '
            'echo "Payment port $port denied"; done',
            ip,
            *(str(port) for port in PORTS.values()),
        ],
    )
    require(
        observed == [f"Payment port {port} denied" for port in PORTS.values()],
        "Payment workload denial result differs",
    )


def verify_business_access(target: Target) -> None:
    address = f"{target.deployment}:80"
    missing_account = f"SYN-MISSING-{uuid.uuid4().hex}"
    allowed = run_probe(
        target,
        "payment-gateway-allowed",
        "gateway business HTTP",
        [BUSINESS_HTTP_PROBE, address, missing_account],
        labels=gateway_selector(target.environment),
    )
    require(
        allowed
        == [
            "Payment account list passed",
            "Payment account detail passed",
            "Payment missing account response passed",
        ],
        "gateway identity cannot complete Payment business HTTP reads",
    )
    denied = run_probe(
        target,
        "payment-http-denied",
        "HTTP denial",
        ['denied "$1" || exit 1; echo "denied $1"', address],
    )
    require(denied == [f"denied {address}"], "an unrelated workload reaches Payment HTTP")
    print("Payment business HTTP reads passed for the gateway identity and were denied otherwise")


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("operation", choices=sorted(lifecycle.OPERATIONS | {"render", "check"}))
    operation = parser.parse_args().operation
    if operation == "render":
        environment = os.environ.get("DEPLOY_ENV", "")
        text = render(environment)
        validate_render(environment, text)
        sys.stdout.write(text)
    elif operation == "check":
        check_render()
        print("Payment local-dev and QA renders passed")
    else:
        return lifecycle.execute(sys.modules[__name__], [operation])
    return 0


class Terminated(KeyboardInterrupt):
    """Handled SIGTERM after cleanup."""


def interrupt(_signal: int, _frame: object) -> None:
    raise Terminated


def cli() -> int:
    try:
        return main()
    except Terminated:
        return 143
    except KeyboardInterrupt:
        return 130
    except (
        ValueError,
        OSError,
        KeyError,
        CommandError,
        AdministrationError,
        lifecycle.DeploymentError,
        http.client.HTTPException,
    ) as error:
        print(f"payment-deployment: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, interrupt)
    raise SystemExit(cli())
