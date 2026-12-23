<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Kafka messaging](#kafka-messaging)
  - [Event flow](#event-flow)
  - [Kafka clusters and durability](#kafka-clusters-and-durability)
  - [Topics](#topics)
  - [Producer](#producer)
  - [Consumers](#consumers)
    - [Shared client settings](#shared-client-settings)
    - [One active member and the startup preflight](#one-active-member-and-the-startup-preflight)
    - [Readiness on a stable assignment](#readiness-on-a-stable-assignment)
    - [Start position](#start-position)
    - [Record handling and commits](#record-handling-and-commits)
    - [Fetch errors](#fetch-errors)
  - [Data loss](#data-loss)
  - [Replay safety](#replay-safety)
  - [Reconciliation against Policy](#reconciliation-against-policy)
  - [Telemetry and diagnostics](#telemetry-and-diagnostics)
  - [Security](#security)
  - [Testing](#testing)
  - [Service references](#service-references)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Kafka messaging

This guide describes how the Insurance Hub Go services use Kafka: the Policy producer, the two
policy event topics, the four consumers, and how they handle failures and data loss. It owns the
system-wide view and the shared conventions. Each service's README and deployment runbook own its
configuration, commands and service-specific recovery; the [service references](#service-references)
link to them.

All five services use [franz-go](https://github.com/twmb/franz-go) over TLS. Kafka is Apache Kafka
4.1 in KRaft mode, run by the Strimzi operator.

## Event flow

Policy is the only producer and the system of record. It writes each lifecycle event into a
PostgreSQL outbox in the same transaction as the policy change, then publishes it to Kafka. Each
consumer keeps its own derived state and its own consumer group, so each one progresses, fails and
recovers independently.

```mermaid
flowchart LR
    policy["Policy<br/>transactional outbox"]
    registered[["policy-registered"]]
    terminated[["policy-terminated"]]
    search["Policy Search<br/>policy-views index"]
    dashboard["Dashboard<br/>policy_stats index"]
    payment["Payment<br/>account and expected debit"]
    document["Document<br/>PDF and metadata row"]

    policy --> registered
    policy --> terminated
    registered --> search & dashboard & payment & document
    terminated --> search
```

| Topic | Event | Record key | Consumer groups |
| --- | --- | --- | --- |
| `policy-registered` | A policy was issued | Policy number | `policy-search-service`, `dashboard-service`, `payment-service`, `documents-service` |
| `policy-terminated` | A policy's coverage was shortened by termination | Policy number | `policy-search-service` |

The record value is a JSON envelope with one `policy` object: `number`, `from` and `to` as
`[year, month, day]` arrays, `policyHolder`, `productCode` and a numeric `totalPremium`. Each
service's configuration selects these topic and group names, and they are part of the platform
contract.

## Kafka clusters and durability

Each environment runs one Strimzi `Kafka` cluster in its data namespace, deployed by
`make kafka-deploy` from `k8s/overlays/<environment>/infra/kafka/resources.yaml`. Clients connect to
the internal TLS listener on port 9093. The plain listener on port 9092 is for broker-local tools,
and local-dev also exposes a plain NodePort listener on port 9094 for workstation tools.

| Property | local-dev (`local-dev-kafka`) | QA (`qa-kafka`) |
| --- | --- | --- |
| Nodes | One node that is both controller and broker | Three controllers and three brokers |
| Storage | `ephemeral` | Persistent volume claims, kept when the cluster is deleted (`deleteClaim: false`) |
| Default and topic replication | 1 | 3 |
| `min.insync.replicas` | 1 | 2 |
| Offsets topic replication | 1 | 3 |
| Unclean leader election | Not set; Kafka's default is `false` | Not set; Kafka's default is `false` |
| Effect of a broker restart, including a cluster suspend and resume | Keeps everything | Keeps everything |
| Effect of replacing the broker Pod | Removes all topics, records and consumer groups | Keeps everything |

QA tolerates the loss of one broker without losing an acknowledged record: Policy waits for every
in-sync replica, and a topic needs two of its three replicas in sync to accept a write. local-dev
gives no durability against a lost broker.

local-dev's `ephemeral` storage is an `emptyDir` volume that belongs to the broker Pod. It survives
a container restart and a cluster suspend and resume (`make local-dev-suspend` and
`make local-dev-resume` in `k8s/bootstrap`), so topics, records and consumer groups are kept. While
Kafka, PostgreSQL and Elasticsearch come back after a resume, the services can restart a few times
before they become ready.

Replacing the broker Pod gives it a new, empty volume. That happens with `make kafka-delete`
followed by `make kafka-deploy`, a Strimzi rolling update, or deleting the Pod. It removes every
topic, record and consumer group. Afterwards, run `make kafka-topics-deploy` again; each consumer
then starts on the empty topics without manual steps.

Committed group offsets also expire 7 days after a group becomes empty (Kafka's
`offsets.retention.minutes` default). A group that returns later starts again from the earliest
retained record, which is safe because every consumer is [replay-safe](#replay-safety).

## Topics

The two topics are infrastructure, not owned by any service. `make kafka-topics-deploy` applies the
Strimzi `KafkaTopic` resources in `k8s/overlays/<environment>/infra/kafka/topics.yaml` with a
server-side apply under the `kafka-topics-deploy` field manager, then waits up to 120 seconds for
both topics to be Ready. It requires `ENV_NAME`, is idempotent, and fails with a clear message when
a topic does not become Ready. `make cluster-infra-deploy` runs it after the Kafka cluster is Ready.

Each `KafkaTopic` carries `insurance-hub.io/owner: infra`, one partition, the environment's replica
count, and pins only the settings that form the topic contract:

| Setting | Value | Why it is pinned |
| --- | --- | --- |
| `cleanup.policy` | `delete` | The topics are event streams and are never compacted. |
| `retention.ms` | `604800000` (7 days) | The replay window for a consumer that starts from the earliest offset. |
| `min.insync.replicas` | `1` in local-dev, `2` in QA | Durability of an acknowledged write. |

Compression and segment size stay with the broker configuration.

Rules for the topic resources:

- Never delete a `KafkaTopic` to clean up or to retry. Strimzi's Topic Operator deletes the Kafka
  topic, with all its records, when its resource is deleted. The only exception is
  `make kafka-purge`, the full teardown.
- The Topic Operator cannot decrease partitions and reports a replica change as an error. Change the
  shape only through a reviewed plan.
- `make kafka-delete` removes the cluster and leaves its storage and the `KafkaTopic` resources in
  place.
- `make kafka-purge` first deletes every `KafkaTopic` of the cluster, and with it the topic, while
  the Topic Operator still runs. It clears the finalizer of a `KafkaTopic` that the operator can no
  longer process, then removes the cluster and its storage. After a purge, `make kafka-deploy` and
  `make kafka-topics-deploy` recreate empty topics.
- Do not delete the Kafka cluster while Go services that use it are deployed. The cluster owns its
  CA Secrets, so `make kafka-delete` and `make kafka-purge` remove them, and the redeployed cluster
  issues a new cluster CA. Every deployed service's CA copy is then stale: the service fails TLS to
  the brokers and stays unready, and its resource administration refuses to overwrite a differing
  copy. If a deletion is unavoidable, then for each such service, delete its
  `<environment>-<service>-kafka-ca` Secret, run its confirmed resource ensure (Dashboard: its
  registration ensure) to copy the new CA, and restart its Pod.
- No client creates a topic. No client requests topic auto-creation, and a consumer does not
  become ready while its topic is missing.

`make kafka-topics-list` lists the `KafkaTopic` resources. For a manual end-to-end check on a test
topic, use the [console producer and consumer procedure](../../k8s/tests/infra/verify-kafka-producer-consumer.md).

## Producer

Policy publishes through a transactional outbox, so a committed policy change always has its event,
and a rolled-back change never does:

1. Issuance and termination write the policy change and one keyed outbox row in the same PostgreSQL
   transaction.
2. The publisher locks the oldest eligible pending row. A later row for the same policy stays
   ineligible until every earlier one is published, so a termination never overtakes its
   registration.
3. It sends the record and waits for the acknowledgement of every in-sync replica (`acks=all`),
   bounded by `KAFKA_PUBLISH_TIMEOUT`.
4. It marks the row `published_at` and commits. A failed send leaves the row pending for retry.

Producer settings:

- The record key is the policy number. The sticky key partitioner keeps a policy's records on one
  partition within each topic.
- franz-go's default idempotent writes are kept, so a broker retry within one producer session adds
  no duplicate.
- Batches are sent uncompressed, so every consumer can read them without native codec libraries.
- The persisted W3C `traceparent` and `tracestate` become record headers, so a consumer's trace links
  back to the Policy command. A `tracestate` longer than 512 characters is dropped.
- Readiness pings the broker. A broker outage withdraws readiness while pending rows wait.

Delivery is at least once. A lost acknowledgement or a failed marker commit can publish the same
keyed record again, so consumers must tolerate duplicates. Policy has no re-publish command: a
published row stays published, and repairing a consumer's state never edits the outbox.

## Consumers

| Service | Group | Topics | Handler effect | Rollout |
| --- | --- | --- | --- | --- |
| Policy Search | `policy-search-service` | `policy-registered`, `policy-terminated` (one worker each) | Replaces the policy-number-keyed `policy-views` document | `Recreate` |
| Dashboard | `dashboard-service` | `policy-registered` | Indexes the `policy_stats` document keyed by policy number | `Recreate` |
| Payment | `payment-service` | `policy-registered` | Creates the policy account and its expected debit in one transaction | `Recreate` |
| Document | `documents-service` | `policy-registered` | Renders the PDF, uploads it as `yyyy/MM/<number>.pdf`, then records one metadata row | `Recreate` |

Each consumer runs only when `EVENT_WORKERS_ENABLED=true`. Disabled, Policy Search, Dashboard and
Document create no Kafka client and need no Kafka settings. Payment still requires its broker and CA
settings and runs a metadata-only topic check at startup, without joining its group. Each
consumer's code lives in its `internal/kafka/consumer.go`.

### Shared client settings

All four consumers use the same group client settings:

- TLS 1.2 or newer with hostname verification against the cluster CA.
- `DisableAutoCommit`, with explicit per-record commits.
- Session timeout 10 seconds, heartbeat 3 seconds, rebalance timeout 5 minutes and the range
  balancer.
- Fetch max wait 500 ms and a 100 ms poll timeout.
- `BlockRebalanceOnPoll`, so a rebalance cannot take a partition away while a polled record is being
  handled.
- Start and reset offsets at the start of the log (see [Start position](#start-position)).

Dashboard and Policy Search poll up to 500 records at a time. Payment and Document poll one record
at a time, because each record does slow, multi-store work.

### One active member and the startup preflight

Each consumer group has exactly one active instance. The Deployments use `Recreate`, and before an
instance joins the group it runs a preflight with a separate client:

- Each topic must exist with available partitions. The metadata request disables auto-creation.
- The group must have no active member. A group that does not exist yet counts as inactive; the
  consumer creates it on its first join.
- A retriable coordinator error, such as a new cluster that has not created its offsets topic yet,
  is retried every 250 ms within the startup deadline.

A failed preflight stops startup with a fixed reason, such as `topic unavailable` or
`group is not inactive`. The one-instance rule is what makes Document's duplicate-row check safe
without a database constraint.

Policy Search's two workers share one group, so it runs one preflight for both topics before either
worker creates its consumer; a worker that joined first would otherwise make the group look active
to the second. A running instance therefore shows two group members, one per worker. A failed
preflight logs `event worker startup failed` with the fixed reason `preflight_failed`. With
`Recreate`, the new Pod never has to win the partitions from an old Pod that is still a member;
search requests fail while the Pod is replaced.

### Readiness on a stable assignment

All four consumers become ready only after the group assignment has held for 250 ms. They track
franz-go's assigned, revoked and lost callbacks, and a revocation or loss resets the wait. Policy
Search requires both of its workers to hold assignments.

A missed wait logs `policy event worker readiness failed` with the fixed reason
`group_assignment_unavailable`. The first wait at startup has a budget that covers a first group
join: Dashboard and Policy Search set `PROBE_TIMEOUT=30s` in their overlays, while Payment and
Document use `STARTUP_TIMEOUT` for the first wait. All four also ping the broker on each readiness
check and report `kafka_unavailable` when it fails.

### Start position

A group needs no prepared progress. Every consumer starts from the earliest retained offset when its
group has no committed position. It also resets to the earliest offset when the committed position
is out of range: below the log start, or beyond the log end on a commit that carries no leader
epoch.

Every consumer reports such a reset with one fixed warning, `kafka offset reset to earliest`. A small logger adapter recognizes only franz-go's
`OFFSET_OUT_OF_RANGE` reset messages and drops every franz-go key/value pair, so the warning carries
no topic, group, partition, offset or raw error. A franz-go upgrade that changes the message text
would silence the warning; each service's disposable Kafka integration case guards this.

A consumer's own commits carry the record's leader epoch. A committed position beyond the end of its
leader epoch is a detected truncation, not a reset; see [Data loss](#data-loss).

Do not initialize, reset or skip a group's offsets by hand.

### Record handling and commits

Each record goes through one classification in all four consumers, and its offset is committed only
after it is handled or skipped:

| Case | Examples | Behavior | Committed |
| --- | --- | --- | --- |
| Handled | A valid registration or termination | The handler runs, then the record is committed. | Yes |
| Permanently malformed | Invalid JSON; a missing or null `policy`; a missing policy number; an invalid date or premium; in Payment and Document, also a record key that differs from the policy number | Skipped with the `malformed` outcome and one fixed warning without payload. Redelivery cannot change it, so holding it would block the partition. | Yes |
| Handling failure | An unavailable index, database, object store or renderer | The record is retried in the same worker up to three times, after 1 s, 2 s and 4 s, without a commit. The service keeps running and stays ready. | Not until handled |
| Commit failure | The broker does not acknowledge the commit | The commit is retried the same way, without handling the record again. | Not until acknowledged |
| Retries exhausted | A dependency still fails after the third retry | Skipped with the `exhausted` outcome and one fixed `policy event skipped after retries` error. If that commit also fails, it is given up and the next commit covers the record. | Yes, or by the next commit |
| Shutdown | `SIGTERM` or interrupt | The worker stops polling, allows the pending rebalance and closes. It commits nothing beyond handled records. | No new commits |

Skipped malformed and exhausted records are not kept on a dead-letter topic. The fixed diagnostic
and the `malformed` or `exhausted` outcome are the only trace of a skip, so repair a skipped policy
from Policy, the system of record (see [Reconciliation against
Policy](#reconciliation-against-policy)). A dead-letter topic, which would keep each skipped record
with fixed failure headers for later inspection and replay, is an optional future improvement.

A failed handler or commit never restarts the service: a short dependency interruption is absorbed
by the retries, and a longer one skips the record rather than blocking its partition. Shutdown ends
a retry wait at once and commits nothing. A lost partition assignment drops the record and the rest
of its polled batch without a commit, because committing a later record would skip the failed one;
the next owner receives them again. Resolve the dependency through a reviewed change and do not
move a group offset by hand. All four consumers record the same outcomes: `success`, `malformed`,
`error` for each failed handling or commit attempt, `exhausted` for a record skipped after its
retries, and `cancelled` when shutdown interrupts a record.

### Fetch errors

A fetch error that is not data loss logs one fixed `policy event fetch failed` error, and every
consumer keeps polling. franz-go keeps fetching after the error, and offsets advance only after a
record is handled, so no record is skipped. A broker outage shows through readiness instead.

## Data loss

Kafka can truncate a partition's log, for example after an unclean leader election. franz-go detects
this by validating the committed or consumed position against the leader epoch. It then resumes where
the log diverged and returns `kgo.ErrDataLoss` as a fetch error. Records below that point were
already consumed. The truncated records cannot be recovered from Kafka.

All four consumers respond the same way:

- They log one fixed warning, `kafka data loss detected`, with no topic, group, partition, offset or
  raw error.
- They keep running from where franz-go resumed. Stopping would block every later registration
  without recovering the lost records.
- They never reset or skip offsets to compensate.

Treat the warning as a data-loss incident and reconcile the affected window against Policy.

Prevention stays with the cluster: QA's replication factor 3, `min.insync.replicas=2`, the disabled
unclean leader election, and Policy's `acks=all` with idempotent writes. local-dev has no such
protection.

## Replay safety

Every consumer must tolerate a record it has already handled. Replays happen after an earliest-offset
start, an offset reset, a commit failure, an expired group, and Policy's at-least-once delivery.

| Consumer | Why a replay is safe |
| --- | --- |
| Policy Search | The projection replaces the document whose ID is the policy number. A replayed termination writes the same shortened coverage. |
| Dashboard | Indexing uses the policy number as the `policy_stats` document ID, so a replay overwrites the same document. |
| Payment | Registration is idempotent: a replay creates no second account and no second expected debit. |
| Document | The PDF is uploaded again under the same object key. Before inserting, Document checks through its reader role whether that policy already records the key and adds no second row. One active member means no concurrent duplicate. Rows duplicated before this check stay, and lookup still returns them. |

## Reconciliation against Policy

Policy is the system of record. After a `kafka data loss detected` warning, or to repair a policy
that a consumer skipped as malformed, compare the policies registered and terminated in Policy for
the affected window with each consumer's state:

| Consumer | State to compare |
| --- | --- |
| Policy Search | `policy-views` documents, including the coverage end of terminated policies |
| Dashboard | `policy_stats` documents |
| Payment | Policy accounts and their expected debits |
| Document | Metadata rows and their stored PDFs |

Policy's outbox has no re-publish command, so sending a missing event again, or correcting a
consumer's state directly, is a separately authorized operation.

## Telemetry and diagnostics

Each consumer emits the same bounded event signals, named after its service
(`insurance_hub.<service>.…`):

- `events` and `event.duration`, by event type and outcome;
- `event.commit.failures`, by event type;
- `event.worker.enabled` and `event.worker.in_flight_age`, which show an idle, disabled or stalled
  worker. Document also reports `event.worker.failed`.

The commit-failure counter records a zero for each event type when the service starts, so the
commit-failure alert, which fires on any increase within five minutes, detects the first failed
attempt of a process. Each consumer also alerts on failed or exhausted records and on a stalled
in-flight record; Payment raises a separate `PaymentRegistrationExhausted` warning.
Policy alerts on publication failures and on broker readiness.

Logs, metric labels and spans never carry an event body, topic, group, partition, offset, policy or
customer value, credential or raw error. Every consumer continues the producer's trace from the
record headers.

Two diagnostics are service-specific:

- A handling failure logs one fixed error: `policy event projection failed` in Policy Search and
  Dashboard, and `policy document generation failed` in Document. Payment logs no separate error;
  its `policy registration completed` line carries the outcome `error`.
- A failed startup preflight logs `event worker startup failed` with the reason `preflight_failed`
  in Policy Search. Dashboard, Payment and Document stop with `service failed`, whose error carries
  the fixed preflight reason, such as `group is not inactive`.

To inspect a group's progress, describe only that group from a broker Pod over the plain listener:

```sh
kubectl --context <context> -n <data-namespace> exec <broker-pod> -c kafka -- \
  /opt/kafka/bin/kafka-consumer-groups.sh --bootstrap-server localhost:9092 \
  --describe --group <group>
```

Lag that falls to zero shows a healthy consumer. A committed offset that stays put while the log end
grows points to a record being retried or a stopped worker; Policy's observability runbook walks
through that diagnosis.

## Security

- Kafka has no client authentication or ACLs. The available boundaries are each workload's
  NetworkPolicy, which allows egress only to the Strimzi Kafka Pods on TCP 9093, and the fixed topic
  and group settings. Neither is broker-enforced authorization.
- Each service mounts its own copy of the cluster CA, `<environment>-<service>-kafka-ca`, created
  from `<environment>-kafka-cluster-ca-cert` by the service's resource administration, or by
  Dashboard's registration administration. Only the public `ca.crt` is used. A new cluster CA,
  after the cluster is deleted and redeployed, makes every copy stale (see the topic rules).
- No credential, Secret value or event payload appears in targets, logs or evidence.

## Testing

- Each consumer's unit tests in `internal/kafka/consumer_test.go` use fake clients for the record
  classification, commits, readiness and data loss, plus the preflight and the reset logger.
- Each service's disposable Kafka integration case lives under `internal/testing/` and runs against
  an owned single-broker TLS container, `apache/kafka:4.1.0` pinned by digest, bound to loopback. It
  covers the out-of-range reset with its fixed warning in every service, and the earliest start
  without a prepared group in Dashboard, Payment and Document. Policy Search's case also covers the
  refused preflight while another instance is a member. No integration case uses a shared cluster.
- Disposable deployment tests in a cluster either run their own broker in a uniquely owned
  namespace or use isolated fixture topics and groups. They never use the serving topics or groups
  of local-dev or QA.

## Service references

| Service | Kafka-specific references |
| --- | --- |
| Policy | [Transactional outbox and consumers](../../services/policy-service/README.md#transactional-outbox-and-consumers), [Kafka producer access](../../services/policy-service/deployment-runbook.md#kafka-producer-access), [Delayed outbox publication](../../services/policy-service/observability-runbook.md#delayed-outbox-publication), [Consumer stalled on an acknowledged record](../../services/policy-service/observability-runbook.md#consumer-stalled-on-an-acknowledged-record) |
| Policy Search | [Event processing and diagnostics walkthrough](../../services/policy-search-service/README.md#event-processing-and-diagnostics-walkthrough), [Diagnostics and stop conditions](../../services/policy-search-service/deployment-runbook.md#diagnostics-and-stop-conditions) |
| Dashboard | [Configuration](../../services/dashboard-service/README.md#configuration), [Prepare ordinary registration resources](../../services/dashboard-service/deployment-runbook.md#prepare-ordinary-registration-resources) |
| Payment | [Registration progress and held records](../../services/payment-service/deployment-runbook.md#registration-progress-and-held-records), [Registration hold and uncertain commit](../../services/payment-service/observability-runbook.md#registration-hold-and-uncertain-commit), [Malformed registration skip](../../services/payment-service/observability-runbook.md#malformed-registration-skip), [Exhausted registration skip](../../services/payment-service/observability-runbook.md#exhausted-registration-skip) |
| Document | [Package map and request walkthrough](../../services/document-service/README.md#package-map-and-request-walkthrough), [Local development](../../services/document-service/deployment-runbook.md#local-development) |

For the cluster itself, see the [cluster application guide](../../k8s/cluster-apps-how-tos.md#kafka).
