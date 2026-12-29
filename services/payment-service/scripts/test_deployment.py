"""Payment render, release, target, and disposable deployment checks."""

from __future__ import annotations

import base64
import copy
import json
import os
import shutil
import tempfile
import threading
import uuid
from collections.abc import Iterator
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import pytest
import yaml

# isort: split
from scripts.go.service import release
from scripts.go.service.deployment import DeploymentError, apply

# isort: split
import deployment as payment

QA = Path("k8s/overlays/qa/svc")
SMOKE_LABEL = "insurance-hub.io/payment-disposable"
POSTGRES_IMAGE = (
    "postgres:17.10-alpine@sha256:742f40ea20b9ff2ff31db5458d127452988a2164df9e17441e191f3b72252193"
)


@pytest.fixture
def body_server() -> Iterator[tuple[ThreadingHTTPServer, list[bytes]]]:
    bodies: list[bytes] = [b""]

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self) -> None:
            self.send_response(200)
            self.send_header("Content-Length", str(len(bodies[0])))
            self.end_headers()
            self.wfile.write(bodies[0])

        def log_message(self, *_: object) -> None:
            return

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        yield server, bodies
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=5)


def test_response_reads_an_account_list_larger_than_one_kibibyte(
    body_server: tuple[ThreadingHTTPServer, list[bytes]],
) -> None:
    # given
    server, bodies = body_server
    accounts = [
        {"policyAccountNumber": f"SYN-{index:04d}", "policyNumber": "P"} for index in range(40)
    ]
    bodies[0] = json.dumps(accounts).encode()
    assert len(bodies[0]) > 1024

    # when
    status, body = payment.response(server.server_address[1], "/payment/accounts")

    # then
    assert status == 200
    assert json.loads(body) == accounts


def test_response_rejects_a_body_over_the_read_limit(
    body_server: tuple[ThreadingHTTPServer, list[bytes]],
) -> None:
    # given
    server, bodies = body_server
    bodies[0] = b"[" + b" " * payment.MAX_RESPONSE_BYTES + b"]"

    # when / then
    with pytest.raises(DeploymentError, match="exceeds the read limit"):
        payment.response(server.server_address[1], "/payment/accounts")


def disposable_config_data(serving_data: dict[str, str]) -> dict[str, str]:
    return {
        **serving_data,
        "KAFKA_BROKERS": "local-dev-kafka-kafka-bootstrap.local-dev-all.svc:9093",
        **dict.fromkeys(payment.WORKER_FLAGS, "false"),
    }


def test_disposable_config_disables_both_workers_even_after_transfer() -> None:
    # given
    serving_data = {
        "EVENT_WORKERS_ENABLED": "true",
        "STATEMENT_IMPORTS_ENABLED": "true",
        "KAFKA_BROKERS": "serving.example:9093",
        "MINIO_BUCKET": "payments-import",
    }

    # when
    data = disposable_config_data(serving_data)

    # then
    assert data == {
        "EVENT_WORKERS_ENABLED": "false",
        "STATEMENT_IMPORTS_ENABLED": "false",
        "KAFKA_BROKERS": "local-dev-kafka-kafka-bootstrap.local-dev-all.svc:9093",
        "MINIO_BUCKET": "payments-import",
    }
    assert (
        serving_data["EVENT_WORKERS_ENABLED"] == serving_data["STATEMENT_IMPORTS_ENABLED"] == "true"
    )


def disposable_postgres_resources(target: payment.Target) -> tuple[list[dict], tuple[str, dict]]:
    service = "payment-smoke-postgres"
    password = uuid.uuid4().hex
    with tempfile.TemporaryDirectory() as directory:
        cert = Path(directory) / "tls.crt"
        key = Path(directory) / "tls.key"
        payment.run(
            [
                "openssl",
                "req",
                "-x509",
                "-newkey",
                "rsa:2048",
                "-nodes",
                "-keyout",
                str(key),
                "-out",
                str(cert),
                "-days",
                "1",
                "-subj",
                f"/CN={service}",
                "-addext",
                f"subjectAltName=DNS:{service},DNS:{service}.{target.namespace}.svc",
            ]
        )
        certificate = cert.read_bytes()
        private_key = key.read_bytes()

    def encode(value: bytes) -> str:
        return base64.b64encode(value).decode("ascii")

    app_secret = (
        f"{target.environment}-payment-postgres-writer-creds",
        {
            "database-url": encode(
                (
                    f"postgresql://go_payment_writer:{password}@{service}:5432/payment"
                    "?sslmode=verify-full&sslrootcert=/etc/payment-service/postgres/ca.crt"
                ).encode()
            ),
            "ca.crt": encode(certificate),
        },
    )
    migration = (
        payment.ROOT
        / "services/payment-service/internal/administration/migrations/00001_payment.sql"
    ).read_text()
    fixture = (
        payment.ROOT / "services/payment-service/internal/postgres/testdata/seed-account-reads.sql"
    ).read_text()
    labels = {
        "app.kubernetes.io/name": service,
        SMOKE_LABEL: target.namespace.removeprefix("payment-smoke-"),
    }
    resources = [
        {
            "apiVersion": "v1",
            "kind": "Secret",
            "metadata": {"name": f"{service}-credentials", "namespace": target.namespace},
            "type": "Opaque",
            "data": {"password": encode(password.encode())},
        },
        {
            "apiVersion": "v1",
            "kind": "Secret",
            "metadata": {"name": f"{service}-tls", "namespace": target.namespace},
            "type": "kubernetes.io/tls",
            "data": {"tls.crt": encode(certificate), "tls.key": encode(private_key)},
        },
        {
            "apiVersion": "v1",
            "kind": "ConfigMap",
            "metadata": {"name": f"{service}-init", "namespace": target.namespace},
            "data": {"001-schema.sql": migration, "002-fixture.sql": fixture},
        },
        {
            "apiVersion": "v1",
            "kind": "Service",
            "metadata": {"name": service, "namespace": target.namespace},
            "spec": {
                "selector": labels,
                "ports": [{"name": "postgres", "port": 5432, "targetPort": 5432}],
            },
        },
        {
            "apiVersion": "v1",
            "kind": "Pod",
            "metadata": {"name": service, "namespace": target.namespace, "labels": labels},
            "spec": {
                "restartPolicy": "Never",
                "automountServiceAccountToken": False,
                "enableServiceLinks": False,
                "securityContext": {"fsGroup": 70, "seccompProfile": {"type": "RuntimeDefault"}},
                "containers": [
                    {
                        "name": "postgres",
                        "image": POSTGRES_IMAGE,
                        "args": [
                            "-c",
                            "ssl=on",
                            "-c",
                            "ssl_cert_file=/tls/tls.crt",
                            "-c",
                            "ssl_key_file=/tls/tls.key",
                        ],
                        "ports": [{"name": "postgres", "containerPort": 5432}],
                        "resources": {
                            "requests": {"cpu": "50m", "memory": "128Mi"},
                            "limits": {"cpu": "500m", "memory": "512Mi"},
                        },
                        "env": [
                            {"name": "POSTGRES_DB", "value": "payment"},
                            {"name": "POSTGRES_USER", "value": "go_payment_writer"},
                            {
                                "name": "POSTGRES_PASSWORD",
                                "valueFrom": {
                                    "secretKeyRef": {
                                        "name": f"{service}-credentials",
                                        "key": "password",
                                    }
                                },
                            },
                        ],
                        "readinessProbe": {
                            "exec": {
                                "command": [
                                    "pg_isready",
                                    "-U",
                                    "go_payment_writer",
                                    "-d",
                                    "payment",
                                ]
                            },
                            "periodSeconds": 2,
                            "timeoutSeconds": 2,
                            "failureThreshold": 45,
                        },
                        "volumeMounts": [
                            {"name": "init", "mountPath": "/docker-entrypoint-initdb.d"},
                            {"name": "tls", "mountPath": "/tls", "readOnly": True},
                        ],
                    }
                ],
                "volumes": [
                    {"name": "init", "configMap": {"name": f"{service}-init"}},
                    {
                        "name": "tls",
                        "secret": {"secretName": f"{service}-tls", "defaultMode": 288},
                    },
                ],
            },
        },
    ]
    return resources, app_secret


def test_wrong_target_is_rejected_before_access(monkeypatch: pytest.MonkeyPatch) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "qa")
    monkeypatch.setenv("DEPLOY_CONTEXT", "kind-local-dev-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "qa-svc")
    monkeypatch.setattr(payment, "run", lambda *_args, **_kwargs: pytest.fail("unexpected access"))

    # when / then
    with pytest.raises(DeploymentError, match="coordinates"):
        payment.Target()


def test_disposable_postgres_uses_owned_c04_fixture(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "local-dev")
    monkeypatch.setenv("DEPLOY_CONTEXT", "kind-local-dev-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "local-dev-all")
    target = payment.Target()
    target.namespace = "payment-smoke-0123456789ab"

    def generate_certificate(argv: list[str], **_kwargs: object) -> str:
        Path(argv[argv.index("-out") + 1]).write_text("certificate")
        Path(argv[argv.index("-keyout") + 1]).write_text("private-key")
        return ""

    monkeypatch.setattr(payment, "run", generate_certificate)

    # when
    resources, writer_secret = disposable_postgres_resources(target)

    # then
    assert [resource["kind"] for resource in resources] == [
        "Secret",
        "Secret",
        "ConfigMap",
        "Service",
        "Pod",
    ]
    config = resources[2]["data"]
    assert "CREATE TABLE public.policy_account" in config["001-schema.sql"]
    assert "SYN-ACCOUNT-A" in config["002-fixture.sql"]
    assert writer_secret[0] == "local-dev-payment-postgres-writer-creds"
    database_url = base64.b64decode(writer_secret[1]["database-url"]).decode()
    assert "@payment-smoke-postgres:5432/payment?sslmode=verify-full" in database_url
    assert "local-dev-postgres-payment" not in database_url


@pytest.mark.parametrize(
    "defect",
    [
        "wrong selector",
        "Java Service selector",
        "Java workload selector",
        "extra service port",
        "overbroad ingress",
        "missing caller label",
        "management ingress port",
    ],
)
def test_render_rejects_access_or_selector_defects(defect: str) -> None:
    # given
    items = payment.validate_render("qa", payment.render("qa"))
    caller = items["NetworkPolicy"]["spec"]["ingress"][0]
    if defect == "wrong selector":
        items["Service"]["spec"]["selector"] = {"app.kubernetes.io/name": "other-api"}
    elif defect == "Java Service selector":
        items["Service"]["spec"]["selector"] = {
            "app.kubernetes.io/name": "payment-api-legacy",
            "app.kubernetes.io/component": "api",
        }
    elif defect == "Java workload selector":
        items["NetworkPolicy"]["spec"]["podSelector"]["matchLabels"] = {
            "app.kubernetes.io/name": "payment-api-legacy",
            "app.kubernetes.io/component": "api",
        }
    elif defect == "extra service port":
        items["Service"]["spec"]["ports"].append(
            {"name": "grpc", "port": 9090, "targetPort": "grpc", "protocol": "TCP"}
        )
    elif defect == "overbroad ingress":
        del caller["from"][0]["podSelector"]
    elif defect == "missing caller label":
        del caller["from"][0]["podSelector"]["matchLabels"][payment.BUSINESS_CLIENT_LABEL]
    else:
        caller["ports"].append({"port": payment.PORTS["management"], "protocol": "TCP"})

    # when / then
    with pytest.raises(DeploymentError):
        payment.validate_render("qa", yaml.safe_dump_all(items.values()))


def test_local_egress_rejects_broad_dns() -> None:
    # given
    items = payment.validate_render("local-dev", payment.render("local-dev"))
    dns = items["NetworkPolicy"]["spec"]["egress"][0]
    del dns["to"][0]["podSelector"]

    # when / then
    with pytest.raises(DeploymentError, match="NetworkPolicy"):
        payment.validate_render("local-dev", yaml.safe_dump_all(items.values()))


@pytest.mark.parametrize("defect", ["owner credential", "extra mount", "missing database egress"])
def test_local_render_mounts_only_the_writer_database_path(defect: str) -> None:
    # given
    items = payment.validate_render("local-dev", payment.render("local-dev"))
    pod = items["Deployment"]["spec"]["template"]["spec"]
    if defect == "owner credential":
        pod["volumes"][0]["secret"]["secretName"] = "local-dev-postgres-payment-user-creds"
    elif defect == "extra mount":
        pod["containers"][0]["volumeMounts"].append({"name": "admin", "mountPath": "/admin"})
    else:
        items["NetworkPolicy"]["spec"]["egress"] = [
            rule
            for rule in items["NetworkPolicy"]["spec"]["egress"]
            if rule["ports"] != [{"port": payment.DATABASE_PORT, "protocol": "TCP"}]
        ]

    # when / then
    with pytest.raises(DeploymentError):
        payment.validate_render("local-dev", yaml.safe_dump_all(items.values()))


@pytest.mark.parametrize(
    "environment,pull_policy", [("local-dev", "Never"), ("qa", "IfNotPresent")]
)
def test_render_follows_the_common_conventions(environment: str, pull_policy: str) -> None:
    # given / when
    items = payment.validate_render(environment, payment.render(environment))

    # then
    config_name = items["ConfigMap"]["metadata"]["name"]
    assert config_name.startswith(f"{environment}-payment-config-")
    assert len(config_name) == len(f"{environment}-payment-config-") + 10
    template = items["Deployment"]["spec"]["template"]
    container = template["spec"]["containers"][0]
    assert container["envFrom"] == [{"configMapRef": {"name": config_name}}]
    assert container["imagePullPolicy"] == pull_policy
    assert {
        container[probe]["timeoutSeconds"]
        for probe in ("startupProbe", "livenessProbe", "readinessProbe")
    } == {3}
    assert items["ConfigMap"]["data"]["PROBE_TIMEOUT"] == "2s"
    assert template["metadata"]["labels"]["app.kubernetes.io/part-of"] == "insurance-hub"
    assert template["metadata"]["labels"]["environment"] == environment
    assert items["Deployment"]["spec"]["strategy"] == {"type": "Recreate"}
    management = items["ManagementService"]
    assert management["metadata"]["name"] == f"{environment}-payment-api-management"
    assert management["spec"]["ports"] == [
        {"name": "management", "port": 8081, "targetPort": "management", "protocol": "TCP"}
    ]


@pytest.mark.parametrize(
    "defect",
    [
        "resolved local version",
        "missing template label",
        "management port",
        "fixed ConfigMap name",
        "probe margin",
        "pull policy",
    ],
)
def test_local_render_rejects_common_convention_defects(defect: str) -> None:
    # given
    items = payment.validate_render("local-dev", payment.render("local-dev"))
    deployment = items["Deployment"]
    template = deployment["spec"]["template"]
    container = template["spec"]["containers"][0]
    if defect == "resolved local version":
        items["ConfigMap"]["data"]["SERVICE_VERSION"] = "git-1a2b3c4d5e6f"
        for metadata in (deployment["metadata"], template["metadata"]):
            metadata["labels"][payment.VERSION_LABEL] = "git-1a2b3c4d5e6f"
        container["image"] = "insurance-hub-payment-api:1.0.0-local.1a2b3c4d5e6f"
    elif defect == "missing template label":
        del template["metadata"]["labels"]["app.kubernetes.io/part-of"]
    elif defect == "management port":
        items["ManagementService"]["spec"]["ports"][0]["port"] = 9090
    elif defect == "fixed ConfigMap name":
        items["ConfigMap"]["metadata"]["name"] = "local-dev-payment-config"
        container["envFrom"][0]["configMapRef"]["name"] = "local-dev-payment-config"
    elif defect == "probe margin":
        container["readinessProbe"]["timeoutSeconds"] = 2
    else:
        container["imagePullPolicy"] = "IfNotPresent"

    # when / then
    with pytest.raises(DeploymentError):
        payment.validate_render("local-dev", yaml.safe_dump_all(items.values()))


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
@pytest.mark.parametrize(
    "defect", ["wrong topic", "wrong CA Secret", "namespace-wide Kafka egress"]
)
def test_render_scopes_the_payment_kafka_client(environment: str, defect: str) -> None:
    # given
    items = payment.validate_render(environment, payment.render(environment))
    pod = items["Deployment"]["spec"]["template"]["spec"]
    kafka_egress = next(
        rule
        for rule in items["NetworkPolicy"]["spec"]["egress"]
        if rule["to"][0]
        .get("podSelector", {})
        .get("matchLabels", {})
        .get("strimzi.io/component-type")
        == "kafka"
    )
    if defect == "wrong topic":
        items["ConfigMap"]["data"]["KAFKA_REGISTERED_TOPIC"] = "shared-business-events"
    elif defect == "wrong CA Secret":
        next(volume for volume in pod["volumes"] if volume["name"] == "kafka-ca")["secret"][
            "secretName"
        ] = "unrelated-kafka-ca"
    else:
        del kafka_egress["to"][0]["podSelector"]

    # when / then
    with pytest.raises(DeploymentError):
        payment.validate_render(environment, yaml.safe_dump_all(items.values()))


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
@pytest.mark.parametrize(
    "defect", ["legacy credential", "other tenant egress", "wrong bucket", "QA trust toggled"]
)
def test_render_scopes_the_payment_minio_writer(environment: str, defect: str) -> None:
    # given
    items = payment.validate_render(environment, payment.render(environment))
    container = items["Deployment"]["spec"]["template"]["spec"]["containers"][0]
    data = items["ConfigMap"]["data"]
    minio_egress = next(
        rule
        for rule in items["NetworkPolicy"]["spec"]["egress"]
        if rule["ports"] == [{"port": payment.MINIO_PORT, "protocol": "TCP"}]
    )
    if defect == "legacy credential":
        next(item for item in container["env"] if item["name"] == "MINIO_ACCESS_KEY")["valueFrom"][
            "secretKeyRef"
        ]["name"] = f"{environment}-minio-payment-svc-user-creds"
    elif defect == "other tenant egress":
        minio_egress["to"][0]["namespaceSelector"]["matchLabels"]["kubernetes.io/metadata.name"] = (
            f"{environment}-minio-document"
        )
    elif defect == "wrong bucket":
        data["MINIO_BUCKET"] = "policies"
    elif "MINIO_CA_FILE" in data:
        del data["MINIO_CA_FILE"]
    else:
        data["MINIO_CA_FILE"] = f"{payment.MINIO_CA_DIRECTORY}/ca.crt"

    # when / then
    with pytest.raises(DeploymentError):
        payment.validate_render(environment, yaml.safe_dump_all(items.values()))


@pytest.mark.parametrize("environment,interval", [("local-dev", "3m"), ("qa", "8h")])
def test_render_keeps_statement_schedule_environment_specific(
    environment: str, interval: str
) -> None:
    # given / when
    items = payment.validate_render(environment, payment.render(environment))

    # then
    data = items["ConfigMap"]["data"]
    assert data["STATEMENT_IMPORT_INTERVAL"] == interval


@pytest.mark.parametrize(
    "event,imports,accepted",
    [
        ("true", "false", False),
        (None, "true", False),
        (None, "false", True),
        ("true", "true", True),
    ],
)
def test_render_requires_both_worker_flags_for_transfer(
    event: str | None, imports: str, accepted: bool
) -> None:
    # given
    items = payment.validate_render("qa", payment.render("qa"))
    data = items["ConfigMap"]["data"]
    data["STATEMENT_IMPORTS_ENABLED"] = imports
    if event is None:
        data.pop("EVENT_WORKERS_ENABLED", None)
    else:
        data["EVENT_WORKERS_ENABLED"] = event
    rendered = yaml.safe_dump_all(items.values())

    # when / then
    if not accepted:
        with pytest.raises(DeploymentError, match="worker flags"):
            payment.validate_render("qa", rendered)
    else:
        assert payment.validate_render("qa", rendered) == items


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
def test_service_specific_namespace_is_rejected(
    monkeypatch: pytest.MonkeyPatch, environment: str
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", environment)
    monkeypatch.setenv(
        "DEPLOY_CONTEXT", f"{'kind-' if environment != 'qa' else ''}{environment}-insurance-hub"
    )
    monkeypatch.setenv("DEPLOY_SVC_NS", "payment-specific-namespace")

    # when / then
    with pytest.raises(DeploymentError, match="coordinates"):
        payment.Target()


QA_OWNERSHIP_FILES = (
    "k8s/overlays/qa/svc/kustomization.yaml",
    "k8s/flux/qa/kustomization.yaml",
    "k8s/flux/qa/releases/payment/release.yaml",
)
REGISTRY = "ghcr.io/igor-baiborodine/insurance-hub/payment-api"


def copy_ownership_files(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    for relative in QA_OWNERSHIP_FILES:
        target = tmp_path / relative
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text((payment.ROOT / relative).read_text())
    monkeypatch.setattr(payment, "ROOT", tmp_path)


def test_qa_release_ownership_accepts_the_current_repository_state(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # given
    copy_ownership_files(tmp_path, monkeypatch)

    # when / then
    payment.qa_release_ownership()


@pytest.mark.parametrize(
    ("resource", "message"),
    [
        ("./payment", "must not activate Payment"),
        ("./payment/legacy", "must not include nested Payment resources"),
        ("payment/./legacy", "must not include nested Payment resources"),
    ],
    ids=["go", "legacy", "normalized-legacy"],
)
def test_qa_release_ownership_rejects_shared_activation(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, resource: str, message: str
) -> None:
    # given
    copy_ownership_files(tmp_path, monkeypatch)
    path = tmp_path / "k8s/overlays/qa/svc/kustomization.yaml"
    shared = yaml.safe_load(path.read_text())
    shared["resources"].append(resource)
    path.write_text(yaml.safe_dump(shared))

    # when / then
    with pytest.raises(DeploymentError, match=message):
        payment.qa_release_ownership()


@pytest.mark.parametrize("count", [0, 2], ids=["missing", "duplicate"])
def test_qa_release_ownership_requires_the_bundle_once(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, count: int
) -> None:
    # given
    copy_ownership_files(tmp_path, monkeypatch)
    path = tmp_path / "k8s/flux/qa/kustomization.yaml"
    root = yaml.safe_load(path.read_text())
    root["resources"] = [item for item in root["resources"] if "/payment/" not in item] + [
        "./releases/payment/release.yaml"
    ] * count
    path.write_text(yaml.safe_dump(root))

    # when / then
    with pytest.raises(DeploymentError, match="included exactly once"):
        payment.qa_release_ownership()


def test_qa_release_ownership_rejects_an_api_owner_waiting_for_an_absent_initialization(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # given a bundle whose API owner waits for an initialization owner the bundle does not hold
    copy_ownership_files(tmp_path, monkeypatch)
    path = tmp_path / "k8s/flux/qa/releases/payment/release.yaml"
    documents = list(yaml.safe_load_all(path.read_text()))
    documents[-1]["spec"]["dependsOn"] = [{"name": "qa-payment-init"}]
    path.write_text(yaml.safe_dump_all(documents))

    # when / then
    with pytest.raises(DeploymentError, match="own release initialization"):
        payment.qa_release_ownership()


def pre_initialization_bundle(documents: list[dict]) -> list[dict]:
    """Return a synthetic one-source bundle whose API owner has no initialization prerequisite."""
    [api] = [item for item in documents if item["metadata"]["name"] == "qa-payment-api"]
    [source] = [
        item
        for item in documents
        if item.get("kind") == "GitRepository"
        and item["metadata"]["name"] == api["spec"]["sourceRef"]["name"]
    ]
    api = copy.deepcopy(api)
    api["spec"].pop("dependsOn", None)
    return [copy.deepcopy(source), api]


def api_without_dependency(documents: list[dict]) -> list[dict]:
    for item in documents:
        if item["metadata"]["name"] == "qa-payment-api":
            item["spec"].pop("dependsOn", None)
    return documents


@pytest.mark.parametrize(
    "defect",
    [pre_initialization_bundle, api_without_dependency],
    ids=["pre-initialization-bundle", "initialized-api-without-dependency"],
)
def test_qa_release_ownership_rejects_an_api_owner_without_a_prerequisite(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, defect
) -> None:
    # given a bundle whose API owner does not wait for any initialization
    copy_ownership_files(tmp_path, monkeypatch)
    path = tmp_path / "k8s/flux/qa/releases/payment/release.yaml"
    path.write_text(yaml.safe_dump_all(defect(list(yaml.safe_load_all(path.read_text())))))

    # when / then the API owner must wait for its own release initialization
    with pytest.raises(DeploymentError, match="own release initialization"):
        payment.qa_release_ownership()


@pytest.mark.parametrize("environment", ["local-dev", "qa"])
def test_administration_render_migrates_under_its_egress_policy(environment: str) -> None:
    # given
    text = payment.render_administration(environment)

    # when
    job = payment.validate_administration(environment, text)

    # then the Job runs only the migrator, and its policy allows only DNS and Payment PostgreSQL
    [migrate] = job["spec"]["template"]["spec"]["containers"]
    assert migrate["command"] == ["/payment-migrate"]
    network = next(item for item in yaml.safe_load_all(text) if item.get("kind") == "NetworkPolicy")
    peers = [rule["to"][0]["podSelector"]["matchLabels"] for rule in network["spec"]["egress"]]
    assert peers == [
        {"k8s-app": "kube-dns"},
        {"cnpg.io/cluster": f"{environment}-postgres-payment"},
    ]


def foreign_target(documents: list[dict]) -> None:
    documents[0]["spec"]["template"]["spec"]["volumes"][0]["secret"]["secretName"] = (
        "local-dev-product-postgres-admin-target"
    )


def foreign_database(documents: list[dict]) -> None:
    documents[1]["spec"]["egress"][1]["to"][0]["podSelector"]["matchLabels"] = {
        "cnpg.io/cluster": "local-dev-postgres-product"
    }


def broad_egress(documents: list[dict]) -> None:
    documents[1]["spec"]["egress"].append({"to": [{"namespaceSelector": {}}]})


def unconfigured_image(documents: list[dict]) -> None:
    documents[0]["spec"]["template"]["spec"]["containers"][0]["image"] = (
        "insurance-hub-payment-api:unconfigured"
    )


def missing_policy(documents: list[dict]) -> None:
    documents.pop()


@pytest.mark.parametrize(
    ("defect", "message"),
    [
        (foreign_target, "Secret binding"),
        (foreign_database, "only DNS and the Payment PostgreSQL cluster"),
        (broad_egress, "only DNS and the Payment PostgreSQL cluster"),
        (unconfigured_image, "unconfigured"),
        (missing_policy, "only DNS and the Payment PostgreSQL cluster"),
    ],
    ids=["foreign-target", "foreign-database", "broad-egress", "unconfigured", "no-policy"],
)
def test_administration_render_rejects_access_defects(defect, message: str) -> None:
    # given
    documents = list(yaml.safe_load_all(payment.render_administration("local-dev")))
    assert [item["kind"] for item in documents] == ["Job", "NetworkPolicy"]
    defect(documents)

    # when / then
    with pytest.raises(DeploymentError, match=message):
        payment.validate_administration("local-dev", yaml.safe_dump_all(documents))


MIGRATED_STATE = {
    "accessMatches": True,
    "credentials": {"go_payment_migrator": "present", "go_payment_writer": "present"},
    "databaseCompatible": True,
    "kafkaCA": "matches",
    "marker": "matches",
    "migrated": True,
    "minio": {"bucket": True, "writerSecret": "present"},
    "roles": ["go_payment_migrator", "go_payment_writer"],
    "targetSecret": "present",
    "statementTimeouts": {"go_payment_writer": "2s"},
}


@pytest.mark.parametrize(
    "change",
    [{}, {"migrated": False}, {"marker": "differs"}, {"unexpected": True}],
    ids=["migrated", "unmigrated", "foreign-marker", "unexpected-state"],
)
def test_initialization_completes_only_on_the_migrated_enrolled_target(
    monkeypatch: pytest.MonkeyPatch, change: dict
) -> None:
    # given the read-only resource actions after the Job
    actions: list[str] = []

    def resource_action(_target, action: str) -> str:
        actions.append(action)
        return json.dumps({**MIGRATED_STATE, **change}) if action == "inspect" else "verified"

    monkeypatch.setattr(payment, "resource_action", resource_action)

    # when / then
    if change:
        with pytest.raises(DeploymentError):
            payment.initialization_complete(object())
    else:
        payment.initialization_complete(object())
    assert actions == ["verify", "inspect"]


def test_qa_render_accepts_the_committed_variable_and_pinned_release_forms() -> None:
    # given the committed overlay and the two forms a pinned release renders
    committed = payment.render("qa")
    substituted = committed.replace(payment.RELEASE_VERSION, "git-4079e433eff3")
    pinned = substituted.replace(
        f"{REGISTRY}:git-4079e433eff3", f"{REGISTRY}:1.8.1@sha256:{'e' * 64}"
    )
    placeholder = committed.replace(payment.RELEASE_VERSION, payment.PLACEHOLDER)
    variable_with_release_image = committed.replace(
        f"{REGISTRY}:{payment.RELEASE_VERSION}", f"{REGISTRY}:1.8.1"
    )
    other_version = substituted.replace(
        f"{REGISTRY}:git-4079e433eff3", f"{REGISTRY}:git-aaaaaaaaaaaa"
    )

    # when / then
    assert f"{REGISTRY}:{payment.RELEASE_VERSION}" in committed
    for release_render in (committed, substituted, pinned):
        payment.validate_render("qa", release_render)
    for release_render in (placeholder, other_version, variable_with_release_image):
        with pytest.raises(DeploymentError, match="digest-pinned release"):
            payment.validate_render("qa", release_render)


def test_qa_rendered_uses_the_pinned_release_configuration(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # given a QA status that selects the reviewed digest-pinned release
    revision = "4079e433eff3" + "a" * 28
    image = f"{REGISTRY}:1.8.1@sha256:{'b' * 64}"
    committed = payment.render("qa")
    pinned = Path("/pinned/k8s/overlays/qa/svc/payment")
    calls: list[list[str]] = []
    monkeypatch.setenv("DEPLOY_ENV", "qa")
    monkeypatch.setenv("DEPLOY_CONTEXT", "qa-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "qa-svc")
    monkeypatch.setenv("DEPLOY_IMAGE_SOURCE_REVISION", revision)
    monkeypatch.setenv("DEPLOY_IMAGE_REF", image)
    target = payment.Target()

    def release_render(selected_target: object, render: object) -> str:
        assert selected_target is target
        with monkeypatch.context() as scoped:
            scoped.setattr(payment, "run", lambda arguments: calls.append(arguments) or committed)
            assert render(pinned) == committed
        return committed.replace(payment.RELEASE_VERSION, "git-" + revision[:12])

    monkeypatch.setattr(payment.lifecycle, "release_render", release_render)
    monkeypatch.setattr(payment.lifecycle, "release_image", lambda _target: image)

    # when
    _, items, selected = target.rendered()

    # then the pinned overlay is rendered with Payment's own kustomize call
    assert calls == [[os.environ.get("KUBECTL", "kubectl"), "kustomize", str(pinned)]]
    assert selected == image
    assert items["Deployment"]["spec"]["template"]["spec"]["containers"][0]["image"] == image
    assert items["ConfigMap"]["data"]["SERVICE_VERSION"] == "git-" + revision[:12]
    # and a different reviewed image, a mutable reference or another source is rejected
    monkeypatch.setattr(
        payment.lifecycle, "release_image", lambda _target: image.replace("b" * 64, "c" * 64)
    )
    with pytest.raises(DeploymentError, match="differs from the reviewed"):
        target.rendered()
    monkeypatch.setattr(payment.lifecycle, "release_image", lambda _target: image)
    monkeypatch.setenv("DEPLOY_IMAGE_REF", f"{REGISTRY}:1.8.1")
    with pytest.raises(DeploymentError, match="immutable reviewed QA image"):
        target.rendered()
    monkeypatch.setenv("DEPLOY_IMAGE_REF", image)
    monkeypatch.setenv("DEPLOY_IMAGE_SOURCE_REVISION", "c" * 40)
    with pytest.raises(DeploymentError, match="release version differs"):
        target.rendered()


@pytest.mark.parametrize("revision_matches", [True, False])
def test_qa_image_requires_published_digest_and_matching_oci_labels(
    monkeypatch: pytest.MonkeyPatch, revision_matches: bool
) -> None:
    # given
    revision = "a" * 40
    digest = "sha256:" + "b" * 64
    monkeypatch.setenv("DEPLOY_ENV", "qa")
    monkeypatch.setenv("DEPLOY_CONTEXT", "qa-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "qa-svc")
    monkeypatch.setenv("DEPLOY_IMAGE_SOURCE_REVISION", revision)
    monkeypatch.setenv("DEPLOY_IMAGE_DIGEST", digest)
    target = payment.Target()
    registry = target.record["registryImage"]

    def inspect(arguments: list[str]) -> str:
        assert arguments[1:] == ["image", "inspect", f"{registry}@{digest}"]
        return json.dumps(
            [
                {
                    "RepoDigests": [f"{registry}@{digest}"],
                    "Config": {
                        "Labels": {
                            "org.opencontainers.image.revision": revision
                            if revision_matches
                            else "c" * 40,
                            "org.opencontainers.image.version": "git-" + revision[:12],
                        }
                    },
                }
            ]
        )

    monkeypatch.setattr(payment, "run", inspect)

    # when / then
    if revision_matches:
        assert payment.image_id(target, f"{registry}:1.0.0@{digest}") == digest
    else:
        with pytest.raises(DeploymentError, match="OCI labels"):
            payment.image_id(target, f"{registry}:1.0.0@{digest}")


def test_qa_rejects_desired_state_without_publication_digest(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "qa")
    monkeypatch.setenv("DEPLOY_CONTEXT", "qa-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "qa-svc")
    monkeypatch.setenv("DEPLOY_IMAGE_DIGEST", "sha256:" + "b" * 64)
    target = payment.Target()
    registry = target.record["registryImage"]
    items = payment.validate_render("qa", payment.render("qa"))
    monkeypatch.setattr(payment, "run", lambda *_args, **_kwargs: pytest.fail("unexpected access"))
    items["ConfigMap"]["data"]["SERVICE_VERSION"] = "git-0123456789ab"
    deployment = items["Deployment"]
    template = deployment["spec"]["template"]
    for metadata in (deployment["metadata"], template["metadata"]):
        metadata["labels"][payment.VERSION_LABEL] = "git-0123456789ab"
    template["spec"]["containers"][0]["image"] = f"{registry}:1.0.0"

    # when / then
    with pytest.raises(DeploymentError, match="digest-pinned release"):
        payment.validate_render("qa", yaml.safe_dump_all(items.values()))
    with pytest.raises(DeploymentError, match="not pinned to the publication digest"):
        payment.image_id(target, f"{registry}:1.0.0@sha256:" + "c" * 64)


def test_qa_requires_exact_flux_inventory(monkeypatch: pytest.MonkeyPatch) -> None:
    # given
    revision = "a" * 40
    monkeypatch.setenv("DEPLOY_ENV", "qa")
    monkeypatch.setenv("DEPLOY_CONTEXT", "qa-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "qa-svc")
    monkeypatch.setenv("DEPLOY_SOURCE_REVISION", revision)
    target = payment.Target()
    items = payment.validate_render("qa", payment.render("qa"))
    config_name = items["ConfigMap"]["metadata"]["name"]
    entries = [
        {"id": "qa-svc_qa-payment-api_apps_Deployment", "v": "v1"},
        {"id": "qa-svc_qa-payment-api__Service", "v": "v1"},
        {"id": "qa-svc_qa-payment-api-management__Service", "v": "v1"},
        {"id": "qa-svc_qa-payment-api_networking.k8s.io_NetworkPolicy", "v": "v1"},
        {"id": f"qa-svc_{config_name}__ConfigMap", "v": "v1"},
    ]

    def owner(*args: str) -> dict:
        assert args == ("get", "kustomization", "qa-payment-api", "-n", "flux-system")
        return {
            "status": {
                "conditions": [{"type": "Ready", "status": "True"}],
                "lastAppliedRevision": f"sha1:{revision}",
                "inventory": {"entries": entries},
            }
        }

    monkeypatch.setattr(target, "json", owner)

    # when / then
    target.verify_flux_inventory(items)
    entries.pop()
    with pytest.raises(DeploymentError, match="does not own"):
        target.verify_flux_inventory(items)


def test_release_prepares_the_pinned_bundle(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # given
    source = payment.ROOT
    for relative in ("k8s/apps", "k8s/overlays/qa", "k8s/flux/qa/releases/payment"):
        shutil.copytree(source / relative, tmp_path / relative)
    for relative in (
        "scripts/go/service/catalog.json",
        "services/payment-service/Dockerfile",
        "services/payment-service/internal/administration/migrations/00001_payment.sql",
        "k8s/flux/qa/kustomization.yaml",
    ):
        target = tmp_path / relative
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(source / relative, target)
    repository = "igor-baiborodine/insurance-hub"
    sha = "0123456789ab" + "c" * 28
    bundle = tmp_path / "k8s/flux/qa/releases/payment/release.yaml"
    overlay = tmp_path / QA / "payment/kustomization.yaml"
    before = bundle.read_bytes()
    committed = overlay.read_bytes()
    selection = release.select_service(
        ["services/payment-service/Dockerfile"], tmp_path, repository
    )
    assert selection.service == "payment"
    with pytest.raises(release.ReleaseSelectionError, match="digest"):
        release.prepare_release(tmp_path, "payment", repository, "1.0.0", sha, "unpublished")
    assert bundle.read_bytes() == before

    # when
    paths = release.prepare_release(
        tmp_path, "payment", repository, "1.0.0", sha, "sha256:" + "d" * 64
    )

    # then only the bundle changes: one source, its initialization and the API waiting for it
    assert paths == [bundle]
    assert overlay.read_bytes() == committed
    source_owner, initialize, api = list(yaml.safe_load_all(bundle.read_text()))
    assert source_owner["spec"]["ref"] == {"commit": sha}
    assert initialize["metadata"]["name"].startswith("qa-payment-init-")
    assert initialize["spec"]["path"] == "./k8s/overlays/qa/svc/payment/administration"
    assert initialize["spec"]["sourceRef"]["name"] == source_owner["metadata"]["name"]
    assert initialize["spec"]["images"] == api["spec"]["images"]
    assert api["metadata"]["name"] == "qa-payment-api"
    assert api["spec"]["sourceRef"]["name"] == source_owner["metadata"]["name"]
    assert api["spec"]["dependsOn"] == [{"name": initialize["metadata"]["name"]}]
    assert api["spec"]["path"] == "./k8s/overlays/qa/svc/payment"
    assert api["spec"]["postBuild"]["substitute"] == {"PAYMENT_SERVICE_VERSION": "git-0123456789ab"}
    assert api["spec"]["images"][0]["newTag"] == "1.0.0"
    assert api["spec"]["images"][0]["digest"] == "sha256:" + "d" * 64
    monkeypatch.setattr(payment, "ROOT", tmp_path)
    payment.qa_release_ownership()
    rendered = payment.render("qa").replace(payment.RELEASE_VERSION, "git-0123456789ab")
    items = payment.validate_render("qa", rendered)
    assert items["ConfigMap"]["data"]["SERVICE_VERSION"] == "git-0123456789ab"


def test_denial_cleanup_preserves_primary_error(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "local-dev")
    monkeypatch.setenv("DEPLOY_CONTEXT", "kind-local-dev-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "local-dev-all")
    target = payment.Target()
    reads = iter(({}, {"metadata": {"labels": {}}}))

    def create(*_args: str, **_kwargs: object) -> str:
        raise DeploymentError("probe creation failed")

    monkeypatch.setattr(target, "json", lambda *_args: next(reads))
    monkeypatch.setattr(target, "kubectl", create)

    # when / then
    with pytest.raises(DeploymentError, match="probe creation failed"):
        payment.verify_denial(target, {"status": {"podIP": "192.0.2.10"}})
    assert "cleanup failed: Payment denial probe ownership differs" in capsys.readouterr().err


@pytest.mark.parametrize("denied_output", [True, False])
def test_payment_http_requires_gateway_identity_and_ordinary_denial(
    monkeypatch: pytest.MonkeyPatch, denied_output: bool
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "local-dev")
    monkeypatch.setenv("DEPLOY_CONTEXT", "kind-local-dev-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "local-dev-all")
    target = payment.Target()
    address = "local-dev-payment-api:80"
    probes: list[tuple[str, list[str], dict | None]] = []

    def probe(_target: object, name: str, _description: str, args: list[str], labels=None):
        probes.append((name, args[1:], labels))
        if labels:
            return [
                "Payment account list passed",
                "Payment account detail passed",
                "Payment missing account response passed",
            ]
        verb = "denied" if denied_output else "reached"
        return [f"{verb} {address}"]

    monkeypatch.setattr(payment, "run_probe", probe)

    # when / then
    if denied_output:
        payment.verify_business_access(target)
    else:
        with pytest.raises(DeploymentError, match="unrelated workload reaches Payment HTTP"):
            payment.verify_business_access(target)
    assert probes[0][0] == "payment-gateway-allowed"
    assert probes[0][1][0] == address
    assert probes[0][1][1].startswith("SYN-MISSING-")
    assert probes[0][2] == payment.gateway_selector("local-dev")
    assert probes[1] == ("payment-http-denied", [address], None)


def test_business_http_probe_is_valid_and_sanitized() -> None:
    # when
    payment.run(["sh", "-n"], input_text=payment.BUSINESS_HTTP_PROBE)

    # then
    assert "/payment/accounts/$account" in payment.BUSINESS_HTTP_PROBE
    assert "/payment/accounts/$missing_account" in payment.BUSINESS_HTTP_PROBE
    assert 'echo "$account"' not in payment.BUSINESS_HTTP_PROBE
    assert 'echo "$detail"' not in payment.BUSINESS_HTTP_PROBE


def test_payment_http_rejects_incomplete_gateway_business_reads(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "local-dev")
    monkeypatch.setenv("DEPLOY_CONTEXT", "kind-local-dev-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "local-dev-all")
    target = payment.Target()
    monkeypatch.setattr(
        payment,
        "run_probe",
        lambda *_args, **_kwargs: ["Payment account list passed"],
    )

    # when / then
    with pytest.raises(DeploymentError, match="business HTTP reads"):
        payment.verify_business_access(target)


@pytest.mark.parametrize("management", [True, False])
def test_requested_route_supports_shared_runner_hook(
    monkeypatch: pytest.MonkeyPatch, management: bool
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "local-dev")
    monkeypatch.setenv("DEPLOY_CONTEXT", "kind-local-dev-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "local-dev-all")
    target = payment.Target()
    names = [target.deployment, *([f"{target.deployment}-management"] if management else [])]
    monkeypatch.setattr(
        target,
        "json",
        lambda *_args, **_kwargs: {
            "items": [
                {"metadata": {"name": name}, "spec": {"selector": dict(payment.SELECTOR)}}
                for name in names
            ]
        },
    )
    target.template_labels = dict(payment.SELECTOR)

    # when / then
    payment.check_requested_route(target, required=False)
    if management:
        payment.check_requested_route(target)
    else:
        with pytest.raises(DeploymentError, match="management Services"):
            payment.check_requested_route(target)


def test_denial_probe_waits_for_network_policy_convergence(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "local-dev")
    monkeypatch.setenv("DEPLOY_CONTEXT", "kind-local-dev-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "local-dev-all")
    target = payment.Target()
    created: dict = {}
    deleted: list[str] = []

    def kubectl(*args: str, input_text: str | None = None, **_kwargs: object) -> str:
        if args[0] == "create":
            created.update(json.loads(input_text or "{}"))
        elif args[0] == "delete":
            deleted.append(args[2])
        return "\n".join(f"Payment port {port} denied" for port in payment.PORTS.values())

    def read(*args: str, **_kwargs: object) -> dict:
        if not created or "--ignore-not-found" not in args:
            return {"status": {"phase": "Succeeded"}} if created else {}
        return {"metadata": created["metadata"]}

    monkeypatch.setattr(target, "kubectl", kubectl)
    monkeypatch.setattr(target, "json", read)

    # when
    payment.verify_denial(target, {"status": {"podIP": "192.0.2.10"}})

    # then
    script = created["spec"]["containers"][0]["args"][0]
    assert script.startswith(f"sleep {payment.NETWORK_POLICY_CONVERGENCE_SECONDS}; ")
    assert "Established connection" in script
    assert created["spec"]["containers"][0]["args"][-3:] == ["8080", "9090", "8081"]
    assert deleted == ["payment-access-denied"]


@pytest.mark.parametrize("extra_endpoint", [False, True])
def test_go_service_selects_only_the_ready_go_pod(
    monkeypatch: pytest.MonkeyPatch, extra_endpoint: bool
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "qa")
    monkeypatch.setenv("DEPLOY_CONTEXT", "qa-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "qa-svc")
    target = payment.Target()
    endpoints = [{"conditions": {"ready": True}, "targetRef": {"kind": "Pod", "name": "go-0"}}]
    if extra_endpoint:
        endpoints.append(
            {"conditions": {"ready": True}, "targetRef": {"kind": "Pod", "name": "java-0"}}
        )

    services: list[str] = []

    def read(*args: str, **_kwargs: object) -> dict:
        if args[:2] == ("get", "endpointslices"):
            assert args[2] == "-l"
            services.append(args[3])
            return {"items": [{"endpoints": endpoints}]}
        assert args == ("get", "pod", "go-0")
        return {"metadata": {"labels": payment.SELECTOR}}

    monkeypatch.setattr(target, "json", read)
    go_pod = {"metadata": {"name": "go-0"}}

    # when / then
    if extra_endpoint:
        with pytest.raises(DeploymentError, match="ready endpoints differ"):
            payment.verify_go_service(target, go_pod)
    else:
        payment.verify_go_service(target, go_pod)
        assert services == [
            "kubernetes.io/service-name=qa-payment-api",
            "kubernetes.io/service-name=qa-payment-api-management",
        ]


@pytest.mark.parametrize(
    "upstream,accepted",
    [
        ("http://qa-payment-api.qa-svc.svc.cluster.local:80", True),
        ("http://qa-payment-api-legacy.qa-svc.svc.cluster.local:80", False),
        (None, False),
    ],
)
def test_gateway_render_requires_private_go_upstream(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, upstream: str | None, accepted: bool
) -> None:
    # given
    override = tmp_path / "application.yml"
    services = {} if upstream is None else {"payment-service": {"urls": [upstream]}}
    override.write_text(yaml.safe_dump({"micronaut": {"http": {"services": services}}}))
    monkeypatch.setattr(payment, "GATEWAY_OVERRIDE", str(override))

    # when / then
    if accepted:
        payment.check_gateway_route("qa")
    else:
        with pytest.raises(DeploymentError, match="must select only the private Go Service"):
            payment.check_gateway_route("qa")


@pytest.mark.parametrize(
    "scenario",
    ["database-ready", "database-unverified", "transferred", "stale", "partial", "unreported"],
)
def test_workload_verification_checks_startup_and_database_readiness(
    monkeypatch: pytest.MonkeyPatch, scenario: str
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "local-dev")
    monkeypatch.setenv("DEPLOY_CONTEXT", "kind-local-dev-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "local-dev-all")
    monkeypatch.setenv("DEPLOY_DENIAL_PROBE", "0")
    target = payment.Target()
    target.namespace = "payment-smoke-0123456789ab"
    items = {"ConfigMap": {"data": {"SERVICE_VERSION": "git-0123456789ab"}}}
    transferred = not scenario.startswith("database-")
    if transferred:
        items["ConfigMap"]["data"].update(dict.fromkeys(payment.WORKER_FLAGS, "true"))
    pod = {"metadata": {"name": "go-0", "uid": "uid-0"}}
    started = {
        "msg": "service started",
        "service_name": "payment-service",
        "service_namespace": "insurance-hub",
        "service_version": "git-0123456789ab",
        "service_instance_id": "uid-0",
        "deployment_environment_name": "local-dev",
        "service_implementation": "go",
    }
    if transferred and scenario != "unreported":
        started.update(
            event_workers_enabled=scenario in {"transferred", "partial"},
            statement_imports_enabled=scenario == "transferred",
        )

    class Forward:
        def __init__(self, spec: object, **_kwargs: object) -> None:
            self.port = spec.remote_port

        def __enter__(self) -> int:
            return self.port

        def __exit__(self, *_args: object) -> None:
            return None

    def answer(port: int, path: str, payload: bytes | None = None) -> tuple[int, bytes]:
        if payload:
            return 200, payload
        if path == "/payment/accounts":
            return 200, b"[]"
        return 200, b"live\n" if path == "/livez" else b"ready\n"

    monkeypatch.setattr(target, "live", lambda *_args, **_kwargs: pod)
    ready = {"msg": "payment database ready", "database_role": "go_payment_writer"}
    records = [started] if scenario == "database-unverified" else [started, ready]
    logs = "\n".join(json.dumps(record) for record in records)
    monkeypatch.setattr(target, "kubectl", lambda *_args, **_kwargs: logs)
    monkeypatch.setattr(
        target, "json", lambda *_args, **_kwargs: pytest.fail("unexpected Kubernetes lookup")
    )
    monkeypatch.setattr(payment, "OwnedPortForward", Forward)
    monkeypatch.setattr(payment, "loopback_port", lambda: 12345)
    monkeypatch.setattr(payment, "response", answer)
    monkeypatch.setattr(payment, "verify_direct_rpc", lambda *_args: None)
    gateway: list[str] = []
    go: list[dict] = []
    monkeypatch.setattr(
        payment, "verify_gateway_route", lambda value: gateway.append(value.environment)
    )
    monkeypatch.setattr(payment, "verify_go_service", lambda _target, value: go.append(value))

    if scenario == "database-unverified":
        # when / then
        with pytest.raises(DeploymentError, match="writer database connection"):
            payment.verify_workload(target, items)
        return
    if transferred:
        # when / then
        if scenario == "transferred":
            payment.verify(target, items)
            assert gateway == ["local-dev"]
            assert go == [pod]
        else:
            with pytest.raises(DeploymentError, match="did not start with both workers enabled"):
                payment.verify_workload(target, items)
        return

    # when
    workload = payment.verify_workload(target, items)
    # then
    assert workload == pod
    assert not gateway
    assert not go


@pytest.mark.parametrize(
    "routing", ["missing", "legacy", "environment", "profile", "go", "unlabeled"]
)
def test_gateway_route_requires_effective_go_destination(
    monkeypatch: pytest.MonkeyPatch, routing: str
) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "qa")
    monkeypatch.setenv("DEPLOY_CONTEXT", "qa-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "qa-svc")
    target = payment.Target()
    services = {"product-service": {"urls": ["http://qa-product-api.qa-svc.svc.cluster.local:80"]}}
    if routing == "legacy":
        services["payment-service"] = {"urls": ["http://qa-payment-api-legacy:80"]}
    elif routing != "missing":
        services["payment-service"] = {
            "urls": ["http://qa-payment-api.qa-svc.svc.cluster.local:80"]
        }
    env = [
        {"name": "MICRONAUT_ENVIRONMENTS", "value": "local-dev" if routing == "profile" else "qa"},
        {"name": "MICRONAUT_CONFIG_FILES", "value": "/etc/product-route/application.yml"},
    ]
    if routing == "environment":
        env.append({"name": "MICRONAUT_HTTP_SERVICES_PAYMENT_SERVICE_URLS", "value": "http://x"})
    gateway_pod = {
        "metadata": {
            "labels": {payment.BUSINESS_CLIENT_LABEL: str(routing != "unlabeled").lower()}
        },
        "spec": {
            "containers": [
                {
                    "env": env,
                    "volumeMounts": [
                        {"name": "route", "mountPath": "/etc/product-route", "readOnly": True}
                    ],
                }
            ],
            "volumes": [{"name": "route", "configMap": {"name": "qa-gateway-route"}}],
        },
    }
    override = {"micronaut": {"http": {"services": services}}}

    def endpoints(name: str) -> dict:
        return {
            "items": [
                {
                    "endpoints": [
                        {"conditions": {"ready": True}, "targetRef": {"kind": "Pod", "name": name}}
                    ]
                }
            ]
        }

    def read(*args: str, **_kwargs: object) -> dict:
        if args[:2] == ("get", "endpointslices"):
            assert args[2:] == (
                "-l",
                "kubernetes.io/service-name=qa-agent-portal-gateway-legacy",
            )
            return endpoints("gateway-0")
        if args[:2] == ("get", "configmap"):
            assert args[2] == "qa-gateway-route"
            return {"data": {"application.yml": yaml.safe_dump(override)}}
        assert args == ("get", "pod", "gateway-0")
        return gateway_pod

    monkeypatch.setattr(target, "json", read)

    # when / then
    if routing == "go":
        payment.verify_gateway_route(target)
    else:
        with pytest.raises(DeploymentError, match="Payment upstream"):
            payment.verify_gateway_route(target)


@pytest.mark.parametrize(
    "output",
    [
        "PASS\n",
        json.dumps({"Action": "pass", "Test": payment.DIRECT_RPC_SMOKE}),
        "\n".join(
            json.dumps({"Action": action, "Test": "TestRenamedDirectRPC"})
            for action in ("run", "pass")
        ),
    ],
    ids=["no-json", "missing-run", "renamed"],
)
def test_direct_rpc_smoke_requires_named_test_to_pass(output: str) -> None:
    with pytest.raises(DeploymentError, match="did not execute and pass exactly once"):
        payment.validate_direct_rpc_output(output)


@pytest.mark.parametrize("error, status", [(KeyboardInterrupt, 130), (payment.Terminated, 143)])
def test_cli_signal_exit_status(
    monkeypatch: pytest.MonkeyPatch, error: type[KeyboardInterrupt], status: int
) -> None:
    # given
    def interrupted() -> int:
        raise error

    monkeypatch.setattr(payment, "main", interrupted)

    # when / then
    assert payment.cli() == status


def test_stop_uses_remaining_poll_budget(monkeypatch: pytest.MonkeyPatch) -> None:
    # given
    monkeypatch.setenv("DEPLOY_ENV", "local-dev")
    monkeypatch.setenv("DEPLOY_CONTEXT", "kind-local-dev-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "local-dev-all")
    target = payment.Target()
    time_values = iter((100.0, 185.0))
    monkeypatch.setattr(payment.time, "monotonic", lambda: next(time_values))
    monkeypatch.setattr(target, "live", lambda *_args, **_kwargs: {})
    scale_timeouts: list[float] = []
    poll_timeouts: list[float] = []

    def scale(*_args: str, timeout: float) -> None:
        scale_timeouts.append(timeout)

    def poll(*_args: str, timeout: float) -> dict:
        poll_timeouts.append(timeout)
        return {"metadata": {"generation": 1}, "status": {"observedGeneration": 1}}

    monkeypatch.setattr(target, "kubectl", scale)
    monkeypatch.setattr(target, "json", poll)

    # when
    payment.stop(target, {})

    # then
    assert scale_timeouts == [65]
    assert poll_timeouts == [5]


@pytest.mark.integration
def test_payment_in_owned_disposable_kind_namespace(monkeypatch: pytest.MonkeyPatch) -> None:
    # given

    monkeypatch.setenv("DEPLOY_ENV", "local-dev")
    monkeypatch.setenv("DEPLOY_CONTEXT", "kind-local-dev-insurance-hub")
    monkeypatch.setenv("DEPLOY_SVC_NS", "local-dev-all")
    target = payment.Target()
    require = payment.require
    require(
        target.configuration["kindCluster"] == "local-dev-insurance-hub"
        and target.context == "kind-local-dev-insurance-hub",
        "unexpected disposable cluster",
    )
    image = os.environ.get("DEPLOY_IMAGE_REF", "")
    payment.image_id(target, image)
    require(
        target.configuration["kindCluster"] in payment.run(["kind", "get", "clusters"]).split(),
        "configured Kind cluster is missing",
    )
    _, items, selected = target.rendered()
    require(selected == image, "disposable image differs")
    secrets = []
    for name, keys in (
        (
            f"{target.environment}-payment-minio-writer-creds",
            {"endpoint", "access-key", "secret-key", "ca.crt"},
        ),
        (f"{target.environment}-payment-kafka-ca", {"ca.crt"}),
    ):
        source_secret = target.json("get", "secret", name)
        secret_data = source_secret.get("data")
        require(
            source_secret.get("type") == "Opaque"
            and isinstance(secret_data, dict)
            and set(secret_data) == keys,
            f"disposable smoke requires the exact Payment Secret {name}",
        )
        secrets.append((name, secret_data))
    token = uuid.uuid4().hex[:12]
    target.namespace = f"payment-smoke-{token}"
    namespace = {
        "apiVersion": "v1",
        "kind": "Namespace",
        "metadata": {"name": target.namespace, "labels": {SMOKE_LABEL: token}},
    }
    postgres_resources, writer_secret = disposable_postgres_resources(target)
    secrets.append(writer_secret)
    # The object-store writer and public Kafka CA are copied into the owned namespace. PostgreSQL
    # runs there with the C04 schema and synthetic account fixture. Every resource and credential
    # is removed with the namespace; the Payment workload only performs business reads.
    for item in items.values():
        item["metadata"]["namespace"] = target.namespace
    ingress_peer = items["NetworkPolicy"]["spec"]["ingress"][0]["from"][0]
    ingress_peer["namespaceSelector"]["matchLabels"]["kubernetes.io/metadata.name"] = (
        target.namespace
    )
    items["ConfigMap"]["data"] = disposable_config_data(items["ConfigMap"]["data"])
    database_rule = next(
        rule
        for rule in items["NetworkPolicy"]["spec"]["egress"]
        if rule["ports"] == [{"port": payment.DATABASE_PORT, "protocol": "TCP"}]
    )
    database_rule["to"] = [
        {
            "namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": target.namespace}},
            "podSelector": {"matchLabels": {"app.kubernetes.io/name": "payment-smoke-postgres"}},
        }
    ]

    try:
        # when
        target.kubectl("create", "-f", "-", input_text=json.dumps(namespace))
        for name, data in secrets:
            secret = {
                "apiVersion": "v1",
                "kind": "Secret",
                "metadata": {"name": name, "namespace": target.namespace},
                "type": "Opaque",
                "data": data,
            }
            target.kubectl("create", "-f", "-", input_text=json.dumps(secret))
        for resource in postgres_resources:
            target.kubectl("create", "-f", "-", input_text=json.dumps(resource))
        target.kubectl(
            "wait",
            "--for=condition=Ready",
            "pod/payment-smoke-postgres",
            "--timeout=90s",
            timeout=100,
        )
        payment.run(
            ["kind", "load", "docker-image", image, "--name", target.configuration["kindCluster"]],
            timeout=120,
        )
        apply(target, yaml.safe_dump_all(items.values()), "insurance-hub-payment-smoke")
        payment.rollout(target)

        # then
        monkeypatch.setenv("DEPLOY_DENIAL_PROBE", "0")
        pod = payment.verify_workload(target, items)
        payment.verify_go_service(target, pod)
        payment.verify_denial(target, pod)
        payment.verify_business_access(target)
        payment.stop(target, items)
        assert target.json("get", "deployment", target.deployment)["spec"]["replicas"] == 0
    finally:
        actual = target.json("get", "namespace", target.namespace, "--ignore-not-found")
        if actual:
            require(
                actual["metadata"]["labels"].get(SMOKE_LABEL) == token,
                "disposable namespace ownership differs",
            )
            target.kubectl("delete", "namespace", target.namespace, "--timeout=100s", timeout=110)
            assert not target.json("get", "namespace", target.namespace, "--ignore-not-found")
            print(f"Removed disposable namespace {target.namespace}")
