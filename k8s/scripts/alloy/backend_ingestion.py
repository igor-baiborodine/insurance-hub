#!/usr/bin/env python3
"""Prove Alloy delivery to pinned disposable telemetry backends.

The harness owns a uniquely named Docker network and every container it creates.
It derives the disposable Alloy configuration from the checked-in source, replacing
only Kubernetes association/discovery and in-cluster addresses. Signal policy,
queues, retries, batches, exporters, and log processing stay production-owned.
"""

from __future__ import annotations

import argparse
import json
import math
import os
import re
import signal
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
from collections.abc import Callable, Iterable, Mapping, Sequence
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

import alloy_runtime
import check_backend_config as backend_check

TIMEOUT = 90
CLEANUP_TIMEOUT = 15
SERVICE_VERSION = "git-135beef00000"
SERVICE_INSTANCE_ID = "13500000-0000-4000-8000-000000000015"
SERVICE_TRACE_ID = "13513513513513513513513513513515"
SYNTHETIC_TRACE_ID = "51515151515151515151515151515151"
JAVA_TRACE_ID = "42424242424242424242424242424242"
DOCUMENT_SENSITIVE_SENTINEL = "SENTINEL-document-observability-private"
CHAT_SENSITIVE_SENTINEL = "SENTINEL-chat-observability-private"
PRICING_SENSITIVE_SENTINEL = "SENTINEL-pricing-observability-private"
PRICING_FAILURE_TRACE_ID = "50350350350350350350350350350350"
CONTAINER_ID = re.compile(r"^[0-9a-f]{64}$")

METRIC_IDENTITY = {
    "service_namespace": "insurance-hub",
    "service_version": SERVICE_VERSION,
    "service_instance_id": SERVICE_INSTANCE_ID,
    "deployment_environment_name": "qa",
    "service_implementation": "go",
    "k8s_cluster_name": "qa-insurance-hub",
    "k8s_namespace_name": "qa-svc",
}

DATABASE_HISTOGRAM_BOUNDS = (
    "0.001",
    "0.005",
    "0.01",
    "0.05",
    "0.1",
    "0.5",
    "1",
    "5",
    "10",
    "+Inf",
)

REQUEST_HISTOGRAM_BOUNDS = (
    "0.005",
    "0.01",
    "0.025",
    "0.05",
    "0.075",
    "0.1",
    "0.25",
    "0.5",
    "0.75",
    "1",
    "2.5",
    "5",
    "7.5",
    "10",
    "+Inf",
)

DISPOSABLE_REMOTE_WRITE_ENDPOINT = "http://prometheus:9090/api/v1/write"
REMOTE_WRITE_FAILED_METRIC = "prometheus_remote_storage_samples_failed_total"
REMOTE_WRITE_PENDING_METRIC = "prometheus_remote_storage_samples_pending"

PROMETHEUS_SAMPLE_PATTERN = re.compile(
    r"^(?P<name>[A-Za-z_:][A-Za-z0-9_:]*)"
    r"(?:\{(?P<labels>.*)\})?\s+"
    r"(?P<value>[-+]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][-+]?[0-9]+)?|"
    r"NaN|[+-]Inf)(?:\s+[0-9]+)?$"
)
PROMETHEUS_LABEL_PATTERN = re.compile(
    r'(?P<name>[A-Za-z_][A-Za-z0-9_]*)="(?P<value>(?:\\.|[^"\\])*)"'
)


class HarnessError(Exception):
    """A bounded disposable-backend validation failure."""


@dataclass(frozen=True)
class PrometheusSample:
    name: str
    labels: dict[str, str]
    value: float


def parse_prometheus_labels(text: str) -> dict[str, str]:
    labels: dict[str, str] = {}
    position = 0
    while position < len(text):
        match = PROMETHEUS_LABEL_PATTERN.match(text, position)
        if match is None:
            raise HarnessError(f"invalid Prometheus label set: {text!r}")
        name = match.group("name")
        if name in labels:
            raise HarnessError(f"duplicate Prometheus label: {name}")
        labels[name] = json.loads(f'"{match.group("value")}"')
        position = match.end()
        if position == len(text):
            break
        if text[position] != ",":
            raise HarnessError(f"invalid Prometheus label separator: {text!r}")
        position += 1
    return labels


def parse_prometheus_exposition(text: str) -> list[PrometheusSample]:
    samples = []
    for line_number, raw_line in enumerate(text.splitlines(), start=1):
        line = raw_line.strip()
        if not line or line.startswith("#"):
            continue
        match = PROMETHEUS_SAMPLE_PATTERN.fullmatch(line)
        if match is None:
            raise HarnessError(f"invalid Prometheus sample on line {line_number}: {raw_line!r}")
        samples.append(
            PrometheusSample(
                name=match.group("name"),
                labels=parse_prometheus_labels(match.group("labels") or ""),
                value=float(match.group("value")),
            )
        )
    return samples


def remote_write_sample_value(text: str, metric_name: str, endpoint: str) -> float:
    matches = [
        sample
        for sample in parse_prometheus_exposition(text)
        if sample.name == metric_name and sample.labels.get("url") == endpoint
    ]
    if len(matches) != 1:
        raise HarnessError(
            f"{metric_name} has {len(matches)} series for remote-write endpoint {endpoint}"
        )
    if not math.isfinite(matches[0].value):
        raise HarnessError(
            f"{metric_name} has a non-finite value for remote-write endpoint {endpoint}"
        )
    return matches[0].value


def block_range(config: str, marker: str) -> tuple[int, int]:
    start = config.find(marker)
    if start < 0:
        raise HarnessError(f"missing Alloy block: {marker}")
    opening = config.find("{", start)
    depth = 0
    for index in range(opening, len(config)):
        if config[index] == "{":
            depth += 1
        elif config[index] == "}":
            depth -= 1
            if depth == 0:
                return start, index + 1
    raise HarnessError(f"unterminated Alloy block: {marker}")


def replace_block(config: str, marker: str, replacement: str) -> str:
    start, end = block_range(config, marker)
    return config[:start] + replacement + config[end:]


def association_block(name: str, legacy: bool = False) -> str:
    metric_output = (
        "" if legacy else "\n    metrics = [otelcol.processor.transform.qa_resource_identity.input]"
    )
    output_target = (
        "otelcol.processor.transform.legacy_java_identity.input"
        if legacy
        else "otelcol.processor.transform.qa_resource_identity.input"
    )
    conditions = ' where attributes["service.name"] != nil'
    implementation = "java" if legacy else "go"
    container_suffix = "-api-legacy" if legacy else "-api"
    pod_uid_value = f'"{SERVICE_INSTANCE_ID}"' if legacy else 'attributes["service.instance.id"]'
    version_value = f'"{SERVICE_VERSION}"' if legacy else 'attributes["service.version"]'
    statements = [
        f'`set(attributes["k8s.namespace.name"], "qa-svc"){conditions}`',
        f'`set(attributes["k8s.cluster.name"], "qa-insurance-hub"){conditions}`',
        f'`set(attributes["k8s.container.name"], attributes["service.name"]){conditions}`',
        f'`replace_pattern(attributes["k8s.container.name"], "-service$", "{container_suffix}"){conditions}`',
        f'`set(attributes["k8s.pod.uid"], {pod_uid_value}){conditions}`',
        f'`set(attributes["insurance_hub.k8s.service.version"], {version_value}){conditions}`',
        f'`set(attributes["insurance_hub.service.implementation"], "{implementation}") where attributes["insurance_hub.service.implementation"] == nil`',
    ]
    statement_text = ",\n      ".join(statements)
    if legacy:
        body = f"""otelcol.processor.transform \"{name}\" {{
  error_mode = \"propagate\"
  trace_statements {{
    context = \"resource\"
    statements = [
      {statement_text},
    ]
  }}
  output {{
    traces = [{output_target}]
  }}
}}"""
    else:
        body = f"""otelcol.processor.transform \"{name}\" {{
  error_mode = \"propagate\"
  trace_statements {{
    context = \"resource\"
    statements = [
      {statement_text},
    ]
  }}
  metric_statements {{
    context = \"resource\"
    statements = [
      {statement_text},
    ]
  }}
  output {{
    traces  = [{output_target}]{metric_output}
  }}
}}"""
    return body


def build_alloy_config(source: str, service_domain: str, log_path: str) -> str:
    config = replace_block(
        source,
        'otelcol.processor.k8sattributes "legacy_java"',
        association_block("legacy_java", legacy=True),
    )
    config = config.replace(
        "otelcol.processor.k8sattributes.legacy_java",
        "otelcol.processor.transform.legacy_java",
    )
    config = replace_block(
        config,
        'otelcol.processor.k8sattributes "qa_services"',
        association_block("qa_services"),
    )
    config = config.replace(
        "otelcol.processor.k8sattributes.qa_services",
        "otelcol.processor.transform.qa_services",
    )
    file_targets = f"""local.file_match \"fixture_service_logs\" {{
  path_targets = [{{
    \"__path__\" = \"{log_path}\",
    \"__meta_kubernetes_namespace\" = \"qa-svc\",
    \"__meta_kubernetes_pod_label_app_kubernetes_io_name\" = \"{service_domain}-api\",
    \"__meta_kubernetes_pod_label_environment\" = \"qa\",
    \"__meta_kubernetes_pod_container_name\" = \"{service_domain}-api\",
    \"__meta_kubernetes_pod_container_port_name\" = \"http\",
    \"__meta_kubernetes_pod_uid\" = \"{SERVICE_INSTANCE_ID}\",
    \"__meta_kubernetes_pod_label_app_kubernetes_io_version\" = \"{SERVICE_VERSION}\",
  }}]
}}"""
    config = replace_block(
        config,
        'discovery.kubernetes "qa_service_pods"',
        file_targets,
    )
    config = config.replace('loki.source.kubernetes "logs"', 'loki.source.file "logs"')
    registration_name = service_domain.replace("-", "_")
    registration_marker = f'service_json_logs "{registration_name}"'
    block_range(config, registration_marker)
    config = config.replace(
        "discovery.kubernetes.qa_service_pods.targets",
        "local.file_match.fixture_service_logs.targets",
    )
    replacements = {
        "qa-tempo.qa-monitoring.svc.cluster.local:4317": "tempo:4317",
        "qa-zipkin-bridge.qa-monitoring.svc.cluster.local:4317": "zipkin-bridge:4317",
        "http://qa-loki.qa-monitoring.svc.cluster.local:3100": "http://loki:3100",
        "http://qa-prometheus-kube-prometh-prometheus.qa-monitoring.svc.cluster.local:9090": "http://prometheus:9090",
    }
    for old, new in replacements.items():
        config = config.replace(old, new)
    return config


def attributes(values: Mapping[str, str]) -> list[dict[str, Any]]:
    return [{"key": key, "value": {"stringValue": value}} for key, value in values.items()]


def resource_identity(domain: str) -> Mapping[str, str]:
    return {
        "service.namespace": "insurance-hub",
        "service.name": f"{domain}-service",
        "service.version": SERVICE_VERSION,
        "service.instance.id": SERVICE_INSTANCE_ID,
        "deployment.environment.name": "qa",
        "insurance_hub.service.implementation": "go",
    }


def synthetic_metric_payload(value: int, timestamp_ns: int) -> Mapping[str, Any]:
    identity = resource_identity("synthetic")
    dimensions = attributes(
        {
            "insurance_hub.synthetic.operation": "list",
            "insurance_hub.synthetic.transport": "http",
            "insurance_hub.synthetic.outcome": "success",
            "http.response.status_code": "200",
        }
    )
    return {
        "resourceMetrics": [
            {
                "resource": {"attributes": attributes(identity)},
                "scopeMetrics": [
                    {
                        "scope": {"name": "insurance-hub/synthetic"},
                        "metrics": [
                            {
                                "name": "insurance_hub.synthetic.requests",
                                "unit": "{request}",
                                "sum": {
                                    "aggregationTemporality": 2,
                                    "isMonotonic": True,
                                    "dataPoints": [
                                        {
                                            "attributes": dimensions,
                                            "startTimeUnixNano": str(timestamp_ns - 1_000_000_000),
                                            "timeUnixNano": str(timestamp_ns),
                                            "asInt": str(value),
                                        }
                                    ],
                                },
                            },
                            {
                                "name": "insurance_hub.synthetic.request.duration",
                                "unit": "s",
                                "histogram": {
                                    "aggregationTemporality": 2,
                                    "dataPoints": [
                                        {
                                            "attributes": dimensions,
                                            "startTimeUnixNano": str(timestamp_ns - 1_000_000_000),
                                            "timeUnixNano": str(timestamp_ns),
                                            "count": "1",
                                            "sum": 0.02,
                                            "explicitBounds": [0.005, 0.01, 0.025],
                                            "bucketCounts": ["0", "0", "1", "0"],
                                        }
                                    ],
                                },
                            },
                        ],
                    }
                ],
            }
        ]
    }


def synthetic_trace_payload(timestamp_ns: int) -> Mapping[str, Any]:
    return {
        "resourceSpans": [
            {
                "resource": {"attributes": attributes(resource_identity("synthetic"))},
                "scopeSpans": [
                    {
                        "scope": {"name": "insurance-hub/synthetic"},
                        "spans": [
                            {
                                "traceId": SYNTHETIC_TRACE_ID,
                                "spanId": "5151515151515151",
                                "name": "GET /synthetic",
                                "kind": 2,
                                "startTimeUnixNano": str(timestamp_ns),
                                "endTimeUnixNano": str(timestamp_ns + 2_000_000),
                                "attributes": attributes(
                                    {
                                        "insurance_hub.synthetic.operation": "list",
                                        "insurance_hub.synthetic.transport": "http",
                                        "insurance_hub.synthetic.outcome": "success",
                                        "http.request.method": "GET",
                                        "http.route": "/synthetic",
                                        "http.response.status_code": "200",
                                    }
                                ),
                                "status": {"code": 1},
                            }
                        ],
                    }
                ],
            }
        ]
    }


@dataclass
class DockerHarness:
    prefix: str
    root: Path
    network: str = field(init=False)
    containers: list[str] = field(default_factory=list)
    network_owned: bool = False

    def __post_init__(self) -> None:
        self.network = f"{self.prefix}-network"

    def command(
        self,
        arguments: Sequence[str],
        *,
        input_text: str | None = None,
        timeout: int = TIMEOUT,
    ) -> str:
        result = subprocess.run(
            list(arguments),
            input=input_text,
            text=True,
            capture_output=True,
            timeout=alloy_runtime.teardown_timeout(timeout),
            check=False,
        )
        if result.returncode != 0:
            diagnostic = result.stderr.strip() or result.stdout.strip()
            raise HarnessError(
                f"command failed ({result.returncode}): {arguments[0]}: {diagnostic}"
            )
        return result.stdout.strip()

    def probe(
        self,
        arguments: Sequence[str],
        ownership_file: Path,
        *,
        service_domain: str = "product",
        timeout: float = 660,
    ) -> None:
        """Let the probe unwind, then reclaim its separately owned resources."""
        environment = None
        if service_domain == "document":
            environment = dict(os.environ)
            environment.update(
                {
                    "DOCUMENT_DATABASE_URL": DOCUMENT_SENSITIVE_SENTINEL,
                    "MINIO_SECRET_KEY": DOCUMENT_SENSITIVE_SENTINEL,
                }
            )
        elif service_domain == "pricing":
            environment = dict(os.environ)
            environment.update(
                {
                    "PRICING_PROBE_FAILURE_TRACE_ID": PRICING_FAILURE_TRACE_ID,
                    "PRICING_PROBE_SENTINEL": PRICING_SENSITIVE_SENTINEL,
                }
            )
        child = subprocess.Popen(
            [*arguments, "--ownership-file", str(ownership_file)],
            text=True,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            start_new_session=True,
            env=environment,
        )
        try:
            stdout, stderr = child.communicate(timeout=timeout)
            if child.returncode != 0:
                raise HarnessError(
                    f"{service_domain} probe failed ({child.returncode}): "
                    f"{stderr.strip() or stdout.strip()}"
                )
        except BaseException as primary:
            recovery_errors: list[Exception] = []
            try:
                with alloy_runtime.teardown_activity(60):
                    try:
                        os.killpg(child.pid, signal.SIGTERM)
                    except OSError as error:
                        if not isinstance(error, ProcessLookupError):
                            recovery_errors.append(error)
                    try:
                        child.communicate(timeout=alloy_runtime.teardown_timeout(35))
                    except subprocess.TimeoutExpired:
                        try:
                            os.killpg(child.pid, signal.SIGKILL)
                        except OSError as error:
                            if not isinstance(error, ProcessLookupError):
                                recovery_errors.append(error)
                        try:
                            child.communicate(timeout=alloy_runtime.teardown_timeout(5))
                        except subprocess.TimeoutExpired as error:
                            recovery_errors.append(error)
                    # The service binary has its own session; the probe records its
                    # group before readiness, allowing recovery after forced death.
                    owned_process_group: int | None = None
                    owned_container: str | None = None
                    if ownership_file.exists():
                        try:
                            ownership_text = ownership_file.read_text(encoding="ascii").strip()
                            if ownership_text.startswith("{"):
                                ownership = json.loads(ownership_text)
                                process_group = ownership.get("process_group")
                                container_id = ownership.get("container_id")
                                if process_group is not None and not isinstance(process_group, int):
                                    raise ValueError("owned process group is invalid")
                                if not isinstance(container_id, str) or not CONTAINER_ID.fullmatch(
                                    container_id
                                ):
                                    raise ValueError("owned container identity is invalid")
                                owned_process_group = process_group
                                owned_container = container_id
                            else:
                                owned_process_group = int(ownership_text)
                            if owned_process_group is not None:
                                os.killpg(owned_process_group, signal.SIGKILL)
                        except (json.JSONDecodeError, OSError, TypeError, ValueError) as error:
                            if not isinstance(error, ProcessLookupError):
                                recovery_errors.append(error)
                    try:
                        if owned_container is not None and self.container_exists(owned_container):
                            self.command(["docker", "rm", "-f", "-v", owned_container], timeout=15)
                        elif service_domain != "pricing":
                            container = f"ih-{service_domain}-probe-{child.pid}"
                            if self.container_exists(container):
                                self.command(["docker", "rm", "-f", container], timeout=15)
                    except Exception as error:
                        recovery_errors.append(error)
            except Exception as cleanup_error:
                recovery_errors.append(cleanup_error)
            if recovery_errors:
                primary.add_note(f"probe recovery also failed: {recovery_errors}")
            raise

    def create(self) -> None:
        # Creation can time out after Docker has mutated state. Claim the unique
        # name first so the failure path still verifies and removes it.
        self.network_owned = True
        self.command(["docker", "network", "create", self.network])

    def pull(self, image: str) -> None:
        self.command(["docker", "pull", image], timeout=300)

    def start(
        self,
        role: str,
        image: str,
        arguments: Sequence[str],
        *,
        mounts: Iterable[tuple[Path, str, bool]] = (),
        ports: Iterable[int] = (),
        docker_arguments: Iterable[str] = (),
    ) -> str:
        name = f"{self.prefix}-{role}"
        command = ["docker", "run", "-d", "--name", name, "--network", self.network]
        command.extend(["--network-alias", role])
        command.extend(docker_arguments)
        for source, target, read_only in mounts:
            mount = f"type=bind,src={source},dst={target}"
            if read_only:
                mount += ",readonly"
            command.extend(["--mount", mount])
        for port in ports:
            command.extend(["-p", f"127.0.0.1::{port}"])
        command.append(image)
        command.extend(arguments)
        # docker run can time out after creating the named container. Retain the
        # name before execution so cleanup covers that uncertain partial setup.
        self.containers.append(name)
        self.command(command)
        return name

    def remove(self, name: str) -> None:
        self.command(
            ["docker", "rm", "-f", name],
            timeout=CLEANUP_TIMEOUT,
        )
        if self.container_exists(name):
            raise HarnessError(f"container remains after removal: {name}")
        if name in self.containers:
            self.containers.remove(name)

    def container_exists(self, name: str) -> bool:
        output = self.command(
            [
                "docker",
                "container",
                "ls",
                "--all",
                "--filter",
                f"name=^/{name}$",
                "--format",
                "{{.Names}}",
            ],
            timeout=CLEANUP_TIMEOUT,
        )
        return name in output.splitlines()

    def network_exists(self) -> bool:
        output = self.command(
            [
                "docker",
                "network",
                "ls",
                "--filter",
                f"name=^{self.network}$",
                "--format",
                "{{.Name}}",
            ],
            timeout=CLEANUP_TIMEOUT,
        )
        return self.network in output.splitlines()

    def host_port(self, name: str, port: int) -> int:
        output = self.command(["docker", "port", name, f"{port}/tcp"])
        return int(output.rsplit(":", 1)[1])

    def logs(self, name: str) -> str:
        return self.command(["docker", "logs", name], timeout=CLEANUP_TIMEOUT)

    def cleanup(self) -> None:
        errors = []
        owned_containers = self.containers[:]
        for container in reversed(owned_containers):
            try:
                exists = self.container_exists(container)
            except Exception as error:
                errors.append(f"could not inspect container {container}: {error}")
                exists = True
            if not exists:
                self.containers.remove(container)
                continue
            try:
                self.remove(container)
            except Exception as error:
                errors.append(f"could not remove container {container}: {error}")

        for container in owned_containers:
            try:
                remains = self.container_exists(container)
            except Exception as error:
                errors.append(f"could not verify container {container}: {error}")
                continue
            if remains:
                errors.append(f"container remains after cleanup: {container}")
            elif container in self.containers:
                self.containers.remove(container)

        if self.network_owned:
            try:
                network_exists = self.network_exists()
            except Exception as error:
                errors.append(f"could not inspect network {self.network}: {error}")
                network_exists = True
            if network_exists:
                try:
                    self.command(
                        ["docker", "network", "rm", self.network],
                        timeout=CLEANUP_TIMEOUT,
                    )
                except Exception as error:
                    errors.append(f"could not remove network {self.network}: {error}")
            try:
                network_remains = self.network_exists()
            except Exception as error:
                errors.append(f"could not verify network {self.network}: {error}")
            else:
                if network_remains:
                    errors.append(f"network remains after cleanup: {self.network}")
                else:
                    self.network_owned = False

        if errors:
            raise HarnessError("cleanup failed: " + "; ".join(errors))


def write_configs(root: Path, alloy_source: str, service_domain: str) -> None:
    (root / "service.log").touch()
    (root / "prometheus.yml").write_text(
        """global:
  scrape_interval: 1s
scrape_configs:
  - job_name: prometheus
    static_configs:
      - targets: [\"localhost:9090\"]
  - job_name: alloy
    static_configs:
      - targets: [\"alloy:12345\"]
""",
        encoding="utf-8",
    )
    (root / "loki.yml").write_text(
        """auth_enabled: false
server:
  http_listen_port: 3100
common:
  path_prefix: /tmp/loki
  replication_factor: 1
  ring:
    kvstore:
      store: inmemory
schema_config:
  configs:
    - from: 2024-01-01
      store: tsdb
      object_store: filesystem
      schema: v13
      index:
        prefix: index_
        period: 24h
storage_config:
  filesystem:
    directory: /tmp/loki/chunks
limits_config:
  allow_structured_metadata: true
""",
        encoding="utf-8",
    )
    (root / "tempo.yml").write_text(
        """server:
  http_listen_port: 3200
distributor:
  receivers:
    otlp:
      protocols:
        grpc:
          endpoint: 0.0.0.0:4317
storage:
  trace:
    backend: local
    wal:
      path: /tmp/tempo/wal
    local:
      path: /tmp/tempo/blocks
""",
        encoding="utf-8",
    )
    (root / "bridge.yml").write_text(
        """receivers:
  otlp:
    protocols:
      grpc:
        endpoint: 0.0.0.0:4317
exporters:
  zipkin:
    endpoint: http://zipkin:9411/api/v2/spans
service:
  pipelines:
    traces:
      receivers: [otlp]
      exporters: [zipkin]
""",
        encoding="utf-8",
    )
    (root / "alloy.config").write_text(
        build_alloy_config(alloy_source, service_domain, "/fixture/service.log"),
        encoding="utf-8",
    )


def request(
    url: str,
    *,
    data: bytes | None = None,
    content_type: str | None = None,
    timeout: float = 5,
) -> tuple[int, bytes]:
    headers = {"Content-Type": content_type} if content_type else {}
    value = urllib.request.Request(url, data=data, headers=headers)
    try:
        with urllib.request.urlopen(value, timeout=timeout) as response:
            return response.status, response.read()
    except urllib.error.HTTPError as error:
        return error.code, error.read()


def wait_http(url: str, timeout: float = TIMEOUT) -> None:
    deadline = time.monotonic() + timeout
    last = "not attempted"
    while time.monotonic() < deadline:
        try:
            status, _ = request(url)
            if status == 200:
                return
            last = f"HTTP {status}"
        except OSError as error:
            last = str(error)
        time.sleep(0.5)
    raise HarnessError(f"timed out waiting for {url}: {last}")


def wait_json(url: str, predicate: Any, description: str, timeout: float = TIMEOUT) -> Any:
    deadline = time.monotonic() + timeout
    last: Any = None
    while time.monotonic() < deadline:
        try:
            status, body = request(url)
            if status == 200:
                last = json.loads(body)
                if predicate(last):
                    return last
        except OSError, ValueError:
            pass
        time.sleep(1)
    raise HarnessError(f"timed out waiting for {description}; last response={last!r}")


def read_alloy_metrics(port: int) -> str:
    status, body = request(f"http://127.0.0.1:{port}/metrics")
    if status != 200:
        raise HarnessError(f"Alloy metrics returned HTTP {status}")
    return body.decode("utf-8", errors="strict")


def wait_remote_write_value(
    port: int,
    metric_name: str,
    predicate: Callable[[float], bool],
    description: str,
    timeout: float = 30,
) -> float:
    deadline = time.monotonic() + timeout
    last: Any = "not observed"
    while time.monotonic() < deadline:
        try:
            last = remote_write_sample_value(
                read_alloy_metrics(port),
                metric_name,
                DISPOSABLE_REMOTE_WRITE_ENDPOINT,
            )
            if predicate(last):
                return last
        except (HarnessError, UnicodeDecodeError) as error:
            last = str(error)
        time.sleep(0.25)
    raise HarnessError(f"timed out waiting for {description}; last observation={last!r}")


def post_otlp(port: int, signal: str, payload: Mapping[str, Any]) -> None:
    status, body = request(
        f"http://127.0.0.1:{port}/v1/{signal}",
        data=json.dumps(payload).encode("utf-8"),
        content_type="application/json",
    )
    if status != 200:
        raise HarnessError(f"OTLP {signal} returned HTTP {status}: {body[:200]!r}")


def post_zipkin(port: int) -> None:
    now_micros = time.time_ns() // 1_000
    payload = [
        {
            "traceId": JAVA_TRACE_ID,
            "id": "4242424242424242",
            "name": "get /products",
            "kind": "SERVER",
            "timestamp": now_micros,
            "duration": 2_000,
            "localEndpoint": {"serviceName": "product-service"},
            "tags": {
                "http.method": "GET",
                "http.path": "/products",
                "http.status_code": "200",
            },
        }
    ]
    status, body = request(
        f"http://127.0.0.1:{port}/api/v2/spans",
        data=json.dumps(payload).encode("utf-8"),
        content_type="application/json",
    )
    if status != 202:
        raise HarnessError(f"Zipkin ingestion returned HTTP {status}: {body[:200]!r}")


def prom_query(port: int, expression: str) -> Mapping[str, Any]:
    encoded = urllib.parse.urlencode({"query": expression})
    status, body = request(f"http://127.0.0.1:{port}/api/v1/query?{encoded}")
    if status != 200:
        raise HarnessError(f"Prometheus query returned HTTP {status}")
    return json.loads(body)


def query_results(response: Mapping[str, Any]) -> list[Mapping[str, Any]]:
    return list(response.get("data", {}).get("result", []))


def assert_metric_labels(result: Mapping[str, Any], service_name: str) -> None:
    labels = result.get("metric", {})
    expected = dict(METRIC_IDENTITY, service_name=service_name)
    expected.update(
        {
            "job": f"insurance-hub/{service_name}",
            "instance": SERVICE_INSTANCE_ID,
        }
    )
    for key, value in expected.items():
        if labels.get(key) != value:
            raise HarnessError(f"metric label {key}={labels.get(key)!r}, expected {value!r}")


def metric_series(
    prometheus_port: int,
    metric_name: str,
    service_name: str,
    expected_dimensions: Sequence[Mapping[str, str]],
) -> list[Mapping[str, Any]]:
    expression = f'{metric_name}{{service_name="{service_name}"}}'
    response = wait_json(
        f"http://127.0.0.1:{prometheus_port}/api/v1/query?"
        + urllib.parse.urlencode({"query": expression}),
        lambda value: len(query_results(value)) >= len(expected_dimensions),
        f"{len(expected_dimensions)} unique {metric_name} series",
    )
    results = query_results(response)
    if len(results) != len(expected_dimensions):
        raise HarnessError(
            f"{metric_name} has {len(results)} series, expected {len(expected_dimensions)}"
        )
    identity_keys = set(METRIC_IDENTITY) | {
        "service_name",
        "job",
        "instance",
        "__name__",
    }
    actual_dimensions = []
    for result in results:
        assert_metric_labels(result, service_name)
        labels = result.get("metric", {})
        actual_dimensions.append(
            {key: value for key, value in labels.items() if key not in identity_keys}
        )
        value = float(result.get("value", [0, "nan"])[1])
        if not math.isfinite(value):
            raise HarnessError(f"{metric_name} has a non-finite sample: {result}")
    normalized_actual = sorted(tuple(sorted(value.items())) for value in actual_dimensions)
    normalized_expected = sorted(tuple(sorted(value.items())) for value in expected_dimensions)
    if normalized_actual != normalized_expected:
        raise HarnessError(
            f"{metric_name} dimensions are {actual_dimensions}, "
            f"expected {list(expected_dimensions)}"
        )
    return results


def validate_histogram(
    prometheus_port: int,
    metric_name: str,
    service_name: str,
    dimensions: Mapping[str, str],
    bounds: Sequence[str],
) -> None:
    bucket_dimensions = [dict(dimensions, le=bound) for bound in bounds]
    metric_series(
        prometheus_port,
        f"{metric_name}_bucket",
        service_name,
        bucket_dimensions,
    )
    count = metric_series(
        prometheus_port,
        f"{metric_name}_count",
        service_name,
        [dimensions],
    )
    metric_series(
        prometheus_port,
        f"{metric_name}_sum",
        service_name,
        [dimensions],
    )
    if float(count[0]["value"][1]) < 1:
        raise HarnessError(f"{metric_name} has no real observations")


def validate_database_pool_and_runtime_metrics(
    service_domain: str,
    prometheus_port: int,
) -> None:
    service_name = f"{service_domain}-service"
    metric_domain = service_domain.replace("-", "_")
    operation_label = f"insurance_hub_{metric_domain}_operation"
    database_stage_label = f"insurance_hub_{metric_domain}_database_stage"
    database_outcome_label = f"insurance_hub_{metric_domain}_database_outcome"

    operations = metric_series(
        prometheus_port,
        f"insurance_hub_{metric_domain}_database_operations_total",
        service_name,
        [
            {
                operation_label: "list",
                database_stage_label: stage,
                database_outcome_label: "success",
            }
            for stage in ("acquire", "query", "decode")
        ],
    )
    if any(float(result["value"][1]) != 1 for result in operations):
        raise HarnessError(f"{service_domain} database stage counters are not exactly one each")

    validate_histogram(
        prometheus_port,
        "db_client_operation_duration_seconds",
        service_name,
        {
            operation_label: "list",
            "db_system_name": "postgresql",
            "db_namespace": service_domain,
            "db_collection_name": f"public.{service_domain}",
            "db_operation_name": "SELECT",
        },
        DATABASE_HISTOGRAM_BOUNDS,
    )
    validate_histogram(
        prometheus_port,
        "db_client_connection_wait_time_seconds",
        service_name,
        {"db_client_connection_pool_name": f"{service_domain}-reader"},
        DATABASE_HISTOGRAM_BOUNDS,
    )

    pool_states = metric_series(
        prometheus_port,
        "db_client_connection_count",
        service_name,
        [
            {
                "db_client_connection_pool_name": f"{service_domain}-reader",
                "db_client_connection_state": state,
            }
            for state in ("idle", "used")
        ],
    )
    state_values = {
        result["metric"]["db_client_connection_state"]: float(result["value"][1])
        for result in pool_states
    }
    if state_values != {"idle": 1, "used": 0}:
        raise HarnessError(
            f"{service_domain} pool states are {state_values}, expected one idle and zero used"
        )
    pool_max = metric_series(
        prometheus_port,
        "db_client_connection_max",
        service_name,
        [{"db_client_connection_pool_name": f"{service_domain}-reader"}],
    )
    if float(pool_max[0]["value"][1]) != 4:
        raise HarnessError(f"{service_domain} pool maximum is not the configured value 4")

    validate_runtime_metrics(service_domain, prometheus_port)


def validate_runtime_metrics(service_domain: str, prometheus_port: int) -> None:
    service_name = f"{service_domain}-service"
    memory_limit_mib = 96 if service_domain == "chat" else 256
    runtime_metrics = {
        "go_memory_used_bytes": [
            {"go_memory_type": "stack"},
            {"go_memory_type": "other"},
        ],
        "go_memory_limit_bytes": [{}],
        "go_memory_allocated_bytes_total": [{}],
        "go_memory_allocations_total": [{}],
        "go_memory_gc_goal_bytes": [{}],
        "go_memory_gc_cycles_total": [{}],
        "go_goroutine_count": [{}],
        "go_processor_limit": [{}],
    }
    for metric_name, dimensions in runtime_metrics.items():
        results = metric_series(prometheus_port, metric_name, service_name, dimensions)
        values = [float(result["value"][1]) for result in results]
        if any(value < 0 for value in values):
            raise HarnessError(f"{metric_name} contains a negative runtime value")
        if metric_name == "go_memory_limit_bytes" and values != [memory_limit_mib * 1024 * 1024]:
            raise HarnessError(
                f"{metric_name} is {values}, expected the probe's "
                f"{memory_limit_mib}MiB limit in bytes"
            )


def validate_histogram_inventory(
    prometheus_port: int,
    metric_name: str,
    service_name: str,
    dimensions: Sequence[Mapping[str, str]],
) -> None:
    bucket_name = f"{metric_name}_bucket"
    response = wait_json(
        f"http://127.0.0.1:{prometheus_port}/api/v1/query?"
        + urllib.parse.urlencode({"query": f'{bucket_name}{{service_name="{service_name}"}}'}),
        lambda value: len(query_results(value)) >= len(dimensions),
        f"{metric_name} bucket series",
    )
    identity_keys = set(METRIC_IDENTITY) | {
        "service_name",
        "job",
        "instance",
        "__name__",
        "le",
    }
    actual = {
        tuple(
            sorted(
                (key, value)
                for key, value in result.get("metric", {}).items()
                if key not in identity_keys
            )
        )
        for result in query_results(response)
    }
    expected = {tuple(sorted(value.items())) for value in dimensions}
    if actual != expected:
        raise HarnessError(f"{metric_name} bucket dimensions are {actual}, expected {expected}")
    infinite = {
        tuple(
            sorted(
                (key, value)
                for key, value in result.get("metric", {}).items()
                if key not in identity_keys
            )
        )
        for result in query_results(response)
        if result.get("metric", {}).get("le") == "+Inf"
    }
    if infinite != expected:
        raise HarnessError(f"{metric_name} is missing +Inf buckets")
    metric_series(prometheus_port, f"{metric_name}_count", service_name, dimensions)
    metric_series(prometheus_port, f"{metric_name}_sum", service_name, dimensions)


def validate_policy_search_metrics(prometheus_port: int) -> None:
    service_name = "policy-search-service"
    prefix = "insurance_hub_policy_search_"
    dependency_dimensions = [
        {
            f"{prefix}dependency": "elasticsearch",
            f"{prefix}operation": operation,
            f"{prefix}outcome": "success",
        }
        for operation in ("search", "replace")
    ]
    dependencies = metric_series(
        prometheus_port,
        f"{prefix}dependencies_total",
        service_name,
        dependency_dimensions,
    )
    dependency_values = {
        result["metric"][f"{prefix}operation"]: float(result["value"][1]) for result in dependencies
    }
    if dependency_values != {"search": 1, "replace": 2}:
        raise HarnessError(f"Policy Search dependency counts are {dependency_values}")
    validate_histogram_inventory(
        prometheus_port,
        f"{prefix}dependency_duration_seconds",
        service_name,
        dependency_dimensions,
    )

    event_dimensions = [
        {
            f"{prefix}event_type": event_type,
            f"{prefix}outcome": "success",
        }
        for event_type in ("registered", "terminated")
    ]
    events = metric_series(
        prometheus_port,
        f"{prefix}events_total",
        service_name,
        event_dimensions,
    )
    if any(float(result["value"][1]) != 1 for result in events):
        raise HarnessError("Policy Search event counters are not exactly one each")
    validate_histogram_inventory(
        prometheus_port,
        f"{prefix}event_duration_seconds",
        service_name,
        event_dimensions,
    )
    worker_dimensions = [
        {f"{prefix}event_type": event_type} for event_type in ("registered", "terminated")
    ]
    enabled = metric_series(
        prometheus_port,
        f"{prefix}event_worker_enabled",
        service_name,
        worker_dimensions,
    )
    ages = metric_series(
        prometheus_port,
        f"{prefix}event_worker_in_flight_age_seconds",
        service_name,
        worker_dimensions,
    )
    if any(float(result["value"][1]) != 1 for result in enabled):
        raise HarnessError("Policy Search event worker enabled gauges are not one")
    if any(float(result["value"][1]) != 0 for result in ages):
        raise HarnessError("Policy Search event worker age gauges did not return to zero")
    validate_runtime_metrics("policy-search", prometheus_port)


def validate_policy_metrics(prometheus_port: int) -> None:
    service_name = "policy-service"
    prefix = "insurance_hub_policy_"
    dependency_dimensions = [
        {
            f"{prefix}dependency": dependency,
            f"{prefix}operation": operation,
            f"{prefix}outcome": "success",
        }
        for dependency, operation in (
            ("postgresql", "read_offer"),
            ("product", "get_product"),
            ("pricing", "calculate_price"),
            ("postgresql", "create_offer"),
        )
    ]
    dependencies = metric_series(
        prometheus_port,
        f"{prefix}dependencies_total",
        service_name,
        dependency_dimensions,
    )
    if any(float(result["value"][1]) != 1 for result in dependencies):
        raise HarnessError("Policy dependency counters are not exactly one each")
    validate_histogram_inventory(
        prometheus_port,
        f"{prefix}dependency_duration_seconds",
        service_name,
        dependency_dimensions,
    )

    # The error series is a zero baseline so the first failed publication is detectable.
    event_dimensions = [
        {f"{prefix}event_type": event_type, f"{prefix}outcome": outcome}
        for event_type in ("registered", "terminated")
        for outcome in ("success", "error")
    ]
    events = metric_series(prometheus_port, f"{prefix}events_total", service_name, event_dimensions)
    event_values = {
        (result["metric"][f"{prefix}event_type"], result["metric"][f"{prefix}outcome"]): float(
            result["value"][1]
        )
        for result in events
    }
    expected_events = {
        (event_type, outcome): 1 if outcome == "success" else 0
        for event_type in ("registered", "terminated")
        for outcome in ("success", "error")
    }
    if event_values != expected_events:
        raise HarnessError(f"Policy event counts are {event_values}")
    validate_histogram_inventory(
        prometheus_port,
        f"{prefix}event_duration_seconds",
        service_name,
        event_dimensions[::2],
    )

    readiness = metric_series(
        prometheus_port,
        f"{prefix}dependency_ready",
        service_name,
        [{f"{prefix}dependency": dependency} for dependency in ("gateway", "postgresql", "kafka")],
    )
    if any(float(result["value"][1]) != 1 for result in readiness):
        raise HarnessError("Policy dependency readiness gauges are not one")
    validate_runtime_metrics("policy", prometheus_port)


def validate_payment_metrics(prometheus_port: int) -> None:
    service_name = "payment-service"
    prefix = "insurance_hub_payment_"
    dependency_dimensions = [
        {
            f"{prefix}dependency": dependency,
            f"{prefix}operation": operation,
            f"{prefix}outcome": "success",
        }
        for dependency, operation in (
            ("postgresql", "list_accounts"),
            ("object_store", "read_statement"),
        )
    ]
    dependencies = metric_series(
        prometheus_port,
        f"{prefix}dependencies_total",
        service_name,
        dependency_dimensions,
    )
    if any(float(result["value"][1]) != 1 for result in dependencies):
        raise HarnessError("Payment dependency counters are not exactly one each")
    validate_histogram_inventory(
        prometheus_port,
        f"{prefix}dependency_duration_seconds",
        service_name,
        dependency_dimensions,
    )
    event_dimensions = [
        {
            f"{prefix}event_type": "registered",
            f"{prefix}outcome": "success",
        }
    ]
    events = metric_series(
        prometheus_port,
        f"{prefix}events_total",
        service_name,
        event_dimensions,
    )
    if float(events[0]["value"][1]) != 1:
        raise HarnessError("Payment registration event counter is not exactly one")
    validate_histogram_inventory(
        prometheus_port,
        f"{prefix}event_duration_seconds",
        service_name,
        event_dimensions,
    )
    event_enabled = metric_series(
        prometheus_port,
        f"{prefix}event_worker_enabled",
        service_name,
        [{f"{prefix}event_type": "registered"}],
    )
    event_age = metric_series(
        prometheus_port,
        f"{prefix}event_worker_in_flight_age_seconds",
        service_name,
        [{f"{prefix}event_type": "registered"}],
    )
    if float(event_enabled[0]["value"][1]) != 1 or float(event_age[0]["value"][1]) != 0:
        raise HarnessError("Payment registration worker is not enabled and idle after completion")

    statement_dimensions = [
        {f"{prefix}statement_outcome": outcome} for outcome in ("review", "posted_awaiting_archive")
    ]
    imports = metric_series(
        prometheus_port,
        f"{prefix}statement_imports_total",
        service_name,
        statement_dimensions,
    )
    if any(float(result["value"][1]) != 1 for result in imports):
        raise HarnessError("Payment statement outcome counters are not exactly one each")
    validate_histogram_inventory(
        prometheus_port,
        f"{prefix}statement_import_duration_seconds",
        service_name,
        statement_dimensions,
    )
    statement_enabled = metric_series(
        prometheus_port,
        f"{prefix}statement_worker_enabled",
        service_name,
        [{}],
    )
    statement_age = metric_series(
        prometheus_port,
        f"{prefix}statement_worker_in_flight_age_seconds",
        service_name,
        [{}],
    )
    if float(statement_enabled[0]["value"][1]) != 1 or float(statement_age[0]["value"][1]) != 0:
        raise HarnessError("Payment statement worker is not enabled and idle after completion")

    readiness = metric_series(
        prometheus_port,
        f"{prefix}dependency_ready",
        service_name,
        [
            {f"{prefix}dependency": dependency}
            for dependency in (
                "gateway",
                "postgresql",
                "object_store",
                "registration",
                "statement",
            )
        ],
    )
    if any(float(result["value"][1]) != 1 for result in readiness):
        raise HarnessError("Payment dependency readiness gauges are not one")
    validate_runtime_metrics("payment", prometheus_port)


def validate_dashboard_metrics(prometheus_port: int) -> None:
    service_name = "dashboard-service"
    prefix = "insurance_hub_dashboard_"
    dependency_dimensions = [
        {
            f"{prefix}dependency": "elasticsearch",
            f"{prefix}operation": "sales_trends",
            f"{prefix}outcome": "success",
        }
    ]
    dependencies = metric_series(
        prometheus_port,
        f"{prefix}dependencies_total",
        service_name,
        dependency_dimensions,
    )
    if float(dependencies[0]["value"][1]) != 1:
        raise HarnessError("Dashboard Elasticsearch sales-trends counter is not exactly one")
    validate_histogram_inventory(
        prometheus_port,
        f"{prefix}dependency_duration_seconds",
        service_name,
        dependency_dimensions,
    )
    validate_runtime_metrics("dashboard", prometheus_port)


PRICING_QUERY_DIMENSIONS = {
    "insurance_hub_pricing_operation": "calculate_price",
    "db_system_name": "postgresql",
    "db_namespace": "pricing",
    "db_collection_name": "public.tariff",
    "db_operation_name": "SELECT",
}
PRICING_STAGE_SPANS = {"acquire": "pricing.db.acquire", "query": "SELECT tariff"}


def pricing_database_operations(prometheus_port: int) -> dict[tuple[str, str], float]:
    expression = 'insurance_hub_pricing_database_operations_total{service_name="pricing-service"}'
    response = wait_json(
        f"http://127.0.0.1:{prometheus_port}/api/v1/query?"
        + urllib.parse.urlencode({"query": expression}),
        lambda value: len(query_results(value)) >= 4,
        "pricing database stage counters",
    )
    allowed = set(METRIC_IDENTITY) | {
        "service_name",
        "job",
        "instance",
        "__name__",
        "insurance_hub_pricing_operation",
        "insurance_hub_pricing_database_stage",
        "insurance_hub_pricing_database_outcome",
    }
    operations: dict[tuple[str, str], float] = {}
    for result in query_results(response):
        assert_metric_labels(result, "pricing-service")
        labels = result["metric"]
        if set(labels) != allowed or labels["insurance_hub_pricing_operation"] != "calculate_price":
            raise HarnessError(f"unexpected pricing database operation labels: {labels}")
        key = (
            labels["insurance_hub_pricing_database_stage"],
            labels["insurance_hub_pricing_database_outcome"],
        )
        operations[key] = float(result["value"][1])
    return operations


def pricing_failed_stage(operations: Mapping[tuple[str, str], float]) -> str:
    """Return the single reader stage that observed the stopped database."""
    failures = {key: value for key, value in operations.items() if key[1] != "success"}
    if len(failures) != 1:
        raise HarnessError(f"pricing database failures are {failures}, expected one outage")
    (stage, outcome), value = next(iter(failures.items()))
    if stage not in PRICING_STAGE_SPANS or outcome != "storage_unavailable" or value != 1:
        raise HarnessError(
            f"pricing outage recorded {stage}/{outcome}={value:g}, "
            "expected one storage_unavailable acquire or query"
        )
    return stage


def validate_pricing_metrics(prometheus_port: int) -> None:
    service_name = "pricing-service"
    operations = pricing_database_operations(prometheus_port)
    failed_stage = pricing_failed_stage(operations)
    successes = {
        stage: value for (stage, outcome), value in operations.items() if outcome == "success"
    }
    # Two healthy quotes complete every stage; a query-stage outage also acquired once.
    expected = {"acquire": 2 + (failed_stage == "query"), "query": 2, "decode": 2}
    if successes != expected:
        raise HarnessError(
            f"pricing successful database stages are {successes}, expected {expected}"
        )
    if failed_stage == "query":
        validate_histogram_inventory(
            prometheus_port,
            "db_client_operation_duration_seconds",
            service_name,
            [
                PRICING_QUERY_DIMENSIONS,
                dict(PRICING_QUERY_DIMENSIONS, error_type="storage_unavailable"),
            ],
        )
    else:
        validate_histogram(
            prometheus_port,
            "db_client_operation_duration_seconds",
            service_name,
            PRICING_QUERY_DIMENSIONS,
            DATABASE_HISTOGRAM_BOUNDS,
        )
    validate_histogram(
        prometheus_port,
        "db_client_connection_wait_time_seconds",
        service_name,
        {"db_client_connection_pool_name": "pricing-reader"},
        DATABASE_HISTOGRAM_BOUNDS,
    )
    # A stopped database refuses connections; it must not be reported as an acquire timeout.
    timeouts = query_results(
        prom_query(
            prometheus_port,
            'db_client_connection_timeouts_total{service_name="pricing-service"}',
        )
    )
    if any(float(result["value"][1]) != 0 for result in timeouts):
        raise HarnessError(f"pricing refused connections were counted as timeouts: {timeouts}")
    pool_states = metric_series(
        prometheus_port,
        "db_client_connection_count",
        service_name,
        [
            {
                "db_client_connection_pool_name": "pricing-reader",
                "db_client_connection_state": state,
            }
            for state in ("idle", "used")
        ],
    )
    state_values = {
        result["metric"]["db_client_connection_state"]: float(result["value"][1])
        for result in pool_states
    }
    if state_values["used"] != 0 or state_values["idle"] < 1:
        raise HarnessError(f"pricing pool states are {state_values}, expected idle and none used")
    pool_max = metric_series(
        prometheus_port,
        "db_client_connection_max",
        service_name,
        [{"db_client_connection_pool_name": "pricing-reader"}],
    )
    if float(pool_max[0]["value"][1]) != 4:
        raise HarnessError("pricing pool maximum is not the configured value 4")
    validate_runtime_metrics("pricing", prometheus_port)


def trace_spans(trace: Mapping[str, Any]) -> list[Mapping[str, Any]]:
    return [
        span
        for batch in trace.get("batches", [])
        for scope in batch.get("scopeSpans", batch.get("instrumentationLibrarySpans", []))
        for span in scope.get("spans", [])
    ]


def span_attribute(span: Mapping[str, Any], key: str) -> Any:
    for attribute in span.get("attributes", []):
        if attribute.get("key") == key:
            return next(iter(attribute.get("value", {}).values()), None)
    return None


def validate_policy_trace(tempo_port: int) -> None:
    """Prove the matched offer span keeps its route template through span filtering."""
    wait_json(
        f"http://127.0.0.1:{tempo_port}/api/traces/{SERVICE_TRACE_ID}",
        lambda value: any(
            span.get("name") == "POST /offers" and span_attribute(span, "http.route") == "/offers"
            for span in trace_spans(value)
        ),
        "Policy offer span with its http.route in Tempo",
    )


def validate_payment_trace(tempo_port: int) -> None:
    """Prove the private read and worker outcomes survive trace filtering."""
    trace = wait_json(
        f"http://127.0.0.1:{tempo_port}/api/traces/{SERVICE_TRACE_ID}",
        lambda value: len(trace_spans(value)) >= 6,
        "connected Payment HTTP, gRPC, and worker spans in Tempo",
    )
    spans = trace_spans(trace)
    http_spans = [span for span in spans if span.get("name") == "GET /payment/accounts"]
    if len(http_spans) != 1:
        raise HarnessError(f"Payment HTTP span count is {len(http_spans)}, expected one")
    http_span = http_spans[0]
    if (
        span_attribute(http_span, "http.route") != "/payment/accounts"
        or span_attribute(http_span, "insurance_hub.payment.operation") != "list_accounts"
        or span_attribute(http_span, "insurance_hub.payment.transport") != "http"
        or span_attribute(http_span, "insurance_hub.payment.outcome") != "success"
    ):
        raise HarnessError("Payment HTTP completion attributes did not survive trace filtering")

    rpc_spans = [
        span for span in spans if span.get("name") == "payment.v1.PaymentService/ListAccounts"
    ]
    if len(rpc_spans) != 2:
        raise HarnessError(f"Payment gRPC span count is {len(rpc_spans)}, expected two")
    client_spans = [
        span for span in rpc_spans if span.get("parentSpanId") == http_span.get("spanId")
    ]
    if len(client_spans) != 1:
        raise HarnessError("Payment gRPC client span is not connected to the HTTP span")
    server_spans = [
        span for span in rpc_spans if span.get("parentSpanId") == client_spans[0].get("spanId")
    ]
    if len(server_spans) != 1:
        raise HarnessError("Payment gRPC server span is not connected to the client span")
    if (
        span_attribute(server_spans[0], "insurance_hub.payment.operation") != "list_accounts"
        or span_attribute(server_spans[0], "insurance_hub.payment.transport") != "grpc"
        or span_attribute(server_spans[0], "insurance_hub.payment.outcome") != "success"
    ):
        raise HarnessError("Payment gRPC completion attributes did not survive trace filtering")

    event_spans = [span for span in spans if span.get("name") == "Kafka policy registration"]
    statement_spans = [span for span in spans if span.get("name") == "bank statement import"]
    if (
        len(event_spans) != 1
        or span_attribute(event_spans[0], "insurance_hub.payment.outcome") != "success"
    ):
        raise HarnessError("Payment registration outcome did not survive trace filtering")
    statement_outcomes = {
        span_attribute(span, "insurance_hub.payment.statement.outcome") for span in statement_spans
    }
    if statement_outcomes != {"review", "posted_awaiting_archive"}:
        raise HarnessError(
            f"Payment statement span outcomes are {statement_outcomes}, expected bounded outcomes"
        )

    found_payment_resource = False
    for batch in trace.get("batches", []):
        resource = {
            entry["key"]: next(iter(entry.get("value", {}).values()), None)
            for entry in batch.get("resource", {}).get("attributes", [])
        }
        if resource.get("service.name") != "payment-service":
            continue
        found_payment_resource = True
        if (
            resource.get("service.instance.id") != SERVICE_INSTANCE_ID
            or resource.get("k8s.pod.uid") != SERVICE_INSTANCE_ID
        ):
            raise HarnessError("Payment trace resource does not match the associated Pod identity")
    if not found_payment_resource:
        raise HarnessError("Payment trace resource identity is missing")


def validate_pricing_diagnosis(
    prometheus_port: int,
    loki_port: int,
    tempo_port: int,
    start: int,
    end: int,
) -> None:
    """Prove the healthy tariff read, the outage stage and sentinel exclusion in every backend."""
    wait_json(
        f"http://127.0.0.1:{tempo_port}/api/traces/{SERVICE_TRACE_ID}",
        lambda value: (
            set(PRICING_STAGE_SPANS.values()) <= {span.get("name") for span in trace_spans(value)}
        ),
        "healthy pricing trace through the tariff read",
    )
    failed_stage = pricing_failed_stage(pricing_database_operations(prometheus_port))
    failure_trace = wait_json(
        f"http://127.0.0.1:{tempo_port}/api/traces/{PRICING_FAILURE_TRACE_ID}",
        lambda value: any(
            span.get("name") == PRICING_STAGE_SPANS[failed_stage] for span in trace_spans(value)
        ),
        f"pricing outage trace with its failed {failed_stage} span",
    )
    failed_spans = [
        span
        for span in trace_spans(failure_trace)
        if span.get("name") == PRICING_STAGE_SPANS[failed_stage]
    ]
    if (
        len(failed_spans) != 1
        or failed_spans[0].get("status", {}).get("code") not in ("STATUS_CODE_ERROR", 2)
        or span_attribute(failed_spans[0], "insurance_hub.pricing.database.stage") != failed_stage
        or span_attribute(failed_spans[0], "error.type") != "storage_unavailable"
    ):
        raise HarnessError(f"pricing outage span does not identify the {failed_stage} stage")
    if PRICING_SENSITIVE_SENTINEL in json.dumps(failure_trace):
        raise HarnessError("pricing outage trace exposed the synthetic sensitive sentinel")

    def loki_lines(query: str) -> str:
        return f"http://127.0.0.1:{loki_port}/loki/api/v1/query_range?" + urllib.parse.urlencode(
            {"query": query, "start": start, "end": end, "limit": 20}
        )

    logs = wait_json(
        loki_lines(
            f'{{service_name="pricing-service"}} |= "{PRICING_FAILURE_TRACE_ID}" '
            '|= "request completed"'
        ),
        lambda value: sum(len(stream.get("values", [])) for stream in query_results(value)) == 2,
        "2 correlated pricing outage completion logs",
    )
    records = [json.loads(entry[1]) for stream in query_results(logs) for entry in stream["values"]]
    observed = {
        (
            record.get("level"),
            record.get("transport"),
            record.get("outcome"),
            record.get("http_status_code", record.get("rpc_status_code")),
        )
        for record in records
    }
    expected = {
        ("ERROR", "http", "internal_error", 503),
        ("ERROR", "grpc", "internal_error", "UNAVAILABLE"),
    }
    if observed != expected:
        raise HarnessError(f"pricing outage completions are {observed}, expected {expected}")
    status, body = request(
        loki_lines(f'{{service_name="pricing-service"}} |= "{PRICING_SENSITIVE_SENTINEL}"')
    )
    if status != 200 or query_results(json.loads(body)):
        raise HarnessError("pricing Loki records exposed the synthetic sensitive sentinel")
    status, body = request(
        f"http://127.0.0.1:{prometheus_port}/api/v1/series?"
        + urllib.parse.urlencode({"match[]": '{service_name="pricing-service"}'})
    )
    if status != 200 or PRICING_SENSITIVE_SENTINEL.encode() in body:
        raise HarnessError("pricing Prometheus labels exposed the synthetic sensitive sentinel")
    print(f"pricing outage evidence: failed reader stage {failed_stage}, recovery succeeded")


def validate_document_metrics(prometheus_port: int) -> None:
    service_name = "document-service"
    prefix = "insurance_hub_document_"
    dependency_dimensions = [
        {
            f"{prefix}dependency": dependency,
            f"{prefix}operation": operation,
            f"{prefix}stage": stage,
            f"{prefix}outcome": outcome,
        }
        for dependency, operation, stage, outcome in (
            ("jsreport", "generate_document", "render", "success"),
            ("jsreport", "generate_document", "render", "error"),
            ("object_store", "generate_document", "upload", "success"),
            ("object_store", "generate_document", "upload", "error"),
            ("postgresql", "generate_document", "metadata", "success"),
            ("postgresql", "generate_document", "metadata", "error"),
            ("postgresql", "find_documents", "lookup", "success"),
            ("object_store", "find_documents", "lookup", "success"),
        )
    ]
    dependencies = metric_series(
        prometheus_port,
        f"{prefix}dependencies_total",
        service_name,
        dependency_dimensions,
    )
    expected_counts = {
        ("jsreport", "generate_document", "success"): 3,
        ("jsreport", "generate_document", "error"): 1,
        ("object_store", "generate_document", "success"): 2,
        ("object_store", "generate_document", "error"): 1,
        # The existence check before each insert is a metadata call too: the successful
        # registration checks and inserts, and the metadata failure checks before it fails.
        ("postgresql", "generate_document", "success"): 3,
        ("postgresql", "generate_document", "error"): 1,
        ("postgresql", "find_documents", "success"): 1,
        ("object_store", "find_documents", "success"): 1,
    }
    actual_counts = {
        (
            result["metric"][f"{prefix}dependency"],
            result["metric"][f"{prefix}operation"],
            result["metric"][f"{prefix}outcome"],
        ): int(float(result["value"][1]))
        for result in dependencies
    }
    if actual_counts != expected_counts:
        raise HarnessError(f"Document dependency counts are {actual_counts}")
    validate_histogram_inventory(
        prometheus_port,
        f"{prefix}dependency_duration_seconds",
        service_name,
        dependency_dimensions,
    )

    lookup_dimensions = [
        {
            f"{prefix}operation": "find_documents",
            f"{prefix}lookup_outcome": "complete",
        }
    ]
    lookups = metric_series(
        prometheus_port,
        f"{prefix}lookup_results_total",
        service_name,
        lookup_dimensions,
    )
    if float(lookups[0]["value"][1]) != 1:
        raise HarnessError("Document complete lookup counter is not exactly one")

    event_dimensions = [
        {f"{prefix}event_type": "registered", f"{prefix}outcome": outcome}
        for outcome in ("success", "error")
    ]
    events = metric_series(
        prometheus_port,
        f"{prefix}events_total",
        service_name,
        event_dimensions,
    )
    event_counts = {
        result["metric"][f"{prefix}outcome"]: float(result["value"][1]) for result in events
    }
    if event_counts != {"success": 1, "error": 3}:
        raise HarnessError(f"Document event counts are {event_counts}")
    validate_histogram_inventory(
        prometheus_port,
        f"{prefix}event_duration_seconds",
        service_name,
        event_dimensions,
    )
    worker_dimensions = [{f"{prefix}event_type": "registered"}]
    for metric_name, expected in (
        (f"{prefix}event_worker_enabled", 1),
        (f"{prefix}event_worker_in_flight_age_seconds", 0),
        (f"{prefix}event_worker_failed", 1),
        (f"{prefix}event_commit_failures_total", 1),
    ):
        results = metric_series(prometheus_port, metric_name, service_name, worker_dimensions)
        if float(results[0]["value"][1]) != expected:
            raise HarnessError(f"{metric_name} is not {expected}")
    readiness = metric_series(
        prometheus_port,
        f"{prefix}dependency_ready",
        service_name,
        [
            {f"{prefix}dependency": dependency}
            for dependency in ("gateway", "postgresql", "object_store", "registration")
        ],
    )
    if any(float(result["value"][1]) != 1 for result in readiness):
        raise HarnessError("Document dependency readiness gauges are not one")
    validate_runtime_metrics("document", prometheus_port)


def validate_chat_metrics(prometheus_port: int) -> None:
    service_name = "chat-service"
    prefix = "insurance_hub_chat_"
    inventory_response = wait_json(
        f"http://127.0.0.1:{prometheus_port}/api/v1/query?"
        + urllib.parse.urlencode({"query": f'{{service_name="{service_name}"}}'}),
        lambda value: len(query_results(value)) > 0,
        "Chat metric inventory",
    )
    inventory = sorted(
        {
            result.get("metric", {}).get("__name__", "")
            for result in query_results(inventory_response)
        }
    )
    print(f"Chat metric inventory: {inventory}")
    if f"{prefix}connections_active" not in inventory:
        raise HarnessError("Chat active-connection gauge is absent from the metric inventory")
    active = metric_series(
        prometheus_port,
        f"{prefix}connections_active",
        service_name,
        [{}],
    )
    if float(active[0]["value"][1]) != 0:
        raise HarnessError("Chat active-connection gauge did not return to healthy idle zero")

    handshake_dimensions = [
        {f"{prefix}handshake_outcome": outcome}
        for outcome in ("accepted", "capacity_rejected", "upgrade_failed")
    ]
    handshakes = metric_series(
        prometheus_port,
        f"{prefix}handshakes_total",
        service_name,
        handshake_dimensions,
    )
    if any(float(result["value"][1]) != 1 for result in handshakes):
        raise HarnessError("Chat handshake counters are not exactly one each")
    validate_histogram_inventory(
        prometheus_port,
        f"{prefix}handshake_duration_seconds",
        service_name,
        handshake_dimensions,
    )

    delivery_dimensions = [
        {f"{prefix}broadcast_event": event, f"{prefix}broadcast_outcome": outcome}
        for event, outcome in (("join", "delivered"), ("message", "queue_full"))
    ]
    deliveries = metric_series(
        prometheus_port,
        f"{prefix}broadcast_deliveries_total",
        service_name,
        delivery_dimensions,
    )
    if any(float(result["value"][1]) != 1 for result in deliveries):
        raise HarnessError("Chat delivery counters are not exactly one each")

    close_dimensions = [
        {f"{prefix}connection_close_reason": reason} for reason in ("normal", "slow_peer")
    ]
    closes = metric_series(
        prometheus_port,
        f"{prefix}connection_closes_total",
        service_name,
        close_dimensions,
    )
    if any(float(result["value"][1]) != 1 for result in closes):
        raise HarnessError("Chat close counters are not exactly one each")
    shutdowns = metric_series(
        prometheus_port,
        f"{prefix}shutdown_failures_total",
        service_name,
        [{}],
    )
    if float(shutdowns[0]["value"][1]) != 1:
        raise HarnessError("Chat shutdown-failure counter is not exactly one")
    validate_runtime_metrics("chat", prometheus_port)


def start_prometheus(harness: DockerHarness, enabled: bool) -> tuple[str, int]:
    arguments = [
        "--config.file=/fixture/prometheus.yml",
        "--storage.tsdb.path=/tmp/prometheus",
        "--storage.tsdb.retention.time=1h",
    ]
    if enabled:
        arguments.append("--web.enable-remote-write-receiver")
    name = harness.start(
        "prometheus",
        backend_check.DISPOSABLE_IMAGES["prometheus"],
        arguments,
        mounts=[(harness.root, "/fixture", True)],
        ports=[9090],
    )
    port = harness.host_port(name, 9090)
    wait_http(f"http://127.0.0.1:{port}/-/ready")
    return name, port


def start_alloy(harness: DockerHarness) -> tuple[str, int, int]:
    name = harness.start(
        "alloy",
        backend_check.DISPOSABLE_IMAGES["alloy"],
        [
            "run",
            "--server.http.listen-addr=0.0.0.0:12345",
            "--storage.path=/tmp/alloy",
            "/fixture/alloy.config",
        ],
        mounts=[(harness.root, "/fixture", False)],
        ports=[4317, 4318, 9411, 12345],
    )
    http_port = harness.host_port(name, 4318)
    metrics_port = harness.host_port(name, 12345)
    wait_http(f"http://127.0.0.1:{metrics_port}/-/ready")
    return name, http_port, metrics_port


def validate_service_backends(
    service_domain: str,
    request_histogram_buckets: int,
    prometheus_port: int,
    loki_port: int,
    tempo_port: int,
    zipkin_port: int,
) -> None:
    service_name = f"{service_domain}-service"
    metric_domain = service_domain.replace("-", "_")
    operation = {
        "dashboard": "sales_trends",
        "document": "find_documents",
        "policy": "create_offer",
        "policy-search": "search",
        "pricing": "calculate_price",
        "payment": "list_accounts",
    }.get(service_domain, "list")
    if service_domain == "chat":
        request_dimensions = []
    elif service_domain in {"dashboard", "payment"}:
        request_dimensions = [
            {
                f"insurance_hub_{metric_domain}_operation": operation,
                f"insurance_hub_{metric_domain}_transport": "http",
                f"insurance_hub_{metric_domain}_outcome": "success",
                "http_response_status_code": "200",
            },
            {
                f"insurance_hub_{metric_domain}_operation": operation,
                f"insurance_hub_{metric_domain}_transport": "grpc",
                f"insurance_hub_{metric_domain}_outcome": "success",
                "rpc_response_status_code": "OK",
            },
        ]
    elif service_domain == "pricing":
        # Healthy and recovered quotes succeed on both transports; the outage quote
        # fails once on each. The gateway's RPC is the same business request.
        request_dimensions = [
            {
                "insurance_hub_pricing_operation": operation,
                "insurance_hub_pricing_transport": "http",
                "insurance_hub_pricing_outcome": outcome,
                "http_response_status_code": status,
            }
            for outcome, status in (("success", "200"), ("internal_error", "503"))
        ] + [
            {
                "insurance_hub_pricing_operation": operation,
                "insurance_hub_pricing_transport": "grpc",
                "insurance_hub_pricing_outcome": outcome,
                "rpc_response_status_code": status,
            }
            for outcome, status in (("success", "OK"), ("internal_error", "UNAVAILABLE"))
        ]
    else:
        request_dimensions = [
            {
                f"insurance_hub_{metric_domain}_operation": operation,
                f"insurance_hub_{metric_domain}_transport": "http",
                f"insurance_hub_{metric_domain}_outcome": "success",
                "http_response_status_code": "200",
            }
        ]
    if service_domain != "chat":
        request_counter = metric_series(
            prometheus_port,
            f"insurance_hub_{metric_domain}_requests_total",
            service_name,
            request_dimensions,
        )
        if service_domain == "pricing":
            expected_counts = {"success": 2, "internal_error": 1}
            if any(
                float(result["value"][1])
                != expected_counts[result["metric"]["insurance_hub_pricing_outcome"]]
                for result in request_counter
            ):
                raise HarnessError(
                    "pricing request counters are not two successes and one failure per transport"
                )
        elif any(float(result["value"][1]) != 1 for result in request_counter):
            raise HarnessError(f"{service_domain} request counters are not exactly one each")
        if request_histogram_buckets != len(REQUEST_HISTOGRAM_BOUNDS):
            raise HarnessError(
                f"{service_domain} request histogram contract has "
                f"{len(REQUEST_HISTOGRAM_BOUNDS)} buckets, configured proof expects "
                f"{request_histogram_buckets}"
            )
        if service_domain in {"dashboard", "payment", "pricing"}:
            validate_histogram_inventory(
                prometheus_port,
                f"insurance_hub_{metric_domain}_request_duration_seconds",
                service_name,
                request_dimensions,
            )
        else:
            validate_histogram(
                prometheus_port,
                f"insurance_hub_{metric_domain}_request_duration_seconds",
                service_name,
                request_dimensions[0],
                REQUEST_HISTOGRAM_BOUNDS,
            )
    if service_domain == "chat":
        validate_chat_metrics(prometheus_port)
    elif service_domain == "product":
        validate_database_pool_and_runtime_metrics(service_domain, prometheus_port)
    elif service_domain == "dashboard":
        validate_dashboard_metrics(prometheus_port)
    elif service_domain == "document":
        validate_document_metrics(prometheus_port)
    elif service_domain == "policy":
        validate_policy_metrics(prometheus_port)
    elif service_domain == "payment":
        validate_payment_metrics(prometheus_port)
    elif service_domain == "policy-search":
        validate_policy_search_metrics(prometheus_port)
    elif service_domain == "pricing":
        validate_pricing_metrics(prometheus_port)
    else:
        raise HarnessError(f"no backend signal validator is registered for {service_domain}")
    target = prom_query(prometheus_port, f'target_info{{service_name="{service_name}"}}')
    if len(query_results(target)) != 1:
        raise HarnessError(f"{service_domain} target_info is missing or duplicated")
    wait_json(
        f"http://127.0.0.1:{tempo_port}/api/traces/{SERVICE_TRACE_ID}",
        lambda value: len(value.get("batches", [])) >= 1,
        f"real {service_domain} trace in Tempo",
    )
    if service_domain == "policy":
        validate_policy_trace(tempo_port)
    elif service_domain == "payment":
        validate_payment_trace(tempo_port)
    wait_json(
        f"http://127.0.0.1:{zipkin_port}/api/v2/trace/{SERVICE_TRACE_ID}",
        lambda value: isinstance(value, list) and len(value) >= 1,
        f"real {service_domain} trace through the Zipkin bridge",
    )
    # Filter the retained JSON body without a query-time parser so the returned
    # stream map contains only stored index labels, not extracted fields.
    completion_message = (
        "chat WebSocket handshake completed" if service_domain == "chat" else "request completed"
    )
    query = f'{{service_name="{service_name}"}} |= "{SERVICE_TRACE_ID}" |= "{completion_message}"'
    start = int((time.time() - 300) * 1_000_000_000)
    end = int((time.time() + 30) * 1_000_000_000)
    url = f"http://127.0.0.1:{loki_port}/loki/api/v1/query_range?" + urllib.parse.urlencode(
        {"query": query, "start": start, "end": end, "limit": 20}
    )
    expected_completion_logs = (
        3
        if service_domain == "chat"
        else 2
        if service_domain in {"dashboard", "document", "payment", "pricing"}
        else 1
    )
    logs = wait_json(
        url,
        lambda value: (
            sum(len(stream.get("values", [])) for stream in query_results(value))
            == expected_completion_logs
        ),
        f"{expected_completion_logs} correlated {service_domain} completion logs",
    )
    streams = query_results(logs)
    returned_fields = streams[0].get("stream", {})
    structured = {
        "service_instance_id",
        "k8s_cluster_name",
        "k8s_pod_uid",
        "trace_id",
        "span_id",
    }
    if not structured.issubset(returned_fields):
        raise HarnessError(f"{service_domain} Loki structured metadata is incomplete")
    if service_domain == "payment" and (
        returned_fields.get("service_instance_id") != SERVICE_INSTANCE_ID
        or returned_fields.get("k8s_pod_uid") != SERVICE_INSTANCE_ID
    ):
        raise HarnessError("Payment Loki metadata does not match the associated Pod identity")
    series_url = f"http://127.0.0.1:{loki_port}/loki/api/v1/series?" + urllib.parse.urlencode(
        {
            "match[]": f'{{service_name="{service_name}"}}',
            "start": start,
            "end": end,
        }
    )
    expected_levels = (
        {"INFO", "WARN", "ERROR"}
        if service_domain in {"chat", "document"}
        else {"INFO", "ERROR"}
        if service_domain == "pricing"
        else {"INFO"}
    )
    series = wait_json(
        series_url,
        lambda value: len(value.get("data", [])) == len(expected_levels),
        f"{len(expected_levels)} {service_domain} Loki index series",
    )
    expected_label_names = {
        "service_namespace",
        "service_name",
        "deployment_environment_name",
        "service_implementation",
        "service_version",
        "k8s_namespace_name",
        "k8s_container_name",
        "level",
    }
    if any(set(labels) != expected_label_names for labels in series["data"]):
        raise HarnessError(
            f"{service_domain} Loki index labels differ from the eight-field contract: "
            f"{series['data']}"
        )
    actual_levels = {labels["level"] for labels in series["data"]}
    if actual_levels != expected_levels:
        raise HarnessError(
            f"{service_domain} Loki levels are {actual_levels}, expected {expected_levels}"
        )
    if service_domain == "pricing":
        validate_pricing_diagnosis(prometheus_port, loki_port, tempo_port, start, end)
    for job in ("prometheus", "alloy"):
        up = prom_query(prometheus_port, f'up{{job="{job}"}}')
        results = query_results(up)
        if len(results) != 1 or float(results[0]["value"][1]) != 1:
            raise HarnessError(f"existing disposable scrape path {job} is not healthy")


def execute(args: argparse.Namespace) -> None:
    if not re.fullmatch(r"[a-z][a-z0-9-]*", args.service_domain):
        raise HarnessError(f"invalid service domain: {args.service_domain}")
    if args.request_histogram_buckets < 1:
        raise HarnessError("request histogram bucket-series count must be positive")
    for path, description in (
        (args.config, "Alloy source"),
        (args.service_root, "service root"),
        (args.service_probe, "service probe"),
    ):
        if not path.exists():
            raise HarnessError(f"{description} does not exist: {path}")
    source = args.config.read_text(encoding="utf-8")
    prefix = f"ih-observe-{os.getpid()}"
    with tempfile.TemporaryDirectory(prefix="insurance-hub-observability-") as temporary:
        root = Path(temporary)
        # Pinned backend images run as non-root users. The directory contains only
        # synthetic configuration and logs, so allow container traversal/read access.
        root.chmod(0o755)
        write_configs(root, source, args.service_domain)
        harness = DockerHarness(prefix, root)
        try:
            harness.create()
            for image in backend_check.DISPOSABLE_IMAGES.values():
                if image == backend_check.DISPOSABLE_IMAGES["postgres"]:
                    continue
                harness.pull(image)
            tempo = harness.start(
                "tempo",
                backend_check.DISPOSABLE_IMAGES["tempo"],
                ["-config.file=/fixture/tempo.yml"],
                mounts=[(root, "/fixture", True)],
                ports=[3200],
            )
            loki = harness.start(
                "loki",
                backend_check.DISPOSABLE_IMAGES["loki"],
                ["-config.file=/fixture/loki.yml"],
                mounts=[(root, "/fixture", True)],
                ports=[3100],
            )
            zipkin = harness.start(
                "zipkin",
                backend_check.DISPOSABLE_IMAGES["zipkin"],
                [],
                ports=[9411],
            )
            harness.start(
                "zipkin-bridge",
                backend_check.DISPOSABLE_IMAGES["zipkin_bridge"],
                ["--config=/fixture/bridge.yml"],
                mounts=[(root, "/fixture", True)],
            )
            tempo_port = harness.host_port(tempo, 3200)
            loki_port = harness.host_port(loki, 3100)
            zipkin_port = harness.host_port(zipkin, 9411)
            wait_http(f"http://127.0.0.1:{tempo_port}/ready")
            wait_http(f"http://127.0.0.1:{loki_port}/ready")
            wait_http(f"http://127.0.0.1:{zipkin_port}/health")

            prometheus, prometheus_port = start_prometheus(harness, enabled=False)
            rejection_status, _ = request(
                f"http://127.0.0.1:{prometheus_port}/api/v1/write",
                data=b"",
                content_type="application/x-protobuf",
            )
            if rejection_status not in (404, 405):
                raise HarnessError(
                    f"disabled Prometheus receiver returned HTTP {rejection_status}, expected rejection"
                )
            alloy, alloy_otlp_port, alloy_metrics_port = start_alloy(harness)
            alloy_zipkin_port = harness.host_port(alloy, 9411)
            failed_baseline = wait_remote_write_value(
                alloy_metrics_port,
                REMOTE_WRITE_FAILED_METRIC,
                lambda value: value == 0,
                "zero failed-sample baseline before receiver rejection",
            )
            now = time.time_ns()
            post_otlp(alloy_otlp_port, "metrics", synthetic_metric_payload(7, now))
            post_otlp(alloy_otlp_port, "traces", synthetic_trace_payload(now))
            post_zipkin(alloy_zipkin_port)
            failed_fault = wait_remote_write_value(
                alloy_metrics_port,
                REMOTE_WRITE_FAILED_METRIC,
                lambda value: value > failed_baseline,
                "positive failed-sample delta after receiver rejection",
            )
            print(
                "remote-write rejection evidence: "
                f"failed samples {failed_baseline:g}->{failed_fault:g}"
            )

            harness.remove(prometheus)
            prometheus, prometheus_port = start_prometheus(harness, enabled=True)
            # HTTP 404 is intentionally non-retryable: it proves a disabled receiver is
            # visible as loss. Send a fresh cumulative point once the desired receiver is on.
            post_otlp(alloy_otlp_port, "metrics", synthetic_metric_payload(7, time.time_ns()))
            synthetic = wait_json(
                f"http://127.0.0.1:{prometheus_port}/api/v1/query?"
                + urllib.parse.urlencode(
                    {
                        "query": (
                            "insurance_hub_synthetic_requests_total"
                            '{service_name="synthetic-service"}'
                        )
                    }
                ),
                lambda value: (
                    len(query_results(value)) == 1
                    and float(query_results(value)[0]["value"][1]) == 7
                ),
                "fresh cumulative synthetic counter after receiver enablement",
            )
            assert_metric_labels(query_results(synthetic)[0], "synthetic-service")
            histogram = prom_query(
                prometheus_port,
                "insurance_hub_synthetic_request_duration_seconds_bucket"
                '{service_name="synthetic-service"}',
            )
            if len(query_results(histogram)) != 4:
                raise HarnessError("synthetic explicit histogram buckets were not preserved")
            target = prom_query(prometheus_port, 'target_info{service_name="synthetic-service"}')
            if len(query_results(target)) != 1:
                raise HarnessError("synthetic target_info is missing or duplicated")
            wait_json(
                f"http://127.0.0.1:{tempo_port}/api/traces/{SYNTHETIC_TRACE_ID}",
                lambda value: len(value.get("batches", [])) == 1,
                "synthetic trace in Tempo",
            )
            wait_json(
                f"http://127.0.0.1:{zipkin_port}/api/v2/trace/{SYNTHETIC_TRACE_ID}",
                lambda value: isinstance(value, list) and len(value) == 1,
                "synthetic trace through bridge",
            )
            wait_json(
                f"http://127.0.0.1:{tempo_port}/api/traces/{JAVA_TRACE_ID}",
                lambda value: len(value.get("batches", [])) == 1,
                "legacy Zipkin trace in Tempo",
            )
            wait_json(
                f"http://127.0.0.1:{zipkin_port}/api/v2/trace/{JAVA_TRACE_ID}",
                lambda value: isinstance(value, list) and len(value) == 1,
                "legacy Zipkin trace through bridge",
            )

            # Connection refusal is retryable. Keep Alloy alive while Prometheus is absent,
            # then prove its WAL forwards the later cumulative point to a fresh backend.
            pending_baseline = wait_remote_write_value(
                alloy_metrics_port,
                REMOTE_WRITE_PENDING_METRIC,
                lambda value: value == 0,
                "zero pending-sample baseline before backend outage",
            )
            harness.remove(prometheus)
            post_otlp(alloy_otlp_port, "metrics", synthetic_metric_payload(9, time.time_ns()))
            pending_fault = wait_remote_write_value(
                alloy_metrics_port,
                REMOTE_WRITE_PENDING_METRIC,
                lambda value: value > pending_baseline,
                "positive pending-sample gauge during backend outage",
            )
            print(
                "remote-write outage evidence: "
                f"pending samples {pending_baseline:g}->{pending_fault:g}"
            )
            prometheus, prometheus_port = start_prometheus(harness, enabled=True)
            wait_json(
                f"http://127.0.0.1:{prometheus_port}/api/v1/query?"
                + urllib.parse.urlencode(
                    {
                        "query": (
                            "insurance_hub_synthetic_requests_total"
                            '{service_name="synthetic-service"}'
                        )
                    }
                ),
                lambda value: (
                    len(query_results(value)) == 1
                    and float(query_results(value)[0]["value"][1]) == 9
                ),
                "WAL-replayed cumulative synthetic counter",
            )

            harness.remove(alloy)
            alloy, alloy_otlp_port, _ = start_alloy(harness)
            post_otlp(alloy_otlp_port, "metrics", synthetic_metric_payload(11, time.time_ns()))
            wait_json(
                f"http://127.0.0.1:{prometheus_port}/api/v1/query?"
                + urllib.parse.urlencode(
                    {
                        "query": (
                            "insurance_hub_synthetic_requests_total"
                            '{service_name="synthetic-service"}'
                        )
                    }
                ),
                lambda value: (
                    len(query_results(value)) == 1
                    and float(query_results(value)[0]["value"][1]) == 11
                ),
                "new metric delivery after Alloy replacement",
            )

            grpc_port = harness.host_port(alloy, 4317)
            probe = args.service_probe.resolve()
            harness.probe(
                [
                    sys.executable,
                    str(probe),
                    "--service-root",
                    str(args.service_root),
                    "--otlp-endpoint",
                    f"http://127.0.0.1:{grpc_port}",
                    "--log-file",
                    str(root / "service.log"),
                    "--version",
                    SERVICE_VERSION,
                    "--instance-id",
                    SERVICE_INSTANCE_ID,
                    "--trace-id",
                    SERVICE_TRACE_ID,
                ],
                root / f"probe-{args.service_domain}-pgid",
                service_domain=args.service_domain,
            )
            service_log = (root / "service.log").read_text(encoding="utf-8")
            if DOCUMENT_SENSITIVE_SENTINEL in service_log:
                raise HarnessError("Document probe exposed the synthetic sensitive sentinel")
            if CHAT_SENSITIVE_SENTINEL in service_log:
                raise HarnessError("Chat probe exposed the synthetic sensitive sentinel")
            if PRICING_SENSITIVE_SENTINEL in service_log:
                raise HarnessError("Pricing probe exposed the synthetic sensitive sentinel")
            validate_service_backends(
                args.service_domain,
                args.request_histogram_buckets,
                prometheus_port,
                loki_port,
                tempo_port,
                zipkin_port,
            )
        except BaseException as error:
            with alloy_runtime.teardown_activity(90):
                if isinstance(error, Exception) and not isinstance(
                    error, alloy_runtime.Interrupted
                ):
                    diagnostics = []
                    for name in harness.containers:
                        try:
                            output = harness.logs(name)[-4000:]
                        except Exception as log_error:
                            output = f"logs unavailable: {log_error}"
                        diagnostics.append(f"\n--- {name} ---\n{output}")
                    notes = "\n".join(getattr(error, "__notes__", ()))
                    primary_error: BaseException = HarnessError(
                        f"{error}{''.join(diagnostics)}" + (f"\n{notes}" if notes else "")
                    )
                else:
                    primary_error = error

                cleanup_error: Exception | None = None
                try:
                    harness.cleanup()
                except Exception as candidate:
                    cleanup_error = candidate

                if cleanup_error is not None:
                    if isinstance(primary_error, alloy_runtime.Interrupted):
                        primary_error.add_note(f"cleanup also failed: {cleanup_error}")
                        raise primary_error from error
                    if isinstance(primary_error, Exception):
                        raise HarnessError(
                            f"{primary_error}\ncleanup also failed: {cleanup_error}"
                        ) from error
                    primary_error.add_note(f"cleanup also failed: {cleanup_error}")
                if primary_error is error:
                    raise
                raise primary_error from error
        else:
            with alloy_runtime.teardown_activity(90):
                harness.cleanup()


def parse_args(argv: Sequence[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser()
    parser.add_argument("--config", type=Path, required=True)
    parser.add_argument("--service-root", type=Path, required=True)
    parser.add_argument("--service-probe", type=Path, required=True)
    parser.add_argument("--service-domain", default="product")
    parser.add_argument("--request-histogram-buckets", type=int, required=True)
    return parser.parse_args(argv)


def main(argv: Sequence[str] | None = None) -> int:
    args = parse_args(argv)
    try:
        with (
            alloy_runtime.controlled_signals(),
            alloy_runtime.bounded_activity("disposable backend ingestion", 1800),
        ):
            execute(args)
    except alloy_runtime.Interrupted as error:
        print(f"backend ingestion test {error}", file=sys.stderr)
        for note in getattr(error, "__notes__", ()):
            print(note, file=sys.stderr)
        return error.status
    except (
        alloy_runtime.DeadlineExceeded,
        alloy_runtime.TeardownExceeded,
        OSError,
        HarnessError,
        subprocess.TimeoutExpired,
    ) as error:
        print(f"backend ingestion test failed: {error}", file=sys.stderr)
        return 1
    print(
        f"backend ingestion test passed: synthetic and real {args.service_domain} "
        "signals are queryable"
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
