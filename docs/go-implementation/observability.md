<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Observability](#observability)
  - [Signal path](#signal-path)
  - [Ownership](#ownership)
  - [Parts and services](#parts-and-services)
  - [Naming, units, buckets and labels](#naming-units-buckets-and-labels)
  - [Common signals](#common-signals)
    - [Serving](#serving)
    - [Readiness](#readiness)
    - [Runtime](#runtime)
    - [Platform signals](#platform-signals)
  - [Specific signals](#specific-signals)
    - [PostgreSQL pool](#postgresql-pool)
    - [Dependency calls](#dependency-calls)
    - [Kafka producer](#kafka-producer)
    - [Kafka consumers](#kafka-consumers)
    - [Bank statement imports](#bank-statement-imports)
    - [Document lookup](#document-lookup)
    - [Chat WebSocket](#chat-websocket)
  - [Alerts](#alerts)
  - [Dashboards](#dashboards)
  - [Trace propagation and log correlation](#trace-propagation-and-log-correlation)
  - [Verification](#verification)
  - [Intentional differences](#intentional-differences)
  - [Scaffold](#scaffold)
  - [Service references](#service-references)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Observability

This guide describes how the Insurance Hub Go services and the
[Go service scaffold](../../templates/go-service) make themselves observable: the traces, metrics
and logs they emit, the alerts and dashboards built on them, how a request is followed across
services, and how to verify a service. It owns the shared conventions and explains each difference
that remains between the services. Each service's README describes its own signals, and its
observability runbook owns the commands and queries; the [service references](#service-references)
link to them.

Related guides own the neighbouring topics:

- [Dependency access](dependency-access.md#dependency-telemetry): the dependency telemetry model,
  its call and readiness values and its readiness alert.
- [Kafka messaging](kafka-messaging.md): the event topics, the producer and the consumers whose
  event signals are described here.
- [Service identity](service-identity.md): the resource identity every signal carries.

## Signal path

```mermaid
flowchart LR
    Service[Go service] -->|OTLP/gRPC: traces and metrics| Alloy[Grafana Alloy]
    Service -->|JSON stdout| PodLogs[Pod log files]
    PodLogs --> Alloy
    Alloy -->|OTLP| Tempo[Tempo]
    Alloy -->|remote write| Prometheus[Prometheus and alert rules]
    Alloy -->|push| Loki[Loki]
    Alloy -.->|scrape: delivery metrics| Prometheus
    Kubernetes[kube-state-metrics and kubelet] -.->|scrape: platform metrics| Prometheus
    Tempo --> Grafana[Grafana]
    Prometheus --> Grafana
    Loki --> Grafana
```

Every service exports traces and metrics over OTLP/gRPC to Grafana Alloy and writes structured
JSON logs to stdout, which Alloy collects from the Pod log files. Alloy forwards traces to Tempo,
metrics to Prometheus and logs to Loki, and Grafana reads all three. Prometheus also scrapes the
Kubernetes and Alloy metrics that the platform and telemetry delivery alerts use. No service talks
to a backend directly. Export is bounded and asynchronous, so an unavailable collector or backend
never blocks a request; the [telemetry delivery alerts](#alerts) report the loss instead.

The services send everything through one collector instead of writing to each backend:

- **One endpoint.** A service knows only the collector's OTLP endpoint and its own stdout. The
  backend addresses, protocols and write settings live in the collector configuration, so a
  backend can move or be replaced without a service release.
- **Identity in one place.** The collector adds the Pod's Kubernetes metadata and the environment,
  and drops traces and metrics whose service name, version or instance ID does not match the Pod
  that sent them.
- **Admission.** Only admitted names and attributes reach the backends. This second guard, behind
  each service's bounded labels, keeps an unplanned signal from adding cardinality or a private
  value.
- **Delivery off the request path.** Memory limiting, batching, retries and bounded queues run in
  the collector. A service keeps only its small nonblocking export queue, so a slow backend costs
  collector capacity, not service latency or memory.
- **One place to watch delivery.** The collector's own metrics show dropped, failed and queued
  signals for every service, which is what the telemetry delivery alerts read.
- **Logs without a client.** The collector reads the Pod logs and attaches the bounded identity
  labels, so no service needs a log shipper or a Loki client.

The cost is one more hop and one shared component: a collector fault affects every service at
once. That is why its delivery has its own alerts, and why export never blocks a service.

The QA collector admits only the metric names and the attributes listed in
[its configuration](../../k8s/overlays/qa/infra/alloy/config.alloy) and drops everything else. A
new or renamed signal is admitted there before the release that emits it.

## Ownership

| Owner | Responsibility |
| --- | --- |
| [ServiceKit telemetry package](../../libs/servicekit/telemetry) | Providers and exporters, the Go runtime metrics, the `ServiceScope` and `RuntimeScope` scopes, the `Outcome*` constants and `ErrorOutcome`, the `LatencyView` and `PoolWaitTimeView` histogram views, and the PostgreSQL pool and dependency observers |
| Each service's `internal/telemetry` | Its request, event and other service-specific instruments, its metric views, and the declared dependency, operation and readiness values it passes to the dependency observer |
| Each service's adapters | Their own small observer interfaces, and the mapping of business results to a successful or invalid call |
| `k8s/observability/services/<service>/` | The alerts (`alerts.yaml`) and their tests (`alerts.test.yaml`), the dashboard (`dashboard.json`), the monitoring record (`monitoring.json`), the acceptance budgets (`acceptance.json`) and the dashboard test fixture (`fixture.json`) |
| QA collector configuration | Which names and attributes reach the backends |
| Each service's observability runbook | The Grafana workflow, the canonical queries and the QA verification commands |

## Parts and services

The signals are grouped into parts. Services that share a part emit the same signals for it and
alert on it the same way.

| Part | Services |
| --- | --- |
| Serving (HTTP and gRPC requests) | Product, Pricing, Policy, Document, Payment, Policy Search, Dashboard |
| Serving (WebSocket handshakes) | Chat |
| Readiness, runtime, availability, restarts, resource pressure, telemetry delivery | All eight |
| PostgreSQL pool and calls | Product, Pricing, Policy, Document, Payment |
| Elasticsearch | Policy Search, Dashboard |
| Object storage | Document, Payment |
| Kafka producer | Policy |
| Kafka consumers | Policy Search, Dashboard, Document, Payment |
| Upstream gRPC | Policy (Product and Pricing) |
| JSReport rendering | Document |
| Document lookup | Document |
| Bank statement imports | Payment |

## Naming, units, buckets and labels

- **Names.** Service instruments and their attributes are named `insurance_hub.<domain>.…`, where
  the domain is the service name with underscores: `product`, `pricing`, `policy`, `document`,
  `payment`, `policy_search`, `dashboard`, `chat` and the scaffold's `scaffold`. OpenTelemetry
  semantic-convention names keep their standard form: `db.client.connection.*`,
  `http.response.status_code`, `rpc.response.status_code`, `http.route` and `error.type`.
- **Prometheus form.** The exporter replaces dots with underscores and adds unit and type
  suffixes. `insurance_hub.policy.requests` becomes `insurance_hub_policy_requests_total`, and
  `insurance_hub.policy.request.duration` becomes
  `insurance_hub_policy_request_duration_seconds_bucket`, `_sum` and `_count`. Gauges and up-down
  counters get no type suffix. Resource attributes become the datapoint labels `service_name`,
  `service_namespace`, `service_version`, `service_instance_id`, `deployment_environment_name`
  and `service_implementation`.
- **Units.** Durations and ages are in seconds (`s`), memory in bytes (`By`), and counts use a
  curly-brace unit that names the thing counted, such as `{request}`, `{event}`, `{connection}` or
  `{dependency}`.
- **Buckets.** Every request, dependency, event, statement-import and handshake duration
  histogram uses ServiceKit's `LatencyView`: 14 explicit bounds from 5 ms to 10 s (0.005, 0.01,
  0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5 and 10). The pool wait time uses
  `PoolWaitTimeView`, from 1 ms to 10 s. The SDK default bounds start at 5 s and cannot resolve
  these latencies.
- **Labels.** Every label value comes from a fixed set declared in code. A value outside the set
  is recorded as `unknown` (or as the set's failure value, such as `error`), never as the raw
  input. Labels never carry a path, query, payload, error text, credential, object key, or
  customer, policy or payment value.
- **Scopes.** The meter and tracer scope of every service instrument and of the ServiceKit
  observers is `insurance-hub/service`; the Go runtime metrics use `insurance-hub/service/runtime`.
- **Library instrumentation.** `otelhttp` and the `otelgrpc` server and client handlers create the
  transport spans and propagate trace context, but each gets a no-op meter provider. The service's
  own request metrics are the serving contract, so no `http.server.*` or `rpc.*` library metric is
  emitted.

## Common signals

### Serving

| Instrument | Kind | Unit | Labels |
| --- | --- | --- | --- |
| `insurance_hub.<domain>.requests` | counter | `{request}` | `operation`, `transport` (`http` or `grpc`), `outcome`, and `http.response.status_code` or `rpc.response.status_code` |
| `insurance_hub.<domain>.request.duration` | histogram | `s` | the same |

- **Outcomes** are `success`, `invalid_request`, `cancelled`, `deadline_exceeded` and
  `internal_error`. Every outcome except `success` sets `error.type` to the outcome and the span
  status to `Error`.
- **Spans.** The HTTP server span comes from `otelhttp` and is named after the matched route, such
  as `POST /pricing/calculate`, or `unmatched`. A matched span carries the path template as
  `http.route`; the route is never a metric label. The gRPC server span comes from `otelgrpc`. No
  service adds an application span to a request.
- **Two transports per HTTP request.** The HTTP server translates each request into a call on the
  service's own gRPC server, so an HTTP request is recorded once with `transport="http"` and once
  with `transport="grpc"`. Direct gRPC callers are recorded only with `grpc`. The error-rate and
  latency alerts and panels therefore count `transport="grpc"`, which sees every request exactly
  once.
- **Completion log.** Each request writes one completion record with `operation`, `transport`,
  `outcome`, the final status code and `duration_ms`. It carries no route. Its message is
  `request completed`, and `Product request completed` in Product, so a `|= "request completed"`
  line filter finds the records of every service.

### Readiness

`insurance_hub.<domain>.dependency.ready` records 1 or 0 for each readiness check the service
evaluates, including the HTTP server's `gateway` connection to the local gRPC server. The
[dependency access guide](dependency-access.md#startup-and-readiness) lists each service's checks.
Chat has no dependency, and its readiness reflects only its own listeners.

### Runtime

ServiceKit registers the same Go runtime metrics in every service: `go.memory.used` (by
`go.memory.type`), `go.memory.limit`, `go.memory.allocated`, `go.memory.allocations`,
`go.memory.gc.goal`, `go.memory.gc.cycles`, `go.goroutine.count` and `go.processor.limit`.
`go_goroutine_count` also serves as the freshness signal of every service: its absence while the
Deployment has an available replica means that telemetry stopped arriving.

### Platform signals

Availability, restarts, resource pressure and telemetry delivery come from Kubernetes and the
collector, not from the services: `kube_deployment_*`, `kube_pod_container_status_restarts_total`,
`container_memory_working_set_bytes` and `container_cpu_usage_seconds_total`, and Alloy's own
`loki_write_*`, `prometheus_remote_storage_*` and `otelcol_exporter_*` metrics.

## Specific signals

### PostgreSQL pool

ServiceKit's pool observer reports, for each named pool:

| Instrument | Kind | Unit | Labels |
| --- | --- | --- | --- |
| `db.client.connection.count` | observable up-down counter | `{connection}` | `db.client.connection.pool.name`, `db.client.connection.state` (`idle` or `used`) |
| `db.client.connection.max` | observable up-down counter | `{connection}` | `db.client.connection.pool.name` |
| `db.client.connection.timeouts` | counter | `{timeout}` | `db.client.connection.pool.name` |
| `db.client.connection.wait_time` | histogram | `s` | `db.client.connection.pool.name` |

The wait is recorded on every acquisition. A timeout is counted only when the acquisition deadline
expired while the caller was still waiting, so a cancelled request is not a pool timeout.

### Dependency calls

Every call to PostgreSQL, Elasticsearch, the object store, JSReport or an upstream gRPC service
goes through ServiceKit's dependency observer. It opens the client span `<dependency> <operation>`,
records `insurance_hub.<domain>.dependencies` and `.dependency.duration`, and logs
`dependency completed`. The [dependency access guide](dependency-access.md#dependency-telemetry)
owns this model, its dependency and operation values and its outcome set.

### Kafka producer

Policy records each outbox publication as `insurance_hub.policy.events` and
`insurance_hub.policy.event.duration`, labelled `event.type` (`registered` or `terminated`) and
`outcome` (`success`, `error` or `cancelled`). The producer span `Kafka policy event publish`
carries only the event type and the outcome.

### Kafka consumers

Policy Search, Dashboard, Document and Payment each emit:

| Instrument | Kind | Unit | Labels |
| --- | --- | --- | --- |
| `insurance_hub.<domain>.events` | counter | `{event}` | `event.type`, `outcome` |
| `insurance_hub.<domain>.event.duration` | histogram | `s` | `event.type`, `outcome` |
| `insurance_hub.<domain>.event.commit.failures` | counter | `{failure}` | `event.type` |
| `insurance_hub.<domain>.event.worker.enabled` | observable gauge | `{worker}` | `event.type` |
| `insurance_hub.<domain>.event.worker.in_flight_age` | observable gauge | `s` | `event.type` |

- **Outcomes** are `success`, `malformed`, `exhausted`, `error` and `cancelled`; any other value
  records `error`. `cancelled` is not a failure: shutdown or a lost partition assignment ends the
  retry, and the next owner of the partition receives the record.
- **Spans.** Each consumer span is named after its event, `Kafka policy registration` or
  `Kafka policy termination`, and continues the producer's trace.
- **Worker state.** `in_flight_age` is the age of the record currently being handled, and 0 when
  idle. Each consumer's readiness also includes its worker: `registration`, plus `termination` in
  Policy Search and `statement` for Payment's statement worker.

### Bank statement imports

Payment's statement worker records `insurance_hub.payment.statement.imports` per tick, labelled
`statement.outcome` (`idle`, `archived`, `review`, `posted_awaiting_archive` or
`dependency_failure`), and `statement.import.duration`. `statement.worker.enabled` and
`statement.worker.in_flight_age` carry no label, because there is one statement worker and no
event type. Each tick is the internal span `bank statement import`.

### Document lookup

Document's document lookup records `insurance_hub.document.lookup.results`, labelled `operation`
and `lookup.outcome`. A full result is `complete`; the other outcomes name why a lookup returned
less than asked: `partial`, `limit_exceeded`, `dependency_unavailable`, `cancelled`,
`deadline_exceeded` or `internal_error`.

### Chat WebSocket

Chat's serving part is the WebSocket session rather than a request:

| Instrument | Kind | Unit | Labels |
| --- | --- | --- | --- |
| `insurance_hub.chat.connections.active` | observable gauge | `{connection}` | — |
| `insurance_hub.chat.handshakes` | counter | `{handshake}` | `handshake.outcome` (`accepted`, `capacity_rejected`, `upgrade_failed`) |
| `insurance_hub.chat.handshake.duration` | histogram | `s` | `handshake.outcome` |
| `insurance_hub.chat.broadcast.deliveries` | counter | `{delivery}` | `broadcast.event` (`join`, `message`, `disconnect`), `broadcast.outcome` (`delivered`, `queue_full`) |
| `insurance_hub.chat.connection.closes` | counter | `{connection}` | `connection.close.reason` (`normal`, `unsupported_data`, `message_too_large`, `slow_peer`, `draining`, `transport_failure`) |
| `insurance_hub.chat.shutdown.failures` | counter | `{failure}` | — |

Each handshake is the server span `Chat WebSocket handshake`. User names, topics, avatars, payloads
and origins are never recorded.

## Alerts

Each service's alerts live in one Prometheus rule group in its `alerts.yaml`. Every alert:

- is named `<Service><Signal>`, such as `PricingDatabasePoolTimeouts` or `DashboardEventStalled`;
- has `warning` severity, a summary, a description and a runbook action;
- selects its own series: alerts on the service's signals by `service_name="<service>-service"`,
  and the platform alerts (`ResourcePressure`, `Unavailable`, `UnexpectedRestart`) by its
  workload (the `qa-svc` namespace, the `qa-<service>-api` Deployment or Pods and the
  `<service>-api` container), because Kubernetes series carry no service attribute.
  `TelemetryMissing` uses both. `TelemetryDeliveryFailure` and `TelemetryBacklog` watch the
  shared collector (`job=~".*alloy.*"`), so every service's group repeats them and one collector
  fault fires them in all services at once;
- has at least one firing and one quiet case in `alerts.test.yaml`.

There is no paging route or severity tier. The shared parts use these patterns:

| Part | Alert | Condition | `for` |
| --- | --- | --- | --- |
| Serving | `ServiceErrorRate` | `internal_error` or `deadline_exceeded` above 5% of gRPC requests (`clamp_min` on the denominator), with at least 20 requests in 5m | 2m |
| Serving | `HighLatency` | gRPC request p95 above 0.5 s, with at least 20 requests in 5m | 5m |
| WebSocket | `HandshakeFailureRate` | `capacity_rejected` or `upgrade_failed` above 10% of handshakes, with at least 20 in 5m | 2m |
| WebSocket | `HighLatency` | handshake p95 above 0.5 s, with at least 20 handshakes in 5m | 5m |
| Availability | `Unavailable` | fewer available replicas than desired | 2m |
| Telemetry | `TelemetryMissing` | an available replica, but no `go_goroutine_count` for 2m | 1m |
| Telemetry | `TelemetryDeliveryFailure` | in the shared collector, any dropped or failed log, sample or span in 5m | — |
| Telemetry | `TelemetryBacklog` | in the shared collector, remote-write lag above 60 s or the export queue above 80% | 2m |
| Restarts | `UnexpectedRestart` | any container restart in 15m | — |
| Resources | `ResourcePressure` | memory or CPU above 80% of the container's own limits | 5m |
| PostgreSQL | `DatabaseNotReady` | `postgresql` readiness below 1 | 2m |
| PostgreSQL | `DatabasePoolPressure` | used connections above 80% of `max`, per pool | 5m |
| PostgreSQL | `DatabasePoolTimeouts` | any pool timeout in 5m, per pool | — |
| Object storage | `ObjectStoreNotReady` | `object_store` readiness below 1 | 2m |
| Elasticsearch | `ElasticsearchNotReady` | `elasticsearch` readiness below 1 | 2m |
| Elasticsearch | `ElasticsearchFailure` | `error` or `deadline_exceeded` above 5% of Elasticsearch calls, with at least 20 in 5m | 2m |
| Elasticsearch | `ElasticsearchHighLatency` | Elasticsearch call p95 above 0.25 s, with at least 20 calls in 5m | 5m |
| Kafka consumers | `EventFailure` | any `malformed`, `exhausted` or `error` event in 5m, per event type, while the worker is enabled | — |
| Kafka consumers | `EventStalled` | in-flight age above 30 s, per event type, while the worker is enabled | 2m |
| Kafka consumers | `EventCommitFailure` | any offset commit failure in 5m | — |

- **No `for` on occurrence alerts.** An alert on any occurrence (`EventFailure`,
  `DatabasePoolTimeouts`, `EventCommitFailure`, `TelemetryDeliveryFailure`, `UnexpectedRestart`)
  fires on its first evaluation: one exhausted record, pool timeout, lost sample or restart is
  already a fault.
- **Stall threshold.** Every consumer retries a failed record three times, after 1, 2 and 4 s,
  and its per-attempt bounds keep the worst case under 30 s. A record in flight for longer is
  stuck.
- **Service-specific alerts** follow the same naming and severity:
  - Policy: `PolicyKafkaNotReady`, `PolicyEventPublicationFailure`, and `PolicyUpstreamRPCFailure`
    (`error` or `deadline_exceeded` above 5% of Product or Pricing calls, with at least 10 in 5m);
  - Document: `DocumentGenerationStageFailure` (any failed render, upload, object-key read or
    metadata insert, per dependency and operation) and `DocumentLookupFailure`;
  - Payment: `PaymentStatementReview`, `PaymentStatementPendingArchive`,
    `PaymentStatementDependencyFailure` and `PaymentStatementStalled` (in flight for more than
    300 s);
  - Chat: `ChatBroadcastDeliveryFailure`, `ChatSlowPeerCloses` and `ChatShutdownFailure`.

Each `monitoring.json` files every alert under the part it watches: `common`, a dependency
capability, or a worker. A dependency capability names a kind of dependency the service calls
through the dependency observer: `postgresql`, `elasticsearch`, `object_store`, `jsreport` or
`upstream_grpc`. Kafka is reached only through a service's events worker, so every Kafka service
files its Kafka alerts and panels under `events`, such as `PolicyKafkaNotReady`. The record's
`expression_markers` and `for` entries record each alert's expected expression fragments and
duration, and the asset check compares them with `alerts.yaml`, so a change to an alert changes the
record too.

## Dashboards

Each service has one Grafana dashboard with a panel group for each of its parts:

1. **Serving:** *Request rate* (by `operation`, `transport` and `service_implementation`, over
   both transports), *Service error rate* and *Request latency percentiles* (gRPC). Chat shows
   *Active sessions*, *Handshake outcomes* and *Handshake latency* instead.
2. **Dependencies:** call outcomes and latency percentiles for each dependency, such as
   *PostgreSQL call outcomes*, *Elasticsearch latency percentiles* or *Upstream RPC outcomes*.
   PostgreSQL services add *PostgreSQL and pool latency* and *Database pool pressure*, grouped by
   pool, and a readiness panel per dependency that charts only its readiness gauge.
3. **Events:** consumers show *Event rate and outcomes*, *Event duration percentiles* and *Event
   worker state*; Policy shows its publication outcomes, latency and *Kafka publisher readiness*.
4. **Specific parts:** Payment's statement panels, Document's render, upload, metadata and lookup
   panels, and Chat's broadcast, slow-peer and shutdown panels.
5. **Runtime and platform:** *Go runtime*, *Pod CPU and memory*, *Readiness and restarts* (Pod
   readiness, restarts and, where the service has one, the `gateway` readiness series) and
   *Telemetry delivery health*.
6. **Investigation:** a Loki panel of failed completion records, a Tempo traces panel and an
   *Investigation workflow* text panel. The logs panel filters only failure outcomes;
   `cancelled` is not a failure, as in the alerts.

## Trace propagation and log correlation

- **W3C trace context.** ServiceKit's default HTTP and gRPC propagator is W3C trace context
  (`traceparent` and `tracestate`). The HTTP or gRPC server continues an incoming trace or starts
  one, the trace crosses the service's own gRPC call, and it continues into Policy's calls to
  Product and Pricing. Application metadata, baggage and B3 headers are not propagated.
- **Across Kafka.** Policy stores the trace context with each outbox row and publishes it as
  Kafka record headers. Each consumer extracts it before it starts its consumer span, so the
  indexing, sales, document and payment work for a policy belongs to the trace of the request
  that issued it. The [Kafka messaging guide](kafka-messaging.md) describes the headers.
- **Logs.** ServiceKit's logger adds `trace_id` and `span_id` to every record written within a
  span. They are JSON fields, not Loki index labels.
- **The trace ID is the request correlation ID.** It reaches every service and every Kafka
  consumer, and every log line written for the request carries it. The services therefore use no
  separate correlation ID and return no correlation or trace-ID response header. To follow a
  request, take the `trace_id` from any of its log lines and open that trace in Tempo; for
  example, the `trace_id` of a Policy offer request finds one trace with its Product and Pricing
  calls, and the `trace_id` of a policy issue request also appears in the consumers' log lines for
  the resulting `policy-registered` event, such as Document's `policy registration completed`
  record.

## Verification

| Check | Command | Proves |
| --- | --- | --- |
| Service gate | `make -C services/<service>-service check` | Focused telemetry tests: names, units, buckets, bounded labels, span names and the absence of private values |
| Assets | `make monitoring-assets-check ENV_NAME=qa SVC_NAME=<service>` | The alerts, alert tests, dashboard and records are valid and consistent, including every firing and quiet case |
| Dashboard data | `make test-monitoring ENV_NAME=qa SVC_NAME=<service>` | Every dashboard expression returns data from the service's fixture in a disposable Prometheus, and the healthy-state alerts stay inactive |
| Backends | `make -C k8s test-observability-backends` | Real service signals reach disposable Tempo, Prometheus and Loki through the collector |
| All assets and tooling | `make check-observability` | Every service's asset set, the collector configuration and the monitoring tooling |
| QA | `make verify-service-observability ENV_NAME=qa SVC_NAME=<service> VERIFY_MODE=enabled VERIFY_SOURCE_REVISION=<sha>` | The released Pod's metrics, traces and logs arrive for its source revision, and no alert fires |

Run the repository-level targets from the repository root. In QA, apply a changed alert set or
dashboard with the guarded `prometheus-rules-apply` and `grafana-dashboard-apply` targets, then
send one genuine request or event through the changed path and find it in metrics, the trace and
the logs. Each service's observability runbook gives the exact queries.

## Intentional differences

These differences remain and are explained:

- **Resource thresholds differ.** Each `ResourcePressure` threshold is 80% of that container's own
  memory and CPU limits, and the limits are sized per workload.
- **Dashboard's Elasticsearch operations are business operations** (`total_sales`,
  `agent_sales`, `sales_trends`, `replace`). Each issues exactly one distinct query, so the value
  still names one call.
- **Chat's alerts are all filed under `common`.** WebSocket handling is Chat's serving part, so its
  handshake, broadcast and shutdown alerts take the place of the request alerts.
- **JSReport has no readiness alert.** It is not a readiness dependency: only the events worker
  renders documents, and lookups never call it. `DocumentGenerationStageFailure` alerts on its
  failures.
- **Success mapping stays in the adapters.** Whether a not-found or conflict result is a
  successful call is a business decision, so each adapter maps its own results before it reports
  an outcome to the shared observer.
- **Verification records differ in breadth, and Policy and Payment have no QA probe.** The live
  verifier registers probes for Product, Pricing, Document, Policy Search, Dashboard and Chat, and
  the expected metrics in each record differ in how many signals they name. The verification
  tooling is consolidated separately from the signals; until then, the Policy and Payment runbooks
  verify QA with bounded queries.
- **Payment's statement worker gauges carry no label**, because there is one statement worker and
  no event type.

## Scaffold

The [Go service scaffold](../../templates/go-service) emits the serving signals as
`insurance_hub.scaffold.requests` and `.request.duration`, with the same labels, outcomes, scope,
`LatencyView` buckets, `http.route` span attribute and no-op library meter providers. Its
[copy procedure](../../templates/go-service/COPYING.md) replaces the domain. A service created from
it adds the parts it needs and its own `k8s/observability/services/<service>/` asset set.

## Service references

| Service | Signals | Observability runbook |
| --- | --- | --- |
| Chat | [README](../../services/chat-service/README.md) | [Runbook](../../services/chat-service/observability-runbook.md) |
| Dashboard | [README](../../services/dashboard-service/README.md) | [Runbook](../../services/dashboard-service/observability-runbook.md) |
| Document | [README](../../services/document-service/README.md) | [Runbook](../../services/document-service/observability-runbook.md) |
| Payment | [README](../../services/payment-service/README.md) | [Runbook](../../services/payment-service/observability-runbook.md) |
| Policy | [README](../../services/policy-service/README.md) | [Runbook](../../services/policy-service/observability-runbook.md) |
| Policy Search | [README](../../services/policy-search-service/README.md) | [Runbook](../../services/policy-search-service/observability-runbook.md) |
| Pricing | [README](../../services/pricing-service/README.md) | [Runbook](../../services/pricing-service/observability-runbook.md) |
| Product | [README](../../services/product-service/README.md) | [Runbook](../../services/product-service/observability-runbook.md) |
