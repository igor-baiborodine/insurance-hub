<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Policy service](#policy-service)
  - [Prerequisites](#prerequisites)
    - [Mutating and runtime targets](#mutating-and-runtime-targets)
    - [Non-mutating validation targets](#non-mutating-validation-targets)
    - [Go file selection](#go-file-selection)
    - [Setup and normal validation](#setup-and-normal-validation)
    - [Repository onboarding](#repository-onboarding)
  - [Runtime configuration](#runtime-configuration)
  - [Run and stop the service](#run-and-stop-the-service)
  - [Offer creation](#offer-creation)
  - [Policy issuance, lookup and termination](#policy-issuance-lookup-and-termination)
    - [Transactional outbox and consumers](#transactional-outbox-and-consumers)
  - [Package map and request walkthrough](#package-map-and-request-walkthrough)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Policy service

The Policy service creates priced offers for agents, issues policies from them, returns a policy's
latest details and terminates policies. Authenticated agents use the Agent Portal Gateway, which
forwards the four lifecycle operations to Policy's private business HTTP service. The private gRPC
service remains available inside the process, and a separate management listener serves liveness
and readiness.

## Prerequisites

- Go 1.27.5 exactly
- uv 0.13.1 for the repository CPython environment
- managed CPython 3.14.8; repository-level `make python-toolchain-setup` provisions it without
  changing system Python
- GNU Make 4.3 or newer
- Git for the default changed-file formatting scope; `FORMAT_SCOPE=all` also works outside Git
- GCC on Linux for `test-race`
- kubectl with Kustomize replacements and field creation support (verified with kubectl 1.34.1)
  and a full repository checkout for the Policy deployment and release fixtures
- Network access when the Go module proxy/checksum service, source-based tool installation, Buf
  Schema Registry dependencies, or `vuln.go.dev` are not already cached

All Go and tooling operations use this module's Makefile. Bare `make` displays help without installing tools. Run module targets from
`services/policy-service/`, or use `make -C services/policy-service <target>` from the repository root.
Tool installation, dependency maintenance, formatting, linting, tests, builds, vulnerability
analysis, and execution set `GOWORK=off`; normal validation uses readonly module resolution and
never depends on a root workspace or filesystem replacement. `GO` may override the Go executable,
and `UV` may override uv. `test-tooling` preserves both selections across nested
Make boundaries. It also prefers the selected Go executable's directory when child tools invoke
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

These operations are explicit and are never hidden inside `check`:

| Target                   | Mutation or side effect                                                                                                    | Prerequisite and network behavior                                                              |
|--------------------------|----------------------------------------------------------------------------------------------------------------------------|------------------------------------------------------------------------------------------------|
| `make python-toolchain-setup` | Installs managed CPython 3.14.8 when needed and creates or synchronizes the repository's ignored `.venv/` from the root lock. | uv 0.13.1 and Python package/index access unless cached; rejects a conflicting existing root environment. |
| `make bootstrap-tools`   | Runs the repository Python setup, then installs or replaces only binaries under the module's ignored `.tools/bin/`; it does not change source, generated output, or manifests. | uv 0.13.1, Go 1.27.5, and source/module download access unless cached; finishes by running `verify-tools`. |
| `make update-deps`       | Updates only `go.mod` and `go.sum` to the Makefile's pinned runtime/generated-code dependencies, then tidies.              | Go proxy and checksum access unless cached.                                                    |
| `make update-proto-deps` | Updates only `buf.lock` for the schema dependency declared in `buf.yaml`.                                                  | Verified pinned Buf binary and BSR access unless cached.                                       |
| `make format`            | Rewrites only the selected eligible handwritten Go files through gofumpt, goimports, then golines at 100 columns.          | Verified pinned tools; file selection is described below.                                      |
| `make format-proto`      | Rewrites only `api/policy/v1/policy_service.proto` with pinned Buf.                                                      | Verified pinned tools.                                                                         |
| `make gen-proto`         | Removes and regenerates the exact declared Go/gateway/Swagger inventory under `gen/`.                                     | Pinned Buf and generators already installed; BSR access unless cached.                         |
| `make run`               | Starts `./cmd/server`; it changes no repository file.                                                                      | Go 1.27.5; readonly modules; runtime settings below.                                           |

Generated bindings must never be edited by hand. `gen-proto` owns only:

```text
gen/policy/v1/policy_service.pb.go
gen/policy/v1/policy_service.pb.gw.go
gen/policy/v1/policy_service_grpc.pb.go
gen/openapiv2/policy/v1/policy_service.swagger.json
gen/product/v1/product_service.pb.go
gen/product/v1/product_service_grpc.pb.go
gen/pricing/v1/pricing_service.pb.go
gen/pricing/v1/pricing_service_grpc.pb.go
```

The Product and Pricing client bindings come from exact copies of the provider-owned contracts in
`api/product/v1/` and `api/pricing/v1/`; the gateway and Swagger generators are limited to the
`policy.v1` package. Policy imports no provider module. After a provider contract changes, copy its
`.proto` file unchanged and run `make gen-proto`.

### Non-mutating validation targets

These targets preserve source and write reports and caches to ignored paths. Targets that invoke pinned tools
require `bootstrap-tools` to have been run explicitly.

| Target                      | Coverage                                                                                                                                                                                                                                                                   | Network or other prerequisite                                                                                                                                                      |
|-----------------------------|----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `make verify-tools`         | Exact Go/tool versions, golangci-lint schema and formatter order, module/import prefix, 100-column settings, readonly loading, all-test lint scope, and vet-equivalent coverage.                                                                                           | All seven pinned binaries already installed; no installation.                                                                                                                      |
| `make python-toolchain-check` | Exact CPython, pytest, Ruff, and root locked-environment identity without installing or changing packages. | uv 0.13.1 and the provisioned repository environment, or a verified `PYTHON` override containing the root-locked tools. |
| `make python-check`         | Ruff format/lint plus fast gateway, deployment render and release fixtures. | Passing `python-toolchain-check`, kubectl/Kustomize and repository overlays. The fixtures do not access a cluster. |
| `make dockerfile-check` | Exact generated Dockerfile bytes against the validated service configuration and repository-owned fixed template. | Managed Python; no container runtime or mutation. |
| `make image-check` | Builds the generated Dockerfile from committed source identity, then verifies OCI labels, platform, nonroot user, entrypoint, exposed ports, liveness, and graceful shutdown. | Docker Buildx and access to the pinned builder and runtime images unless cached. |
| `make format-check`         | The same ordered formatter pipeline and selected handwritten files as `format`, reported without rewriting them.                                                                                                                                                           | Verified tools; file selection below.                                                                                                                                              |
| `make check-deps`           | Reproduces `update-deps` in a temporary standalone module and compares `go.mod` and `go.sum`.                                                                                                                                                                              | Go proxy/checksum access unless cached.                                                                                                                                            |
| `make format-proto-check`   | Buf formatting for the one owned schema.                                                                                                                                                                                                                                   | Verified tools.                                                                                                                                                                    |
| `make lint-proto`           | Buf lint for the one owned schema.                                                                                                                                                                                                                                         | Verified tools and locked BSR dependencies.                                                                                                                                        |
| `make check-proto-breaking` | Current schema against `testdata/contract-baseline/` with Buf `FILE` rules. The baseline is fixed and never promoted automatically.                                                                                                                                        | Verified tools and readable checked-in baseline/lock data.                                                                                                                         |
| `make check-proto-drift`    | Exact generated path set and bytes against two isolated regenerations, detecting added, modified, missing, deleted, and non-reproducible output.                                                                                                                           | Verified tools and BSR access unless cached.                                                                                                                                       |
| `make check-provider-protos` | The Product and Pricing contract copies under `api/` are byte-identical to `services/product-service` and `services/pricing-service`. | Repository checkout containing both provider services. |
| `make check-gateway-contract` | Generated Swagger routes, schemas, media types, responses and safe examples for `POST /offers` against `testdata/http-contract.json`. | Managed Python and readable generated Swagger; no service process or network. |
| `make lint`                 | golangci-lint over `./...`, including tests and vet-equivalent analysis; generated, vendor, third-party, fixture, and tool paths are excluded by configuration.                                                                                                            | Verified tools; readonly modules.                                                                                                                                                  |
| `make test`                 | Every package under `./...`, including `cmd/server`, generated consumers, configuration, transport, health, logging, service lifecycle, and telemetry.                                                                                                                     | Go 1.27.5; readonly modules.                                                                                                                                                       |
| `make test-race`            | The same complete package/test scope as `test`, with race instrumentation.                                                                                                                                                                                                 | Go 1.27.5, readonly modules, and a C compiler.                                                                                                                                     |
| `make test-integration`     | Production composition plus migration, access, storage, lifecycle and ordered outbox recovery against owned disposable TLS PostgreSQL and Kafka containers. The Kafka case stops and restarts its broker and removes both containers. | Go 1.27.5, Docker, OpenSSL, readonly modules and cached pinned images or registry access. |
| `make build`                | Every package under `./...` and the `server` and `migrate` executables, with build output in a removed temporary directory.                                                                                                                                                       | Go 1.27.5; readonly modules.                                                                                                                                                       |
| `make vulncheck`            | Reachability-aware analysis of every package under `./...`.                                                                                                                                                                                                                | Verified govulncheck; access to `vuln.go.dev` unless cached.                                                                                                                       |
| `make check`                | In order: tool/configuration verification, Go and Protobuf format checks, Go and Protobuf lint, race tests with coverage, real-listener integration coverage, build, dependency reproduction, generation drift/reproducibility, compatibility, and vulnerability analysis. It does not repeat the equivalent non-race suite. | All prerequisites and network access inherited from its checks. It writes only the coverage profiles and tool-managed output. The real-listener tests use disposable loopback listeners. |
| `make test-tooling`         | Pytest-managed Git-free disposable copies containing controlled Go-format, lint, test, dependency, schema, compatibility, and generated-output defects; each intended gate must reject its defect without mutation. Child commands have 20-minute phase deadlines inside a 60-minute suite deadline, 30-second activity heartbeats, and bounded process-group cleanup. | Verified Python and Go tools; temporary storage and the network/cache prerequisites of nested checks. |

The shared `test-tooling` runner handles SIGINT and SIGTERM, unwinds the active child process group, and
returns 130 or 143 when invoked through `scripts/test-tooling.sh`. GNU Make reports an interrupted
`test-tooling` recipe with its own nonzero Make status after the runner exits; it does not preserve
the runner's numeric status. The runner disables pytest temporary-path retention, so its disposable
tooling fixtures are removed after successful, failed, and interrupted sessions.

The module has no consumer group, generated mocks or Go workspace. The image ships the migrator as
`/policy-migrate`, and the release initialization Job runs it before the API rolls, never at
service startup. The optional producer uses committed outbox rows; it does not migrate the schema
or create topics.
Use the [deployment runbook](deployment-runbook.md) for deployment validation and operator commands.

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

Policy is registered as a standalone module and consumer of the published `libs/servicekit`
library. The [Go module topology guide](../../docs/go-module-topology.md) describes the repository
inventory and CI ownership.

## Runtime configuration

Settings are read once from the process environment. An explicitly empty setting is invalid unless
the optional OTLP endpoint is empty while telemetry is disabled. Diagnostics name the setting and
do not repeat its supplied value.

| Setting | Default | Validation |
| --- | --- | --- |
| `SERVICE_NAME` | `policy-service` | Must equal the fixed logical name `policy-service`. |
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
| `REQUEST_TIMEOUT` | `8s` | Positive duration bounding HTTP admission and application work; never extends a shorter caller deadline. |
| `PROBE_TIMEOUT` | `2s` | Positive duration bounding initial gateway connection and readiness checks. |
| `GRPC_MAX_RECV_BYTES` | `1048576` | Integer from 1 through 16777216; server receive and gateway-client send limit. |
| `GRPC_MAX_SEND_BYTES` | `8388608` | Integer from 1 through 67108864; server send and gateway-client receive limit. |
| `DEPLOYMENT_ENVIRONMENT` | `development` when disabled | General identity string; an explicit non-development value is required when telemetry is enabled. |
| `SERVICE_VERSION` | `development` when disabled | General identity string in `development`; otherwise exactly `git-` plus 12 lowercase hexadecimal characters with at least one nonzero suffix character, even when telemetry is disabled. |
| `SERVICE_INSTANCE_ID` | `local-<pid>` when disabled | General identity string; enabled telemetry requires an explicit value without the `local-` prefix. Kubernetes injects Pod `metadata.uid`. |
| `SHUTDOWN_TIMEOUT` | `10s` | Positive duration at least `REQUEST_TIMEOUT + OTEL_EXPORTER_OTLP_TIMEOUT`. |
| `OTEL_ENABLED` | `false` | Boolean. Disabled mode creates no exporter and needs no collector. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | unset | Required when telemetry is enabled. An `http` or `https` OTLP/gRPC URL with host and numeric port; credentials, query, fragment and HTTP path are rejected. |
| `OTEL_EXPORTER_OTLP_TIMEOUT` | `2s` | Positive duration reserved at the end of `SHUTDOWN_TIMEOUT`. |
| `POLICY_DATABASE_URL` | unset | Required unless `DEPLOYMENT_ENVIRONMENT` is `development`. A `postgres`/`postgresql` URL for database `policy` with a password and exactly `sslmode=verify-full` and `sslrootcert`; the pool accepts only login `go_policy_writer`. |
| `DB_MAX_CONNS` | `4` | Integer from 1 through 16; writer pool size. |
| `DB_CONNECT_TIMEOUT` | `3s` | Positive duration bounding each connection attempt. |
| `DB_ACQUIRE_TIMEOUT` | `1s` | Positive duration bounding the wait for a pooled connection, on request paths and the outbox relay alike. |
| `DB_QUERY_TIMEOUT` | `1s` | Positive duration bounding the readiness query, each store operation and each outbox relay statement; with a database URL it must not exceed `PROBE_TIMEOUT`. The relay transaction, which holds its row lock while it publishes, is bounded by `KAFKA_PUBLISH_TIMEOUT` plus three of these. |
| `STARTUP_TIMEOUT` | `10s` | Positive duration bounding startup dependency verification. |
| `PRODUCT_GRPC_TARGET` | unset | `host:port` of the private Product gRPC service. Required unless `DEPLOYMENT_ENVIRONMENT` is `development`; must be supplied together with `PRICING_GRPC_TARGET`. |
| `PRICING_GRPC_TARGET` | unset | `host:port` of the private Pricing gRPC service. Required unless `DEPLOYMENT_ENVIRONMENT` is `development`; must be supplied together with `PRODUCT_GRPC_TARGET`. |
| `BUSINESS_TIME_ZONE` | `UTC` | IANA time zone name defining the business date of a new offer and of a policy command; `Local` is rejected. Zone data comes from the runtime image. |
| `PROVIDER_CALL_TIMEOUT` | `3s` | Positive duration bounding each Product and Pricing call; with provider targets, twice this value must be less than `REQUEST_TIMEOUT`. A shorter caller deadline still applies. |
| `EVENT_PUBLISHER_ENABLED` | `false` | Boolean. When false, every Kafka setting below must be absent. |
| `KAFKA_BROKERS` | unset | Required when event publication is enabled; comma-separated `host:port` bootstrap brokers. |
| `KAFKA_REGISTERED_TOPIC` | `policy-registered` when enabled | Must retain the owned registration topic. |
| `KAFKA_TERMINATED_TOPIC` | `policy-terminated` when enabled | Must retain the owned termination topic. |
| `KAFKA_CA_FILE` | unset | Required when event publication is enabled; readable PEM CA used for TLS 1.2+ and broker hostname verification. |
| `KAFKA_PUBLISH_TIMEOUT` | `3s` when enabled | Positive per-record acknowledgement timeout shorter than the non-telemetry shutdown budget. |

Identity values use 1–128 ASCII letters, digits, dots, underscores or hyphens. The namespace
`insurance-hub`, implementation `go` and logical service name `policy-service` are fixed.
`development` is the only environment exempt from canonical-version validation. Enabled telemetry
requires explicit non-development environment/version/instance values and rejects the `local-`
instance prefix. Kubernetes deployments use the Downward API to inject Pod `metadata.uid`; the
release workflow derives the matching canonical version from the verified full source commit.
See the [service identity guide](../../docs/go-implementation/service-identity.md).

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

`insurance_hub.policy.requests` and `insurance_hub.policy.request.duration` separately record
bounded HTTP and gRPC transport outcomes by the fixed `create_offer`, `issue_policy`, `get_policy`
and `terminate_policy` operations (`unknown` for an unmatched HTTP route) and final status; the
matched HTTP route stays on the span as `http.route`. Request outcomes are `success`,
`invalid_request`, `cancelled`, `deadline_exceeded` and `internal_error`, recorded under the shared
`insurance-hub/service` scope; the `otelhttp` and `otelgrpc` handlers record no library metrics.
`insurance_hub.policy.dependencies` and `insurance_hub.policy.dependency.duration` record
PostgreSQL, Product and Pricing calls by dependency, operation and outcome, and
`insurance_hub.policy.dependency.ready` records `gateway`, `postgresql` and `kafka` readiness.
ServiceKit's dependency observer records these signals from Policy's declared values; any other
value records `unknown`. The writer pool reports `db.client.connection.count`, `.max`,
`.wait_time` and `.timeouts` under `policy-writer` through ServiceKit's pool observer.
`insurance_hub.policy.events` and `insurance_hub.policy.event.duration` record publications by
event type and outcome, and the `Kafka policy event publish` producer span carries only those two
attributes. Request, dependency and event durations use ServiceKit's shared 5 ms – 10 s buckets.
Request paths, queries, payloads, raw errors, headers and instance IDs are not metric labels. The
same provider connects the HTTP server, gRPC client and gRPC server trace. Service identity stays
on the resource.

The service lifecycle owns provider shutdown within the overall shutdown budget.
`Config` embeds the shared `Runtime`, `GRPC`, `HTTPServer`, and `Telemetry` setting groups. The local identity
type embeds `servicekit/identity.Identity` and applies the ServiceKit identity policy with the fixed
service name. Loading uses the shared
environment keys and `LoadGRPC`, then applies local identity, listener and shutdown-budget rules.
The development identity uses the shared constructor.
Embedding does not load environment variables or automatically validate settings. The telemetry
provider embeds the shared provider and uses its promoted methods directly.
All 17 canonical gRPC statuses remain distinct in completion logs and request metrics; unsupported
compression returns and records `UNIMPLEMENTED`. Unknown status values normalize to `UNKNOWN`.

Local tests use an owned loopback OTLP receiver to verify actual trace/metric transport; they do
not prove Alloy pipelines or deployed delivery.

For deployment, private verification and recovery, see the [Policy deployment runbook](deployment-runbook.md).
For monitoring assets, dashboards, alerts and incident investigation, see the
[Policy observability runbook](observability-runbook.md).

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
connection remains `READY` within `PROBE_TIMEOUT`; liveness stays independent of that dependency.
With `POLICY_DATABASE_URL`, startup opens the writer pool and refuses to listen until a bounded
query proves the `go_policy_writer` identity and access to every Policy table. Each readiness
request repeats that query within `DB_QUERY_TIMEOUT`; liveness does not touch the database. The
pool closes after HTTP handlers drain. When the event publisher is enabled, startup also verifies
the TLS broker and readiness rechecks it. `STARTUP_TIMEOUT` bounds the whole startup, and a
failure names its dependency: `open PostgreSQL`, `verify PostgreSQL`, `verify Kafka` or
`gateway connection not ready`. The `go_policy_writer` role also carries a server-side
`statement_timeout` of `2s`, above `DB_QUERY_TIMEOUT` and below `REQUEST_TIMEOUT`, so it only
catches a statement the service did not bound. Broker failure withdraws readiness while committed
outbox intents remain pending for retry.

An interrupt or `SIGTERM` withdraws readiness, stops new business HTTP admission and lets accepted
HTTP handlers finish before stopping and flushing the publisher, closing the gateway connection,
and gracefully or forcibly stopping gRPC and management HTTP. Telemetry shuts down last. HTTP,
publisher, connection, gRPC and management cleanup share the cutoff at
`SHUTDOWN_TIMEOUT - OTEL_EXPORTER_OTLP_TIMEOUT`; telemetry receives the final reserved interval
within the one overall deadline.

## Offer creation

`policy.v1.PolicyService/CreateOffer` is exposed privately as `POST /offers`. It accepts an offer
command with `productCode`, `policyFrom` and `policyTo` as
`YYYY-MM-DD` strings or `[year, month, day]` arrays, `selectedCovers`, and `answers` with `type`
(`choice`, `text` or `numeric`), `questionCode` and `answer`. Choice and text answers are JSON strings;
numeric answers are JSON numbers, sent to Pricing and stored as exact plain-decimal text
(exponent notation is expanded, for example `1e2` as `100`). Unknown or duplicate members are rejected.

```sh
curl --fail-with-body -H 'Content-Type: application/json' -d '{"productCode":"TRI",
  "policyFrom":"2017-04-16","policyTo":"2018-04-15","selectedCovers":["C1","C2"],
  "answers":[{"type":"choice","questionCode":"DESTINATION","answer":"EUR"},
  {"type":"numeric","questionCode":"NUM_OF_ADULTS","answer":1}]}' \
  http://127.0.0.1:8080/offers
```

The use case checks the product with `product.v1.ProductService/GetProduct`, then obtains the quote
from `pricing.v1.PricingService/CalculatePrice`. Both calls finish before the SQL transaction opens.
It then commits the offer, its answers and cover prices in one transaction through the restricted
writer. Success is HTTP 200 with exactly `offerNumber` (a random UUID), `totalPrice` and
`coversPrices`; amounts are JSON numbers written from Pricing's exact decimal text. The offer has
status NEW and a creation date taken once from the clock in `BUSINESS_TIME_ZONE`. Offer creation
publishes no event.

Malformed, duplicate or unknown JSON members, a nonempty query, unsupported media, an unknown route
and a wrong method receive fixed JSON error envelopes. The generated Swagger 2.0 document is
`gen/openapiv2/policy/v1/policy_service.swagger.json`. Its `POST /offers` body is the
documentation-only `CreateOfferHTTPRequest` shape described above, not the RPC message.
`testdata/http-contract.json` is the
independent contract fixture checked by `make check-gateway-contract`. The compatibility baseline
in `testdata/contract-baseline/` records the accepted PolicyService wire contract.

The transports log neither request/response bodies nor underlying failure details. HTTP identity,
forwarding, `Grpc-Timeout` and `Grpc-Metadata-*` headers are stripped; application metadata and
upstream response metadata have empty allowlists. `REQUEST_TIMEOUT` begins at HTTP admission and
the configured HTTP/gRPC limits remain independent. Reflection, CORS, profiling, authentication,
debug endpoints and production exposure are not enabled.

| Outcome | HTTP / gRPC code | Writes |
| --- | --- | --- |
| Malformed command or repeated question code | 400 / 3 | none; no provider call |
| Unknown product | 404 / 5 | none; Pricing is not called |
| Pricing rejects the input | 400 / 3 | none |
| Product or Pricing unavailable, offer storage unreachable before the transaction starts, or offers not configured | 503 / 14 | none |
| Storage failure after the transaction starts | 500 / 13 | none (rolled back) |
| Provider or request deadline exceeded | 504 / 4 | none |
| Caller canceled | 499 / 1 (when a response can still be written) | none |
| Unexpected defect, including an amount that cannot be stored exactly | 500 / 13 | none |

A deployed instance refuses to start without `POLICY_DATABASE_URL` and both provider targets. In
`development` they may be omitted; offers then return 503 and readiness is unaffected. Provider
availability is not part of readiness: an unreachable provider fails only the affected request.

## Policy issuance, lookup and termination

The Agent Portal Gateway owns authentication and supplies the authenticated principal as the agent
login when it issues a policy. Policy does not trust a conflicting login submitted by the caller.
The private Kubernetes business and management Services are ClusterIPs selected only by Policy
Pods, and the network policy allows business HTTP only from the intended gateway Pods.

```mermaid
flowchart TD
    agent["Authenticated agent"] --> gateway["Agent Portal Gateway<br/>authenticated principal"]
    gateway -->|"POST /api/offers/"| quote["POST /offers<br/>create quote"]
    gateway -->|"POST /api/policies/create"| issue["POST /policies<br/>issue saved quote"]
    gateway -->|"GET /api/policies/{policyNumber}"| lookup["GET /policies/{policy_number}<br/>return latest version"]
    gateway -->|"POST /api/policies/terminate"| terminate["POST /policies/terminate<br/>end coverage"]

    quote --> product["Product<br/>validate product"]
    product --> pricing["Pricing<br/>calculate cover prices"]
    pricing --> offer["Store NEW offer<br/>saved total and cover prices<br/>no event"]

    offer --> age{"Offer age on issue date"}
    age -->|"day 0 through day 30"| issue
    age -->|"day 31 or later"| expired["Reject expired offer"]
    issue --> v1["Store policy version 1<br/>authenticated agent and saved price"]
    v1 --> registered["Create policy-registered intent"]

    v1 --> lookup
    terminate --> v2["Append next version<br/>retain earlier history"]
    v2 --> lookup
    v2 --> terminated["Create policy-terminated intent"]
```

`PolicyService/IssuePolicy` issues a stored offer for a policy holder (first name, last name and
tax ID) and an optional agent login. The business date comes once from the injected clock in
`BUSINESS_TIME_ZONE`; an offer can be issued until 30 days after its creation date. One writer
transaction loads the offer, inserts the policy with fresh policy and account UUIDs, version 1
covering the offer period at the saved total and cover prices, and one keyed `policy-registered`
outbox intent. Product and Pricing are not called. Each successful command creates a new policy.

`PolicyService/GetPolicy` reads the complete policy from one snapshot and returns the version with
the highest number: validity dates as `YYYY-MM-DD`, the holder's full name, the exact premium,
product, account and covers formatted as `code - price` with their stored scale.

`PolicyService/TerminatePolicy` ends coverage on the business date, derived once from the injected
clock in `BUSINESS_TIME_ZONE`. One writer transaction loads the complete policy. If the latest
version's coverage contains that date (both endpoints included), it appends the next version
together with one keyed `policy-terminated` outbox intent. Earlier versions, holder, account and
product are kept. The new version's coverage keeps its start and ends on the termination date,
while its details apply from the following day until the original validity end. Each cover is
multiplied by the covered share of the original coverage (covered days divided by total days,
HALF_UP at scale 20) and rounded HALF_UP to cents; the premium is their sum. For example, one
120.00 cover for 2026-01-01–2026-12-31 terminated on 2026-06-30 covers 181 of 365 days and becomes
59.51. Coverage ends on June 30, and the new version's details are effective on July 1. The event
carries the shortened coverage and corrected premium.

Issue and termination commands have no deduplication key. Resubmitting an issue creates another
policy, while resubmitting a termination can append another version when the business date still
falls within the latest coverage. Callers must inspect the result of an uncertain command before
retrying it. A lookup is read-only and always returns the highest stored version.

### Transactional outbox and consumers

Issuance and termination write the aggregate change and its keyed event intent in the same
PostgreSQL transaction. A rejected transaction leaves neither the new aggregate/version nor the
intent. After commit, the publisher selects the oldest eligible pending row; a later row for the
same policy remains ineligible until every earlier row is marked published. The selected row stays
locked through broker acknowledgement and the published-marker commit.

```mermaid
flowchart TD
    command["Issue or terminate command"] --> aggregate["Write policy aggregate or version"]
    aggregate --> intent["Write policy-keyed outbox intent<br/>same PostgreSQL transaction"]
    intent --> transaction{"Transaction result"}
    transaction -->|"rollback"| nochange["No aggregate change<br/>no intent"]
    transaction -->|"commit"| pending["Committed pending intent"]

    pending --> select["Select oldest eligible intent<br/>block later intent for same policy"]
    select --> lock["Lock row for publish transaction"]
    lock --> send["Send uncompressed keyed Kafka record"]
    send -->|"send fails"| retry["Rollback marker transaction<br/>intent remains pending"]
    send -->|"acknowledgement uncertain"| ambiguous["Record may exist<br/>intent remains pending"]
    send -->|"acknowledged"| marker["Set published_at"]
    marker -->|"marker commit fails"| ambiguous
    marker -->|"marker commit succeeds"| published["Intent published"]
    retry --> select
    ambiguous --> select

    published --> registeredTopic["policy-registered"]
    published --> terminatedTopic["policy-terminated"]
    registeredTopic --> dashboard["Dashboard statistics"]
    registeredTopic --> document["Policy document"]
    registeredTopic --> payment["Payment account"]
    registeredTopic --> search["Policy Search projection"]
    terminatedTopic --> searchUpdate["Policy Search<br/>shortened coverage"]
```

A failed send retries the same stored intent; it is not a new business command. An uncertain
acknowledgement or a failed marker commit can publish the same keyed record more than once, so
delivery is at least once and consumers must tolerate duplicates. The policy key keeps a policy's
records on one partition within each topic, while the outbox eligibility rule prevents termination
from being sent before registration. Resubmitting a command is different: it can create a new
aggregate change and a new intent.

The producer sends pending intents only after their aggregate transaction commits. It holds a
per-row database lock through broker acknowledgement, marks `published_at` afterward, and excludes
a policy's later intent while any earlier one is pending. A lost acknowledgement can therefore
repeat the same keyed payload, but cannot make termination overtake registration. Record batches
are sent uncompressed so consumers without native compression libraries can read them. Only persisted
W3C `traceparent` and `tracestate` fields become Kafka headers. A `tracestate` longer than 512
characters is dropped rather than failing the command. Diagnostics and bounded telemetry never
include the policy key or payload.

Use the [deployment runbook](deployment-runbook.md) for deployment and private verification. Use
the [observability runbook](observability-runbook.md) for delayed publication, duplicate-delivery
analysis and consumer recovery.

| Failure | gRPC status | Writes |
| --- | --- | --- |
| Missing offer or policy number or holder, or a value longer than storage | InvalidArgument | none |
| Absent offer or policy | NotFound | none |
| Offer older than 30 days, or termination date outside the latest coverage | FailedPrecondition | none |
| Storage unreachable before the transaction starts, or not configured | Unavailable | none |
| Rejected commit or another unexpected failure | Internal | none |

## Package map and request walkthrough

| Package | Responsibility |
| --- | --- |
| `cmd/server` | Load validated settings, create identity logger, install safe enabled diagnostics, own signals/exit. |
| `internal/service` | Construct the one provider, three listeners, owned gateway connection and servers; own channel readiness, partial-start rollback and the drain order, budgets and cleanup over the shared lifecycle mechanics. |
| `internal/gateway` | Strict HTTP contract, generated client registration, safe status mapping, metadata policy and HTTP telemetry. |
| `internal/grpc` | Generated PolicyService registration, request validation, deadlines, size limits, safe status mapping and final-status observation. |
| `internal/application` | `CreateOffer`, `IssuePolicy`, `GetPolicy` and `TerminatePolicy` use cases, their `ProductCatalog`, `QuoteCalculator`, `OfferStore`, `PolicyRepository` and `PolicyWrites` ports and their failures, and the `EventIntentStore` outbox port that `internal/kafka` drains. |
| `internal/domain` | Offer and policy values; NEW status, keyed answers, exact amounts, 30-day offer validity, latest-version selection, exact termination arithmetic and lifecycle events. |
| `internal/providers` | Product and Pricing gRPC adapters with bounded calls and status translation. |
| `internal/postgres` | Writer pool, readiness, aggregate reads, the transactional offer, issuance and version-append writes, and the keyed outbox record of each lifecycle event. |
| `internal/kafka` | The optional TLS outbox publisher: drains committed event intents through `EventIntentStore` and sends each to its policy event topic. |
| `cmd/migrate`, `internal/administration` | Initialization-Job schema migration and status against one protected target. |
| `internal/config` | Compose shared setting groups, load the environment and apply Policy identity and cross-setting policy. |
| `internal/logger`, `internal/telemetry` | Completion-log and lifecycle signal contracts, Policy's declared dependency values; shared provider construction with local policy and ServiceKit metric views. |
| `servicekit/config`, `servicekit/identity`, `servicekit/logger`, `servicekit/health`, `servicekit/lifecycle`, `servicekit/telemetry` | Published shared settings, identity fields and validation policy, parsing, safe logs, probes, drain and stop mechanics, SDK resource ownership, and the pool and dependency observers. |
| `api/policy/v1`, `gen/policy/v1`, `gen/openapiv2/policy/v1` | Editable protobuf/HTTP contract and generated Go, gateway and Swagger output; compatibility baseline remains separate. |
| `api/product/v1`, `api/pricing/v1`, `gen/product/v1`, `gen/pricing/v1` | Exact provider contract copies and the generated Policy-local clients. |

In this component diagram, solid arrows show source dependencies: the importing package points at
the package it imports. Dashed arrows show runtime calls through ports; they do not assert an
import. The [service architecture guide](../../docs/go-implementation/service-architecture.md)
describes the shared structure and this notation. Construction is described below the diagram.

```mermaid
flowchart TD
    entry["cmd/server"] --> composition["internal/service"]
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
    composition --> providers["internal/providers"]
    composition --> postgres["internal/postgres"]
    composition --> kafka["internal/kafka"]
    composition --> administration["internal/administration"]
    composition --> generated
    migrate["cmd/migrate"] --> composition
    kafka --> application
    application --> domain["internal/domain"]
    grpc --> application
    grpc --> domain
    providers --> application
    providers --> domain
    providers --> clients["gen/product/v1, gen/pricing/v1"]
    postgres --> domain
    postgres --> application
    grpc --> telemetry
    grpc --> generated["gen/policy/v1"]
    gateway --> generated
    gateway --> telemetry
    application -.->|"catalog and quote ports"| providers
    application -.->|"store ports"| postgres
    kafka -.->|"runtime: EventIntentStore"| postgres
    telemetry --> config
    telemetry --> logger["internal/logger"]
    telemetry --> sharedTelemetry
    logger --> sharedLogger
    config --> sharedConfig["servicekit/config"]
    config --> sharedIdentity["servicekit/identity"]
```

At startup, composition binds all listeners, starts gRPC, derives the same-process client target
from the bound address and waits for that channel to become ready. An HTTP offer obtains a bounded
HTTP server span, uses the generated client across the instrumented connection, obtains client and
server spans and passes protobuf validation. HTTP and gRPC record separate bounded completion
signals. `PolicyService/CreateOffer` maps the validated request to a domain `OfferRequest` and
calls `CreateOffer.Execute` with the shorter deadline. The use case calls the Product and
Pricing adapters in turn over their process-owned connections. Each call is bounded by
`PROVIDER_CALL_TIMEOUT` and the request deadline and carries the trace context. The use case then
commits the offer through the store. The providers and the store satisfy the application ports
implicitly; the application imports neither. Shutdown withdraws readiness and drains
accepted HTTP work before connection and gRPC teardown, closes provider connections and the
database pool, then closes management and telemetry within
the shared deadline.
