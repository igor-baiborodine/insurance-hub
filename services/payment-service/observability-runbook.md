<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Payment observability runbook](#payment-observability-runbook)
  - [Signal and safety boundary](#signal-and-safety-boundary)
  - [Source and disposable validation](#source-and-disposable-validation)
  - [QA preflight and stop conditions](#qa-preflight-and-stop-conditions)
  - [Guarded provisioning and read-back](#guarded-provisioning-and-read-back)
  - [Investigation workflow](#investigation-workflow)
    - [Release identity mismatch](#release-identity-mismatch)
    - [Service errors and latency](#service-errors-and-latency)
    - [Resource pressure and unavailability](#resource-pressure-and-unavailability)
    - [Missing or failing telemetry](#missing-or-failing-telemetry)
    - [Database readiness](#database-readiness)
    - [Database pool pressure and timeouts](#database-pool-pressure-and-timeouts)
    - [Registration event failures](#registration-event-failures)
    - [Registration hold and uncertain commit](#registration-hold-and-uncertain-commit)
    - [Exhausted registration skip](#exhausted-registration-skip)
    - [Malformed registration skip](#malformed-registration-skip)
    - [Statement review and archive recovery](#statement-review-and-archive-recovery)
    - [Statement dependency failures](#statement-dependency-failures)
    - [Object-store failures](#object-store-failures)
    - [Worker stalls and disabled controls](#worker-stalls-and-disabled-controls)
  - [Disposable incident walkthroughs](#disposable-incident-walkthroughs)
  - [Alert response index](#alert-response-index)
  - [Restoration and cleanup](#restoration-and-cleanup)
  - [Evidence limits](#evidence-limits)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Payment observability runbook

This runbook owns source validation, disposable alert/query exercises, guarded QA monitoring
provisioning, read-back, diagnosis and restoration for the Payment service. Use
service key `payment`, environment `qa`, Kubernetes context `qa-insurance-hub`, service namespace
`qa-svc` and monitoring namespace `qa-monitoring`.

The application Deployment is `qa-payment-api`. The monitoring resources are PrometheusRule
`qa-payment-service`, ConfigMap `qa-payment-dashboard`, and Grafana dashboard UID
`insurance-hub-payment-service`. These monitoring objects are repository-owned and separate from
the Flux-owned workload. Do not edit Grafana in the UI, patch generated resources, suspend Flux,
change gateway routing or worker settings, reset Kafka progress or mutate financial data while
following this runbook.

## Signal and safety boundary

Payment exports bounded request, dependency-call, dependency-readiness, registration, statement and
writer pool signals plus Go runtime and process instruments:

- dependency call outcome and duration: `insurance_hub_payment_dependencies_total` and
  `insurance_hub_payment_dependency_duration_seconds`, with `insurance_hub_payment_dependency` set
  to `postgresql` (operations `list_accounts`, `read_account_balance`, `store_registration`,
  `store_statement`, `resume_statement`, `list_posted_statements` and `archive_statement`) or
  `object_store` (operations `list_statements`, `read_statement`, `read_processed_statement` and
  `archive_statement`). Each call also emits a client span and a `dependency completed` log. A
  missing account, a conflicting replay or a missing, oversized or changed statement object is a
  `success`: the dependency answered;
- one readiness gauge per dependency: `insurance_hub_payment_dependency_ready` with
  `insurance_hub_payment_dependency` set to `gateway`, `postgresql`, `object_store`,
  `registration` or `statement`;
- writer pool state: `db_client_connection_count` by `db_client_connection_state`,
  `db_client_connection_max`, `db_client_connection_wait_time_seconds` and
  `db_client_connection_timeouts_total`, labelled `db_client_connection_pool_name="payment-writer"`.

The dashboard charts the calls in **PostgreSQL call outcomes**, **PostgreSQL and pool latency**,
**Object-store call outcomes** and **Object-store call latency percentiles**, and the writer pool
in **Database pool pressure**. A rising pool wait with used connections at the maximum, or any
acquisition timeout, means the pool is saturated rather than the database slow.
`PaymentDatabasePoolPressure` and `PaymentDatabasePoolTimeouts` alert on it, grouped by
`db_client_connection_pool_name`.

Every request, through the HTTP gateway or direct, reaches the gRPC server exactly once, so the
error-rate and latency alerts and panels count `insurance_hub_payment_transport="grpc"`; the
request-rate panel shows both transports.

The registration worker records one `insurance_hub_payment_events_total` outcome per record, by
`insurance_hub_payment_event_type`: `success`, `malformed`, `exhausted`, `error` or `cancelled`.
`PaymentEventFailure` fires on any `malformed`, `exhausted` or `error` outcome while the worker is
enabled. `cancelled` is not a failure: shutdown or a lost assignment ends the retry, and the next
owner receives the record.

Both workers should report enabled for a serving workload.
`enabled=0` means a worker is disabled, not that its telemetry is missing. A completed
statement outcome `idle` is healthy. Missing worker samples, an absent runtime series and an
enabled worker with increasing in-flight age are different states.

The readiness probe checks dependencies in order and stops at the first failure. A later gauge can
therefore retain its prior value while an earlier dependency is down. Use the gauge to classify a
failing `/readyz`, then confirm the named dependency; never treat every retained gauge as a fresh
complete dependency inventory.

Labels and alert annotations contain only fixed service identity, operation, transport, outcome,
dependency, event type and statement outcome values. Do not query or retain account or policy
identifiers, amounts, rows, object keys, event payloads, credentials, database URLs, arbitrary
errors or Kafka record values. Keep `trace_id` in logs and traces, never as a metric label.

The thresholds in `k8s/observability/services/payment/acceptance.json` are learning-project
operating limits, not production SLOs or capacity evidence. Shared Alloy exporter failures, drops,
lag and queues describe the shared delivery path; they do not by themselves prove a Payment fault.

## Source and disposable validation

From the repository root, validate the exact reviewed source before a QA operation:

```sh
make python-observability-check
make -C k8s monitoring-assets-check ENV_NAME=qa SVC_NAME=payment
make -C k8s test-monitoring ENV_NAME=qa SVC_NAME=payment
make -C k8s test-observability-backends OBSERVABILITY_SERVICE_DOMAIN=payment
make -C services/payment-service test-integration
```

The asset check validates typed inventory, the pinned chart render, Prometheus syntax and rule
fixtures. The monitoring integration queries every dashboard expression against collected
disposable Prometheus data. The backend probe sends the real bounded Payment metrics, logs and
traces through disposable Alloy, Prometheus, Loki and Tempo processes. The Payment integration
target uses isolated PostgreSQL, Kafka and MinIO resources, group
`payment-service-qualification`, synthetic accounts and an isolated `payments-import` bucket.
These commands do not apply QA resources or touch the serving group.

Record the source revision, commands and cleanup. A source check or fixture
pass is not live QA evidence.

## QA preflight and stop conditions

Live QA inspection and mutation require separate scopes. Immediately before either, start from a
clean checkout of the exact reviewed revision and capture the target identities. Keep the evidence
directory outside the repository and do not place credentials in it.

```sh
export PAYMENT_MONITORING_SOURCE_REVISION="$(git rev-parse --verify 'HEAD^{commit}')"
export MONITORING_EVIDENCE_DIR="$(mktemp -d)"
test -z "$(git status --porcelain)"
test "$(kubectl config current-context)" = qa-insurance-hub

kubectl --context qa-insurance-hub -n flux-system get \
  kustomization/qa-payment-api -o json \
  > "$MONITORING_EVIDENCE_DIR/flux-payment-api.json"
kubectl --context qa-insurance-hub -n qa-svc get \
  deployment/qa-payment-api -o json \
  > "$MONITORING_EVIDENCE_DIR/payment-deployment.json"
kubectl --context qa-insurance-hub -n qa-monitoring get \
  prometheusrule/qa-payment-service -o json --ignore-not-found \
  > "$MONITORING_EVIDENCE_DIR/prior-rule.json"
kubectl --context qa-insurance-hub -n qa-monitoring get \
  configmap/qa-payment-dashboard -o json --ignore-not-found \
  > "$MONITORING_EVIDENCE_DIR/prior-dashboard.json"

if test -s "$MONITORING_EVIDENCE_DIR/prior-rule.json"; then
  test -s "$MONITORING_EVIDENCE_DIR/prior-dashboard.json"
else
  test ! -s "$MONITORING_EVIDENCE_DIR/prior-dashboard.json"
fi
```

For existing objects, retain their UIDs and stable `spec`/`data` payloads before any write:

```sh
jq -S '{apiVersion,kind,metadata:{name:.metadata.name,namespace:.metadata.namespace,uid:.metadata.uid},spec}' \
  "$MONITORING_EVIDENCE_DIR/prior-rule.json" \
  > "$MONITORING_EVIDENCE_DIR/prior-rule-source.json"
jq -S '{apiVersion,kind,metadata:{name:.metadata.name,namespace:.metadata.namespace,uid:.metadata.uid},data}' \
  "$MONITORING_EVIDENCE_DIR/prior-dashboard.json" \
  > "$MONITORING_EVIDENCE_DIR/prior-dashboard-source.json"
sha256sum "$MONITORING_EVIDENCE_DIR"/prior-*-source.json
```

For first installation, create `prior-rule.absent` and `prior-dashboard.absent` only after both
read-backs are empty. Stop when only one object exists.

Before continuing, use the [deployment runbook](deployment-runbook.md#observe-qa) to establish
the image source, configuration and applied revisions of `qa-payment-api`, semantic and source
image tags, registry digest, Pod image ID, OCI source revision, runtime `service.version`, Pod UID,
and both worker modes.
Stop for an unexpected context, namespace, revision, Deployment/Pod/image identity, worker mode,
monitoring name/UID/source, mutable Grafana provider, unexplained firing alert, missing signal,
sensitive query, or an operation that would modify shared monitoring, financial data, broker
progress or another service's assets.

## Guarded provisioning and read-back

Render and inspect the exact candidates before requesting live-write authorization:

```sh
make --no-print-directory -C k8s \
  prometheus-rules-render ENV_NAME=qa SVC_NAME=payment \
  > "$MONITORING_EVIDENCE_DIR/candidate-rule.yaml"
make --no-print-directory -C k8s \
  grafana-dashboard-render ENV_NAME=qa SVC_NAME=payment \
  > "$MONITORING_EVIDENCE_DIR/candidate-dashboard.yaml"
sha256sum \
  "$MONITORING_EVIDENCE_DIR/candidate-rule.yaml" \
  "$MONITORING_EVIDENCE_DIR/candidate-dashboard.yaml" \
  > "$MONITORING_EVIDENCE_DIR/candidate-render.sha256"
kubectl --context qa-insurance-hub -n qa-monitoring apply --dry-run=server \
  -f "$MONITORING_EVIDENCE_DIR/candidate-rule.yaml"
kubectl --context qa-insurance-hub -n qa-monitoring apply --dry-run=server \
  -f "$MONITORING_EVIDENCE_DIR/candidate-dashboard.yaml"
```

Confirm exact resource names, namespace `qa-monitoring`, rule group
`insurance-hub-payment-service`, selector `payment-service`, 30-second rule/dashboard intervals,
immutable dashboard setting and selection of only the `qa-payment-api` workload. Rendering
and server dry run are source/admission evidence, not application or live-signal evidence.

Only with authorization for these two exact QA resources, apply through their owners:

```sh
make -C k8s prometheus-rules-apply ENV_NAME=qa SVC_NAME=payment
make -C k8s grafana-dashboard-apply ENV_NAME=qa SVC_NAME=payment
```

Read both objects back, verify their UIDs, re-render the same reviewed source and compare the
candidate bytes:

```sh
kubectl --context qa-insurance-hub -n qa-monitoring get \
  prometheusrule/qa-payment-service -o json \
  > "$MONITORING_EVIDENCE_DIR/applied-rule.json"
kubectl --context qa-insurance-hub -n qa-monitoring get \
  configmap/qa-payment-dashboard -o json \
  > "$MONITORING_EVIDENCE_DIR/applied-dashboard.json"
make --no-print-directory -C k8s \
  prometheus-rules-render ENV_NAME=qa SVC_NAME=payment \
  > "$MONITORING_EVIDENCE_DIR/rerendered-rule.yaml"
make --no-print-directory -C k8s \
  grafana-dashboard-render ENV_NAME=qa SVC_NAME=payment \
  > "$MONITORING_EVIDENCE_DIR/rerendered-dashboard.yaml"
cmp "$MONITORING_EVIDENCE_DIR/candidate-rule.yaml" \
  "$MONITORING_EVIDENCE_DIR/rerendered-rule.yaml"
cmp "$MONITORING_EVIDENCE_DIR/candidate-dashboard.yaml" \
  "$MONITORING_EVIDENCE_DIR/rerendered-dashboard.yaml"
```

Read the active Prometheus group and Grafana dashboard UID through bounded loopback port-forwards.
The shared `verify-service-observability` target has no Payment probe; do not substitute another
service's verifier or claim its result. Verify live Payment signals over a bounded window with
these queries, then follow one result's `trace_id` from a completion log to its trace:

```promql
sum by (insurance_hub_payment_transport, insurance_hub_payment_operation, insurance_hub_payment_outcome) (
  increase(insurance_hub_payment_requests_total{service_name="payment-service"}[15m]))
min by (insurance_hub_payment_dependency) (
  insurance_hub_payment_dependency_ready{service_name="payment-service"})
sum by (insurance_hub_payment_event_type, insurance_hub_payment_outcome) (
  increase(insurance_hub_payment_events_total{service_name="payment-service"}[15m]))
sum by (db_client_connection_pool_name, db_client_connection_state) (
  db_client_connection_count{service_name="payment-service"})
ALERTS{service="payment-service",alertstate="firing"}
```

## Investigation workflow

Use a bounded absolute UTC window, normally 15 minutes. Start with **Readiness and restarts**,
**Request rate**, **Service error rate**, **Request latency percentiles**, and **Telemetry delivery
health**. Find a safe completion log and follow its `trace_id` to the connected HTTP server, gRPC
client and gRPC server spans. Separate the boundary before acting; never stop a shared dependency
to create an incident.

### Release identity mismatch

Run `make go-svc-deploy-status SVC_NAME=payment` with the QA coordinates and identity variables
from the [deployment runbook](deployment-runbook.md#observe-qa). Compare the full image source,
semantic/source tags, registry digest, workload pin, Pod image ID, runtime version and Pod UID.
Record the Flux configuration revision separately. A mismatch, placeholder or mutable-tag-only
observation leaves qualification open. For stale Flux, DNS or registry symptoms, follow the
[QA network recovery runbook](../../k8s/base-cluster-how-tos.md#qa-network-recovery) before
classifying a Payment defect. Recover only through a reviewed release/revert; never patch the Pod.

### Service errors and latency

`PaymentServiceErrorRate` requires at least 20 requests and a five-minute unexpected error ratio
above 5% for two minutes. `PaymentHighLatency` requires the same traffic gate and p95 above 500ms
for five minutes. Both count the gRPC server, which every request reaches once. Split by fixed
operation and outcome, compare the HTTP gateway series for failures recorded only at the edge, and
open a representative trace. Check dependency
readiness and Pod resources before changing a threshold. Recovery is the same five-minute window
at or below the threshold with a current runtime series.

### Resource pressure and unavailability

For `PaymentResourcePressure`, inspect the exact Go Pod CPU/memory, Go runtime, Pod events and
request/worker activity for that workload only. For `PaymentUnavailable` or
`PaymentUnexpectedRestart`, compare desired/available replicas, readiness, prior container state,
image identity and Flux revision. Do not infer a dependency cause from an old later-dependency
gauge. Recovery requires the identified source/image/configuration, a ready Pod, stable UID when
proving same-process dependency recovery, and the alert cleared.

### Missing or failing telemetry

`PaymentTelemetryMissing` fires only when the Deployment is available and the Payment Go runtime
series is absent. Verify `OTEL_ENABLED`, `SERVICE_VERSION`, Pod identity, Alloy receiver reachability
and the effective collector revision. `PaymentTelemetryDeliveryFailure` and
`PaymentTelemetryBacklog` are shared-pipeline symptoms: isolate Loki, remote write or OTLP export
without restarting Payment. Recovery requires the runtime series and bounded application signals
to resume, delivery counters to stop increasing and pending/queue signals to return below their
limits.

### Database readiness

`PaymentDatabaseNotReady` means the reached database check recorded 0. Confirm `/livez` remains
200 and `/readyz` is 503 on the same Pod, then inspect `qa-postgres-payment`, the writer Secret key
inventory, CA, NetworkPolicy and the read-only access checks in the
[deployment runbook](deployment-runbook.md#access-checks). Do not print the database URL or Secret
values. A database failure short-circuits later checks, so registration and statement readiness are
unknown until a complete post-recovery probe. Recovery requires database readiness 1, a complete
probe with all reached dependencies current and `/readyz` returning `200 ready`.

### Database pool pressure and timeouts

`PaymentDatabasePoolPressure` means used `payment-writer` connections stayed above 80% of the pool
maximum for five minutes. `PaymentDatabasePoolTimeouts` means a connection acquisition timed out
while the caller still waited. Compare **Database pool pressure** with the pool wait p95 in
**PostgreSQL and pool latency**, find the slow PostgreSQL operations in **PostgreSQL call
outcomes**, and check registration and statement worker load and PostgreSQL capacity. Do not
raise `DB_MAX_CONNS` without review. Recovery is used connections at or below 80% and no timeout
in five minutes.

### Registration event failures

`PaymentEventFailure` names the event type; split its five-minute increase by outcome and follow
the matching case:

- `error`: [Registration hold and uncertain commit](#registration-hold-and-uncertain-commit);
- `exhausted`: [Exhausted registration skip](#exhausted-registration-skip);
- `malformed`: [Malformed registration skip](#malformed-registration-skip).

`PaymentEventCommitFailure` follows the commit branch of
[Registration hold and uncertain commit](#registration-hold-and-uncertain-commit). Each alert
clears when its five-minute window contains no new failure.

### Registration hold and uncertain commit

The bounded `error` outcome raises `PaymentEventFailure`. A failed account operation or
offset commit is retried up to three times, after 1 s, 2 s and 4 s, and each failed attempt
records `error`; a failed account operation also logs one fixed
`policy account registration failed` error. The service keeps running. A registration that still fails is skipped with the `exhausted` outcome. A record from an unexpected topic stops the worker
without a further commit. `PaymentEventCommitFailure` fires on each failed commit attempt, which is counted
separately. The commit-failure counter starts at zero for `registered`, so the alert sees the first
failure. Both preserve the serving group position. An
`error` outcome without a commit-failure increase means the account operation failed, or a record
arrived from an unexpected topic. A registration that cannot be decoded or validated has the
`malformed` outcome instead; see [Malformed registration skip](#malformed-registration-skip).
Never print the held record, skip it, reset the group or manually advance its offset.

For the disposable qualification group, compare start, committed-next and log-end offsets before
and after the synthetic case. A held record must leave committed-next unchanged. A missing or out-of-range
committed position is not a held record: the worker starts from, or resets to, the earliest
retained offset.
The owning integration fixture proves these distinctions:

```sh
make -C services/payment-service test-integration
```

For a live uncertain commit, obtain separate read-only authorization, describe only group
`payment-service` and the affected topic partition, and compare its committed-next offset with the
protected database existence check owned by the Payment database operator. Retain only the
partition, bounded offsets and boolean result. If the broker and database facts disagree or the
database fact cannot be established without exposing an identifier, stop and escalate. This
runbook does not authorize live offset changes.

### Exhausted registration skip

An `exhausted` outcome of `PaymentEventFailure` means the account operation for a registration still failed after
three retries, so the worker committed the record with the `exhausted` outcome and one fixed
`policy event skipped after retries` error, and handled the next one. Readiness is unaffected. The
skipped policy has no account and no expected debit.

The error and the outcome carry no record contents. Resolve the database condition first, using
the `error` outcomes and `PaymentDatabaseNotReady`. Then compare the policies registered in Policy
for the alert window with Payment's accounts and debits to find the skipped policy. Creating its
account is a separately authorized operation. Do not reset or move the group offset. The alert
clears when no further record is skipped in five minutes.

### Malformed registration skip

A `malformed` outcome of `PaymentEventFailure` means a registration could not be decoded or validated: invalid
JSON, a missing or null `policy`, a missing policy number, a key that differs from the number, or
an invalid premium or date. Redelivery cannot change such a record, so the worker skipped it with
the `malformed` outcome and one fixed `malformed policy event skipped` warning, committed it and
kept running. Readiness is unaffected. The skipped policy has no account and no expected debit.

The warning and the outcome carry no record contents. Do not print, re-produce or replay the
record, and do not reset or move the group offset. Check the producer contract in Policy for a
change to the registration event, then compare the policies registered in Policy for the alert
window with Payment's accounts and debits to find the skipped policy. Creating its account is a
separately authorized operation. The alert clears when no further record is skipped in five
minutes.

### Statement review and archive recovery

`PaymentStatementReview` means the whole file was rejected; expect zero credits for that receipt.
`PaymentStatementPendingArchive` means posting is already durable and only exact-version archival
may be retried. Do not repost, rename, delete by current object name or edit a receipt.

Use a read-only grouped receipt query only with database-read authorization and retain counts, not
source names or hashes:

```sql
SELECT state, count(*) FROM public.statement_receipt GROUP BY state ORDER BY state;
SELECT state, count(DISTINCT r.id), count(e.id)
  FROM public.statement_receipt AS r
  LEFT JOIN public.accounting_entry AS e ON e.statement_receipt_id = r.id
  GROUP BY state ORDER BY state;
```

The disposable archive-recovery fixture interrupts archival after commit, retries the captured
version and asserts one receipt and one credit before/after recovery. A source replacement is held
for review rather than deleting a different version. Rerun the owning integration target for
current evidence. Recovery is receipt state `archived`, the accepted version absent from the input
prefix, the processed copy present, and unchanged credit count.

### Statement dependency failures

`PaymentStatementDependencyFailure` reports a failed statement tick, not the failing dependency.
Compare `PaymentDatabaseNotReady` and `PaymentObjectStoreNotReady` with the readiness gauges for
the affected Pods:

```promql
insurance_hub_payment_dependency_ready{service_name="payment-service",insurance_hub_payment_dependency=~"postgresql|object_store"}
sum by (insurance_hub_payment_dependency, insurance_hub_payment_operation, insurance_hub_payment_outcome) (
  increase(insurance_hub_payment_dependencies_total{service_name="payment-service",insurance_hub_payment_outcome!="success"}[15m]))
```

A reached database check at 0 leads to [Database readiness](#database-readiness). A reached
object-store check at 0 leads to [Object-store failures](#object-store-failures). A database
failure can leave the object-store gauge stale. Even if both gauges are 1, a transient connection,
database transaction or object operation can have failed during the tick; the second query names
that call's dependency, operation and outcome. If neither explains the alert, correlate the tick's
bounded outcome with the database and object-store checks before assigning a cause. Stop and escalate if the cause remains unclear.

Each tick reports only its highest-priority outcome. A `dependency_failure` can mask a review
or a durable posting awaiting archive from that same tick. After recovery, confirm both
dependencies are ready and use the [grouped receipt-count query](#statement-review-and-archive-recovery)
to check for remaining review or archive work. A cleared alert alone does not prove recovery.

### Object-store failures

`PaymentObjectStoreNotReady` classifies startup/readiness loss.
Check the Payment MinIO tenant, workload Secret key inventory, CA/hostname trust, scoped
NetworkPolicy and `payments-import` versioning. Use the workload identity for bounded location,
list, put/get and exact-version delete checks as defined by the deployment runbook. Confirm denial
on a known outside bucket. Never repeat the accepted current-name delete capability and never
retain an object key. Recovery requires readiness 1 and a later bounded statement outcome; it does
not authorize an active deployed schedule.

### Worker stalls and disabled controls

`PaymentEventStalled` requires registration worker enabled 1 and in-flight age above 30 seconds
for the same event type for two minutes. Three retries after 1, 2 and 4 seconds, each with its
bounded account operation, finish well within 30 seconds. `PaymentStatementStalled` requires statement worker enabled 1 and age
above 300 seconds for two minutes. Confirm the expected enabled setting and whether the same
work item is still in flight. An `idle` statement tick is healthy. A disabled worker must not
trigger a stall alert from an old age sample. Missing worker series indicates telemetry loss,
not a disabled or idle worker. Use the disposable fixtures to test these rules.

## Disposable incident walkthroughs

The rule fixture exercises a common incident from healthy HTTP traffic through elevated error
ratio to recovery, with the 20-request gate and wrong-service controls. Follow
`PaymentServiceErrorRate` to [Service errors and latency](#service-errors-and-latency), confirm the
unexpected outcome ratio, then confirm it clears after the five-minute window contains no new
unexpected failures.

The worker fixtures exercise registration failure/commit failure/stall and statement
review/pending-archive/dependency-failure/stall from healthy through firing to cleared. Follow the
registration alert to [Registration event failures](#registration-event-failures)
and verify committed-next is unchanged. Follow the pending-archive alert to
[Statement review and archive recovery](#statement-review-and-archive-recovery) and verify the
exact-version retry leaves the credit count unchanged. Disabled registration and idle/disabled
statement controls must produce no worker alert.

## Alert response index

| Alerts | First response |
| --- | --- |
| `PaymentServiceErrorRate`, `PaymentHighLatency` | [Service errors and latency](#service-errors-and-latency). |
| `PaymentResourcePressure`, `PaymentUnavailable`, `PaymentUnexpectedRestart` | [Resource pressure and unavailability](#resource-pressure-and-unavailability), then [Release identity mismatch](#release-identity-mismatch). |
| `PaymentTelemetryMissing`, `PaymentTelemetryDeliveryFailure`, `PaymentTelemetryBacklog` | [Missing or failing telemetry](#missing-or-failing-telemetry). |
| `PaymentDatabaseNotReady` | [Database readiness](#database-readiness). |
| `PaymentDatabasePoolPressure`, `PaymentDatabasePoolTimeouts` | [Database pool pressure and timeouts](#database-pool-pressure-and-timeouts). |
| `PaymentObjectStoreNotReady` | [Object-store failures](#object-store-failures). |
| `PaymentStatementDependencyFailure` | [Statement dependency failures](#statement-dependency-failures). |
| `PaymentEventFailure`, `PaymentEventCommitFailure` | [Registration event failures](#registration-event-failures). |
| `PaymentEventStalled`, `PaymentStatementStalled` | [Worker stalls and disabled controls](#worker-stalls-and-disabled-controls). |
| `PaymentStatementReview`, `PaymentStatementPendingArchive` | [Statement review and archive recovery](#statement-review-and-archive-recovery). |

Do not change thresholds, windows or selectors to hide missing or firing data.

## Restoration and cleanup

For application source, image, configuration or network mismatch, stop monitoring acceptance and
use the deployment recovery procedure. QA workload recovery is a reviewed Git change plus Flux
reconciliation; never patch or scale the Deployment from this runbook.

To restore existing monitoring objects, first require the captured UIDs to still identify only
`qa-payment-service` and `qa-payment-dashboard`. In an isolated checkout of the captured accepted
revision, rerun source validation, render the prior assets and apply only those two exact objects
through the guarded owners under separate restore authorization. Read back their stable `spec` and
`data` payloads and compare them byte-for-byte with `prior-rule-source.json` and
`prior-dashboard-source.json`. Follow the live restore with the reviewed repository revert needed
for durable source ownership.

For a proven first installation, deletion needs separate authorization for exactly the Payment
PrometheusRule and ConfigMap. Verify exact absence and continued shared-monitoring health. Do not
delete Grafana/Prometheus releases, PVCs, Alloy, the Payment workload, dependencies,
Kafka progress, statement receipts, accounting entries or another service's assets.

Stop foreground UIs and port-forwards with Ctrl+C and verify their owned processes ended. Remove
the local evidence directory only after retaining the sanitized operational evidence. Never use
broad process, namespace or Kubernetes selectors for cleanup.

## Evidence limits

Retain reviewed base/head/source identities, rendered hashes, server admission and
apply/read-back results, resource UIDs, full application source/image/tag/digest/runtime/Pod chain,
Flux source/applied revisions, both worker modes, bounded query/alert outcomes, recovery result and
owned cleanup. Record source, fixture, disposable and live evidence separately.

Do not retain credentials, Secret values, database URLs, raw errors, event bodies, policy/account
identifiers, amounts, object keys, statement rows or Kafka record values. Another service's pass,
a source-only check, a mutable image tag or an enabled/disabled observation is not proof of Payment
qualification. This runbook does not authorize live writes, worker changes, offset changes or
financial-data operations.
