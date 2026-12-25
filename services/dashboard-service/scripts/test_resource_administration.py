"""Ordinary Dashboard registration guards; unit tests never contact a cluster."""

from __future__ import annotations

import base64
import json
import os
from types import SimpleNamespace
from unittest.mock import Mock, call, patch

import pytest
import resource_administration as administration
from scripts.python.process_runner import CommandError


def environment(name: str = "local-dev") -> dict[str, str]:
    local = name == "local-dev"
    return {
        "DEPLOY_ENV": name,
        "DEPLOY_CONTEXT": "kind-local-dev-insurance-hub" if local else "qa-insurance-hub",
        "DEPLOY_SVC_NS": "local-dev-all" if local else "qa-svc",
        "DEPLOY_DATA_NS": "local-dev-all" if local else "qa-data",
    }


def record() -> dict[str, object]:
    return {
        "environments": ["local-dev", "qa"],
        "registrationAdministration": {
            "owner": "dashboard",
            "asset": "services/dashboard-service/internal/administration/registration.json",
            "index": "policy_stats",
            "readerRole": "go_dashboard_reader",
            "readerUser": "go_dashboard_reader",
            "writerRole": "go_dashboard_writer",
            "writerUser": "go_dashboard_writer",
            "registeredTopic": "policy-registered",
            "consumerGroup": "dashboard-service",
        },
    }


def target(name: str = "local-dev") -> dict[str, object]:
    local = name == "local-dev"
    prefix = name
    common = {
        "service": f"{prefix}-elasticsearch-es-http",
        "adminSecret": f"{prefix}-elasticsearch-es-elastic-user",
        "publicCASecret": "" if local else "qa-elasticsearch-es-http-certs-public",
        "serverName": "" if local else "qa-elasticsearch-es-http.qa-data.svc",
        "kafkaCluster": f"{prefix}-kafka",
        "kafkaBootstrap": (
            "local-dev-kafka-kafka-bootstrap:9093"
            if local
            else "qa-kafka-kafka-bootstrap.qa-data.svc:9093"
        ),
        "kafkaPublicCASecret": f"{prefix}-kafka-cluster-ca-cert",
        "kafkaReplicas": 1 if local else 3,
    }
    return {
        "context": "kind-local-dev-insurance-hub" if local else "qa-insurance-hub",
        "namespace": "local-dev-all" if local else "qa-svc",
        "dataNamespace": "local-dev-all" if local else "qa-data",
        "registrationAdministration": common
        | {
            "readerSecret": f"{prefix}-dashboard-elasticsearch-reader-creds",
            "writerSecret": f"{prefix}-dashboard-elasticsearch-writer-creds",
            "kafkaWorkloadCASecret": f"{prefix}-dashboard-kafka-ca",
            "elasticsearchCASecret": "" if local else "qa-dashboard-elasticsearch-ca",
        },
    }


@pytest.mark.parametrize("name", ["local-dev", "qa"])
def test_target_selects_only_ordinary_registration_secrets(name: str) -> None:
    with (
        patch.dict(os.environ, environment(name), clear=True),
        patch.object(administration, "service_record", return_value=record()),
        patch.object(administration, "target_record", return_value=target(name)),
    ):
        selected = administration.Target()
    assert selected.reader_secret == f"{name}-dashboard-elasticsearch-reader-creds"
    assert selected.writer_secret == f"{name}-dashboard-elasticsearch-writer-creds"
    assert selected.kafka_ca_secret == f"{name}-dashboard-kafka-ca"
    assert selected.elasticsearch_ca_secret == (
        "" if name == "local-dev" else "qa-dashboard-elasticsearch-ca"
    )


@pytest.mark.parametrize("name", ["local-dev", "qa"])
def test_catalog_target_uses_the_service_first_secret_names(name: str) -> None:
    # given the committed catalog
    with patch.dict(os.environ, environment(name), clear=True):
        # when
        selected = administration.Target()

    # then
    assert (selected.reader_secret, selected.writer_secret, selected.kafka_ca_secret) == (
        f"{name}-dashboard-elasticsearch-reader-creds",
        f"{name}-dashboard-elasticsearch-writer-creds",
        f"{name}-dashboard-kafka-ca",
    )


def test_ensure_requires_confirmation_before_target_selection() -> None:
    with (
        patch.dict(os.environ, environment(), clear=True),
        patch.object(administration, "Target") as selected,
        pytest.raises(administration.AdministrationError, match="DASHBOARD_RESOURCE_CONFIRM"),
    ):
        administration.execute("ensure")
    selected.assert_not_called()


def test_ensure_accepts_the_environment_resource_confirmation() -> None:
    confirmed = environment() | {
        "DASHBOARD_RESOURCE_CONFIRM": "ensure-local-dev-dashboard-resources"
    }
    with (
        patch.dict(os.environ, confirmed, clear=True),
        patch.object(
            administration, "Target", side_effect=administration.AdministrationError("selected")
        ) as selected,
        pytest.raises(administration.AdministrationError, match="selected"),
    ):
        administration.execute("ensure")
    selected.assert_called_once_with()


def test_identities_follow_the_service_access_convention() -> None:
    # given
    setup = administration.service_record(administration.ROOT, "dashboard")[
        "registrationAdministration"
    ]

    # when
    identities = {
        key: setup[key] for key in ("owner", "readerRole", "readerUser", "writerRole", "writerUser")
    }

    # then
    assert identities == {
        "owner": "dashboard",
        "readerRole": "go_dashboard_reader",
        "readerUser": "go_dashboard_reader",
        "writerRole": "go_dashboard_writer",
        "writerUser": "go_dashboard_writer",
    }
    assert (administration.OWNER, administration.READER, administration.WRITER) == (
        "dashboard",
        "go_dashboard_reader",
        "go_dashboard_writer",
    )


def test_registration_writer_role_targets_only_policy_stats() -> None:
    assert administration.writer_role()["indices"] == [
        {
            "names": ["policy_stats"],
            "privileges": ["index"],
            "allow_restricted_indices": False,
        }
    ]
    assert administration.writer_role()["indices"][0]["names"] == ["policy_stats"]


def test_foreign_writer_blocks_before_mutation() -> None:
    client = Mock()
    client.request.return_value = (
        200,
        {administration.WRITER: {"metadata": {"owner": "foreign"}}},
    )
    with pytest.raises(administration.AdministrationError, match="not owned"):
        administration.require_identity_owned_or_absent(
            client,
            administration.WRITER,
            administration.OWNER,
        )
    assert client.request.call_count == 1


def test_no_registration_retire_operation_exists() -> None:
    with (
        patch.dict(os.environ, environment(), clear=True),
        patch.object(administration, "Target") as selected,
        pytest.raises(
            administration.AdministrationError,
            match="unsupported registration operation",
        ),
    ):
        administration.execute("retire")
    selected.assert_not_called()


def snapshot_target(describe: str) -> administration.Target:
    selected = object.__new__(administration.Target)
    selected.kafka_cluster = "local-dev-kafka"
    selected.data_namespace = "local-dev-all"
    selected.json = Mock(
        return_value={
            "items": [
                {
                    "metadata": {
                        "name": "local-dev-kafka-0",
                        "labels": {"strimzi.io/broker-role": "true"},
                    },
                    "status": {
                        "phase": "Running",
                        "conditions": [{"type": "Ready", "status": "True"}],
                    },
                }
            ]
        }
    )
    selected.run = Mock(
        side_effect=[
            "Topic: policy-registered Partition: 0 Leader: 0 Replicas: 0 Isr: 0\n",
            "dashboard-service\n",
            "GROUP TOPIC PARTITION CURRENT-OFFSET LOG-END-OFFSET LAG CONSUMER-ID HOST CLIENT-ID\n"
            + describe,
        ]
    )
    return selected


def test_kafka_snapshot_requires_complete_registration_progress() -> None:
    selected = snapshot_target("dashboard-service policy-registered 0 7 9 2 - - -\n")

    assert selected.kafka_snapshot() == {
        "partitions": [0],
        "offsets": {0: (7, 9)},
        "activeMembers": 0,
    }


@pytest.mark.parametrize(
    ("row", "offsets", "members"),
    [
        (
            "dashboard-service policy-registered 0 - 0 - consumer-1 /10.0.0.1 client\n",
            {0: (None, 0)},
            1,
        ),
        ("dashboard-service policy-registered 0 1004 4 -1000 - - -\n", {0: (1004, 4)}, 0),
    ],
    ids=["no committed offset", "committed beyond the log end"],
)
def test_kafka_snapshot_accepts_positions_the_worker_resets_to_earliest(
    row: str, offsets: dict[int, tuple[int | None, int]], members: int
) -> None:
    # given
    selected = snapshot_target(row)

    # when
    snapshot = selected.kafka_snapshot()

    # then
    assert snapshot == {"partitions": [0], "offsets": offsets, "activeMembers": members}


def topic_target(
    name: str = "local-dev", live: dict[str, object] | None = None
) -> administration.Target:
    local = name == "local-dev"
    selected = object.__new__(administration.Target)
    selected.environment = name
    selected.data_namespace = "local-dev-all" if local else "qa-data"
    selected.kafka_cluster = f"{name}-kafka"
    selected.kafka_replicas = 1 if local else 3
    selected.json = Mock(return_value={} if live is None else live)
    selected.run = Mock()
    return selected


def live_topic(name: str = "local-dev", **changes: object) -> dict[str, object]:
    local = name == "local-dev"
    topic: dict[str, object] = {
        "kind": "KafkaTopic",
        "metadata": {
            "name": "policy-registered",
            "namespace": "local-dev-all" if local else "qa-data",
            "labels": {"strimzi.io/cluster": f"{name}-kafka", "insurance-hub.io/owner": "infra"},
        },
        "spec": {
            "partitions": 1,
            "replicas": 1 if local else 3,
            "config": {
                "cleanup.policy": "delete",
                "retention.ms": 604800000,
                "min.insync.replicas": 1 if local else 2,
            },
        },
        "status": {"conditions": [{"type": "Ready", "status": "True"}]},
    }
    return topic | changes


@pytest.mark.parametrize("name", ["local-dev", "qa"])
def test_verify_topic_accepts_the_ready_infra_owned_topic(name: str) -> None:
    # given
    selected = topic_target(name, live_topic(name))

    # when
    selected.verify_topic()

    # then
    selected.run.assert_not_called()


def test_verify_topic_fails_for_an_absent_topic_without_creating_it() -> None:
    # given
    selected = topic_target()

    # when / then
    with pytest.raises(administration.AdministrationError, match="make kafka-topics-deploy"):
        selected.verify_topic()
    selected.run.assert_not_called()


@pytest.mark.parametrize(
    ("changes", "message"),
    [
        (
            {
                "metadata": {
                    "name": "policy-registered",
                    "namespace": "local-dev-all",
                    "labels": {
                        "strimzi.io/cluster": "local-dev-kafka",
                        "insurance-hub.io/owner": "dashboard",
                    },
                }
            },
            "differs from the infra manifest",
        ),
        ({"spec": {"partitions": 1, "replicas": 1}}, "differs from the infra manifest"),
        (
            {"status": {"conditions": [{"type": "Ready", "status": "False"}]}},
            "is not Ready",
        ),
    ],
    ids=["foreign owner", "missing pinned config", "not ready"],
)
def test_verify_topic_rejects_a_foreign_mismatched_or_unready_topic(
    changes: dict[str, object], message: str
) -> None:
    # given
    selected = topic_target(live=live_topic(**changes))

    # when / then
    with pytest.raises(administration.AdministrationError, match=message):
        selected.verify_topic()
    selected.run.assert_not_called()


def test_stable_kafka_progress_accepts_new_arrivals_without_commit_changes() -> None:
    # given
    first = {"partitions": [0], "offsets": {0: (7, 9)}, "activeMembers": 0}
    second = {"partitions": [0], "offsets": {0: (7, 10)}, "activeMembers": 0}

    # when
    stable = administration.stable_kafka_progress(first, second)

    # then
    assert stable


def test_ensure_index_creates_empty_mapping_only_when_absent() -> None:
    definition = administration.load_definition()["mapping"]
    client = Mock()
    with patch.object(administration, "inspect_index", side_effect=[None, 0]) as inspect:
        client.request.return_value = (200, {})

        count = administration.ensure_index(client, definition)

    assert count == 0
    client.request.assert_called_once_with(
        "PUT",
        "/policy_stats",
        {"mappings": definition},
    )
    assert inspect.call_count == 2


def test_ensure_index_preserves_compatible_populated_state() -> None:
    definition = administration.load_definition()["mapping"]
    client = Mock()
    with patch.object(administration, "inspect_index", return_value=7):
        count = administration.ensure_index(client, definition)

    assert count == 7
    client.request.assert_not_called()


def test_mapping_compatibility_rejects_unexpected_dynamic_policy() -> None:
    definition = administration.load_definition()["mapping"]
    actual = administration.json.loads(administration.json.dumps(definition))
    actual["dynamic"] = "strict"

    assert not administration.mapping_is_compatible(actual, definition)


def test_kafka_trust_rejects_foreign_predecessor_before_apply() -> None:
    # given
    certificate = b"-----BEGIN CERTIFICATE-----\nsynthetic\n-----END CERTIFICATE-----\n"
    selected = object.__new__(administration.Target)
    selected.namespace = "local-dev-all"
    selected.kafka_ca_secret = "local-dev-dashboard-kafka-ca"
    selected.json = Mock(
        return_value={
            "kind": "Secret",
            "metadata": {
                "name": selected.kafka_ca_secret,
                "namespace": selected.namespace,
                "labels": {
                    "app.kubernetes.io/name": "dashboard-api",
                    "app.kubernetes.io/component": "kafka-trust",
                    "insurance-hub.io/owner": "foreign-owner",
                },
                "managedFields": [{"manager": "foreign-manager"}],
            },
            "type": "Opaque",
            "data": {"ca.crt": administration.base64.b64encode(certificate).decode("ascii")},
        }
    )
    selected.run = Mock()

    # when / then
    with pytest.raises(administration.AdministrationError, match="not owned"):
        selected.ensure_kafka_trust(certificate)
    selected.run.assert_not_called()


def test_effective_writer_permission_rejects_mapping_admin_and_foreign_index() -> None:
    client = Mock()
    response = {
        "cluster": {"manage_security": False, "monitor": False},
        "index": {
            "policy_stats": {
                "read": False,
                "view_index_metadata": False,
                "index": True,
                "delete": False,
                "manage": False,
            },
            "policy_stats_other": {
                "read": False,
                "index": False,
                "delete": False,
                "manage": False,
            },
        },
    }
    client.request.side_effect = [(200, response), (403, {}), (403, {})]
    administration.verify_effective_privileges(client, administration.WRITER)

    response["index"]["policy_stats"]["manage"] = True
    client.request.side_effect = [(200, response)]
    with pytest.raises(administration.AdministrationError, match="effective privileges"):
        administration.verify_effective_privileges(client, administration.WRITER)


@pytest.mark.parametrize("operation", ["ensure", "rotate"])
def test_mutation_requires_its_own_confirmation_before_target_selection(operation: str) -> None:
    # given a confirmation for the other mutation
    other = "rotate" if operation == "ensure" else "ensure"
    confirmed = environment() | {
        "DASHBOARD_RESOURCE_CONFIRM": f"{other}-local-dev-dashboard-resources"
    }

    # when / then
    with (
        patch.dict(os.environ, confirmed, clear=True),
        patch.object(administration, "Target") as selected,
        pytest.raises(administration.AdministrationError, match="DASHBOARD_RESOURCE_CONFIRM"),
    ):
        administration.execute(operation)
    selected.assert_not_called()


def reader_admin(role: int, user: int) -> Mock:
    admin = Mock()
    responses = {
        f"/_security/role/{administration.READER}": (
            role,
            {administration.READER: {"metadata": {"owner": administration.OWNER}}},
        ),
        f"/_security/user/{administration.READER}": (
            user,
            {administration.READER: {"metadata": {"owner": administration.OWNER}}},
        ),
    }
    admin.request.side_effect = lambda method, path, body=None: responses[path]
    return admin


def test_ensure_reuses_the_stored_reader_credential() -> None:
    # given
    stored = SimpleNamespace(reader_secret="secret", optional_password=Mock(return_value="p" * 64))

    # when
    password = administration.ensure_reader_password(stored, reader_admin(200, 200))

    # then
    assert password == "p" * 64


def test_ensure_creates_a_reader_credential_only_when_the_identity_is_absent() -> None:
    # given
    absent = SimpleNamespace(reader_secret="secret", optional_password=Mock(return_value=""))

    # when
    with patch.object(administration.shared, "new_password", return_value="n" * 64):
        password = administration.ensure_reader_password(absent, reader_admin(404, 404))

    # then
    assert password == "n" * 64


def test_ensure_rejects_a_reader_identity_without_its_secret() -> None:
    # given an owned reader user whose workload Secret is gone
    orphaned = SimpleNamespace(reader_secret="secret", optional_password=Mock(return_value=""))

    # when / then
    with pytest.raises(administration.AdministrationError, match="use resource-rotate"):
        administration.ensure_reader_password(orphaned, reader_admin(404, 200))


def rotation_target(previous: str, apply_secret: Mock) -> SimpleNamespace:
    return SimpleNamespace(
        reader_secret="qa-dashboard-elasticsearch-reader-creds",
        optional_password=Mock(return_value=previous),
        apply_secret=apply_secret,
    )


def test_rotation_restores_the_previous_credential_after_a_secret_apply_failure() -> None:
    # given
    previous, replacement = "d" * 64, "e" * 64
    apply_secret = Mock(side_effect=[administration.AdministrationError("synthetic"), None])
    selected = rotation_target(previous, apply_secret)
    admin = reader_admin(200, 200)

    # when
    with (
        patch.object(administration.shared, "new_password", return_value=replacement),
        patch.object(administration, "apply_reader") as apply_reader,
        pytest.raises(administration.AdministrationError, match="synthetic"),
    ):
        administration.rotate_reader(selected, admin, 19200, b"ca")

    # then
    assert apply_reader.call_args_list == [call(admin, replacement), call(admin, previous)]
    assert apply_secret.call_args_list[-1] == call(
        selected.reader_secret,
        {"username": administration.READER, "password": previous},
        "elasticsearch-reader",
        owner=administration.OWNER,
        force_conflicts=True,
    )


def test_rotation_restores_the_previous_credential_after_a_verification_failure() -> None:
    # given
    previous = "f" * 64
    apply_secret = Mock()
    selected = rotation_target(previous, apply_secret)

    # when
    with (
        patch.object(administration.shared, "new_password", return_value="g" * 64),
        patch.object(administration.shared, "client_for"),
        patch.object(administration, "apply_reader") as apply_reader,
        patch.object(
            administration,
            "verify_reader_authority",
            side_effect=administration.AdministrationError("authority"),
        ),
        pytest.raises(administration.AdministrationError, match="authority"),
    ):
        administration.rotate_reader(selected, reader_admin(200, 200), 19200, b"ca")

    # then
    assert apply_reader.call_args_list[-1].args[1] == previous
    assert apply_secret.call_args_list[-1].args[1]["password"] == previous


def test_rotation_reports_a_failed_rollback() -> None:
    # given
    apply_secret = Mock(side_effect=administration.AdministrationError("apply"))
    selected = rotation_target("h" * 64, apply_secret)

    # when / then
    with (
        patch.object(administration.shared, "new_password", return_value="i" * 64),
        patch.object(administration, "apply_reader"),
        pytest.raises(administration.AdministrationError, match="rollback failed"),
    ):
        administration.rotate_reader(selected, reader_admin(200, 200), 19200, b"ca")


def test_rotation_without_a_stored_credential_recovers_the_identity() -> None:
    # given an owned reader identity left without its Secret
    apply_secret = Mock()
    selected = rotation_target("", apply_secret)

    # when
    with (
        patch.object(administration.shared, "new_password", return_value="j" * 64),
        patch.object(administration.shared, "client_for"),
        patch.object(administration, "apply_reader") as apply_reader,
        patch.object(administration, "verify_reader_authority"),
        patch.object(administration, "verify_total_sales_query"),
    ):
        administration.rotate_reader(selected, reader_admin(404, 200), 19200, b"")

    # then
    apply_reader.assert_called_once()
    assert apply_secret.call_args.args[1] == {
        "username": administration.READER,
        "password": "j" * 64,
    }


def reader_privileges() -> dict[str, object]:
    role = administration.reader_role()
    role.pop("metadata")
    return role


def test_reader_authority_requires_exact_index_only_privileges() -> None:
    # given
    client = Mock()
    client.request.return_value = (200, reader_privileges())

    # when / then
    administration.verify_reader_authority(client)
    broadened = reader_privileges() | {"cluster": ["monitor"]}
    client.request.return_value = (200, broadened)
    with pytest.raises(administration.AdministrationError, match="effective privileges differ"):
        administration.verify_reader_authority(client)


def test_total_sales_query_accepts_only_the_total_sales_mapping() -> None:
    # given
    mapping = {
        administration.INDEX: {
            "mappings": {
                "properties": {
                    "productCode": {"type": "text", "fields": {"keyword": {"type": "keyword"}}},
                    "from": {"type": "date"},
                    "totalPremium": {"type": "float"},
                }
            }
        }
    }
    client = Mock()
    client.request.side_effect = lambda method, path, body=None: (
        (200, mapping) if method == "GET" else (200, {})
    )

    # when / then
    administration.verify_total_sales_query(client)
    mapping[administration.INDEX]["mappings"]["properties"]["totalPremium"] = {"type": "keyword"}
    with pytest.raises(administration.AdministrationError, match="mapping differs"):
        administration.verify_total_sales_query(client)


def trust_target(owner: str, certificate: bytes) -> administration.Target:
    selected = object.__new__(administration.Target)
    selected.elasticsearch_ca_secret = "qa-dashboard-elasticsearch-ca"
    selected.namespace = "qa-svc"
    selected.json = Mock(
        return_value={
            "kind": "Secret",
            "metadata": {
                "name": selected.elasticsearch_ca_secret,
                "namespace": selected.namespace,
                "labels": {
                    "insurance-hub.io/owner": owner,
                    "app.kubernetes.io/component": "elasticsearch-trust",
                },
            },
            "type": "Opaque",
            "data": {"ca.crt": base64.b64encode(certificate).decode()},
        }
    )
    selected.apply_secret = Mock()
    return selected


def test_elasticsearch_trust_must_equal_the_eck_public_ca() -> None:
    # given
    selected = trust_target(administration.OWNER, b"other-ca")

    # when / then
    with pytest.raises(administration.AdministrationError, match="differs from the ECK"):
        selected.verify_elasticsearch_trust(b"-----BEGIN CERTIFICATE-----accepted")


def test_elasticsearch_trust_rejects_a_foreign_secret_before_apply() -> None:
    # given
    certificate = b"-----BEGIN CERTIFICATE-----accepted"
    selected = trust_target("another-owner", certificate)

    # when / then
    with pytest.raises(administration.AdministrationError, match="identity or keys"):
        selected.ensure_elasticsearch_trust(certificate)
    selected.apply_secret.assert_not_called()


def test_local_dev_receives_no_elasticsearch_trust_secret() -> None:
    # given
    selected = object.__new__(administration.Target)
    selected.elasticsearch_ca_secret = ""

    # when / then
    selected.ensure_elasticsearch_trust(b"")
    with pytest.raises(administration.AdministrationError, match="must not receive"):
        selected.ensure_elasticsearch_trust(b"-----BEGIN CERTIFICATE-----")


def test_apply_secret_passes_values_only_through_stdin() -> None:
    # given
    selected = object.__new__(administration.Target)
    selected.namespace = "qa-svc"
    selected.run = Mock(return_value="")
    password = "k" * 64

    # when
    selected.apply_secret(
        "qa-dashboard-elasticsearch-reader-creds",
        {"username": administration.READER, "password": password},
        "elasticsearch-reader",
        owner=administration.OWNER,
        force_conflicts=True,
    )

    # then
    arguments = selected.run.call_args.args
    manifest = json.loads(selected.run.call_args.kwargs["input_text"])
    assert password not in arguments
    assert "--force-conflicts" in arguments
    assert base64.b64decode(manifest["data"]["password"]).decode() == password
    assert manifest["metadata"]["labels"]["insurance-hub.io/owner"] == administration.OWNER


def test_command_failure_does_not_surface_captured_secret_material() -> None:
    # given
    error = CommandError("failed", stdout="secret-value", stderr="secret-value")

    # when / then
    with (
        patch.object(administration.shared, "run", side_effect=error),
        pytest.raises(administration.shared.AdministrationError) as captured,
    ):
        administration.shared.command(["kubectl", "apply", "-f", "-"], input_text="secret-value")
    assert "secret-value" not in str(captured.value)
