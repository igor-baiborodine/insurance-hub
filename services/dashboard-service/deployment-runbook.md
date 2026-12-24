<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Dashboard deployment runbook](#dashboard-deployment-runbook)
  - [Deployment coordinates](#deployment-coordinates)
  - [Qualify the candidate](#qualify-the-candidate)
  - [Provision reader prerequisites](#provision-reader-prerequisites)
  - [Prepare ordinary resources](#prepare-ordinary-resources)
  - [Deploy to local development](#deploy-to-local-development)
  - [Stop in local development](#stop-in-local-development)
  - [Stage and observe QA](#stage-and-observe-qa)
    - [Observe QA](#observe-qa)
    - [Promote a manifest-only QA change](#promote-a-manifest-only-qa-change)
  - [Diagnostics, stop conditions and recovery](#diagnostics-stop-conditions-and-recovery)
  - [Evidence checklist and later ownership](#evidence-checklist-and-later-ownership)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Dashboard deployment runbook

This runbook owns qualification and guarded operation of the private Go Dashboard queries and its
registration worker. Local-dev and QA use `policy_stats`, `policy-registered` and
`dashboard-service` with ordinary Elasticsearch and Kafka trust Secrets. The retained Java source
and manifests are separate legacy assets and are not deployment prerequisites.

Use the companion [observability runbook](observability-runbook.md) for Dashboard monitoring
source validation, QA provisioning/read-back, investigation and monitoring restoration. The two
procedures share service and image identity, but workload reconciliation remains Flux-owned while
the Dashboard PrometheusRule and Grafana ConfigMap use their guarded monitoring owners.

## Deployment coordinates

Use catalog service `dashboard` only. Local development uses context
`kind-local-dev-insurance-hub`, service/data namespace `local-dev-all` and Kind cluster
`local-dev-insurance-hub`. QA uses context `qa-insurance-hub`, service namespace `qa-svc`, data
namespace `qa-data` and the Flux owner `qa-dashboard-api` from the release bundle
`k8s/flux/qa/releases/dashboard/release.yaml`.

The Go resources are `dashboard-api`, `dashboard-api-management`, the generated
`dashboard-config-<hash>` ConfigMap and the `dashboard-api` NetworkPolicy after the environment
prefix is applied.

The Go Deployment uses `Recreate`; registration ownership must never use a surging rollout. The
edge route remains a separate setting.

## Qualify the candidate

Run these read-only or disposable checks from the repository root:

```sh
make go-svc-deploy-check SVC_NAME=dashboard
make go-svc-deploy-test-tooling SVC_NAME=dashboard
make go-svc-deploy-smoke SVC_NAME=dashboard
make monitoring-assets-check ENV_NAME=qa SVC_NAME=dashboard
make test-monitoring ENV_NAME=qa SVC_NAME=dashboard
make -C services/dashboard-service test-event-integration
```

The default disposable command builds and qualifies the current committed source. To qualify an
existing immutable registry candidate without rebuilding it, pass its digest-qualified reference,
the full matching OCI source revision and an absolute JSON report path:

```sh
make go-svc-deploy-smoke SVC_NAME=dashboard \
  QUALIFICATION_IMAGE_REF='ghcr.io/igor-baiborodine/insurance-hub/dashboard-api:VERSION@sha256:DIGEST' \
  QUALIFICATION_SOURCE_REVISION='FULL_40_CHARACTER_REVISION' \
  QUALIFICATION_REPORT_FILE="$PWD/dashboard-qualification.json"
```

The disposable test loads the candidate image plus pinned Elasticsearch and Kafka images into the
existing configured `local-dev-insurance-hub` Kind cluster, then creates and removes one uniquely
owned namespace. It proves the disabled query deployment first, enables the ordinary registration
path, verifies exact-index permissions and Kafka CA/hostname TLS behavior, and sends three
registrations including a same-ID replacement. It exercises all three query operations, snapshots
documents, mapping and committed offsets, restarts only the Go Deployment, compares retained state,
reruns setup to prove it preserves populated state, and proves one new event advances state and
offsets. The JSON report contains only synthetic state and identity evidence. It does not create or
delete the cluster. A render, fake adapter or disposable pass does not establish a local-dev or QA
deployment result.

The monitoring checks validate Dashboard request, Elasticsearch and registration panels, alerts,
Prometheus rule tests and the collected disposable fixture. The registration owner distinguishes
disabled, enabled-idle and stalled state and reports fixed outcome/duration and commit failures.
It does not infer broker lag from these signals. These checks do not prove QA Alloy delivery.

## Provision reader prerequisites

The Dashboard environment administrator owns one guarded reader operation before deployment. It
uses the target ECK administrator Secret only in host memory, sends workload Secret values through
Kubernetes API stdin, and emits sanitized identity/status output. It never creates, seeds, remaps
or writes `policy_stats`.

Set the exact target coordinates and make that context current. For local development:

```sh
export DEPLOY_ENV=local-dev
export DEPLOY_CONTEXT=kind-local-dev-insurance-hub
export DEPLOY_SVC_NS=local-dev-all
export DEPLOY_DATA_NS=local-dev-all
export DASHBOARD_READER_CONFIRM=ensure-local-dev-dashboard-reader

make go-svc-reader-ensure SVC_NAME=dashboard
unset DASHBOARD_READER_CONFIRM
make go-svc-reader-verify SVC_NAME=dashboard
```

For QA:

```sh
export DEPLOY_ENV=qa
export DEPLOY_CONTEXT=qa-insurance-hub
export DEPLOY_SVC_NS=qa-svc
export DEPLOY_DATA_NS=qa-data
export DASHBOARD_READER_CONFIRM=ensure-qa-dashboard-reader

make go-svc-reader-ensure SVC_NAME=dashboard
unset DASHBOARD_READER_CONFIRM
make go-svc-reader-verify SVC_NAME=dashboard
```

Ensure verifies the concrete compatible `policy_stats` mapping before mutation, creates the exact
`go_dashboard_total_sales_reader` role/user, and grants only `read` plus
`view_index_metadata` on that index. It creates the namespace-local workload Secret with only
`username` and `password`. In QA it also copies only `ca.crt` from the ECK public CA Secret to
`qa-dashboard-elasticsearch-ca` and verifies exact equality. Existing identities or Secrets not
owned by issue 287 fail closed.

If an interrupted first attempt leaves an owned reader role/user without a recoverable workload
Secret, use explicit rotation instead of rerunning ensure:

```sh
export DASHBOARD_READER_CONFIRM=rotate-${DEPLOY_ENV}-dashboard-reader
make go-svc-reader-rotate SVC_NAME=dashboard
unset DASHBOARD_READER_CONFIRM
make go-svc-reader-verify SVC_NAME=dashboard
```

Rotation generates a new credential, updates the dedicated identity, applies the workload Secret
and verifies the effective privilege boundary. When an earlier owned Secret exists, a failed Secret
apply or verification restores its credential. Do not hand-create, copy or print credential data.
After QA ensure succeeds, leave `qa-dashboard-api` active and wait for it to reconcile; do not apply
the Dashboard workload directly.

## Prepare ordinary resources

Resource inspection and verification are read-only. Ensure creates only the accepted empty mapping, ordinary reader and writer identities, workload Secrets and Kafka CA Secret when they are absent. Every operation requires the `policy-registered` `KafkaTopic` owned by the infra target, Ready and equal to `k8s/overlays/<environment>/infra/kafka/topics.yaml`, and fails without creating anything when it is absent; run `make kafka-topics-deploy` first. It preserves compatible populated state, rejects foreign ownership or incompatible mappings and never seeds documents. Bind the exact catalog coordinates before running:

```sh
make -C services/dashboard-service resource-inspect
export DASHBOARD_RESOURCE_CONFIRM="ensure-${DEPLOY_ENV}-dashboard-resources"
make -C services/dashboard-service resource-ensure
unset DASHBOARD_RESOURCE_CONFIRM
make -C services/dashboard-service resource-verify
```

The owners require two matching Kafka metadata/progress snapshots and the exact ordinary index and
identities. When the consumer group exists, every topic partition must report its progress. A
partition without a committed offset, or with one outside the log, is valid. The owner does not
create the `dashboard-service` consumer group, and worker activation does not need one: without a
committed position, with one below the log start, or with one beyond the log end that carries no
leader epoch, the worker starts from the earliest retained offset and logs one fixed
`kafka offset reset to earliest` warning for a reset. A worker-written commit beyond the end of its
leader epoch is reported as data loss instead.
Provisioning must preserve the initial document count.
Registration administration has no destructive command.

When the client detects a log truncation, for example after an unclean leader election, it resumes
where the log diverged and the worker logs one fixed `kafka data loss detected` warning and keeps
running. Records below that point were already projected; the truncated records cannot be
recovered from Kafka. Treat the warning as a data-loss incident: compare the policies registered in
Policy for the affected window with the `policy_stats` documents, and do not reset or skip offsets
to compensate.

## Deploy to local development

Use this guarded sequence only after the target Elasticsearch Secret, exact-index reader and
NetworkPolicy resources have passed the target-specific deployment gate. Candidate and disposable
qualification alone do not authorize or prepare the shared local-dev namespace.

Build and validate the image first. Record its full OCI revision, source-derived version, local
reference and image ID. The version is `git-<first-12-source-hex>` and the local reference ends in
the same 12 hexadecimal characters. Reject zero, `unconfigured`, `development`, mismatched or
tag-only evidence.

```sh
make go-svc-image-check SVC_NAME=dashboard
```

Set the exact accepted reference without shell placeholders, then run the guarded sequence. These
coordinates are intentionally explicit so a changed current context or namespace fails before
mutation.

```sh
export DEPLOY_ENV=local-dev
export DEPLOY_CONTEXT=kind-local-dev-insurance-hub
export DEPLOY_SVC_NS=local-dev-all
export DEPLOY_DATA_NS=local-dev-all
: "${DEPLOY_IMAGE_REF:?set the exact source-derived local Dashboard image reference}"
make go-svc-deploy-preflight SVC_NAME=dashboard
make go-svc-image-load SVC_NAME=dashboard
make go-svc-deploy SVC_NAME=dashboard
make go-svc-deploy-status SVC_NAME=dashboard
make go-svc-deploy-verify SVC_NAME=dashboard
```

For a local-dev replacement, capture the running image before preflight and keep it declared until
the new image is applied:

```sh
export DEPLOY_PREVIOUS_IMAGE_REF="$(kubectl --context "$DEPLOY_CONTEXT" \
  -n "$DEPLOY_SVC_NS" get deployment/local-dev-dashboard-api \
  -o jsonpath='{.spec.template.spec.containers[0].image}')"
make go-svc-deploy-preflight SVC_NAME=dashboard
make go-svc-image-load SVC_NAME=dashboard
make go-svc-deploy SVC_NAME=dashboard
unset DEPLOY_PREVIOUS_IMAGE_REF
make go-svc-deploy-status SVC_NAME=dashboard
make go-svc-deploy-verify SVC_NAME=dashboard
```

The predecessor input accepts only a source-derived local Dashboard image. It permits that exact
image, Deployment version labels and ConfigMap `SERVICE_VERSION` only before apply. Final status
and verification require the selected replacement identity everywhere.

Preflight requires the namespace-local `local-dev-dashboard-elasticsearch` Secret to contain only
the exact reader username and password, requires the reader identity
`go_dashboard_total_sales_reader`, and verifies the selected ECK HTTP Service before image or
workload mutation. It never prints or passes credential values on a host command line.

Verify the permitted HTTP total-sales, agent-sales and sales-trends requests, all three direct sales
RPCs and both management endpoints through the existing port-forwards. Confirm that OCI,
runtime, Pod and ConfigMap versions agree; retain the full OCI revision, image tag and immutable
digest separately. Verify exact-index reads, write/admin/unrelated-index denials, readiness during
Elasticsearch loss and independent liveness. No Kafka setting, credential, topic or group belongs
to the Go reader.

`go-svc-deploy-verify` is a bounded target operation, not a read-only status command. It creates
one fixed-name qualification Pod, requires the name to be absent first, and removes the Pod. The
verifier calls the deployed `GetTotalSales`, `GetAgentSales` and
`GetSalesTrends` RPCs through the business Service. Shared-state checks require successful
operation envelopes without assuming fixture totals; the disposable owner retains the exact seeded
result assertions. The reader probe mounts the workload Secret inside Kubernetes, verifies
exact-index count/mapping and the authenticated effective-privilege response, and checks
unrelated-index, cluster-health and security-role denial with read-only requests. It does not
attempt a write that could mutate ordinary state if permissions drift.

## Stop in local development

The bounded Go stop command scales only `local-dev-dashboard-api` to zero:

```sh
make go-svc-stop SVC_NAME=dashboard
```

Confirm that the Go endpoints disappear. Restore the same accepted image with the guarded deploy, status and verify commands above.

## Stage and observe QA

QA is owned by Dashboard's release bundle, `k8s/flux/qa/releases/dashboard/release.yaml`, which the
`flux-system` Kustomization applies. The bundle holds one GitRepository pinned to a full commit and
the stable `qa-dashboard-api` owner for `./k8s/overlays/qa/svc/dashboard`, with the image pinned as
`<registry>:<version>@<digest>`. The Go overlay directly selects ordinary event processing. Merging
a change to `main` does not change QA; only a new bundle does. Every bundle document records two
revisions:

- **Image source revision** (`insurance-hub.io/image-source-revision`, the image's OCI revision).
  It identifies the executable. `DASHBOARD_SERVICE_VERSION`, and so `SERVICE_VERSION`, the version
  labels and the telemetry `service.version`, is always `git-<first 12 hex of the image source>`.
- **Configuration revision** (GitRepository `spec.ref.commit` and
  `insurance-hub.io/source-revision`). It identifies the manifests Flux applies. Flux reports it
  as `qa-dashboard-api`'s `lastAppliedRevision`.

QA changes on two paths. Both write the bundle through `make go-svc-release-prepare`:

- **Image release.** A `main` push that changes Dashboard build inputs runs the Go Service Release.
  It publishes the reviewed semantic image, records its immutable digest and image source, then
  writes the bundle at that commit, so both revisions are equal. The image and the configuration
  that needs it reach QA together, so no reconciliation hold is required.
- **Manifest-only promotion.** A reviewed pull request advances the configuration revision and
  keeps the published version, digest and runtime version. See
  [Promote a manifest-only QA change](#promote-a-manifest-only-qa-change).

Flux performs every persistent QA mutation; direct status and verification commands do not own
desired state. Do not apply, delete, load an image, scale a workload, suspend Flux or live-patch
desired state in QA.

### Observe QA

Status is read-only. Verification requires separate authorization for its short-lived probe Pods
and namespace. Read the stable API owner `qa-dashboard-api` in the bundle:

- set `DEPLOY_IMAGE_SOURCE_REVISION` to its `insurance-hub.io/image-source-revision`;
- set `DEPLOY_SOURCE_REVISION` to its `insurance-hub.io/source-revision`;
- set `RELEASE_VERSION` to its `images[0].newTag`, and `DEPLOY_IMAGE_DIGEST` to its
  `images[0].digest`.

Status and verification render the overlay at the configuration revision, as Flux does, so the
checkout must contain that commit:

```sh
git fetch origin main
: "${DEPLOY_IMAGE_SOURCE_REVISION:?set the full image source revision from the bundle}"
: "${DEPLOY_SOURCE_REVISION:?set the full configuration revision from the bundle}"
: "${RELEASE_VERSION:?set the published semantic version from the bundle}"
: "${DEPLOY_IMAGE_DIGEST:?set the sha256 digest from the bundle}"
export DEPLOY_IMAGE_SOURCE_REVISION DEPLOY_SOURCE_REVISION RELEASE_VERSION DEPLOY_IMAGE_DIGEST
export DEPLOY_ENV=qa
export DEPLOY_CONTEXT=qa-insurance-hub
export DEPLOY_SVC_NS=qa-svc
export DEPLOY_DATA_NS=qa-data
export DEPLOY_IMAGE_REF="ghcr.io/igor-baiborodine/insurance-hub/dashboard-api:$RELEASE_VERSION@$DEPLOY_IMAGE_DIGEST"
kubectl --context qa-insurance-hub -n flux-system get kustomization qa-dashboard-api
make go-svc-deploy-status SVC_NAME=dashboard
make go-svc-deploy-verify SVC_NAME=dashboard
```

QA preflight and verification require `qa-dashboard-elasticsearch` with only the exact reader
username/password and `qa-dashboard-elasticsearch-ca` with only `ca.crt`. The latter must equal the
`ca.crt` value in `qa-data/qa-elasticsearch-es-http-certs-public`. The workload verifies
`qa-elasticsearch-es-http.qa-data.svc` with TLS 1.2 or newer; no insecure or server-name override is
supported.

Status requires `qa-dashboard-api` to be Ready at the configuration revision, the bundle image to
equal `DEPLOY_IMAGE_REF`, and the runtime version to be
`git-<first 12 hex of DEPLOY_IMAGE_SOURCE_REVISION>`. Status and verification fail when the digest is
absent or malformed, when the selected ready Pod inventory differs, or when any running
`dashboard-service` container reports another image ID.

QA acceptance records the image source, configuration and applied revisions, semantic and
digest-qualified image, Pod image ID, runtime identity, labeled and denied network probes, health
and three-operation sales results, reader permission denials, dependency behavior and Alloy
delivery. Configuration or disposable evidence alone does not establish a QA result.

### Promote a manifest-only QA change

Use this when a reviewed change merged to `main` touches only Dashboard manifests, and the
published image is still the intended executable. The promotion advances the configuration revision
to the later commit, and keeps the published version, digest and runtime version. No image is
built. The reader and registration prerequisites above must already be in place.

Start from a clean checkout at the canonical commit that owns the desired manifests. Take
`images[0].newTag`, `images[0].digest` and `insurance-hub.io/image-source-revision` from
`qa-dashboard-api` in `k8s/flux/qa/releases/dashboard/release.yaml`. Then run the stop checks:

```sh
git fetch origin main
source_commit="$(git rev-parse 'origin/main^{commit}')"
test "$(git rev-parse 'HEAD^{commit}')" = "$source_commit"
test -z "$(git status --porcelain --untracked-files=no)"
image=ghcr.io/igor-baiborodine/insurance-hub/dashboard-api
release_version='<images[0].newTag of qa-dashboard-api>'
image_digest='<images[0].digest of qa-dashboard-api>'
image_source='<insurance-hub.io/image-source-revision of qa-dashboard-api>'
# The registry still resolves the published version to the pinned digest.
test "$(docker buildx imagetools inspect "$image:$release_version" \
  --format '{{json .Manifest.Digest}}' | tr -d '"')" = "$image_digest"
# The pinned image was built from the recorded image source.
test "$(docker buildx imagetools inspect "$image@$image_digest" \
  --format '{{index .Image.Config.Labels "org.opencontainers.image.revision"}}')" = "$image_source"
# No Dashboard build input changed since the image source; such a change needs a release instead.
test -z "$(git diff --name-only "$image_source" "$source_commit" -- \
  services/dashboard-service/Dockerfile services/dashboard-service/.dockerignore \
  services/dashboard-service/go.mod services/dashboard-service/go.sum \
  services/dashboard-service/cmd services/dashboard-service/gen \
  services/dashboard-service/internal \
  ':(exclude,glob)services/dashboard-service/**/*_test.go' \
  ':(exclude)services/dashboard-service/internal/testing')"
```

Stop if any check fails. Generate the bundle, then review it. Preparation reads the image's OCI
revision again, and stops before writing if it differs from `RELEASE_IMAGE_SOURCE_COMMIT`:

```sh
make go-svc-release-prepare \
  RELEASE_SERVICE=dashboard RELEASE_TARGET=qa \
  RELEASE_REPOSITORY=igor-baiborodine/insurance-hub \
  RELEASE_VERSION="$release_version" \
  RELEASE_SOURCE_COMMIT="$source_commit" \
  RELEASE_IMAGE_SOURCE_COMMIT="$image_source" \
  RELEASE_IMAGE_DIGEST="$image_digest" \
  RELEASE_OUTPUT=/tmp/dashboard-release-paths
git diff --check -- k8s/flux/qa/releases/dashboard/release.yaml
git diff -- k8s/flux/qa/releases/dashboard/release.yaml
make go-svc-deploy-check SVC_NAME=dashboard
```

Require all of the following before proposing the bundle:

- the bundle holds exactly one GitRepository and `qa-dashboard-api`, with no `dependsOn`;
- the GitRepository `spec.ref.commit` and every `insurance-hub.io/source-revision` equal
  `source_commit`;
- every `insurance-hub.io/image-source-revision` equals `image_source`;
- the image keeps `image_digest`, with `release_version` as its tag;
- `DASHBOARD_SERVICE_VERSION` is `git-<first 12 hex of image_source>`.

Commit only the emitted bundle path through a reviewed pull request. Merging it is a separately
authorized QA activation. After Flux applies it, run [Observe QA](#observe-qa) with
`DEPLOY_SOURCE_REVISION="$source_commit"` and `DEPLOY_IMAGE_SOURCE_REVISION="$image_source"`.
The digest and runtime version must be unchanged, and `qa-dashboard-api` must report
`source_commit` as its `lastAppliedRevision`.

## Diagnostics, stop conditions and recovery

Stop before a target mutation when any declared environment, context, namespace,
Dashboard resource name, source revision, image reference/digest, Secret shape, Elasticsearch
index/identity, Kafka topic/group or current Flux owner differs from the recorded candidate. Stop
after mutation for a placeholder/mismatched runtime identity, an unexpected ready Pod, failed
business probe or port-forwarded management health, ownership overlap, reader privilege expansion,
a writer or worker that does not match the ordinary registration coordinates, an active member
in the registration group, an unexplained readiness failure or incomplete owned cleanup. Preserve the first failure and
current source/image/resource identities before retrying.

Use `go-svc-deploy-status SVC_NAME=dashboard` for the selected target before classifying stale
source or image state. Check the exact Deployment, ConfigMap, Services, NetworkPolicy, Pod image ID
and runtime identity; use the [observability runbook](observability-runbook.md#investigation-workflow)
for bounded metrics/logs/traces. Do not print Secrets, raw events or Elasticsearch responses. A
collector failure must not make liveness depend on Alloy.

For local development, recovery uses the captured accepted image and the same guarded preflight,
image-load, deploy, status and verify sequence. `go-svc-stop` may scale only
`local-dev-dashboard-api`; it does not remove dependency resources.

For QA, do not patch the workload. Revert `k8s/flux/qa/releases/dashboard/release.yaml` to the
last verified bundle through a reviewed pull request, let `qa-dashboard-api` reconcile, and run
[Observe QA](#observe-qa) with that bundle's revisions and digest. Verify the exact prior image
digest, Pod identity, reader permissions and monitoring behavior after reconciliation.
If monitoring source differs from application source, restore it through the separate guarded
procedure rather than treating an application rollback as monitoring restoration.

Clean up only resources owned by the failed operation. The verifier owns its fixed reader probe Pod;
the disposable deployment owns its unique namespace. Before retrying after an interruption, check
that exact recorded name and preserve an unexpected resource for diagnosis.
Do not use broad namespace, Pod, process or consumer-group cleanup.

Reader rotation remains an explicit administrative action with its own confirmation. Removing group
offsets, ordinary data, shared Kafka/Elasticsearch/Alloy resources, Java authority or persistent
QA Flux ownership is outside this runbook.

## Evidence checklist and later ownership

Retain the following without credentials or business data:

- intended base/head and full candidate source revision;
- semantic/local image reference, full OCI source revision, source-derived build version,
  immutable registry digest and actual Pod image ID;
- selected environment/context/namespaces, image source, configuration and applied revisions and
  exact resource UIDs;
- configuration identity, worker mode, Elasticsearch index/reader/writer identities and Kafka
  topic/group without secret values;
- render/preflight/status/verify results, all three HTTP/RPC outcomes, readiness/liveness,
  dependency fault/recovery and allowed/denied network/reader observations;
- monitoring dashboard/rule identities, bounded investigation results and any stop/recovery path;
- owned disposable/probe cleanup and final accepted state.

Issue 291 owns the monitoring and service-root operating procedures. Issue 292 owns cumulative
practical load and full application restoration evidence. Nothing in this runbook alone authorizes
a shared-target mutation.
