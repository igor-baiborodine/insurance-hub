#!/usr/bin/env python3
"""Guarded Document PostgreSQL/MinIO administration; never imported by the API.

Run through `make -C services/document-service resource-{inspect,ensure,verify}` or `migration`.
The operator selects the target explicitly, and each coordinate must equal the service catalog:

    DOCUMENT_RESOURCE_ENV        local-dev or qa
    DOCUMENT_RESOURCE_CONTEXT    Kubernetes context
    DOCUMENT_RESOURCE_SVC_NS     Document workload namespace
    DOCUMENT_RESOURCE_DATA_NS    CloudNativePG and Kafka namespace
    DOCUMENT_RESOURCE_CONFIRM    ensure only: ensure-<environment>-document-resources
    DOCUMENT_MIGRATION_CONFIRM   migrate only: migrate-<environment>-document-schema

The PostgreSQL, MinIO, JSReport and Kafka coordinates come from the target's
`resourceAdministration` catalog block, and the managed Secret names follow
`<environment>-document-<dependency>-<access>-creds`, `<environment>-document-kafka-ca` and
`<environment>-document-postgres-admin-target`.
"""

from __future__ import annotations

import argparse
import base64
import hashlib
import json
import os
import secrets
import shlex
import socket
import subprocess
import sys
import tempfile
import time
import uuid
from contextlib import contextmanager
from pathlib import Path
from urllib.parse import parse_qsl, quote, unquote, urlencode, urlsplit, urlunsplit
from urllib.request import Request, urlopen

ROOT = Path(__file__).resolve().parents[3]
if str(ROOT) not in sys.path:
    sys.path.insert(0, str(ROOT))
from scripts.go.service.configuration import (  # noqa: E402
    ResourceTarget,
    require_resource_confirmation,
    resource_target,
)
from scripts.go.service.tooling_process import run_cli  # noqa: E402
from scripts.python.process_runner import (  # noqa: E402
    CommandError,
    child_environment,
    run_command,
    terminate_process_group,
)

SERVICE = Path(__file__).resolve().parents[1]
ROLES = ("go_document_reader", "go_document_migrator", "go_document_writer")
ROLE_COMPONENTS = ("reader", "migrator", "writer")
ATTRIBUTES = {
    "rolcanlogin": True,
    "rolsuper": False,
    "rolcreatedb": False,
    "rolcreaterole": False,
    "rolinherit": False,
    "rolreplication": False,
    "rolbypassrls": False,
}
MEMBERSHIP = {
    "role": "document",
    "member": "go_document_migrator",
    "inherit": False,
    "set": True,
    "admin": False,
}
POLICY = {
    "Version": "2012-10-17",
    "Statement": [
        {"Effect": "Allow", "Action": ["s3:GetObject"], "Resource": ["arn:aws:s3:::policies/*"]},
        {
            "Effect": "Allow",
            "Action": ["s3:GetBucketLocation", "s3:ListBucket"],
            "Resource": ["arn:aws:s3:::policies"],
        },
    ],
}
POLICY_NAME = "document-reader"
USER = "document-reader"
WRITER_POLICY = {
    "Version": "2012-10-17",
    "Statement": [
        {
            "Effect": "Allow",
            "Action": [
                "s3:PutObject",
                "s3:AbortMultipartUpload",
                "s3:ListMultipartUploadParts",
            ],
            "Resource": ["arn:aws:s3:::policies/*"],
        }
    ],
}
WRITER_POLICY_NAME = "document-writer"
WRITER_USER = "document-writer"
MINIO_RESOURCES = {
    "reader": (USER, POLICY_NAME, POLICY),
    "writer": (WRITER_USER, WRITER_POLICY_NAME, WRITER_POLICY),
}
POLICY_TEMPLATE = b"""<h1>
    <center>This is your new POLICY with number {{ number }}</center>
</h1>
<h2>From {{ from }} to {{ to }} </h2>
<h2>Policy Holder: {{ policyHolder}} </h2>

Thank you very much!"""
POLICY_TEMPLATE_SHA256 = "2074d32d049fb12d4d3cbacb9f47d27cfcc133ae5ac7ac37f4f8c434ba13db4d"
MIGRATOR_CA_MOUNT = "/etc/document-admin/migrator/ca.crt"


class ResourceError(Exception):
    """Safe operational failure; never include upstream output or credentials."""


def require(condition: object, message: str) -> None:
    if not condition:
        raise ResourceError(message)


def protected_file(path: Path) -> bytes:
    require(
        path.is_file() and not path.is_symlink() and path.stat().st_mode & 0o077 == 0,
        "protected input must be a regular private file",
    )
    require(path.stat().st_size <= 65536, "protected input is too large")
    return path.read_bytes()


@contextmanager
def local_migration_url(source: Path, ca: Path, port: int):
    """Rebase only the protected operator copy's CA and loopback tunnel."""
    try:
        value = protected_file(source).decode().strip()
        parsed = urlsplit(value)
        query = parse_qsl(parsed.query, keep_blank_values=True, strict_parsing=True)
    except (UnicodeDecodeError, ValueError) as error:
        raise ResourceError("invalid protected migrator credential") from error
    require(
        query == [("sslmode", "verify-full"), ("sslrootcert", MIGRATOR_CA_MOUNT)],
        "migrator credential trust path differs from the canonical Secret mount",
    )
    rebased = urlunsplit(
        parsed._replace(
            query=urlencode(
                [
                    ("sslmode", "verify-full"),
                    ("sslrootcert", str(ca)),
                    ("hostaddr", "127.0.0.1"),
                    ("port", str(port)),
                ],
            )
        )
    )
    with tempfile.TemporaryDirectory(prefix="document-migration-") as directory:
        path = Path(directory) / "database-url"
        path.write_text(rebased)
        path.chmod(0o600)
        yield path


@contextmanager
def migration_database_forward(commands: Commands, target_path: Path, selected: ResourceTarget):
    target = json.loads(protected_file(target_path))
    require(
        target.get("environment") == selected.environment
        and target.get("context") == selected.context
        and target.get("dataNamespace") == selected.data_namespace
        and target.get("cluster") == selected.coordinate("postgresCluster"),
        "migration target differs from the enrolled platform coordinates",
    )
    cluster = json.loads(
        commands.run(
            [
                os.environ.get("KUBECTL", "kubectl"),
                f"--context={target['context']}",
                "--request-timeout=15s",
                "-n",
                target["dataNamespace"],
                "get",
                "cluster.postgresql.cnpg.io",
                target["cluster"],
                "-o",
                "json",
            ]
        )
    )
    primary = cluster.get("status", {}).get("currentPrimary", "")
    require(
        cluster.get("metadata", {}).get("uid") == target.get("clusterUID")
        and primary
        and cluster.get("status", {}).get("readyInstances", 0) > 0,
        "migration database identity/readiness mismatch",
    )
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        port = listener.getsockname()[1]
    process = subprocess.Popen(
        [
            os.environ.get("KUBECTL", "kubectl"),
            f"--context={target['context']}",
            "-n",
            target["dataNamespace"],
            "port-forward",
            f"pod/{primary}",
            f"{port}:5432",
            "--address=127.0.0.1",
        ],
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
        start_new_session=True,
    )
    try:
        for _ in range(40):
            require(process.poll() is None, "migration database forward ended early")
            with socket.socket() as check:
                check.settimeout(0.1)
                if check.connect_ex(("127.0.0.1", port)) == 0:
                    break
            time.sleep(0.1)
        else:
            raise ResourceError("migration database forward did not become ready")
        yield port
    finally:
        require(terminate_process_group(process, 5), "migration database forward cleanup failed")


class Commands:
    """One 180s operation budget, bounded children and signal-safe process cleanup."""

    def __init__(self, timeout: float = 180):
        self.deadline = time.monotonic() + timeout

    def run(
        self,
        args: list[str],
        text: str | None = None,
        env: dict | None = None,
        *,
        missing: tuple[str, ...] = (),
        timeout_cap: float = 30,
    ) -> str:
        remaining = self.deadline - time.monotonic()
        require(remaining > 0, "administration deadline exceeded; inspect before retry")
        try:
            result = run_command(
                args,
                cwd=SERVICE,
                env=env or child_environment(),
                timeout_seconds=min(timeout_cap, remaining),
                activity="document administration",
                input_text=text,
            )
        except CommandError as exc:
            if missing:
                try:
                    records = [json.loads(line) for line in exc.stdout.splitlines() if line.strip()]
                    for record in records:
                        cause = record.get("error", {}).get("cause", {})
                        detail = cause.get("error", {})
                        code = detail.get("Code") or record.get("error", {}).get("code")
                        if code in missing:
                            return ""
                        if (
                            "NoSuchKey" in missing
                            and not detail
                            and cause.get("message") == "Object does not exist"
                        ):
                            return ""
                        if (
                            "NoSuchBucket" in missing
                            and detail.get("Bucket") == "policies"
                            and cause.get("message") == "Bucket `policies` does not exist."
                        ):
                            return ""
                except ValueError, TypeError, AttributeError:
                    pass
            raise ResourceError(
                "administration command failed; inspect target safely before retry"
            ) from exc
        require(len(result.stdout) <= 262144, "administration output exceeds safe bound")
        return result.stdout.strip()


def database_url(role: str, password: str, host: str) -> str:
    require(role in ROLES, "unsupported Document role")
    mount = {
        ROLES[0]: "/etc/document-service/postgres/ca.crt",
        ROLES[1]: MIGRATOR_CA_MOUNT,
        ROLES[2]: "/etc/document-service/postgres-writer/ca.crt",
    }[role]
    return f"postgresql://{role}:{quote(password, safe='')}@{host}:5432/document?sslmode=verify-full&sslrootcert={mount}"


def password_from_url(role: str, value: str, host: str) -> str:
    """Recover a stored credential from its canonical connection URL."""
    try:
        password = unquote(urlsplit(value).password or "")
    except ValueError as error:
        raise ResourceError("credential URL is malformed") from error
    require(database_url(role, password, host) == value, "credential URL drift")
    return password


def role_sql(passwords: dict[str, str], existing: set[str], target: dict) -> str:
    # Identifiers are constants; values are quoted independently of shell escaping.
    def literal(value):
        return "'" + str(value).replace("'", "''") + "'"

    statements = [
        "BEGIN",
        "SET LOCAL lock_timeout='2s'",
        "SET LOCAL statement_timeout='10s'",
        "SELECT pg_advisory_xact_lock(190002)",
    ]
    for role in ROLES:
        if role not in existing:
            require(
                len(passwords[role]) == 64 and passwords[role].isalnum(),
                "invalid generated credential",
            )
            statements.append(
                f"CREATE ROLE {role} LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS PASSWORD {literal(passwords[role])}"
            )
    statements += [
        "REVOKE ALL ON DATABASE document FROM PUBLIC",
        "REVOKE CONNECT ON DATABASE postgres,template1 FROM PUBLIC",
        "REVOKE ALL ON SCHEMA public FROM PUBLIC",
        "GRANT CONNECT ON DATABASE document TO go_document_reader,go_document_migrator,go_document_writer",
        "GRANT USAGE ON SCHEMA public TO go_document_reader,go_document_writer",
        "GRANT document TO go_document_migrator WITH INHERIT FALSE, SET TRUE, ADMIN FALSE",
        "CREATE SCHEMA IF NOT EXISTS document_admin AUTHORIZATION postgres",
        "REVOKE ALL ON SCHEMA document_admin FROM PUBLIC",
        "CREATE TABLE IF NOT EXISTS document_admin.target_identity(singleton boolean PRIMARY KEY CHECK(singleton),environment text NOT NULL,instance_id uuid NOT NULL,cluster_uid text NOT NULL)",
        "REVOKE ALL ON document_admin.target_identity FROM PUBLIC",
        "GRANT USAGE ON SCHEMA document_admin TO document,go_document_migrator",
        "GRANT SELECT ON document_admin.target_identity TO document,go_document_migrator",
        "INSERT INTO document_admin.target_identity VALUES(true,"
        + ",".join(literal(target[k]) for k in ("environment", "instanceID", "clusterUID"))
        + ") ON CONFLICT(singleton) DO NOTHING",
        "DO $$ BEGIN IF to_regclass('public.policy_document') IS NOT NULL THEN GRANT SELECT ON public.policy_document TO go_document_reader; END IF; END $$",
        "COMMIT",
    ]
    return ";\n".join(statements) + ";"


class Kubernetes:
    def __init__(self, target: ResourceTarget, commands: Commands):
        self.commands = commands
        self.select(target)
        for ns in {self.data_ns, self.svc_ns, self.minio_ns}:
            self.kube("get", "namespace", ns, "-o", "name")
        cluster = json.loads(
            self.kube(
                "-n", self.data_ns, "get", "cluster.postgresql.cnpg.io", self.cluster, "-o", "json"
            )
        )
        self.uid = cluster["metadata"]["uid"]
        self.primary = cluster["status"]["currentPrimary"]
        pod = json.loads(self.kube("-n", self.data_ns, "get", "pod", self.primary, "-o", "json"))
        require(
            pod["metadata"]["labels"].get("cnpg.io/cluster") == self.cluster
            and any(
                c.get("type") == "Ready" and c.get("status") == "True"
                for c in pod["status"].get("conditions", [])
            ),
            "database primary identity/readiness mismatch",
        )
        tenant = json.loads(
            self.kube("-n", self.minio_ns, "get", "tenant", self.minio_tenant, "-o", "json")
        )
        expected_image = "cgr.dev/chainguard/minio@sha256:7ad2a5efd83f0ca1b8e00af9f7ec7fc3ff977c38ed29b942b0c47460ad2f8f3e"
        tenant_metadata = tenant.get("metadata", {})
        configuration = tenant.get("spec", {}).get("configuration", {})
        require(
            tenant.get("kind") == "Tenant"
            and tenant_metadata.get("name") == self.minio_tenant
            and tenant_metadata.get("namespace") == self.minio_ns
            and isinstance(configuration, dict)
            and configuration.get("name") == self.minio_admin_secret
            and tenant.get("spec", {}).get("image") == expected_image,
            "MinIO selected target differs from accepted security disposition",
        )
        service = json.loads(
            self.kube("-n", self.minio_ns, "get", "service", "minio", "-o", "json")
        )
        service_metadata = service.get("metadata", {})
        service_spec = service.get("spec", {})
        endpoint = urlsplit(self.endpoint)
        expected_port = endpoint.port
        expected_port_name = f"{endpoint.scheme}-minio"
        require(
            service.get("kind") == "Service"
            and service_metadata.get("name") == "minio"
            and service_metadata.get("namespace") == self.minio_ns
            and service_spec.get("type") == "ClusterIP"
            and service_spec.get("selector") == {"v1.min.io/tenant": self.minio_tenant}
            and any(
                item.get("name") == expected_port_name
                and item.get("protocol", "TCP") == "TCP"
                and item.get("port") == expected_port
                and item.get("targetPort") == 9000
                for item in service_spec.get("ports", [])
            ),
            "MinIO Service identity differs from accepted target",
        )
        pods = json.loads(
            self.kube(
                "-n",
                self.minio_ns,
                "get",
                "pods",
                "-l",
                f"v1.min.io/tenant={self.minio_tenant}",
                "-o",
                "json",
            )
        )
        require(
            pods.get("items")
            and all(
                any(
                    container.get("name") == "minio"
                    and container.get("ready")
                    and container.get("imageID") == expected_image
                    for container in pod.get("status", {}).get("containerStatuses", [])
                )
                for pod in pods["items"]
            ),
            "MinIO running image/readiness differs from accepted target",
        )

    def select(self, target: ResourceTarget) -> None:
        """Take the catalog-checked coordinates and derive the managed Secret names."""
        self.environment = target.environment
        self.context = target.context
        self.data_ns = target.data_namespace
        self.svc_ns = target.namespace
        self.cluster = target.coordinate("postgresCluster")
        self.host = target.coordinate("postgresHost")
        self.minio_ns = target.coordinate("minioNamespace")
        self.minio_tenant = target.coordinate("minioTenant")
        self.endpoint = target.coordinate("minioEndpoint")
        self.jsreport_service = target.coordinate("jsreportService")
        self.kafka_cluster = target.coordinate("kafkaCluster")
        self.kafka_source_secret = target.coordinate("kafkaPublicCASecret")
        self.kafka_ca_secret = target.trust_secret("kafka")
        self.target_secret = target.enrollment_secret()
        self.minio_admin_secret = f"{self.minio_ns}-storage-config"

    def kube(self, *args: str, text: str | None = None) -> str:
        return self.commands.run(
            [
                os.environ.get("KUBECTL", "kubectl"),
                f"--context={self.context}",
                "--request-timeout=15s",
                *args,
            ],
            text,
        )

    def admin(self, sql: str) -> str:
        return self.kube(
            "-n",
            self.data_ns,
            "exec",
            "-i",
            self.primary,
            "-c",
            "postgres",
            "--",
            "psql",
            "-X",
            "-qAt",
            "-v",
            "ON_ERROR_STOP=1",
            "-U",
            "postgres",
            "-d",
            "document",
            text=sql,
        )

    def secret_name(self, component: str) -> str:
        dependency = "minio" if component.startswith("minio-") else "postgres"
        return f"{self.environment}-document-{dependency}-{component.removeprefix('minio-')}-creds"

    def secret(self, name: str) -> dict | None:
        raw = self.kube(
            "-n", self.svc_ns, "get", "secret", name, "--ignore-not-found", "-o", "json"
        )
        if not raw:
            return None
        record = json.loads(raw)
        require(
            record["metadata"]["name"] == name
            and record["metadata"].get("labels", {}).get("insurance-hub.io/owner") == "document"
            and record["metadata"].get("labels", {}).get("app.kubernetes.io/name")
            == "document-api",
            "foreign Document Secret",
        )
        return {k: base64.b64decode(v, validate=True) for k, v in record.get("data", {}).items()}

    def secret_components(self) -> dict[str, str]:
        return {
            self.target_secret: "postgres-administration",
            self.kafka_ca_secret: "kafka-trust",
            **{self.secret_name(c): f"postgres-{c}" for c in ROLE_COMPONENTS},
            **{self.secret_name(c): c for c in ("minio-reader", "minio-writer")},
        }

    def put_secret(self, name: str, values: dict[str, bytes]) -> None:
        components = self.secret_components()
        require(name in components, "unsupported Secret target")
        data = {
            "apiVersion": "v1",
            "kind": "Secret",
            "type": "Opaque",
            "metadata": {
                "name": name,
                "namespace": self.svc_ns,
                "labels": {
                    "app.kubernetes.io/name": "document-api",
                    "app.kubernetes.io/component": components[name],
                    "insurance-hub.io/owner": "document",
                },
            },
            "data": {k: base64.b64encode(v).decode() for k, v in values.items()},
        }
        existing = self.secret(name)
        if existing is not None:
            require(existing == values, "existing Secret differs; no credential rotation performed")
            return
        # Create is atomic. A concurrent creator must be inspected, never overwritten.
        self.kube("-n", self.svc_ns, "create", "-f", "-", text=json.dumps(data))

    def kafka_ca(self) -> bytes:
        raw = json.loads(
            self.kube(
                "-n",
                self.data_ns,
                "get",
                "secret",
                self.kafka_source_secret,
                "-o",
                "json",
            )
        )
        metadata = raw.get("metadata", {})
        require(
            metadata.get("name") == self.kafka_source_secret
            and metadata.get("namespace") == self.data_ns
            and metadata.get("labels", {}).get("strimzi.io/cluster") == self.kafka_cluster,
            "Kafka CA source identity differs from the enrolled platform coordinates",
        )
        ca = base64.b64decode(raw.get("data", {}).get("ca.crt", ""), validate=True)
        require(
            0 < len(ca) <= 65536 and ca.startswith(b"-----BEGIN CERTIFICATE-----"),
            "Kafka CA source is invalid",
        )
        return ca

    def ca(self) -> bytes:
        raw = json.loads(
            self.kube("-n", self.data_ns, "get", "secret", f"{self.cluster}-ca", "-o", "json")
        )
        ca = base64.b64decode(raw["data"]["ca.crt"], validate=True)
        require(ca.startswith(b"-----BEGIN CERTIFICATE-----"), "CNPG CA is missing")
        return ca

    def minio_admin(self) -> tuple[str, str]:
        raw = json.loads(
            self.kube(
                "-n",
                self.minio_ns,
                "get",
                "secret",
                self.minio_admin_secret,
                "-o",
                "json",
            )
        )
        metadata = raw.get("metadata", {})
        require(
            raw.get("kind") == "Secret"
            and raw.get("type", "Opaque") == "Opaque"
            and metadata.get("name") == self.minio_admin_secret
            and metadata.get("namespace") == self.minio_ns
            and set(raw.get("data", {})) == {"config.env"},
            "MinIO administrator Secret identity or keys differ",
        )
        try:
            config = base64.b64decode(raw["data"]["config.env"], validate=True).decode()
        except (TypeError, ValueError, UnicodeDecodeError) as error:
            raise ResourceError("MinIO administrator Secret data is malformed") from error
        require(len(config) <= 65536, "MinIO administrator Secret data is too large")
        entries: dict[str, str] = {}
        for line in config.splitlines():
            require(line.startswith("export ") and "=" in line, "invalid MinIO configuration")
            try:
                assignment = shlex.split(line[7:])
            except ValueError as error:
                raise ResourceError("invalid MinIO configuration") from error
            require(
                len(assignment) == 1 and "=" in assignment[0],
                "invalid MinIO configuration",
            )
            key, value = assignment[0].split("=", 1)
            require(key not in entries, "duplicate MinIO configuration entry")
            entries[key] = value
        require(
            set(entries) == {"MINIO_ROOT_USER", "MINIO_ROOT_PASSWORD", "MINIO_PROMETHEUS_AUTH_TYPE"}
            and entries["MINIO_PROMETHEUS_AUTH_TYPE"] == "public"
            and 1 <= len(entries["MINIO_ROOT_USER"]) <= 128
            and 16 <= len(entries["MINIO_ROOT_PASSWORD"]) <= 256,
            "MinIO administrator configuration differs",
        )
        return entries["MINIO_ROOT_USER"], entries["MINIO_ROOT_PASSWORD"]

    def minio_ca(self) -> bytes:
        if self.environment == "local-dev":
            return b""
        raw = json.loads(
            self.kube(
                "-n",
                self.minio_ns,
                "get",
                "configmap",
                "kube-root-ca.crt",
                "-o",
                "json",
            )
        )
        metadata = raw.get("metadata", {})
        require(
            raw.get("kind") == "ConfigMap"
            and metadata.get("name") == "kube-root-ca.crt"
            and metadata.get("namespace") == self.minio_ns
            and set(raw.get("data", {})) == {"ca.crt"},
            "MinIO public CA source identity or keys differ",
        )
        value = raw["data"]["ca.crt"]
        require(isinstance(value, str), "MinIO public CA source is invalid")
        ca = value.encode()
        require(
            0 < len(ca) <= 65536 and ca.startswith(b"-----BEGIN CERTIFICATE-----"),
            "MinIO public CA source is invalid",
        )
        return ca

    @contextmanager
    def minio(self):
        access_key, secret_key = self.minio_admin()
        endpoint = urlsplit(self.endpoint)
        require(endpoint.hostname and endpoint.port, "MinIO endpoint is incomplete")
        with socket.socket() as listener:
            listener.bind(("127.0.0.1", 0))
            port = listener.getsockname()[1]
        process = subprocess.Popen(
            [
                os.environ.get("KUBECTL", "kubectl"),
                f"--context={self.context}",
                "-n",
                self.minio_ns,
                "port-forward",
                "service/minio",
                f"{port}:{endpoint.port}",
                "--address=127.0.0.1",
            ],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            start_new_session=True,
        )
        try:
            for _ in range(40):
                require(process.poll() is None, "MinIO forward ended early")
                with socket.socket() as check:
                    check.settimeout(0.1)
                    if check.connect_ex(("127.0.0.1", port)) == 0:
                        break
                time.sleep(0.1)
            else:
                raise ResourceError("MinIO forward did not become ready")
            admin_endpoint = urlunsplit(endpoint._replace(netloc=f"{endpoint.hostname}:{port}"))
            resolve = f"{endpoint.hostname}:{port}=127.0.0.1"
            with Minio.create(
                self.commands,
                self.endpoint,
                access_key,
                secret_key,
                self.minio_ca(),
                admin_endpoint=admin_endpoint,
                resolve=resolve,
            ) as minio:
                yield minio
        finally:
            require(terminate_process_group(process, 5), "MinIO forward cleanup failed")

    @contextmanager
    def jsreport(self):
        with socket.socket() as listener:
            listener.bind(("127.0.0.1", 0))
            port = listener.getsockname()[1]
        process = subprocess.Popen(
            [
                os.environ.get("KUBECTL", "kubectl"),
                f"--context={self.context}",
                "-n",
                self.svc_ns,
                "port-forward",
                f"service/{self.jsreport_service}",
                f"{port}:5488",
                "--address=127.0.0.1",
            ],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            start_new_session=True,
        )
        try:
            for _ in range(40):
                require(process.poll() is None, "jsreport forward ended early")
                with socket.socket() as check:
                    check.settimeout(0.1)
                    if check.connect_ex(("127.0.0.1", port)) == 0:
                        break
                time.sleep(0.1)
            else:
                raise ResourceError("jsreport forward did not become ready")
            yield JSReport(f"http://127.0.0.1:{port}")
        finally:
            require(terminate_process_group(process, 5), "jsreport forward cleanup failed")

    @contextmanager
    def connection(self, role: str, password: str, ca: bytes):
        require(role in ROLES, "unsupported connection role")
        with tempfile.TemporaryDirectory(prefix="document-db-") as directory:
            root = Path(directory)
            cert, pgpass = root / "ca.crt", root / "pgpass"
            cert.write_bytes(ca)
            pgpass.write_text(f"{self.host}:*:document:{role}:{password}\n")
            cert.chmod(0o600)
            pgpass.chmod(0o600)
            env = child_environment({"PGPASSFILE": str(pgpass), "PGCONNECT_TIMEOUT": "5"})

            def execute(sql: str) -> str:
                with socket.socket() as sock:
                    sock.bind(("127.0.0.1", 0))
                    port = sock.getsockname()[1]
                proc = subprocess.Popen(
                    [
                        os.environ.get("KUBECTL", "kubectl"),
                        f"--context={self.context}",
                        "-n",
                        self.data_ns,
                        "port-forward",
                        f"pod/{self.primary}",
                        f"{port}:5432",
                        "--address=127.0.0.1",
                    ],
                    stdout=subprocess.DEVNULL,
                    stderr=subprocess.DEVNULL,
                    start_new_session=True,
                )
                try:
                    for _ in range(40):
                        require(proc.poll() is None, "database forward ended early")
                        with socket.socket() as sock:
                            sock.settimeout(0.1)
                            if sock.connect_ex(("127.0.0.1", port)) == 0:
                                break
                        time.sleep(0.1)
                    else:
                        raise ResourceError("database forward did not become ready")
                    dsn = f"host={self.host} hostaddr=127.0.0.1 port={port} dbname=document user={role} sslmode=verify-full sslrootcert={cert}"
                    return self.commands.run(
                        ["psql", "-X", "-qAt", "-v", "ON_ERROR_STOP=1", "-d", dsn], sql, env
                    )
                finally:
                    require(terminate_process_group(proc, 5), "database forward cleanup failed")

            yield execute


def canonical_policy(value: dict) -> tuple:
    require(
        isinstance(value, dict)
        and value.get("Version") == "2012-10-17"
        and set(value) <= {"Version", "Statement", "Id"},
        "unsupported MinIO policy shape",
    )
    statements = []
    for statement in value.get("Statement", []):
        require(
            set(statement) <= {"Effect", "Action", "Resource", "Sid", "Condition"}
            and not statement.get("Condition"),
            "unexpected MinIO policy conditions",
        )
        action, resource = statement["Action"], statement["Resource"]
        actions = [action] if isinstance(action, str) else action
        items = [resource] if isinstance(resource, str) else resource
        require(
            isinstance(actions, list) and isinstance(items, list),
            "invalid policy actions/resources",
        )
        statements.append((statement["Effect"], tuple(sorted(actions)), tuple(sorted(items))))
    return tuple(sorted(statements))


def authorization_denied(output: str) -> bool:
    # mc maps S3 AccessDenied into a path-permission error for cp/rm/stat.
    return any(
        message in output
        for message in (
            "AccessDenied",
            "Access Denied",
            "Insufficient permissions to access this path",
        )
    )


class Minio:
    def __init__(
        self,
        commands: Commands,
        config_directory: Path,
        endpoint: str,
        access_key: str,
        secret_key: str,
        trust: bytes,
        *,
        admin_endpoint: str | None = None,
        resolve: str = "",
    ):
        parsed = urlsplit(endpoint)
        admin = urlsplit(admin_endpoint or endpoint)
        require(
            parsed.scheme in {"http", "https"}
            and parsed.netloc
            and not parsed.path
            and not parsed.query
            and not parsed.fragment,
            "MinIO endpoint differs from explicit target",
        )
        require(
            admin.scheme == parsed.scheme
            and admin.hostname == parsed.hostname
            and admin.port
            and not admin.path
            and not admin.query
            and not admin.fragment
            and (
                (admin.geturl() == parsed.geturl() and not resolve)
                or (
                    admin.geturl() != parsed.geturl()
                    and resolve == f"{admin.hostname}:{admin.port}=127.0.0.1"
                )
            ),
            "MinIO administrative forward differs from explicit target",
        )
        require(
            config_directory.is_dir() and config_directory.stat().st_mode & 0o077 == 0,
            "mc configuration directory must be private",
        )
        require(access_key and secret_key, "MinIO administrator credentials are missing")
        require(not os.environ.get("MC_INSECURE"), "insecure MinIO transport rejected")
        self.commands = commands
        self.config_directory = config_directory
        self.endpoint = endpoint
        self.admin_endpoint = admin_endpoint or endpoint
        self.resolve = resolve
        self.access_key = access_key
        self.secret_key = secret_key
        self.trust_data = trust
        if endpoint.startswith("https:"):
            require(bool(trust), "QA MinIO requires an explicitly provisioned CA bundle")

    @classmethod
    @contextmanager
    def create(
        cls,
        commands: Commands,
        endpoint: str,
        access_key: str,
        secret_key: str,
        trust: bytes,
        *,
        admin_endpoint: str | None = None,
        resolve: str = "",
    ):
        with tempfile.TemporaryDirectory(prefix="document-minio-admin-") as directory:
            root = Path(directory)
            root.chmod(0o700)
            if trust:
                ca_directory = root / "certs" / "CAs"
                ca_directory.mkdir(parents=True, mode=0o700)
                certificate = ca_directory / "platform-ca.crt"
                certificate.write_bytes(trust)
                certificate.chmod(0o600)
            yield cls(
                commands,
                root,
                endpoint,
                access_key,
                secret_key,
                trust,
                admin_endpoint=admin_endpoint,
                resolve=resolve,
            )

    def trust(self) -> bytes:
        return self.trust_data

    def mc(self, *args: str, text: str | None = None, missing: tuple[str, ...] = ()) -> str:
        admin = urlsplit(self.admin_endpoint)
        authority = (
            f"{quote(self.access_key, safe='')}:{quote(self.secret_key, safe='')}@{admin.netloc}"
        )
        return self.commands.run(
            [
                os.environ.get("MC", "mc"),
                "--json",
                "--config-dir",
                str(self.config_directory),
                *(("--resolve", self.resolve) if self.resolve else ()),
                *args,
            ],
            text,
            env=child_environment({"MC_HOST_document": f"{admin.scheme}://{authority}"}),
            missing=missing,
        )

    def inspect(self, kind: str = "reader") -> dict:
        require(kind in MINIO_RESOURCES, "unsupported MinIO resource")
        user_name, policy_name, expected_policy = MINIO_RESOURCES[kind]
        bucket = self.mc("stat", "document/policies", missing=("NoSuchBucket",))
        user = self.mc(
            "admin", "user", "info", "document", user_name, missing=("XMinioAdminNoSuchUser",)
        )
        policy = self.mc(
            "admin", "policy", "info", "document", policy_name, missing=("XMinioAdminNoSuchPolicy",)
        )
        bound = False
        if user:
            record = json.loads(user)
            require(
                record.get("policyName", "") in ("", policy_name)
                and record.get("userStatus") == "enabled"
                and not record.get("memberOf", []),
                "foreign/incompatible MinIO user or groups",
            )
            bound = record.get("policyName") == policy_name
        if policy:
            record = json.loads(policy)
            value = record.get("policyInfo", record.get("policy"))
            if isinstance(value, str):
                value = json.loads(value)
            if isinstance(value, dict) and "Policy" in value:
                require(value.get("PolicyName") == policy_name, "foreign policy identity")
                value = value["Policy"]
            require(
                canonical_policy(value) == canonical_policy(expected_policy),
                f"foreign/incompatible MinIO {kind} policy",
            )
        if bucket:
            anonymous = json.loads(self.mc("anonymous", "get-json", "document/policies"))
            require(
                not anonymous.get("policy") and anonymous.get("access", "none") == "none",
                "policies bucket permits anonymous access",
            )
        return {"bucket": bool(bucket), "user": bool(user), "policy": bool(policy), "bound": bound}

    def ensure(self, before: dict, credential: str, kind: str = "reader") -> None:
        require(kind in MINIO_RESOURCES, "unsupported MinIO resource")
        user_name, policy_name, expected_policy = MINIO_RESOURCES[kind]
        with tempfile.TemporaryDirectory(prefix="document-policy-") as directory:
            policy = Path(directory) / "policy.json"
            policy.write_text(json.dumps(expected_policy))
            if not before["bucket"]:
                self.mc("mb", "document/policies")
            if not before["policy"]:
                self.mc("admin", "policy", "create", "document", policy_name, str(policy))
            if not before["user"]:
                self.mc("admin", "user", "add", "document", text=f"{user_name}\n{credential}\n")
            if not before["bound"]:
                self.mc("admin", "policy", "attach", "document", policy_name, "--user", user_name)

    @contextmanager
    def identity(self, credential: str, kind: str = "reader"):
        require(kind in MINIO_RESOURCES, "unsupported MinIO identity")
        user_name = MINIO_RESOURCES[kind][0]
        with Minio.create(
            self.commands,
            self.endpoint,
            user_name,
            credential,
            self.trust(),
            admin_endpoint=self.admin_endpoint,
            resolve=self.resolve,
        ) as identity:
            yield identity

    def reader(self, credential: str):
        return self.identity(credential, "reader")

    def verify(self, credential: str, *, object_probe: bool) -> None:
        with self.reader(credential) as reader:
            reader.mc("stat", "document/policies")
            if object_probe:
                require(
                    os.environ.get("DOCUMENT_RESOURCE_PROBE_KEY") == "2026/02/SYN-362.pdf",
                    "verify requires the separately provisioned synthetic object fixture",
                )
                with tempfile.TemporaryDirectory(prefix="document-object-probe-") as directory:
                    output = Path(directory) / "probe.pdf"
                    stat = json.loads(reader.mc("stat", "document/policies/2026/02/SYN-362.pdf"))
                    require(stat.get("size") == 8, "synthetic object fixture size mismatch")
                    reader.mc("cp", "document/policies/2026/02/SYN-362.pdf", str(output))
                    require(output.read_bytes() == b"%PDF-362", "synthetic object fixture mismatch")
                for args in (
                    ("stat", "document/unrelated-document-probe"),
                    ("admin", "user", "list", "document"),
                ):
                    try:
                        reader.mc(*args)
                    except ResourceError as error:
                        detail = error.__cause__.stdout
                        require(
                            authorization_denied(detail),
                            "MinIO denied-read/admin probe was not an authorization denial",
                        )
                    else:
                        raise ResourceError("MinIO unrelated/admin read unexpectedly allowed")

    def verify_writer(self, credential: str, *, object_probe: bool) -> None:
        with self.identity(credential, "writer") as writer:
            if object_probe:
                key = "document/policies/.document-admin/SYN-363-probe.pdf"
                require(not self.mc("stat", key, missing=("NoSuchKey",)), "writer probe key exists")
                writer.mc("pipe", key, text="%PDF-363")
                try:
                    require(
                        json.loads(self.mc("stat", key)).get("size") == 8, "writer upload failed"
                    )
                finally:
                    self.mc("rm", "--force", key)
            for args in (
                ("stat", "document/policies"),
                ("cat", "document/policies/2026/02/SYN-362.pdf"),
                ("rm", "document/policies/2026/02/SYN-362.pdf"),
                ("admin", "user", "list", "document"),
                ("stat", "document/unrelated-document-probe"),
            ):
                try:
                    writer.mc(*args)
                except ResourceError as error:
                    require(
                        authorization_denied(error.__cause__.stdout),
                        "MinIO writer denial was not an authorization denial",
                    )
                else:
                    raise ResourceError("MinIO writer received forbidden access")


class JSReport:
    def __init__(self, endpoint: str):
        parsed = urlsplit(endpoint)
        require(
            parsed.scheme == "http" and parsed.hostname in {"127.0.0.1", "localhost"},
            "jsreport administration requires a verified loopback forward",
        )
        self.endpoint = endpoint.rstrip("/")

    def request(self, method: str, path: str, payload: dict | None = None) -> dict:
        body = None if payload is None else json.dumps(payload).encode()
        request = Request(
            self.endpoint + path,
            data=body,
            headers={"Accept": "application/json", "Content-Type": "application/json"},
            method=method,
        )
        try:
            with urlopen(request, timeout=10) as response:
                require(response.status in {200, 201}, "unexpected jsreport response")
                data = response.read(262145)
        except OSError as error:
            raise ResourceError("jsreport administration request failed") from error
        require(len(data) <= 262144, "jsreport response exceeds safe bound")
        return json.loads(data) if data else {}

    def inspect(self) -> dict:
        payload = self.request("GET", "/odata/templates?%24filter=name%20eq%20%27POLICY%27")
        templates = payload.get("value", payload if isinstance(payload, list) else [])
        require(isinstance(templates, list) and len(templates) <= 1, "ambiguous POLICY template")
        if not templates:
            return {"template": False}
        template = templates[0]
        require(
            template.get("name") == "POLICY"
            and template.get("engine") == "handlebars"
            and template.get("recipe") == "chrome-pdf"
            and template.get("content", "").encode() == POLICY_TEMPLATE
            and hashlib.sha256(template.get("content", "").encode()).hexdigest()
            == POLICY_TEMPLATE_SHA256,
            "existing POLICY template differs from the accepted definition",
        )
        return {"template": True}

    def ensure(self, state: dict) -> None:
        if not state["template"]:
            self.request(
                "POST",
                "/odata/templates",
                {
                    "name": "POLICY",
                    "content": POLICY_TEMPLATE.decode(),
                    "engine": "handlebars",
                    "recipe": "chrome-pdf",
                },
            )


def inventory(manager: Kubernetes) -> dict:
    # Catalog only; no business rows or PDF bytes enter administrative output.
    require(
        manager.admin(
            "SELECT NOT EXISTS(SELECT FROM pg_database WHERE datname NOT IN ('document','postgres','template0','template1')) AND NOT EXISTS(SELECT FROM pg_database WHERE datname IN ('postgres','template0','template1') AND datdba<>'postgres'::regrole);"
        )
        == "t",
        "foreign databases or maintenance ownership in Document cluster",
    )
    owned = manager.admin(
        "SELECT pg_get_userbyid(datdba)='document' FROM pg_database WHERE datname=current_database();"
    )
    require(owned == "t", "foreign Document database owner")
    query = (SERVICE / "internal/administration/queries/inspect-schema-objects.sql").read_text()
    flags = manager.admin(query).split("|")
    require(
        len(flags) == 4 and flags[3] == "t" and flags[0] == flags[1],
        "foreign/partial public schema",
    )
    if flags[0] == "t":
        require(
            manager.admin(
                (
                    SERVICE / "internal/administration/queries/inspect-document-schema.sql"
                ).read_text()
            )
            == "t",
            "incompatible Document table",
        )
    history_state = "uninitialized"
    if flags[2] == "t":
        require(
            manager.admin(
                (SERVICE / "internal/administration/queries/inspect-history-schema.sql").read_text()
            )
            == "t",
            "foreign history shape",
        )
        history_state = manager.admin(
            (SERVICE / "internal/administration/queries/inspect-history-rows.sql")
            .read_text()
            .replace("$1", "true" if flags[0] == "t" else "false")
        )
        require(
            history_state in {"pending", "version=1", "version=2"}, "inconsistent migration history"
        )
    raw = manager.admin(
        "SELECT coalesce(json_agg(row_to_json(r)),'[]') FROM (SELECT rolname,rolcanlogin,rolsuper,rolcreatedb,rolcreaterole,rolinherit,rolreplication,rolbypassrls FROM pg_roles WHERE rolname IN ('go_document_reader','go_document_migrator','go_document_writer')) r;"
    )
    roles = json.loads(raw)
    for role in roles:
        require({k: role[k] for k in ATTRIBUTES} == ATTRIBUTES, "foreign/elevated Document role")
    memberships = json.loads(
        manager.admin(
            "SELECT coalesce(json_agg(json_build_object('role',r.rolname,'member',m.rolname,'inherit',a.inherit_option,'set',a.set_option,'admin',a.admin_option)),'[]') FROM pg_auth_members a JOIN pg_roles r ON r.oid=a.roleid JOIN pg_roles m ON m.oid=a.member WHERE m.rolname IN ('go_document_reader','go_document_migrator','go_document_writer') OR r.rolname IN ('go_document_reader','go_document_migrator','go_document_writer');"
        )
    )
    require(memberships in ([], [MEMBERSHIP]), "foreign Document role memberships")
    others = manager.admin(
        "SELECT count(*) FROM pg_roles WHERE rolcanlogin AND rolname NOT IN ('postgres','document','go_document_reader','go_document_migrator','go_document_writer','streaming_replica') AND rolname !~ '^pg_';"
    )
    require(others == "0", "unknown database consumers; PUBLIC grants require inspection")
    schemas = manager.admin(
        "SELECT count(*) FROM pg_namespace WHERE nspname NOT IN ('public','document_admin','information_schema') AND nspname !~ '^pg_';"
    )
    require(schemas == "0", "foreign application schema")
    owner_members = manager.admin(
        "SELECT count(*) FROM pg_auth_members WHERE roleid='document'::regrole AND member NOT IN (SELECT oid FROM pg_roles WHERE rolname='go_document_migrator');"
    )
    require(owner_members == "0", "foreign owner role membership")
    require(
        manager.admin(
            "SELECT coalesce((SELECT nspowner='postgres'::regrole FROM pg_namespace WHERE nspname='document_admin'),true) AND NOT EXISTS(SELECT FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='document_admin' AND c.relname NOT IN ('target_identity','target_identity_pkey')) AND NOT EXISTS(SELECT FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname='document_admin');"
        )
        == "t",
        "foreign enrollment schema or objects",
    )
    marker = manager.admin("SELECT to_regclass('document_admin.target_identity') IS NOT NULL;")
    if marker == "t":
        require(
            manager.admin(
                "SELECT c.relowner='postgres'::regrole AND n.nspowner='postgres'::regrole AND c.relkind='r' AND NOT c.relrowsecurity FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.oid='document_admin.target_identity'::regclass;"
            )
            == "t",
            "foreign enrollment owner",
        )
    if any(role["rolname"] == ROLES[0] for role in roles):
        require(
            manager.admin(
                "SELECT NOT has_database_privilege('go_document_reader','postgres','CONNECT') AND NOT has_database_privilege('go_document_reader','template1','CONNECT');"
            )
            == "t",
            "reader can connect to unrelated maintenance databases",
        )
    if any(role["rolname"] == ROLES[2] for role in roles):
        require(
            manager.admin(
                "SELECT NOT has_database_privilege('go_document_writer','postgres','CONNECT') AND NOT has_database_privilege('go_document_writer','template1','CONNECT') AND NOT has_database_privilege('go_document_writer','document','CREATE,TEMPORARY') AND NOT has_schema_privilege('go_document_writer','public','CREATE') AND NOT pg_has_role('go_document_writer','document','MEMBER') AND NOT EXISTS(SELECT FROM pg_class WHERE relowner='go_document_writer'::regrole);"
            )
            == "t",
            "writer owns resources, can assume owner, or has administrative privileges",
        )
        if flags[0] == "t":
            expected_writer = history_state == "version=2"
            writer_grants = (
                "has_table_privilege('go_document_writer','public.policy_document','INSERT') "
                "AND has_sequence_privilege('go_document_writer','public.hibernate_sequence','USAGE')"
                if expected_writer
                else "NOT has_table_privilege('go_document_writer','public.policy_document','INSERT') "
                "AND NOT has_sequence_privilege('go_document_writer','public.hibernate_sequence','USAGE')"
            )
            require(
                manager.admin(
                    "SELECT "
                    + writer_grants
                    + " AND NOT has_table_privilege('go_document_writer','public.policy_document','SELECT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') AND NOT has_any_column_privilege('go_document_writer','public.policy_document','SELECT,UPDATE,REFERENCES') AND NOT has_sequence_privilege('go_document_writer','public.hibernate_sequence','SELECT,UPDATE');"
                )
                == "t",
                "writer grants differ from migration state",
            )
    if any(role["rolname"] == ROLES[0] for role in roles):
        require(
            manager.admin(
                "SELECT NOT has_database_privilege('go_document_reader','document','CREATE,TEMPORARY') AND NOT has_schema_privilege('go_document_reader','public','CREATE') AND NOT EXISTS(SELECT FROM pg_class WHERE relowner='go_document_reader'::regrole);"
            )
            == "t",
            "reader owns resources or has administrative privileges",
        )
        if flags[0] == "t":
            require(
                manager.admin(
                    "SELECT NOT has_table_privilege('go_document_reader','public.policy_document','INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') AND NOT has_any_column_privilege('go_document_reader','public.policy_document','INSERT,UPDATE,REFERENCES') AND NOT has_sequence_privilege('go_document_reader','public.hibernate_sequence','USAGE,SELECT,UPDATE');"
                )
                == "t",
                "reader has forbidden table or sequence access",
            )
    require(
        manager.admin(
            "SELECT NOT EXISTS(SELECT FROM pg_default_acl d,LATERAL aclexplode(d.defaclacl) a WHERE d.defaclnamespace IN (0,'public'::regnamespace) AND d.defaclobjtype IN ('r','S') AND a.grantee IN (0,(SELECT oid FROM pg_roles WHERE rolname='go_document_reader'),(SELECT oid FROM pg_roles WHERE rolname='go_document_writer')));"
        )
        == "t",
        "unexpected PUBLIC/reader default grants",
    )
    if any(role["rolname"] == ROLES[0] for role in roles):
        require(
            manager.admin(
                "SELECT NOT EXISTS(SELECT FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='public' AND c.relname<>'policy_document' AND c.relkind IN ('r','p','v','m','S') AND CASE WHEN c.relkind='S' THEN has_sequence_privilege('go_document_reader',c.oid,'USAGE,SELECT,UPDATE') ELSE has_table_privilege('go_document_reader',c.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') END);"
            )
            == "t",
            "reader can access unrelated objects",
        )
    if any(role["rolname"] == ROLES[2] for role in roles):
        require(
            manager.admin(
                "SELECT NOT EXISTS(SELECT FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='public' AND c.relname NOT IN ('policy_document','hibernate_sequence') AND c.relkind IN ('r','p','v','m','S') AND CASE WHEN c.relkind='S' THEN has_sequence_privilege('go_document_writer',c.oid,'USAGE,SELECT,UPDATE') ELSE has_table_privilege('go_document_writer',c.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') END);"
            )
            == "t",
            "writer can access unrelated objects",
        )
    return {
        "table": flags[0] == "t",
        "history": flags[2] == "t",
        "historyState": history_state,
        "roles": [r["rolname"] for r in roles],
        "memberships": memberships,
    }


def target_document(manager: Kubernetes, instance: str) -> dict:
    return {
        "environment": manager.environment,
        "context": manager.context,
        "dataNamespace": manager.data_ns,
        "serviceNamespace": manager.svc_ns,
        "cluster": manager.cluster,
        "clusterUID": manager.uid,
        "instanceID": instance,
        "database": "document",
        "host": manager.host,
        "disposable": manager.environment == "disposable",
    }


def kafka_trust(manager: Kubernetes) -> tuple[bytes, bool]:
    ca = manager.kafka_ca()
    existing = manager.secret(manager.kafka_ca_secret)
    if existing is not None:
        require(
            set(existing) == {"ca.crt"} and existing["ca.crt"] == ca,
            "Kafka CA Secret shape/trust drift",
        )
    return ca, existing is not None


def inputs(manager: Kubernetes, state: dict, *, create: bool) -> tuple[dict, dict, bytes]:
    stored = manager.secret(manager.target_secret)
    target = (
        json.loads(stored["target.json"]) if stored else target_document(manager, str(uuid.uuid4()))
    )
    require(
        target == target_document(manager, str(target.get("instanceID", ""))),
        "target enrollment drift",
    )
    uuid.UUID(target["instanceID"])
    marker = manager.admin("SELECT to_regclass('document_admin.target_identity') IS NOT NULL;")
    if marker == "t":
        observed = json.loads(
            manager.admin(
                "SELECT row_to_json(t) FROM (SELECT environment,instance_id,cluster_uid FROM document_admin.target_identity WHERE singleton) t;"
            )
        )
        require(
            stored
            and observed
            == {
                "environment": target["environment"],
                "instance_id": target["instanceID"],
                "cluster_uid": target["clusterUID"],
            },
            "foreign platform enrollment",
        )
    require(create or stored, "target enrollment is missing")
    ca = manager.ca()
    credentials = {}
    for role, component in zip(ROLES, ROLE_COMPONENTS, strict=True):
        secret = manager.secret(manager.secret_name(component))
        require(
            role not in state["roles"] or secret is not None,
            "role exists without recoverable Secret; no rotation performed",
        )
        if secret:
            require(
                set(secret) == {"database-url", "ca.crt"} and secret["ca.crt"] == ca,
                "credential Secret shape/trust drift",
            )
            password = password_from_url(role, secret["database-url"].decode(), manager.host)
        else:
            require(create, "credential Secret missing")
            password = secrets.token_hex(32)
        require(len(password) == 64 and password.isalnum(), "credential is not canonical")
        if role in state["roles"]:
            with manager.connection(role, password, ca) as execute:
                require(
                    execute("SELECT current_user;") == role,
                    "existing credential is unusable; no rotation performed",
                )
        credentials[role] = password
    return target, credentials, ca


def verify_reader(execute) -> None:
    execute("SELECT id,policy_number,bytes FROM public.policy_document WHERE false;")
    # Always rolls back even if a forbidden statement unexpectedly succeeds. No sequence calls.
    for statement in (
        "INSERT INTO public.policy_document(id) VALUES(-9223372036854775808)",
        "UPDATE public.policy_document SET bytes=bytes WHERE false",
        "DELETE FROM public.policy_document WHERE false",
        "CREATE TABLE public.document_denied_probe(id integer)",
        "CREATE TEMP TABLE document_denied_probe(id integer)",
        "SELECT * FROM public.hibernate_sequence",
        "SELECT * FROM document_admin.target_identity",
    ):
        literal = "'" + statement.replace("'", "''") + "'"
        result = execute(
            "BEGIN; SET LOCAL lock_timeout='1s'; SET LOCAL statement_timeout='2s'; DO $$ DECLARE s text := '00000'; BEGIN BEGIN EXECUTE "
            + literal
            + "; EXCEPTION WHEN OTHERS THEN GET STACKED DIAGNOSTICS s=RETURNED_SQLSTATE; END; IF s<>'42501' THEN RAISE EXCEPTION 'privilege denial must be 42501'; END IF; END $$; ROLLBACK;"
        )
        require(not result, "unexpected reader probe output")


def verify_writer(execute) -> None:
    require(
        execute(
            "SELECT has_table_privilege(current_user,'public.policy_document','INSERT') AND has_sequence_privilege(current_user,'public.hibernate_sequence','USAGE');"
        )
        == "t",
        "writer lacks required insert/sequence access",
    )
    for statement in (
        "SELECT * FROM public.policy_document",
        "UPDATE public.policy_document SET bytes=bytes WHERE false",
        "DELETE FROM public.policy_document WHERE false",
        "TRUNCATE public.policy_document",
        "CREATE TABLE public.document_denied_probe(id integer)",
        "CREATE TEMP TABLE document_denied_probe(id integer)",
        "SELECT * FROM public.hibernate_sequence",
        "SELECT * FROM public.goose_db_version",
        "SELECT * FROM document_admin.target_identity",
        "SET ROLE document",
    ):
        literal = "'" + statement.replace("'", "''") + "'"
        result = execute(
            "BEGIN; SET LOCAL lock_timeout='1s'; SET LOCAL statement_timeout='2s'; DO $$ DECLARE s text := '00000'; BEGIN BEGIN EXECUTE "
            + literal
            + "; EXCEPTION WHEN OTHERS THEN GET STACKED DIAGNOSTICS s=RETURNED_SQLSTATE; END; IF s<>'42501' THEN RAISE EXCEPTION 'privilege denial must be 42501'; END IF; END $$; ROLLBACK;"
        )
        require(not result, "unexpected writer probe output")


def execute_action(action: str, manager: Kubernetes, minio: Minio, jsreport: JSReport) -> None:
    state = inventory(manager)
    mstates = {kind: minio.inspect(kind) for kind in MINIO_RESOURCES}
    jstate = jsreport.inspect()
    kafka_ca, kafka_trust_present = kafka_trust(manager)
    if action == "inspect":
        print(
            json.dumps(
                {
                    "environment": manager.environment,
                    "postgres": state,
                    "minio": mstates,
                    "jsreport": jstate,
                    "kafka": {"caSecret": kafka_trust_present},
                },
                sort_keys=True,
            )
        )
        return
    if action == "verify":
        require(
            state["table"] and state["historyState"] == "version=2",
            "explicit schema initialization/adoption must precede verification",
        )
        require(kafka_trust_present, "Kafka CA Secret missing")
    target, credentials, ca = inputs(manager, state, create=action == "ensure")
    msecrets = {}
    for kind, (user_name, _policy_name, _policy) in MINIO_RESOURCES.items():
        secret_name = manager.secret_name(f"minio-{kind}")
        secret = manager.secret(secret_name)
        require(
            not mstates[kind]["user"] or secret is not None,
            f"MinIO {kind} user has no recoverable Secret; no rotation performed",
        )
        if secret:
            require(
                set(secret) == {"access-key", "secret-key", "endpoint", "ca.crt"}
                and secret["access-key"] == user_name.encode()
                and secret["endpoint"] == manager.endpoint.encode()
                and secret["ca.crt"] == minio.trust(),
                f"MinIO {kind} credential target drift",
            )
        require(action == "ensure" or secret, f"MinIO {kind} credential Secret missing")
        msecrets[kind] = secret
    if mstates["reader"]["user"] and mstates["reader"]["bound"]:
        minio.verify(msecrets["reader"]["secret-key"].decode(), object_probe=False)
    if mstates["writer"]["user"] and mstates["writer"]["bound"]:
        minio.verify_writer(msecrets["writer"]["secret-key"].decode(), object_probe=False)
    if action == "ensure":
        # Retain pending credentials first: interrupted setup can resume without password rotation.
        manager.put_secret(manager.kafka_ca_secret, {"ca.crt": kafka_ca})
        manager.put_secret(
            manager.target_secret, {"target.json": json.dumps(target, sort_keys=True).encode()}
        )
        for role, component in zip(ROLES, ROLE_COMPONENTS, strict=True):
            manager.put_secret(
                manager.secret_name(component),
                {
                    "database-url": database_url(role, credentials[role], manager.host).encode(),
                    "ca.crt": ca,
                },
            )
        for kind, (user_name, _policy_name, _policy) in MINIO_RESOURCES.items():
            msecrets[kind] = msecrets[kind] or {
                "access-key": user_name.encode(),
                "secret-key": secrets.token_hex(32).encode(),
                "endpoint": manager.endpoint.encode(),
                "ca.crt": minio.trust(),
            }
            manager.put_secret(manager.secret_name(f"minio-{kind}"), msecrets[kind])
        manager.admin(role_sql(credentials, set(state["roles"]), target))
        require(inventory(manager)["memberships"] == [MEMBERSHIP], "role setup verification failed")
        for kind in MINIO_RESOURCES:
            minio.ensure(minio.inspect(kind), msecrets[kind]["secret-key"].decode(), kind)
            require(
                minio.inspect(kind)
                == {"bucket": True, "user": True, "policy": True, "bound": True},
                f"MinIO {kind} setup incomplete; rerun with retained credentials",
            )
        jsreport.ensure(jstate)
        require(jsreport.inspect() == {"template": True}, "POLICY template setup incomplete")
    else:
        for kind in MINIO_RESOURCES:
            require(
                mstates[kind] == {"bucket": True, "user": True, "policy": True, "bound": True},
                f"MinIO {kind} setup incomplete",
            )
        require(jstate == {"template": True}, "POLICY template setup incomplete")
        for role in ROLES:
            with manager.connection(role, credentials[role], ca) as connection:
                require(
                    connection("SELECT current_user;") == role,
                    "effective PostgreSQL login mismatch",
                )
                if role == ROLES[1]:
                    require(
                        connection("SET ROLE document; SELECT current_user;") == "document",
                        "migrator owner membership failed",
                    )
                elif state["table"]:
                    (verify_reader if role == ROLES[0] else verify_writer)(connection)
        minio.verify(msecrets["reader"]["secret-key"].decode(), object_probe=True)
        minio.verify_writer(msecrets["writer"]["secret-key"].decode(), object_probe=True)
    print(f"document-resources: {action} complete for {manager.environment}")


def migration(commands: Commands) -> None:
    binary = Path(os.environ.get("DOCUMENT_MIGRATOR", ""))
    operation = os.environ.get("DOCUMENT_MIGRATION_OPERATION", "")
    require(
        binary.is_absolute() and binary.is_file() and operation in {"migrate", "status", "version"},
        "explicit migrator binary/operation required",
    )
    env = os.environ.get("DOCUMENT_RESOURCE_ENV", "")
    if operation == "migrate":
        require(
            bool(env)
            and os.environ.get("DOCUMENT_MIGRATION_CONFIRM") == f"migrate-{env}-document-schema",
            "schema mutation confirmation missing",
        )
    selected = resource_target(ROOT, "document", os.environ)
    paths = {
        flag: Path(os.environ.get(setting, ""))
        for flag, setting in (
            ("target-file", "DOCUMENT_MIGRATION_TARGET_FILE"),
            ("database-url-file", "DOCUMENT_MIGRATION_URL_FILE"),
            ("ca-file", "DOCUMENT_MIGRATION_CA_FILE"),
        )
    }
    for path in paths.values():
        protected_file(path)
    with (
        migration_database_forward(commands, paths["target-file"], selected) as port,
        local_migration_url(paths["database-url-file"], paths["ca-file"], port) as url,
    ):
        args = [
            str(binary),
            "--operation",
            operation,
            "--environment",
            selected.environment,
            "--context",
            selected.context,
        ]
        effective_paths = {**paths, "database-url-file": url}
        for flag, path in effective_paths.items():
            args += [f"--{flag}", str(path)]
        print(commands.run(args, timeout_cap=180))


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("inspect", "ensure", "verify", "migration"))
    args = parser.parse_args(argv)
    commands = Commands()
    try:
        if args.action == "migration":
            migration(commands)
        else:
            if args.action == "ensure":
                require_resource_confirmation("document", "ensure", os.environ)
            manager = Kubernetes(resource_target(ROOT, "document", os.environ), commands)
            with manager.minio() as minio, manager.jsreport() as jsreport:
                execute_action(args.action, manager, minio, jsreport)
        return 0
    except ResourceError, OSError, ValueError, KeyError, TypeError:
        print(
            "document-resources: operation failed; inspect protected target/partial setup before retry",
            file=sys.stderr,
        )
        return 1


if __name__ == "__main__":
    raise SystemExit(run_cli(main, name="document-resources"))
