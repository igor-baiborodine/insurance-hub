"""Focused Document resource guards; no target contact at import or collection."""

from __future__ import annotations

import importlib
import json
import sys
from pathlib import Path

import pytest

# Normal script path import: each owning target selects this service's script directory.
sys.path.insert(0, str(Path(__file__).resolve().parent))
import resource_administration as resources  # noqa: E402


@pytest.mark.parametrize("confirmation", [None, "ensure-local-dev-document-resources"])
def test_confirmation_rejected_before_target_contact(monkeypatch, capsys, confirmation):
    # given
    monkeypatch.setenv("DOCUMENT_RESOURCE_ENV", "qa")
    monkeypatch.delenv("DOCUMENT_RESOURCE_CONFIRM", raising=False)
    if confirmation is not None:
        monkeypatch.setenv("DOCUMENT_RESOURCE_CONFIRM", confirmation)

    def forbidden(*_args):
        raise AssertionError("target contacted without confirmation")

    monkeypatch.setattr(resources, "Kubernetes", forbidden)
    # when
    code = resources.main(["ensure"])
    # then
    assert code == 1
    assert "failed" in capsys.readouterr().err


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
def test_environment_confirmation_reaches_target_selection(monkeypatch, environment):
    # given
    monkeypatch.setenv("DOCUMENT_RESOURCE_ENV", environment)
    monkeypatch.setenv("DOCUMENT_RESOURCE_CONFIRM", f"ensure-{environment}-document-resources")
    selected = []

    def selection(*_args):
        selected.append(environment)
        raise resources.ResourceError("stop after target selection")

    monkeypatch.setattr(resources, "resource_target", selection)

    # when
    code = resources.main(["ensure"])

    # then
    assert code == 1
    assert selected == [environment]


def test_role_sql_preserves_owner_and_existing_credentials():
    # given
    target = {
        "environment": "disposable",
        "instanceID": "00000000-0000-4000-8000-000000000362",
        "clusterUID": "test",
    }
    # when
    sql = resources.role_sql(
        {role: "a" * 64 for role in resources.ROLES}, set(resources.ROLES), target
    )
    # then
    assert "CREATE ROLE" not in sql and "PASSWORD" not in sql
    assert "GRANT document TO go_document_migrator WITH INHERIT FALSE, SET TRUE, ADMIN FALSE" in sql
    assert "nextval" not in sql and "setval" not in sql
    assert "go_document_owner" not in sql


def test_role_sql_sets_the_runtime_statement_timeouts():
    # given
    target = {"environment": "local-dev", "instanceID": "x", "clusterUID": "test"}

    # when
    sql = resources.role_sql({role: "a" * 64 for role in resources.ROLES}, set(), target)

    # then the bound sits between the service's DB_QUERY_TIMEOUT (2s) and REQUEST_TIMEOUT (4s)
    assert "ALTER ROLE go_document_reader SET statement_timeout = '3s'" in sql
    assert "ALTER ROLE go_document_writer SET statement_timeout = '3s'" in sql
    assert "ALTER ROLE go_document_migrator SET statement_timeout" not in sql
    assert sql.index("CREATE ROLE go_document_writer") < sql.index(
        "ALTER ROLE go_document_writer SET statement_timeout"
    )


def test_minio_foreign_policy_rejected_before_writes(tmp_path):
    # given
    tmp_path.chmod(0o700)

    class Fake:
        def run(self, args, text=None, **_kwargs):
            if "stat" in args:
                return "{}"
            if "user" in args:
                return ""
            return json.dumps({"policy": {"Version": "2012-10-17", "Statement": []}})

    minio = resources.Minio(
        Fake(),
        tmp_path,
        "http://localhost:9000",
        "synthetic-admin",
        "synthetic-secret",
        b"",
    )
    # when / then
    with pytest.raises(resources.ResourceError, match="policy"):
        minio.inspect()


def test_minio_admin_uses_exact_kubernetes_secret_and_public_ca():
    # given
    ca = "-----BEGIN CERTIFICATE-----\nsynthetic\n-----END CERTIFICATE-----\n"
    config = "\n".join(
        (
            "export MINIO_ROOT_USER=synthetic-admin",
            "export MINIO_ROOT_PASSWORD='synthetic password value'",
            'export MINIO_PROMETHEUS_AUTH_TYPE="public"',
        )
    )
    manager = object.__new__(resources.Kubernetes)
    manager.environment = "qa"
    manager.minio_ns = "qa-minio-document"
    manager.minio_admin_secret = "qa-minio-document-storage-config"

    def kube(*args, **_kwargs):
        if "secret" in args:
            return json.dumps(
                {
                    "kind": "Secret",
                    "type": "Opaque",
                    "metadata": {
                        "name": manager.minio_admin_secret,
                        "namespace": manager.minio_ns,
                    },
                    "data": {"config.env": resources.base64.b64encode(config.encode()).decode()},
                }
            )
        return json.dumps(
            {
                "kind": "ConfigMap",
                "metadata": {"name": "kube-root-ca.crt", "namespace": manager.minio_ns},
                "data": {"ca.crt": ca},
            }
        )

    manager.kube = kube

    # when
    access_key, secret_key = manager.minio_admin()
    observed_ca = manager.minio_ca()

    # then
    assert access_key == "synthetic-admin"
    assert secret_key == "synthetic password value"
    assert observed_ca == ca.encode()


def test_minio_admin_rejects_foreign_secret_without_exposing_data():
    # given
    sentinel = "synthetic-secret-sentinel-365"
    manager = object.__new__(resources.Kubernetes)
    manager.minio_ns = "qa-minio-document"
    manager.minio_admin_secret = "qa-minio-document-storage-config"
    manager.kube = lambda *_args, **_kwargs: json.dumps(
        {
            "kind": "Secret",
            "type": "Opaque",
            "metadata": {"name": "foreign", "namespace": manager.minio_ns},
            "data": {"config.env": resources.base64.b64encode(sentinel.encode()).decode()},
        }
    )

    # when / then
    with pytest.raises(resources.ResourceError) as observed:
        manager.minio_admin()
    assert sentinel not in str(observed.value)


def test_minio_credentials_use_child_environment_not_arguments(tmp_path):
    # given
    tmp_path.chmod(0o700)
    sentinel = "synthetic secret/sentinel-365"
    calls = []

    class Fake:
        def run(self, args, text=None, env=None, **_kwargs):
            calls.append((args, text, env))
            return "{}"

    minio = resources.Minio(
        Fake(),
        tmp_path,
        "https://minio.qa-minio-document.svc.cluster.local:443",
        "synthetic-admin",
        sentinel,
        b"-----BEGIN CERTIFICATE-----\nsynthetic\n-----END CERTIFICATE-----\n",
        admin_endpoint="https://minio.qa-minio-document.svc.cluster.local:19443",
        resolve="minio.qa-minio-document.svc.cluster.local:19443=127.0.0.1",
    )

    # when
    minio.mc("stat", "document/policies")

    # then
    args, _text, environment = calls[0]
    assert sentinel not in json.dumps(args)
    assert args[4:6] == [
        "--resolve",
        "minio.qa-minio-document.svc.cluster.local:19443=127.0.0.1",
    ]
    assert environment["MC_HOST_document"].startswith("https://synthetic-admin:")
    assert environment["MC_HOST_document"].endswith(
        "@minio.qa-minio-document.svc.cluster.local:19443"
    )
    assert "synthetic%20secret%2Fsentinel-365" in environment["MC_HOST_document"]


def test_minio_rejects_foreign_administrative_forward(tmp_path):
    # given
    tmp_path.chmod(0o700)

    # when / then
    with pytest.raises(resources.ResourceError, match="forward differs"):
        resources.Minio(
            object(),
            tmp_path,
            "https://minio.qa-minio-document.svc.cluster.local:443",
            "synthetic-admin",
            "synthetic-secret-value",
            b"-----BEGIN CERTIFICATE-----\nsynthetic\n-----END CERTIFICATE-----\n",
            admin_endpoint="https://foreign.qa-minio-document.svc.cluster.local:19443",
            resolve="foreign.qa-minio-document.svc.cluster.local:19443=127.0.0.1",
        )
    with pytest.raises(resources.ResourceError, match="forward differs"):
        resources.Minio(
            object(),
            tmp_path,
            "https://minio.qa-minio-document.svc.cluster.local:443",
            "synthetic-admin",
            "synthetic-secret-value",
            b"-----BEGIN CERTIFICATE-----\nsynthetic\n-----END CERTIFICATE-----\n",
            admin_endpoint="https://minio.qa-minio-document.svc.cluster.local:19443",
        )


def test_kubernetes_minio_owns_loopback_forward_and_cleanup(monkeypatch):
    # given
    calls = []
    cleaned = []

    class Socket:
        def __enter__(self):
            return self

        def __exit__(self, *_args):
            return False

        def bind(self, target):
            assert target == ("127.0.0.1", 0)

        def getsockname(self):
            return ("127.0.0.1", 19443)

        def settimeout(self, timeout):
            assert timeout == 0.1

        def connect_ex(self, target):
            assert target == ("127.0.0.1", 19443)
            return 0

    class Process:
        def poll(self):
            return None

    process = Process()

    def popen(args, **kwargs):
        calls.append((args, kwargs))
        return process

    monkeypatch.setattr(resources.socket, "socket", Socket)
    monkeypatch.setattr(resources.subprocess, "Popen", popen)
    monkeypatch.setattr(
        resources,
        "terminate_process_group",
        lambda process, timeout: cleaned.append((process, timeout)) or True,
    )
    manager = object.__new__(resources.Kubernetes)
    manager.commands = object()
    manager.context = "qa-insurance-hub"
    manager.minio_ns = "qa-minio-document"
    manager.endpoint = "https://minio.qa-minio-document.svc.cluster.local:443"
    manager.minio_admin = lambda: ("synthetic-admin", "synthetic-secret-value")
    manager.minio_ca = lambda: (
        b"-----BEGIN CERTIFICATE-----\nsynthetic\n-----END CERTIFICATE-----\n"
    )

    # when
    with pytest.raises(KeyboardInterrupt):
        with manager.minio() as minio:
            observed = (minio.endpoint, minio.admin_endpoint, minio.resolve)
            raise KeyboardInterrupt

    # then
    assert calls[0][0] == [
        "kubectl",
        "--context=qa-insurance-hub",
        "-n",
        "qa-minio-document",
        "port-forward",
        "service/minio",
        "19443:443",
        "--address=127.0.0.1",
    ]
    assert calls[0][1] == {
        "stdout": resources.subprocess.DEVNULL,
        "stderr": resources.subprocess.DEVNULL,
        "start_new_session": True,
    }
    assert observed == (
        manager.endpoint,
        "https://minio.qa-minio-document.svc.cluster.local:19443",
        "minio.qa-minio-document.svc.cluster.local:19443=127.0.0.1",
    )
    assert cleaned == [(process, 5)]


def test_kubernetes_minio_forward_timeout_cleans_up(monkeypatch):
    # given
    cleaned = []

    class Socket:
        def __enter__(self):
            return self

        def __exit__(self, *_args):
            return False

        def bind(self, _target):
            return None

        def getsockname(self):
            return ("127.0.0.1", 19443)

        def settimeout(self, _timeout):
            return None

        def connect_ex(self, _target):
            return 1

    class Process:
        def poll(self):
            return None

    process = Process()
    monkeypatch.setattr(resources.socket, "socket", Socket)
    monkeypatch.setattr(resources.subprocess, "Popen", lambda *_args, **_kwargs: process)
    monkeypatch.setattr(resources.time, "sleep", lambda _timeout: None)
    monkeypatch.setattr(
        resources,
        "terminate_process_group",
        lambda child, timeout: cleaned.append((child, timeout)) or True,
    )
    manager = object.__new__(resources.Kubernetes)
    manager.commands = object()
    manager.context = "qa-insurance-hub"
    manager.minio_ns = "qa-minio-document"
    manager.endpoint = "https://minio.qa-minio-document.svc.cluster.local:443"
    manager.minio_admin = lambda: ("synthetic-admin", "synthetic-secret-value")

    # when / then
    with pytest.raises(resources.ResourceError, match="did not become ready"):
        with manager.minio():
            pytest.fail("unreachable")
    assert cleaned == [(process, 5)]


def test_minio_context_removes_temporary_public_trust():
    # given
    ca = b"-----BEGIN CERTIFICATE-----\nsynthetic\n-----END CERTIFICATE-----\n"

    # when
    with resources.Minio.create(
        object(),
        "https://minio.qa-minio-document.svc.cluster.local:443",
        "synthetic-admin",
        "synthetic-secret-value",
        ca,
    ) as minio:
        directory = minio.config_directory
        certificate = directory / "certs" / "CAs" / "platform-ca.crt"
        observed = certificate.read_bytes()
        mode = certificate.stat().st_mode & 0o777

    # then
    assert observed == ca
    assert mode == 0o600
    assert not directory.exists()


def test_import_has_no_command_effects(monkeypatch):
    # given
    def forbidden(*_args, **_kwargs):
        raise AssertionError("import contacted a target")

    monkeypatch.setattr(resources.subprocess, "Popen", forbidden)
    # when
    module = importlib.reload(resources)
    # then
    assert module.ROLES == (
        "go_document_reader",
        "go_document_migrator",
        "go_document_writer",
    )


def test_writer_definitions_are_exact_and_template_drift_blocks():
    # given
    expected_actions = {
        "s3:PutObject",
        "s3:AbortMultipartUpload",
        "s3:ListMultipartUploadParts",
    }
    jsreport = resources.JSReport("http://127.0.0.1:5488")
    jsreport.request = lambda *_args: {
        "value": [
            {
                "name": "POLICY",
                "content": resources.POLICY_TEMPLATE.decode() + "drift",
                "engine": "handlebars",
                "recipe": "chrome-pdf",
            }
        ]
    }
    # when / then
    statement = resources.WRITER_POLICY["Statement"]
    assert len(statement) == 1
    assert set(statement[0]["Action"]) == expected_actions
    assert statement[0]["Resource"] == ["arn:aws:s3:::policies/*"]
    assert len(resources.POLICY_TEMPLATE) == 183
    assert resources.hashlib.sha256(resources.POLICY_TEMPLATE).hexdigest() == (
        resources.POLICY_TEMPLATE_SHA256
    )
    with pytest.raises(resources.ResourceError, match="differs"):
        jsreport.inspect()


def test_existing_policy_template_is_preserved_without_write():
    # given
    jsreport = resources.JSReport("http://127.0.0.1:5488")
    jsreport.request = lambda *_args: (_ for _ in ()).throw(
        AssertionError("accepted existing template must not be rewritten")
    )
    # when / then
    jsreport.ensure({"template": True})


def test_secret_replay_never_overwrites_credentials():
    # given
    manager = object.__new__(resources.Kubernetes)
    manager.environment = "qa"
    manager.svc_ns = "qa-svc"
    manager.target_secret = "qa-document-postgres-admin-target"
    manager.kafka_ca_secret = "qa-document-kafka-ca"
    manager.secret = lambda _name: {"password": b"original"}

    def forbidden(*_args, **_kwargs):
        raise AssertionError("existing Secret must not be rewritten")

    manager.kube = forbidden
    # when
    manager.put_secret(manager.secret_name("reader"), {"password": b"original"})
    # then
    with pytest.raises(resources.ResourceError, match="no credential rotation"):
        manager.put_secret(manager.secret_name("reader"), {"password": b"replacement"})


def test_kafka_ca_uses_exact_strimzi_source_identity():
    # given
    ca = b"-----BEGIN CERTIFICATE-----\nsynthetic\n-----END CERTIFICATE-----\n"
    manager = object.__new__(resources.Kubernetes)
    manager.data_ns = "qa-data"
    manager.kafka_cluster = "qa-kafka"
    manager.kafka_source_secret = "qa-kafka-cluster-ca-cert"
    record = {
        "metadata": {
            "name": manager.kafka_source_secret,
            "namespace": manager.data_ns,
            "labels": {"strimzi.io/cluster": manager.kafka_cluster},
        },
        "data": {"ca.crt": resources.base64.b64encode(ca).decode()},
    }
    manager.kube = lambda *_args: json.dumps(record)

    # when
    observed = manager.kafka_ca()

    # then
    assert observed == ca
    record["metadata"]["labels"]["strimzi.io/cluster"] = "foreign-kafka"
    with pytest.raises(resources.ResourceError, match="source identity"):
        manager.kafka_ca()


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
def test_managed_secrets_use_the_service_first_names_and_components(environment):
    # given
    manager = object.__new__(resources.Kubernetes)
    manager.environment = environment
    manager.target_secret = f"{environment}-document-postgres-admin-target"
    manager.kafka_ca_secret = f"{environment}-document-kafka-ca"

    # when
    components = manager.secret_components()

    # then
    assert components == {
        f"{environment}-document-postgres-admin-target": "postgres-administration",
        f"{environment}-document-kafka-ca": "kafka-trust",
        f"{environment}-document-postgres-reader-creds": "postgres-reader",
        f"{environment}-document-postgres-migrator-creds": "postgres-migrator",
        f"{environment}-document-postgres-writer-creds": "postgres-writer",
        f"{environment}-document-minio-reader-creds": "minio-reader",
        f"{environment}-document-minio-writer-creds": "minio-writer",
    }


def test_credential_password_is_recovered_only_from_its_canonical_url():
    # given
    host = "qa-postgres-document-rw.qa-data.svc.cluster.local"
    role = resources.ROLES[0]
    url = resources.database_url(role, "a" * 64, host)

    # when / then
    assert resources.password_from_url(role, url, host) == "a" * 64
    with pytest.raises(resources.ResourceError, match="credential URL drift"):
        resources.password_from_url(role, url.replace(":5432/", ":5433/"), host)


def test_kafka_trust_rejects_drift_and_creates_only_owned_secret():
    # given
    ca = b"-----BEGIN CERTIFICATE-----\nsynthetic\n-----END CERTIFICATE-----\n"
    manager = object.__new__(resources.Kubernetes)
    manager.environment = "qa"
    manager.svc_ns = "qa-svc"
    manager.target_secret = "qa-document-postgres-admin-target"
    manager.kafka_ca_secret = "qa-document-kafka-ca"
    manager.kafka_ca = lambda: ca
    manager.secret = lambda _name: None
    created = []
    manager.kube = lambda *args, text=None: created.append((args, text)) or ""

    # when
    observed, present = resources.kafka_trust(manager)
    manager.put_secret(manager.kafka_ca_secret, {"ca.crt": observed})

    # then
    assert not present
    payload = json.loads(created[0][1])
    assert payload["metadata"] == {
        "name": "qa-document-kafka-ca",
        "namespace": "qa-svc",
        "labels": {
            "app.kubernetes.io/name": "document-api",
            "app.kubernetes.io/component": "kafka-trust",
            "insurance-hub.io/owner": "document",
        },
    }
    assert resources.base64.b64decode(payload["data"]["ca.crt"]) == ca
    manager.secret = lambda _name: {"ca.crt": b"different-ca"}
    with pytest.raises(resources.ResourceError, match="trust drift"):
        resources.kafka_trust(manager)


TARGETS = {
    "local-dev": ("kind-local-dev-insurance-hub", "local-dev-all", "local-dev-all"),
    "qa": ("qa-insurance-hub", "qa-svc", "qa-data"),
}


def operator_inputs(environment: str) -> dict[str, str]:
    context, namespace, data_namespace = TARGETS[environment]
    return {
        "DOCUMENT_RESOURCE_ENV": environment,
        "DOCUMENT_RESOURCE_CONTEXT": context,
        "DOCUMENT_RESOURCE_SVC_NS": namespace,
        "DOCUMENT_RESOURCE_DATA_NS": data_namespace,
    }


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
def test_catalog_target_selects_coordinates_and_secret_names(environment):
    # given
    selected = resources.resource_target(resources.ROOT, "document", operator_inputs(environment))
    manager = object.__new__(resources.Kubernetes)

    # when
    manager.select(selected)

    # then
    data_namespace = TARGETS[environment][2]
    assert (manager.context, manager.svc_ns, manager.data_ns) == (
        TARGETS[environment][0],
        TARGETS[environment][1],
        data_namespace,
    )
    assert manager.cluster == f"{environment}-postgres-document"
    assert manager.host == f"{environment}-postgres-document-rw.{data_namespace}.svc.cluster.local"
    assert manager.minio_ns == manager.minio_tenant == f"{environment}-minio-document"
    assert manager.endpoint == (
        "https://minio.qa-minio-document.svc.cluster.local:443"
        if environment == "qa"
        else "http://minio.local-dev-minio-document.svc.cluster.local:80"
    )
    assert manager.jsreport_service == f"{environment}-jsreport"
    assert manager.kafka_source_secret == f"{environment}-kafka-cluster-ca-cert"
    assert manager.kafka_ca_secret == f"{environment}-document-kafka-ca"
    assert manager.target_secret == f"{environment}-document-postgres-admin-target"
    assert manager.secret_name("writer") == f"{environment}-document-postgres-writer-creds"
    assert manager.secret_name("minio-reader") == f"{environment}-document-minio-reader-creds"


@pytest.mark.parametrize(
    ("variable", "value"),
    [
        ("DOCUMENT_RESOURCE_ENV", "staging"),
        ("DOCUMENT_RESOURCE_CONTEXT", "kind-local-dev-insurance-hub"),
        ("DOCUMENT_RESOURCE_SVC_NS", "qa-data"),
        ("DOCUMENT_RESOURCE_DATA_NS", "qa-svc"),
    ],
)
def test_wrong_explicit_target_rejected_before_contact(monkeypatch, variable, value):
    # given
    for name, setting in (operator_inputs("qa") | {variable: value}).items():
        monkeypatch.setenv(name, setting)

    def forbidden(*_args):
        raise AssertionError("wrong target contacted")

    monkeypatch.setattr(resources, "Kubernetes", forbidden)

    # when / then
    with pytest.raises(ValueError, match=variable):
        resources.resource_target(resources.ROOT, "document", resources.os.environ)
    assert resources.main(["inspect"]) == 1


@pytest.mark.parametrize(
    ("table", "history_state", "probed"),
    [
        (False, "uninitialized", []),
        (True, "uninitialized", []),
        (True, "version=2", ["reader", "writer"]),
    ],
    ids=["fresh", "compatible-adoption", "migrated"],
)
def test_verify_probes_tables_only_after_migration(monkeypatch, table, history_state, probed):
    # given an enrolled target before or after its initialization Job
    state = {"table": table, "historyState": history_state, "roles": [], **BOUNDED_RUNTIME}
    probes: list[str] = []
    patch_verify_target(monkeypatch, state)
    monkeypatch.setattr(resources, "verify_reader", lambda _connection: probes.append("reader"))
    monkeypatch.setattr(resources, "verify_writer", lambda _connection: probes.append("writer"))

    # when
    resources.execute_action("verify", VerifyManager(), VerifyMinio(), VerifyJSReport())

    # then the logins and the owner role are checked, and the tables only once migrated
    assert probes == probed


BOUNDED_RUNTIME = {
    "statementTimeouts": {"go_document_reader": "3s", "go_document_writer": "3s"},
}


class VerifyManager:
    environment = "local-dev"
    endpoint = "http://minio"

    def __init__(self, session_timeout="3s", cancel_output=""):
        self.session_timeout = session_timeout
        self.cancel_output = cancel_output
        self.sessions: list[str] = []

    def secret_name(self, component):
        return component

    def secret(self, name):
        kind = name.removeprefix("minio-")
        return {
            "access-key": resources.MINIO_RESOURCES[kind][0].encode(),
            "secret-key": b"synthetic",
            "endpoint": b"http://minio",
            "ca.crt": b"ca",
        }

    def connection(self, role, _password, _ca):
        manager = self

        class Connection:
            def __enter__(self):
                def execute(sql):
                    if sql == "SHOW statement_timeout;":
                        manager.sessions.append(role)
                        return manager.session_timeout
                    if sql == resources.SERVER_CANCEL_SQL:
                        return manager.cancel_output
                    return "document" if "SET ROLE" in sql else role

                return execute

            def __exit__(self, *_args):
                return False

        return Connection()


class VerifyMinio:
    def inspect(self, _kind):
        return {"bucket": True, "user": True, "policy": True, "bound": True}

    def trust(self):
        return b"ca"

    def verify(self, *_args, **_kwargs):
        pass

    def verify_writer(self, *_args, **_kwargs):
        pass


class VerifyJSReport:
    def inspect(self):
        return {"template": True}


def patch_verify_target(monkeypatch, state):
    monkeypatch.setattr(resources, "inventory", lambda _manager: state)
    monkeypatch.setattr(resources, "kafka_trust", lambda _manager: (b"ca", True))
    monkeypatch.setattr(
        resources,
        "inputs",
        lambda *_args, **_kwargs: ({}, dict.fromkeys(resources.ROLES, "synthetic"), b"ca"),
    )


def test_verify_checks_the_runtime_sessions_statement_timeout(monkeypatch):
    # given a migrated target whose runtime roles carry the bound
    state = {"table": True, "historyState": "version=2", "roles": [], **BOUNDED_RUNTIME}
    patch_verify_target(monkeypatch, state)
    monkeypatch.setattr(resources, "verify_reader", lambda _connection: None)
    monkeypatch.setattr(resources, "verify_writer", lambda _connection: None)
    manager = VerifyManager()

    # when
    resources.execute_action("verify", manager, VerifyMinio(), VerifyJSReport())

    # then only the reader and writer sessions are checked; the migrator has the Job deadline
    assert manager.sessions == ["go_document_reader", "go_document_writer"]


@pytest.mark.parametrize(
    ("timeouts", "session", "cancel_output", "message"),
    [
        ({"go_document_reader": "missing", "go_document_writer": "3s"}, "3s", "", "differs"),
        ({"go_document_reader": "3s", "go_document_writer": "5s"}, "3s", "", "differs"),
        (BOUNDED_RUNTIME["statementTimeouts"], "0", "", "session statement_timeout differs"),
        (BOUNDED_RUNTIME["statementTimeouts"], "3s", "NOTICE", "unexpected statement_timeout"),
    ],
    ids=["removed", "changed", "not-applied-to-session", "not-enforced"],
)
def test_verify_requires_the_runtime_statement_timeouts(
    monkeypatch, timeouts, session, cancel_output, message
):
    # given a runtime role whose server-side statement bound is missing, wrong or not enforced
    state = {"table": True, "historyState": "version=2", "roles": [], "statementTimeouts": timeouts}
    patch_verify_target(monkeypatch, state)
    monkeypatch.setattr(resources, "verify_reader", lambda _connection: None)
    monkeypatch.setattr(resources, "verify_writer", lambda _connection: None)

    # when / then
    with pytest.raises(resources.ResourceError, match=message):
        resources.execute_action(
            "verify", VerifyManager(session, cancel_output), VerifyMinio(), VerifyJSReport()
        )


def test_failed_child_cannot_leak_input(monkeypatch, capsys):
    # given
    sentinel = "synthetic-secret-sentinel-362"

    def failure(*_args, **_kwargs):
        raise resources.CommandError("failed", stdout=sentinel, stderr=sentinel)

    monkeypatch.setattr(resources, "run_command", failure)
    # when / then
    with pytest.raises(resources.ResourceError) as observed:
        resources.Commands().run(["synthetic-command"], text=sentinel)
    assert sentinel not in str(observed.value)
    assert sentinel not in capsys.readouterr().out


def test_unavailable_dependency_is_not_missing_resource(monkeypatch):
    # given
    def failure(*_args, **_kwargs):
        raise resources.CommandError(
            "unavailable", stdout='{"error":{"cause":{"message":"connection refused"}}}'
        )

    monkeypatch.setattr(resources, "run_command", failure)
    # when / then
    with pytest.raises(resources.ResourceError):
        resources.Commands().run(["synthetic-mc"], missing=("NoSuchBucket",))


def test_expected_missing_object_without_code_is_accepted(monkeypatch):
    # given
    output = json.dumps(
        {
            "status": "error",
            "error": {
                "message": "Unable to stat `document/policies/probe.pdf`.",
                "cause": {"message": "Object does not exist", "error": {}},
            },
        }
    )

    def missing_object(*_args, **_kwargs):
        raise resources.CommandError("missing", stdout=output)

    monkeypatch.setattr(resources, "run_command", missing_object)

    # when
    result = resources.Commands().run(["synthetic-mc"], missing=("NoSuchKey",))

    # then
    assert result == ""
