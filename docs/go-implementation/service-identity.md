<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Service identity](#service-identity)
  - [Common contract](#common-contract)
  - [Ownership](#ownership)
  - [Startup and telemetry](#startup-and-telemetry)
  - [Release version](#release-version)
  - [Scaffold](#scaffold)
  - [Focused verification](#focused-verification)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Service identity

This guide describes the runtime identity every Insurance Hub Go service and the
[Go service scaffold](../../templates/go-service) carry: which service, build and instance emitted
a log line, trace or metric. It owns the shared identity contract, who implements each part, and
how a release sets the version. Each service's README owns its configuration table.

Identity metadata identifies the source of a signal. It is not authentication, and it grants no
access to business data.

## Common contract

| Concern | Rule for every service |
| --- | --- |
| Service name | The configuration loader requires the service's fixed logical name, `<domain>-service`. Deployment workload names are separate. A scaffold copy replaces the scaffold's name with its own. |
| Namespace and implementation | Fixed: `insurance-hub` and `go`. |
| Identity strings | Service name, environment, version and instance each contain 1–128 ASCII letters, digits, dots, underscores or hyphens. Empty or invalid values fail with a fixed reason that does not echo the input. |
| Local defaults | Environment and version `development`, instance `local-<PID>`, telemetry disabled. |
| Non-development version | Exactly `git-` plus 12 lowercase hexadecimal characters, at least one of them nonzero. Checked even when telemetry is disabled. |
| Enabled telemetry | Explicit environment, version and instance. Environment and version `development` and an instance with the `local-` prefix are rejected. The telemetry adapter checks again before it builds the enabled provider. |
| Tests | No special mode. Environment `test` follows the non-development version rule, and an ordinary supplied instance such as `test-instance` is enough. |
| Kubernetes instance | The Pod `metadata.uid`, injected through the Downward API. No UUID parser, Kubernetes API lookup or extra RBAC. |

`development` is the only environment exempt from the version rule. Other environment names follow
the general string rule, without a registry of modes. With telemetry disabled, a non-development
process may use a synthetic instance; Kubernetes supplies the real Pod UID.

The version check rejects `sha-*`, a wrong prefix, length or case, non-hexadecimal characters,
padding and `git-000000000000`. It accepts individual zeros, such as `git-000000000001`. Rejected
values are never normalized or repaired.

## Ownership

| Owner | Responsibility |
| --- | --- |
| [Servicekit identity package](../../libs/servicekit/identity) | The six-field `Identity`, `DevelopmentIdentity(serviceName, pid)` and `Validate(identity, serviceName, telemetryEnabled)`, which applies the whole contract above and returns only a setting name and a fixed reason |
| Each service's `internal/config` | Loads the settings over the development defaults, requires its fixed `DefaultServiceName`, and calls `Validate` through a small `Identity.Validate(enabled)` method |
| Each service's `internal/telemetry` adapter | When export is enabled, requires the configured name to equal the service name and calls `Identity.Validate(true)` before building the provider |
| [Servicekit telemetry package](../../libs/servicekit/telemetry/telemetry.go) | Resource mapping, exporter and provider mechanics, and lifecycle. Its exporter and non-empty checks are infrastructure checks, not the identity policy |
| Release tooling | Derives the version from the image source revision and propagates it (see [release version](#release-version)) |
| Deployment configuration | Injects environment, version and Pod UID; keeps the workload labels and the pinned image |

All eight services and the scaffold follow this split. Servicekit also still exports
`ValidateDeployment`, an older policy that accepted `sha-*` and `test-*` versions. It is
deprecated, no service calls it, and it remains only for API compatibility.

## Startup and telemetry

```mermaid
flowchart LR
    INPUT[Environment and defaults] --> LOAD[Service config loader]
    LOAD --> CHECK[Identity.Validate]
    CHECK --> SETTINGS[Shared identity and telemetry settings]
    SETTINGS --> ADAPTER[Service telemetry adapter]
    ADAPTER --> RECHECK[Validate again when export is enabled]
    RECHECK --> KIT[Servicekit providers]
```

Validation runs on the normal startup path even with export disabled. Building enabled telemetry
repeats it, so constructing settings directly cannot bypass the policy. Settings stay immutable
after validation, and disabled telemetry keeps its no-op providers.

The Servicekit telemetry package maps the identity to OpenTelemetry resource attributes:

| Identity field | Resource attribute |
| --- | --- |
| `ServiceNamespace` | `service.namespace` |
| `ServiceName` | `service.name` |
| `ServiceVersion` | `service.version` |
| `ServiceInstance` | `service.instance.id` |
| `Environment` | `deployment.environment.name` |
| `Implementation` | `insurance_hub.service.implementation` |

Logs carry the same six values as `service_namespace`, `service_name`, `service_version`,
`service_instance_id`, `deployment_environment_name` and `service_implementation`.

## Release version

The runtime version identifies the running image on every release path. It is `git-` plus the
first 12 characters of the image source revision: the full commit recorded in the image's OCI
`org.opencontainers.image.revision` label. The image's OCI `version` label, the Deployment and Pod
`app.kubernetes.io/version`, `SERVICE_VERSION`, the logs and the emitted `service.version` all
carry that value.

Two revisions are recorded separately:

| Revision | Where it is recorded | Changes on |
| --- | --- | --- |
| Image source revision | The OCI revision label, and `insurance-hub.io/image-source-revision` in the QA release bundle | An image release |
| Configuration revision | The bundle GitRepository's `ref.commit` and `insurance-hub.io/source-revision`, reported by Flux as the API owner's `lastAppliedRevision` | An image release or a manifest-only promotion |

After a manifest-only promotion, the configuration revision moves on and the runtime version stays
the image source's `git-<12>`. Release preparation verifies the image source commit against the
image's OCI revision and rejects a placeholder or zero version. The registry digest is kept beside
both revisions. A well-formed version string does not prove provenance; the
[release identity rules](../../ai/framework/rules/release-identity-rules.md) and each service's
release tooling do. The [Kubernetes deployment guide](kubernetes-deployment.md#release-identity)
describes where the bundle and workload record each value.

Kubernetes supplies the instance through ordinary configuration:

```yaml
- name: SERVICE_INSTANCE_ID
  valueFrom:
    fieldRef:
      apiVersion: v1
      fieldPath: metadata.uid
```

Every service's base Deployment uses this wiring. The application accepts the value as an ordinary
string, because UUID syntax would not prove that it belongs to the current Pod. Each service's
render check asserts the wiring. Its `go-svc-deploy-verify` requires every running Pod's
`service started` log record to carry that Pod's UID as `service_instance_id`, together with the
deployed `SERVICE_VERSION` and the target environment. `local-<PID>` is a local diagnostic
identity, not a globally unique one.

## Scaffold

The [Go service scaffold](../../templates/go-service) implements the same defaults, validator,
telemetry recheck and tests, with the logical name `go-service`. Its
[copy procedure](../../templates/go-service/COPYING.md) renames the service, and `check-copy`
requires the copied `DefaultServiceName` and rejects any remaining scaffold identity. The scaffold
owns no workload manifest. A service created from it adds its own deployment inputs in its first
implementation: the Pod UID as `SERVICE_INSTANCE_ID` and the release version as `SERVICE_VERSION`.

## Focused verification

Each module's configuration and telemetry tests cover these expectations, at least as
representative cases:

- The default local identity works with export disabled, and a foreign service name fails.
- A canonical non-development version with a supplied instance works, including in environment
  `test`.
- `sha-*`, malformed and all-zero versions fail outside development, including with export
  disabled.
- Enabled export rejects development and local identity and invalid strings, without echoing the
  rejected values.
- A supplied instance that is not a UUID is accepted.

Use representative failures rather than exhaustive matrices. Servicekit's own tests cover the
resource mapping; there is no shared test framework. The scaffold's copy proof runs the same
tests in the copied module. After a release or promotion, `go-svc-deploy-verify` proves the live
identity agreement for each running Pod.
