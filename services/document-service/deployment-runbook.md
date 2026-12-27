<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Document lookup deployment runbook](#document-lookup-deployment-runbook)
  - [Source and candidate checks](#source-and-candidate-checks)
  - [Candidate identity and caller proof](#candidate-identity-and-caller-proof)
  - [Worker qualification boundary](#worker-qualification-boundary)
  - [Manual Java workload retirement](#manual-java-workload-retirement)
  - [Local development](#local-development)
  - [QA release and verification](#qa-release-and-verification)
    - [Observe QA](#observe-qa)
    - [Promote a manifest-only QA change](#promote-a-manifest-only-qa-change)
  - [Monitoring coordinates and guarded QA operation](#monitoring-coordinates-and-guarded-qa-operation)
  - [Explicit database, writer and template administration](#explicit-database-writer-and-template-administration)
    - [Fresh schema initialization and compatible adoption](#fresh-schema-initialization-and-compatible-adoption)
    - [Verification and focused disposable smoke](#verification-and-focused-disposable-smoke)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Document lookup deployment runbook

The private Go lookup uses catalog key `document`. Local development is directly owned at
context `kind-local-dev-insurance-hub`, namespace `local-dev-all`; QA is reconciled by
`Kustomization/qa-document-api` from its release bundle into namespace `qa-svc`.
The Go Deployment is `<environment>-document-api`, configured from the generated
`<environment>-document-config-<hash>` ConfigMap. Its private business Service exposes HTTP 80
only; gRPC binds Pod loopback for the in-process gateway and has no Service port.
`<environment>-document-api-management` exposes management 8081. The Deployment uses `Recreate`
because its worker is the only member of the `document-service` consumer group. The local-dev
final-state source admits the explicitly labeled gateway, enables the worker with group
`document-service`, and permits only the required Kafka and JSReport egress in addition to DNS,
Document PostgreSQL and Document MinIO. The active local-dev and QA owners include only Go and
route the gateway to Go. Retained historical legacy overlays still render the Java Deployment at
zero replicas but are not part of either ordinary owner. The final QA source enables the ordinary
`document-service` worker, mounts separate writer and Kafka trust inputs, admits only the labeled
gateway and permits the required Kafka/JSReport egress. These checked-in desired states grant no
permission to mutate either environment; QA changes only when a separately authorized commit is
merged into the release bundle and reconciled by Flux.

Use the companion [observability runbook](observability-runbook.md) for Document monitoring source
validation, guarded QA provisioning/read-back, investigation and restoration. The two procedures
share application and source identity, but workload reconciliation remains Flux-owned while the
Document PrometheusRule and Grafana ConfigMap use their separate guarded monitoring owners.

## Source and candidate checks

From the repository root, use the registered owners:

```sh
make go-svc-deploy-render SVC_NAME=document DEPLOY_ENV=local-dev
make go-svc-deploy-render SVC_NAME=document DEPLOY_ENV=qa
make go-svc-deploy-check SVC_NAME=document
make go-svc-deploy-test-tooling SVC_NAME=document
make go-svc-image-check SVC_NAME=document
make go-svc-deploy-smoke SVC_NAME=document
```

The check rejects a shared QA activation of Document, an API owner that does not depend on its own
release's initialization, and a placeholder or unpinned release. The check also verifies each
`administration` overlay: one `<environment>-document-init` Job that runs only `/document-migrate`
with the enrollment and migrator Secrets, and a NetworkPolicy that selects only the Job's Pods,
admits no ingress and allows egress only to DNS and the environment's Document CNPG Pods on port
5432.

The disposable smoke creates and removes one labeled namespace in the configured local Kind
cluster. It loads the exact source-derived image, starts owned PostgreSQL and MinIO fixtures,
creates only synthetic `SYN-362` rows/object and reader credentials, and checks exact private
lookup bytes and dependency-aware health. A labeled Pod proves allowed HTTP admission; unlabeled
Pods separately prove denied HTTP, gRPC and management access. Cleanup removes only the namespace.
The image check separately exercises TLS-verified disposable PostgreSQL and the accepted pinned
MinIO image; the Kubernetes fixture uses cluster-isolated synthetic dependencies and does not
replace live trust verification.

The unchanged legacy gateway boundary has a focused isolated check:

```sh
cd legacy/agent-portal-gateway
bash ./mvnw -Dskip.surefire.tests=true -Dit.test=DocumentLookupEdgeIT verify
```

Use JDK 14, matching the legacy CI owner. If only JDK 17 is available, the old Lombok compiler
requires these module openings before the same Maven command:

```sh
export MAVEN_OPTS="${MAVEN_OPTS:-} \
 --add-opens=jdk.compiler/com.sun.tools.javac.code=ALL-UNNAMED \
 --add-opens=jdk.compiler/com.sun.tools.javac.comp=ALL-UNNAMED \
 --add-opens=jdk.compiler/com.sun.tools.javac.file=ALL-UNNAMED \
 --add-opens=jdk.compiler/com.sun.tools.javac.jvm=ALL-UNNAMED \
 --add-opens=jdk.compiler/com.sun.tools.javac.main=ALL-UNNAMED \
 --add-opens=jdk.compiler/com.sun.tools.javac.model=ALL-UNNAMED \
 --add-opens=jdk.compiler/com.sun.tools.javac.parser=ALL-UNNAMED \
 --add-opens=jdk.compiler/com.sun.tools.javac.processing=ALL-UNNAMED \
 --add-opens=jdk.compiler/com.sun.tools.javac.tree=ALL-UNNAMED \
 --add-opens=jdk.compiler/com.sun.tools.javac.util=ALL-UNNAMED"
```

It starts a disposable gateway with a synthetic signing key and overrides only
`micronaut.http.services.document-service.urls`. It checks authenticated exact bytes,
unauthenticated denial and the existing retry/fallback result. The checked-in local-dev and QA
overrides select their private Go Document Services. The baked Java gateway defaults still select
the retained legacy Services, but the rendered overlay configuration is the ordinary route.

## Candidate identity and caller proof

The local overlay commits the placeholder runtime version `git-000000000000` and image tag
`1.0.0-local.000000000000`. A local-dev operation requires the exact source-derived
`DEPLOY_IMAGE_REF`, `insurance-hub-document-api:1.0.0-local.<12>`, and injects that image, the
matching `git-<12>` runtime version and the Deployment version labels. Qualification must
independently record the OCI revision and local image ID; the ID is not a registry digest. Do not
identify an image as a later dirty working tree or reuse an identity after runtime source changes.
Ordinary local-dev and Flux-owned QA observations remain the live acceptance boundary.

## Worker qualification boundary

The checked-in local-dev and QA overlays are the final Go-only state: each enables one Go worker in
the `document-service` group, mounts dedicated writer and Kafka trust inputs, and adds only Kafka
and JSReport egress. The deployment owner rejects any other consumer group, reader
credentials in writer slots, foreign renderer destinations, non-gateway business ingress and any
active QA Document legacy entry. Retained legacy overlays remain separately renderable at zero
replicas as historical/rebuild assets; their presence does not authorize deployment or reversal.

Following the Dashboard reference, Kafka generation qualification exists only inside the owned
disposable boundary. The source-level smoke creates an isolated group and real TLS Kafka, JSReport,
MinIO and PostgreSQL fixtures, verifies that an event becomes a PDF retrievable through the real
HTTP-to-RPC lookup, and removes the whole owned namespace/resources. Companion focused cases cover
duplicate/restart, failures, disabled lifecycle, trust and least privilege.

The disposable qualification defines no local-dev or QA qualification group, one-shot worker
binary, Job or shared-effect cleanup procedure. Source validation checks the final worker
configuration, but it must not publish an event, initialize shared progress or claim live
authority. A separately authorized live operation owns any bounded shared-environment generation
observation.

Shared deployment verification is non-mutating. The lookup probe accepts the contractually valid
empty `{"documents":[]}` result when no synthetic fixture is provisioned. If `SYN-362` exists, it
must match the exact three-document synthetic fixture; any foreign or partial non-empty result
fails. Exact object/reader permission verification remains the separately authorized
`resource-verify` path below and still requires its explicitly provisioned eight-byte fixture.

Start troubleshooting with the Dashboard comparison in the
[observability runbook](observability-runbook.md#investigation-and-alert-response); do
not inspect or mutate Dashboard runtime state.

## Manual Java workload retirement

Java retirement is a one-time manual operation, not a deployment target or automation feature.
Keep every file under `legacy/`, `k8s/apps/svc/document/base/legacy/` and both environment legacy
overlays intact. The exact retirement candidate in each environment is one zero-replica Java
Deployment, its Java Service and its generated legacy ConfigMap. PostgreSQL, MinIO, Kafka,
JSReport, gateway, Go, credentials, trust, monitoring and other shared resources are never part of
that candidate.

Before each environment, refresh the context, namespace, Go source/image/runtime identity, route,
worker progress, retained lookup, Java zero/no-Pod state and every candidate kind/name/UID/resource
version/owner/reference. Present that exact inventory and obtain explicit authorization before
manual deletion. Stop for drift, a remaining caller/reference, a shared or foreign owner,
incomplete progress, stale Go identity or any broader selector. Inspect actual postconditions
before retrying an uncertain or partial result; never use a broad label deletion.

Local-dev's ordinary direct owner already excludes the isolated legacy overlay. Under its separate
authorization, delete only the refreshed three-object candidate and verify absence, Go health,
retained authenticated lookup, unauthenticated denial, one bounded synthetic generation and
nondecreasing complete Kafka progress. Do not reset offsets or remove the retained synthetic
effect without a separate cleanup owner.

The QA shared aggregate is reconciled by `Kustomization/qa-svc` with pruning enabled, so normal
reconciliation must not perform retirement. Qualify and review a source revision that removes only `./document/legacy`
from the active QA aggregate. After separate action-specific authorization, verify and suspend
only `qa-svc`, publish that exact revision while it remains suspended, and require the shared Git
source to observe it. Manually delete only the refreshed three-object candidate, verify absence,
resume `qa-svc`, require Ready at the exact revision and observe a successful reconciliation that
does not recreate Java. Never leave the owner suspended.

Recovery is forward through the accepted Go workload and reviewed source. Do not re-add the
active legacy entry, start Java, rehearse reversal or let Flux pruning stand in for manual
retirement evidence. On interruption or timeout, inspect the source, owner suspension, exact
objects and reconciliation state before deciding the next separately authorized forward action.

## Local development

Keep the following coordinates and exact candidate identity in one shell. The Go deployment owner
loads the image and applies only the Go ConfigMap, Deployment, two Services and NetworkPolicy. It
does not quiesce Java or reconcile the gateway and therefore is not, by itself, an authority
handover. Resource administration must already have published the enrollment, the reader,
migrator and writer Secrets and Kafka trust:

```sh
export DEPLOY_ENV=local-dev
export DEPLOY_CONTEXT=kind-local-dev-insurance-hub
export DEPLOY_SVC_NS=local-dev-all
export DEPLOY_DATA_NS=local-dev-all
: "${DEPLOY_IMAGE_REF:?set the exact source-derived local Document image reference}"

make go-svc-deploy-preflight SVC_NAME=document
make go-svc-image-load SVC_NAME=document
make go-svc-deploy SVC_NAME=document
make go-svc-deploy-verify SVC_NAME=document
```

`go-svc-deploy` initializes before it rolls the API. It runs `resource-verify`, which reads the
synthetic object `2026/02/SYN-362.pdf` described under
[Verification and focused disposable smoke](#verification-and-focused-disposable-smoke), then applies
the Job and its egress policy under one `-<release>-a<attempt>` suffix and waits for the Job. The
migration is a no-op on a migrated schema. `resource-verify` and `resource-inspect` must then
report a migrated target (`historyState` `version=2`) before the API Deployment is applied. A
failed Job is retained and stops the deployment, so the previous Pod keeps serving.

For a local-dev replacement, capture the current Go image before preflight and declare it until
the replacement is applied:

```sh
export DEPLOY_PREVIOUS_IMAGE_REF="$(kubectl --context "$DEPLOY_CONTEXT" \
  -n "$DEPLOY_SVC_NS" get deployment/local-dev-document-api \
  -o jsonpath='{.spec.template.spec.containers[0].image}')"
make go-svc-deploy-preflight SVC_NAME=document
make go-svc-image-load SVC_NAME=document
make go-svc-deploy SVC_NAME=document
unset DEPLOY_PREVIOUS_IMAGE_REF
make go-svc-deploy-status SVC_NAME=document
make go-svc-deploy-verify SVC_NAME=document
```

The predecessor input accepts only a source-derived local Document image. It permits that exact
image, Deployment version labels and ConfigMap `SERVICE_VERSION` only before apply. Final status
and verification require the selected replacement identity everywhere.

`deploy`, `image-load` and `stop` reject QA. The bounded stop owner scales only
`local-dev-document-api` to zero and waits up to 90 seconds for the Deployment to report no running
replicas:

```sh
make go-svc-stop SVC_NAME=document
```

`go-svc-deploy-status` deliberately rejects this stopped state because it verifies the ordinary
ready workload and configuration; that failure does not mean the bounded stop failed. Recover only
the Go foundation with the same accepted image and the standard guarded sequence:

```sh
make go-svc-deploy-preflight SVC_NAME=document
make go-svc-image-load SVC_NAME=document
make go-svc-deploy SVC_NAME=document
make go-svc-deploy-status SVC_NAME=document
make go-svc-deploy-verify SVC_NAME=document
```

Recovery must return one ready `local-dev-document-api` Pod with the accepted image/version,
`EVENT_WORKERS_ENABLED=true` and group `document-service`; the gateway must stay routed to Go and
a retired Java workload must remain absent. Do not reset or seed Kafka progress or improvise
credentials, routes or dependency destinations as recovery actions.

The worker needs no prepared group progress. Without a committed position it starts from the
earliest retained offset. With one below the log start, or with one beyond the log end that carries
no leader epoch, it resets to the earliest retained offset and logs one fixed
`kafka offset reset to earliest` warning. In both cases a replay renders and
uploads each document again under the same object key and adds no second metadata row. When the client detects a log truncation,
for example after an unclean leader election, it resumes where the log diverged and the worker
logs one fixed `kafka data loss detected` warning and keeps running. Records below that point were
already handled; the truncated records cannot be recovered from Kafka. Treat the warning as a
data-loss incident: compare the policies registered in Policy for the affected window with the
stored Document rows and PDFs, and do not reset or skip offsets to compensate. A failed generation
or commit is retried up to three times, after 1 s, 2 s and 4 s, and the process keeps running; a
record that still fails is skipped as `exhausted` and repaired from Policy; each failed attempt logs `policy document generation failed` or
`policy event offset commit failed`. Resolve the dependency failure rather than skipping the
offset. A different context,
namespace, image or live inventory is a stop condition; do not mutate shared resources or restore
Java.

## QA release and verification

QA is owned by Document's release bundle, `k8s/flux/qa/releases/document/release.yaml`, which the
`flux-system` Kustomization applies. Each release adds a GitRepository pinned to a full commit and
an initialization owner `qa-document-init-<identity>-a<attempt>` for
`./k8s/overlays/qa/svc/document/administration`. The owner runs the target-guarded migrator with
`backoffLimit: 0` under the Job egress policy. The stable `qa-document-api` owner for
`./k8s/overlays/qa/svc/document` depends on that exact attempt. Each release replaces the previous
source and initialization owner, and Flux prunes their Job. Both owners pin the image as
`document-api:<semver>@sha256:<digest>` with pull policy `IfNotPresent`. Merging a change to `main`
does not change QA; only a new bundle does. Do not apply the QA overlay directly. Every bundle
document records two revisions:

- **Image source revision** (`insurance-hub.io/image-source-revision`, the image's OCI revision).
  It identifies the executable. `DOCUMENT_SERVICE_VERSION`, and so `SERVICE_VERSION`, the version
  labels and the telemetry `service.version`, is always `git-<first 12 hex of the image source>`.
- **Configuration revision** (GitRepository `spec.ref.commit` and
  `insurance-hub.io/source-revision`). It identifies the manifests Flux applies. Flux reports it
  as `qa-document-api`'s `lastAppliedRevision`.

QA changes on two paths. Both write the bundle through `make go-svc-release-prepare`:

- **Image release.** A `main` push that changes Document build inputs runs
  `.github/workflows/go-release-svc.yml`. It builds and pushes the image, resolves its registry
  digest, then writes the bundle at that commit, so both revisions are equal.
- **Manifest-only promotion.** A reviewed pull request advances the configuration revision and
  keeps the published version, digest and runtime version. See
  [Promote a manifest-only QA change](#promote-a-manifest-only-qa-change).

### Observe QA

Read the stable API owner `qa-document-api` in the bundle:

- set `DEPLOY_IMAGE_SOURCE_REVISION` to its `insurance-hub.io/image-source-revision`;
- set `DEPLOY_SOURCE_REVISION` to its `insurance-hub.io/source-revision`;
- set `RELEASE_VERSION` to its `images[0].newTag`, and `DEPLOY_IMAGE_DIGEST` to its
  `images[0].digest`.

Status and the bounded verification fixture render the overlay at the configuration revision, as
Flux does, so the checkout must contain that commit:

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
export DEPLOY_IMAGE_REF="ghcr.io/igor-baiborodine/insurance-hub/document-api:$RELEASE_VERSION@$DEPLOY_IMAGE_DIGEST"
kubectl --context qa-insurance-hub -n flux-system get kustomization qa-document-api
make go-svc-deploy-status SVC_NAME=document
make go-svc-deploy-verify SVC_NAME=document
```

Stop if the selected context, namespaces, configuration revision, digest, Pod image ID, runtime
version, rendered inventory or legacy separation differs. In QA, never patch the workload or delete
a Job:

- **Failed initialization.** The Job is retained, `qa-document-api` keeps waiting and the previous
  Pod keeps serving. Inspect the Job's status and logs, correct the cause, increment the reviewed
  release attempt and publish a new bundle. Never point the stable API owner at an incomplete
  attempt.
- **Failed API reconciliation after successful initialization, or a failed promotion.** Prepare a
  reviewed pull request that restores `k8s/flux/qa/releases/document/release.yaml` to the last
  verified bundle, and run `make go-svc-deploy-check SVC_NAME=document` before publishing it.
  After Flux applies it, run [Observe QA](#observe-qa) with that bundle's revisions and digest.

```sh
kubectl --context qa-insurance-hub -n flux-system get kustomization qa-document-api -o yaml
kubectl --context qa-insurance-hub -n flux-system get kustomization | grep qa-document-init
kubectl --context qa-insurance-hub -n qa-svc get job -l app.kubernetes.io/name=document-init
```

Never restore Java. Suspending the shared owner and removing the exact Java
retirement candidate are allowed only inside the separately authorized bounded retirement sequence
above.

### Promote a manifest-only QA change

The [manifest-only promotion](../../docs/go-implementation/kubernetes-deployment.md#manifest-only-promotion) section of the Kubernetes deployment guide explains when this path applies, its
inputs, its stop conditions and its identity outcome. The commands below are this service's own.

Use this when a reviewed change merged to `main` touches only Document manifests or initialization
configuration, and the published image is still the intended executable. The promotion advances the configuration revision to the
later commit, and keeps the published version, digest and runtime version. No image is built.

Start from a clean checkout at the canonical commit that owns the desired manifests. Take
`images[0].newTag`, `images[0].digest` and `insurance-hub.io/image-source-revision` from
`qa-document-api` in `k8s/flux/qa/releases/document/release.yaml`. Its source GitRepository and
initialization owner must carry the same `insurance-hub.io/image-digest`. Then run the stop checks:

```sh
git fetch origin main
source_commit="$(git rev-parse 'origin/main^{commit}')"
test "$(git rev-parse 'HEAD^{commit}')" = "$source_commit"
test -z "$(git status --porcelain --untracked-files=no)"
image=ghcr.io/igor-baiborodine/insurance-hub/document-api
release_version='<images[0].newTag of qa-document-api>'
image_digest='<images[0].digest of qa-document-api>'
image_source='<insurance-hub.io/image-source-revision of qa-document-api>'
# The registry still resolves the published version to the pinned digest.
test "$(docker buildx imagetools inspect "$image:$release_version" \
  --format '{{json .Manifest.Digest}}' | tr -d '"')" = "$image_digest"
# The pinned image was built from the recorded image source.
test "$(docker buildx imagetools inspect "$image@$image_digest" \
  --format '{{index .Image.Config.Labels "org.opencontainers.image.revision"}}')" = "$image_source"
# No Document build input changed since the image source; such a change needs a release instead.
test -z "$(git diff --name-only "$image_source" "$source_commit" -- \
  services/document-service/Dockerfile services/document-service/.dockerignore \
  services/document-service/go.mod services/document-service/go.sum \
  services/document-service/cmd services/document-service/gen \
  services/document-service/internal \
  ':(exclude,glob)services/document-service/**/*_test.go' \
  ':(exclude)services/document-service/internal/testing' \
  ':(exclude)services/document-service/internal/postgres/sql')"
```

Stop if any check fails. Generate the bundle, then review it. Preparation reads the image's OCI
revision again, and stops before writing if it differs from `RELEASE_IMAGE_SOURCE_COMMIT`:

```sh
make go-svc-release-prepare \
  RELEASE_SERVICE=document RELEASE_TARGET=qa \
  RELEASE_REPOSITORY=igor-baiborodine/insurance-hub \
  RELEASE_VERSION="$release_version" \
  RELEASE_SOURCE_COMMIT="$source_commit" \
  RELEASE_IMAGE_SOURCE_COMMIT="$image_source" \
  RELEASE_IMAGE_DIGEST="$image_digest" \
  RELEASE_OUTPUT=/tmp/document-release-paths
git diff --check -- k8s/flux/qa/releases/document/release.yaml
git diff -- k8s/flux/qa/releases/document/release.yaml
make go-svc-deploy-check SVC_NAME=document
```

Require all of the following before proposing the bundle:

- the new GitRepository `spec.ref.commit` and every new `insurance-hub.io/source-revision` equal
  `source_commit`;
- every new `insurance-hub.io/image-source-revision` equals `image_source`;
- the initialization and API images keep `image_digest`, and the API image keeps
  `release_version` as its tag;
- the asset hashes match both migrations at `source_commit`;
- `DOCUMENT_SERVICE_VERSION` is `git-<first 12 hex of image_source>`;
- `qa-document-api` depends on the new initialization owner;
- the bundle holds only the new source, its initialization owner and `qa-document-api`.

Commit only the emitted bundle path through a reviewed pull request. Merging it is a separately
authorized QA activation. After Flux applies it, the new initialization Job reruns against the
existing QA database and reports `version=2` with no new migration. Then run
[Observe QA](#observe-qa) with
`DEPLOY_SOURCE_REVISION="$source_commit"` and `DEPLOY_IMAGE_SOURCE_REVISION="$image_source"`.
The digest and runtime version must be unchanged, and `qa-document-api` must report
`source_commit` as its `lastAppliedRevision`.

## Monitoring coordinates and guarded QA operation

The registered monitoring selection is environment `qa`, service `document`, context
`qa-insurance-hub` and namespace `qa-monitoring`. It renders PrometheusRule
`qa-document-service`, ConfigMap `qa-document-dashboard` and Grafana dashboard UID
`insurance-hub-document-service`. The application remains Deployment `qa-document-api` in
`qa-svc`, reconciled by `Kustomization/qa-document-api` in `flux-system`. Monitoring operations do
not transfer workload ownership away from Flux. The live verifier checks that owner, so it takes
the configuration revision of the release bundle (`DOCUMENT_RELEASE_REVISION`), which the
[observability runbook](observability-runbook.md) preflight reads from `qa-document-api`.

Validate the candidate without contacting QA before considering a live operation:

```sh
make monitoring-assets-check ENV_NAME=qa SVC_NAME=document
make test-monitoring ENV_NAME=qa SVC_NAME=document
make test-observability-backends OBSERVABILITY_SERVICE_DOMAIN=document
```

These owners validate source/rules, collected disposable Prometheus queries and actual disposable
Alloy-to-backend delivery respectively. They do not apply QA resources or establish live QA
behavior.

Immediately before any separately authorized QA monitoring write or live-signal acceptance,
perform a fresh read-only identity preflight. Read only the exact context/namespaces, the
`qa-document-api` configuration and applied revisions, Document Deployment/Pod/config/image identity, worker-enabled setting and
the two monitoring objects or their verified absence. Record full application image source,
semantic reference, registry digest,
Pod image ID, runtime `service.version`, Pod UID and full monitoring source revision. Do not read
Secret values. Partial, foreign, placeholder or mismatched state is a stop condition; repeat the
preflight after any source, image, configuration, Flux or monitoring-object change.

For a first installation, both monitoring objects must be absent. Run the selected-service
read-only pre-provision check before creating either one:

```sh
: "${DOCUMENT_RELEASE_REVISION:?set the configuration revision applied by qa-document-api}"
make verify-service-observability \
  ENV_NAME=qa \
  SVC_NAME=document \
  VERIFY_MODE=pre-provision \
  VERIFY_SOURCE_REVISION="$DOCUMENT_RELEASE_REVISION"
```

Render the exact objects, retain their hashes and request server admission without persistence:

```sh
export MONITORING_EVIDENCE_DIR="$(mktemp -d)"
make --no-print-directory -C k8s \
  prometheus-rules-render ENV_NAME=qa SVC_NAME=document \
  > "$MONITORING_EVIDENCE_DIR/candidate-rule.yaml"
make --no-print-directory -C k8s \
  grafana-dashboard-render ENV_NAME=qa SVC_NAME=document \
  > "$MONITORING_EVIDENCE_DIR/candidate-dashboard.yaml"
sha256sum \
  "$MONITORING_EVIDENCE_DIR/candidate-rule.yaml" \
  "$MONITORING_EVIDENCE_DIR/candidate-dashboard.yaml"
kubectl --context qa-insurance-hub -n qa-monitoring apply --dry-run=server \
  -f "$MONITORING_EVIDENCE_DIR/candidate-rule.yaml"
kubectl --context qa-insurance-hub -n qa-monitoring apply --dry-run=server \
  -f "$MONITORING_EVIDENCE_DIR/candidate-dashboard.yaml"
```

Confirm exact resource names, namespace, service/QA/Go filters, immutable dashboard setting,
30-second intervals and the legacy Pod exclusion. Rendering is source evidence; server dry-run is
admission evidence. Neither proves application, reconciliation or live delivery.

Every write requires authorization for the exact resources. When granted, apply only through the
guarded selected-service owners:

```sh
make -C k8s prometheus-rules-apply ENV_NAME=qa SVC_NAME=document
make -C k8s grafana-dashboard-apply ENV_NAME=qa SVC_NAME=document
```

Read back the PrometheusRule and ConfigMap, record their UIDs, and compare a fresh render with the
retained candidate. Inspect the active `insurance-hub-document-service` Prometheus group and the
Grafana dashboard by UID. Only then run the separately authorized read-only live verifier with the
configuration revision applied by `qa-document-api`:

```sh
make verify-service-observability \
  ENV_NAME=qa \
  SVC_NAME=document \
  VERIFY_MODE=enabled \
  VERIFY_SOURCE_REVISION="$DOCUMENT_RELEASE_REVISION"
```

`VERIFY_MODE=enabled` means the verifier expects OTel export and the final
`EVENT_WORKERS_ENABLED=true` state. It remains read-only and cannot enable the worker. Shared
generation evidence requires a separately authorized synthetic event.

Stop before or after a monitoring operation for an unexpected context, namespace, Flux/source,
application identity, worker mode, resource name/UID/source, mutable dashboard, missing signal,
unexplained alert, sensitive query or incomplete cleanup. Preserve the first failure and the
sanitized identities before retrying. Do not weaken filters or thresholds to make the check pass.

Application recovery and monitoring restoration are different procedures:

- restore the QA workload only through a reviewed release/source change and Flux reconciliation;
  never patch, scale or directly apply the Deployment;
- restore monitoring from a captured accepted source through the same guarded selected-service
  owners, after verifying the captured resource UIDs still match, under separate restore
  authorization;
- for a proven first installation, removal needs separate authorization for only
  `qa-document-service` and `qa-document-dashboard`, followed by exact absence and shared-stack
  health checks.

Cleanup owns only the attempt's private evidence directory and local verifier processes. Do not
delete shared monitoring releases/PVCs, workload or Java resources, dependency data, Kafka
progress, Dashboard assets or another service's monitoring objects. Retain source/base/head,
render hashes, admission/application/read-back results, UIDs, application/Flux identities, bounded
signal results, restoration and owned cleanup. Keep source, disposable and live evidence distinct
and retain no credentials, event bodies, policy/customer values, object keys, PDF bytes or raw
dependency errors. The companion observability runbook contains the complete identity capture and
investigation sequence.

## Explicit database, writer and template administration

The administrative executable and resource tooling are separate from API startup. Lookup uses the
restricted reader identities only; the final Go worker uses the separate writer identities and
owns ordinary registration after the authorized handover.
`document` owns both fresh and adopted tables/sequences/history. `go_document_migrator` is a
NOINHERIT login that explicitly assumes `document`; `go_document_reader` has SELECT only.
`go_document_writer` has INSERT plus sequence USAGE and no read, update, delete, DDL or owner
membership. `resource-ensure` sets `statement_timeout = '3s'` on the reader and the writer. The
value sits above `DB_QUERY_TIMEOUT` (`2s`), so the service's own bound fires first, and below
`REQUEST_TIMEOUT` (`4s`); the migrator stays bounded by the Job deadline. `resource-inspect`
reports both role values as `postgres.statementTimeouts`, and `resource-verify` requires them on
the roles and in a reader and a writer session, and requires the server to cancel a statement
that outlasts them (SQLSTATE 57014). Rerun `resource-ensure` on an existing target to apply a
changed value; it keeps the credentials. MinIO uses separate `document-reader` and `document-writer` identities. The writer is
limited to PutObject, AbortMultipartUpload and ListMultipartUploadParts on `policies/*`. This same
explicit interface creates the fixed jsreport `POLICY` Handlebars/chrome-pdf template only when it
is absent; any existing content, engine or recipe difference blocks without replacement.

Use an independently verified administrative runner with Kubernetes access, psql and mc. As with
Dashboard administration, the owner reads the exact platform administrator Secret from Kubernetes
only in process memory, supplies the credential to the child process environment rather than
arguments, and sends owned workload Secret values through Kubernetes API stdin. It owns a
loopback-only Kubernetes port-forward to the enrolled MinIO Service and uses mc's exact `--resolve`
mapping to retain TLS hostname verification; direct host resolution or reachability to cluster DNS
is not required. It reads QA public trust from the target namespace's exact `kube-root-ca.crt`
ConfigMap into a private temporary mc directory and removes that directory after the operation. Do
not supply a separate mc configuration or use `MC_INSECURE`. The tools validate the selected Tenant
configuration Secret and selected/running accepted MinIO digest before resource setup. A changed
image or administrator source needs a new security disposition first.

The target is selected explicitly. The environment, context and namespaces must equal the
service catalog before any cluster contact; the CNPG cluster and host, the MinIO tenant and
endpoint, the JSReport Service and the Kafka CA source come from the catalog only. For local-dev:

```sh
export DOCUMENT_RESOURCE_ENV=local-dev
export DOCUMENT_RESOURCE_CONTEXT=kind-local-dev-insurance-hub
export DOCUMENT_RESOURCE_DATA_NS=local-dev-all
export DOCUMENT_RESOURCE_SVC_NS=local-dev-all
make -C services/document-service resource-inspect
```

For QA, use the same interface with every coordinate changed together:

```sh
export DOCUMENT_RESOURCE_ENV=qa
export DOCUMENT_RESOURCE_CONTEXT=qa-insurance-hub
export DOCUMENT_RESOURCE_DATA_NS=qa-data
export DOCUMENT_RESOURCE_SVC_NS=qa-svc
make -C services/document-service resource-inspect
```

Inspection reports bounded catalog/resource state without creating roles, schema, buckets or
Secrets. Ensure requires separately authorized resource mutation and the exact confirmation:

```sh
export DOCUMENT_RESOURCE_CONFIRM="ensure-${DOCUMENT_RESOURCE_ENV}-document-resources"
make -C services/document-service resource-ensure
unset DOCUMENT_RESOURCE_CONFIRM
```

Ensure validates the owned boundary before writes, enrolls the CNPG UID and a stable instance UUID,
creates only absent PostgreSQL reader/migrator/writer, MinIO read/write and jsreport template
resources, and preserves existing
credentials. It removes inherited PUBLIC database/schema access only after checking consumers;
Java's `document` ownership remains usable. In the dedicated Document CNPG cluster, it also
revokes PUBLIC CONNECT on the `postgres` and `template1` maintenance databases so service logins
cannot enter them. A foreign database, maintenance owner or unknown login blocks this operation;
no other service's database cluster is modified. No seed, rotation, revoke or reset is provided.
It creates the following environment-prefixed Secrets in the selected service namespace:

| Secret suffix after environment prefix | Contents and purpose |
| --- | --- |
| `document-postgres-admin-target` | `target.json`: protected environment/context/namespaces/database/host/cluster UID/instance UUID enrollment, mounted only by the initialization Job |
| `document-postgres-reader-creds` | `database-url`, `ca.crt`: verify-full read login and public CNPG trust |
| `document-postgres-migrator-creds` | `database-url`, `ca.crt`: administrative login and trust, mounted only by the initialization Job |
| `document-postgres-writer-creds` | `database-url`, `ca.crt`: verify-full INSERT/sequence-USAGE login for generation only |
| `document-minio-reader-creds` | `access-key`, `secret-key`, `endpoint`, `ca.crt`: separate read identity and QA public trust (empty CA for accepted local-dev HTTP) |
| `document-minio-writer-creds` | `access-key`, `secret-key`, `endpoint`, `ca.crt`: separate `policies/*` upload identity and the same explicit trust |

Pending Secrets are created before external credential/resource creation and retained if setup is
interrupted. Rerun against the same verified target: existing private credentials are reused,
missing roles/resources and policy binding can be completed, and no password is silently rotated.
Secret creation is atomic; a concurrent or conflicting writer fails rather than overwriting it.
A role/user without its recoverable owned Secret, a mismatched credential/CA/enrollment, or foreign
policy/ownership blocks setup. Inspect the protected state and resolve its provenance; do not
retry by deleting resources or generating replacement credentials. Unexpected/ambiguous outcomes
must be inspected before rerunning.

### Fresh schema initialization and compatible adoption

The release initialization Job migrates the schema with the enrollment and migrator Secrets:
`<environment>-document-postgres-admin-target` and `<environment>-document-postgres-migrator-creds`,
each mounted read-only under `/etc/document-admin`. `resource-inspect` reports the migration
history read-only as `postgres.historyState`: `uninitialized`, `pending`, `version=1` or
`version=2`.

For a fresh installation, infrastructure and resource ensure must already exist. The first
deployment's `<environment>-document-init-<release>-a<attempt>` Job creates the accepted nullable
bytea/policy-number table and increment-1 sequence as `document`, records Goose versions 1 and 2,
grants reader SELECT, and grants the separate writer INSERT plus sequence USAGE before the API
rolls. `resource-inspect` then reports `version=2`.

For populated compatible storage without history, the same Job adopts it. It validates the complete
table/column/constraint/index/owner, sequence shape/progress and history before Goose can write.
Under the bounded Document advisory lock, adoption briefly holds a table lock against concurrent
inserts for sequence safety validation. The migrator never calls nextval/setval on that sequence;
it checks safety against existing IDs rather than computing a replacement position from them.
Compatible data, duplicates, IDs, bytes and sequence progress are preserved; partial/foreign schema,
unsafe/exhausted sequence and history drift fail the Job. On a migrated schema the Job is a no-op
that restores the reader grants and reports `version=2`. Writer object grants remain owned by the
immutable version-2 migration. Applied SQL is immutable; use forward migrations for later changes.
No down/reset, reseeding or ownership transfer exists.

A refused Job changes nothing. A failed first migration may leave Goose's `pending` history, which
the next attempt continues. A failed Job is retained and stops the deployment, so the previous Pod
keeps serving. Read the retained Job's logs, fix the reported cause and redeploy; never repair
history by hand. All three PostgreSQL Secrets and the enrollment must exist before a QA release
merges.

The Job passes the catalog's migration timeout (120s, at most 180s) under a 300 s deadline with
`backoffLimit: 0`. Advisory acquisition is bounded at 30s, connection setup at 5s and lock/session
queries are bounded. Cleanup has a separate 5s budget. Private input validation happens before a
connection. Errors expose safe classifications rather than credentials, SQL or raw dependency
errors.

### Verification and focused disposable smoke

Before the initialization Job, verification checks the logins and the owner-role assumption but
not the tables. After it, verification accepts an empty metadata table and tests actual reader and
writer logins, required grants, owner-role assumption and SQLSTATE 42501 denials. PostgreSQL forbidden-operation
probes always roll back and never call nextval; unexpected privileges fail verification. MinIO
verification authenticates the separate read identity, checks the exact policy and private bucket,
and requires an independently provisioned synthetic object `2026/02/SYN-362.pdf` with bytes
`%PDF-362`. Its creation on any shared target requires separately authorized fixture scope.
No customer object is selected for this probe. Verification downloads only that eight-byte fixture
to a private disposable file, then checks denied unrelated-bucket/admin reads without issuing
object writes/deletes. Writer verification uploads one fixed administration probe through the
writer identity, checks it through the administrator and removes it through the administrator;
writer read/list/delete/admin and unrelated-resource requests must be real authorization denials.
The jsreport definition must remain exactly 183 bytes with SHA-256
`2074d32d049fb12d4d3cbacb9f47d27cfcc133ae5ac7ac37f4f8c434ba13db4d`.

```sh
export DOCUMENT_RESOURCE_PROBE_KEY=2026/02/SYN-362.pdf
make -C services/document-service resource-verify
unset DOCUMENT_RESOURCE_PROBE_KEY
```

Use the focused owners before live operations; no target coordinates or live credentials are used:

```sh
make -C services/document-service resource-test-fast
make -C services/document-service test-administration
make -C services/document-service resource-test-integration
```

Disposable integration requires Docker, OpenSSL and psql. PDF text extraction uses the pinned
Poppler image through a network-disabled, read-only disposable container. The complete
`resource-test-integration` suite additionally requires host `mc`; the lookup selected by
`test-integration` and `image-check` instead uses the pinned containerized MinIO client. Missing
pinned PostgreSQL, Chainguard MinIO, MinIO-client, JSReport, Kafka and Poppler images are pulled by
digest.
The suite creates uniquely named/labeled local containers, temporary PostgreSQL storage and private
synthetic TLS/credential files; cleanup removes only those containers/files. It proves fresh
Java-independent setup, compatible adoption/replay, byte/ID/sequence preservation, subsequent safe
ID allocation, schema/history/target rejection, bounded contention, TLS hostname rejection and
actual PostgreSQL/MinIO read and denied-write/admin behavior. It is not evidence of deployed
permissions, QA CA distribution or live network policy. Retain bounded logs in the operation's
private evidence directory when recording a delivery result; do not copy temporary credentials or
database contents.
