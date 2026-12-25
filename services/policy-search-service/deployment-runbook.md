<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Policy Search Go deployment runbook](#policy-search-go-deployment-runbook)
  - [Ownership and exposure](#ownership-and-exposure)
  - [Repository validation](#repository-validation)
  - [Select the environment and target](#select-the-environment-and-target)
  - [Provision and verify dependency resources](#provision-and-verify-dependency-resources)
  - [Deploy or reconcile the release](#deploy-or-reconcile-the-release)
    - [Promote a manifest-only QA change](#promote-a-manifest-only-qa-change)
  - [Verify the selected deployment](#verify-the-selected-deployment)
  - [Diagnostics and stop conditions](#diagnostics-and-stop-conditions)
  - [Rollback and restoration](#rollback-and-restoration)
  - [Evidence checklist](#evidence-checklist)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Policy Search Go deployment runbook

This runbook owns Policy Search dependency provisioning, release verification, diagnostics,
application rollback and resource retirement for QA and local-dev. QA supplies the concrete
examples because it is the shared acceptance environment. Each environment-sensitive section
explains the local-dev substitution, including direct deployment without Flux. Use the
[observability runbook](observability-runbook.md) for QA monitoring validation, rule/dashboard
provisioning, Grafana investigation and monitoring rollback. Run commands from the repository root.

The exact index, topic, group and confirmation identifiers in this document are source-owned
runtime coordinates and must not be substituted ad hoc.

## Ownership and exposure

The Go owner creates only
`<environment>-policy-search-api`, its business and management Services, ConfigMap and
NetworkPolicy. The service administration owner manages the `policy-views` index with the accepted
mapping,
`go_policy_search_reader`,
`go_policy_search_writer` and their workload trust Secrets. Ordinary setup reuses the stored
credentials and never rotates active credentials implicitly. The
owner never copies test documents, resets offsets, changes topics/group, deletes service
state or retires Java. It accepts compatible populated state and stops on incompatible mapping,
aliases or access before mutation.

QA is owned by Policy Search's release bundle, `k8s/flux/qa/releases/policy-search/release.yaml`,
which the `flux-system` Kustomization applies. The bundle holds one GitRepository pinned to a full
commit and the stable `qa-policy-search-api` owner for `./k8s/overlays/qa/svc/policy-search`, with
the image pinned as `<registry>:<version>@<digest>`. Merging a change to `main` does not change QA;
only a new bundle does. Every bundle document records two revisions:

- **Image source revision** (`insurance-hub.io/image-source-revision`, the image's OCI revision).
  It identifies the executable. `POLICY_SEARCH_SERVICE_VERSION`, and so `SERVICE_VERSION`, the
  version labels and the telemetry `service.version`, is always
  `git-<first 12 hex of the image source>`.
- **Configuration revision** (GitRepository `spec.ref.commit` and
  `insurance-hub.io/source-revision`). It identifies the manifests Flux applies. Flux reports it
  as `qa-policy-search-api`'s `lastAppliedRevision`.

Business ports are reachable only from the exact legacy agent-portal gateway identity in the
selected service namespace. No Pod identity is admitted to management port 8081; kubelet probe
traffic follows Kubernetes node-origin semantics, and deployment verification uses a bounded local
port-forward. Egress permits cluster DNS and the selected environment's ECK Elasticsearch service.
When event workers are enabled, it also permits the selected Kafka bootstrap service. QA adds
OTLP/gRPC egress to the selected Alloy Pods in `qa-monitoring`; local-dev telemetry is disabled and
has no collector dependency.

The legacy agent-portal gateway Pod carries the business-client label. The active QA configuration
routes Policy Search queries to the Go business Service while preserving the existing Java HTTP
edge and HTTP-to-RPC translation. Its full name, instance, component, environment and capability
labels grant the required NetworkPolicy admission; local-dev continues inheriting its Java Policy
Search route.

The active QA and local-dev renders select the canonical `policy-views` index, canonical topics
`policy-registered` and `policy-terminated`, group `policy-search-service`, reader/writer
identities and trust mounts. Event workers and Kafka egress are part of this ordinary steady state.
The retained Java Deployment remains at zero replicas and does not own the canonical consumer.

## Repository validation

Run the non-mutating owners before proposing a release:

```sh
make go-svc-image-check SVC_NAME=policy-search
make go-svc-deploy-check SVC_NAME=policy-search
make go-svc-deploy-test-tooling SVC_NAME=policy-search
make go-svc-deploy-test SVC_NAME=policy-search
make go-svc-release-test
make go-svc-dispatch-test
```

`deploy-check` renders local-dev and QA and checks workload security, resources, probes, runtime
budgets, exact Secret/trust references, service exposure, telemetry and NetworkPolicy. The
disposable deployment test verifies the Elasticsearch reader and writer permission boundaries,
TLS Kafka integration, query and event behavior, readiness recovery, restart and restoration in an
isolated Kind namespace. Rendering, fake adapters and disposable tests do not prove QA admission,
Flux reconciliation or signal delivery.

## Select the environment and target

For QA, use a clean checkout of `main` that contains the bundle's configuration revision. Read
the stable API owner `qa-policy-search-api` in the bundle:

- set `DEPLOY_IMAGE_SOURCE_REVISION` to its `insurance-hub.io/image-source-revision`;
- set `DEPLOY_SOURCE_REVISION` to its `insurance-hub.io/source-revision`;
- set `RELEASE_VERSION` to its `images[0].newTag`, and `DEPLOY_IMAGE_DIGEST` to its
  `images[0].digest`.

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
export DEPLOY_IMAGE_REF="ghcr.io/igor-baiborodine/insurance-hub/policy-search-api:$RELEASE_VERSION@$DEPLOY_IMAGE_DIGEST"

test -z "$(git status --porcelain)"
test "$(kubectl config current-context)" = "$DEPLOY_CONTEXT"
git cat-file -e "$DEPLOY_SOURCE_REVISION^{commit}"
```

Status and verification render the overlay at the configuration revision, as Flux does. The
deployment owners reject missing or different coordinates, a bundle whose revisions or image
differ from these values, a running Pod whose `imageID` differs from `DEPLOY_IMAGE_DIGEST`, and a
target outside the service catalog.

Before any mutation, capture the current GitRepository and Kustomization revisions, Deployment
generation, image tag/digest/ID, ConfigMap identity, Pod UIDs and ready replicas:

```sh
kubectl --context "$DEPLOY_CONTEXT" -n flux-system get \
  kustomization/qa-policy-search-api
kubectl --context "$DEPLOY_CONTEXT" -n "$DEPLOY_SVC_NS" get \
  deployment/qa-policy-search-api -o json
```

For QA, stop if the checkout lacks the configuration revision, `qa-policy-search-api` is not
Ready at it, the current workload identity is unknown, dependencies are unhealthy, or rollback coordinates
have not been recorded.

For local-dev, select the Kind context and the shared `local-dev-all` namespace, build from the
current source, and use the source-derived local image identity:

```sh
make go-svc-image-check SVC_NAME=policy-search

export DEPLOY_ENV=local-dev
export DEPLOY_CONTEXT=kind-local-dev-insurance-hub
export DEPLOY_SVC_NS=local-dev-all
export DEPLOY_DATA_NS=local-dev-all
export DEPLOY_IMAGE_REF="insurance-hub-policy-search-api:1.0.0-local.$(git rev-parse --short=12 HEAD)"
unset DEPLOY_SOURCE_REVISION DEPLOY_IMAGE_DIGEST

test "$(kubectl config current-context)" = "$DEPLOY_CONTEXT"
```

Local-dev has no Flux source or Kustomization to inspect. Capture
`Deployment/local-dev-policy-search-api`, its current image and Pod identities directly. The owner
requires the local image's OCI source revision to match the `1.0.0-local.<12-hex>` tag and injects
the corresponding `git-<12-hex>` service version. It rejects a checked-in zero tag or a target that
does not match these explicit local-dev coordinates.

## Provision and verify dependency resources

Provisioning is separate from normal deployment checks and application startup. It reads
administrative inputs only through their owning Kubernetes resources. Credentials stay in process
memory and must not appear in commands or evidence. For QA, provision and verify required
dependency resources before merging configuration that references their workload-owned Secrets.
For local-dev, provision them before a direct rollout.
Kubernetes requires each referenced Secret to exist before an enabled worker first consumes an
event.

Prepare the service state only after the target decision is synchronized. The administration
takes its own target inputs, set here from the selected environment. Each one must equal the
service catalog before any cluster contact; the Elasticsearch and Kafka coordinates come from the
catalog only. Inspection is read-only. Setup requires its exact confirmation, preserves a
compatible populated index and existing credentials, creates only missing resources, and rejects
mapping, alias, access or trust drift:

```sh
export POLICY_SEARCH_RESOURCE_ENV="$DEPLOY_ENV" POLICY_SEARCH_RESOURCE_CONTEXT="$DEPLOY_CONTEXT" \
  POLICY_SEARCH_RESOURCE_SVC_NS="$DEPLOY_SVC_NS" POLICY_SEARCH_RESOURCE_DATA_NS="$DEPLOY_DATA_NS"
make -C services/policy-search-service resource-inspect
export POLICY_SEARCH_RESOURCE_CONFIRM="ensure-$POLICY_SEARCH_RESOURCE_ENV-policy-search-resources"
make -C services/policy-search-service resource-ensure
unset POLICY_SEARCH_RESOURCE_CONFIRM
make -C services/policy-search-service resource-verify
```

The setup operation creates no Kafka topic or group and changes no gateway route. It prepares the
reader and writer credential Secrets
`<environment>-policy-search-elasticsearch-{reader,writer}-creds` and the trust Secrets
`<environment>-policy-search-{elasticsearch,kafka}-ca`; local-dev has no Elasticsearch trust
Secret.
Do not run it against QA without the separately authorized concrete operation proposal.

## Deploy or reconcile the release

QA changes on two paths. Both write the bundle through `make go-svc-release-prepare`:

- **Image release.** A `main` push that changes Policy Search build inputs runs the Go Service
  Release. It publishes
  `ghcr.io/igor-baiborodine/insurance-hub/policy-search-api:<semantic-version>`, then writes the
  bundle at that commit, so both revisions are equal.
- **Manifest-only promotion.** A reviewed pull request advances the configuration revision and
  keeps the published version, digest and runtime version. See
  [Promote a manifest-only QA change](#promote-a-manifest-only-qa-change).

Review the rendered Deployment, ConfigMap, Services and NetworkPolicy together with their
canonical dependencies. Merging the bundle is the QA activation. Direct image load, deployment and
stop operations reject QA. Do not patch the live Deployment, selectors, ConfigMap, NetworkPolicy or
image tag. Do not add an initialization owner.

Observe the owning reconciliation:

```sh
kubectl --context "$DEPLOY_CONTEXT" -n flux-system get \
  kustomization/qa-policy-search-api -o wide
kubectl --context "$DEPLOY_CONTEXT" -n "$DEPLOY_SVC_NS" rollout status \
  deployment/qa-policy-search-api --timeout=180s
```

Require `qa-policy-search-api` to be Ready with `DEPLOY_SOURCE_REVISION` as its
`lastAppliedRevision`. An ambiguous or interrupted reconciliation must be inspected before
retrying or starting recovery.

The Deployment uses the `Recreate` strategy: the old Pod stops and leaves the
`policy-search-service` group before the new Pod starts, and search requests fail until the new
Pod is ready. At startup the service refuses to join while the group has an active member; it
exits with `service failed`, whose error carries the fixed reason `group is not inactive`. Repeated
refusals mean that another instance still consumes with the group. Find and stop that instance;
do not delete the group or reset its offsets.

Local-dev does not use Flux. The guarded direct owner renders the selected overlay, verifies the
current target resources, performs a server-side dry run, loads the exact image
into Kind, applies only the Go resources and verifies the rollout:

```sh
make go-svc-deploy-preflight SVC_NAME=policy-search
make go-svc-image-load SVC_NAME=policy-search
make go-svc-deploy SVC_NAME=policy-search
make go-svc-deploy-status SVC_NAME=policy-search
make go-svc-deploy-verify SVC_NAME=policy-search
```

For a local-dev replacement, capture the running image before preflight and keep it declared until
the new image is applied:

```sh
export DEPLOY_PREVIOUS_IMAGE_REF="$(kubectl --context "$DEPLOY_CONTEXT" \
  -n "$DEPLOY_SVC_NS" get deployment/local-dev-policy-search-api \
  -o jsonpath='{.spec.template.spec.containers[0].image}')"
make go-svc-deploy-preflight SVC_NAME=policy-search
make go-svc-image-load SVC_NAME=policy-search
make go-svc-deploy SVC_NAME=policy-search
unset DEPLOY_PREVIOUS_IMAGE_REF
make go-svc-deploy-verify SVC_NAME=policy-search
```

The ordinary render already includes canonical query and event configuration. Its canonical
reader/writer and CA Secrets must exist before apply or Flux reconciliation. There is no deployment
mode variable: a source revision owns the index, identities, workers, topics, trust and egress as
one reviewed state.

### Promote a manifest-only QA change

The [manifest-only promotion](../../docs/go-implementation/kubernetes-deployment.md#manifest-only-promotion) section of the Kubernetes deployment guide explains when this path applies, its
inputs, its stop conditions and its identity outcome. The commands below are this service's own.

Use this when a reviewed change merged to `main` touches only Policy Search manifests, and the
published image is still the intended executable. The promotion advances the configuration revision
to the later commit, and keeps the published version, digest and runtime version. No image is
built. Its canonical reader/writer and CA Secrets must exist first.

Start from a clean checkout at the canonical commit that owns the desired manifests. Take
`images[0].newTag`, `images[0].digest` and `insurance-hub.io/image-source-revision` from
`qa-policy-search-api` in `k8s/flux/qa/releases/policy-search/release.yaml`. Then run the stop
checks:

```sh
git fetch origin main
source_commit="$(git rev-parse 'origin/main^{commit}')"
test "$(git rev-parse 'HEAD^{commit}')" = "$source_commit"
test -z "$(git status --porcelain --untracked-files=no)"
image=ghcr.io/igor-baiborodine/insurance-hub/policy-search-api
release_version='<images[0].newTag of qa-policy-search-api>'
image_digest='<images[0].digest of qa-policy-search-api>'
image_source='<insurance-hub.io/image-source-revision of qa-policy-search-api>'
# The registry still resolves the published version to the pinned digest.
test "$(docker buildx imagetools inspect "$image:$release_version" \
  --format '{{json .Manifest.Digest}}' | tr -d '"')" = "$image_digest"
# The pinned image was built from the recorded image source.
test "$(docker buildx imagetools inspect "$image@$image_digest" \
  --format '{{index .Image.Config.Labels "org.opencontainers.image.revision"}}')" = "$image_source"
# No Policy Search build input changed since the image source; such a change needs a release.
test -z "$(git diff --name-only "$image_source" "$source_commit" -- \
  services/policy-search-service/Dockerfile services/policy-search-service/.dockerignore \
  services/policy-search-service/go.mod services/policy-search-service/go.sum \
  services/policy-search-service/cmd services/policy-search-service/gen \
  services/policy-search-service/internal \
  ':(exclude,glob)services/policy-search-service/**/*_test.go' \
  ':(exclude)services/policy-search-service/internal/testing')"
```

Stop if any check fails. Generate the bundle, then review it. Preparation reads the image's OCI
revision again, and stops before writing if it differs from `RELEASE_IMAGE_SOURCE_COMMIT`:

```sh
make go-svc-release-prepare \
  RELEASE_SERVICE=policy-search RELEASE_TARGET=qa \
  RELEASE_REPOSITORY=igor-baiborodine/insurance-hub \
  RELEASE_VERSION="$release_version" \
  RELEASE_SOURCE_COMMIT="$source_commit" \
  RELEASE_IMAGE_SOURCE_COMMIT="$image_source" \
  RELEASE_IMAGE_DIGEST="$image_digest" \
  RELEASE_OUTPUT=/tmp/policy-search-release-paths
git diff --check -- k8s/flux/qa/releases/policy-search/release.yaml
git diff -- k8s/flux/qa/releases/policy-search/release.yaml
make go-svc-deploy-check SVC_NAME=policy-search
```

Require all of the following before proposing the bundle:

- the bundle holds exactly one GitRepository and `qa-policy-search-api`, with no `dependsOn`;
- the GitRepository `spec.ref.commit` and every `insurance-hub.io/source-revision` equal
  `source_commit`;
- every `insurance-hub.io/image-source-revision` equals `image_source`;
- the image keeps `image_digest`, with `release_version` as its tag;
- `POLICY_SEARCH_SERVICE_VERSION` is `git-<first 12 hex of image_source>`.

Commit only the emitted bundle path through a reviewed pull request. Merging it is a separately
authorized QA activation. After Flux applies it, run
[Verify the selected deployment](#verify-the-selected-deployment) with
`DEPLOY_SOURCE_REVISION="$source_commit"` and `DEPLOY_IMAGE_SOURCE_REVISION="$image_source"`. The
digest and runtime version must be unchanged, and `qa-policy-search-api` must report
`source_commit` as its `lastAppliedRevision`.

## Verify the selected deployment

Run the catalog-selected status and verification owners with the selected environment variables
still exported. QA requires the bundle values and `DEPLOY_IMAGE_REF`; local-dev requires its image
reference:

```sh
make go-svc-deploy-status SVC_NAME=policy-search
make go-svc-deploy-verify SVC_NAME=policy-search
make -C services/policy-search-service resource-verify
```

Status and verification check exact live inventory, source/image identity, private exposure,
health, reader and writer boundaries, event configuration and a synthetic query through the
business Service. The query must return a well-formed response. On a new index it may be empty:
the service omits an empty result list, so it answers `{}`. The disposable smoke seeds its own
documents and requires a match.

Deployment verification reaches business and management Services through bounded local
port-forwards. The disposable smoke retains unlabeled Pod checks for default-deny behavior on ports
8080 and 8081; steady-state manifests contain no synthetic probe identities.

For QA, use the [observability runbook](observability-runbook.md) to verify Alloy delivery,
dashboard data, alert state and safe log/trace correlation for the same source, image and Pod
identities. Local-dev has telemetry disabled by default; use the module's owned loopback telemetry
tests for source behavior and deployment health/readiness for the local cluster. Do not treat a
local-dev deployment as QA observability evidence.

## Diagnostics and stop conditions

Inspect only the selected resources:

```sh
kubectl --context "$DEPLOY_CONTEXT" -n "$DEPLOY_SVC_NS" \
  get deployment,service,configmap,networkpolicy,pod \
  -l app.kubernetes.io/name=policy-search-api -o wide
kubectl --context "$DEPLOY_CONTEXT" -n "$DEPLOY_SVC_NS" \
  logs deployment/"${DEPLOY_ENV}-policy-search-api" --tail=200
kubectl --context "$DEPLOY_CONTEXT" -n "$DEPLOY_SVC_NS" \
  describe deployment/"${DEPLOY_ENV}-policy-search-api"
kubectl --context "$DEPLOY_CONTEXT" -n "$DEPLOY_DATA_NS" \
  get kafkatopic policy-registered policy-terminated
```

Safe worker messages are `policy event completed`, `malformed policy event skipped`,
`policy event projection failed`, `policy event offset commit failed`,
`policy event fetch failed`, `kafka offset reset to earliest` and `kafka data loss detected`. Do not record payloads,
queries, policy/customer values, credentials, Secret data or arbitrary raw errors.

The `policy-search-service` group needs no prepared progress. Without a committed position, with
one below the log start, or with one beyond the log end that carries no leader epoch, each worker
starts from the earliest retained offset and logs one fixed `kafka offset reset to earliest`
warning for a reset. Replayed events replace the same documents. Do not initialize, reset or skip
Kafka progress manually.

Each worker commits a record only after it is projected, or after it is skipped as a record that
cannot be decoded, such as invalid JSON, a missing policy or policy number, or an invalid date.
A failed projection or offset commit is retried up to three times, after 1 s, 2 s and 4 s; the
process keeps running and logs `policy event projection failed` or `policy event offset commit
failed` for each failed attempt. A record whose projection still fails is committed with the
`exhausted` outcome and one fixed `policy event skipped after retries` error; repair that policy
view from Policy. Replacement under the policy-number document ID makes a repeated projection safe.
Resolve the Elasticsearch or Kafka condition rather than skipping the offset by hand.
Skipped records are not kept elsewhere; repair a skipped policy from Policy, the system of record.

When the client detects a log truncation, for example after an unclean leader election, it resumes
where the log diverged and the worker logs one fixed `kafka data loss detected` warning and keeps
running. Records below that point were already projected; the truncated records cannot be
recovered from Kafka. Treat the warning as a data-loss incident: compare the policies registered
and terminated in Policy for the affected window with the `policy-views` documents, and do not
reset or skip offsets to compensate.

Stop when source, image, Pod, dependency, Secret/trust, selector or exposure
differs from the reviewed state. In QA, also stop on digest or Flux drift. In local-dev, stop when
the loaded image revision or declared predecessor differs. Loss of Elasticsearch or the exact index
makes readiness fail while liveness remains process-only. Collector failure may emit only the
shared rate-limited diagnostic and does not relax worker readiness or dependency trust. Do not
disable NetworkPolicy, reset consumer offsets or substitute a mutable image tag to
bypass a failure.

## Rollback and restoration

Rollback is a reviewed pull request that reverts
`k8s/flux/qa/releases/policy-search/release.yaml` to the verified predecessor bundle. Identify the
compatible predecessor's image source, configuration revision, semantic image tag and immutable
digest before changing Git. The reviewed predecessor must carry its index, identities, workers, topics,
trust and egress as one source-owned state. Preserve the index, topics, group offsets,
documents and credentials.

After the rollback bundle reconciles, set the [QA values](#select-the-environment-and-target) from
that predecessor bundle and repeat status and deployment verification. Confirm query, event and
health checks pass and the ordinary consumer group retains progress.

Restore the candidate through a second reviewed bundle revision. Reset the exported values to the
restored candidate bundle, wait for exact Flux reconciliation, then repeat all QA verification and
observability checks. Image-only rollback or a live patch does not prove the return path. Record
both revisions, both image digests and the resource identities before and after each transition.

Local-dev rollback uses the same direct owner instead of Git/Flux. Set `DEPLOY_IMAGE_REF` to the
compatible predecessor, declare the currently running candidate through
`DEPLOY_PREVIOUS_IMAGE_REF`, then run preflight, image load, deploy and verification. Restore by
reversing those two image values and repeating the sequence. For a first-install
removal/redeployment check, `make go-svc-stop
SVC_NAME=policy-search` scales only the local Go Deployment to zero; rerun the guarded deploy and
verification sequence to restore it. Direct stop is rejected for QA.

## Evidence checklist

Record sanitized evidence in the operation's approved evidence location:

- UTC start/end, operator, exact command and result;
- full source SHA, desired and running image identities and, for QA, the image source,
  configuration and applied revisions, semantic image tag and immutable digest;
- Deployment generation, ConfigMap identity, Pod UIDs, ready replicas and worker state;
- query/event resource identities and least-privilege verification results;
- private reachability, health and query/event outcome;
- rollback predecessor, restored candidate, both reconciliation results and cleanup state; and
- limitations, failed or blocked checks and the acceptance outcome each record supports.

Exclude credentials, tokens, Secret YAML, credential-bearing URLs, raw queries, policy/event
payloads and arbitrary errors. Repository, disposable, Flux and live QA evidence remain distinct;
one does not imply another.
