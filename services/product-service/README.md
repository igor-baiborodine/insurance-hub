<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Product catalog read service](#product-catalog-read-service)
  - [Reusable foundation parity](#reusable-foundation-parity)
    - [ServiceKit upgrades and reversion](#servicekit-upgrades-and-reversion)
  - [Runtime contracts and boundaries](#runtime-contracts-and-boundaries)
    - [Interim security validation](#interim-security-validation)
  - [Product catalog architecture](#product-catalog-architecture)
  - [Container release and deployment](#container-release-and-deployment)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Product catalog read service

This standalone module is the Go Product service. Its executable serves the Product HTTP API through
generated gRPC-Gateway handlers, the generated Product v1 gRPC API, and management health routes
from one explicit composition root.
It uses one process-owned PostgreSQL pool for catalog reads and dependency-aware readiness. The
existing Java gateway routes Product reads to this internal service; the business and management
listeners remain private ClusterIP endpoints.

**Operations runbooks**

- [Deployment and database initialization](deployment-runbook.md) covers local-dev and QA releases,
  schema and catalog initialization, access verification, credentials, and recovery.
- [Observability](observability-runbook.md) covers telemetry validation, QA monitoring,
  Grafana investigation, alert response, and rollback.

The module path is
`github.com/igor-baiborodine/insurance-hub/services/product-service`. It resolves with
`GOWORK=off` and has no filesystem replacement or dependency on the scaffold module. Go 1.27.5 is
required. From the repository root, use its owning Makefile:

```sh
make go-product-bootstrap-tools
make -C services/product-service format FORMAT_SCOPE=all
make -C services/product-service check FORMAT_SCOPE=all
make go-product-test-tooling
make -C services/product-service build
```

`go-product-bootstrap-tools` installs the pinned Go generators and checkers under the ignored
`services/product-service/.tools/` directory. To start the service, have the approved
local secret mechanism export the restricted reader URL, then invoke the owning target without
putting the value in this file or the command line:

```sh
# PRODUCT_DATABASE_URL is already exported by the approved local secret source.
make -C services/product-service run
```

The Product check requires a working Docker daemon. Integration tests pin Testcontainers Go
v0.44.0 and `postgres:17.10-alpine` at digest
`sha256:742f40ea20b9ff2ff31db5458d127452988a2164df9e17441e191f3b72252193`, create an isolated
`product_test` database, and remove it
after the run:

```sh
make -C services/product-service test-integration INTEGRATION_SUITE=harness FIXTURE_SET=qa
```

`INTEGRATION_SUITE` accepts `harness`, `reader`, `grpc`, `http`, `startup`, `parity`,
`cancellation`, `lifecycle`, `telemetry`, `read-only`, `access`, `migration`, `seed`,
`marker-columns`, or `all`.
`FIXTURE_SET` accepts only `qa`, the
production-like snapshot captured by issue 131; the local-dev snapshot is intentionally excluded.
The selector never connects to the QA environment. Empty or unknown selectors, unavailable Docker,
missing fixtures, zero selected tests, and any configured `PRODUCT_DATABASE_URL` fail the target.
The harness resolves and reads the accepted QA snapshot directly under
`legacy/product-service/src/test/resources/product-read-baseline/` without copying or changing
it. Its setup identity creates the legacy table and `go_product_reader`; service tests receive only
the generated reader URL.

Historical evidence paths in the frozen fixture manifest refer to the
[pre-relocation documentation snapshot](https://github.com/igor-baiborodine/insurance-hub/tree/f45e2dfa47b09774e9914e2638e32f70e9b72c16/docs/migration/phase-4/product-service).
The fixture itself is unchanged.

The `migration` suite exercises the real embedded migration and status path against a separate
disposable `product` database. It checks fresh migration, the refusal of an existing table without
history, modified rows on replay, marker and history drift, concurrent replay, cancellation, reader denial and production enrollment without
a seed role. `check-sql-drift` also runs this suite to compare the migrated table with the accepted
issue-131 schema and the sqlc input; this check requires Docker. Run the focused path with
`make -C services/product-service test-integration INTEGRATION_SUITE=migration`.

The `seed` suite applies the embedded version-1 base catalog through the restricted seed
identity. It checks accepted storage checksums and HTTP/gRPC responses, missing-only counts,
preservation of modified and unrelated rows, concurrent replay, cancellation and target rejection
against an owned disposable database. Run it with
`make -C services/product-service test-integration INTEGRATION_SUITE=seed`.

The `marker-columns` suite checks that status, migration, and seed reject column-level grants
on the protected target marker in fresh and managed databases without changing protected state.
It covers owner, migrator, seeder, and reader privileges, including grant options, and verifies
permission denial before each grant and after its revocation. Run it with
`make -C services/product-service test-integration INTEGRATION_SUITE=marker-columns`.

`cmd/migrate` is the standalone schema administrator. Build it with
`make -C services/product-service build-migrator MIGRATOR_OUTPUT=<owned-output-path>`.
Invoke it with explicit `--operation=migrate|status|version`, `--environment`, `--context`,
`--target-file`, `--database-url-file`, `--ca-file`, and optional `--timeout`. The timeout defaults
to `120s`, accepts Go duration syntax greater than zero and at most `180s`, and is rejected before
database opening when invalid. The protected target JSON records the exact
environment, context, data/service namespaces, CNPG cluster and UID, database-instance UUID,
database, host and seed policy. The credential file contains only the migrator URL, with
`go_product_migrator`, the enrolled host and database, `sslmode=verify-full`, and the selected
`sslrootcert` path. The target marker must independently match the enrollment after TLS connects.
`status` and `version` use a read-only transaction; an absent table/history reports
`uninitialized`, a table without history is refused by both, and a valid zero-history
recovery state reports `pending` or version `0`. Migration holds Product
advisory lock `190001`, validates the table and history before Goose can initialize history, and
applies only version 1. There is no down operation. One migration/inspection deadline starts before
database opening and covers the complete operation; an earlier caller deadline still wins. Seed has
a 60-second command budget. Connection, lock, SQL and
cleanup are also bounded;
inspect and resolve any uncertain result before replaying the same reviewed migration. The
runtime reader still has no migration or seeding path.

Administration deliberately uses a small validation boundary: the connected identity and protected
marker, Product columns/primary key/owner and behavior-affecting features, and logical Goose history.
Owner-only legacy tables, renamed primary-key constraints and additional ordinary non-unique indexes
are accepted. Goose owns its history sequence/index/default layout. The version-1 migration is DDL
only. Migration then applies explicit reader and optional seeder table grants transactionally on
every successful run, including replay after interrupted grant setup.

Platform provisioning owns role memberships, restricted login attributes and database/schema/default
permissions. Commands do not enumerate every role or ACL or attempt general permission repair.
The marker remains platform-owned and non-writable by the command identities; unexpected marker
column ACLs are rejected. Real SQL tests verify the provisioned reader/seeder permissions, but the
commands do not promise to detect all later permission drift. API requests never run these checks.

`cmd/seed` applies the base catalog embedded in the binary. Build it with
`make -C services/product-service build-seeder SEEDER_OUTPUT=<owned-output-path>`. Invoke it with
explicit `--environment`, `--context`, `--target-file`, `--database-url-file` and `--ca-file`
arguments. The target must enroll a non-production environment for seeding, and the credential URL
must use `go_product_seeder` with the same protected target and TLS requirements as migration. The
command validates the catalog before one insert-only transaction and prints deterministic
`inserted=<n> existing=<n>` counts.

Both commands write structured JSON failures to stderr through the service's redacting logger,
with operation, validated environment, configuration/database stage and failure classification.
Error text, credentials, URLs and SQL payloads are not emitted. Successful state/count output
remains on stdout; failures exit with status 1.

The standard `build` target verifies the API server, migrator and seeder executables. The Product
image keeps `/product-service` as its entry point and also packages `/product-migrate` and
`/product-seed`. The migration and the base catalog are embedded in those binaries, so the image
carries no administration files. All three commands run as the image's non-root UID/GID
`65532:65532`; the administrative binaries still require explicit protected files and never run
during API startup. `image-check` inspects the image contents, rejects SQL or catalog files, and
exercises migration then seeding from the image against its owned disposable PostgreSQL
instance. Its required fault suite
exercises both commands under SIGTERM, the actual advisory-lock deadline, failed startup and
connection failure, plus lost COMMIT acknowledgements and a seed disconnect after earlier inserts.
It checks database state, session/lock release, safe replay and diagnostics. Faults use a test-only
TLS proxy and synthetic credentials; required subtest discovery prevents silent omissions. Image
publication and deployment activation remain separate operations.

The reader integration suite uses the same disposable database and QA snapshot:

```sh
make -C services/product-service test-integration INTEGRATION_SUITE=reader FIXTURE_SET=qa
```

The reader uses sqlc v1.31.1 with pgx v5.11.0. Its source-only schema and parameterized list/get
queries are under `internal/postgres/sql`; generated code is under `internal/postgres/dbgen`. The
schema file describes the existing Java-owned table for generation and tests. The service never
executes it at runtime. Use `gen-sql` only when intentionally changing SQL inputs; `check-sql-drift`
verifies the exact output set, source preservation, and byte-reproducible generation.

The generated HTTP gateway boundary is exercised on a real loopback listener with a Product client:
`make -C services/product-service test TEST_PACKAGES=./internal/gateway`. The `startup` integration
suite exercises the production composition path, all three listeners, empty-table health,
dependency loss/recovery, startup failures, and resource cleanup.

The `parity` suite uses that production composition path to replay the immutable QA catalog, every
accepted synthetic data-edge case, and every direct Product failure case through its applicable
HTTP and gRPC boundary. The malformed URI case is HTTP-only because gRPC has no URI parser. The two
SQL-null cases remain database-constraint checks and must fail with SQLSTATE `23502`.

The `cancellation` suite uses deterministic PostgreSQL table locks and a one-connection runtime
pool to prove caller cancellation, configured and caller deadlines, bounded acquisition, HTTP
disconnect propagation, backend-connection loss, probe behavior, connection release, and
subsequent recovery. It controls only its disposable database and does not use timing sleeps.

The `lifecycle` suite launches the race-built production executable and sends it `SIGTERM`. It
proves bounded idle shutdown, graceful completion of accepted HTTP and gRPC work, rejection of new
work during shutdown, and release of listeners and PostgreSQL connections within the one configured
shutdown budget. The service tests cover forced termination of a stalled RPC at the drain deadline,
still within that budget.

The `telemetry` suite uses the same disposable database and a loopback OTLP collector. It proves
disabled mode makes no collector connection, refused export does not affect reads or probes,
new spans export after collector recovery, and SIGTERM bounds an in-flight export. Export
failures produce sanitized, rate-limited warnings. A definite trace-queue overflow emits one
safe warning, while a failed drain does not turn normal signal termination into a service failure.
The [Product observability runbook](observability-runbook.md)
records the complete disabled-mode proof, disposable acceptance phases, guarded QA verification,
signal queries, alert response, staged enablement, recovery, rollback, and evidence requirements.

The Product v1 schema is `api/product/v1/product_service.proto`; generated Go bindings are under
`gen/product/v1`. The frozen initial compatibility baseline lives in
`testdata/contract-baseline`, separate from the scaffold Echo baseline. Use `format-proto`,
`update-proto-deps`, and `gen-proto` only when intentionally changing the schema or generated
output; `check` verifies format, lint, reproducible generation, and breaking compatibility.

`bootstrap-tools`, `update-deps`, `format`, and the protobuf/SQL generation targets are explicit
mutating targets. `check` is
non-mutating and currently covers tool/config verification, all handwritten Go formatting,
lint/vet, all-package race tests, the race-enabled disposable PostgreSQL integration suite,
executable build, dependency reproduction, and vulnerability analysis, plus Product v1 protobuf
format, lint, drift, and breaking checks, and sqlc output drift.
Tools are pinned in this Makefile and installed under ignored `.tools/`.
Normal checks use readonly module resolution. `FORMAT_SCOPE=changed` is the default for local
formatting; `FORMAT_SCOPE=all` checks every eligible handwritten Go file.

The module includes the root-owned `scripts/go/module/common.mk` for identical tool verification,
formatting, dependency reproduction, and generated-output drift logic. Its Makefile continues to
own all version pins, SQL generation, integration selection, and service execution. The controlled
`test-tooling` suite exercises the Product-specific image, integration-selection, deployment, and
administration guards without changing its disposable fixture.

[`go-service-tooling.json`](go-service-tooling.json) is the typed authority for Product's shared
repository tooling. It describes the three build outputs, runtime SQL and catalog assets, image
identity, ports, entry point, and generic validation phases while keeping Product database,
deployment, and access assertions in service-local scripts. `dockerfile-generate` updates the
checked-in [Dockerfile](Dockerfile) from that configuration; `dockerfile-check` detects drift
without modifying it. New Go services should begin with the scaffold's configuration and keep only
their service policy in local adapters.

The relevant reproducibility pins are:

| Capability | Pin |
| --- | --- |
| Go | 1.27.5 |
| Buf / `protoc-gen-go` / `protoc-gen-go-grpc` | 1.73.0 / 1.36.12 / 1.6.2 |
| sqlc / pgx | 1.31.1 / 5.11.0 |
| gRPC Go / protobuf Go / Protovalidate | 1.83.2 / 1.36.12 / 1.4.0 |
| OpenTelemetry core / gRPC instrumentation | 1.46.0 / 0.71.0 |
| Testcontainers Go | 0.44.0 |
| PostgreSQL integration image | `postgres:17.10-alpine@sha256:742f40ea20b9ff2ff31db5458d127452988a2164df9e17441e191f3b72252193` |

Configuration is read once and validated before service resources are acquired. Duration values use
Go duration syntax. Listener ports may be zero for test-owned ephemeral listeners; listener hosts
must be explicit, and the three configured addresses must be distinct. Invalid configuration
returns a setting-name diagnostic without the rejected value. `PRODUCT_DATABASE_URL` has no
fallback and is held in a redacting value type; it must include an explicit, non-blank username
in the URL authority identifying the restricted Product reader. A conflicting `user` query
parameter is rejected.

| Setting                       | Default           | Constraint                                                                                                              |
|-------------------------------|-------------------|-------------------------------------------------------------------------------------------------------------------------|
| `SERVICE_NAME`                | `product-service` | Must equal `product-service`. |
| `HTTP_ADDR`                   | `127.0.0.1:8081`  | Business HTTP host and numeric port.                                                                                    |
| `GRPC_ADDR`                   | `127.0.0.1:9090`  | Business gRPC host and numeric port.                                                                                    |
| `HEALTH_ADDR`                 | `127.0.0.1:8080`  | Management HTTP host and numeric port; nonzero listener addresses must be pairwise distinct. |
| `PRODUCT_DATABASE_URL`        | required          | `postgres` or `postgresql` URL with an explicit non-blank reader username before `@`, host, and database name; a `user` query override is rejected; never logged or echoed. |
| `DB_MAX_CONNS`                | `8`               | Integer from 1 through 32; minimum pool size remains zero.                                                              |
| `DB_CONNECT_TIMEOUT`          | `3s`              | Positive; no greater than `STARTUP_TIMEOUT`.                                                                            |
| `DB_ACQUIRE_TIMEOUT`          | `2s`              | Positive; no greater than `DB_QUERY_TIMEOUT`.                                                                           |
| `DB_QUERY_TIMEOUT`            | `5s`              | Positive; no greater than `REQUEST_TIMEOUT`.                                                                            |
| `STARTUP_TIMEOUT`             | `10s`             | Positive total startup budget.                                                                                          |
| `REQUEST_TIMEOUT`             | `8s`              | Positive outer business request budget.                                                                                 |
| `PROBE_TIMEOUT`               | `2s`              | Positive; no greater than `DB_QUERY_TIMEOUT`.                                                                           |
| `HTTP_READ_HEADER_TIMEOUT`    | `5s`              | Positive.                                                                                                               |
| `HTTP_READ_TIMEOUT`           | `10s`             | Positive; at least `HTTP_READ_HEADER_TIMEOUT` and no greater than `HTTP_WRITE_TIMEOUT`. |
| `HTTP_WRITE_TIMEOUT`          | `10s`             | Positive; greater than `REQUEST_TIMEOUT`. |
| `HTTP_IDLE_TIMEOUT`           | `30s`             | Positive keep-alive idle limit.                                                                                         |
| `GRPC_MAX_RECV_BYTES`         | `1048576`         | Integer from 1 through 16777216.                                                                                        |
| `GRPC_MAX_SEND_BYTES`         | `8388608`         | Integer from 1 through 67108864; overflow fails instead of truncating.                                                  |
| `SHUTDOWN_TIMEOUT`            | `10s`             | Positive total drain, force-stop, and cleanup budget of at least `REQUEST_TIMEOUT + OTEL_EXPORTER_OTLP_TIMEOUT`; the lifecycle reserves its final exporter timeout for force-stop and cleanup. |
| `LOG_LEVEL`                   | `info`            | Supported `slog` level.                                                                                                 |
| `OTEL_ENABLED`                | `false`           | Boolean; disabled mode requires no collector.                                                                           |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | unset             | HTTP(S) OTLP/gRPC URL, required only when telemetry is enabled.                                                         |
| `OTEL_EXPORTER_OTLP_TIMEOUT`  | `2s`              | Positive; covered by `SHUTDOWN_TIMEOUT` together with `REQUEST_TIMEOUT`. |
| `DEPLOYMENT_ENVIRONMENT`      | `development`     | Explicit non-development value when telemetry is enabled.                                                              |
| `SERVICE_VERSION`             | `development`     | Outside development, `git-` followed by 12 lowercase hexadecimal source-revision characters with at least one nonzero character. |
| `SERVICE_INSTANCE_ID`         | local process ID  | Explicit ordinary instance value when telemetry is enabled; Kubernetes supplies the Pod UID.                           |

Enabled telemetry fixes `SERVICE_NAME=product-service` and `OTEL_EXPORTER_OTLP_TIMEOUT=2s`.
Product applies the ServiceKit deployment identity policy with its fixed service name during
configuration loading and telemetry construction. Name, environment, version and instance contain 1–128 ASCII letters, digits, dots,
underscores or hyphens. Enabled telemetry rejects development defaults and local instances. Every
non-development environment requires the same canonical `git-<12 lowercase hexadecimal>` source
version even when export is disabled; the all-zero revision is invalid. Tests supply an ordinary
stable instance such as `test-instance`. Invalid identities produce safe setting/reason diagnostics
without echoing rejected values. See the [service identity guide](../../docs/go-implementation/service-identity.md).

The application supplies the six approved non-Kubernetes identity fields on trace and metric
resources and on validated service logs. Alloy adds Kubernetes identity later. QA telemetry and
its identity are enabled by the QA overlay: release preparation derives one canonical source
version for the ConfigMap and workload labels, while the base Deployment supplies the Pod UID. The
provider uses parent-based root sampling, a bounded trace batch, and a ten-second cumulative metric reader
with ServiceKit's shared request, dependency, and pool-wait histogram buckets. Both business
listeners emit a bounded server span, one request counter and duration observation, and one safe
completion log per routed request under the shared `insurance-hub/service` scope. The HTTP server
span comes from `otelhttp`, is named `GET <route>` and carries the route only as `http.route`.
Request outcomes are `success`, `invalid_request` (including a missing product), `cancelled`,
`deadline_exceeded` and `internal_error` (including storage and decoding failures). After route
selection, HTTP and gRPC propagate only W3C Trace Context: a valid `traceparent` continues the
caller's trace, B3 headers alone start a new root trace, and injection writes no B3 headers. gRPC
limits tracing to the two registered Product methods, and the `otelhttp` and `otelgrpc` handlers
record no library metrics. Probes, unmatched
paths, and malformed requests rejected before dispatch have no Product business measurement. Each
dispatched read also records one PostgreSQL call: a `postgresql list_products` or
`postgresql get_product` client span, and `insurance_hub.product.dependencies` and
`insurance_hub.product.dependency.duration` with a bounded `success`, `error`, `cancelled` or
`deadline_exceeded` outcome. A missing product is a successful call. The reader pool reports
`db.client.connection.count`, `.max`, `.wait_time` and `.timeouts` under `product-reader`.
ServiceKit's pool and dependency observers record these signals from Product's declared pool name,
dependency, operation and readiness values; any other value records `unknown`. An owned runtime callback records Go memory, allocation, GC-cycle,
goroutine, and processor signals under the shared `insurance-hub/service/runtime` scope. The Go
memory-limit datapoint is present only when a runtime memory limit is configured. The pool and
runtime callbacks stop during the shared shutdown budget. Request logs remain local JSON when telemetry is disabled.

Callers with a shorter deadline keep that deadline. Acquisition and query work share the request
budget rather than starting new clocks. Startup, readiness, and shutdown each use their one
documented budget. Startup pings PostgreSQL, verifies `SELECT` access to `public.product`, and binds
all listeners before readiness becomes true, then logs one `service started` record with the gRPC,
HTTP and management listener addresses. `/livez` is process-only; `/readyz` performs a bounded
read-access check, treats an empty table as healthy, returns `503` during dependency loss or drain,
and recovers without changing schema or permissions. Each evaluated readiness check records
`insurance_hub.product.dependency.ready` for `gateway` and `postgresql`, so a withdrawal names the
failing boundary. The composition root closes the singleton pool after partial startup or process
shutdown.

The `go_product_reader` role also carries a server-side `statement_timeout` of `6s`, above
`DB_QUERY_TIMEOUT` and below `REQUEST_TIMEOUT`, so it only catches a statement the service did not
bound.


## Reusable foundation parity

Product and the [Go scaffold](../../templates/go-service/README.md) consume the public
[ServiceKit module](../../libs/servicekit/README.md) for shared configuration, identity, logging,
health, lifecycle and telemetry mechanics. Product pins
`github.com/igor-baiborodine/insurance-hub/libs/servicekit v1.3.0` in [go.mod](go.mod), with
checksums in [go.sum](go.sum) and the matching `SERVICEKIT_VERSION` in [Makefile](Makefile).
Normal builds resolve that published version with `GOWORK=off`, without a local replacement or
a sibling checkout. Library versions are independent of Product image versions.

Each consumer owns its configuration policy, transport behavior and resource composition; neither
imports the other's private implementation. The inventory below distinguishes shared mechanics
from Product policy and consumer-owned transport/lifecycle code. Bare `make` prints help; tool
installation requires explicit `make bootstrap-tools`.

| Boundary | Aligned behavior | Intentional Product adaptation |
| --- | --- | --- |
| [Config](internal/config/config.go) and [startup](cmd/server/main.go) | ServiceKit value groups, parsing/host predicates and safe diagnostics. | Ordered loading, three listeners, database URL/pool validation, database timeout budgets and the ServiceKit identity policy with the fixed Product name; enabled exporter timeout stays 2s. |
| [ServiceKit logger](../../libs/servicekit/logger/logger.go) and the [completion log](internal/logger/logger.go) | UTC JSON, six-field identity, trace correlation, recursive redaction and `request completed` records independent of diagnostic threshold. | Product service identity. |
| [ServiceKit health](../../libs/servicekit/health/health.go) | Bounded dependency probes recheck cancellation and lifecycle readiness after success; withdrawal during a probe returns 503; liveness stays independent. | PostgreSQL read-access probe supplied by composition. |
| [gRPC](internal/grpc/server.go) | Known methods begin observation before decoding and finish once at the final stats event. All 17 canonical status names remain distinct; invalid codes normalize to UNKNOWN. Pre-handler rejection and send-size failure appear in completion logs and metrics. Unknown methods do not create Product observations or arbitrary method labels. | ListProducts/GetProduct contracts, Product validation/mapping and bounded list/get operation labels. |
| [Request telemetry](internal/telemetry/request.go) | Final status, the shared bounded outcome set, request counter/duration and safe completion logging. | Product metric names, HTTP status handling, and the mapping of a missing product to `invalid_request` and of storage and decoding failures to `internal_error`. |
| [Dependency telemetry](internal/telemetry/dependency.go) and [pool telemetry](internal/postgres/telemetry.go) | ServiceKit's pool and dependency observers own the names, units, buckets, span shape, `unknown` mapping and error status. | Product's `insurance_hub.product` prefix, `product-reader` pool, PostgreSQL operations and `gateway`/`postgresql` readiness values. |
| [Provider adapter](internal/telemetry/telemetry.go), shared [runtime metrics](../../libs/servicekit/telemetry/runtime.go) and [diagnostics](../../libs/servicekit/telemetry/diagnostics.go) | ServiceKit owns cumulative OTLP providers, runtime instruments, default W3C-only propagation, safe SDK diagnostics and bounded provider cleanup including partial startup. | ServiceKit's runtime scope, latency and pool-wait views, and fixed 2s export/retry budgets. |
| [Lifecycle](internal/service/service.go) | ServiceKit `lifecycle` owns the drain tracker, gateway connection wait, internal dial target, bounded HTTP shutdown, gRPC stop and listener close; composition owns resource acquisition, readiness withdrawal, ordering and cleanup. | Product startup/read-access verification, singleton pool, three listeners, parallel drains and an exporter-timeout forced-cleanup reserve. |
| [Make](Makefile) | Help is the non-mutating default; shared pins and explicit setup/check commands retain their owners. | SQL generation, migration/seed executables, PostgreSQL integration and Product deployment targets. |

The config/startup, health and gRPC regression tests exercise these shared invariants. Real gRPC
cases cover unsupported compression, malformed protobuf, receive/send limits and preserved Product
domain outcomes. Existing HTTP propagation, identity, database and lifecycle suites cover the
service adaptations. Shared changes must preserve both consumers' contracts while Product keeps
its request classifications, business metrics and database behavior local.

### ServiceKit upgrades and reversion

Before an upgrade, verify the exact `libs/servicekit/vX.Y.Z` tag, source SHA, successful
[library release workflow](../../.github/workflows/go-release-lib.yml), and public proxy/checksum
resolution as described in the [library release contract](../../libs/servicekit/README.md#release).
A tag alone does not establish a successful release. During v1, minor and patch releases preserve
backward compatibility; a breaking change requires a separately reviewed major release with
migration notes and explicit consumer review.

Change Product's `SERVICEKIT_VERSION` to the selected exact version, then run
`make -C services/product-service update-deps` and review the complete `go.mod`/`go.sum` diff.
That target resolves all Product dependency pins, so check for unrelated changes. Include any
required Product adapter/configuration changes in the same consumer PR. Run
`make -C services/product-service check-servicekit`,
`make -C services/product-service check-go-pr FORMAT_SCOPE=all`, and
`make -C services/product-service image-check`, then
complete the [shared validation workflow](../../.github/workflows/go-pr-shared.yml).
The identity policy extension above is configuration support, not authorization to enable QA
telemetry or change deployed traffic.

For a later upgrade rollback, restore the previously validated Product pin, matching checksums,
Make pin and any affected adapter/configuration changes together, then rerun those checks.
`v1.3.0` is the current Product pin; `v1.2.0` remains the previously validated consumer pin, but
it lacks the shared pool and dependency observers, so a rollback to it also restores Product's own
observers.
`v0.2.0` lacks the final runtime-metric export fix and is not a pin-only rollback target for the
adopted Product code. Reversing the first adoption instead requires restoring Product's
pre-extraction implementations and removing its active-consumer registration together. Do not move
a published library tag or change another consumer's pin.

## Runtime contracts and boundaries

The two business listeners are intentionally anonymous internal entries.
They do not validate JWTs, enforce Product roles, or expose gRPC reflection or HTTP profiling.
They must not be published directly. The legacy gateway authenticates the user-facing request and
calls Product over the private HTTP service. NetworkPolicy admits HTTP 8080 only from that labeled
gateway, admits RPC 9090 only from the same-environment `policy-api` Pods, denies
management 8081 to ordinary Pods, and limits egress to DNS,
PostgreSQL, and QA Alloy when telemetry is enabled.

| Entry | Successful behavior | Bounded failure behavior |
| --- | --- | --- |
| HTTP `GET /products` | `200 application/json` with the complete legacy-compatible Product array. | Unsupported methods return `405`; application/storage failures return only `500 {"message":"Internal Server Error"}`. |
| HTTP `GET /products/{code}` | Exact, case-sensitive lookup and legacy-compatible Product JSON. | Missing/unknown paths return the accepted `404` body; malformed percent encoding returns the accepted `400` body; other application/storage failures use the generic `500`. |
| gRPC `product.v1.ProductService/ListProducts` | Generated `ListProductsResponse` with the complete catalog. | Safe `Canceled`, `DeadlineExceeded`, `Unavailable`, or `Internal` status details. |
| gRPC `product.v1.ProductService/GetProduct` | Generated `GetProductResponse` for an exact code. | Empty/invalid requests are `InvalidArgument`; missing products are `NotFound`; dependency and internal failures remain bounded as above. |
| Management `GET /livez` / `GET /readyz` | Constant text responses for process liveness and dependency-aware readiness. | Readiness returns constant `503 not ready` during startup, dependency loss, or drain; it never returns a database cause. |

The HTTP contract is implemented by
[`internal/gateway/handler.go`](internal/gateway/handler.go), generated HandlerClient registration,
and its transport-owned DTO mapper. The
versioned gRPC schema is [`api/product/v1/product_service.proto`](api/product/v1/product_service.proto),
with generated Go bindings under [`gen/product/v1`](gen/product/v1). Structured logs redact
credentials, tokens, request/response payloads, and arbitrary error causes. Telemetry is disabled by
default and requires no collector; QA enables OTLP through its release configuration.

The `read-only` suite proves the runtime identity has only the required database connect, schema
use, and Product table select privileges. Issue #190 owns separate migrator/seeder identities,
protected target enrollment, and a prerequisite Job; the service never falls back to an owner
credential and never migrates or seeds during API startup. Earlier differential evidence remains
historical compatibility input.

### Interim security validation

The gateway owns caller authentication. Product accepts private HTTP and gRPC requests without
parsing JWTs and receives only its restricted PostgreSQL reader credentials. The NetworkPolicy
controls which workloads may reach the service, and the management listener remains private.

The module's `make -C services/product-service check` runs the direct HTTP/gRPC access matrix as
part of its full integration gate, enforcing all eighteen accepted case IDs on each transport.
Use `make -C services/product-service test-tooling` for focused Product tooling behavior. The
retired Java baseline/security scripts and root targets are historical only and no longer form a
supported validation path. The
[contributor validation matrix](../../CONTRIBUTING.md#change-based-local-validation) records when
the broader local checks and evidence are required.

`make -C services/product-service security-verify` is a separate read-only probe for an explicitly
selected, already running Go target. The [deployment runbook](deployment-runbook.md)
defines its endpoint/context inputs and the rendered/effective resource and read-only role checks.
Anonymous internal access is a compatibility constraint; `ClusterIP` does not authenticate
in-cluster callers, so the NetworkPolicy and gateway admission label are part of the deployed
boundary.

## Product catalog architecture

The module serves one capability, the Product catalog. `internal/domain` holds the `Product`,
`Cover` and question values, and `internal/application` holds the `ListProducts` and `GetProduct`
use cases with their `ProductReader` port. The
[service architecture guide](../../docs/go-implementation/service-architecture.md) describes the
shared structure, the dependency rule and the arrow notation; this section shows how Product
applies them.

`postgres.Reader` satisfies the application-owned `ProductReader` interface implicitly. Its
compile-time assertion documents the relationship, and the reader imports `internal/application`
for the port and its errors, never the reverse.

In this component diagram, solid arrows show source dependencies: the importing package points at
the package it imports. Dashed arrows show startup wiring and runtime calls; they do not assert an
import.

```mermaid
flowchart LR
    subgraph Core["Product catalog core"]
        Domain["internal/domain<br/>catalog.go: Product, Cover, Question, Decimal"]
        UseCases["internal/application<br/>catalog.go: ListProducts, GetProduct, ProductReader port"]
        UseCases --> Domain
    end

    subgraph Adapters["Inbound and outbound adapters"]
        HTTP["internal/gateway<br/>generated HandlerClient, HTTP DTO and HTTP errors"]
        GRPC["internal/grpc<br/>protobuf mapping and status"]
        Proto["gen/product/v1<br/>generated from the api/product/v1 contract"]
        PG["internal/postgres<br/>Reader, JSONB decoder, pgx"]
        SQLC["internal/postgres/dbgen<br/>generated SELECT queries"]
    end

    HTTP --> Proto
    HTTP --> Telemetry["internal/telemetry"]
    GRPC --> UseCases
    GRPC --> Domain
    GRPC --> Proto
    GRPC --> Telemetry
    PG --> UseCases
    PG --> Domain
    PG --> SQLC
    PG --> Config["internal/config"]
    Telemetry --> UseCases
    Telemetry --> Config
    Telemetry --> Logger["internal/logger"]

    Entry["cmd/server"] --> Composition["internal/service<br/>composition root"]
    Entry --> Config
    Commands["cmd/migrate, cmd/seed"] --> Composition
    Commands --> Administration["internal/administration"]
    Administration --> PG
    Composition --> HTTP
    Composition --> GRPC
    Composition --> PG
    Composition --> UseCases
    Composition --> Domain
    Composition --> Proto
    Composition --> Telemetry
    Composition --> Config
    Composition --> Administration
    Composition -.->|"startup: injects generated RPC client"| HTTP
    Composition -.->|"startup: injects use cases"| GRPC
    HTTP -.->|"runtime: calls local gRPC"| GRPC
    GRPC -.->|"runtime: calls"| UseCases
    UseCases -.->|"runtime: ProductReader port"| PG
    PG -.->|"runtime: SELECT"| DB[("PostgreSQL public.product")]
```

The concrete package and file responsibilities are:

| Package or file | Responsibility |
| --- | --- |
| [`cmd/server/main.go`](cmd/server/main.go) | Loads configuration, creates the redacting logger, owns signal handling, and invokes the composition root. |
| [`cmd/migrate/main.go`](cmd/migrate/main.go) / [`cmd/seed/main.go`](cmd/seed/main.go) | Parse explicit command settings, read the selected protected files, own signals and delegate to the administrative composition roots. |
| [`internal/service`](internal/service) | Constructs and owns runtime or administrative database resources, injects them into the selected operation, and owns startup and cleanup. |
| [`internal/administration`](internal/administration) | Owns protected target checks, versioned Product schema creation, Goose locking, read-only status and generic catalog seeding. |
| [`internal/domain/catalog.go`](internal/domain/catalog.go) | Owns transport-independent Product catalog values and exact decimal tokens. |
| [`internal/application/catalog.go`](internal/application/catalog.go) | Owns `ProductReader`, `ListProducts`, `GetProduct`, and application errors. |
| [`internal/postgres`](internal/postgres) | Owns runtime pool and administrative database construction, restricted read execution, sqlc use, JSONB decoding, storage error classification, and safe database/pool telemetry. |
| [`internal/gateway`](internal/gateway) | Registers the generated Product client and owns accepted URI behavior, HTTP DTO/presence/decimal mapping, metadata filtering, JSON responses, and HTTP error mapping. |
| [`internal/grpc`](internal/grpc) | Owns generated-service registration, validation, domain-to-protobuf mapping, limits, tracing hooks, and status mapping. |
| [`internal/config`](internal/config) | Parses and validates the bounded runtime settings and holds the database URL in a redacting type. |
| [`internal/logger`](internal/logger) | Owns the `request completed` completion-log contract over ServiceKit's logging mechanics. |
| [`internal/telemetry`](internal/telemetry) | Adapts ServiceKit providers to Product identity, histogram views and runtime scope; retains Product request classification/accounting and completion behavior. |
| [`libs/servicekit`](../../libs/servicekit/README.md) at `v1.3.0` | Owns reusable config/identity helpers and identity policy, structured redaction and trace correlation, health primitives and the management server, drain and stop mechanics, OTLP provider lifecycle, runtime metrics, pool and dependency observers, shared latency buckets and SDK diagnostics. Product composition owns installation and cleanup. |
| [`api/product/v1`](api/product/v1) / [`gen/product/v1`](gen/product/v1) | Own the versioned protobuf source and generated Go boundary. |

For a get-product request:

1. The HTTP gateway selects a normalized route, starts its server span, and invokes the generated
   Product client over the process-owned local gRPC connection. Direct RPC starts at the same gRPC
   boundary, which validates `GetProductRequest` before calling the composition-owned application
   span wrapper.
2. `GetProduct` validates the code and calls its application-owned `ProductReader` port.
3. Runtime interface dispatch reaches `postgres.Reader`, which uses the sqlc-generated exact
   parameterized lookup and converts the stored JSONB into domain values.
4. The gRPC adapter maps the domain Product to protobuf. The HTTP gateway maps that response to the
   accepted HTTP DTO. A missing product or bounded failure maps to the caller transport's safe
   contract. Each traversed request boundary records its outcome, status, duration, and correlated
   completion log.

Stored JSONB exists only at the PostgreSQL boundary, Product domain values cross the application
port, protobuf messages cross the local RPC boundary, and HTTP DTOs stay in the gateway.
Both public transports therefore reuse the same gRPC and application paths without moving
wire/storage types into the core.

## Container release and deployment

The [Product Go deployment runbook](deployment-runbook.md)
owns image publication, local-dev/QA prerequisites, reader provisioning, rollout/rotation recovery,
database initialization, and Go-only stop/restoration. Use root `go-svc-* SVC_NAME=product` targets
and the `reader` and `administration` Product role profiles. PR checks build and test.
For a Product image-build input merged to canonical `main`, **Go Service Release** uses the same
standard module convention intended for future Go services. Release inputs are the Dockerfile,
Docker context policy, module manifests, and non-test content copied from `cmd`, `gen`, and
`internal`; documentation, scripts, tests, generator inputs, and local validation configuration do
not publish an image. The workflow creates the scoped semantic release, builds once, publishes
semantic and short-SHA image tags, resolves the image digest, and commits the semantic version plus
an immutable Product source/prerequisite/API tuple. Release preparation derives
`git-<12-hex-source>` from the image source revision, verified against the image's OCI revision. It
supplies that version to the QA workload labels, configuration, logs, and telemetry, and a
manifest-only promotion keeps it. The QA Flux root includes the Product release bundle.

**Go Module PR Check** runs Product's focused `check-go-pr` target only when a qualifying
Product input changes and the complete pull-request diff touches no second supported Go module. It
owns Product's Go, Protobuf, SQL, race-enabled unit/coverage, disposable PostgreSQL integration,
build, dependency, generated-code, contract, vulnerability, and 75% coverage gates. Release
selection, image, overlay, role-tooling, baseline, and deployment-tooling checks remain local and
run when their inputs change. Local `go-svc-deploy-test` owns only its labelled disposable namespace
in an explicitly prepared local Kind cluster. Neither hosted validation nor that local suite
establishes shared-environment acceptance. `make go-svc-release-test` proves generic service
selection, QA-entry requirements, and per-service bundle preparation with controlled fixtures.

The shared release workflow reads service and target policy from
[`scripts/go/service/catalog.json`](../../scripts/go/service/catalog.json). It uses one preparation
path for every registered service; optional initialization selects the immutable Flux prerequisite
bundle. Administration manifests live below `product/base/administration` and each environment's
`product/administration` overlay, outside the API's Kustomize resource list. The shared deployment
engine owns Job ordering and release checks; Product-specific workload and SQL probes remain in
[`product_deployment_checks.py`](scripts/product_deployment_checks.py).
PostgreSQL roles and workload Secrets use this module's `resource-inspect`, guarded
`resource-ensure`, `resource-verify`, `resource-rotate`, and `resource-revoke` targets. Their
implementation and focused tests are service-local; API startup never invokes them.
The local-dev and QA API overlays also own the Product NetworkPolicy. Both allow gateway HTTP/RPC,
DNS, and Product PostgreSQL only; QA additionally allows OTLP to its Alloy instance.
