<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Dependency access](#dependency-access)
  - [Dependencies by service](#dependencies-by-service)
  - [Configuration and trust](#configuration-and-trust)
    - [Placement](#placement)
    - [Endpoints and credentials](#endpoints-and-credentials)
    - [TLS trust](#tls-trust)
  - [Timeouts and pool bounds](#timeouts-and-pool-bounds)
    - [Shared budgets](#shared-budgets)
    - [Server-side statement timeout](#server-side-statement-timeout)
    - [Service-specific budgets](#service-specific-budgets)
  - [Startup and readiness](#startup-and-readiness)
  - [Failure mapping and diagnostics](#failure-mapping-and-diagnostics)
  - [Dependency telemetry](#dependency-telemetry)
  - [Network egress](#network-egress)
  - [Schema migration and seed data](#schema-migration-and-seed-data)
  - [Capabilities only one service has](#capabilities-only-one-service-has)
  - [Explained differences](#explained-differences)
  - [Security](#security)
  - [Testing](#testing)
  - [Service references](#service-references)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Dependency access

This guide describes how the Insurance Hub Go services reach the dependencies they call at run
time: PostgreSQL, Elasticsearch, MinIO, the JSReport PDF renderer and the upstream gRPC services.
It covers configuration and trust, bounds, startup and readiness, failure mapping, telemetry,
network egress and the schema model. It owns the shared conventions and explains each difference
that remains between the services. Each service's README owns its configuration table and request
walkthrough, and its runbooks own the commands; the [service references](#service-references) link
to them. This guide contains no cluster procedure.

Related guides own the neighbouring topics:

- [Kafka messaging](kafka-messaging.md): the event topics, the producer, the consumers and their
  client settings.
- [Kubernetes deployment](kubernetes-deployment.md): the manifest layout, release bundles,
  initialization owners and workload conventions.
- [Dependency resource administration](dependency-resource-administration.md): the roles, users,
  Secrets and trust copies that the services consume.
- [Service identity](service-identity.md): the runtime identity every signal carries.

## Dependencies by service

```mermaid
flowchart LR
    policy["Policy"] -->|gRPC| product["Product"]
    policy -->|gRPC| pricing["Pricing"]
    product --> pgproduct[("PostgreSQL<br/>product")]
    pricing --> pgpricing[("PostgreSQL<br/>pricing")]
    policy --> pgpolicy[("PostgreSQL<br/>policy")]
    payment["Payment"] --> pgpayment[("PostgreSQL<br/>payment")]
    payment --> miniopayment[("MinIO<br/>payments-import")]
    document["Document"] --> pgdocument[("PostgreSQL<br/>document")]
    document --> miniodocument[("MinIO<br/>policies")]
    document -->|HTTP| jsreport["JSReport"]
    search["Policy Search"] --> es[("Elasticsearch")]
    dashboard["Dashboard"] --> es
```

| Service | Runtime dependencies (access) | Kafka |
| --- | --- | --- |
| Chat | none | none |
| Dashboard | Elasticsearch `policy_stats` (reader, writer) | `policy-registered` consumer |
| Document | PostgreSQL (reader, writer), MinIO `policies` (reader, writer), JSReport | `policy-registered` consumer |
| Payment | PostgreSQL (writer), MinIO `payments-import` (reader) | `policy-registered` consumer |
| Policy | PostgreSQL (writer), Product and Pricing gRPC | outbox producer |
| Policy Search | Elasticsearch `policy-views` (reader, writer) | `policy-registered` and `policy-terminated` consumer |
| Pricing | PostgreSQL (reader) | none |
| Product | PostgreSQL (reader) | none |

Each service talks only to its own PostgreSQL cluster and its own MinIO tenant. Policy Search and
Dashboard share one Elasticsearch cluster, each with its own index, reader and writer.

## Configuration and trust

### Placement

One rule places every setting:

- A value that is the same in every environment, such as a timeout, pool size, index, bucket,
  topic, group or CA file path, sits in the base ConfigMap.
- A value that differs by environment, such as an endpoint, sits in the environment overlay.
- Every Secret reference, with its volume and mount, sits in the overlay patch, because Secret names
  carry the environment prefix. A base contains no Secret reference.

The [Kubernetes deployment guide](kubernetes-deployment.md) describes the layout this rule applies
to.

### Endpoints and credentials

In-cluster endpoints use the full `<name>.<namespace>.svc.cluster.local` form, for example
`qa-postgres-policy-rw.qa-data.svc.cluster.local`, `qa-elasticsearch-es-http.qa-data.svc.cluster.local:9200`
and `qa-product-api.qa-svc.svc.cluster.local:9090`. Every certificate the services verify covers
this name.

| Dependency | Endpoint setting | Credentials |
| --- | --- | --- |
| PostgreSQL | `<SERVICE>_DATABASE_URL`, and `DOCUMENT_WRITER_DATABASE_URL` for Document's writer | The `database-url` key of the reader or writer credential Secret; the URL carries the role, host and TLS parameters |
| Elasticsearch | `ELASTICSEARCH_URL` (overlay), `ELASTICSEARCH_INDEX` (base) | `ELASTICSEARCH_USERNAME`/`_PASSWORD` and `ELASTICSEARCH_WRITER_USERNAME`/`_PASSWORD` from the reader and writer Secrets |
| MinIO | `MINIO_ENDPOINT` from the credential Secret, `MINIO_BUCKET` (base) | `MINIO_ACCESS_KEY`/`MINIO_SECRET_KEY`, and `MINIO_WRITER_ACCESS_KEY`/`_SECRET_KEY` for Document's writer |
| JSReport | `JSREPORT_URL` (overlay) | none |
| Upstream gRPC | `PRODUCT_GRPC_TARGET`, `PRICING_GRPC_TARGET` (overlay) | none |

The credential Secrets and CA copies are created by each service's
[resource administration](dependency-resource-administration.md), never by a release or Flux.

### TLS trust

| Dependency | QA | local-dev |
| --- | --- | --- |
| PostgreSQL | `sslmode=verify-full` against the cluster CA | the same |
| Elasticsearch | HTTPS, hostname verification against the ECK CA | plain HTTP, no CA |
| MinIO | HTTPS, hostname verification against the tenant CA | plain HTTP; the CA key is empty |
| Kafka | TLS 1.2 or newer, hostname verification | the same |
| JSReport | plain HTTP inside the service namespace | the same |
| Upstream gRPC | plaintext inside the service namespace | the same |

Each CA is mounted from its own volume that projects only `ca.crt`, with mode `0444`, under
`/etc/<service>-service/<dependency>/`: for example `/etc/payment-service/minio/ca.crt` and
`/etc/document-service/postgres-writer/ca.crt`. PostgreSQL reads its CA through `sslrootcert` in the
database URL; the other dependencies name it with a `*_CA_FILE` setting. A missing or empty CA file
fails startup, and a CA that does not verify the server fails startup or readiness. No service has
an insecure-TLS switch.

## Timeouts and pool bounds

### Shared budgets

Every service with dependencies bounds its startup with `STARTUP_TIMEOUT` and each readiness probe
with `PROBE_TIMEOUT`. Each business request is bounded by `REQUEST_TIMEOUT`, and a shorter caller
deadline always wins. The PostgreSQL services share four pool settings:

| Setting | Bounds |
| --- | --- |
| `DB_MAX_CONNS` | The pool size, one pool per runtime identity |
| `DB_CONNECT_TIMEOUT` | Each connection attempt and the startup ping |
| `DB_ACQUIRE_TIMEOUT` | The wait for a pooled connection, on every path: requests, consumers, the outbox relay and the statement importer |
| `DB_QUERY_TIMEOUT` | Each statement, with its commit where the service writes, and the readiness query |

The deployed values:

| Service | `DB_MAX_CONNS` | Acquire | Query | Request | Server `statement_timeout` |
| --- | --- | --- | --- | --- | --- |
| Product | 8 | 2s | 5s | 8s | 6s (`go_product_reader`) |
| Pricing | 8 | 2s | 5s | 8s | 6s (`go_pricing_reader`) |
| Policy | 4 | 1s | 1s | 8s | 2s (`go_policy_writer`) |
| Payment | 4 | 1s | 1s | 8s | 2s (`go_payment_writer`) |
| Document | 4 per pool | 1s | 2s | 4s | 3s (`go_document_reader`, `go_document_writer`) |

Every service with dependencies uses `STARTUP_TIMEOUT=10s`, and every service `PROBE_TIMEOUT=2s`.
Policy Search and Dashboard bound each Elasticsearch operation with `ELASTICSEARCH_TIMEOUT=5s`;
Payment and Document bound each MinIO connection attempt with `MINIO_FETCH_TIMEOUT=3s`.

### Server-side statement timeout

Resource administration sets `statement_timeout` on every API runtime role. Each value is above
the service's `DB_QUERY_TIMEOUT` and below its `REQUEST_TIMEOUT`, so the application bound fires
first and the server bound only catches a statement the service failed to bound. `resource-ensure`
applies it, `resource-inspect` reports it, and `resource-verify` checks it on the role and in a
session, and checks that the server cancels a statement that outlasts it. Migrator and seeder roles
carry no such setting; the initialization Job deadline bounds them.

### Service-specific budgets

- **Policy:** `PROVIDER_CALL_TIMEOUT` (`3s`) bounds each Product and Pricing call, and twice its
  value must stay below `REQUEST_TIMEOUT`. The outbox relay holds its row lock while it publishes, so
  its transaction is bounded by `KAFKA_PUBLISH_TIMEOUT` plus three query timeouts.
- **Payment:** statement posting adds 2 ms per credit to its query bound, and
  `MINIO_MAX_STATEMENT_BYTES` bounds one statement before parsing.
- **Document:** its document lookups run within a 4-second `REQUEST_TIMEOUT`. Generation runs in
  its event worker, with fixed bounds for the renderer connection (2 s), the render (8 s) and the
  upload (8 s).

## Startup and readiness

A service opens every dependency client, checks each dependency within `STARTUP_TIMEOUT`, and
marks itself ready only when all checks pass and its listeners serve. It never creates or repairs a
dependency resource while starting. Liveness (`/livez`) stays independent of every dependency;
readiness (`/readyz`) reruns the checks on each probe within `PROBE_TIMEOUT`, in the order below,
and stops at the first failure.

| Service | Readiness checks, in order |
| --- | --- |
| Chat | none: ready once its listeners serve |
| Dashboard | `gateway`; `elasticsearch` (reader index visibility and, with the worker enabled, the writer's `index` privilege); `registration` (worker assignment) |
| Document | `gateway`; `postgresql` (reader table read access); `object_store`; `registration` (writer database ping and worker assignment) |
| Payment | `gateway`; `postgresql` (writer identity and table access); `object_store`; `registration` and `statement` (each enabled worker) |
| Policy | `gateway`; `postgresql` (writer identity and table access); `kafka` (the outbox publisher) |
| Policy Search | `gateway`; `elasticsearch` (query index visibility and, with the workers enabled, the writer's `index` privilege); `registration` and `termination` (worker assignment) |
| Pricing | `gateway`; `postgresql` (reader table read access) |
| Product | `gateway`; `postgresql` (reader table read access) |

`gateway` is the service's own same-process HTTP-to-gRPC connection. Each service checks the
dependencies its own requests need, which is why the sets differ. Policy does not check Product or
Pricing: an unavailable provider fails only the offer request that needs it, with 503, and leaves
policy lookups serving. Document does not check JSReport: a renderer failure fails only the
generation that needs it.

A failed startup check stops the service with `service failed`. Its error names the failing
dependency in Payment's, Policy's and Document's form (`verify PostgreSQL`, `verify MinIO`,
`verify Kafka`), and in Policy Search's (`Elasticsearch not ready`, `event workers not ready`).
Product and Pricing name their database when the first ping fails (`verify Product database`), and
Product, Pricing and Dashboard report `dependency not ready` when the check before serving fails.
The Kafka checks are described in
[Kafka messaging](kafka-messaging.md#readiness-on-a-stable-assignment).

## Failure mapping and diagnostics

A dependency failure never reaches a caller as a raw error. The gRPC handlers map it, and the
generated gateway maps the status to HTTP:

| Cause | gRPC status | HTTP |
| --- | --- | --- |
| Caller cancelled | `Canceled` | 499 |
| Deadline exceeded | `DeadlineExceeded` | 504 |
| Dependency unavailable | `Unavailable` with `service unavailable` | 503 |
| Any other failure | `Internal` with `internal error` | 500 |

Policy Search maps a failed Elasticsearch search to `Internal` with `internal error`; it has no
separate unavailable status, and its readiness withdraws while Elasticsearch is down. Each service's
README lists its own business statuses, such as `NotFound` or a domain validation error.

Logs never carry a raw dependency error, a credential, a query, an object key or a business value.
A failed call logs its bounded dependency, operation and outcome. A readiness failure is a 503 on
`/readyz` with no body detail; the readiness gauges below name the failing boundary.

## Dependency telemetry

Every service with dependencies records its calls and readiness with one model, named after the
service (`insurance_hub.<service>.…`):

- A call opens a client span, increments `dependencies`, records `dependency.duration` and logs
  `dependency completed`. Its attributes are the bounded
  `dependency`, `operation` and `outcome` (`success`, `cancelled`, `deadline_exceeded` or `error`).
  Document also records the generation `stage`. The span is named `<dependency> <operation>`, such
  as `postgresql get_tariff` or `elasticsearch search`.
- Dependency names are `postgresql`, `elasticsearch`, `object_store`, `jsreport`, and `product` and
  `pricing` for Policy's upstream calls. Operation names are per service, such as Pricing's
  `get_tariff` or Policy Search's `search` and `replace`.
- `dependency.ready` records 1 or 0 for each evaluated readiness check, under the names in the
  readiness table. A check after a failed one keeps its last value, so read the gauges in check
  order.
- Every PostgreSQL pool emits the `db.client.connection.count` (by state), `.max`, `.timeouts` and
  `.wait_time` metrics, labelled `db.client.connection.pool.name`: `product-reader`,
  `pricing-reader`, `policy-writer`, `payment-writer`, `document-reader` and `document-writer`.
- The request, dependency and event duration histograms share explicit buckets from 5 ms through
  10 s.

Each service's dashboard charts its call outcomes, latency and readiness, and alerts on a
dependency readiness gauge that stays below 1 for two minutes, such as `PaymentDatabaseNotReady`
or `PolicySearchElasticsearchNotReady`. The QA collector admits only these bounded names and
attributes.

## Network egress

Each API Pod has one NetworkPolicy. Its egress allows DNS, the QA OTLP collector and each
dependency's exact Pods and port, and nothing else:

| Service | Egress beyond DNS and telemetry |
| --- | --- |
| Chat | none |
| Dashboard, Policy Search | Elasticsearch Pods on 9200; Kafka brokers on 9093 |
| Document | its PostgreSQL cluster on 5432; its MinIO tenant namespace on 9000; Kafka on 9093; the JSReport Pods on 5488 in the service namespace |
| Payment | its PostgreSQL cluster on 5432; its MinIO tenant namespace on 9000; Kafka on 9093 |
| Policy | its PostgreSQL cluster on 5432; the Product and Pricing API Pods on 9090; Kafka on 9093 |
| Pricing, Product | their PostgreSQL cluster on 5432 |

Each initialization Job has its own NetworkPolicy, applied with the Job's per-attempt suffix. It
admits no ingress, and its egress allows only DNS and the service's PostgreSQL cluster on 5432, so
the migrator and seeder cannot reach any other dependency.

## Schema migration and seed data

Product, Pricing, Policy, Payment and Document own their schemas. Each QA release and each local-dev
deployment runs the service's `<service>-init` Job at the API's image digest before the API rolls: the `migrate` command applies
the embedded goose migrations as the migrator role, and Product and Pricing then run `seed`, which
loads the embedded reference catalog as the seeder role. Both refuse a database whose enrolled
target identity differs, and both are idempotent, so a rerun against an unchanged schema changes
nothing. A failing or timed-out Job blocks the API owner, and the previous API Pod keeps serving.
The [Kubernetes deployment guide](kubernetes-deployment.md) describes the initialization owner and
its budget, and `resource-inspect` reports the migration state read-only.

Every service records its history the same way: ordered SQL migrations embedded in the image,
goose's `public.goose_db_version` table owned by the service's owner role, and goose's PostgreSQL
session lock on the service's administration lock key. Under that lock, before goose creates its
history, the migrator checks the enrolled target identity and the schema, so a refused run leaves
no history, schema or data behind. The grants run after the migration and again on every rerun,
under the same key as a transaction lock. `resource-inspect` reports the state from that history:
`uninitialized`, `pending` or `version=1`, and `unmanaged` for an existing schema without history. `check-migration-schema` (Product, Document) and `check-sql-drift`
(Product, Policy, Payment) compare the schema with the migrations; Pricing has neither target.

## Capabilities only one service has

- **Chat** holds WebSocket sessions and has no dependency; its readiness only reflects its own
  listeners. See its [runtime contract](../../services/chat-service/README.md#runtime-contract).
- **Payment** imports bank statements from the `payments-import` bucket on a schedule, posts their
  credits in PostgreSQL, and archives each processed statement. See its
  [payment lifecycle](../../services/payment-service/README.md#payment-lifecycle).
- **Policy** writes each lifecycle event to a transactional outbox and calls Product and Pricing to
  build an offer. See its [offer creation](../../services/policy-service/README.md#offer-creation)
  and [transactional outbox](../../services/policy-service/README.md#transactional-outbox-and-consumers).

## Explained differences

These differences are intentional and stay:

- **Pricing's Service exposes HTTP, but only Policy may call it.** The Service keeps its `http` port
  for the generated gateway contract that every service shares, while the NetworkPolicy admits
  only Policy on gRPC 9090. No other caller needs Pricing, so the policy, not the Service, is the
  boundary.
- **Credential rotation exists only where it was needed.** Product and Dashboard have
  `resource-rotate`. Product, Pricing and Document carry a credential-revision annotation on the Pod
  template, which rolls the Pod once after a rotation; Dashboard's runbook restarts its Pod instead.
  The other services have neither: no credential rotation has been required for them, and adding
  one means a guarded rotation target with its recovery path and tests.
- **Only Dashboard's resource administration verifies a Kafka topic.** Every Dashboard
  `resource-*` operation requires the infra-owned `policy-registered` `KafkaTopic` to be Ready and
  equal to its infra manifest, on the cluster and with the replica count of its `kafkaCluster` and
  `kafkaReplicas` catalog coordinates, and fails without creating anything otherwise. The other
  consumers leave the topic to its infra manifest and check it only in their startup preflight,
  which refuses to start without it (see
  [Kafka messaging](kafka-messaging.md#one-active-member-and-the-startup-preflight)). Document reads
  `kafkaCluster` only to copy the cluster CA.
- **Readiness sets differ** because each service checks what its own requests need (see
  [startup and readiness](#startup-and-readiness)).
- **An existing schema without history is adopted by Product and Document only.** Their first
  migrations guard each `CREATE`, so they skip a table that already exists and record the history
  for it. Pricing, Policy and Payment write plain DDL and refuse such a schema before goose creates its
  history (see [schema migration](#schema-migration-and-seed-data)).
- **Payment's MinIO identity is named `reader` but writes.** The importer stores processed copies
  and removes the exact source version in `payments-import`, so the identity holds those rights.
  The managed name is kept, because renaming it would replace a live identity and its Secret for no
  behavioral change.
- **Two in-cluster calls are not encrypted.** Policy calls Product and Pricing over plaintext gRPC,
  and Document calls JSReport over plain HTTP. Both stay inside the service namespace, and each
  callee's NetworkPolicy restricts that port: Product and Pricing admit only Policy on gRPC 9090,
  and JSReport admits only Document Pods and its template administration on 5488. Neither call
  carries a credential.

## Security

- Each runtime identity has only the access its own operations need, and the migrator and seeder
  appear only in the initialization Job, never in the API Pod.
- Credentials come only from Secrets, never from a ConfigMap, a command argument or a log.
- Every TLS connection verifies the server's hostname against a mounted CA; there is no
  skip-verification switch.
- Telemetry and logs carry only bounded names and outcomes, never credentials, queries, object keys,
  event bodies or business values.

## Testing

- Unit tests in each service's `internal/postgres`, `internal/elasticsearch`, `internal/objectstore`
  and `internal/telemetry` packages use fakes for timeouts, pool saturation, outcome classification,
  readiness gauges and the absence of private values.
- Each service's `internal/service` tests compose the service with fakes and check startup
  diagnostics, readiness withdrawal and recovery, and the gauge each withdrawal records.
- `make -C services/<service>-service test-integration` runs disposable PostgreSQL, Elasticsearch,
  MinIO or Kafka containers owned by the test; Dashboard and Policy Search add
  `test-elasticsearch-integration` and `test-event-integration`. `check-migration-schema` (Product,
  Document) and `check-sql-drift` (Product, Policy, Payment) check the schema.
- `resource-test-fast` checks the resource administration, including the statement timeout, with
  fakes.
- `make go-svc-image-check SVC_NAME=<service>` checks the packaged image, and
  `make -C k8s test-observability-backends` proves the real dependency signals reach disposable
  backends.

## Service references

| Service | Configuration | Dependency operations | Observability |
| --- | --- | --- | --- |
| Chat | [Configuration](../../services/chat-service/README.md#configuration) | [Runbook](../../services/chat-service/deployment-runbook.md) | [Observability](../../services/chat-service/observability-runbook.md) |
| Dashboard | [Configuration](../../services/dashboard-service/README.md#configuration) | [Runbook](../../services/dashboard-service/deployment-runbook.md) | [Observability](../../services/dashboard-service/observability-runbook.md) |
| Document | [Runtime configuration](../../services/document-service/README.md#runtime-configuration) | [Runbook](../../services/document-service/deployment-runbook.md) | [Observability](../../services/document-service/observability-runbook.md) |
| Payment | [Runtime configuration](../../services/payment-service/README.md#runtime-configuration) | [Runbook](../../services/payment-service/deployment-runbook.md) | [Observability](../../services/payment-service/observability-runbook.md) |
| Policy | [Runtime configuration](../../services/policy-service/README.md#runtime-configuration) | [Runbook](../../services/policy-service/deployment-runbook.md) | [Observability](../../services/policy-service/observability-runbook.md) |
| Policy Search | [Runtime configuration](../../services/policy-search-service/README.md#runtime-configuration) | [Runbook](../../services/policy-search-service/deployment-runbook.md) | [Observability](../../services/policy-search-service/observability-runbook.md) |
| Pricing | [Runtime configuration](../../services/pricing-service/README.md#runtime-configuration) | [Runbook](../../services/pricing-service/deployment-runbook.md) | [Observability](../../services/pricing-service/observability-runbook.md) |
| Product | [Runtime contracts and boundaries](../../services/product-service/README.md#runtime-contracts-and-boundaries) | [Runbook](../../services/product-service/deployment-runbook.md) | [Observability](../../services/product-service/observability-runbook.md) |
