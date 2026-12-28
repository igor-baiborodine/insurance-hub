<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Kubernetes deployment](#kubernetes-deployment)
  - [Layout](#layout)
  - [Local-dev direct deployment](#local-dev-direct-deployment)
  - [QA ownership](#qa-ownership)
  - [Release bundle anatomy](#release-bundle-anatomy)
  - [Promotion paths](#promotion-paths)
    - [Image release](#image-release)
    - [Manifest-only promotion](#manifest-only-promotion)
  - [Release identity](#release-identity)
  - [Workload conventions](#workload-conventions)
  - [Service-owned prerequisites](#service-owned-prerequisites)
  - [Rules that protect live workloads](#rules-that-protect-live-workloads)
  - [Testing](#testing)
  - [Service references](#service-references)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Kubernetes deployment

This guide describes how the eight Insurance Hub Go services are laid out and deployed in
Kubernetes:
- the manifest layout and the service catalog;
- direct local-dev deployment;
- QA ownership through per-service release bundles;
- the two QA promotion paths;
- how the release identity reaches the workload;
- the workload conventions and the Secrets each service needs before its first deployment.

It owns the shared model. Each service's deployment runbook owns its exact commands, coordinates
and recovery; the [service references](#service-references) link to them. The
[cluster setup guide](../../k8s/cluster-apps-how-tos.md) and the
[base cluster guide](../../k8s/base-cluster-how-tos.md) own the cluster procedures.

## Layout

| Location | Holds |
| --- | --- |
| `k8s/apps/svc/<service>/base/` | The environment-neutral Deployment, Service, management Service and NetworkPolicy, and every ConfigMap setting whose value is the same in all environments |
| `k8s/overlays/local-dev/svc/<service>/` | The local-dev overlay: namespace `local-dev-all`, prefix `local-dev-`, the environment-specific ConfigMap literals, and patches |
| `k8s/overlays/qa/svc/<service>/` | The QA overlay: namespace `qa-svc`, prefix `qa-`, the environment-specific ConfigMap literals with `${<SERVICE>_SERVICE_VERSION}`, and patches |
| `k8s/flux/qa/releases/<service>/release.yaml` | The service's QA release bundle |
| [`scripts/go/service/catalog.json`](../../scripts/go/service/catalog.json) | Each service's module, local and registry image, overlays, capabilities, release targets and per-environment deployment target |

A catalog deployment target names its `mode` (`direct` for local-dev, `flux` for QA), Kubernetes
`context`, service `namespace`, `dataNamespace` and `overlay`. A `flux` target also names its
bundle, Flux source prefix, API owner, timeout and the bundle variable that carries the runtime
version. Document, Payment, Policy, Pricing and Product add an `initialization` block. A `resourceAdministration` block holds
the dependency coordinates for resource administration. The shared `make go-svc-*` targets
dispatch to a service through the catalog: `make go-svc-deploy SVC_NAME=<service>`.

The overlays hold the values that differ between environments: the identity literals
`DEPLOYMENT_ENVIRONMENT` and `SERVICE_VERSION`, dependency endpoints, QA-only CA files, and other
per-environment settings such as `OTEL_ENABLED` and Payment's `STATEMENT_IMPORT_INTERVAL`. Secret
names carry the environment prefix, so every Secret reference, with its volume and mount, is added
by an overlay patch; a base contains none.

Each service has its own ConfigMap, generated with a content hash in its name, so a changed value
creates a new ConfigMap and rolls the Pod.

## Local-dev direct deployment

Local-dev runs on the Kind cluster `local-dev-insurance-hub`, context
`kind-local-dev-insurance-hub`, with services and data in `local-dev-all`. The direct targets own
the workload:

| Target | Effect |
| --- | --- |
| `go-svc-image-build`, `go-svc-image-check` | Build and check the image `insurance-hub-<service>-api:1.0.0-local.<12-hex source>` |
| `go-svc-deploy-preflight` | Check the exact target, ownership, image and prerequisites, without changes |
| `go-svc-image-load` | Load the image into Kind |
| `go-svc-deploy` | Apply the rendered overlay and wait for the rollout |
| `go-svc-deploy-status`, `go-svc-deploy-verify` | Read the live workload and verify it |
| `go-svc-stop` | Scale the service's Deployment to zero |

The local-dev overlay commits the placeholders `1.0.0-local.000000000000` and
`git-000000000000`. The direct deployment replaces them with the image's source-derived tag and
`git-<12-hex>` version, and rejects a placeholder image. The operator selects the target with
`DEPLOY_ENV`, `DEPLOY_CONTEXT`, `DEPLOY_SVC_NS`, `DEPLOY_DATA_NS` and `DEPLOY_IMAGE_REF`, and the
tooling rejects any value that differs from the catalog.

## QA ownership

QA runs on the `qa-insurance-hub` cluster, with services in `qa-svc` and data in `qa-data`. Flux
owns every QA workload:

```mermaid
flowchart TB
    root["flux-system Kustomization<br/>./k8s/flux/qa from main"]
    qasvc["qa-svc Kustomization<br/>./k8s/overlays/qa/svc from main"]
    shared["Gateway, Auth, JSReport, web application"]
    bundle["Release bundle per Go service<br/>k8s/flux/qa/releases/{service}"]
    source["GitRepository pinned to the configuration revision"]
    init["Initialization owner<br/>(Document, Payment, Policy, Pricing and Product)"]
    api["qa-{service}-api Kustomization<br/>./k8s/overlays/qa/svc/{service}"]
    workload["Go service workload in qa-svc"]

    root --> qasvc --> shared
    root --> bundle
    bundle --> source
    bundle --> init
    bundle --> api
    init -. dependsOn .- api
    source --> api --> workload
```

- **`flux-system`** applies `./k8s/flux/qa` from `main`. That path includes each of the eight
  bundles once.
- **`qa-svc`** applies `./k8s/overlays/qa/svc` from `main`. It owns only the shared workloads: the
  agent portal gateway, Auth, JSReport and the web application. It owns no Go service workload.
- **Each Go service** is owned by the API owner in its bundle. The API owner reads the QA overlay
  from the bundle's pinned commit, not from `main`.

Merging a manifest change to `main` therefore changes no Go service workload in QA. Only a change
to a bundle does, and `flux-system` applies it.

## Release bundle anatomy

A bundle holds these Flux objects in `flux-system`:

| Object | Name | Holds |
| --- | --- | --- |
| GitRepository | `qa-<service>-release-<16-hex identity>` | `spec.ref.commit`: the configuration revision |
| API owner (Kustomization) | `qa-<service>-api` | `path: ./k8s/overlays/qa/svc/<service>`, `prune: true`, `wait: true`, the pinned image, and `postBuild.substitute.<SERVICE>_SERVICE_VERSION` |
| Initialization owner (Document, Payment, Policy, Pricing, Product) | `qa-<service>-init-<identity>-a<attempt>` | The overlay's `administration` Job, which runs the migrator and, for Pricing and Product, then the seeder. The API owner `dependsOn` it |

Every object carries the annotations `insurance-hub.io/release-identity`,
`insurance-hub.io/source-revision`, `insurance-hub.io/image-source-revision` and
`insurance-hub.io/image-digest`. The release identity is a hash of the service, target,
configuration revision and digest. For a service with initialization, it also covers the
initialization assets and settings.

Each release replaces the whole bundle: the new GitRepository, its initialization owner and the API
owner that waits for it. Flux then prunes the previous release's owners, and with them their Jobs.
Release preparation refuses a bundle that holds any other document. Inspect a failed attempt's Job
and logs before preparing the next attempt, which replaces it.
An initialization attempt has `backoffLimit: 0`; a failed attempt is inspected and followed by an
explicit next attempt, never retried automatically.

The catalog `administration` block budgets the Job: `maxMigrationSeconds`, the optional
`seedSeconds` and `minimumJobReserveSeconds` together fit within `jobDeadlineSeconds`. A service
without reference data declares no `seedSeconds`, and its Job runs only the `migrate` container.
Release preparation renders each initialization overlay before it writes a bundle, and the
local-dev direct deployment checks the same render. Both reject the render unless it holds one Job
with that budget, no `unconfigured` image or argument, and at most one NetworkPolicy. The policy
must select the Job's Pods by their `app.kubernetes.io/name` label and admit no ingress; its egress
allows only DNS and the service's PostgreSQL cluster. Each release applies the policy with its
Job's `-<identity>-a<attempt>` suffix, so every attempt owns its own copy. The `administration` kustomizations add their common labels with
`includeSelectors: false` and `includeTemplates: true`, so the policy's egress peer selectors keep
only their own labels.

## Promotion paths

Both paths write the bundle through the same command, `make go-svc-release-prepare`, and reach QA
when the bundle change merges to `main`.

### Image release

A `main` push that changes a service's build inputs (`Dockerfile`, `.dockerignore`, `go.mod`,
`go.sum`, `cmd/`, `gen/`, `internal/`, excluding tests) starts the
[Go Service Release](../../.github/workflows/go-release-svc.yml) for that one service. The
workflow:
- calculates the next semantic version;
- builds the image once and pushes `<semantic version>` and `sha-<short>` tags;
- creates the `<service>-service/v<version>` git tag and resolves the registry digest;
- prepares the bundle at that commit and commits it to `main` itself;
- creates the GitHub Release.

The image source revision and the configuration revision are the same commit.

### Manifest-only promotion

Use it when a reviewed change merged to `main` touches only a service's manifests, initialization
configuration or release assets, and the published image is still the intended executable. It
advances the configuration revision and keeps the image. No image is built and no version is
published.

- **Inputs:**
  - from the current bundle: the API owner's `images[0].newTag`, `images[0].digest` and
    `insurance-hub.io/image-source-revision`;
  - from a clean checkout: the `main` commit that holds the desired manifests.
- **Stop conditions:** stop, and use an image release instead, when any of these holds:
  - the checkout is not clean or not at that commit;
  - the registry no longer resolves the published version to the pinned digest;
  - the image's OCI revision differs from the recorded image source revision;
  - the bundle's objects disagree on the digest;
  - any of the service's build inputs changed between the image source revision and the new
    commit.
- **Command:** `make go-svc-release-prepare` with `RELEASE_SOURCE_COMMIT` set to the new commit,
  and `RELEASE_IMAGE_SOURCE_COMMIT`, `RELEASE_VERSION` and `RELEASE_IMAGE_DIGEST` set to the
  current image. It checks the image's OCI revision again before writing.
- **Outcome:** a reviewed pull request that changes only the bundle. After it merges:
  - the GitRepository's `ref.commit` and every `insurance-hub.io/source-revision` move to the new
    commit;
  - the image, digest, tag and runtime version stay unchanged;
  - the API owner reports the new commit as its `lastAppliedRevision`.

  For a service with initialization, a new initialization attempt runs against the existing data
  and changes nothing.

## Release identity

| Value | Where it lives |
| --- | --- |
| Image source revision (full commit) | The image's OCI `org.opencontainers.image.revision`; the bundle's `insurance-hub.io/image-source-revision` |
| Runtime version `git-<first 12 hex of the image source>` | The image's OCI `version` label; `<SERVICE>_SERVICE_VERSION` in the bundle; the ConfigMap's `SERVICE_VERSION`; the Deployment and Pod `app.kubernetes.io/version`; the emitted `service.version` |
| Semantic version tag | The image tag; the API owner's `images[0].newTag` |
| Registry digest | The API owner's `images[0].digest`; `insurance-hub.io/image-digest`; the running Pod's `imageID` |
| Configuration revision | The GitRepository `ref.commit`; `insurance-hub.io/source-revision`; the API owner's `lastAppliedRevision` |

The QA overlay commits `${<SERVICE>_SERVICE_VERSION}` as the version, and the bundle substitutes
it. A kustomize replacement copies `SERVICE_VERSION` into the Deployment and Pod
`app.kubernetes.io/version` labels. The bundle pins the image as `<registry image>:<tag>@<digest>`,
so the digest, not the tag, selects what runs. Release preparation and `go-svc-deploy-check` reject
an overlay placeholder that the bundle does not substitute, a zero version, and a tag-only or
digest-only pin.

The application side of the identity follows the
[service identity guide](service-identity.md#release-version). There, the Pod UID becomes
`service.instance.id`, and `go-svc-deploy-verify` compares each running Pod's startup identity with
the Pod.

## Workload conventions

- **Namespaces:**
  - local-dev runs services and data in `local-dev-all`;
  - QA runs services in `qa-svc`, data in `qa-data` and monitoring in `qa-monitoring`;
  - each MinIO tenant has its own namespace, `<environment>-minio-<service>`.
- **Names and labels:** workload objects are `<environment>-<service>-api` with
  `app.kubernetes.io/name: <service>-api`, `app.kubernetes.io/component: api` and an `environment`
  label.
- **One replica:** every service runs one replica.
- **Rollout:** `Recreate` where two Pods must never run together, and `RollingUpdate` with surge 1
  and no unavailability where overlap is safe:

  | Strategy | Services | Reason |
  | --- | --- | --- |
  | `Recreate` | Dashboard, Document, Payment, Policy Search | Kafka consumer groups and Payment's statement importer allow one active member |
  | `Recreate` | Chat | One replica with in-memory sessions |
  | `RollingUpdate` | Policy | The outbox publisher locks its intents, so two Pods never publish twice |
  | `RollingUpdate` | Pricing, Product | Stateless readers |
- **Ports and probes:**
  - HTTP on 8080 and management on 8081, each with its own Service;
  - the startup and liveness probes call `/livez`, and the readiness probe `/readyz`, on the
    management port;
  - gRPC listens on 9090. Pricing and Product expose it because Policy calls them; the others bind
    it to the Pod's loopback.
- **Security:** the Pod runs as non-root with a read-only root filesystem.
- **NetworkPolicy:** each service has one NetworkPolicy for ingress and egress.
  - Ingress admits only the service's callers, on their port. Gateway Pods labeled
    `insurance-hub.io/<service>-business-client: "true"` reach HTTP on Dashboard, Document,
    Payment, Policy, Policy Search and Product. The web application reaches Chat. Policy reaches
    Pricing and Product on gRPC.
  - Egress allows DNS, the OTLP collector in QA, and each dependency's exact port and Pods. The
    [dependency access guide](dependency-access.md#network-egress) lists them per service.

## Service-owned prerequisites

Each service's dependency Secrets and CA copies live in its service namespace. The service's
[resource administration](dependency-resource-administration.md) creates them: `resource-ensure`
with its exact confirmation. Flux and the release bundles never create, change or prune them,
because no overlay or bundle contains them. They exist before the service's first deployment in
each environment; a missing Secret blocks the rollout.

| Service | Workload Secrets (`<environment>-` prefix omitted) | Resource administration targets |
| --- | --- | --- |
| Chat | none | none |
| Dashboard | `dashboard-elasticsearch-reader-creds`, `dashboard-elasticsearch-writer-creds`, `dashboard-elasticsearch-ca` (QA), `dashboard-kafka-ca` | `resource-inspect`, `-ensure`, `-verify`, `-rotate`, `-test-fast` |
| Document | `document-postgres-reader-creds`, `document-postgres-writer-creds`, `document-minio-reader-creds`, `document-minio-writer-creds`, `document-kafka-ca`; the initialization Job also mounts `document-postgres-admin-target` and `document-postgres-migrator-creds` | `resource-inspect`, `-ensure`, `-verify`, `-test-fast`, `-test-integration` |
| Payment | `payment-postgres-writer-creds`, `payment-minio-writer-creds`, `payment-kafka-ca`; the initialization Job also mounts `payment-postgres-admin-target` and `payment-postgres-migrator-creds` | `resource-inspect`, `-ensure`, `-verify`, `-test-fast` |
| Policy | `policy-postgres-writer-creds`, `policy-kafka-ca`; the initialization Job also mounts `policy-postgres-admin-target` and `policy-postgres-migrator-creds` | `resource-inspect`, `-ensure`, `-verify`, `-test-fast` |
| Policy Search | `policy-search-elasticsearch-reader-creds`, `policy-search-elasticsearch-writer-creds`, `policy-search-elasticsearch-ca` (QA), `policy-search-kafka-ca` | `resource-inspect`, `-ensure`, `-verify`, `-test-fast` |
| Pricing | `pricing-postgres-reader-creds`; the initialization Job also mounts `pricing-postgres-admin-target`, `pricing-postgres-migrator-creds` and `pricing-postgres-seeder-creds` | `resource-inspect`, `-ensure`, `-verify`, `-test-fast` |
| Product | `product-postgres-reader-creds`; the initialization Job also mounts `product-postgres-admin-target`, `product-postgres-migrator-creds` and `product-postgres-seeder-creds` | `resource-inspect`, `-ensure`, `-verify`, `-rotate`, `-revoke`, `-test-fast`, `-test-integration` |

The names follow `<environment>-<service>-<dependency>-<access>-creds`, `-<dependency>-ca` and
`-postgres-admin-target`. Each Secret carries the labels `app.kubernetes.io/name: <service>-api`,
`app.kubernetes.io/component` and `insurance-hub.io/owner: <service>`. A CA copy holds only
`ca.crt`, copied from the cluster's public CA source. Local-dev has no Elasticsearch CA copy and an
empty MinIO `ca.crt`, because those dependencies serve plain HTTP there.

## Rules that protect live workloads

- QA changes only through Flux. The direct targets reject `go-svc-image-load`, `go-svc-deploy` and
  `go-svc-stop` for a `flux` target. Never apply, patch, scale or suspend a QA workload by hand.
- A QA change merges one service at a time. Each service-affecting merge waits for its release and
  its QA verification before the next one.
- A manifest-only change reaches QA only through a reviewed promotion pull request. Merging the
  manifest change alone leaves QA unchanged.
- Resource administration runs separately from deployment, with its own exact confirmation, and
  never as a side effect of a rollout.
- To roll back QA, merge a reviewed pull request that reverts the bundle change. The previous
  configuration revision and digest come back, and the dependency Secrets are untouched. For a
  service with initialization, the restored owner reruns that release's initialization Job before
  its API rolls. The rerun is a no-op on an unchanged schema. After a later release migrated the
  schema, the earlier migrator may refuse it, so check that case before rolling back across a
  migration, and prefer a forward fix.
- For QA network, registry or stale Flux symptoms, follow the
  [QA network recovery guide](../../k8s/base-cluster-how-tos.md#qa-network-recovery) before
  changing manifests.

## Testing

| Check | Covers |
| --- | --- |
| `make go-svc-deploy-check SVC_NAME=<service>` | Both renders, labels, probes, NetworkPolicy, the Pod UID and version wiring, and the QA bundle ownership |
| `make go-svc-deploy-test-tooling SVC_NAME=<service>` | The deployment guards with fake cluster adapters |
| `make go-svc-release-test` | Release selection and bundle preparation, for image releases and promotions, with and without initialization |
| `make go-svc-deploy-status SVC_NAME=<service>` | The live owner, source, image digest, Pod and version |
| `make go-svc-deploy-verify SVC_NAME=<service>` | Status, plus health, business reads and the live runtime identity |
| `make go-svc-deploy-smoke SVC_NAME=<service>` | The exact image in a disposable namespace, where the service provides it |

## Service references

| Service | Base | QA bundle | Deployment runbook |
| --- | --- | --- | --- |
| Chat | [base](../../k8s/apps/svc/chat/base) | [bundle](../../k8s/flux/qa/releases/chat/release.yaml) | [runbook](../../services/chat-service/deployment-runbook.md) |
| Dashboard | [base](../../k8s/apps/svc/dashboard/base) | [bundle](../../k8s/flux/qa/releases/dashboard/release.yaml) | [runbook](../../services/dashboard-service/deployment-runbook.md) |
| Document | [base](../../k8s/apps/svc/document/base) | [bundle](../../k8s/flux/qa/releases/document/release.yaml) | [runbook](../../services/document-service/deployment-runbook.md) |
| Payment | [base](../../k8s/apps/svc/payment/base) | [bundle](../../k8s/flux/qa/releases/payment/release.yaml) | [runbook](../../services/payment-service/deployment-runbook.md) |
| Policy | [base](../../k8s/apps/svc/policy/base) | [bundle](../../k8s/flux/qa/releases/policy/release.yaml) | [runbook](../../services/policy-service/deployment-runbook.md) |
| Policy Search | [base](../../k8s/apps/svc/policy-search/base) | [bundle](../../k8s/flux/qa/releases/policy-search/release.yaml) | [runbook](../../services/policy-search-service/deployment-runbook.md) |
| Pricing | [base](../../k8s/apps/svc/pricing/base) | [bundle](../../k8s/flux/qa/releases/pricing/release.yaml) | [runbook](../../services/pricing-service/deployment-runbook.md) |
| Product | [base](../../k8s/apps/svc/product/base) | [bundle](../../k8s/flux/qa/releases/product/release.yaml) | [runbook](../../services/product-service/deployment-runbook.md) |
