<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Document service](#document-service)
  - [Prerequisites](#prerequisites)
    - [Mutating and runtime targets](#mutating-and-runtime-targets)
    - [Non-mutating validation targets](#non-mutating-validation-targets)
    - [Go file selection](#go-file-selection)
    - [Setup and normal validation](#setup-and-normal-validation)
    - [Repository onboarding](#repository-onboarding)
  - [Runtime configuration](#runtime-configuration)
  - [Run and stop the service](#run-and-stop-the-service)
  - [Example RPC and HTTP gateway](#example-rpc-and-http-gateway)
  - [Architecture and ownership](#architecture-and-ownership)
    - [Package map and request walkthrough](#package-map-and-request-walkthrough)
  - [Deployment and operation](#deployment-and-operation)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Document service

This standalone module is the private Go Document service. It provides compatible
PostgreSQL/MinIO lookup plus Kafka-driven document registration and rendering. The local-dev and QA
desired states select Go for ordinary traffic and generation while retaining the quiesced Java
Deployment and all Java source and legacy resources. Applying the QA state remains a separately
authorized Flux operation.

The module identity is
`github.com/igor-baiborodine/insurance-hub/services/document-service`. It resolves published
Servicekit `v1.3.0` with `GOWORK=off` and no filesystem replacement or private service import. The
service provides `DocumentService/FindDocuments`, a generated HTTP gateway and Swagger 2.0
contract, typed PostgreSQL/MinIO configuration, safe structured logging, optional trace and metric
export, three owned listeners, dependency-aware health and bounded signal-driven shutdown.

## Prerequisites

- Go 1.27.5 exactly
- uv 0.13.1 for the repository CPython environment
- managed CPython 3.14.8; repository-level `make python-toolchain-setup` provisions it without
  changing system Python
- GNU Make 4.3 or newer
- Git for the default changed-file formatting scope; `FORMAT_SCOPE=all` also works outside Git
- GCC on Linux for `test-race`
- Network access when the Go module proxy/checksum service, source-based tool installation, Buf
  Schema Registry dependencies, or `vuln.go.dev` are not already cached

All Go and tooling operations use this module's Makefile. Bare `make` displays help without installing tools. Run module targets from
`services/document-service/`, or use `make -C services/document-service <target>` from the repository root.
Tool installation, dependency maintenance, formatting, linting, tests, builds, vulnerability
analysis, and execution set `GOWORK=off`; normal validation uses readonly module resolution and
never depends on a root workspace or filesystem replacement. `GO` may override the Go executable,
and `UV` may override uv. `test-tooling` preserves both selections across nested Make boundaries;
it also prefers the selected Go executable's directory when child tools invoke
`go` by name.

`bootstrap-tools` verifies or provisions the repository's ignored `.venv/` from the root
`.python-version`, `pyproject.toml`, and `uv.lock`, then installs these exact binaries under the
module's ignored `.tools/bin/`:

- Buf 1.73.0
- protoc-gen-go 1.36.12
- protoc-gen-go-grpc 1.6.2
- protoc-gen-grpc-gateway 2.30.0
- protoc-gen-openapiv2 2.30.0
- golangci-lint 2.14.0
- govulncheck 1.8.0

### Mutating and runtime targets

These operations persist source/tool changes or start a developer-owned service and are never
hidden inside `check`. Validation targets may start bounded disposable dependencies only where the
non-mutating table below says so:

| Target                   | Mutation or side effect                                                                                                    | Prerequisite and network behavior                                                              |
|--------------------------|----------------------------------------------------------------------------------------------------------------------------|------------------------------------------------------------------------------------------------|
| `make python-toolchain-setup` | Installs managed CPython 3.14.8 when needed and creates or synchronizes the repository's ignored `.venv/` from the root lock. | uv 0.13.1 and Python package/index access unless cached; rejects a conflicting existing root environment. |
| `make bootstrap-tools`   | Runs the repository Python setup, then installs or replaces only binaries under the module's ignored `.tools/bin/`; it does not change source, generated output, or manifests. | uv 0.13.1, Go 1.27.5, and source/module download access unless cached; finishes by running `verify-tools`. |
| `make update-deps`       | Updates only `go.mod` and `go.sum` to the Makefile's pinned runtime/generated-code dependencies, then tidies.              | Go proxy and checksum access unless cached.                                                    |
| `make update-proto-deps` | Updates only `buf.lock` for the schema dependency declared in `buf.yaml`.                                                  | Verified pinned Buf binary and BSR access unless cached.                                       |
| `make format`            | Rewrites only the selected eligible handwritten Go files through gofumpt, goimports, then golines at 100 columns.          | Verified pinned tools; file selection is described below.                                      |
| `make format-proto`      | Rewrites only `api/document/v1/document_service.proto` with pinned Buf.                                                    | Verified pinned tools.                                                                         |
| `make gen-proto`         | Removes and regenerates the exact declared Go/gateway/Swagger inventory under `gen/`.                                     | Pinned Buf and generators already installed; BSR access unless cached.                         |
| `make run`               | Starts `./cmd/server`; it changes no repository file.                                                                      | Go 1.27.5; readonly modules; runtime settings below.                                           |

Generated bindings must never be edited by hand. `gen-proto` owns only:

```text
gen/document/v1/document_service.pb.go
gen/document/v1/document_service.pb.gw.go
gen/document/v1/document_service_grpc.pb.go
gen/openapiv2/document/v1/document_service.swagger.json
```

### Non-mutating validation targets

These targets preserve the module outside ignored `.tools/`. Targets that invoke pinned tools
require `bootstrap-tools` to have been run explicitly.

| Target                      | Coverage                                                                                                                                                                                                                                                                   | Network or other prerequisite                                                                                                                                                      |
|-----------------------------|----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `make verify-tools`         | Exact Go/tool versions, golangci-lint schema and formatter order, module/import prefix, 100-column settings, readonly loading, all-test lint scope, and vet-equivalent coverage.                                                                                           | All seven pinned binaries already installed; no installation.                                                                                                                      |
| `make python-toolchain-check` | Exact CPython, pytest, Ruff, and root locked-environment identity without installing or changing packages. | uv 0.13.1 and the provisioned repository environment, or a verified `PYTHON` override containing the root-locked tools. |
| `make python-check`         | Ruff format/lint plus the focused generated-gateway contract tests for Document-owned Python. | Passing `python-toolchain-check`; no Go tools or network mutation. |
| `make dockerfile-check` | Exact generated Dockerfile bytes against the validated service configuration and repository-owned fixed template. | Managed Python; no container runtime or mutation. |
| `make image-check` | Builds the generated Dockerfile from committed source identity, inspects OCI/runtime identity, then runs the image through the real PostgreSQL/MinIO lookup fixture with exact bytes, empty lookup, readiness, safe startup identity, graceful shutdown and bounded cleanup. | Docker Buildx, OpenSSL and psql. The lookup uses the pinned containerized MinIO client instead of host `mc`; missing pinned PostgreSQL, MinIO and client images are pulled by digest. |
| `make format-check`         | The same ordered formatter pipeline and selected handwritten files as `format`, reported without rewriting them.                                                                                                                                                           | Verified tools; file selection below.                                                                                                                                              |
| `make check-deps`           | Reproduces `update-deps` in a temporary standalone module and compares `go.mod` and `go.sum`.                                                                                                                                                                              | Go proxy/checksum access unless cached.                                                                                                                                            |
| `make format-proto-check`   | Buf formatting for the one owned schema.                                                                                                                                                                                                                                   | Verified tools.                                                                                                                                                                    |
| `make lint-proto`           | Buf lint for the one owned schema.                                                                                                                                                                                                                                         | Verified tools and locked BSR dependencies.                                                                                                                                        |
| `make check-proto-breaking` | Current schema against `testdata/contract-baseline/` with Buf `FILE` rules. The baseline is fixed and never promoted automatically.                                                                                                                                        | Verified tools and readable checked-in baseline/lock data.                                                                                                                         |
| `make check-proto-drift`    | Exact generated path set and bytes against two isolated regenerations, detecting added, modified, missing, deleted, and non-reproducible output.                                                                                                                           | Verified tools and BSR access unless cached.                                                                                                                                       |
| `make check-gateway-contract` | Generated Swagger route, schemas, media types, responses and safe examples against `testdata/http-contract.json`. | Managed Python and readable generated Swagger; no service process or network. |
| `make lint`                 | golangci-lint over `./...`, including tests and vet-equivalent analysis; generated, vendor, third-party, fixture, and tool paths are excluded by configuration.                                                                                                            | Verified tools; readonly modules.                                                                                                                                                  |
| `make test`                 | Every package under `./...`, including `cmd/server`, generated consumers, configuration, transport, health, logging, service lifecycle, and telemetry.                                                                                                                     | Go 1.27.5; readonly modules.                                                                                                                                                       |
| `make test-race`            | The same complete package/test scope as `test`, with race instrumentation.                                                                                                                                                                                                 | Go 1.27.5, readonly modules, and a C compiler.                                                                                                                                     |
| `make test-integration` | Exercises real HTTP-to-RPC lookup, the generation core and the Dashboard-aligned worker with owned disposable PostgreSQL, MinIO, JSReport and TLS Kafka containers, then removes them. One focused smoke carries an isolated-group event through render, upload and metadata into the real HTTP-to-RPC lookup; companion cases cover duplicates, malformed-followed-by-valid input, a restart that resumes from committed progress, and the earliest-offset start without a group and after out-of-range commits. It does not use configured live targets or retain dependency state. | Docker, OpenSSL and psql. Missing pinned PostgreSQL, MinIO, MinIO-client, JSReport, Kafka and Poppler PDF-text images are pulled by digest. PDF text extraction runs in a network-disabled, read-only disposable container. |
| `make resource-test-integration` | Runs the complete disposable PostgreSQL/MinIO migration, protection, credential-replay and lookup suite plus the generation and Kafka worker smokes. | The `test-integration` prerequisites plus host `mc` for the administration scenarios. Missing pinned fixture images are pulled by digest. |
| `make build`                | Every package under `./...` and an executable `server`, with build output in a removed temporary directory.                                                                                                                                                                | Go 1.27.5; readonly modules.                                                                                                                                                       |
| `make vulncheck`            | Reachability-aware analysis of every package under `./...`.                                                                                                                                                                                                                | Verified govulncheck; access to `vuln.go.dev` unless cached.                                                                                                                       |
| `make check`                | In order: tool/configuration verification, Go and Protobuf format checks, Go and Protobuf lint, race tests, the owned disposable lookup, generation, Kafka-worker and event-to-lookup smokes, build, dependency reproduction, generation drift/reproducibility, compatibility, and vulnerability analysis. It does not repeat the equivalent non-race suite. | All prerequisites and network access inherited from its checks. It never installs tools, formats, tidies, regenerates real output, updates baselines, uses configured live targets, or deploys. It starts and removes the `test-integration` containers and may pull their pinned digests. |
| `make test-tooling`         | Pytest-managed Git-free disposable copies containing controlled Go-format, lint, test, dependency, schema, compatibility, and generated-output defects; each intended gate must reject its defect without mutation. Child commands have 20-minute phase deadlines inside a 60-minute suite deadline, 30-second activity heartbeats, and bounded process-group cleanup. | Verified Python and Go tools; temporary storage and the network/cache prerequisites of nested checks. |

The shared `test-tooling` runner handles SIGINT and SIGTERM, unwinds the active child process group, and
returns 130 or 143 when invoked through `scripts/test-tooling.sh`. GNU Make reports an interrupted
`test-tooling` recipe with its own nonzero Make status after the runner exits; it does not preserve
the runner's numeric status. The runner disables pytest temporary-path retention, so its disposable
tooling fixtures are removed after successful, failed, and interrupted sessions.

The API startup never creates schema, roles, buckets or credentials. The release initialization
Job runs the migrator before the API rolls, and the resource-administration targets own roles,
buckets and credentials; see the deployment runbook.

### Go file selection

`format` and `format-check` share one stable ordered selector:

- `FORMAT_FILES="path/a.go path/b.go"` has highest precedence and accepts only module-relative
  handwritten Go files.
- `FORMAT_SCOPE=all` selects every eligible handwritten Go file and works without Git.
- The default `FORMAT_SCOPE=changed` compares tracked added/copied/modified/renamed files against
  `FORMAT_BASE` when supplied, or against `HEAD`, then includes eligible untracked files.
- An unresolved supplied base fails. A legitimate zero-file selection is reported as zero and does
  not broaden scope.
- Generated headers and paths under `gen/`, `vendor/`, `third_party/`, `testdata/`, and `.tools/`
  are excluded. Escaping the module or selecting an excluded file explicitly fails.

### Setup and normal validation

Bootstrap and refresh owned generated/dependency content explicitly:

```sh
make bootstrap-tools
make update-proto-deps
make gen-proto
make update-deps
make format FORMAT_SCOPE=all
make dockerfile-generate
```

Run normal non-mutating validation after tools are installed:

```sh
make check FORMAT_SCOPE=all
make test-tooling
```

### Repository onboarding

The generic Go PR workflow selects qualifying inputs under this immediate `services/*-service`
module. Root topology, active Servicekit-consumer and service-dispatch registration are completed
separately so each owner can validate the final Document identity. See the
[module topology guide](../../docs/go-module-topology.md).

## Runtime configuration

Settings are read once from the process environment. An explicitly empty setting is invalid unless
the optional OTLP endpoint is empty while telemetry is disabled. Diagnostics name the setting and
do not repeat its supplied value.

| Setting | Default | Validation |
| --- | --- | --- |
| `SERVICE_NAME` | `document-service` | Must equal the service's fixed logical name. |
| `HTTP_ADDR` | `127.0.0.1:8080` | Valid host and numeric port; port `0` is available for tests. |
| `GRPC_ADDR` | `127.0.0.1:9090` | Valid host and numeric port; port `0` is available for tests. |
| `HEALTH_ADDR` | `127.0.0.1:8081` | Valid host and numeric port; port `0` is available for tests. Nonzero listener addresses must be pairwise distinct. |
| `HTTP_MAX_HEADER_BYTES` | `16384` | Integer from 1024 through 1048576; applied by the business HTTP server. |
| `HTTP_MAX_BODY_BYTES` | `4096` | Integer from 1024 through 1048576; overflow is rejected before RPC. |
| `HTTP_READ_HEADER_TIMEOUT` | `5s` | Positive duration no greater than `HTTP_READ_TIMEOUT`. |
| `HTTP_READ_TIMEOUT` | `10s` | Positive duration no greater than `HTTP_WRITE_TIMEOUT`. |
| `HTTP_WRITE_TIMEOUT` | `10s` | Positive duration greater than `REQUEST_TIMEOUT`. |
| `HTTP_IDLE_TIMEOUT` | `30s` | Positive duration. |
| `LOG_LEVEL` | `info` | A level accepted by `slog.Level`, including documented offsets. |
| `REQUEST_TIMEOUT` | `4s` | Positive duration bounding HTTP admission and lookup; never extends a shorter caller deadline. |
| `PROBE_TIMEOUT` | `2s` | Positive duration bounding initial gateway connection and readiness checks. |
| `GRPC_MAX_RECV_BYTES` | `25165824` | Positive integer through 24 MiB; server receive and gateway-client send limit. |
| `GRPC_MAX_SEND_BYTES` | `25165824` | Positive integer through 24 MiB; server send and gateway-client receive limit. |
| `DOCUMENT_DATABASE_URL` | required | PostgreSQL reader URL; retained in a redacting value. |
| `DB_MAX_CONNS` | `4` | Integer from 1 through 16. |
| `DB_CONNECT_TIMEOUT` / `DB_ACQUIRE_TIMEOUT` / `DB_QUERY_TIMEOUT` | `3s` / `1s` / `2s` | Positive bounded database durations. |
| `MINIO_ENDPOINT` / `MINIO_ACCESS_KEY` / `MINIO_SECRET_KEY` / `MINIO_BUCKET` | required | Fixed HTTP(S) origin, redacted credentials and `policies` bucket. |
| `MINIO_CA_FILE` | required for HTTPS | CA bundle used with hostname verification; insecure TLS is unavailable. |
| `MINIO_FETCH_TIMEOUT` | `3s` | Positive per-object fetch duration. |
| `EVENT_WORKERS_ENABLED` | `false` | Enables registration consumption. Disabled mode requires every Kafka, renderer and writer-only setting below to be unset and constructs none of those resources. |
| `KAFKA_BROKERS` | required when workers are enabled | Comma-separated TLS `host:port` bootstrap addresses. |
| `KAFKA_GROUP` | `document-service` when enabled | The ordinary serving group. It needs no prepared progress: without a committed position the worker starts from the earliest retained offset. Qualification overrides belong only to owned fixture inputs, not serving configuration. |
| `KAFKA_REGISTERED_TOPIC` | `policy-registered` when enabled | Must select the registration topic exactly. |
| `KAFKA_CA_FILE` | required when enabled | Bounded CA bundle for TLS 1.2+ with hostname verification; plaintext and reset fallback are unavailable. |
| `JSREPORT_URL` | required when enabled | Private HTTP origin on port `5488`; credentials, another scheme/port, path, query or fragment are rejected. Runtime calls only fixed `/api/report`. |
| `DOCUMENT_WRITER_DATABASE_URL` | required when enabled | Separate PostgreSQL writer URL retained in a redacting value; reader credentials are not reused. |
| `MINIO_WRITER_ACCESS_KEY` / `MINIO_WRITER_SECRET_KEY` | required when enabled | Separate redacted object-writer credentials; the reader endpoint, CA and fixed `policies` bucket remain shared configuration. |
| `STARTUP_TIMEOUT` | `10s` | Positive bound covering dependency construction and readiness. |
| `DOCUMENT_MAX_BYTES` / `DOCUMENT_RESPONSE_MAX_BYTES` / `HTTP_RESPONSE_MAX_BYTES` | 8 MiB / 16 MiB / 24 MiB | Per-document, aggregate protobuf and JSON safety budgets. |
| `DOCUMENT_MAX_CONCURRENT_LOOKUPS` | `2` | Immediate bounded admission; saturation maps to 429. |
| `DEPLOYMENT_ENVIRONMENT` | `development` when disabled | General identity string; an explicit non-development value is required when telemetry is enabled. |
| `SERVICE_VERSION` | `development` when disabled | General identity string in `development`; otherwise exactly `git-` plus 12 lowercase hexadecimal characters with at least one nonzero suffix character, even when telemetry is disabled. |
| `SERVICE_INSTANCE_ID` | `local-<pid>` when disabled | General identity string; enabled telemetry requires an explicit value without the `local-` prefix. Kubernetes injects Pod `metadata.uid`. |
| `SHUTDOWN_TIMEOUT` | `10s` | Positive duration at least `REQUEST_TIMEOUT + OTEL_EXPORTER_OTLP_TIMEOUT`. |
| `OTEL_ENABLED` | `false` | Boolean. Disabled mode creates no exporter and needs no collector. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | unset | Required when telemetry is enabled. An `http` or `https` OTLP/gRPC URL with host and numeric port; credentials, query, fragment and HTTP path are rejected. |
| `OTEL_EXPORTER_OTLP_TIMEOUT` | `2s` | Positive duration reserved at the end of `SHUTDOWN_TIMEOUT`. |

Identity values use 1–128 ASCII letters, digits, dots, underscores or hyphens. The namespace
`insurance-hub`, implementation `go` and generated logical service name are fixed. `development` is
the only environment exempt from canonical-version validation. Enabled telemetry requires explicit
non-development environment/version/instance values and rejects the `local-` instance prefix.
Kubernetes deployments use the Downward API to inject Pod `metadata.uid`; the existing release
process derives the matching canonical version from verified full source. See the common
[Go service identity contract](../../docs/go-implementation/service-identity.md).

Logs are JSON with UTC timestamps and `service_namespace`, `service_name`, `service_version`,
`service_instance_id`, `deployment_environment_name`, and `service_implementation`. Valid logging
contexts add `trace_id` and `span_id`. Credential, token, payload, customer, policy and payment
attribute keys are redacted recursively, and error objects are redacted entirely. Callers must
still select safe fields and keep sensitive data out of messages and ordinary string attributes.
Configuration failures include validator-owned `setting` and `reason` fields alongside the redacted
error. Unrecognized errors use constant fallback fields and never contribute their raw text.
The shared `servicekit/logger.New` constructor is available for tests; process wiring uses
`servicekit/logger.NewIdentity`. The local logger package owns the required `request completed`
record and delegates its redaction and threshold handling to the shared logger.

Enabled telemetry exports traces and cumulative metrics over OTLP/gRPC to the configured collector,
using the same six identity dimensions as logs. Disabled mode creates neither exporter and needs
no collector. W3C trace context is extracted at HTTP ingress and propagated through the owned gRPC
client and registered gRPC server; arbitrary application metadata and B3 propagation are excluded.

The pinned `libs/servicekit` `v1.3.0` provider owns a nonblocking trace queue (2048 spans, 256-span
batches, one-second batch delay), a ten-second periodic metric reader, and Go runtime instruments
for memory, allocations, GC, goroutines and processor limit. Exporter initialization, retries,
flush and shutdown use bounded contexts. Safe export diagnostics are rate-limited to once per 30
seconds; queue saturation has a separate safe warning. The executable installs the shared
diagnostic handler before enabled providers and restores the previous handler after service exit.

`insurance_hub.document.requests` and `insurance_hub.document.request.duration` separately record
bounded HTTP and gRPC transport outcomes under the shared `insurance-hub/service` scope, with the
fixed `find_documents` operation (or `unknown`), the transport, the outcome and the final status.
The HTTP server span comes from `otelhttp` and is named `GET /documents/{policyNumber}` or
`unmatched`; only the selected route carries its path template, as `http.route`. The `otelhttp`
and `otelgrpc` handlers record no library metrics. Lookup instruments distinguish complete and
partial/omitted responses.

ServiceKit's dependency observer records each dependency call as the client span
`<dependency> <operation>`, `insurance_hub.document.dependencies`,
`insurance_hub.document.dependency.duration` and a completion log. The declared calls are
PostgreSQL `find_documents`, `find_object_key` and `insert_document`, object-store
`read_document` and `upload_document`, and JSReport `render_policy`; any other value records
`unknown`. Outcomes are `success`, `cancelled`, `deadline_exceeded` and `error`; a referenced
object that is missing records `error`, and inline content is not object-store activity. The
request, dependency and event duration histograms use ServiceKit's shared buckets from 5 ms
through 10 s. Request paths, queries, payloads, raw errors, headers and instance IDs are not metric
labels. The same provider connects the HTTP server, gRPC client and gRPC server trace. Service
identity stays on the resource.

Registration consumption adds `insurance_hub.document.events`, event duration and commit-failure
counters plus bounded worker enabled and in-flight-age gauges. Their only event dimension is
`registered` (or `unknown` for a rejected caller-supplied type), with fixed terminal outcomes.
Policy numbers, payloads, object keys and dependency error text are never labels or log fields.

The service lifecycle owns provider shutdown within the overall shutdown budget.
`Config` embeds the shared `Runtime`, `GRPC`, `HTTPServer`, and `Telemetry` setting groups. The local identity
type embeds `servicekit/identity.Identity` and applies the ServiceKit identity policy with the fixed
service name. Loading uses the shared
environment keys and `LoadGRPC`, then applies local
identity, listener and shutdown-budget rules. The development identity uses the shared constructor.
Embedding does not load environment variables or automatically validate settings. The telemetry
provider embeds the shared provider and uses its promoted methods directly.
All 17 canonical gRPC statuses remain distinct in completion logs and request metrics; unsupported
compression returns and records `UNIMPLEMENTED`. Unknown status values normalize to `UNKNOWN`.

Local tests use an owned loopback OTLP receiver to verify actual trace/metric transport; they do
not prove Alloy pipelines or deployed delivery.

## Run and stop the service

Start the executable from this module root:

```sh
make run
```

The owning target disables workspace mode and uses readonly module resolution. Override runtime
settings in the environment when needed; for example, this selects ephemeral loopback ports:

```sh
HTTP_ADDR=127.0.0.1:0 GRPC_ADDR=127.0.0.1:0 HEALTH_ADDR=127.0.0.1:0 make run
```

The business HTTP, gRPC and management defaults are `127.0.0.1:8080`, `127.0.0.1:9090` and
`127.0.0.1:8081`. Management exposes only `GET /livez` and `GET /readyz`. Startup marks readiness
only after the actual gRPC server is accepting the owned gateway connection and all listeners are
serving. The owned same-process connection disables grpc-go channel idleness so an inactive but
healthy gateway cannot become permanently unready. Each readiness request rechecks that the
connection remains `READY` within `PROBE_TIMEOUT`, then PostgreSQL, MinIO and, when enabled, the
event worker; liveness stays independent of those dependencies. Each evaluated check records
`insurance_hub.document.dependency.ready` (1 or 0) for `gateway`, `postgresql`, `object_store` or
`registration`, so a withdrawal names the failing boundary. A failed startup check stops startup
before readiness with an error that names PostgreSQL, MinIO or Kafka.

The `go_document_reader` and `go_document_writer` roles also carry a server-side
`statement_timeout` of `3s`, above `DB_QUERY_TIMEOUT` and below `REQUEST_TIMEOUT`, so it only
catches a statement the service did not bound. ServiceKit's pool observer reports the
`db.client.connection.*` metrics of both pools under `document-reader` and `document-writer`.

An interrupt or `SIGTERM` withdraws readiness, stops new business HTTP admission and lets accepted
HTTP handlers finish before closing the gateway connection. It then gracefully or forcibly stops
gRPC, stops management HTTP and shuts down telemetry. HTTP, connection, gRPC and management cleanup
share the cutoff at `SHUTDOWN_TIMEOUT - OTEL_EXPORTER_OTLP_TIMEOUT`; telemetry receives the final
reserved interval within the one overall deadline.

## Example RPC and HTTP gateway

The generated `document.v1.DocumentService` exposes unary `FindDocuments`. One exact, nonempty
policy number returns every retrievable matching row in the `documents` collection. Duplicates are
preserved, missing metadata is a successful empty collection, and unavailable object-backed rows
are omitted without hiding a database failure. The generated gateway exposes
`GET /documents/{policyNumber}`:

```sh
curl --fail-with-body http://127.0.0.1:8080/documents/SYN-362
```

Synthetic `%PDF-362` bytes are `{"documents":[{"policyNumber":"SYN-362",`\
`"content":"JVBERi0zNjI="}]}`. A missing segment is 404, a decoded slash is not another policy
segment, a nonempty query is 400 and an unsupported method is 405. Failures use fixed JSON envelopes.
The generated Swagger 2.0 document is
`gen/openapiv2/document/v1/document_service.swagger.json`; `testdata/http-contract.json` is the
independent contract fixture checked by `make check-gateway-contract`.

The transports log neither request/response bodies nor underlying failure details. HTTP identity,
forwarding, `Grpc-Timeout` and `Grpc-Metadata-*` headers are stripped; application metadata and
upstream response metadata have empty allowlists. `REQUEST_TIMEOUT` begins at HTTP admission and
the configured HTTP/gRPC limits remain independent. Reflection, CORS, profiling, authentication,
debug endpoints and production exposure are not enabled by this foundation.

## Architecture and ownership

Dashboard is the required reference for Kafka integration and the first troubleshooting reference
for common Kafka/worker failures. It is also the reference for common runtime, transport, telemetry
and lifecycle code. Product is used only for PostgreSQL pool, reader, migration and administration
mechanics. Neither is a runtime dependency; Document owns its domain, storage mapping and generated
contract.

| Foundation | Product reference | Document adaptation |
| --- | --- | --- |
| Go and shared libraries/tools | `go.mod`, `Makefile` | Exact matching shared pins; independent manifests and tool caches. |
| Typed configuration and identity | `internal/config/config.go` | Same six identity dimensions and the shared ServiceKit identity policy with the fixed service name; Pod UID deployment input. Existing loopback ports preserved. |
| Safe structured logs | `servicekit/logger`, `internal/logger/logger.go` | Shared UTC, recursive redaction, redacted error objects and trace correlation; local completion message. |
| Trace/metric lifecycle | `servicekit/telemetry`, `internal/telemetry/telemetry.go` | Shared provider resources, bounded queue/export/cleanup, diagnostics and process instruments; shared identity policy, runtime scope, latency and pool-wait views. |
| Dependency and pool telemetry | `servicekit/telemetry`, `internal/telemetry/dependency.go`, `internal/postgres/telemetry.go` | ServiceKit's observers own the names, units, buckets, span shape, `unknown` mapping and error status; Document declares its `insurance_hub.document` prefix, two pool names, dependency calls and readiness values. |
| Gateway, request observation and limits | Dashboard `internal/gateway`, `internal/grpc`, `internal/telemetry/request.go` | Generated real-RPC lookup, fixed operation, safe errors and bounded transport signals. |
| Health and lifecycle | `servicekit/lifecycle`, Dashboard `internal/service/service.go` | PostgreSQL/MinIO-aware readiness, three listener ownership, HTTP-first drain and ordered cleanup. |
| Kafka worker | Dashboard `internal/kafka`, configuration, service lifecycle and event telemetry | The same TLS, topic and inactive-group preflight, earliest start with a fixed reset warning, range assignment, blocked-rebalance polling, commit after handling, W3C extraction and bounded shutdown mechanics. Document deliberately polls one record and invokes its render/upload/insert use case. |
| PostgreSQL | Product `internal/postgres` and migration owners | Parameterized Document reader, explicit schema administration and Document-owned SQL files. Product's generated sqlc `:many` method buffers its complete result, so Document retains a pgx row stream to enforce its aggregate byte budget before allocation. `check-migration-schema` compares the real migrated schema with the exact Document inspector rather than a sqlc input. |
| Business architecture | Dashboard application ports and injected adapters | Document lookup owns duplicate, inline/key, omission and response-budget behavior. Document generation owns the explicit render, upload and metadata sequence through narrow ports. |


Review this adaptation map when Product or Servicekit changes an operational foundation. Document
adopts compatible fixes through its own reviewed changes and behavior tests.

### Package map and request walkthrough

| Package | Responsibility |
| --- | --- |
| `cmd/server` | Load validated settings, create identity logger, install safe enabled diagnostics, own signals/exit. |
| `internal/service` | Construct the one provider, three listeners, owned gateway connection and servers; own channel readiness, partial-start rollback and the drain order, budgets and cleanup over the shared lifecycle mechanics. |
| `internal/domain`, `internal/application` | Wire-independent Document values, lookup behavior and the generation use case. Generation validates normalized policy data and owns render → upload → metadata order, skipping the metadata row a replay has already recorded, without compensation or repair. |
| `internal/jsreport` | Fixed `POLICY` request mapping, exact decimal/date/null preservation, two-second connection/eight-second request bounds and useful bounded-PDF validation. |
| `internal/kafka` | Dashboard-aligned TLS consumer, topic and inactive-group preflight, earliest start, one-record polling, exact event mapping, the injected `GenerateDocument` function, assignment/readiness state, commit after handling and bounded shutdown. |
| `internal/postgres`, `internal/objectstore` | Bounded metadata/object reads plus separate metadata-insert and known-size `application/pdf` upload adapters. External SQL/SDK types remain outside the application ports. |
| `internal/gateway` | Strict HTTP contract, generated client registration, safe status mapping, metadata policy and HTTP telemetry. |
| `internal/grpc` | Generated lookup registration, request validation, the injected `FindDocuments` function, deadlines, size limits, safe status mapping and final-status observation. |
| `internal/config` | Compose shared setting groups, load the environment and apply Document identity and cross-setting policy. |
| `internal/logger`, `internal/telemetry` | Transport, lookup and dependency signals; shared provider construction with local policy and metric views. |
| `servicekit/config`, `servicekit/identity`, `servicekit/logger`, `servicekit/health`, `servicekit/lifecycle`, `servicekit/telemetry` | Published shared settings, identity fields and validation policy, parsing, safe logs, probes, drain and stop mechanics, and SDK resource ownership. |
| `api/document/v1`, `gen/document/v1`, `gen/openapiv2/document/v1` | Editable protobuf/HTTP contract and generated Go, gateway and Swagger output; compatibility baseline remains separate. |

The capabilities are the document lookup (`FindDocuments`) and the policy document generation
(`GenerateDocument`). In this component diagram, solid arrows show source dependencies: the
importing package points at the package it imports. Dashed arrows show runtime calls through
ports; they do not assert an import. The
[service architecture guide](../../docs/go-implementation/service-architecture.md) describes the
shared structure and this notation. Construction is described below the diagram.

```mermaid
flowchart TD
    entry["cmd/server"] --> composition["internal/service"]
    migrate["cmd/migrate"] --> composition
    migrate --> administration["internal/administration"]
    composition --> administration
    entry --> config["internal/config"]
    entry --> sharedLogger["servicekit/logger"]
    entry --> sharedTelemetry["servicekit/telemetry"]
    composition --> grpc["internal/grpc"]
    composition --> gateway["internal/gateway"]
    composition --> health["servicekit/health"]
    composition --> lifecycle["servicekit/lifecycle"]
    composition --> telemetry["internal/telemetry"]
    composition --> config
    composition --> application["internal/application"]
    composition --> kafka["internal/kafka"]
    composition --> domain
    composition --> generated
    composition --> postgres
    composition --> objectstore
    composition --> jsreport
    kafka --> application
    kafka --> domain
    grpc --> telemetry
    grpc --> generated["gen/document/v1"]
    grpc --> application
    gateway --> generated
    gateway --> telemetry
    application --> domain["internal/domain"]
    postgres["internal/postgres"] --> application
    postgres --> domain
    postgres --> config
    objectstore["internal/objectstore"] --> application
    objectstore --> config
    jsreport["internal/jsreport"] --> application
    jsreport --> domain
    telemetry --> config
    telemetry --> application
    telemetry --> logger["internal/logger"]
    application -.->|"metadata ports"| postgres
    application -.->|"content and upload ports"| objectstore
    application -.->|"renderer port"| jsreport
    telemetry --> sharedTelemetry
    logger --> sharedLogger
    config --> sharedConfig["servicekit/config"]
    config --> sharedIdentity["servicekit/identity"]
```

At startup, composition opens and checks PostgreSQL and MinIO, builds the lookup, binds all
listeners, starts gRPC, derives the same-process client target and waits for every dependency to be
ready. An HTTP lookup uses the generated client across the instrumented connection, passes protobuf
validation, queries metadata and resolves inline or object-backed content within the shorter deadline.
HTTP and gRPC record separate bounded completion signals. Shutdown withdraws readiness and drains
accepted HTTP work before connection and gRPC teardown, then closes management and telemetry within
the shared deadline.

When `EVENT_WORKERS_ENABLED=false`, composition constructs no Kafka inspector/consumer, JSReport
client, PostgreSQL writer pool or MinIO writer. When enabled, startup builds the generation runtime,
verifies the topic and that the group has no active member, acquires the consumer and waits for a
stable assignment before readiness. Without a committed position the worker starts from the
earliest retained offset. With one below the log start, or with one beyond the log end that carries
no leader epoch, it resets to the earliest retained offset and logs one fixed
`kafka offset reset to earliest` warning; the warning carries no topic, group, partition, offset or
error detail. A detected log truncation logs
one equally fixed `kafka data loss detected` warning, and the worker keeps running from where the
client resumed. The worker handles at most one
record per poll and commits each record only after its document is generated or it is skipped as
malformed. A failed generation or offset commit is retried up to three times, after 1 s, 2 s and
4 s, without a commit, and the service keeps running; a record that still fails is committed with
the `exhausted` outcome and one fixed `policy event skipped after retries` error; a commit retry does not
generate again, and a record whose commit was lost may be handled again later. The object store
clients also use minio-go's default retries inside their timeouts. Delivery is therefore at least
once, not exactly once. Shutdown cancels the worker, commits
nothing beyond handled records, releases rebalances and closes the consumer before writer
resources.

The generation core accepts one validated registration, maps it through `internal/jsreport`,
uploads `yyyy/MM/<policy>.pdf` through the MinIO writer, then inserts that UTF-8 key through the
PostgreSQL writer. Renderer/upload failure stops before metadata; database failure leaves the
uploaded object for explicit later diagnosis. Reprocessing overwrites the same object; before the
insert, the use case checks through the PostgreSQL reader whether that policy already records the
key and, if so, adds no second row. The writer role can only insert, so the check runs on the
reader pool, outside the insert transaction; one active group member means no concurrent
duplicate. Rows already duplicated stay and lookup still returns them. The adapters, use case and
worker path are disposable-tested with synthetic data.

## Deployment and operation

Use the [deployment runbook](deployment-runbook.md) for candidate, local-dev, Flux-owned QA and
guarded monitoring coordinates. Use the [observability runbook](observability-runbook.md) for
truthful state meaning, source/disposable checks, the fresh identity preflight, guarded
provisioning and read-back, Dashboard-first investigation, alert response and restoration. The Go
workload exposes separate private HTTP and management Services; gRPC binds Pod loopback for the
in-process gateway. Both final-state overlays admit only the
explicitly labeled gateway, enable group `document-service`, add bounded Kafka/JSReport egress and
writer inputs, render Java at zero replicas and select the Go gateway destination.

The runbook commands grant no live authority. Each QA workload or monitoring write requires its
own approval and a fresh identity preflight. `VERIFY_MODE=enabled` means the verifier expects both
OTel export and the final enabled worker state; it does not change either one. QA workload recovery
remains Flux-owned and monitoring restoration uses the guarded selected-service owners.

As in Dashboard, pre-transfer Kafka generation qualification is disposable. The final QA source
expresses the Go worker, writer credentials, Kafka/JSReport egress and ordinary gateway route, but
source checks and a draft pull request do not activate the shared group or publish an event. Flux
activation and the first shared-environment generation observation require separate explicit
authorization.

The standalone `cmd/migrate` uses `internal/service/administration.go` for command lifecycle,
`internal/postgres/administration.go` for connections, and `internal/administration` for migration
policy/SQL, following Product. These own Document PostgreSQL setup and read-only
status/version. The image ships the migrator as `/document-migrate`, and the release
initialization Job runs it before the API rolls; server startup never migrates. Service-local
resource tooling owns protected PostgreSQL/MinIO reader and writer credentials plus
exact-match-only jsreport template provisioning separately. See
[explicit database, writer and template administration](deployment-runbook.md#explicit-database-writer-and-template-administration)
for fresh initialization, refusals, target requirements, credential recovery and
focused `resource-test-fast`, `test-administration` and `resource-test-integration` commands. The
runtime mounts only its separate reader/writer Secrets; the migrator and administrative target
credentials are mounted only by the initialization Job.

Both command entry points use the same service-local logger facade as Product, backed by published
Servicekit logging. Administrative queries and session/lock/grant statements live in embedded
`.sql` files beside their owning administration or PostgreSQL adapter packages.
