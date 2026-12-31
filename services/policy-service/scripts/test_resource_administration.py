"""Focused Policy resource administration guard and recovery tests with fake adapters."""

from __future__ import annotations

import base64
import json
from contextlib import contextmanager

import pytest
import resource_administration as resources

from scripts.python.process_runner import CommandError

CLUSTER_UID = "11111111-1111-4111-8111-111111111111"
CA = b"-----BEGIN CERTIFICATE-----\nsynthetic\n"
KAFKA_CA = b"-----BEGIN CERTIFICATE-----\nsynthetic-kafka\n"


class FakeTarget:
    """A CNPG target whose Secrets and administrator SQL are recorded in memory."""

    environment = "local-dev"
    context = "kind-local-dev-insurance-hub"
    data_ns = "local-dev-all"
    svc_ns = "local-dev-all"
    cluster = "local-dev-postgres-policy"
    cluster_uid = CLUSTER_UID
    hostname = "local-dev-postgres-policy-rw.local-dev-all.svc.cluster.local"
    target_secret = "local-dev-policy-postgres-admin-target"
    kafka_ca_secret = "local-dev-policy-kafka-ca"

    def __init__(self, roles: str = ""):
        self.secrets: dict[str, dict[str, bytes]] = {}
        self.components: dict[str, str] = {}
        self.mutations: list[str] = []
        self.role_statements: list[str] = []
        self.roles = roles
        self.fail_roles = False

    def role_secret(self, role):
        return f"local-dev-policy-postgres-{resources.SECRET_SUFFIX[role]}"

    def get_secret(self, name, namespace):
        assert namespace == self.svc_ns
        return self.secrets.get(name)

    def put_secret(self, name, component, values):
        assert name not in self.secrets
        self.secrets[name] = values
        self.components[name] = component
        self.mutations.append(name)

    def ca(self):
        return CA

    def kafka_ca(self):
        return KAFKA_CA

    def admin(self, sql, *, sensitive=()):
        if sql == resources.BOUNDARY_SQL:
            return "t"
        if sql == resources.ROLES_SQL:
            return self.roles
        if sql == resources.MARKER_PRESENT_SQL:
            return "f"
        assert "CREATE ROLE" in sql or "ALTER ROLE" in sql
        assert set(sensitive) == {
            resources.password_from_url(
                role, self.secrets[self.role_secret(role)]["database-url"].decode(), self.hostname
            )
            for role in resources.ROLES
        }
        self.mutations.append("postgres")
        self.role_statements.append(sql)
        if self.fail_roles:
            raise resources.ResourceError("psql failed; inspect the target safely")
        return ""


@pytest.mark.parametrize(
    "environment, confirmation",
    [("production", ""), ("qa", "wrong"), ("qa", "ensure-local-dev-policy-resources")],
)
def test_ensure_refuses_unconfirmed_target_before_access(monkeypatch, environment, confirmation):
    # given
    monkeypatch.setenv("POLICY_RESOURCE_ENV", environment)
    monkeypatch.setenv("POLICY_RESOURCE_CONFIRM", confirmation)
    monkeypatch.setattr(resources, "Kubernetes", lambda *_: pytest.fail("target accessed"))

    # when / then
    with pytest.raises((resources.ResourceError, ValueError), match="POLICY_RESOURCE_CONFIRM"):
        resources.main(["ensure"])


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
def test_ensure_accepts_its_environment_confirmation_and_selects_the_target(
    monkeypatch, environment
):
    # given
    monkeypatch.setenv("POLICY_RESOURCE_ENV", environment)
    monkeypatch.setenv("POLICY_RESOURCE_CONFIRM", f"ensure-{environment}-policy-resources")

    def selected(*_args):
        raise resources.ResourceError("target selected")

    monkeypatch.setattr(resources, "resource_target", selected)

    # when / then
    with pytest.raises(resources.ResourceError, match="target selected"):
        resources.main(["ensure"])


TARGETS = {
    "local-dev": ("kind-local-dev-insurance-hub", "local-dev-all", "local-dev-all"),
    "qa": ("qa-insurance-hub", "qa-svc", "qa-data"),
}


def operator_inputs(environment):
    context, namespace, data_namespace = TARGETS[environment]
    return {
        "POLICY_RESOURCE_ENV": environment,
        "POLICY_RESOURCE_CONTEXT": context,
        "POLICY_RESOURCE_SVC_NS": namespace,
        "POLICY_RESOURCE_DATA_NS": data_namespace,
    }


@pytest.mark.parametrize(
    ("variable", "value"),
    [
        ("POLICY_RESOURCE_ENV", "production"),
        ("POLICY_RESOURCE_CONTEXT", "kind-local-dev-insurance-hub"),
        ("POLICY_RESOURCE_SVC_NS", "policy-specific-namespace"),
        ("POLICY_RESOURCE_DATA_NS", "qa-svc"),
    ],
)
def test_wrong_coordinates_fail_before_cluster_access(monkeypatch, capsys, variable, value):
    # given
    for key, setting in (operator_inputs("qa") | {variable: value}).items():
        monkeypatch.setenv(key, setting)
    monkeypatch.setattr(resources, "command", lambda *_, **__: pytest.fail("cluster accessed"))

    # when
    result = resources.cli(["inspect"])

    # then
    assert result == 1
    assert variable in capsys.readouterr().err


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
def test_catalog_target_selects_coordinates_and_secret_names(environment):
    # given
    selected = resources.resource_target(resources.ROOT, "policy", operator_inputs(environment))
    target = object.__new__(resources.Kubernetes)

    # when
    target.select(selected)

    # then
    data_namespace = TARGETS[environment][2]
    assert (target.context, target.svc_ns, target.data_ns) == TARGETS[environment]
    assert target.cluster == f"{environment}-postgres-policy"
    assert target.ca_name == f"{environment}-postgres-policy-ca"
    assert target.hostname == f"{environment}-postgres-policy-rw.{data_namespace}.svc.cluster.local"
    assert target.kafka_public_ca_secret == f"{environment}-kafka-cluster-ca-cert"
    assert target.kafka_ca_secret == f"{environment}-policy-kafka-ca"
    assert target.target_secret == f"{environment}-policy-postgres-admin-target"


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
def test_managed_secrets_use_the_service_first_names(environment):
    # given
    target = object.__new__(resources.Kubernetes)
    target.environment = environment

    # when
    names = [target.role_secret(role) for role in resources.ROLES]

    # then
    assert names == [
        f"{environment}-policy-postgres-migrator-creds",
        f"{environment}-policy-postgres-writer-creds",
    ]


def test_ensure_labels_each_managed_secret_with_its_component(monkeypatch):
    # given
    target = FakeTarget()
    monkeypatch.setattr(resources, "verify", lambda _target: None)

    # when
    resources.ensure(target)

    # then
    assert target.components == {
        target.target_secret: "postgres-administration",
        target.kafka_ca_secret: "kafka-trust",
        target.role_secret(resources.MIGRATOR): "postgres-migrator",
        target.role_secret(resources.WRITER): "postgres-writer",
    }


def test_interrupted_ensure_retries_with_published_credentials(monkeypatch):
    # given
    target = FakeTarget()
    target.fail_roles = True
    verified = []
    monkeypatch.setattr(resources, "verify", verified.append)

    # when / then
    with pytest.raises(resources.ResourceError, match="psql failed"):
        resources.ensure(target)
    published = dict(target.secrets)
    assert target.mutations == [
        target.target_secret,
        target.kafka_ca_secret,
        *(target.role_secret(role) for role in resources.ROLES),
        "postgres",
    ]

    # when
    target.fail_roles = False
    resources.ensure(target)

    # then
    assert target.secrets == published
    assert target.role_statements[0] == target.role_statements[1]
    assert verified == [target]
    stored = json.loads(published[target.target_secret]["target.json"])
    assert stored["clusterUID"] == CLUSTER_UID
    assert f"SET LOCAL policy.instance_id = '{stored['instanceID']}'" in target.role_statements[1]


def test_existing_role_without_recoverable_secret_is_refused():
    # given
    target = FakeTarget(roles="go_policy_writer")

    # when / then
    with pytest.raises(resources.ResourceError, match="go_policy_writer exists without"):
        resources.ensure(target)
    assert target.mutations == []


def test_existing_roles_keep_their_passwords():
    # given
    passwords = {role: "synthetic-sensitive-password" for role in resources.ROLES}
    target = {"environment": "local-dev", "instanceID": "x", "clusterUID": CLUSTER_UID}

    # when
    sql = resources.role_sql(passwords, set(resources.ROLES), target)

    # then
    assert "synthetic-sensitive-password" not in sql
    assert "CREATE ROLE" not in sql
    assert all(f"ALTER ROLE {role} LOGIN NOSUPERUSER" in sql for role in resources.ROLES)
    assert "GRANT policy TO go_policy_migrator WITH INHERIT FALSE, SET TRUE" in sql
    assert "TO go_policy_writer" in sql and sql.rstrip().endswith("COMMIT;")


def test_secret_owned_by_another_service_is_refused(monkeypatch):
    # given
    manager = object.__new__(resources.Kubernetes)
    manager.ca_name = "local-dev-postgres-policy-ca"
    manager.kafka_public_ca_secret = "local-dev-kafka-cluster-ca-cert"
    manager.data_ns = "local-dev-all"
    manager.svc_ns = "local-dev-all"
    record = {
        "metadata": {
            "name": "local-dev-policy-postgres-writer-creds",
            "namespace": "local-dev-all",
            "labels": {
                "insurance-hub.io/owner": "pricing",
                "app.kubernetes.io/name": "pricing-api",
            },
        },
        "data": {"ca.crt": base64.b64encode(CA).decode()},
    }
    monkeypatch.setattr(manager, "kubectl", lambda *_, **__: json.dumps(record), raising=False)

    # when / then
    with pytest.raises(resources.ResourceError, match="not owned by Policy"):
        manager.get_secret("local-dev-policy-postgres-writer-creds", "local-dev-all")


def test_cnpg_ca_secret_does_not_require_application_labels(monkeypatch):
    # given
    manager = object.__new__(resources.Kubernetes)
    manager.ca_name = "local-dev-postgres-policy-ca"
    manager.kafka_public_ca_secret = "local-dev-kafka-cluster-ca-cert"
    manager.data_ns = manager.svc_ns = "local-dev-all"
    record = {
        "metadata": {
            "name": manager.ca_name,
            "namespace": manager.data_ns,
        },
        "data": {"ca.crt": base64.b64encode(CA).decode()},
    }
    monkeypatch.setattr(manager, "kubectl", lambda *_, **__: json.dumps(record), raising=False)

    # when
    secret = manager.get_secret(manager.ca_name, manager.data_ns)

    # then
    assert secret == {"ca.crt": CA}


def test_strimzi_public_ca_secret_does_not_require_application_labels(monkeypatch):
    # given
    manager = object.__new__(resources.Kubernetes)
    manager.ca_name = "local-dev-postgres-policy-ca"
    manager.kafka_public_ca_secret = "local-dev-kafka-cluster-ca-cert"
    manager.data_ns = manager.svc_ns = "local-dev-all"
    record = {
        "metadata": {
            "name": manager.kafka_public_ca_secret,
            "namespace": manager.data_ns,
        },
        "data": {
            "ca.crt": base64.b64encode(KAFKA_CA).decode(),
            "ca.p12": base64.b64encode(b"synthetic-pkcs12").decode(),
            "ca.password": base64.b64encode(b"synthetic-password").decode(),
        },
    }
    monkeypatch.setattr(manager, "kubectl", lambda *_, **__: json.dumps(record), raising=False)

    # when
    secret = manager.kafka_ca()

    # then
    assert secret == KAFKA_CA


def test_each_role_query_uses_a_fresh_owned_port_forward(monkeypatch):
    # given
    manager = object.__new__(resources.Kubernetes)
    manager.context = "kind-local-dev-insurance-hub"
    manager.data_ns = "local-dev-all"
    manager.primary = "local-dev-postgres-policy-1"
    manager.hostname = "local-dev-postgres-policy-rw.local-dev-all.svc.cluster.local"
    manager.kubectl_path = "kubectl"
    ports = iter((21001, 21002))
    forwards = []
    commands = []

    class Forward:
        def __init__(self, spec, **_):
            forwards.append(spec)

        def __enter__(self):
            return forwards[-1].local_port

        def __exit__(self, *_):
            return None

    def command(argv, **options):
        commands.append((argv, options))
        return "go_policy_migrator", ""

    monkeypatch.setattr(resources, "loopback_port", lambda: next(ports))
    monkeypatch.setattr(resources, "OwnedPortForward", Forward)
    monkeypatch.setattr(resources, "command", command)

    # when
    with manager.role_connection("go_policy_migrator", "synthetic-password", CA) as execute:
        execute("SELECT current_user;")
        execute("SET ROLE policy; SELECT current_user;")

    # then
    assert [item.local_port for item in forwards] == [21001, 21002]
    assert all(item.resource == "pod/local-dev-postgres-policy-1" for item in forwards)
    assert "port=21001" in commands[0][0][-1]
    assert "port=21002" in commands[1][0][-1]
    assert [item[1]["input_text"] for item in commands] == [
        "SELECT current_user;",
        "SET ROLE policy; SELECT current_user;",
    ]


def test_command_failure_redacts_subprocess_output(monkeypatch, capsys):
    # given
    sentinel = "synthetic-sensitive-value"

    def failure(*_args, **_options):
        raise CommandError("kubectl failed", stdout=sentinel, stderr=sentinel)

    monkeypatch.setattr(resources, "run_command", failure)
    for key, setting in operator_inputs("local-dev").items():
        monkeypatch.setenv(key, setting)
    monkeypatch.setattr(resources, "Kubernetes", lambda _: resources.command(["kubectl"]))

    # when
    result = resources.cli(["inspect"])

    # then
    output = capsys.readouterr()
    assert result == 1
    assert "kubectl failed; inspect the target safely" in output.err
    assert sentinel not in output.out + output.err


def test_verify_requires_permission_denied_sqlstate(monkeypatch):
    # given
    target = FakeTarget()
    target.secrets[target.kafka_ca_secret] = {"ca.crt": KAFKA_CA}
    stored = {role: {"ca.crt": CA} for role in resources.ROLES}
    document = {"environment": "local-dev", "instanceID": "x", "clusterUID": CLUSTER_UID}
    monkeypatch.setattr(
        resources,
        "read_inputs",
        lambda _: (dict.fromkeys(resources.ROLES, "synthetic"), stored, document, True),
    )
    monkeypatch.setattr(resources, "read_marker", lambda _: resources.marker_document(document))
    monkeypatch.setattr(target, "admin", verified_admin(), raising=False)
    monkeypatch.setattr(target, "role_connection", writer_connection(), raising=False)

    # when / then
    with pytest.raises(resources.ResourceError, match="SQLSTATE 42501"):
        resources.verify(target)


def verified_admin(statement_timeout: str = resources.WRITER_STATEMENT_TIMEOUT):
    def admin(sql, **_):
        if sql == resources.MIGRATED_SQL:
            return "f"
        if sql == resources.STATEMENT_TIMEOUT_SQL:
            return statement_timeout
        return "t"

    return admin


def writer_connection(
    session_timeout: str = resources.WRITER_STATEMENT_TIMEOUT, cancel_state: str = "57014"
):
    @contextmanager
    def role_connection(role, *_):
        def connection(sql):
            if sql.startswith("SET ROLE"):
                return "policy", ""
            if "current_user" in sql:
                return role, ""
            if sql == "SHOW statement_timeout;":
                return session_timeout, ""
            if sql == resources.SERVER_CANCEL_SQL:
                return "", f"policy-probe-state:{cancel_state}"
            # The probe reports success instead of the required privilege denial.
            return "", "policy-probe-state:00000"

        yield connection

    return role_connection


def verify_ready_target(monkeypatch):
    target = FakeTarget()
    target.secrets[target.kafka_ca_secret] = {"ca.crt": KAFKA_CA}
    stored = {role: {"ca.crt": CA} for role in resources.ROLES}
    document = {"environment": "local-dev", "instanceID": "x", "clusterUID": CLUSTER_UID}
    monkeypatch.setattr(
        resources,
        "read_inputs",
        lambda _: (dict.fromkeys(resources.ROLES, "synthetic"), stored, document, True),
    )
    monkeypatch.setattr(resources, "read_marker", lambda _: resources.marker_document(document))
    return target


@pytest.mark.parametrize(
    ("role_value", "session_value", "cancel_state", "message"),
    [
        ("missing", "2s", "57014", "writer statement_timeout differs"),
        ("5s", "2s", "57014", "writer statement_timeout differs"),
        ("2s", "0", "57014", "session statement_timeout differs"),
        ("2s", "2s", "00000", "was not cancelled"),
    ],
    ids=["removed", "changed", "not-applied-to-session", "not-enforced"],
)
def test_verify_requires_the_writer_statement_timeout(
    monkeypatch, role_value, session_value, cancel_state, message
):
    # given a writer whose server-side statement bound is missing, wrong or not enforced
    target = verify_ready_target(monkeypatch)
    monkeypatch.setattr(target, "admin", verified_admin(role_value), raising=False)
    monkeypatch.setattr(
        target,
        "role_connection",
        writer_connection(session_value, cancel_state),
        raising=False,
    )

    # when / then
    with pytest.raises(resources.ResourceError, match=message):
        resources.verify(target)


def test_role_sql_sets_the_writer_statement_timeout():
    # given / when
    sql = resources.role_sql(
        dict.fromkeys(resources.ROLES, "synthetic"),
        set(resources.ROLES),
        {"environment": "local-dev", "instanceID": "x", "clusterUID": CLUSTER_UID},
    )

    # then the bound sits between the service's DB_QUERY_TIMEOUT (1s) and REQUEST_TIMEOUT (8s)
    assert f"ALTER ROLE {resources.WRITER} SET statement_timeout = '2s'" in sql
    assert f"ALTER ROLE {resources.MIGRATOR} SET statement_timeout" not in sql


@pytest.mark.parametrize(("state", "migrated"), [("t", True), ("f", False)])
def test_inspect_reports_the_migration_state_without_mutation(monkeypatch, state, migrated):
    # given an enrolled target whose schema the initialization Job has or has not migrated
    target = FakeTarget()
    answers = {
        resources.BOUNDARY_SQL: "t",
        resources.ROLES_SQL: "",
        resources.MARKER_PRESENT_SQL: "f",
        resources.MIGRATED_SQL: state,
        resources.STATEMENT_TIMEOUT_SQL: "2s",
    }
    monkeypatch.setattr(target, "admin", lambda sql, **_: answers[sql], raising=False)

    # when
    report = resources.inspect(target)

    # then
    assert report["migrated"] is migrated
    assert report["statementTimeouts"] == {"go_policy_writer": "2s"}
    assert target.mutations == []
