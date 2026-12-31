<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Product observability runbook](#product-observability-runbook)
  - [Signal paths and ownership](#signal-paths-and-ownership)
  - [Configuration and identity](#configuration-and-identity)
  - [Source and local validation](#source-and-local-validation)
  - [QA preflight](#qa-preflight)
  - [Staged apply and enablement](#staged-apply-and-enablement)
  - [Grafana UI workflow](#grafana-ui-workflow)
    - [Open the Product dashboard](#open-the-product-dashboard)
    - [Inspect metrics](#inspect-metrics)
    - [Inspect logs](#inspect-logs)
    - [Inspect traces](#inspect-traces)
  - [Investigation queries](#investigation-queries)
  - [Loss, recovery, and cardinality](#loss-recovery-and-cardinality)
  - [Rollback and cleanup](#rollback-and-cleanup)
  - [Evidence checklist](#evidence-checklist)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Product observability runbook

Use this runbook to validate Product telemetry, provision QA monitoring, investigate alerts, or
recover from a telemetry regression. Run commands from the repository root. Prepare the pinned
tools and Docker for disposable checks using [CONTRIBUTING](../../CONTRIBUTING.md). For QA
work, use the [deployment runbook](deployment-runbook.md) to identify the exact Product release
and the [cluster procedures](../../k8s/cluster-apps-how-tos.md#observability-qa) for shared monitoring.

Flux owns the Product workload. Prometheus/Grafana and Alloy use the Helm targets in
[`k8s/Makefile`](../../k8s/Makefile); Product rules and dashboards use their guarded apply targets.
The repository root Makefile includes the validation targets in
[`k8s/tests/validation.mk`](../../k8s/tests/validation.mk). Do not edit live configuration,
monitoring assets, or workloads by hand.

## Signal paths and ownership

```mermaid
flowchart LR
    Product[Go Product] -->|OTLP gRPC: traces and metrics| Alloy[Grafana Alloy]
    Product -->|JSON stdout| PodLog[Pod log files]
    PodLog --> Alloy
    Alloy -->|OTLP| Tempo[Tempo]
    Alloy -->|remote write| Prometheus[Prometheus]
    Alloy -->|Loki write| Loki[Loki]
    Prometheus --> Grafana[Grafana dashboard and alerts]
    Loki --> Grafana
    Tempo --> Grafana
```

| Concern | Durable owner | Live owner |
| --- | --- | --- |
| Product instrumentation and configuration | `services/product-service/` and `k8s/apps/svc/product/` overlays | Product release plus Flux `qa-product-api` |
| Alloy program, image, chart, and RBAC | `k8s/overlays/qa/infra/alloy/` and `k8s/Makefile` | Helm release `qa-alloy` |
| Prometheus/Grafana base | `k8s/overlays/qa/infra/prometheus/` and `k8s/Makefile` | Helm release `qa-prometheus` |
| Product alerts | `k8s/observability/services/product/alerts.yaml` | Guarded `prometheus-rules-apply` target |
| Product dashboard | `k8s/observability/services/product/dashboard.json` | Guarded `grafana-dashboard-apply` target and Grafana sidecar |
| QA target coordinates | `k8s/observability/environments/qa.json` | Flux and the named Kubernetes resources |
| Kubernetes tests and verification | `k8s/tests/validation.mk` | Included explicitly by the repository root `Makefile`; invoke its public targets from the repository root |

Application reads, management probes, and shutdown do not depend on a collector. Export is
bounded and asynchronous. When Alloy or a backend is unavailable, preserve Product availability,
observe the bounded delivery counters, and investigate the signal path separately.

## Configuration and identity

Normal local development and base manifests use `OTEL_ENABLED=false`. The QA overlay enables
telemetry through the internal Alloy OTLP/gRPC endpoint and requires a fixed identity:

| Setting | Disabled mode | Enabled QA mode |
| --- | --- | --- |
| `OTEL_ENABLED` | `false` | `true` |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | Unset or ignored | `http://qa-alloy.qa-monitoring.svc.cluster.local:4317` |
| `OTEL_EXPORTER_OTLP_TIMEOUT` | `2s` default | `2s` |
| `DEPLOYMENT_ENVIRONMENT` | `development` | `qa` |
| `SERVICE_NAME` | `product-service` default | `product-service` |
| `SERVICE_VERSION` | `development` | Immutable `git-<first 12 lowercase image source revision characters>` |
| `SERVICE_INSTANCE_ID` | Pod UID from the base Deployment; local process identity outside Kubernetes | Pod UID from the Downward API |

Product release preparation derives the QA version from the image source revision, which it
verifies against the image's OCI revision. It gives that version to the API Flux owner as
`PRODUCT_SERVICE_VERSION`. The QA overlay maps that one value to `SERVICE_VERSION` and the
Deployment and Pod version labels. A manifest-only promotion keeps the version. The image digest
and the configuration revision that Flux applies remain separate release evidence.

The Go SDK emits six application-owned resource values. Alloy adds the cluster, namespace, Pod,
and container identity. The active Product identity is `service.name=product-service` with
`insurance_hub.service.implementation=go`.

Request metrics allow only `list|get`, `http|grpc`, the eight reviewed outcomes, and their bounded
HTTP or gRPC status. Dependency metrics allow only `postgresql`, `list_products|get_product`, and
`success|error|cancelled|deadline_exceeded`; the readiness gauge allows only `gateway` and
`postgresql`. Completion logs contain constant messages and the reviewed request fields;
trace and span IDs remain JSON fields. Product codes, raw paths, query strings, caller identity,
headers, database addresses, SQL parameters, payloads, arbitrary errors, and stack traces are not
telemetry fields. The [Product instrumentation](internal/telemetry/telemetry.go),
[ServiceKit logger](../../libs/servicekit/logger/logger.go), [Alloy pipeline](../../k8s/overlays/qa/infra/alloy/config.alloy),
and [Product monitoring checks](../../k8s/observability/services/product/monitoring.json) own the
emitted fields and the backend expectations.

## Source and local validation

Run source validation before any shared-environment operation:

```sh
make -C services/product-service check-go-pr FORMAT_SCOPE=all
make go-svc-image-check SVC_NAME=product
make -C services/product-service test-tooling
make go-svc-deploy-check SVC_NAME=product
make go-svc-deploy-test-tooling SVC_NAME=product
make check-observability
```

The disabled telemetry suite starts a listener at the configured exporter endpoint and launches
the production process twice at each supported log level. It proves zero collector connections,
successful reads, completion logs, health, and bounded graceful shutdown:

```sh
make -C services/product-service test-integration \
  INTEGRATION_SUITE=telemetry FIXTURE_SET=qa
```

The enabled disposable backend suite runs a real Product process against pinned Prometheus, Loki,
Tempo, and Alloy components without using QA:

```sh
make test-observability-backends OBSERVABILITY_SERVICE_DOMAIN=product
```

Run the [fixed Product validation profile](../../k8s/observability/services/product/acceptance.json)
in restartable phases. Leave the service selection at Product. Each phase validates its candidate
identity and replaces only its own evidence file. The aggregate rejects missing, stale, or mixed
candidate evidence:

```sh
make test-observability-acceptance-overhead-1
make test-observability-acceptance-overhead-2
make test-observability-acceptance-overhead-3
make test-observability-acceptance-healthy
make test-observability-acceptance-recovery
make test-observability-acceptance-aggregate
```

`test-observability-acceptance-smoke` exercises the lifecycle with reduced timings. Its output is
tooling evidence and does not satisfy the fixed acceptance budget.

## QA preflight

Work from a clean checkout of the reviewed canonical `main` revision. Synchronize clocks and set
the active Kubernetes context and namespace explicitly:

```sh
kubectl config use-context qa-insurance-hub
kubectl config set-context --current --namespace=qa-svc
kubectl --context qa-insurance-hub -n flux-system get kustomization qa-product-api
product_source=$(kubectl --context qa-insurance-hub -n flux-system get kustomization \
  qa-product-api -o jsonpath='{.spec.sourceRef.name}')
kubectl --context qa-insurance-hub -n flux-system get gitrepository "$product_source"
```

Use the GitRepository named in the Kustomization's `spec.sourceRef.name`. Record the full
40-character Product release revision and require ready source and Kustomization conditions with
matching source and applied revisions. Verify the active workload, restricted reader, internal
Services and endpoints, immutable Product image, catalog/schema identity, and gateway reads.
Check the installed charts, Helm revisions, storage, existing routes, capacity, and rollback points.

To verify disabled mode, run the read-only verifier against an explicitly deployed disabled
revision. QA normally runs with telemetry enabled. Do not disable healthy QA telemetry just to run
this check; use the disposable suite for normal disabled-mode regression testing.

```sh
make verify-product-observability \
  ENV_NAME=qa SVC_NAME=product VERIFY_MODE=disabled \
  VERIFY_SOURCE_REVISION='<full-40-character-revision>'
```

The verifier performs no deployment or backend shutdown. In disabled mode it checks coordinates,
Flux identity, Product rollout and image IDs, effective telemetry mode, health, and a real catalog
read. Enabled mode also checks the rules and immutable dashboard identity. It creates loopback-only
port-forwards and closes every child on success or failure. Its JSON output contains no credentials
or raw Secret values.

Stop before applying if the checkout is dirty, the selected revision is not reconciled, chart or
image identities drift, Product or its gateway route is unhealthy, clocks are unsynchronized,
capacity is insufficient, or an existing telemetry route is failing.

## Staged apply and enablement

Capture sanitized before-state: Git and Flux revisions, Product image ID and Pod UID, Helm release
revisions and effective versions, configuration checksums, PVC state, readiness, rule/dashboard
inventory, existing route counters, and representative Prometheus, Loki, and Tempo
queries. Never record Secret data or credential-bearing URLs.

For provisioning or an approved monitoring change, run only the stages being changed. Verify each
stage before running the next:

```sh
# The active context must be qa-insurance-hub. These targets select qa-monitoring.
make -C k8s prometheus-stack-install
make -C k8s prometheus-rules-apply ENV_NAME=qa SVC_NAME=product
make -C k8s grafana-dashboard-apply ENV_NAME=qa SVC_NAME=product
make -C k8s alloy-install
```

After Prometheus/Grafana, verify the remote-write receiver, ready stack, bound 1 GiB Grafana PVC,
normal scrape ingestion, exact ten-rule inventory, dashboard UID
`insurance-hub-product-service`, file-provider immutability, and unrelated rule/dashboard
preservation. Replace a Grafana Pod and prove the provisioned dashboard returns unchanged.

After Alloy, verify the pinned chart and application versions from its Make owner, the reviewed
config checksum and RBAC, workload readiness, and zero delivery failures or backlog. Recheck
existing trace, log, and remote-write routes, configuration reload, and synthetic Product signals. Abort if any existing route regresses.

For an enablement or configuration change, update the non-secret settings in the
[QA Product overlay](../../k8s/overlays/qa/svc/product/kustomization.yaml), keep the internal Alloy
endpoint, and advance the Product release as described in the [deployment runbook](deployment-runbook.md).
Let Flux roll the ConfigMap hash. Do not apply Product manifests directly, point Flux at a feature branch,
suspend reconciliation, or combine enablement with an unreleased image.

After Flux reports the reviewed revision applied, return the active namespace to `qa-svc` and run:

```sh
kubectl config set-context --current --namespace=qa-svc
make verify-product-observability \
  ENV_NAME=qa SVC_NAME=product VERIFY_MODE=enabled \
  VERIFY_SOURCE_REVISION='<full-40-character-revision>'
```

Enabled verification performs the disabled checks, sends a traced Product list request, and waits
for the exact Pod identity in Prometheus, a correlated completion log in Loki, the trace in Tempo,
and zero firing Product alerts. Preserve its output with the Flux revision, new Pod UID and
image ID, effective safe settings, and rollout state.

## Grafana UI workflow

### Open the Product dashboard

Confirm that the active context is QA, then start the repository-owned foreground port-forward:

```sh
kubectl config current-context
make -C k8s grafana-ui
```

Require `qa-insurance-hub` from the context check. Keep that terminal open, visit
`http://localhost:3000`, and authenticate with the current QA Grafana credentials. Stop the
port-forward with `Ctrl+C` when the investigation is complete. Do not copy credentials into an
evidence record.

In Grafana, open **Dashboards**, search for **Insurance Hub / Product service**, and select the
dashboard with UID `insurance-hub-product-service`. Set **Environment** to `qa` and
**Implementation** to `go`. The dashboard defaults to the last hour in the browser's timezone and
refreshes every 30 seconds. For an incident or acceptance record, choose a time range that covers
the request or alert window plus telemetry delivery time; use an absolute UTC range when another
operator must reproduce the view.

The dashboard is provisioned with UI updates and deletion disabled. Use **Explore** for temporary
queries. Make durable query or panel changes in
`k8s/observability/services/product/dashboard.json`, validate them with
`make monitoring-assets-check ENV_NAME=qa SVC_NAME=product`, and apply the reviewed source through
the guarded dashboard target.

### Inspect metrics

Use the Prometheus-backed panels in this order:

1. Start with **Request rate**, **Service error rate**, and **Request latency percentiles** to
   establish traffic, bounded outcomes, and the affected interval. Every HTTP request also crosses
   the local gRPC server, so the error-rate and latency panels and alerts count
   `transport="grpc"`, which observes each request exactly once.
2. Compare **PostgreSQL and pool latency** with **Database pool pressure** to distinguish
   PostgreSQL call time from connection acquisition and saturation. **PostgreSQL call outcomes**
   shows the failure ratio, and **Database readiness** shows whether readiness withdrew because of
   PostgreSQL. The pool panels and alerts are grouped by `db_client_connection_pool_name`.
3. Check **Go runtime** and **Pod CPU and memory** for process or container pressure.
4. Check **Readiness and restarts**, which includes the `gateway` readiness series, and
   **Telemetry delivery health** before attributing missing data to the Product service.

Open a panel's menu and select **Explore** when the aggregate view needs refinement. Keep the
Prometheus data source and dashboard time range, then add an operation, transport, outcome, Pod, or
instance filter supported by the existing series. Use the canonical PromQL selector below as a
freshness and identity check. Zero request rate with a current Go runtime sample is legitimate idle
time. An available Product deployment without a current runtime sample is missing telemetry.

### Inspect logs

Open **Explore**, select the Loki data source, set the same time range, and run the canonical LogQL
selector below. The dashboard's **Failed and slow-request investigation logs** panel focuses on
unexpected and deadline outcomes; remove its outcome filter in Explore when successful or
invalid-request completion records, such as a missing product, are also relevant.

Expand a log row and inspect `operation`, `transport`, `outcome`, `duration_ms`, the applicable
HTTP or gRPC status, and `trace_id`. A slow-request search can append
`| duration_ms >= 250` after `| json`. Copy the exact `trace_id` from the parsed fields for trace
correlation. Trace and span IDs remain fields rather than Loki index labels.

### Inspect traces

Open **Explore**, select the Tempo data source, and either look up the copied trace ID or run the
canonical TraceQL selector below. A successful Product read contains one transport server span
and one `postgresql list_products` or `postgresql get_product` client span, which covers pool
acquisition and the query. An HTTP read adds the `GET <route>` server span before the gRPC server
span.

Check the service, environment, implementation, version, and instance identity before comparing
span durations. For a slow read, compare the server span duration with pool acquisition and
PostgreSQL call time. For a failed read, inspect the bounded Product outcome and safe error
type. The trace must not contain product codes, raw request paths, SQL text or parameters,
credentials, or payload data.

Use one investigation window and move through the signals in this order:

```text
alert or unusual metric
  -> narrow the dashboard time range
  -> inspect matching completion logs
  -> copy trace_id
  -> inspect the Tempo trace
  -> compare request, pool, database, runtime, and pod timing
```

## Investigation queries

Use the dashboard first to split by environment and implementation, then correlate one trace ID.
Canonical selectors are:

```promql
insurance_hub_product_requests_total{
  service_name="product-service",
  deployment_environment_name="qa",
  service_implementation="go"
}
```

```logql
{service_name="product-service", deployment_environment_name="qa",
 service_implementation="go"} | json
```

```traceql
{ resource.service.name = "product-service" &&
  resource.insurance_hub.service.implementation = "go" &&
  resource.deployment.environment.name = "qa" }
```

Start with `ProductServiceErrorRate` by finding failed operations in logs and traces, then check
PostgreSQL health. For `ProductHighLatency`, split operation and transport before inspecting pool
wait, PostgreSQL call duration, and a slow trace. For `ProductDatabaseNotReady`, confirm `/readyz`
is `503` while `/livez` stays `200`, then inspect the Product PostgreSQL cluster, the reader Secret,
its CA and the NetworkPolicy; reads return `internal_error` until it recovers. For
`ProductDatabasePoolPressure` or
`ProductDatabasePoolTimeouts`, inspect pool utilization, wait time, database latency, and database
capacity; do not raise the pool maximum without review.

For `ProductResourcePressure`, correlate load, Go runtime signals, throttling, pod events, and the
last rollout. For `ProductUnavailable`, inspect rollout, readiness, events, image pull,
configuration, and database access. For `ProductUnexpectedRestart`, inspect the prior container
state, safe logs, events, memory/CPU pressure, and rollout identity.

`ProductTelemetryMissing` means a Product replica is available without its runtime series. Check
effective Product settings, current Pod UID, Alloy receiver health, remote write, and the active
series identity. Legitimate zero request traffic does not fire this rule.
`ProductTelemetryDeliveryFailure` identifies drops or failed exports; isolate Loki, remote write,
or OTLP span export while keeping reads available. `ProductTelemetryBacklog` identifies sustained
remote-write lag or exporter queue pressure; check backend reachability, WAL/queue state, and the
accepted 120-second recovery budget.

## Loss, recovery, and cardinality

Exercise backend loss and recovery only in the disposable acceptance environment. Product reads,
probes, and shutdown must remain available. Use the loss and duplication limits in the
[Product validation profile](../../k8s/observability/services/product/acceptance.json). New
trace/log correlation must return within 15 seconds, new metrics within 30 seconds, and queues
must return to a healthy state within 120 seconds.

Vary Product codes and trace IDs during acceptance and require no change in span-name inventory,
metric series identity, or Loki stream identity. Enforce 800 Product application/runtime series
per active instance and eight Loki streams with exactly eight approved index labels. A new label,
dimension, span name, field, or sampling policy requires a reviewed contract change; do not tune
the ceiling from an observed result.

## Rollback and cleanup

For a Product image or configuration regression, restore `OTEL_ENABLED=false` or the last accepted
image/configuration through a reviewed Git change on `main`. Let Flux reconcile, then verify
direct and gateway Product reads, health, endpoints, image/config identity, and the expected
telemetry mode. Manual scaling, direct Product apply, and Flux suspension are not durable rollback
paths.

For an Alloy regression, restore the revision captured immediately before the change:

```sh
helm rollback qa-alloy '<captured-revision>' \
  --kube-context qa-insurance-hub --namespace qa-monitoring --wait --timeout 5m
```

For a Prometheus/Grafana regression, use the equivalent rollback for `qa-prometheus`. Helm rollback
does not restore separately applied Product rules or dashboard assets; check out their accepted
repository revision and reapply them with the guarded targets. Follow every live rollback with a
reviewed repository revert so the next install cannot reapply the failed intent. Do not delete or
roll back shared telemetry backends, databases, PVCs, gateway resources, or the Product reader
Secret.

The read-only verifier owns and closes only the port-forwards it starts. Disposable targets remove
their containers, networks, temporary files, and controlled evidence on failure. Inspect remaining
resources after an interrupted run before retrying. Never use a broad process kill as routine
cleanup on a shared workstation.

## Evidence checklist

Keep a sanitized operation record in the approved operational evidence location.
For each source, disposable, Helm, Flux, and live verification result, record:

- UTC start/end, operator, command, result, and whether the source is local, hosted CI, disposable,
  or shared QA;
- full Git source and Flux applied revisions, release run, image tag/digest/ID, Deployment
  generation, ConfigMap identity, Pod UIDs, and ready endpoints;
- Helm release revisions, chart/application versions, values/config checksums, ready workloads,
  PVC state, and rollback revisions;
- sanitized backend queries and results, dashboard UID, all ten alert states, route and delivery
  counters, cardinality inventory, workload totals, latency/resource budgets, fault windows, loss,
  duplicates, and recovery times;
- gateway continuity, unchanged catalog/schema identity, cleanup results, and unresolved findings.

Exclude passwords, tokens, Secret YAML, credential-bearing URLs, Product payloads, and arbitrary
error text. Source validation, hosted release, Flux reconciliation, Helm rollout, and backend
acceptance are separate evidence sources; one does not imply another.
