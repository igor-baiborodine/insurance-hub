"""Guarded deployment and private verification for the Go Policy foundation."""

from __future__ import annotations

import argparse
import http.client
import json
import os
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
    AdministrationError,
    OwnedPortForward,
    PortForwardSpec,
    loopback_port,
)
from scripts.python.process_runner import CommandError, run_command

ROOT = Path(os.environ.get("INSURANCE_HUB_ROOT", Path(__file__).resolve().parents[3])).resolve()
SELECTOR = {"app.kubernetes.io/name": "policy-api", "app.kubernetes.io/component": "api"}
COMMON_LABELS = {
    **SELECTOR,
    "app.kubernetes.io/instance": "insurance-hub-policy-api",
    "app.kubernetes.io/part-of": "insurance-hub",
    "app.kubernetes.io/managed-by": "kustomize",
}
VERSION_LABEL = "app.kubernetes.io/version"
PLACEHOLDER = "git-000000000000"
# The QA overlay commits the variable that its release bundle substitutes.
RELEASE_VERSION = "${POLICY_SERVICE_VERSION}"
# Rendered resources by role, with their kind and unprefixed name. The ConfigMap name is hashed.
RESOURCES = {
    "ConfigMap": ("ConfigMap", "policy-config"),
    "Deployment": ("Deployment", "policy-api"),
    "Service": ("Service", "policy-api"),
    "ManagementService": ("Service", "policy-api-management"),
    "NetworkPolicy": ("NetworkPolicy", "policy-api"),
}
# The outbox publisher keeps per-policy order across overlapping Pods, so rollouts surge.
ROLLOUT = {"type": "RollingUpdate", "rollingUpdate": {"maxSurge": 1, "maxUnavailable": 0}}
PORTS = {"http": 8080, "grpc": 9090, "management": 8081}
# gRPC binds Pod loopback, so the container declares only the HTTP and management ports.
CONTAINER_PORTS = {name: port for name, port in PORTS.items() if name != "grpc"}
DNS_EGRESS = ("kube-system", {"k8s-app": "kube-dns"}, [(53, "UDP"), (53, "TCP")])
ALLOY_EGRESS = (
    "qa-monitoring",
    {"app.kubernetes.io/name": "alloy", "app.kubernetes.io/instance": "qa-alloy"},
    [(4317, "TCP")],
)
# Each environment reaches its Policy CNPG cluster as the writer, Kafka as the producer and both
# providers over gRPC.
DATABASE_PORT = 5432
KAFKA_PORT = 9093
PROVIDER_PORT = 9090
BUSINESS_CLIENT_LABEL = "insurance-hub.io/policy-business-client"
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
DATABASE_CONFIG = {"DB_MAX_CONNS": "4", "DB_CONNECT_TIMEOUT": "3s", "DB_QUERY_TIMEOUT": "1s"}
WRITER_CA_DIRECTORY = "/etc/policy-service/postgres"
KAFKA_CA_DIRECTORY = "/etc/policy-service/kafka"
# The initialization Job migrates with the enrolled target and the migrator credential only.
INIT_SELECTOR = {
    "app.kubernetes.io/name": "policy-init",
    "app.kubernetes.io/component": "administration",
}
ADMIN_DIRECTORY = "/etc/policy-admin"
QA_ADMINISTRATION_PATH = "./k8s/overlays/qa/svc/policy/administration"
RESOURCE_STATES = {"missing", "present", "CA differs"}
PROBE_IMAGE = (
    "docker.io/curlimages/curl:8.16.0@"
    "sha256:463eaf6072688fe96ac64fa623fe73e1dbe25d8ad6c34404a669ad3ce1f104b6"
)
PROBE_OWNER_LABEL = "insurance-hub.io/policy-denial-owner"
DIRECT_RPC_SMOKE = "TestDeployedDirectRPC_CreateOffer"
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
        activity="Policy deployment command",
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
        {"cnpg.io/cluster": f"{environment}-postgres-policy"},
        [(DATABASE_PORT, "TCP")],
    )


def provider_egress(namespace: str, provider: str) -> tuple:
    return (
        namespace,
        {"app.kubernetes.io/name": f"{provider}-api", "app.kubernetes.io/component": "api"},
        [(PROVIDER_PORT, "TCP")],
    )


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


def provider_targets(environment: str, namespace: str) -> dict[str, str]:
    return {
        f"{provider.upper()}_GRPC_TARGET": (
            f"{environment}-{provider}-api.{namespace}.svc.cluster.local:{PROVIDER_PORT}"
        )
        for provider in ("product", "pricing")
    }


def egress_rules(destinations: tuple) -> list[dict]:
    return [
        {
            "to": [
                {
                    "namespaceSelector": {
                        "matchLabels": {"kubernetes.io/metadata.name": namespace}
                    },
                    "podSelector": {"matchLabels": labels},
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
        provider_egress(service_namespace, "product"),
        provider_egress(service_namespace, "pricing"),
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
    record = service_record(ROOT, "policy")
    target = target_record(ROOT, record, environment)
    return run([os.environ.get("KUBECTL", "kubectl"), "kustomize", str(ROOT / target["overlay"])])


def render_administration(environment: str) -> str:
    record = service_record(ROOT, "policy")
    target = target_record(ROOT, record, environment)
    return run(
        [
            os.environ.get("KUBECTL", "kubectl"),
            "kustomize",
            str(ROOT / target["initialization"]["overlay"]),
        ]
    )


def validate_administration(environment: str, text: str) -> dict:
    """Check the migrate-only initialization Job and the egress policy that confines it."""
    record = service_record(ROOT, "policy")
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
        "Policy administration Pod isolation differs",
    )
    [migrate] = pod["containers"]
    expected_timeout = "${MIGRATION_TIMEOUT}" if environment == "qa" else "120s"
    require(
        migrate["command"] == ["/policy-migrate"]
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
        "Policy administration migrator command or arguments differ",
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
            "target": f"{environment}-policy-postgres-admin-target",
            "migrator": f"{environment}-policy-postgres-migrator-creds",
        },
        "Policy administration Secret binding differs",
    )
    require(
        network is not None
        and policy_spec(network["spec"])
        == expected_init_policy(environment, target["dataNamespace"]),
        "Policy initialization egress must allow only DNS and the Policy PostgreSQL cluster",
    )
    return job


def validate_render(environment: str, text: str) -> dict[str, dict]:
    target = target_record(ROOT, service_record(ROOT, "policy"), environment)
    documents = list(yaml.safe_load_all(text))
    require(
        len(documents) == len(RESOURCES) and all(isinstance(item, dict) for item in documents),
        "Policy render must contain exactly its Deployment, Services, ConfigMap and NetworkPolicy",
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
        require(len(matches) == 1, "Policy resource name or inventory differs")
        require(
            matches[0]["metadata"].get("namespace") == target["namespace"],
            "Policy resource name or namespace differs",
        )
        items[role] = matches[0]

    writer_secret = f"{environment}-policy-postgres-writer-creds"
    kafka_ca_secret = f"{environment}-policy-kafka-ca"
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
        and spec["strategy"] == ROLLOUT,
        "Policy selector, labels or rollout policy differs",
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
        "Policy Pod isolation or security context differs",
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
        and container["name"] == "policy-api"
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
                "name": "POLICY_DATABASE_URL",
                "valueFrom": {"secretKeyRef": {"name": writer_secret, "key": "database-url"}},
            },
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
        "Policy container security, ports, resources or identity binding differs",
    )
    # Only the writer credential and the two public trust roots reach the serving Pod.
    require(
        container["volumeMounts"]
        == [
            {"name": "postgres-ca", "mountPath": WRITER_CA_DIRECTORY, "readOnly": True},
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
                "name": "kafka-ca",
                "secret": {
                    "secretName": kafka_ca_secret,
                    "items": [{"key": "ca.crt", "path": "ca.crt"}],
                    "defaultMode": 292,
                },
            },
        ],
        "Policy database credential or trust-root mount differs",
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
            "Policy management probe differs",
        )
    data = items["ConfigMap"]["data"]
    version = data.get("SERVICE_VERSION", "")
    expected_data = {
        "SERVICE_NAME": "policy-service",
        "DEPLOYMENT_ENVIRONMENT": environment,
        "HTTP_ADDR": "0.0.0.0:8080",
        "GRPC_ADDR": "127.0.0.1:9090",
        "HEALTH_ADDR": "0.0.0.0:8081",
        "SERVICE_VERSION": version,
        "OTEL_ENABLED": "true" if environment == "qa" else "false",
    }
    expected_data.update(COMMON_CONFIG)
    expected_data.update(DATABASE_CONFIG)
    expected_data.update(provider_targets(environment, target["namespace"]))
    expected_data.update(
        {
            "EVENT_PUBLISHER_ENABLED": "true",
            "KAFKA_BROKERS": (
                "local-dev-kafka-kafka-bootstrap.local-dev-all.svc.cluster.local:9093"
                if environment == "local-dev"
                else "qa-kafka-kafka-bootstrap.qa-data.svc.cluster.local:9093"
            ),
            "KAFKA_REGISTERED_TOPIC": "policy-registered",
            "KAFKA_TERMINATED_TOPIC": "policy-terminated",
            "KAFKA_CA_FILE": f"{KAFKA_CA_DIRECTORY}/ca.crt",
            "KAFKA_PUBLISH_TIMEOUT": "3s",
        }
    )
    if environment == "qa":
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
        "Policy runtime config or version labels differ",
    )
    image = container["image"]
    if environment == "qa":
        registry = "ghcr.io/igor-baiborodine/insurance-hub/policy-api"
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
            image == f"insurance-hub-policy-api:1.0.0-local.{version[4:]}",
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
            "Policy Service labels differ",
        )
        require(
            service["spec"]
            == {
                "type": "ClusterIP",
                "selector": SELECTOR,
                "ports": [{"name": port, "port": number, "targetPort": port, "protocol": "TCP"}],
            },
            "Policy Services must expose only business HTTP and management to the Go Policy selector",
        )
    require(
        policy_spec(items["NetworkPolicy"]["spec"])
        == expected_policy(environment, target["dataNamespace"], target["namespace"]),
        "Policy NetworkPolicy must deny Pod ingress and allow only the accepted egress",
    )
    return items


def qa_release_ownership() -> None:
    """Require Policy's QA workload to be owned only by its release bundle."""
    resources = yaml.safe_load((ROOT / "k8s/overlays/qa/svc/kustomization.yaml").read_text())[
        "resources"
    ]
    require(
        isinstance(resources, list) and all(isinstance(item, str) for item in resources),
        "QA service aggregate resources are invalid",
    )
    require(
        "./policy" not in resources
        and not [item for item in resources if item.startswith("./policy/")],
        "shared QA ownership must not activate Policy",
    )
    flux_resources = yaml.safe_load((ROOT / "k8s/flux/qa/kustomization.yaml").read_text())[
        "resources"
    ]
    require(
        flux_resources.count("./releases/policy/release.yaml") == 1,
        "QA Policy release owner must be included exactly once",
    )
    bundle = list(
        yaml.safe_load_all((ROOT / "k8s/flux/qa/releases/policy/release.yaml").read_text())
    )
    sources = {item["metadata"]["name"] for item in bundle if item.get("kind") == "GitRepository"}
    owners = {
        item["metadata"]["name"]: item for item in bundle if item.get("kind") == "Kustomization"
    }
    api = owners.pop("qa-policy-api", None)
    require(
        api is not None
        and len(sources) + len(owners) + 1 == len(bundle)
        and api["spec"]["sourceRef"].get("kind") == "GitRepository"
        and api["spec"]["sourceRef"].get("name") in sources,
        "QA Policy release bundle must contain its sources and one API owner",
    )
    require(
        all(
            item["spec"].get("path") == QA_ADMINISTRATION_PATH
            and item["spec"].get("sourceRef", {}).get("name") in sources
            for item in owners.values()
        ),
        "QA Policy initialization owners must apply the administration overlay of their source",
    )
    # Only the one-source bundle prepared before Policy declared initialization may lack a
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
        "QA Policy API must depend on its own release initialization",
    )


def check_render() -> None:
    for environment in ("local-dev", "qa"):
        validate_render(environment, render(environment))
        validate_administration(environment, render_administration(environment))
    qa_release_ownership()


class Target:
    service = "policy"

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
        self.deployment = f"{self.environment}-policy-api"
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
                "select the exact local Policy image for the source revision",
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
            require(config["SERVICE_VERSION"] == version, "QA Policy release version differs")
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
            require(actual or not require_deployment, f"Policy {kind} is missing")
            if not actual:
                continue
            metadata = actual.get("metadata", {})
            require(
                metadata.get("namespace") == self.namespace
                and metadata.get("labels", {}).get("app.kubernetes.io/name") == "policy-api"
                and metadata.get("labels", {}).get("app.kubernetes.io/managed-by") == "kustomize",
                f"existing {kind} is outside Policy ownership",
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
                    "live Policy Service differs or is externally exposed",
                )
            if require_deployment and kind == "ConfigMap":
                require(actual.get("data") == desired["data"], "live Policy configuration differs")
            if require_deployment and kind == "NetworkPolicy":
                require(
                    policy_spec(actual["spec"]) == desired["spec"],
                    "live Policy NetworkPolicy differs",
                )
        check_requested_route(self, required=require_deployment)
        for network_policy in self.json("get", "networkpolicies").get("items", []):
            if network_policy["metadata"]["name"] == self.deployment:
                continue
            selector = network_policy["spec"]["podSelector"].get("matchLabels", {})
            require(
                not selector.items() <= self.template_labels.items(),
                "unexpected NetworkPolicy may permit Policy access",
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
            "Policy Deployment release identity or readiness differs",
        )
        selector = ",".join(f"{key}={value}" for key, value in SELECTOR.items())
        pods = [
            pod
            for pod in self.json("get", "pods", "-l", selector).get("items", [])
            if not pod["metadata"].get("deletionTimestamp")
        ]
        require(len(pods) == 1, "expected exactly one selected Policy Pod")
        pod = pods[0]
        statuses = pod["status"].get("containerStatuses", [])
        digest = image_id(self, image)
        require(
            pod["metadata"]["labels"].get(VERSION_LABEL) == version
            and pod["spec"]["containers"][0]["image"] == image
            and len(statuses) == 1
            and statuses[0].get("name") == "policy-api"
            and statuses[0].get("ready") is True
            and running_image_matches(
                self.configuration["mode"], image, digest, statuses[0].get("imageID", "")
            ),
            "Policy Pod image identity or readiness differs",
        )
        print(
            f"Policy Pod {pod['metadata']['name']} UID={pod['metadata']['uid']} "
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
        require(expected <= observed, "release Flux inventory does not own all Policy resources")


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
    require(len(records) == 1, "Policy image inspection differs")
    labels = records[0]["Config"]["Labels"]
    revision = os.environ.get("DEPLOY_IMAGE_SOURCE_REVISION", "")
    require(
        labels.get("org.opencontainers.image.revision") == revision
        and labels.get("org.opencontainers.image.version") == source_version(revision),
        "Policy OCI labels differ from the selected source",
    )
    if flux:
        require(image in records[0].get("RepoDigests", []), "Policy publication digest differs")
        return digest
    result = records[0]["Id"]
    require(valid_digest(result), "exact Policy image ID is required")
    return result


def valid_digest(value: str) -> bool:
    return bool(re.fullmatch(r"sha256:[0-9a-f]{64}", value)) and value != "sha256:" + "0" * 64


def secret_and_image(target: Target, image: str) -> None:
    image_id(target, image)


def resource_environment(target: Target) -> dict[str, str]:
    values = safe_environment()
    values.update(
        {
            "POLICY_RESOURCE_ENV": target.environment,
            "POLICY_RESOURCE_CONTEXT": target.context,
            "POLICY_RESOURCE_DATA_NS": target.data_namespace,
            "POLICY_RESOURCE_SVC_NS": target.resource_service_namespace,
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
            str(ROOT / "services/policy-service"),
            f"resource-{action}",
        ],
        cwd=ROOT,
        env=resource_environment(target),
        timeout_seconds=180,
        teardown_seconds=10,
        activity=f"Policy resource {action}",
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
            "roles",
            "targetSecret",
        }
        and all(
            isinstance(value[key], bool)
            for key in ("accessMatches", "databaseCompatible", "migrated")
        )
        and isinstance(value["roles"], list)
        and isinstance(value["credentials"], dict)
        and set(value["credentials"]) == {"go_policy_migrator", "go_policy_writer"}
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
    print(f"policy-deployment: {stage} resource state " + json.dumps(value, sort_keys=True))


def initialization_check(target: Target) -> None:
    resource_action(target, "verify")


def initialization_complete(target: Target) -> None:
    initialization_check(target)
    state = resource_snapshot(target)
    require(
        state["databaseCompatible"] is True
        and state["marker"] == "matches"
        and state["migrated"] is True,
        "Policy initialization is absent or differs from target enrollment",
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
        "Go Policy must have exactly its intended private HTTP and management Services",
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
    raise lifecycle.DeploymentError("Policy stop exceeded 90 seconds")


def response(port: int, path: str, payload: bytes | None = None) -> tuple[int, bytes]:
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=5)
    try:
        conn.request(
            "POST" if payload else "GET", path, payload, {"Content-Type": "application/json"}
        )
        result = conn.getresponse()
        return result.status, result.read(1024)
    finally:
        conn.close()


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
        "Policy direct RPC smoke did not execute and pass exactly once",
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
                f"POLICY_SMOKE_GRPC_ADDR=127.0.0.1:{port}",
            ],
            timeout=120,
        )
    except CommandError as error:
        raise lifecycle.DeploymentError("Policy direct RPC offer smoke failed") from error
    validate_direct_rpc_output(output)


def verify(target: Target, items: dict[str, dict]) -> None:
    """Verify the private Policy workload and its ready Service endpoint."""
    pod = verify_workload(target, items)
    verify_go_service(target, pod)


def verify_workload(target: Target, items: dict[str, dict]) -> dict:
    """Check the private Policy workload in its target namespace."""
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
            "Policy liveness or readiness response differs",
        )
        # An empty offer is rejected by validation before any provider call or write.
        status, body = response(ports["http"], "/offers", b"{}")
        require(
            status == 400
            and json.loads(body) == {"code": 3, "message": "invalid request", "details": []},
            "Policy HTTP offer rejection differs",
        )
        verify_direct_rpc(target.record["modulePath"], ports["grpc"])
    logs = target.kubectl("logs", pod["metadata"]["name"], "-c", "policy-api")
    records = [json.loads(line) for line in logs.splitlines()]
    expected = {
        "service_name": "policy-service",
        "service_namespace": "insurance-hub",
        "service_version": items["ConfigMap"]["data"]["SERVICE_VERSION"],
        "service_instance_id": pod["metadata"]["uid"],
        "deployment_environment_name": target.environment,
        "service_implementation": "go",
    }
    require(
        any(
            record.get("msg") == "service started" and expected.items() <= record.items()
            for record in records
        ),
        "Policy runtime identity differs",
    )
    container = items["Deployment"]["spec"]["template"]["spec"]["containers"][0]
    if any(item["name"] == "POLICY_DATABASE_URL" for item in container["env"]):
        # Readiness above ran the writer's bounded table reads from inside this Pod.
        require(
            any(
                record.get("msg") == "policy database ready"
                and record.get("database_role") == "go_policy_writer"
                for record in records
            ),
            "Policy Pod did not verify its writer database connection",
        )
        print("Policy database readiness passed through the writer role and verified TLS")
    print(
        "Policy HTTP and direct gRPC offer rejection, liveness, readiness and identity passed: "
        f"{expected}"
    )
    if probe == "1":
        verify_denial(target, pod)
        verify_business_access(target)
        verify_provider_access(target, items)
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


def verify_go_service(target: Target, pod: dict) -> None:
    names = ready_endpoint_pods(target, target.deployment)
    require(names == [pod["metadata"]["name"]], "Go Policy Service ready endpoints differ")
    require(
        ready_endpoint_pods(target, f"{target.deployment}-management") == names,
        "Go Policy management Service ready endpoints differ",
    )
    labels = target.json("get", "pod", names[0]).get("metadata", {}).get("labels", {})
    require(SELECTOR.items() <= labels.items(), "Go Policy Service endpoint is not Go Policy")


def run_probe(
    target: Target,
    name: str,
    description: str,
    args: list[str],
    labels: dict[str, str] | None = None,
) -> list[str]:
    token = uuid.uuid4().hex
    require(
        not target.json("get", "pod", name, "--ignore-not-found"), "Policy probe name is occupied"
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
            f"Policy {description} probe failed: {logs}",
        )
        return logs.splitlines()
    finally:
        primary_failure = sys.exception()
        try:
            actual = target.json("get", "pod", name, "--ignore-not-found")
            if actual:
                require(
                    actual["metadata"].get("labels", {}).get(PROBE_OWNER_LABEL) == token,
                    f"Policy {description} probe ownership differs",
                )
                target.kubectl("delete", "pod", name, "--timeout=45s", timeout=55)
        except Exception as cleanup_error:
            if primary_failure is None:
                raise
            print(
                f"policy-deployment: {description} probe cleanup failed: {cleanup_error}",
                file=sys.stderr,
            )


def verify_denial(target: Target, pod: dict) -> None:
    ip = str(IPv4Address(pod["status"]["podIP"]))
    observed = run_probe(
        target,
        "policy-access-denied",
        "denial",
        [
            'address=$1; shift; for port do denied "$address:$port" || exit 1; '
            'echo "Policy port $port denied"; done',
            ip,
            *(str(port) for port in PORTS.values()),
        ],
    )
    require(
        observed == [f"Policy port {port} denied" for port in PORTS.values()],
        "Policy workload denial result differs",
    )


def verify_business_access(target: Target) -> None:
    address = f"{target.deployment}:80"
    allowed = run_probe(
        target,
        "policy-gateway-allowed",
        "gateway allow",
        ['allowed "$1" || exit 1; echo "allowed $1"', address],
        labels=gateway_selector(target.environment),
    )
    require(allowed == [f"allowed {address}"], "gateway identity cannot reach Policy HTTP")
    denied = run_probe(
        target,
        "policy-http-denied",
        "HTTP denial",
        ['denied "$1" || exit 1; echo "denied $1"', address],
    )
    require(denied == [f"denied {address}"], "an unrelated workload reaches Policy HTTP")
    print("Policy HTTP passed for the gateway identity and was denied otherwise")


def verify_provider_access(target: Target, items: dict[str, dict]) -> None:
    """Only the Policy identity reaches the configured Product and Pricing gRPC ports."""
    data = items["ConfigMap"]["data"]
    addresses = [data["PRODUCT_GRPC_TARGET"], data["PRICING_GRPC_TARGET"]]
    allowed = run_probe(
        target,
        "policy-provider-allowed",
        "provider allow",
        ['for address do allowed "$address" || exit 1; echo "allowed $address"; done', *addresses],
        labels={**SELECTOR, "environment": target.environment},
    )
    require(
        allowed == [f"allowed {address}" for address in addresses],
        "Policy identity cannot reach a provider",
    )
    denied = run_probe(
        target,
        "policy-provider-denied",
        "provider denial",
        ['for address do denied "$address" || exit 1; echo "denied $address"; done', *addresses],
    )
    require(
        denied == [f"denied {address}" for address in addresses],
        "an unrelated workload reaches a provider",
    )
    print("Policy provider access passed for the Policy identity and was denied otherwise")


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
        print("Policy local-dev and QA renders passed")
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
        print(f"policy-deployment: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, interrupt)
    raise SystemExit(cli())
