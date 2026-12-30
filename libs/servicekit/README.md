<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Servicekit](#servicekit)
  - [Package boundary](#package-boundary)
  - [Public API](#public-api)
  - [Owning commands](#owning-commands)
  - [Release](#release)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Servicekit

`github.com/igor-baiborodine/insurance-hub/libs/servicekit` is the independently versioned runtime
library for Insurance Hub Go services. It provides configuration parsing, neutral identity, health
probes, structured logging, transport lifecycle mechanics and OpenTelemetry mechanics. Insurance Hub
repository maintainers own it. The service scaffold and the Product, Policy Search, Dashboard,
Document, Chat, Pricing, Policy and Payment services are its active consumers and pin published
releases.

Each consumer composes the runtime objects it needs and keeps policy, lifecycle ordering and
cleanup ownership. No package reads the environment or initializes process state on import.

## Package boundary

| Package | Responsibility | Remains with the consumer |
| --- | --- | --- |
| `config` | Explicit parsing and safe validation of neutral setting groups | Environment loading, service-specific settings and startup validation |
| `identity` | Neutral identity values and canonical deployment validation | Identity loading, the fixed service name and instance generation |
| `logger` | JSON handlers, recursive attribute redaction and trace correlation | Message wording, severity and business classification |
| `telemetry` | Explicit provider construction, runtime instruments, the database pool and dependency observers, shared scopes, outcomes and histogram views, and bounded cleanup | Propagation choices, declared dependency and operation sets, global installation and other business instruments |
| `health` | Readiness state and bounded injected dependency checks | Dependencies, readiness transitions and resource lifetime |
| `lifecycle` | HTTP drain tracking, bounded HTTP and gRPC stops, gateway connection readiness and listener helpers | Shutdown order, budgets, readiness transitions and service-specific cleanup |

The library contains no business models, DTOs, repositories, database schemas, server executable
or generated contracts. `check-boundaries` rejects imports of other repository modules and
additional public package roots.

## Public API

- **`config`:** `Runtime`, `DefaultRuntime`, `DefaultGRPC`, `DefaultHTTPServer` and
  `DefaultTelemetry` return fresh value-only defaults. The defaults are business HTTP
  `127.0.0.1:8080`, health `127.0.0.1:8081` and gRPC `127.0.0.1:9090`. A service's own loader
  supplies a `config.Lookup` such as `os.LookupEnv`, parses settings with helpers like
  `LoadAddress`, `LoadPositiveDuration` and `OptionalEndpoint`, and then calls `ValidateRuntime`,
  `ValidateTelemetry` and its own validation. `ValueOrDefault` falls back only when a value is
  absent; an explicitly empty value fails. Parse errors carry only schema names and fixed reasons.
  `ErrorDetails` extracts them without rendering wrapped error text.
- **`identity`:** `Identity` is a plain value with namespace, service, version, instance,
  environment and implementation. `Validate(value, serviceName, telemetryEnabled)` is the canonical
  deployment policy. It requires the caller's fixed service name, the `insurance-hub` namespace and
  `go` implementation, and values of 1–128 ASCII letters, digits, dots, underscores or hyphens.
  Outside `development`, the version must be `git-` followed by 12 lowercase hexadecimal
  characters, not all zeros. Enabled telemetry requires an explicit non-development environment,
  version and instance. Failures are `*ValidationError` values with only a fixed setting and
  reason, which `config.ErrorDetails` extracts. `ValidateDeployment` is deprecated in favor of
  `Validate` and keeps its behavior during v1.
- **`health`:** `NewState(timeout, check)` starts not ready. The composition root calls
  `SetReady(true)` after startup and `SetReady(false)` before drain. `NewHandler` serves `GET /livez`
  (always 200) and `GET /readyz`. The readiness probe returns 503 before startup, on dependency
  failure or cancellation, or after readiness is withdrawn during the probe. Probe bodies are
  fixed and never include dependency errors. `NewManagementServer` returns an unstarted
  `*http.Server` with header and idle timeouts. The caller owns its listener, exposure and shutdown.
- **`lifecycle`:** `NewHandlerTracker(next, unavailable)` counts in-flight requests. After
  `BeginDrain`, new requests go to the unavailable handler, and `Wait(ctx)` reports whether the
  in-flight requests finished before the deadline. `ShutdownHTTP` shuts a server down within a
  context and force-closes it on failure. `StopGRPC` calls `GracefulStop` until the graceful
  context is done, then `Stop`, and reports when neither finishes within the overall context.
  `WaitForConnection` waits for a gateway connection to become ready, and `InternalDialTarget`
  maps an unspecified listener address to loopback. `UnexpectedServeError` and `CloseListener`
  complete the set. `ShutdownHTTP`, `StopGRPC` and `CloseListener` ignore a nil interface value,
  so a partial startup can share the shutdown path when the composition root holds its servers and
  listeners in interface-typed fields. An interface holding a nil pointer, such as a nil
  `*http.Server`, is not nil, so a root that stores concrete pointers keeps its own nil checks. The
  composition root calls these helpers in its own shutdown sequence and closes its own pools,
  workers and clients.
- **`logger`:** `New` and `NewIdentity` create JSON loggers with UTC timestamps, trace and span
  correlation, and recursive redaction of sensitive attributes. Messages are not rewritten.
  `LogRequired` writes a caller-owned contract record that bypasses the diagnostic level.
- **`telemetry`:** `New` builds providers from validated `config.Telemetry` and explicit `Options`.
  `RuntimeScope` is required, and propagators, views and the sampler are caller choices. Disabled
  telemetry creates no exporter or connection. Enabled telemetry uses OTLP/gRPC with bounded queues,
  batching, retry and export timeouts. `ForceFlush` and idempotent `Shutdown` honor the shorter of
  the caller context and the exporter timeout. `InstallDiagnostics` is the only process-global
  action. It returns a cleanup that callers must run in LIFO order after providers shut down. The
  library never installs a global tracer provider, meter provider or propagator.
- **`telemetry` signals:** `ServiceScope` and `RuntimeScope` name the shared instrumentation
  scopes. `NewPoolObserver(meterProvider, poolName, stats)` reports
  `db.client.connection.{count,max,timeouts,wait_time}` for one named pool from a `PoolStats`
  source such as `*pgxpool.Stat`. A nil result skips that collection; the source must return a
  nil `*pgxpool.Stat` as an untyped nil, since a nil pointer in the interface is not nil.
  `RecordAcquire` counts a timeout only when the acquisition deadline expired while the caller
  was still waiting, and `Close` unregisters the gauges.
  `NewDependencyObserver` takes `DependencySettings`: a metric `Prefix` and the declared `Calls`
  and `Readiness` sets. `Start` opens the client span `<dependency> <operation>` and returns a
  `finish(ctx, outcome)` that records `<prefix>.dependencies`, `<prefix>.dependency.duration`
  and a `dependency completed` log line. `Record` sets `<prefix>.dependency.ready`. Values
  outside the declared sets, and outcomes other than the `Outcome*` constants, are recorded as
  `unknown`. Every outcome except success and invalid request marks the span as an error.
  `ErrorOutcome` classifies an error, `LatencyView` gives a duration histogram the shared 5 ms –
  10 s buckets, and `PoolWaitTimeView` gives the pool wait time its 1 ms – 10 s buckets.

The OpenTelemetry packages are pinned at v1.46.0. The library has no B3 or transport
instrumentation dependency. Package documentation covers parsing rules, defaults and limits in
detail.

## Owning commands

Run commands from the repository root after `make python-toolchain-setup`:

```sh
make -C libs/servicekit bootstrap-go-tools
make -C libs/servicekit check-go-pr FORMAT_SCOPE=all
make -C libs/servicekit coverage
```

Prerequisites are Go 1.27.5, managed CPython 3.14.8, GCC for race tests, and access to public Go,
tool and vulnerability services unless they are cached. `bootstrap-go-tools` installs
golangci-lint v2.14.0 and govulncheck v1.8.0 under `.tools/bin`; checks never install tools.
`check-go-pr` covers tool pins, formatting, lint, race tests, build, dependency consistency,
vulnerabilities and the package boundary. `format` and `update-deps` are the explicit mutating
targets. Shared PR CI also validates every active consumer against a Servicekit change, and uploads
coverage to Codecov under the `servicekit` flag.

## Release

Servicekit releases through the shared
[Go library release workflow](../../docs/go-module-topology.md#shared-library-validation-and-release)
with tags `libs/servicekit/vX.Y.Z`. A release validates the library and every active consumer at
the exact source, creates the tag, and verifies public resolution through `proxy.golang.org` and
`sum.golang.org` before creating the GitHub Release. A tag alone does not establish a successful
release. Before upgrading a consumer, check the hosted run, the tag's source SHA and public module
resolution.

Library versions are independent of service images. During v1, minor and patch releases preserve
backward compatibility. A breaking change requires a separately reviewed major release with
migration notes covering affected APIs, settings and consumers, and a working rollback target.
Consumers pin exact versions with normal Go checksums and no local replacement, and upgrade
through their own PRs. Rollback restores the previous pin in that consumer's PR and reruns its full
gate. The release workflow never moves a tag.
