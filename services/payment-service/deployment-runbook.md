<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Payment deployment](#payment-deployment)
  - [Deployment checks](#deployment-checks)
  - [Direct local-dev](#direct-local-dev)
  - [Flux-owned QA](#flux-owned-qa)
    - [Observe QA](#observe-qa)
    - [Promote a manifest-only QA change](#promote-a-manifest-only-qa-change)
  - [Private verification and recovery](#private-verification-and-recovery)
    - [Registration progress and held records](#registration-progress-and-held-records)
    - [Statement importer operation](#statement-importer-operation)
  - [Dependency access](#dependency-access)
    - [PostgreSQL resources and schema](#postgresql-resources-and-schema)
    - [MinIO reader](#minio-reader)
    - [Access checks](#access-checks)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Payment deployment

Use catalog key `payment`. The workload is `<environment>-payment-api`, selected by
`app.kubernetes.io/name=payment-api`. The authenticated gateway's `payment-service` upstream
is `http://<environment>-payment-api.<service-namespace>.svc.cluster.local:80`. The business
ClusterIP Service exposes HTTP 80 only; `<environment>-payment-api-management` exposes management
8081 for verification and observability. The Deployment is configured from the generated
`<environment>-payment-config-<hash>` ConfigMap, so a configuration change rolls the Pod. The
NetworkPolicy admits only same-namespace gateway Pods labelled
`insurance-hub.io/payment-business-client: "true"`. gRPC is loopback-only and kubelet health uses
port 8081. There is no public Payment ingress or workload token.

Before readiness, the service checks PostgreSQL as `go_payment_writer`, lists at most one key
in `payments-import`, and verifies Kafka topic metadata. When the registration worker is
enabled, it also checks that the serving group has no active member before consuming, and
becomes ready only after the group assignment is stable. Deploy one
serving replica. The Deployment uses `Recreate`, so the statement importer and the registration
worker, the only member of its consumer group, never overlap. Changes to worker flags
require a new Pod. Deployment verification checks that the running process reported both
workers enabled at startup when the desired configuration enables them.

| Target | Context | Namespace | Owner |
| --- | --- | --- | --- |
| local-dev | `kind-local-dev-insurance-hub` | `local-dev-all` | Guarded direct deployment into Kind cluster `local-dev-insurance-hub` |
| QA | `qa-insurance-hub` | `qa-svc` | `flux-system/qa-payment-api` from the release bundle `k8s/flux/qa/releases/payment/release.yaml`, pinned to a full commit |

## Deployment checks

Run from the repository root with the pinned Python, Go, Docker, Kind and kubectl tools.

```bash
make go-svc-deploy-check go-svc-deploy-test-tooling SVC_NAME=payment
make go-svc-deploy-render SVC_NAME=payment DEPLOY_ENV=local-dev
make go-svc-deploy-render SVC_NAME=payment DEPLOY_ENV=qa
```

The QA overlay commits `${PAYMENT_SERVICE_VERSION}` as its image tag and runtime version; the
release bundle supplies the value with the published tag and digest. The check rejects a shared QA
activation of Payment, a bundle without exactly one source and its API owner, and a placeholder or
unpinned release.
Render checks reject a Service with the wrong selector or mixed worker flags. Runtime
verification also checks the gateway caller label. Local-dev requires an explicit, source-matched
image to perform operations. For a read-only workload check, build a local image as below and run
`make go-svc-deploy-smoke SVC_NAME=payment` with the image and source revision exported.
The smoke always disables both workers in its copy of the configuration. It creates a labeled
Kind namespace, seeds a disposable PostgreSQL instance with synthetic accounts, and uses copies
of the configured MinIO access and Kafka trust inputs for startup read checks. It verifies
identity, probes and private access, then scales its workload to zero and removes the owned
namespace. Do not use this smoke to exercise enabled workers.

Run `make -C services/payment-service test-integration` for account-list, account-detail,
registration transaction and worker-recovery coverage. Those tests provision disposable
PostgreSQL, Kafka and MinIO containers, apply their own schema and fixtures, and remove the
containers afterward; they do not use local-dev or QA data or the serving Kafka group.

## Direct local-dev

The [dependency access](#dependency-access) Secrets and the migrated schema must exist in
`local-dev-all` first. From the clean checkout of the approved image source, build and inspect its
local image.

```bash
export DEPLOY_IMAGE_SOURCE_REVISION="$(git rev-parse --verify 'HEAD^{commit}')"
export DEPLOY_IMAGE_REF="insurance-hub-payment-api:1.0.0-local.${DEPLOY_IMAGE_SOURCE_REVISION:0:12}"
GOWORK=off make go-svc-image-check SVC_NAME=payment
docker image inspect "$DEPLOY_IMAGE_REF" --format \
  '{{.Id}} {{index .Config.Labels "org.opencontainers.image.revision"}} {{index .Config.Labels "org.opencontainers.image.version"}}'
```

The image ID is content-addressed. The OCI revision must equal the full source commit and the
version must equal `git-${DEPLOY_IMAGE_SOURCE_REVISION:0:12}`. The local-dev overlay commits the
placeholder runtime version `git-000000000000` and image tag `1.0.0-local.000000000000` with pull
policy `Never`. The guarded operations inject the selected image, its `git-<12>` runtime version
and the Deployment version labels. With local-dev access authorized, select the configured context
and run the guarded operations.

```bash
export DEPLOY_ENV=local-dev DEPLOY_CONTEXT=kind-local-dev-insurance-hub DEPLOY_SVC_NS=local-dev-all
kubectl config use-context "$DEPLOY_CONTEXT"
make go-svc-deploy-preflight SVC_NAME=payment
make go-svc-image-load SVC_NAME=payment
make go-svc-deploy SVC_NAME=payment
make go-svc-deploy-status SVC_NAME=payment
make go-svc-deploy-verify SVC_NAME=payment
```

## Flux-owned QA

QA is owned by Payment's release bundle, `k8s/flux/qa/releases/payment/release.yaml`, which the
`flux-system` Kustomization applies. The bundle holds one GitRepository pinned to a full commit and
the stable `qa-payment-api` owner for `./k8s/overlays/qa/svc/payment`, with the image pinned as
`<registry>:<version>@<digest>` and pull policy `IfNotPresent`. Merging a change to `main` does not
change QA; only a new bundle does, and `qa-payment-api` waits for the workload to become ready.
Every bundle document records two revisions:

- **Image source revision** (`insurance-hub.io/image-source-revision`, the image's OCI revision).
  It identifies the executable. `PAYMENT_SERVICE_VERSION`, and so `SERVICE_VERSION`, the version
  labels and the telemetry `service.version`, is always `git-<first 12 hex of the image source>`.
- **Configuration revision** (GitRepository `spec.ref.commit` and
  `insurance-hub.io/source-revision`). It identifies the manifests Flux applies. Flux reports it
  as `qa-payment-api`'s `lastAppliedRevision`.

QA changes on two paths. Both write the bundle through `make go-svc-release-prepare`:

- **Image release.** A `main` push that changes Payment build inputs runs the
  [release workflow](../../.github/workflows/go-release-svc.yml). It builds once, pushes the
  semantic and source tags, resolves the registry digest, then writes the bundle at that commit,
  so both revisions are equal.
- **Manifest-only promotion.** A reviewed pull request advances the configuration revision and
  keeps the published version, digest and runtime version. See
  [Promote a manifest-only QA change](#promote-a-manifest-only-qa-change).

**Before publishing a Payment release or promotion, confirm every QA input below.** A missing
Secret prevents the Pod from starting. A missing login, MinIO identity or trust root fails its
startup check. Either condition stalls `qa-payment-api`.

| Input | Where | Contents |
| --- | --- | --- |
| Login `go_payment_writer` | `qa-postgres-payment` in `qa-data` | `LOGIN`, `CONNECT` on `payment`; no ownership, membership or `CREATE` (see [PostgreSQL login](#postgresql-login)) |
| Secret `qa-payment-postgres-writer-creds` | `qa-svc` | `database-url`, `ca.crt` from `qa-postgres-payment-ca` |
| MinIO user and policy `payment-reader` | `qa-minio-payment` tenant | Get, put and delete objects plus list and location on `payments-import` only (see [MinIO reader](#minio-reader)) |
| Secret `qa-minio-payment-reader-creds` | `qa-svc` | `endpoint`, `access-key`, `secret-key`, `ca.crt` from the tenant namespace `kube-root-ca.crt` |
| Secret `qa-payment-kafka-ca` | `qa-svc` | `ca.crt` copied from `qa-kafka-cluster-ca-cert` in `qa-data` |

Run the [access checks](#access-checks) against QA and record the results before publishing
a deployment change. Confirm the gateway Pod template retains its Payment caller label.

### Observe QA

Read the stable API owner `qa-payment-api` in the bundle:

- set `DEPLOY_IMAGE_SOURCE_REVISION` to its `insurance-hub.io/image-source-revision`;
- set `DEPLOY_SOURCE_REVISION` to its `insurance-hub.io/source-revision`;
- set `RELEASE_VERSION` to its `images[0].newTag`, and `DEPLOY_IMAGE_DIGEST` to its
  `images[0].digest`;
- set `RELEASE_SOURCE_TAG` to the published `sha-<short-sha>` tag of the image source. This
  registry tag is distinct from the `git-<12-hex>` runtime version.

Status and verification render the overlay at the configuration revision, as Flux does, so the
checkout must contain that commit.

```bash
git fetch origin main
: "${DEPLOY_IMAGE_SOURCE_REVISION:?set the full image source revision from the bundle}"
: "${DEPLOY_SOURCE_REVISION:?set the full configuration revision from the bundle}"
: "${RELEASE_VERSION:?set the published semantic version from the bundle}"
: "${RELEASE_SOURCE_TAG:?set the published sha- prefix source tag}"
: "${DEPLOY_IMAGE_DIGEST:?set the sha256 digest from the bundle}"
export DEPLOY_IMAGE_SOURCE_REVISION DEPLOY_SOURCE_REVISION RELEASE_VERSION DEPLOY_IMAGE_DIGEST
export DEPLOY_ENV=qa DEPLOY_CONTEXT=qa-insurance-hub DEPLOY_SVC_NS=qa-svc
image=ghcr.io/igor-baiborodine/insurance-hub/payment-api
export DEPLOY_IMAGE_REF="$image:$RELEASE_VERSION@$DEPLOY_IMAGE_DIGEST"
for tag in "$RELEASE_VERSION" "$RELEASE_SOURCE_TAG"; do
  observed_digest="$(docker buildx imagetools inspect "$image:$tag" \
    --format '{{json .Manifest.Digest}}' | tr -d '"')"
  test "$observed_digest" = "$DEPLOY_IMAGE_DIGEST" || exit 1
done
docker pull "$image@$DEPLOY_IMAGE_DIGEST"
kubectl config use-context "$DEPLOY_CONTEXT"
kubectl --context "$DEPLOY_CONTEXT" -n flux-system get kustomization qa-payment-api
make go-svc-deploy-status SVC_NAME=payment
make go-svc-deploy-verify SVC_NAME=payment
```

Status requires `qa-payment-api` to be Ready at the configuration revision and to own every
Payment resource. It checks the exact deployment, ready Pod, Pod UID, version and running image
ID; the runtime version must be `git-<first 12 hex of DEPLOY_IMAGE_SOURCE_REVISION>`. Status and
verification inspect the pulled image, require the bundle image to equal `DEPLOY_IMAGE_REF` and
carry the same digest, and require it to match the ready Pod image ID.

### Promote a manifest-only QA change

Use this when a reviewed change merged to `main` touches only Payment manifests, and the published
image is still the intended executable. The promotion advances the configuration revision to the
later commit, and keeps the published version, digest and runtime version. No image is built.
Confirm the QA inputs above first.

Start from a clean checkout at the canonical commit that owns the desired manifests. Take
`images[0].newTag`, `images[0].digest` and `insurance-hub.io/image-source-revision` from
`qa-payment-api` in `k8s/flux/qa/releases/payment/release.yaml`. Then run the stop checks:

```bash
git fetch origin main
source_commit="$(git rev-parse 'origin/main^{commit}')"
test "$(git rev-parse 'HEAD^{commit}')" = "$source_commit"
test -z "$(git status --porcelain --untracked-files=no)"
image=ghcr.io/igor-baiborodine/insurance-hub/payment-api
release_version='<images[0].newTag of qa-payment-api>'
image_digest='<images[0].digest of qa-payment-api>'
image_source='<insurance-hub.io/image-source-revision of qa-payment-api>'
# The registry still resolves the published version to the pinned digest.
test "$(docker buildx imagetools inspect "$image:$release_version" \
  --format '{{json .Manifest.Digest}}' | tr -d '"')" = "$image_digest"
# The pinned image was built from the recorded image source.
test "$(docker buildx imagetools inspect "$image@$image_digest" \
  --format '{{index .Image.Config.Labels "org.opencontainers.image.revision"}}')" = "$image_source"
# No Payment build input changed since the image source; such a change needs a release instead.
test -z "$(git diff --name-only "$image_source" "$source_commit" -- \
  services/payment-service/Dockerfile services/payment-service/.dockerignore \
  services/payment-service/go.mod services/payment-service/go.sum \
  services/payment-service/cmd services/payment-service/gen services/payment-service/internal \
  ':(exclude,glob)services/payment-service/**/*_test.go' \
  ':(exclude)services/payment-service/internal/testing' \
  ':(exclude)services/payment-service/internal/postgres/sql')"
```

Stop if any check fails. Generate the bundle, then review it. Preparation reads the image's OCI
revision again, and stops before writing if it differs from `RELEASE_IMAGE_SOURCE_COMMIT`:

```bash
make go-svc-release-prepare \
  RELEASE_SERVICE=payment RELEASE_TARGET=qa \
  RELEASE_REPOSITORY=igor-baiborodine/insurance-hub \
  RELEASE_VERSION="$release_version" \
  RELEASE_SOURCE_COMMIT="$source_commit" \
  RELEASE_IMAGE_SOURCE_COMMIT="$image_source" \
  RELEASE_IMAGE_DIGEST="$image_digest" \
  RELEASE_OUTPUT=/tmp/payment-release-paths
git diff --check -- k8s/flux/qa/releases/payment/release.yaml
git diff -- k8s/flux/qa/releases/payment/release.yaml
make go-svc-deploy-check SVC_NAME=payment
```

Require all of the following before proposing the bundle:

- the bundle holds exactly one GitRepository and `qa-payment-api`, with no `dependsOn`;
- the GitRepository `spec.ref.commit` and every `insurance-hub.io/source-revision` equal
  `source_commit`;
- every `insurance-hub.io/image-source-revision` equals `image_source`;
- the image keeps `image_digest`, with `release_version` as its tag;
- `PAYMENT_SERVICE_VERSION` is `git-<first 12 hex of image_source>`.

Commit only the emitted bundle path through a reviewed pull request. Merging it is a separately
authorized QA activation. After Flux applies it, run [Observe QA](#observe-qa) with
`DEPLOY_SOURCE_REVISION="$source_commit"` and `DEPLOY_IMAGE_SOURCE_REVISION="$image_source"`.
The digest and runtime version must be unchanged, and `qa-payment-api` must report `source_commit`
as its `lastAppliedRevision`.

## Private verification and recovery

`go-svc-deploy-verify` resolves the ready Payment Pod and uses private port-forwards for all three
listeners. It checks the HTTP and generated-client gRPC account lists, management `200 live\n` and
`200 ready\n`, the six safe startup identity fields including the Pod UID, and the
`payment database ready` record with `database_role=go_payment_writer`. For the serving
configuration it confirms each ready gateway Pod has the caller label and the explicit
private Payment upstream, and that the Payment Service has one ready endpoint pointing to
the verified Pod. This is not an authenticated gateway test. Verify the authenticated account
list with a known synthetic account so an empty fallback cannot pass.

With explicit authorization for temporary probe Pods, run
`make go-svc-deploy-verify SVC_NAME=payment DEPLOY_DENIAL_PROBE=1`. It checks that an ordinary
workload cannot open any Payment port. A Pod carrying the gateway identity and caller label then
requests the account list, a listed account's detail and a synthetic missing account from the
private Service; an unlabeled Pod must remain unable to reach port 80. The probes retain only
sanitized pass/fail lines and remove their owned Pods.

For manual troubleshooting, forward the exact Pod selected by status and send bounded requests.

```bash
: "${PAYMENT_POD:?set the ready Go Payment Pod name from status}"
kubectl --context "$DEPLOY_CONTEXT" -n "$DEPLOY_SVC_NS" port-forward --address 127.0.0.1 \
  "pod/$PAYMENT_POD" 18080:8080 19090:9090 18081:8081
curl --max-time 5 -sS -w '\n%{http_code}\n' \
  http://127.0.0.1:18080/payment/accounts
make -C services/payment-service _deploy-smoke-rpc PAYMENT_SMOKE_GRPC_ADDR=127.0.0.1:19090
curl --fail --max-time 5 http://127.0.0.1:18081/livez
curl --fail --max-time 5 http://127.0.0.1:18081/readyz
```

Local-dev permits only TCP and UDP 53 to kube-dns, port 5432 of its Payment CNPG Pods, port 9000
in its Payment MinIO tenant namespace and TLS port 9093 of its Strimzi Kafka Pods. QA permits the
same scoped data-plane access and additionally permits OTLP/gRPC to the selected Alloy Pods. A
startup failure names the dependency (`open/verify PostgreSQL`, `initialize/verify MinIO`,
`configure/verify Kafka`); check its Secret, the access checks below and the NetworkPolicy before
anything else.

### Registration progress and held records

For normal service operation, set `EVENT_WORKERS_ENABLED=true` and leave `KAFKA_GROUP` unset
to select `payment-service`. Preflight requires the topic and no active group member. The
group needs no prepared progress: without a committed position, with one below the log start, or
with one beyond the log end that carries no leader epoch, the worker starts from the earliest
retained offset and logs one fixed `kafka offset reset to earliest` warning for a reset. Replayed
registrations create no second account or debit. Do not initialize, reset or skip Kafka progress
manually.

When the client detects a log truncation, for example after an unclean leader election, it resumes
where the log diverged and the worker logs one fixed `kafka data loss detected` warning and keeps
running. Records below that point were already handled; the truncated records cannot be recovered
from Kafka. Treat the warning as a data-loss incident: compare the policies registered in Policy
for the affected window with Payment's accounts and debits, and do not reset or skip offsets to
compensate.

A fetch error other than data loss logs one fixed `policy event fetch failed` error, and polling
continues; offsets advance only after a record is handled. Readiness pings the broker, so a broker
outage withdraws readiness with the fixed `kafka_unavailable` reason without stopping the worker.

A registration that cannot be decoded or validated, such as invalid JSON, a missing or null
`policy`, a missing policy number, a key mismatch or an invalid premium or date, is skipped with
the `malformed` outcome and one fixed `malformed policy event skipped` warning, then committed.
Redelivery cannot change such a record, so it is not held. Only a failure of the account operation
holds the record.

A failed account operation or Kafka acknowledgement keeps the record uncommitted and is retried up
to three times, after 1 s, 2 s and 4 s; the process keeps running and stays ready. A registration
that still fails is committed with the `exhausted` outcome and one fixed
`policy event skipped after retries` error, and its policy has no account until it is repaired from
Policy.
Diagnose a record that keeps failing from the fixed `policy account registration failed` error,
the `policy registration completed` outcome `error`,
`policy event offset commit failed`, the three bounded registration
metrics documented in the service README, the group's committed next offset and the corresponding
Payment database state. Diagnostics intentionally contain no event body, policy/account identifier,
premium, broker detail or underlying error. Do not print the record, credentials or database URL;
do not delete, edit, skip or manually commit the held offset. Resolve the source or storage
condition through a reviewed change and leave the committed position unchanged; the next attempt
handles the same record without a restart. Escalate a repeated commit failure for broker/database
comparison before any operator action because the database write may already be durable.

### Statement importer operation

Set `STATEMENT_IMPORTS_ENABLED=true` on the single serving workload. The importer makes an
immediate UTC tick then uses `STATEMENT_IMPORT_INTERVAL=3m` in local-dev and `8h` in QA. It
serializes ticks, resumes posted receipts and discovers eligible earlier inputs. Do not start a
second importer to force a run.

For a disposable integration check, use `make -C services/payment-service test-integration`. It exercises
the scheduler and archive recovery on isolated PostgreSQL and MinIO with synthetic data, not the
serving bucket.

Use only the bounded `bank statement import completed` outcomes `idle`, `archived`, `review`,
`posted_awaiting_archive` and `dependency_failure` for diagnosis. Logs, metrics and traces omit
object keys, statement rows, account identifiers, amounts and underlying dependency messages.

For source, image, Flux and transport problems, start with
`make go-svc-deploy-status SVC_NAME=payment` and compare the Flux source and applied revisions,
the release digest and the running Pod image ID with the intended release. When QA Flux, DNS or
registry state looks stale, apply the
[QA network recovery runbook](../../k8s/base-cluster-how-tos.md#qa-network-recovery) before
treating the failure as a Payment defect. In local-dev, `make go-svc-stop SVC_NAME=payment` with
the same coordinates and image selection scales only the Go Deployment to zero.

If QA recovery is needed, diagnose the exact applied configuration and release, then revert
`k8s/flux/qa/releases/payment/release.yaml` to the last verified bundle through a reviewed pull
request and Flux. Run [Observe QA](#observe-qa) with that bundle's revisions and digest. Do not
patch or scale the Flux-owned Deployment directly. Verify the applied revision, the running image and runtime
identity, health, and the intended worker ownership before resuming traffic.

## Dependency access

The workload reads three Secrets in its service namespace and nothing else. A missing or partial
Secret blocks deployment; do not start the workload with a substitute credential. The Payment
resource targets own the PostgreSQL logins, the enrollment, both database Secrets and the Kafka
trust copy. The MinIO reader is provisioned by hand below.

### PostgreSQL resources and schema

Every coordinate is explicit and must equal the selected environment's contract:

```bash
export PAYMENT_RESOURCE_ENV=local-dev PAYMENT_RESOURCE_CONTEXT=kind-local-dev-insurance-hub \
  PAYMENT_RESOURCE_DATA_NS=local-dev-all PAYMENT_RESOURCE_SVC_NS=local-dev-all \
  PAYMENT_RESOURCE_CLUSTER=local-dev-postgres-payment \
  PAYMENT_RESOURCE_DB_HOST=local-dev-postgres-payment-rw.local-dev-all.svc.cluster.local
make -C services/payment-service resource-inspect
PAYMENT_RESOURCE_CONFIRM=ensure-local-dev-payment-resources \
  make -C services/payment-service resource-ensure
PAYMENT_MIGRATION_OPERATION=status make -C services/payment-service migration
PAYMENT_MIGRATION_OPERATION=migrate PAYMENT_MIGRATION_CONFIRM=migrate-local-dev-payment-schema \
  make -C services/payment-service migration
make -C services/payment-service resource-verify
```

`resource-inspect` prints one JSON document and never mutates. `resource-ensure` publishes the
target enrollment `<environment>-payment-postgres-admin-target`, the Payment Kafka CA
`<environment>-payment-kafka-ca` copied from `<environment>-kafka-cluster-ca-cert`, and the
`<environment>-payment-postgres-migrator-creds` and `<environment>-payment-postgres-writer-creds`
Secrets before it creates the `go_payment_migrator` and `go_payment_writer` logins and the
`payment_admin.target_identity` marker, so an interrupted run is retried with the same
credentials. It then runs `resource-verify`. Each credential Secret holds only `database-url` and
`ca.crt`. An existing role without its Secret, a Secret not owned by Payment, a changed CNPG
cluster or a marker that differs from the enrollment stops it without a replacement.

Migration status reports `uninitialized` on a fresh database; `migrate` returns `version=1` and
status confirms it. The command runs the checkout's migrator through an owned port-forward to the
primary and writes the enrollment, CA and tunnel URL only to a private temporary directory.
`resource-verify` proves that the migrator can assume `payment` and that the writer reads every
Payment table and is denied DDL, `DELETE`, history reads and the owner role with SQLSTATE `42501`.

`go_payment_writer` connects to `payment` only: it owns no object, holds no role membership and
cannot create schemas or objects. The database owner `payment` keeps all schema authority. QA's
writer login and Secret were provisioned before these targets; `resource-ensure` refuses them
rather than adopting them, so do not run it in QA without a separately authorized proposal.

### MinIO reader

`payment-reader` may list and locate `payments-import`, get and put its objects, and delete exact
object versions. The pinned MinIO server requires both `s3:DeleteObjectVersion` and
`s3:DeleteObject` for that exact-version request and does not enforce its `s3:versionid` condition.
The policy therefore grants both actions on `payments-import/*`. This accepted learning-project
compatibility risk also permits current-name deletion within that prefix; the Payment importer
must always send the captured version ID and must never issue a current-name delete. The bucket
must have versioning enabled so a source replacement cannot be removed by an in-flight archive.
Configure a private `mc` alias for the tenant administrator from the
tenant's `<tenant namespace>-storage-config`
Secret, entering the credentials at the prompt, through a loopback port-forward to Service
`minio`. In QA, trust the tenant namespace `kube-root-ca.crt` and keep hostname verification.
Keep `endpoint` on the in-cluster Service port for the workload Secret. The administrative alias
uses the local forward's port instead; `mc --resolve` accepts a bare IP on the right and retains
port `19000` from that alias URL.

```bash
export ENV=local-dev CTX=kind-local-dev-insurance-hub SVC_NS=local-dev-all
# QA: export ENV=qa CTX=qa-insurance-hub SVC_NS=qa-svc
export MINIO_NS="$ENV-minio-payment"
umask 077 && work="$(mktemp -d)"
port=80 scheme=http; [ "$ENV" = qa ] && port=443 scheme=https
host="minio.$MINIO_NS.svc.cluster.local"
endpoint="$scheme://$host:$port"
admin_endpoint="$scheme://$host:19000"
kubectl --context "$CTX" -n "$MINIO_NS" port-forward --address 127.0.0.1 svc/minio 19000:"$port" &
minio_forward_pid=$!
mkdir -p "$work/mc/certs/CAs" && : > "$work/minio-ca.crt"
[ "$ENV" = qa ] && kubectl --context "$CTX" -n "$MINIO_NS" get configmap kube-root-ca.crt \
  -o jsonpath='{.data.ca\.crt}' > "$work/minio-ca.crt" && cp "$work/minio-ca.crt" "$work/mc/certs/CAs/"
mc() { command mc --config-dir "$work/mc" --resolve "$host:19000=127.0.0.1" "$@"; }
mc alias set payment-admin "$admin_endpoint"
mc version enable payment-admin/payments-import
mc version info payment-admin/payments-import
mc admin policy create payment-admin payment-reader \
  k8s/apps/svc/payment/minio/s3-policy-payments-import.json
openssl rand -hex 20 | tr -d '\n' > "$work/secret-key"
test "$(wc -c < "$work/secret-key")" -eq 40
printf '%s' payment-reader > "$work/access-key"
mc admin user add payment-admin   # enter payment-reader and the contents of $work/secret-key
mc admin policy attach payment-admin payment-reader --user payment-reader
printf '%s' "$endpoint" > "$work/endpoint"
kubectl --context "$CTX" -n "$SVC_NS" create secret generic "$ENV-minio-payment-reader-creds" \
  --from-file=endpoint="$work/endpoint" --from-file=access-key="$work/access-key" \
  --from-file=secret-key="$work/secret-key" --from-file=ca.crt="$work/minio-ca.crt"
```

The local-dev `ca.crt` is empty because local-dev MinIO serves HTTP; the workload reads it only
in QA through `MINIO_CA_FILE`.

### Access checks

`resource-verify` covers the PostgreSQL logins. Check the MinIO reader and the Secret key names
in the same shell before deployment.

```bash
mc admin user info payment-admin payment-reader
mc admin policy info payment-admin payment-reader --policy-file "$work/payment-reader-effective.json"
jq -S '(.Statement[].Action) |= sort | (.Statement[].Resource) |= sort |
  .Statement |= sort_by(.Resource | join(","))' \
  k8s/apps/svc/payment/minio/s3-policy-payments-import.json > "$work/payment-reader-expected.json"
jq -S '(.Statement[].Action) |= sort | (.Statement[].Resource) |= sort |
  .Statement |= sort_by(.Resource | join(","))' \
  "$work/payment-reader-effective.json" > "$work/payment-reader-observed.json"
cmp "$work/payment-reader-expected.json" "$work/payment-reader-observed.json"
kubectl --context "$CTX" -n "$SVC_NS" get secret "$ENV-payment-postgres-writer-creds" \
  "$ENV-minio-payment-reader-creds" "$ENV-payment-kafka-ca" \
  -o go-template='{{range .items}}{{.metadata.name}}:{{range $key, $_ := .data}} {{$key}}{{end}}{{"\n"}}{{end}}'
kill "$minio_forward_pid"
wait "$minio_forward_pid" || true
rm -rf -- "$work"
```

The MinIO user must be enabled with only policy `payment-reader`, and the normalized effective
policy must match the checked-in six-action policy byte for byte. Bucket versioning must report
`Enabled`. Effective qualification must then use the workload Secret—not the administrative alias—to
exercise GetBucketLocation, ListBucket, PutObject, GetObject and DeleteObjectVersion on one uniquely
prefixed synthetic object. Capture the version ID returned by PutObject and delete that exact
version. Verify the object is absent afterward and that ListBucket is denied on a known outside
bucket. Do not repeat the known current-name delete capability; remove every owned synthetic
resource before recording success. The Secrets must carry exactly `database-url,ca.crt`,
`endpoint,access-key,secret-key,ca.crt` and `ca.crt`; read the key names only, never print the
values. The workload's own startup checks then prove the connection, bucket list and topic metadata
from inside the Pod.
