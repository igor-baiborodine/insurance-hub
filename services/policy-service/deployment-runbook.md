<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Policy deployment](#policy-deployment)
  - [Candidate checks](#candidate-checks)
  - [Direct local-dev](#direct-local-dev)
  - [Flux-owned QA](#flux-owned-qa)
    - [Observe QA](#observe-qa)
    - [Promote a manifest-only QA change](#promote-a-manifest-only-qa-change)
  - [Private smoke and recovery](#private-smoke-and-recovery)
  - [Provider access](#provider-access)
  - [Kafka producer access](#kafka-producer-access)
  - [PostgreSQL storage](#postgresql-storage)
    - [Target selection](#target-selection)
    - [Fresh installation order](#fresh-installation-order)
    - [Access contract](#access-contract)
    - [Migration qualification](#migration-qualification)
    - [Refusals and retry](#refusals-and-retry)
    - [Post-qualification disposition](#post-qualification-disposition)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Policy deployment

Use catalog key `policy`. The Go workload is `<environment>-policy-api`, selected by
`app.kubernetes.io/name=policy-api`; other Policy workloads keep their own selectors. The workload
uses Pod-reachable business HTTP, loopback-only gRPC and Pod port 8081 for kubelet health. Its
business ClusterIP Service exposes only HTTP 80 to the exact gateway identity selected by the
environment NetworkPolicy; `<environment>-policy-api-management` exposes management 8081 for
verification and observability and admits no Pod ingress. The Deployment is configured from the
generated `<environment>-policy-config-<hash>` ConfigMap, so a configuration change rolls the Pod.
It rolls out with `RollingUpdate` (surge 1, unavailable 0): the outbox publisher locks intents
with `FOR UPDATE SKIP LOCKED` and keeps a policy's later intent ineligible while an earlier one is
pending, so overlapping Pods keep per-policy order. Operators use loopback-bound Kubernetes API port-forwards for private
qualification. The workload has no public ingress or workload token. In each environment it uses
Policy PostgreSQL as `go_policy_writer` (see [PostgreSQL storage](#postgresql-storage)) and calls
Product and Pricing over private gRPC (see [Provider access](#provider-access)).

| Target | Context | Namespace | Owner |
| --- | --- | --- | --- |
| local-dev | `kind-local-dev-insurance-hub` | `local-dev-all` | Guarded direct deployment into Kind cluster `local-dev-insurance-hub` |
| QA | `qa-insurance-hub` | `qa-svc` | `flux-system/qa-policy-api` from the release bundle `k8s/flux/qa/releases/policy/release.yaml`, pinned to a full commit, after its release-specific initialization succeeds |

Use the companion [observability runbook](observability-runbook.md) for Policy monitoring assets,
alerts and incident investigation, including delayed publication and stalled consumers.

## Candidate checks

Run from the repository root with the pinned Python, Go, Docker, Kind and kubectl tools.

```bash
make go-svc-deploy-check go-svc-deploy-test-tooling SVC_NAME=policy
make go-svc-deploy-render SVC_NAME=policy DEPLOY_ENV=local-dev
make go-svc-deploy-render SVC_NAME=policy DEPLOY_ENV=qa
```

The QA overlay commits `${POLICY_SERVICE_VERSION}` as its image tag and runtime version; the
release bundle supplies the value with the published tag and digest. The check rejects a shared QA
activation of Policy, an API owner that does not depend on its own release's initialization, and a
placeholder or unpinned release. The check also verifies each `administration` overlay: one
`<environment>-policy-init` Job that runs only `/policy-migrate` with the enrollment and migrator
Secrets, and a NetworkPolicy that selects only the Job's Pods, admits no ingress and allows egress
only to DNS and the environment's Policy CNPG Pods on port 5432. Local-dev requires an explicit,
source-matched image to perform operations. For
disposable qualification, build a local image as below, then run
`make go-svc-deploy-smoke SVC_NAME=policy` with the selected image and source revision exported.
The smoke scopes its writes to one labeled Kind namespace and removes that namespace afterward.
It copies the exact local-dev writer Secret into that namespace so the workload meets the deployed
startup contract. The workload runs only its read-only readiness query; its invalid-offer probes
are rejected before any provider call and write nothing.
It runs only the private workload checks (offer rejection, probes, identity, Pod denial and
scale-to-zero).

## Direct local-dev

From the clean checkout of the approved image source, build and inspect its local image.

```bash
export DEPLOY_IMAGE_SOURCE_REVISION="$(git rev-parse --verify 'HEAD^{commit}')"
export DEPLOY_IMAGE_REF="insurance-hub-policy-api:1.0.0-local.${DEPLOY_IMAGE_SOURCE_REVISION:0:12}"
GOWORK=off make go-svc-image-check SVC_NAME=policy
docker image inspect "$DEPLOY_IMAGE_REF" --format \
  '{{.Id}} {{index .Config.Labels "org.opencontainers.image.revision"}} {{index .Config.Labels "org.opencontainers.image.version"}}'
```

The image ID is content-addressed. The OCI revision must equal the full source commit and
the version must equal `git-${DEPLOY_IMAGE_SOURCE_REVISION:0:12}`. The local-dev overlay commits
the placeholder runtime version `git-000000000000` and image tag `1.0.0-local.000000000000` with
pull policy `Never`. The guarded operations inject the selected image, its `git-<12>` runtime
version and the Deployment version labels. With local-dev access authorized, select the configured
context and run the guarded operations.

```bash
export DEPLOY_ENV=local-dev DEPLOY_CONTEXT=kind-local-dev-insurance-hub DEPLOY_SVC_NS=local-dev-all
kubectl config use-context "$DEPLOY_CONTEXT"
make go-svc-deploy-preflight SVC_NAME=policy
make go-svc-image-load SVC_NAME=policy
make go-svc-deploy SVC_NAME=policy
make go-svc-deploy-status SVC_NAME=policy
make go-svc-deploy-verify SVC_NAME=policy
```

`go-svc-deploy` initializes before it rolls the API. It runs `resource-verify`, then applies the
Job and its egress policy under one `-<release>-a<attempt>` suffix and waits for the Job. The
migration is a no-op on a migrated schema. `resource-verify` and `resource-inspect` must then
report an enrolled, migrated target before the API Deployment is applied. A failed Job is retained
and stops the deployment, so the previous Pod keeps serving.

## Flux-owned QA

QA is owned by Policy's release bundle, `k8s/flux/qa/releases/policy/release.yaml`, which the
`flux-system` Kustomization applies. Each release adds a GitRepository pinned to a full commit and
an initialization owner `qa-policy-init-<identity>-a<attempt>` for
`./k8s/overlays/qa/svc/policy/administration`. The owner runs the target-guarded migrator with
`backoffLimit: 0` under the Job egress policy. The stable `qa-policy-api` owner for
`./k8s/overlays/qa/svc/policy` depends on that exact attempt. Each release replaces the previous
source and initialization owner, and Flux prunes their Job. Both owners pin the image as
`<registry>:<version>@<digest>` with pull policy `IfNotPresent`. Merging a change to `main` does
not change QA; only a new bundle does. Every bundle document records two revisions:

- **Image source revision** (`insurance-hub.io/image-source-revision`, the image's OCI revision).
  It identifies the executable. `POLICY_SERVICE_VERSION`, and so `SERVICE_VERSION`, the version
  labels and the telemetry `service.version`, is always `git-<first 12 hex of the image source>`.
- **Configuration revision** (GitRepository `spec.ref.commit` and
  `insurance-hub.io/source-revision`). It identifies the manifests Flux applies. Flux reports it
  as `qa-policy-api`'s `lastAppliedRevision`.

QA changes on two paths. Both write the bundle through `make go-svc-release-prepare`:

- **Image release.** A `main` push that changes Policy build inputs runs the
  [release workflow](../../.github/workflows/go-release-svc.yml). It builds once, pushes the
  semantic and source tags, resolves the registry digest, then writes the bundle at that commit,
  so both revisions are equal.
- **Manifest-only promotion.** A reviewed pull request advances the configuration revision and
  keeps the published version, digest and runtime version. See
  [Promote a manifest-only QA change](#promote-a-manifest-only-qa-change).

### Observe QA

Read the stable API owner `qa-policy-api` in the bundle:

- set `DEPLOY_IMAGE_SOURCE_REVISION` to its `insurance-hub.io/image-source-revision`;
- set `DEPLOY_SOURCE_REVISION` to its `insurance-hub.io/source-revision`;
- set `RELEASE_VERSION` to its `images[0].newTag`, and `DEPLOY_IMAGE_DIGEST` to its
  `images[0].digest`.

Status and verification render the overlay at the configuration revision, as Flux does, so the
checkout must contain that commit.

```bash
git fetch origin main
: "${DEPLOY_IMAGE_SOURCE_REVISION:?set the full image source revision from the bundle}"
: "${DEPLOY_SOURCE_REVISION:?set the full configuration revision from the bundle}"
: "${RELEASE_VERSION:?set the published semantic version from the bundle}"
: "${DEPLOY_IMAGE_DIGEST:?set the sha256 digest from the bundle}"
export DEPLOY_IMAGE_SOURCE_REVISION DEPLOY_SOURCE_REVISION RELEASE_VERSION DEPLOY_IMAGE_DIGEST
export DEPLOY_ENV=qa DEPLOY_CONTEXT=qa-insurance-hub DEPLOY_SVC_NS=qa-svc
image=ghcr.io/igor-baiborodine/insurance-hub/policy-api
export DEPLOY_IMAGE_REF="$image:$RELEASE_VERSION@$DEPLOY_IMAGE_DIGEST"
observed_digest="$(docker buildx imagetools inspect "$image:$RELEASE_VERSION" \
  --format '{{json .Manifest.Digest}}' | tr -d '"')"
test "$observed_digest" = "$DEPLOY_IMAGE_DIGEST"
docker pull "$image@$DEPLOY_IMAGE_DIGEST"
kubectl config use-context "$DEPLOY_CONTEXT"
kubectl --context "$DEPLOY_CONTEXT" -n flux-system get kustomization qa-policy-api
make go-svc-deploy-status SVC_NAME=policy
make go-svc-deploy-verify SVC_NAME=policy
```

Status requires `qa-policy-api` to be Ready at the configuration revision and to own every Policy
resource. It checks the exact deployment, ready Pod, Pod UID, version and running image ID; the
runtime version must be `git-<first 12 hex of DEPLOY_IMAGE_SOURCE_REVISION>`. Status and
verification inspect the pulled image, require the bundle image to equal `DEPLOY_IMAGE_REF` and
carry the same digest, and require it to match the ready Pod image ID.

### Promote a manifest-only QA change

The [manifest-only promotion](../../docs/go-implementation/kubernetes-deployment.md#manifest-only-promotion) section of the Kubernetes deployment guide explains when this path applies, its
inputs, its stop conditions and its identity outcome. The commands below are this service's own.

Use this when a reviewed change merged to `main` touches only Policy manifests or initialization
configuration, and the published image is still the intended executable. The promotion advances the configuration revision to the
later commit, and keeps the published version, digest and runtime version. No image is built.

Start from a clean checkout at the canonical commit that owns the desired manifests. Take
`images[0].newTag`, `images[0].digest` and `insurance-hub.io/image-source-revision` from
`qa-policy-api` in `k8s/flux/qa/releases/policy/release.yaml`. Its source GitRepository and
initialization owner must carry the same `insurance-hub.io/image-digest`. Then run the stop
checks:

```bash
git fetch origin main
source_commit="$(git rev-parse 'origin/main^{commit}')"
test "$(git rev-parse 'HEAD^{commit}')" = "$source_commit"
test -z "$(git status --porcelain --untracked-files=no)"
image=ghcr.io/igor-baiborodine/insurance-hub/policy-api
release_version='<images[0].newTag of qa-policy-api>'
image_digest='<images[0].digest of qa-policy-api>'
image_source='<insurance-hub.io/image-source-revision of qa-policy-api>'
# The registry still resolves the published version to the pinned digest.
test "$(docker buildx imagetools inspect "$image:$release_version" \
  --format '{{json .Manifest.Digest}}' | tr -d '"')" = "$image_digest"
# The pinned image was built from the recorded image source.
test "$(docker buildx imagetools inspect "$image@$image_digest" \
  --format '{{index .Image.Config.Labels "org.opencontainers.image.revision"}}')" = "$image_source"
# No Policy build input changed since the image source; such a change needs a release instead.
test -z "$(git diff --name-only "$image_source" "$source_commit" -- \
  services/policy-service/Dockerfile services/policy-service/.dockerignore \
  services/policy-service/go.mod services/policy-service/go.sum \
  services/policy-service/cmd services/policy-service/gen services/policy-service/internal \
  ':(exclude,glob)services/policy-service/**/*_test.go' \
  ':(exclude)services/policy-service/internal/testing' \
  ':(exclude)services/policy-service/internal/postgres/sql')"
```

Stop if any check fails. Generate the bundle, then review it. Preparation reads the image's OCI
revision again, and stops before writing if it differs from `RELEASE_IMAGE_SOURCE_COMMIT`:

```bash
make go-svc-release-prepare \
  RELEASE_SERVICE=policy RELEASE_TARGET=qa \
  RELEASE_REPOSITORY=igor-baiborodine/insurance-hub \
  RELEASE_VERSION="$release_version" \
  RELEASE_SOURCE_COMMIT="$source_commit" \
  RELEASE_IMAGE_SOURCE_COMMIT="$image_source" \
  RELEASE_IMAGE_DIGEST="$image_digest" \
  RELEASE_OUTPUT=/tmp/policy-release-paths
git diff --check -- k8s/flux/qa/releases/policy/release.yaml
git diff -- k8s/flux/qa/releases/policy/release.yaml
make go-svc-deploy-check SVC_NAME=policy
```

Require all of the following before proposing the bundle:

- the new GitRepository `spec.ref.commit` and every new `insurance-hub.io/source-revision` equal
  `source_commit`;
- every new `insurance-hub.io/image-source-revision` equals `image_source`;
- the initialization and API images keep `image_digest`, and the API image keeps
  `release_version` as its tag;
- the asset hash matches the migration at `source_commit`;
- `POLICY_SERVICE_VERSION` is `git-<first 12 hex of image_source>`;
- `qa-policy-api` depends on the new initialization owner;
- the bundle holds only the new source, its initialization owner and `qa-policy-api`.

Commit only the emitted bundle path through a reviewed pull request. Merging it is a separately
authorized QA activation. After Flux applies it, the new initialization Job reruns against the
existing QA database and reports `version=1` with no new migration. Then run
[Observe QA](#observe-qa) with `DEPLOY_SOURCE_REVISION="$source_commit"` and
`DEPLOY_IMAGE_SOURCE_REVISION="$image_source"`.
The digest and runtime version must be unchanged, and `qa-policy-api` must report `source_commit`
as its `lastAppliedRevision`.

## Private smoke and recovery

`go-svc-deploy-verify` resolves the ready Policy Pod and uses private port-forwards for all
three listeners. It checks that HTTP and generated-client gRPC reject an empty offer with
`InvalidArgument` (HTTP 400) before any provider call or write, management
`200 live\n` and `200 ready\n`, and the six safe startup identity fields, including the Pod
UID. It verifies that the Policy Service has a single ready endpoint pointing to that Pod.
For manual troubleshooting, forward the exact Pod selected by status.

```bash
: "${POLICY_POD:?set the ready Go Policy Pod name from status}"
kubectl --context "$DEPLOY_CONTEXT" -n "$DEPLOY_SVC_NS" port-forward --address 127.0.0.1 \
  "pod/$POLICY_POD" 18080:8080 19090:9090 18081:8081
```

With explicit authorization for the temporary probe Pod, run
`make go-svc-deploy-verify SVC_NAME=policy DEPLOY_DENIAL_PROBE=1`. It also checks that
an ordinary workload cannot open any Policy port and removes its own probe Pod.

In another terminal, use bounded requests against the loopback ports.

```bash
# An empty offer is rejected before any provider call or write: expect 400 and code 3.
curl --max-time 5 -sS -w '\n%{http_code}\n' -H 'Content-Type: application/json' \
  -d '{}' http://127.0.0.1:18080/offers
make -C services/policy-service _deploy-smoke-rpc POLICY_SMOKE_GRPC_ADDR=127.0.0.1:19090
curl --fail --max-time 5 http://127.0.0.1:18081/livez
curl --fail --max-time 5 http://127.0.0.1:18081/readyz
```

Local-dev permits only TCP and UDP 53 to kube-dns, port 5432 of its Policy CNPG Pods, gRPC
port 9090 of the Product and Pricing Pods and TLS port 9093 of its Strimzi Kafka Pods. QA permits
the same scoped data-plane access and additionally permits OTLP/gRPC to the selected Alloy Pods.
Inspect the six identity fields in the Policy
startup record and verify corresponding telemetry by `service.name=policy-service`, `service.version` and `service.instance.id` through
Alloy's existing signal paths. Keep request payloads out of operational evidence.

For source, image, Flux and transport problems, start with `make go-svc-deploy-status
SVC_NAME=policy` and compare the Flux source and applied revisions, the release digest and the
running Pod image ID with the recorded candidate. When QA Flux, DNS or registry state looks stale, apply
the [QA network recovery runbook](../../k8s/base-cluster-how-tos.md#qa-network-recovery) before
treating the failure as a Policy defect. In local-dev, `make go-svc-stop SVC_NAME=policy`
with the same coordinates and image selection scales only the Go Deployment to zero.
Redeploy the approved previous Go image by selecting its full source revision and tag and
rerunning the direct deployment steps.

In QA, never patch the workload or delete a Job:

- **Failed initialization.** The Job is retained, `qa-policy-api` keeps waiting and the previous
  Pod keeps serving. Inspect the Job's status and logs, correct the cause, increment the reviewed
  release attempt and publish a new bundle. Never point the stable API owner at an incomplete
  attempt.
- **Failed API reconciliation after successful initialization, or a failed promotion.** Prepare a
  reviewed pull request that restores `k8s/flux/qa/releases/policy/release.yaml` to the last
  verified bundle, and run `make go-svc-deploy-check SVC_NAME=policy` before publishing it. After Flux applies it, run
[Observe QA](#observe-qa) with that bundle's revisions and digest.

```bash
kubectl --context qa-insurance-hub -n flux-system get kustomization qa-policy-api -o yaml
kubectl --context qa-insurance-hub -n flux-system get kustomization | grep qa-policy-init
kubectl --context qa-insurance-hub -n qa-svc get job -l app.kubernetes.io/name=policy-init
kubectl --context qa-insurance-hub -n qa-svc get deployment qa-policy-api
```

Expect `qa-policy-api` to be Ready at the restored configuration revision, the ready Pod to run the
restored digest and version, and the shared `qa-svc` inventory to stay healthy.

## Provider access

Policy egress admits only gRPC port 9090 of the `product-api` and `pricing-api` Pods in its own
service namespace, addressed by `PRODUCT_GRPC_TARGET` and `PRICING_GRPC_TARGET`. Product admits
the same-environment `policy-api` Pods on port 9090 only, and Pricing admits `policy-api` on port
9090 only. Neither provider exposes its HTTP port to Policy. Provider calls are bounded by
`PROVIDER_CALL_TIMEOUT`; provider availability is not part of readiness.

## Kafka producer access

The local-dev and QA overlays enable Policy's producer only for `policy-registered` and
`policy-terminated`, mount the Policy-owned public CA Secret at `/etc/policy-service/kafka`, and
allow egress only to the selected environment's Strimzi Kafka Pods on TLS port 9093. The current
private listener has no Kafka authentication or ACLs, so the NetworkPolicy identity and the two
fixed application topic settings are the available producer boundary; do not describe them as
broker-enforced topic authorization.

`resource-ensure` reads `<environment>-kafka-cluster-ca-cert` from the data namespace and creates
`<environment>-policy-kafka-ca` in the service namespace when absent. It refuses to replace a
Policy Secret whose `ca.crt` differs. `resource-verify` independently compares the mounted copy
with the selected Strimzi public CA before deployment.

## PostgreSQL storage

The local-dev overlay injects `POLICY_DATABASE_URL` from Secret
`local-dev-policy-postgres-writer-creds` and mounts only its `ca.crt` at
`/etc/policy-service/postgres`. Database egress is limited to port 5432 of the
`local-dev-postgres-policy` CNPG Pods. Readiness fails until the writer's bounded query reads every
Policy table, and the Pod logs `policy database ready` with `database_role=go_policy_writer`.
`go-svc-deploy-verify` requires both.

QA uses the same contract with Secret `qa-policy-postgres-writer-creds` in `qa-svc` and the
`qa-postgres-policy` CNPG cluster in `qa-data`. Each QA release migrates the schema through its
initialization Job with `qa-policy-postgres-admin-target` and `qa-policy-postgres-migrator-creds`,
so all three Secrets must exist before the release merges: run `resource-inspect`, and if anything
is missing, `resource-ensure`, then `resource-verify` with the QA coordinates.

### Target selection

The only local-dev binding is context `kind-local-dev-insurance-hub`, namespace `local-dev-all`.
Fresh qualification deliberately replaces the deployed Policy database, storage, administration
Secrets and private Go workload in that namespace. This manual reset is limited to Policy-owned
resources and is never run in QA or against unrelated resources.

The resource targets take the environment, context and namespaces explicitly, and each must
equal the service catalog before any cluster contact. The CNPG cluster and host and the Kafka CA
source come from the catalog only.

```bash
export NS=local-dev-all
export POLICY_RESOURCE_ENV=local-dev POLICY_RESOURCE_CONTEXT=kind-local-dev-insurance-hub \
  POLICY_RESOURCE_DATA_NS="$NS" POLICY_RESOURCE_SVC_NS="$NS"
export DEPLOY_ENV=local-dev DEPLOY_CONTEXT=kind-local-dev-insurance-hub DEPLOY_SVC_NS="$NS"
kubectl config use-context kind-local-dev-insurance-hub
```

### Fresh installation order

1. Record the existing Policy Cluster UID, PVCs, Secrets and private Go resources. Manually delete
   only `cluster.postgresql.cnpg.io/local-dev-postgres-policy`, PVCs labeled
   `cnpg.io/cluster=local-dev-postgres-policy`, Secrets
   `local-dev-postgres-policy-user-creds`, `local-dev-policy-postgres-admin-target`,
   `local-dev-policy-postgres-migrator-creds` and
   `local-dev-policy-postgres-writer-creds`, plus Deployment
   `local-dev-policy-api`, ConfigMaps named `local-dev-policy-config-<hash>` and NetworkPolicy
   `local-dev-policy-api`. Wait for deletion and confirm the empty Policy start. Do not turn this
   one-time reset into a Make target or delete any unrelated resource.
2. Create the bootstrap owner credential from a mode-0600 file, then the cluster:
   `make -C k8s postgres-svc-secret-create SVC_NAME=policy DATA_NS="$NS" SVC_NS="$NS"
   PG_SVC_USER_PWD_FILE=/absolute/path` and `make -C k8s postgres-svc-deploy SVC_NAME=policy
   DATA_NS="$NS" SVC_NS="$NS"`. `postgres-svc-status` tolerates diagnostic errors, so check the
   cluster directly: `kubectl -n "$NS" get cluster.postgresql.cnpg.io local-dev-postgres-policy
   -o jsonpath='{.metadata.uid} {.status.phase} {.status.currentPrimary}'` must report a new UID,
   `Cluster in healthy state` and a ready primary.
3. `make -C services/policy-service resource-inspect` reports missing roles and Secrets without
   mutation. Then `POLICY_RESOURCE_CONFIRM=ensure-local-dev-policy-resources make -C
   services/policy-service resource-ensure` publishes the enrollment, both database credential
   Secrets and the Policy Kafka CA Secret, creates the logins and marker, and runs
   `resource-verify`.
4. `make -C services/policy-service resource-inspect` reports `"migrated": false`. Build, load
   and deploy the source-matched image with the [direct local-dev](#direct-local-dev) commands,
   using `DEPLOY_SVC_NS="$NS"`. The `local-dev-policy-init-<release>-a1` Job migrates the empty
   schema to `version=1` before the API rolls, and `resource-inspect` then reports
   `"migrated": true`.
5. `make -C services/policy-service resource-verify` now also proves writer reads and SQLSTATE
   42501 denials for DDL, DELETE, migration history and enrollment.

`resource-ensure` sets `statement_timeout = '2s'` on `go_policy_writer`. The value sits above
`DB_QUERY_TIMEOUT` (`1s`), so the service's own bound fires first, and below `REQUEST_TIMEOUT`
(`8s`). The migrator stays bounded by the Job deadline. `resource-inspect` reports the role value
as `statementTimeouts`, and `resource-verify` requires it on the role and in a writer session,
and requires the server to cancel a writer statement that outlasts it (SQLSTATE 57014). Rerun
`resource-ensure` on an existing target to apply a changed value; it keeps the credentials.

### Access contract

| Principal | Holds | Allowed |
| --- | --- | --- |
| `postgres` (CNPG superuser) | Enrollment schema `policy_admin` | Runs ensure/verify through `kubectl exec`; writes the marker once |
| `policy` (CNPG owner) | Database and every Policy table | Owner privileges; DDL only through the migrator's `SET ROLE` |
| `go_policy_migrator` | Secret `local-dev-policy-postgres-migrator-creds` (initialization Job only) | `CONNECT`; `SET ROLE policy`; reads the enrollment marker |
| `go_policy_writer` | Secret `local-dev-policy-postgres-writer-creds` (workload) | `CONNECT`; `USAGE` on `public`; `SELECT, INSERT, UPDATE` on the six business tables and `policy_outbox`; role-level `statement_timeout = '2s'` |

`PUBLIC` has no database or `public` schema privileges. Migration reapplies the writer grants on
every run, so a replay converges on the same access. Credentials stay in their
Secrets and temporary 0600 files; never place a value in arguments, logs or evidence.

### Migration qualification

`make -C services/policy-service test-integration` qualifies the migration on disposable
PostgreSQL rather than a serving database. It migrates an empty target, checks the generated
identities, replays without changing the schema or history, and refuses schema drift. It then
seeds a multi-version policy and exercises reads, atomic issuance, termination history and
rollback under the writer login.

### Refusals and retry

- The migrator refuses a mismatched enrollment, a partial or incompatible schema, or invalid
  history in goose's `public.goose_db_version`. It checks these under goose's session lock before
  goose creates its history, so a refused Job changes no schema, data or history. A failed
  migration rolls back its transaction; the writer grants are applied afterwards and again on
  every rerun. The failed Job is retained; read its logs, fix the reported cause and redeploy.
  Never repair history by hand.
- An interrupted ensure has already published its Secrets. Rerun it: it reuses those credentials
  and refuses a role that exists without its Secret. Inspect before acting on any other drift.
- If readiness stays false, run `resource-verify` and `resource-inspect`, then check that the
  writer Secret's CA equals `local-dev-postgres-policy-ca` and that the NetworkPolicy reaches the
  CNPG Pods.

### Post-qualification disposition

Retain the newly qualified Policy cluster, administration resources and private Go workload for
ongoing local-dev use. Do not restore the replaced database state after qualification.
