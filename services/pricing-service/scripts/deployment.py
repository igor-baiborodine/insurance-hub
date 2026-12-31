"""Guarded deployment and private verification for Go Pricing."""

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
SELECTOR = {"app.kubernetes.io/name": "pricing-api", "app.kubernetes.io/component": "api"}
INIT_SELECTOR = {
    "app.kubernetes.io/name": "pricing-init",
    "app.kubernetes.io/component": "administration",
}
COMMON_LABELS = {
    **SELECTOR,
    "app.kubernetes.io/instance": "insurance-hub-pricing-api",
    "app.kubernetes.io/part-of": "insurance-hub",
    "app.kubernetes.io/managed-by": "kustomize",
}
GO_POLICY_SELECTOR = {
    "app.kubernetes.io/name": "policy-api",
    "app.kubernetes.io/component": "api",
}
VERSION_LABEL = "app.kubernetes.io/version"
PLACEHOLDER = "git-000000000000"
PORTS = {"http": 8080, "grpc": 9090, "management": 8081}
# Rendered resources by role, with their kind and unprefixed name. The ConfigMap name is hashed.
RESOURCES = {
    "ConfigMap": ("ConfigMap", "pricing-config"),
    "Deployment": ("Deployment", "pricing-api"),
    "Service": ("Service", "pricing-api"),
    "ManagementService": ("Service", "pricing-api-management"),
    "NetworkPolicy": ("NetworkPolicy", "pricing-api"),
}
# Pricing serves request/response reads with no background worker, so rollouts surge.
ROLLOUT = {"type": "RollingUpdate", "rollingUpdate": {"maxSurge": 1, "maxUnavailable": 0}}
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
TRI_HTTP_REQUEST = (
    b'{"productCode":"TRI","policyFrom":"2017-04-16","policyTo":"2018-04-15",'
    b'"selectedCovers":["C1","C2"],"answers":['
    b'{"questionCode":"NUM_OF_ADULTS","answer":1},'
    b'{"questionCode":"NUM_OF_CHILDREN","answer":1},'
    b'{"questionCode":"DESTINATION","answer":"EUR"}]}'
)
INVALID_DATE_HTTP_REQUEST = TRI_HTTP_REQUEST.replace(b"2017-04-16", b"invalid", 1)
# Compare exact bytes: parsed JSON equates 78.00 with 78 and would hide a scale change.
TRI_HTTP_RESPONSE = b'{"totalPrice":78,"coversPrices":{"C1":26,"C2":52}}'
INVALID_DATE_HTTP_RESPONSE = {"code": 3, "message": "invalid request", "details": []}
DIRECT_RPC_SMOKE = "TestDeployedDirectRPC_CalculatePrice"
DNS_EGRESS = ("kube-system", {"k8s-app": "kube-dns"}, [(53, "UDP"), (53, "TCP")])
ALLOY_EGRESS = (
    "qa-monitoring",
    {"app.kubernetes.io/name": "alloy", "app.kubernetes.io/instance": "qa-alloy"},
    [(4317, "TCP")],
)
DATABASE_EGRESS = {
    "local-dev": (
        "local-dev-all",
        {"cnpg.io/cluster": "local-dev-postgres-pricing"},
        [(5432, "TCP")],
    ),
    "qa": ("qa-data", {"cnpg.io/cluster": "qa-postgres-pricing"}, [(5432, "TCP")]),
}
PROBE_IMAGE = (
    "docker.io/curlimages/curl:8.16.0@"
    "sha256:463eaf6072688fe96ac64fa623fe73e1dbe25d8ad6c34404a669ad3ce1f104b6"
)
PROBE_OWNER_LABEL = "insurance-hub.io/pricing-denial-owner"
NETWORK_POLICY_CONVERGENCE_SECONDS = 4
# curl reports a completed TCP handshake as either message, depending on its version.
PROBE_SHELL_FUNCTIONS = (
    'connected() { case "$1" in *"Connected to"*|*"Established connection"*) return 0;; esac; '
    "return 1; }; "
    "denied() { status=0; output=$(curl --verbose --connect-timeout 2 --max-time 3 "
    '"telnet://$1" 2>&1) || status=$?; ! connected "$output" '
    '&& { [ "$status" = 7 ] || [ "$status" = 28 ]; }; }; '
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
        activity="Pricing deployment command",
        input_text=input_text,
    ).stdout


def source_version(revision: str) -> str:
    require(bool(re.fullmatch(r"[0-9a-f]{40}", revision)), "full image source revision is required")
    version = f"git-{revision[:12]}"
    require(version != PLACEHOLDER, "placeholder source revision is forbidden")
    return version


def policy_caller(environment: str) -> dict[str, str]:
    return {**GO_POLICY_SELECTOR, "environment": environment}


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


def expected_policy(environment: str, namespace: str) -> dict:
    destinations = (
        (DNS_EGRESS, DATABASE_EGRESS[environment], ALLOY_EGRESS)
        if environment == "qa"
        else (DNS_EGRESS, DATABASE_EGRESS[environment])
    )
    return {
        "podSelector": {"matchLabels": SELECTOR},
        "policyTypes": ["Ingress", "Egress"],
        "ingress": [
            {
                "from": [
                    {
                        "namespaceSelector": {
                            "matchLabels": {"kubernetes.io/metadata.name": namespace}
                        },
                        "podSelector": {"matchLabels": policy_caller(environment)},
                    }
                ],
                "ports": [{"port": PORTS["grpc"], "protocol": "TCP"}],
            },
        ],
        "egress": egress_rules(destinations),
    }


def expected_init_policy(environment: str) -> dict:
    """The Job admits no ingress and reaches only DNS and its own PostgreSQL cluster."""
    return {
        "podSelector": {"matchLabels": INIT_SELECTOR},
        "policyTypes": ["Ingress", "Egress"],
        "ingress": [],
        "egress": egress_rules((DNS_EGRESS, DATABASE_EGRESS[environment])),
    }


def policy_spec(spec: dict) -> dict:
    return {"ingress": [], "egress": [], **spec}


def live_service_matches(actual: dict, desired: dict) -> bool:
    exposure_fields = (
        "externalIPs",
        "externalName",
        "externalTrafficPolicy",
        "healthCheckNodePort",
        "loadBalancerIP",
        "loadBalancerSourceRanges",
    )
    return (
        {key: actual.get(key) for key in ("type", "selector", "ports")} == desired
        and actual.get("clusterIP") not in {None, "", "None"}
        and not any(actual.get(field) for field in exposure_fields)
    )


def render(environment: str) -> str:
    record = service_record(ROOT, "pricing")
    target = target_record(ROOT, record, environment)
    return run([os.environ.get("KUBECTL", "kubectl"), "kustomize", str(ROOT / target["overlay"])])


def render_administration(environment: str) -> str:
    record = service_record(ROOT, "pricing")
    target = target_record(ROOT, record, environment)
    return run(
        [
            os.environ.get("KUBECTL", "kubectl"),
            "kustomize",
            str(ROOT / target["initialization"]["overlay"]),
        ]
    )


def validate_render(environment: str, text: str) -> dict[str, dict]:
    target = target_record(ROOT, service_record(ROOT, "pricing"), environment)
    documents = list(yaml.safe_load_all(text))
    require(
        len(documents) == len(RESOURCES) and all(isinstance(item, dict) for item in documents),
        "Pricing render must contain exactly its Deployment, ConfigMap, NetworkPolicy and Services",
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
        require(len(matches) == 1, "Pricing resource name or inventory differs")
        require(
            matches[0]["metadata"].get("namespace") == target["namespace"],
            "Pricing resource name or namespace differs",
        )
        items[role] = matches[0]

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
        "Pricing selector, labels or rollout policy differs",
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
        "Pricing Pod isolation or security context differs",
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
            "volumeMounts",
            "resources",
            "startupProbe",
            "livenessProbe",
            "readinessProbe",
        }
        and container["name"] == "pricing-api"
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
            {"name": name, "containerPort": port, "protocol": "TCP"} for name, port in PORTS.items()
        ]
        and container["env"]
        == [
            {
                "name": "PRICING_DATABASE_URL",
                "valueFrom": {
                    "secretKeyRef": {
                        "name": f"{environment}-pricing-postgres-reader-creds",
                        "key": "database-url",
                    }
                },
            },
            {
                "name": "SERVICE_INSTANCE_ID",
                "valueFrom": {"fieldRef": {"apiVersion": "v1", "fieldPath": "metadata.uid"}},
            },
        ]
        and container["envFrom"]
        == [{"configMapRef": {"name": items["ConfigMap"]["metadata"]["name"]}}]
        and container["volumeMounts"]
        == [{"name": "postgres-ca", "mountPath": "/etc/pricing-service/postgres", "readOnly": True}]
        and pod["volumes"]
        == [
            {
                "name": "postgres-ca",
                "secret": {
                    "secretName": f"{environment}-pricing-postgres-reader-creds",
                    "items": [{"key": "ca.crt", "path": "ca.crt"}],
                    "defaultMode": 292,
                },
            }
        ]
        and container["resources"]
        == {
            "requests": {"cpu": "50m", "memory": "32Mi"},
            "limits": {"cpu": "200m", "memory": "128Mi"},
        },
        "Pricing container security, ports, resources or identity binding differs",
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
            "Pricing management probe differs",
        )
    data = items["ConfigMap"]["data"]
    version = data.get("SERVICE_VERSION", "")
    expected_data = {
        "SERVICE_NAME": "pricing-service",
        "DEPLOYMENT_ENVIRONMENT": environment,
        "HTTP_ADDR": "0.0.0.0:8080",
        "GRPC_ADDR": "0.0.0.0:9090",
        "HEALTH_ADDR": "0.0.0.0:8081",
        "DB_MAX_CONNS": "8",
        "DB_CONNECT_TIMEOUT": "3s",
        "DB_ACQUIRE_TIMEOUT": "2s",
        "DB_QUERY_TIMEOUT": "5s",
        "STARTUP_TIMEOUT": "10s",
        "SERVICE_VERSION": version,
        "OTEL_ENABLED": "true" if environment == "qa" else "false",
        **COMMON_CONFIG,
    }
    if environment == "qa":
        expected_data["OTEL_EXPORTER_OTLP_ENDPOINT"] = (
            "http://qa-alloy.qa-monitoring.svc.cluster.local:4317"
        )
    require(
        data == expected_data
        and bool(re.fullmatch(r"git-[0-9a-f]{12}|\$\{PRICING_SERVICE_VERSION\}", version))
        and all(
            metadata["labels"].get(VERSION_LABEL) == version
            for metadata in (deployment["metadata"], template["metadata"])
        ),
        "Pricing runtime config or version labels differ",
    )
    image = container["image"]
    if environment == "qa":
        registry = "ghcr.io/igor-baiborodine/insurance-hub/pricing-api"
        require(
            (
                version == "${PRICING_SERVICE_VERSION}"
                and image == f"{registry}:${{PRICING_SERVICE_VERSION}}"
            )
            or (
                bool(re.fullmatch(r"git-[0-9a-f]{12}", version))
                and bool(
                    re.fullmatch(
                        rf"{re.escape(registry)}(?:"
                        rf":(?:1\.[0-9]+\.[0-9]+|{re.escape(version)})"
                        rf"|@sha256:[0-9a-f]{{64}})",
                        image,
                    )
                )
            ),
            "QA image and release version differ",
        )
    else:
        # The direct deploy path injects the source-derived version and image.
        require(version == PLACEHOLDER, "local-dev must commit the placeholder version")
        require(
            image == f"insurance-hub-pricing-api:1.0.0-local.{version[4:]}",
            "local image and release version differ",
        )
    require(
        policy_spec(items["NetworkPolicy"]["spec"])
        == expected_policy(environment, target["namespace"]),
        "Pricing NetworkPolicy must allow only scoped Go Policy gRPC and accepted egress",
    )
    for role, component, ports in (
        ("Service", "api", (("http", 80), ("grpc", PORTS["grpc"]))),
        ("ManagementService", "management", (("management", PORTS["management"]),)),
    ):
        require(
            items[role]["metadata"].get("labels")
            == {**labels, "app.kubernetes.io/component": component},
            "Pricing Service labels differ",
        )
        require(
            items[role]["spec"]
            == {
                "type": "ClusterIP",
                "selector": SELECTOR,
                "ports": [
                    {"name": name, "port": port, "targetPort": name, "protocol": "TCP"}
                    for name, port in ports
                ],
            },
            "Pricing Services must expose only HTTP and gRPC, and management, to the Go Pods",
        )
    return items


def validate_administration(environment: str, text: str) -> dict:
    record = service_record(ROOT, "pricing")
    target = target_record(ROOT, record, environment)
    try:
        job, network = release.administration_documents(text, record, target)
    except release.ReleaseSelectionError as error:
        raise lifecycle.DeploymentError(str(error)) from error
    require(
        job["metadata"]["name"] == f"{environment}-pricing-init"
        and job["metadata"]["namespace"] == target["namespace"]
        and job["spec"]["backoffLimit"] == 0
        and job["spec"]["activeDeadlineSeconds"] == 300,
        "Pricing administration Job identity or retry budget differs",
    )
    pod = job["spec"]["template"]["spec"]
    require(
        pod["automountServiceAccountToken"] is False
        and pod["enableServiceLinks"] is False
        and pod["restartPolicy"] == "Never"
        and len(pod["initContainers"]) == 1
        and len(pod["containers"]) == 1,
        "Pricing administration Pod isolation or execution order differs",
    )
    migrate = pod["initContainers"][0]
    seed = pod["containers"][0]
    require(
        migrate["name"] == "migrate"
        and migrate["command"] == ["/pricing-migrate"]
        and seed["name"] == "seed"
        and seed["command"] == ["/pricing-seed"]
        and migrate["image"] == seed["image"]
        and {mount["name"] for mount in migrate["volumeMounts"]} == {"target", "migrator"}
        and {mount["name"] for mount in seed["volumeMounts"]} == {"target", "seeder"},
        "Pricing administration must migrate before seed with operation-specific credentials",
    )
    expected_timeout = "${MIGRATION_TIMEOUT}" if environment == "qa" else "120s"
    require(
        migrate["args"]
        == [
            "--operation=migrate",
            f"--environment={environment}",
            f"--context={target['context']}",
            "--target-file=/etc/pricing-admin/target/target.json",
            "--database-url-file=/etc/pricing-admin/migrator/database-url",
            "--ca-file=/etc/pricing-admin/migrator/ca.crt",
            f"--timeout={expected_timeout}",
        ]
        and seed["args"]
        == [
            f"--environment={environment}",
            f"--context={target['context']}",
            "--target-file=/etc/pricing-admin/target/target.json",
            "--database-url-file=/etc/pricing-admin/seeder/database-url",
            "--ca-file=/etc/pricing-admin/seeder/ca.crt",
        ],
        "Pricing administration target or bounded command arguments differ",
    )
    secrets = {volume["name"]: volume["secret"]["secretName"] for volume in pod["volumes"]}
    require(
        secrets
        == {
            "target": f"{environment}-pricing-postgres-admin-target",
            "migrator": f"{environment}-pricing-postgres-migrator-creds",
            "seeder": f"{environment}-pricing-postgres-seeder-creds",
        }
        and f"{environment}-pricing-postgres-reader-creds" not in secrets.values(),
        "Pricing administration Secret binding differs",
    )
    require(
        network is not None and policy_spec(network["spec"]) == expected_init_policy(environment),
        "Pricing initialization egress must allow only DNS and the Pricing PostgreSQL cluster",
    )
    return job


def qa_release_ownership() -> None:
    resources = yaml.safe_load((ROOT / "k8s/overlays/qa/svc/kustomization.yaml").read_text())[
        "resources"
    ]
    require(
        not [resource for resource in resources if resource.startswith("./pricing/")],
        "shared QA ownership must not include nested Pricing resources",
    )
    require("./pricing" not in resources, "shared QA ownership must not activate Pricing Go")
    flux_resources = yaml.safe_load((ROOT / "k8s/flux/qa/kustomization.yaml").read_text())[
        "resources"
    ]
    require(
        flux_resources.count("./releases/pricing/release.yaml") == 1,
        "QA Pricing release owner must be included exactly once",
    )
    bundle = list(
        yaml.safe_load_all((ROOT / "k8s/flux/qa/releases/pricing/release.yaml").read_text())
    )
    api = [item for item in bundle if item.get("metadata", {}).get("name") == "qa-pricing-api"]
    sources = {item["metadata"]["name"] for item in bundle if item.get("kind") == "GitRepository"}
    initialization = {
        item["metadata"]["name"]: item
        for item in bundle
        if item.get("kind") == "Kustomization"
        and item.get("spec", {}).get("path", "").endswith("/administration")
    }
    require(
        len(api) == 1 and bool(initialization) and api[0]["spec"]["sourceRef"]["name"] in sources,
        "QA Pricing release bundle must contain one API owner and its sources",
    )
    # The staged predecessor's image predates the administration commands; it must never run.
    require(
        all(
            item["spec"].get("suspend") is True
            for item in initialization.values()
            if item["metadata"].get("annotations", {}).get("insurance-hub.io/staged-predecessor")
            == "true"
        ),
        "staged Pricing predecessor must not run initialization",
    )
    dependencies = api[0]["spec"].get("dependsOn")
    if dependencies is None:
        require(
            all(item["spec"].get("suspend") is True for item in initialization.values()),
            "staged Pricing release must retain the old API without running initialization",
        )
        return
    prerequisite = (
        initialization.get(dependencies[0].get("name")) if len(dependencies) == 1 else None
    )
    require(
        prerequisite is not None
        and prerequisite["spec"].get("suspend") is not True
        and prerequisite["spec"]["sourceRef"] == api[0]["spec"]["sourceRef"],
        "QA Pricing API must depend on its own release initialization",
    )


def check_render() -> None:
    for environment in ("local-dev", "qa"):
        validate_render(environment, render(environment))
        validate_administration(environment, render_administration(environment))
    qa_release_ownership()


class Target:
    service = "pricing"

    def __init__(self) -> None:
        self.record = service_record(ROOT, self.service)
        self.environment = os.environ.get("DEPLOY_ENV", "")
        self.configuration = target_record(ROOT, self.record, self.environment)
        self.context = self.configuration["context"]
        self.namespace = self.configuration["namespace"]
        self.resource_service_namespace = self.namespace
        self.data_namespace = self.configuration["dataNamespace"]
        for key, expected in (
            ("DEPLOY_CONTEXT", self.context),
            ("DEPLOY_SVC_NS", self.namespace),
            ("DEPLOY_DATA_NS", self.data_namespace),
        ):
            require(os.environ.get(key) == expected, f"{key} must explicitly equal {expected}")
        self.deployment = f"{self.environment}-pricing-api"
        self.secret = f"{self.environment}-pricing-postgres-reader-creds"
        self.administration_overlay = ROOT / self.configuration["initialization"]["overlay"]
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
        data_namespace = self.json("get", "namespace", self.data_namespace)
        require(
            data_namespace.get("metadata", {}).get("name") == self.data_namespace
            and data_namespace.get("status", {}).get("phase") == "Active",
            "target data namespace is not active",
        )

    def rendered(self) -> tuple[str, dict[str, dict], str]:
        if self.configuration["mode"] == "flux" and "@sha256:" in os.environ.get(
            "DEPLOY_IMAGE_REF", ""
        ):
            rendered = lifecycle.release_render(
                self,
                lambda overlay: run(
                    [os.environ.get("KUBECTL", "kubectl"), "kustomize", str(overlay)]
                ),
            )
        else:
            rendered = render(self.environment)
        items = validate_render(self.environment, rendered)
        deployment = items["Deployment"]
        template = deployment["spec"]["template"]
        container = template["spec"]["containers"][0]
        config = items["ConfigMap"]["data"]
        if self.configuration["mode"] == "direct":
            version = source_version(os.environ.get("DEPLOY_IMAGE_SOURCE_REVISION", ""))
            image = os.environ.get("DEPLOY_IMAGE_REF", "")
            require(
                image == f"{self.record['localImage']}:1.0.0-local.{version[4:]}",
                "select the exact local Pricing image for the source revision",
            )
            container["image"] = image
            config["SERVICE_VERSION"] = version
            for metadata in (deployment["metadata"], template["metadata"]):
                metadata["labels"][VERSION_LABEL] = version
        else:
            require(
                "@sha256:" in os.environ.get("DEPLOY_IMAGE_REF", ""),
                "select the immutable reviewed QA image",
            )
            container["image"] = lifecycle.release_image(self)
            require(
                container["image"] == os.environ["DEPLOY_IMAGE_REF"],
                "QA image differs from the reviewed release",
            )
        self.template_labels = template["metadata"]["labels"]
        return yaml.safe_dump_all(items.values(), explicit_start=True), items, container["image"]

    def live(self, items: dict[str, dict], *, require_deployment: bool) -> dict:
        deployment = self.json("get", "deployment", self.deployment, "--ignore-not-found")
        for role in ("Deployment", "ConfigMap", "NetworkPolicy", "Service", "ManagementService"):
            desired = items[role]
            kind = desired["kind"]
            actual = (
                deployment
                if kind == "Deployment"
                else self.json(
                    "get", kind.lower(), desired["metadata"]["name"], "--ignore-not-found"
                )
            )
            require(actual or not require_deployment, f"Pricing {kind} is missing")
            if not actual:
                continue
            metadata = actual.get("metadata", {})
            require(
                metadata.get("namespace") == self.namespace
                and metadata.get("labels", {}).get("app.kubernetes.io/name") == "pricing-api"
                and metadata.get("labels", {}).get("app.kubernetes.io/managed-by") == "kustomize",
                f"existing {kind} is outside Pricing ownership",
            )
            if kind == "Deployment":
                require(
                    actual["spec"]["selector"] == {"matchLabels": SELECTOR}, "live selector differs"
                )
            if require_deployment and kind == "ConfigMap":
                require(actual.get("data") == desired["data"], "live Pricing configuration differs")
            if require_deployment and kind == "NetworkPolicy":
                require(
                    policy_spec(actual["spec"]) == desired["spec"], "live Pricing policy differs"
                )
            if require_deployment and kind == "Service":
                require(
                    live_service_matches(actual["spec"], desired["spec"]),
                    "live Pricing Service differs",
                )
        check_requested_route(self)
        for policy in self.json("get", "networkpolicies").get("items", []):
            if policy["metadata"]["name"] == self.deployment:
                continue
            selector = policy["spec"]["podSelector"].get("matchLabels", {})
            require(
                not selector.items() <= self.template_labels.items(),
                "unexpected NetworkPolicy may permit Pricing access",
            )
        if not require_deployment:
            return {}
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
            "Pricing Deployment release identity or readiness differs",
        )
        selector = ",".join(f"{key}={value}" for key, value in SELECTOR.items())
        pods = [
            pod
            for pod in self.json("get", "pods", "-l", selector).get("items", [])
            if not pod["metadata"].get("deletionTimestamp")
        ]
        require(len(pods) == 1, "expected exactly one selected Pricing Pod")
        pod = pods[0]
        statuses = pod["status"].get("containerStatuses", [])
        digest = image_id(self, image)
        require(
            pod["metadata"]["labels"].get(VERSION_LABEL) == version
            and pod["spec"]["containers"][0]["image"] == image
            and len(statuses) == 1
            and statuses[0].get("name") == "pricing-api"
            and statuses[0].get("ready") is True
            and running_image_matches(
                self.configuration["mode"], image, digest, statuses[0].get("imageID", "")
            ),
            "Pricing Pod image identity or readiness differs",
        )
        print(
            f"Pricing Pod {pod['metadata']['name']} UID={pod['metadata']['uid']} "
            f"version={version} image={image} imageID={statuses[0]['imageID']}"
        )
        return pod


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
        image = f"{target.record['registryImage']}@{digest}"
    records = json.loads(run([os.environ.get("DOCKER", "docker"), "image", "inspect", image]))
    require(len(records) == 1, "Pricing image inspection differs")
    labels = records[0]["Config"]["Labels"]
    revision = os.environ.get("DEPLOY_IMAGE_SOURCE_REVISION", "")
    require(
        labels.get("org.opencontainers.image.revision") == revision
        and labels.get("org.opencontainers.image.version") == source_version(revision),
        "Pricing OCI labels differ from the selected source",
    )
    if flux:
        require(image in records[0].get("RepoDigests", []), "Pricing publication digest differs")
        return digest
    result = records[0]["Id"]
    require(valid_digest(result), "exact Pricing image ID is required")
    return result


def valid_digest(value: str) -> bool:
    return bool(re.fullmatch(r"sha256:[0-9a-f]{64}", value)) and value != "sha256:" + "0" * 64


def secret_and_image(target: Target, image: str) -> None:
    secret = target.json("get", "secret", target.secret)
    require(
        secret.get("kind") == "Secret"
        and set(secret.get("data", {})) == {"database-url", "ca.crt"},
        "reader Secret is absent or has unexpected keys",
    )
    image_id(target, image)


def resource_environment(target: Target) -> dict[str, str]:
    values = safe_environment()
    values.update(
        {
            "PRICING_RESOURCE_ENV": target.environment,
            "PRICING_RESOURCE_CONTEXT": target.context,
            "PRICING_RESOURCE_DATA_NS": target.data_namespace,
            "PRICING_RESOURCE_SVC_NS": target.resource_service_namespace,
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
            str(ROOT / "services/pricing-service"),
            f"resource-{action}",
        ],
        cwd=ROOT,
        env=resource_environment(target),
        timeout_seconds=180,
        teardown_seconds=10,
        activity=f"Pricing resource {action}",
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
            "roles",
            "memberships",
            "target",
            "databaseCompatible",
            "credentials",
            "markerMatchesEnrollment",
            "statementTimeouts",
        }
        and isinstance(value["roles"], list)
        and isinstance(value["memberships"], list)
        and (value["target"] is None or isinstance(value["target"], dict))
        and isinstance(value["databaseCompatible"], bool)
        and isinstance(value["credentials"], dict)
        and set(value["credentials"])
        == {"go_pricing_reader", "go_pricing_migrator", "go_pricing_seeder"}
        and set(value["credentials"].values()) <= {"missing", "present", "CA differs"}
        and isinstance(value["markerMatchesEnrollment"], bool)
        and isinstance(value["statementTimeouts"], dict)
        and all(isinstance(item, str) for item in value["statementTimeouts"].values()),
        "resource inspection has unexpected state",
    )
    return value


def administration_snapshot(target: Target) -> dict[str, Any]:
    return resource_snapshot(target)


def role_snapshot(target: Target) -> dict[str, Any]:
    return resource_snapshot(target)


def record_snapshot(stage: str, value: dict[str, Any]) -> None:
    print(f"pricing-deployment: {stage} catalog identity " + json.dumps(value, sort_keys=True))


def initialization_check(target: Target) -> None:
    resource_action(target, "verify")


def initialization_complete(target: Target) -> None:
    initialization_check(target)
    state = resource_snapshot(target)
    require(
        state["databaseCompatible"] is True and state["markerMatchesEnrollment"] is True,
        "Pricing initialization is absent or differs from target enrollment",
    )


def check_requested_route(target: Target) -> None:
    for service in target.json("get", "services").get("items", []):
        selector = service["spec"].get("selector") or {}
        if service["metadata"]["name"] in {target.deployment, f"{target.deployment}-management"}:
            continue
        require(
            not (selector and selector.items() <= target.template_labels.items()),
            "unexpected Service may expose Pricing",
        )

    resources = set(
        run(
            [
                target.kubectl_binary,
                "--context",
                target.context,
                "api-resources",
                "--verbs=list",
                "-o",
                "name",
            ]
        ).splitlines()
    )
    for kind in (
        "ingresses.networking.k8s.io",
        "httproutes.gateway.networking.k8s.io",
        "grpcroutes.gateway.networking.k8s.io",
    ):
        if kind not in resources:
            continue
        listing = json.loads(
            run(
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
            or "{}"
        )
        require(
            not any(
                route_references_service(kind, item, target.deployment, target.namespace)
                for item in listing.get("items", [])
            ),
            "public route references Pricing",
        )


def route_references_service(kind: str, item: dict, service: str, namespace: str) -> bool:
    spec = item.get("spec", {})
    route_namespace = item.get("metadata", {}).get("namespace")
    if kind == "ingresses.networking.k8s.io":
        if route_namespace != namespace:
            return False
        backends = [spec.get("defaultBackend", {})]
        backends.extend(
            path.get("backend", {})
            for rule in spec.get("rules", [])
            for path in rule.get("http", {}).get("paths", [])
        )
        return any(backend.get("service", {}).get("name") == service for backend in backends)
    return any(
        reference.get("name") == service
        and reference.get("kind", "Service") == "Service"
        and reference.get("group", "") in {"", "core"}
        and reference.get("namespace", route_namespace) == namespace
        for rule in spec.get("rules", [])
        for reference in rule.get("backendRefs", [])
    )


def rollout(target: Target) -> None:
    target.kubectl(
        "rollout", "status", f"deployment/{target.deployment}", "--timeout=180s", timeout=195
    )


def stop(target: Target, items: dict[str, dict]) -> None:
    target.live(items, require_deployment=False)
    before = resource_snapshot(target)
    record_snapshot("before stop", before)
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
            after = resource_snapshot(target)
            record_snapshot("after stop", after)
            require(after == before, "Pricing protected state changed during local stop")
            return
        time.sleep(max(0, min(1, deadline - time.monotonic())))
    raise lifecycle.DeploymentError("Pricing stop exceeded 90 seconds")


def response(port: int, path: str, payload: bytes | None = None) -> tuple[int, str, bytes]:
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=5)
    try:
        conn.request(
            "POST" if payload else "GET", path, payload, {"Content-Type": "application/json"}
        )
        result = conn.getresponse()
        return result.status, result.getheader("Content-Type", ""), result.read(1024)
    finally:
        conn.close()


def json_object(body: bytes, failure: str) -> dict[str, Any]:
    try:
        value = json.loads(body)
    except (UnicodeDecodeError, json.JSONDecodeError) as error:
        raise lifecycle.DeploymentError(failure) from error
    require(type(value) is dict, failure)
    return value


def verify_business_http(port: int) -> None:
    status, content_type, body = response(port, "/pricing/calculate", TRI_HTTP_REQUEST)
    require(
        status == 200
        and content_type.split(";", 1)[0].strip().lower() == "application/json"
        and body == TRI_HTTP_RESPONSE,
        "Pricing HTTP TRI quote differs",
    )
    status, content_type, body = response(port, "/pricing/calculate", INVALID_DATE_HTTP_REQUEST)
    require(
        status == 400
        and content_type.split(";", 1)[0].strip().lower() == "application/json"
        and json_object(body, "Pricing HTTP invalid-date rejection differs")
        == INVALID_DATE_HTTP_RESPONSE,
        "Pricing HTTP invalid-date rejection differs",
    )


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
        "Pricing direct RPC smoke did not execute and pass exactly once",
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
                f"PRICING_SMOKE_GRPC_ADDR=127.0.0.1:{port}",
            ],
            timeout=120,
        )
    except CommandError as error:
        if "direct Pricing quote differs" in error.stdout:
            message = "Pricing direct RPC TRI quote differs"
        elif "direct Pricing rejection differs" in error.stdout:
            message = "Pricing direct RPC invalid-date rejection differs"
        else:
            message = "Pricing direct RPC smoke failed"
        raise lifecycle.DeploymentError(message) from error
    validate_direct_rpc_output(output)


def verify(target: Target, items: dict[str, dict]) -> None:
    probe = os.environ.get("DEPLOY_DENIAL_PROBE", "0")
    require(probe in {"0", "1"}, "DEPLOY_DENIAL_PROBE must be 0 or 1")
    pod = target.live(items, require_deployment=True)
    before = resource_snapshot(target)
    record_snapshot("before verification", before)
    resource_action(target, "verify")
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
            response(ports["management"], "/livez") == (200, "text/plain; charset=utf-8", b"live\n")
            and response(ports["management"], "/readyz")
            == (200, "text/plain; charset=utf-8", b"ready\n"),
            "Pricing liveness or readiness response differs",
        )
        verify_business_http(ports["http"])
        verify_direct_rpc(target.record["modulePath"], ports["grpc"])
    logs = target.kubectl("logs", pod["metadata"]["name"], "-c", "pricing-api")
    records = [json.loads(line) for line in logs.splitlines()]
    expected = {
        "service_name": "pricing-service",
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
        "Pricing runtime identity differs",
    )
    print(
        "Pricing HTTP and direct gRPC TRI quote/rejection, liveness, readiness and identity "
        f"passed: {expected}"
    )
    if probe == "1":
        verify_denial(target, pod)
        verify_go_policy_access(target, pod)
    after = resource_snapshot(target)
    record_snapshot("after verification", after)
    require(after == before, "Pricing protected state changed during verification")


def run_probe(
    target: Target, name: str, description: str, labels: dict[str, str], args: list[str]
) -> list[str]:
    token = uuid.uuid4().hex
    require(
        not target.json("get", "pod", name, "--ignore-not-found"), "Pricing probe name is occupied"
    )
    probe = {
        "apiVersion": "v1",
        "kind": "Pod",
        "metadata": {
            "name": name,
            "namespace": target.namespace,
            "labels": {**labels, PROBE_OWNER_LABEL: token},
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
            f"Pricing {description} probe failed: {logs}",
        )
        return logs.splitlines()
    finally:
        primary_failure = sys.exception()
        try:
            actual = target.json("get", "pod", name, "--ignore-not-found")
            if actual:
                require(
                    actual["metadata"].get("labels", {}).get(PROBE_OWNER_LABEL) == token,
                    f"Pricing {description} probe ownership differs",
                )
                target.kubectl("delete", "pod", name, "--timeout=45s", timeout=55)
        except Exception as cleanup_error:
            if primary_failure is None:
                raise
            print(
                f"pricing-deployment: {description} probe cleanup failed: {cleanup_error}",
                file=sys.stderr,
            )


def verify_denial(target: Target, pod: dict) -> None:
    ip = str(IPv4Address(pod["status"]["podIP"]))
    observed = run_probe(
        target,
        "pricing-access-denied",
        "denial",
        {},
        [
            'address=$1; shift; for port do denied "$address:$port" || exit 1; '
            'echo "Pricing port $port denied"; done',
            ip,
            *(str(port) for port in PORTS.values()),
        ],
    )
    require(
        observed == [f"Pricing port {port} denied" for port in PORTS.values()],
        "Pricing workload denial result differs",
    )
    print("\n".join(observed))


def verify_go_policy_access(target: Target, pod: dict) -> None:
    ip = str(IPv4Address(pod["status"]["podIP"]))
    observed = run_probe(
        target,
        "pricing-go-policy-access",
        "Go Policy",
        policy_caller(target.environment),
        [
            "service=$1; address=$2; "
            "output=$(curl --verbose --connect-timeout 2 --max-time 3 "
            '"telnet://$service:9090" 2>&1) || true; '
            'connected "$output" || { '
            'echo "Pricing Go Policy gRPC probe failed: $output" >&2; exit 1; }; '
            'echo "Pricing Go Policy gRPC access passed"; '
            'for endpoint in "$service:80" "$address:8081"; do '
            'denied "$endpoint" || exit 1; echo "Pricing Go Policy $endpoint denied"; done',
            target.deployment,
            ip,
        ],
    )
    require(
        observed
        == [
            "Pricing Go Policy gRPC access passed",
            f"Pricing Go Policy {target.deployment}:80 denied",
            f"Pricing Go Policy {ip}:{PORTS['management']} denied",
        ],
        "Pricing Go Policy access result differs",
    )
    print("\n".join(observed))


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
        print("Pricing local-dev and QA renders passed")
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
        print(f"pricing-deployment: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, interrupt)
    raise SystemExit(cli())
