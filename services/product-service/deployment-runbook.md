<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Product deployment and database initialization](#product-deployment-and-database-initialization)
  - [Ownership and release contract](#ownership-and-release-contract)
  - [Time and lifecycle budgets](#time-and-lifecycle-budgets)
  - [Repository and disposable validation](#repository-and-disposable-validation)
  - [Select and verify an environment](#select-and-verify-an-environment)
  - [Provision and verify roles, marker, and Secrets](#provision-and-verify-roles-marker-and-secrets)
  - [Build and initialize local-dev](#build-and-initialize-local-dev)
  - [Publish and stage the QA release](#publish-and-stage-the-qa-release)
    - [Promote a manifest-only QA change](#promote-a-manifest-only-qa-change)
    - [Retry the same QA release](#retry-the-same-qa-release)
  - [Operate and verify QA](#operate-and-verify-qa)
  - [Verify API access](#verify-api-access)
  - [Abort, stop, and restoration](#abort-stop-and-restoration)
  - [Credential rotation and revocation](#credential-rotation-and-revocation)
  - [Evidence and handoff](#evidence-and-handoff)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Product deployment and database initialization

Use this runbook to provision Product database access, deploy the catalog API, verify a release,
or recover from an initialization or rollout failure. Run commands from the repository root.
Prepare the pinned tools and the target cluster using [CONTRIBUTING](../../CONTRIBUTING.md) and
the [cluster setup guide](../../k8s/cluster-apps-how-tos.md). Use the
[service resource administration guide](../../docs/go-implementation/dependency-resource-administration.md)
for the shared role and Secret interface.

The API uses only the reader Secret. Database migration and base-catalog seeding run in a separate
bounded Job before the matching API release. Verify local-dev and QA independently with access to
the selected environment. Merging repository changes does not authorize manual cluster operations.

## Ownership and release contract

| Resource or action | Owner and boundary |
| --- | --- |
| Product database and bootstrap owner | CloudNativePG/platform automation; application tooling does not create or replace the database |
| Reader, migrator, seeder, target marker, and workload Secrets | Product module `resource-*` targets; explicit environment coordinates and administrative cluster access required |
| Schema/history | `/product-migrate`; the migrator login may `SET ROLE product`, while the API and seeder cannot |
| Base catalog | `/product-seed` with its embedded catalog; insert-only and non-production enrollment required |
| Initialization Job | Product administration overlay; migration init container then seed container, separate credentials, 300-second deadline, no TTL; its NetworkPolicy admits no ingress and allows egress only to DNS and the Product CNPG Pods on port 5432 |
| API | Stable local/QA Go Product owner; reader Secret only |
| QA release tuple | **Go Service Release**; immutable Product source, exact image digest, release-specific prerequisite, and stable API dependency |
| QA release owner | `./releases/product/release.yaml` in `k8s/flux/qa/kustomization.yaml`; exact source, initialization prerequisite, and stable API owner |

Release identity is the SHA-256 of the full configuration revision (source commit), image digest,
migration and catalog SHA-256 values, target-contract revision, credential revision, and normalized
migration timeout. The image source revision is recorded beside it but is not an identity input,
because the digest already fixes the image. Resource names use its collision-checked 16-hex prefix. Equivalent timeout spellings such as
`120s` and `2m` produce the same identity. A changed effective input produces a new identity.

The release-specific source is `qa-product-release-<id>`. QA initialization is
`qa-product-init-<id>-a<attempt>` and the stable API owner is `qa-product-api`. Both use the same
immutable source and image digest. The API depends on that exact initialization owner. An earlier
successful Job cannot unlock a new release.

## Time and lifecycle budgets

| Operation | Bound |
| --- | --- |
| Migration overall | Default `120s`; greater than zero and at most `180s` |
| Database connection | 5 seconds within the remaining operation deadline |
| Advisory lock | 30 seconds maximum, with one-second probes |
| SQL statement / row or DDL lock | 15 seconds / 5 seconds |
| Seed overall | 60 seconds |
| Independent cleanup | 5 seconds |
| Job / termination grace | 300 seconds / 15 seconds |
| Flux prerequisite / local orchestration | 6 minutes / 7 minutes |

`product-migrate --timeout` establishes one deadline before connection and carries it through target
inspection and migration. It never extends an earlier caller deadline. Invalid, nonpositive, or
greater-than-`180s` values fail before connection. The 300-second Job budget reserves at least 60
seconds beyond the maximum migration and seed budgets for startup, cleanup, and termination.

Jobs use `restartPolicy: Never`, `backoffLimit: 0`, and no TTL. A failed or ambiguous attempt is
retained. Inspect it, correct the cause, and create a new attempt identity. Do not patch an immutable
Job, delete a failed Job automatically, or reuse an old success. Deleting the current successful Job
may cause Flux to recreate it; migration and seeding must replay safely.

## Repository and disposable validation

Run checks from the repository root. They install no tools and contact no shared database unless an
operator explicitly invokes a live role or deployment action.

```sh
make go-svc-image-check SVC_NAME=product
make go-svc-deploy-check SVC_NAME=product
make go-svc-deploy-test-tooling SVC_NAME=product
make go-svc-release-test
make go-svc-dispatch-test
make -C services/product-service resource-test-fast
make -C services/product-service resource-test-integration
```

## Select and verify an environment

The laptop runs local-dev and QA sequentially. Stop task-owned forwards and the previous environment
before switching. Recheck context, namespaces, CNPG identity and readiness, clock health, capacity,
source revision, image, catalog, roles, and unexpected writers after every switch.

| Input | local-dev | QA |
| --- | --- | --- |
| `DEPLOY_ENV` / `PRODUCT_RESOURCE_ENV` | `local-dev` | `qa` |
| Context | `kind-local-dev-insurance-hub` | `qa-insurance-hub` |
| Service namespace | `local-dev-all` | `qa-svc` |
| Data namespace | `local-dev-all` | `qa-data` |
| CNPG cluster | `local-dev-postgres-product` | `qa-postgres-product` |
| Database host | `local-dev-postgres-product-rw.local-dev-all.svc.cluster.local` | `qa-postgres-product-rw.qa-data.svc.cluster.local` |
| Reader Secret | `local-dev-product-postgres-reader-creds` | `qa-product-postgres-reader-creds` |
| API image | Source-matched `1.0.0-local.<12-hex-source>` tag | Published semantic tag with its recorded digest |

Export one complete selection. For local-dev:

```sh
export DEPLOY_ENV=local-dev
export DEPLOY_CONTEXT=kind-local-dev-insurance-hub
export DEPLOY_SVC_NS=local-dev-all
export DEPLOY_DATA_NS=local-dev-all
export DEPLOY_IMAGE_REF='insurance-hub-product-api:1.0.0-local.<12-hex-source>'

export PRODUCT_RESOURCE_ENV="$DEPLOY_ENV"
export PRODUCT_RESOURCE_CONTEXT="$DEPLOY_CONTEXT"
export PRODUCT_RESOURCE_SVC_NS="$DEPLOY_SVC_NS"
export PRODUCT_RESOURCE_DATA_NS="$DEPLOY_DATA_NS"
```

The resource targets reject a `PRODUCT_RESOURCE_*` value that differs from the service catalog
before any cluster contact. The CNPG cluster and host come from the catalog only, and the Secret
names follow the naming rule.

For QA, replace every environment-specific value above with the QA column and set the release
source and image variables as shown in
[Operate and verify QA](#operate-and-verify-qa). The deployment tool never changes the active
context or namespace and rejects coordinates that differ from the selected environment.

```sh
kubectl config use-context "$DEPLOY_CONTEXT"
kubectl config set-context --current --namespace="$DEPLOY_SVC_NS"
kubectl --context "$DEPLOY_CONTEXT" -n "$DEPLOY_DATA_NS" get cluster "${DEPLOY_ENV}-postgres-product"
```

Before administration, confirm that no unexpected writer/session or role membership can interfere.
Stop and report a mismatch. Do not scale, fence, delete, or repair an unexpected workload
automatically.

## Provision and verify roles, marker, and Secrets

Inventory and retain a sanitized snapshot before mutation:

```sh
make -C services/product-service resource-inspect
```

Provisioning creates or reconciles:

- `go_product_reader`: login, no inheritance, Product table read only;
- `go_product_migrator`: login, no inheritance, may `SET ROLE product` and cannot administer it;
- `go_product_seeder`: login, no inheritance, Product/history reads plus insert-only Product access
  after migration applies grants;
- `product_admin.target_identity`: a `postgres`-owned single-row marker with environment, generated
  instance UUID, CNPG Cluster UID, and seed policy;
- separate reader, migrator, seeder, and target Secrets in the service namespace.

Each credential Secret contains only `database-url` and `ca.crt`. The target Secret contains only
`target.json` and no credential. The API references only the reader Secret.

```sh
export PRODUCT_RESOURCE_CONFIRM="ensure-$PRODUCT_RESOURCE_ENV-product-resources"
make -C services/product-service resource-ensure
unset PRODUCT_RESOURCE_CONFIRM
make -C services/product-service resource-verify
make -C services/product-service resource-inspect
```

`resource-ensure` sets `statement_timeout = '6s'` on the reader. The value sits above
`DB_QUERY_TIMEOUT` (`5s`), so the service's own bound fires first, and below `REQUEST_TIMEOUT`
(`8s`); the migrator and seeder stay bounded by the Job deadline. `resource-inspect` reports the
role value as `statementTimeouts`. Rerun `resource-ensure` on an existing target to apply a changed
value; it keeps the credentials.

Verification opens new TLS connections with the actual Secrets. It requires the reader's
`statement_timeout` on the role and in a reader session, and requires the server to cancel a
statement that outlasts it (SQLSTATE `57014`). It proves reader access, reader write/DDL denial,
migrator owner-role assumption, seeder update/delete/DDL denial, and marker-write denial using
SQLSTATE `42501`. A role without its matching Secret, a changed CNPG UID, or a marker
that differs from its protected target is a recovery condition; provisioning does not silently
replace it.

If initial ensure commits roles but a later workload-Secret write or final contract check
fails, compensation deletes only Secrets written by that attempt, removes its target-marker row,
revokes its new membership, removes Product-database grants from its newly created roles, and drops
those roles. Pre-existing roles, privileges, Secrets, memberships, and marker rows remain unchanged.
The `product_admin` schema and empty marker table may remain as idempotent platform-owned scaffolding;
the failed target row does not. Inspect the reported failure before retrying the same provisioning
command. `resource-inspect` and `resource-verify` are read-only; the API never runs any of these
operations during startup.

## Build and initialize local-dev

Set `DEPLOY_IMAGE_REF` to `insurance-hub-product-api:1.0.0-local.<12-hex-source>` for the approved
image source. Build and inspect the image from that source revision. If it differs from the
deployment checkout, build in a separate checkout at that revision and return to the deployment
checkout before preflight and loading.

The local-dev overlay commits the placeholder runtime version `git-000000000000` and image tag
`1.0.0-local.000000000000` with pull policy `Never`. The guarded operations inject the selected
image, its `git-<12-hex-source>` runtime version and the Deployment version labels. The Deployment
selector is `app.kubernetes.io/name` and `app.kubernetes.io/component` only. Selectors are
immutable, so a live Deployment with a different selector stops preflight; replacing it needs a
reviewed, separately authorized deletion.

```sh
make go-svc-image-check SVC_NAME=product IMAGE_TAG="${DEPLOY_IMAGE_REF##*:}"
make go-svc-deploy-check SVC_NAME=product
make go-svc-deploy-preflight SVC_NAME=product
make go-svc-image-load SVC_NAME=product
```

The reviewed service catalog at `scripts/go/service/catalog.json` owns each deployment target.
For `product.deploymentTargets.local-dev.initialization`, set `migrationTimeout`, `targetRevision`,
`credentialRevision` and `attempt` before deploying. Increment `attempt` only after retaining and
inspecting a failed or ambiguous run. The same fields apply to every registered service and target;
there are no service-prefixed release variables.

`go-svc-deploy` verifies the administration profile, computes the full release identity from the
local image and repository assets, dry-runs and applies the release-specific Job, waits at most seven
minutes for that exact Job, re-verifies administration, then applies the API and waits for rollout.
The API step must leave the post-initialization catalog/schema identity unchanged.

```sh
make go-svc-deploy SVC_NAME=product
make go-svc-deploy-status SVC_NAME=product
make go-svc-deploy-verify SVC_NAME=product
```

For a fresh database, expect migration history version 1 and the four base products. On a migrated
database, a rerun keeps every existing row and definition and inserts only missing base products;
extra or modified rows are preserved. An existing table without migration history, an
incompatible schema or history, a target mismatch or unexpected permissions must abort before API
rollout.

## Publish and stage the QA release

A qualifying canonical `main` push runs **Go Service Release**. It builds once, publishes the
semantic and source tags, resolves the immutable image digest, and prepares the service's configured
`releaseTargets`. The workflow contains no Product or QA branches. Product currently selects `qa`
in `scripts/go/service/catalog.json`; its target configuration owns the bundle path, resource names,
time budgets, target/credential revisions and retry attempt.

For a target with a `bundle`, release preparation writes that bundle: its source, its
initialization owner when the target has `initialization`, and its stable API owner. For a target
without a bundle, the same tooling updates the configured overlay's semantic image tag. This
capability choice is explicit catalog data, not a service-name special case.

Before writing anything, release preparation checks the image's OCI revision against its source.
Every bundle document then records two revisions:

- **Image source revision** (`insurance-hub.io/image-source-revision`, the image's OCI revision).
  It identifies the executable. `PRODUCT_SERVICE_VERSION`, and so `SERVICE_VERSION`, the version
  labels and the telemetry `service.version`, is always `git-<first 12 hex of the image source>`.
- **Configuration revision** (GitRepository `spec.ref.commit` and
  `insurance-hub.io/source-revision`). It identifies the manifests and release assets Flux applies.
  Flux reports it as `qa-product-api`'s `lastAppliedRevision`.

An image release sets both to the same commit. A manifest-only promotion advances only the
configuration revision.

The shared implementation lives in `scripts/go/service/release.py` and
`scripts/go/service/deployment.py`. Product's entry point delegates to that lifecycle engine;
`services/product-service/scripts/product_deployment_checks.py` owns only the Product workload,
SQL, reader, gateway and compatibility checks. A future service registers targets and supplies its
own checks without copying release generation or Job ordering logic.

The administration Kustomize roots are `k8s/apps/svc/product/base/administration` and
`k8s/overlays/<environment>/svc/product/administration`. Parent API kustomizations deliberately
exclude those directories from `resources`; directory nesting does not enroll a Job in API rollout.

The [QA Flux root](../../k8s/flux/qa/kustomization.yaml) includes the Product bundle. Before
advancing it, confirm the configuration and image source revisions, image digest, migration/catalog
hashes, normalized timeout, target and credential revisions, Job name, source references, API
dependency, and absence of mutable tags. A successful release workflow does not prove QA can pull the image.

### Promote a manifest-only QA change

The [manifest-only promotion](../../docs/go-implementation/kubernetes-deployment.md#manifest-only-promotion) section of the Kubernetes deployment guide explains when this path applies, its
inputs, its stop conditions and its identity outcome. The commands below are this service's own.

**Go Service Release** runs only when a qualifying Go service build input changes. A reviewed
change limited to Kubernetes manifests, initialization configuration, or other release assets does
not publish an image or advance the immutable QA tuple automatically. If the existing Product image
is still the intended executable, promote the change through a reviewed pull request after it is
merged to canonical `main`. The promotion creates a new release identity from the later
configuration revision. It keeps the published version, the immutable image digest and the runtime
version.

Use a clean checkout at the exact canonical commit that owns the desired manifests. Fetch `main`,
resolve its full commit, and require that the checkout contains no tracked change:

```sh
git fetch origin main
source_commit="$(git rev-parse 'origin/main^{commit}')"
test "$(git rev-parse 'HEAD^{commit}')" = "$source_commit"
test -z "$(git status --porcelain --untracked-files=no)"
```

Select the image from the currently reviewed and qualified Product tuple, not from a mutable tag.
In `k8s/flux/qa/releases/product/release.yaml`, require the stable `qa-product-api` owner, its exact
prerequisite, and their release annotations to agree on `insurance-hub.io/image-digest`. Take
`qa-product-api`'s `images[0].newTag`, `images[0].digest` and
`insurance-hub.io/image-source-revision`. Then run the stop checks:

```sh
image='ghcr.io/igor-baiborodine/insurance-hub/product-api'
release_version='<images[0].newTag of qa-product-api>'
image_digest='<images[0].digest of qa-product-api>'
image_source='<insurance-hub.io/image-source-revision of qa-product-api>'
# The registry still resolves the published version to the pinned digest.
resolved_digest="$(docker buildx imagetools inspect "$image:$release_version" \
  --format '{{json .Manifest.Digest}}' | tr -d '"')"
test "$resolved_digest" = "$image_digest"
# The pinned image was built from the recorded image source.
test "$(docker buildx imagetools inspect "$image@$image_digest" \
  --format '{{index .Image.Config.Labels "org.opencontainers.image.revision"}}')" = "$image_source"
# No Product build input changed since the image source; such a change needs a release instead.
test -z "$(git diff --name-only "$image_source" "$source_commit" -- \
  services/product-service/Dockerfile services/product-service/.dockerignore \
  services/product-service/go.mod services/product-service/go.sum \
  services/product-service/cmd services/product-service/gen services/product-service/internal \
  ':(exclude,glob)services/product-service/**/*_test.go' \
  ':(exclude)services/product-service/internal/testing' \
  ':(exclude)services/product-service/internal/postgres/sql')"
```

Stop if the active tuple is unavailable, its source/init/API annotations disagree, any check fails,
or the image is no longer qualified for the desired manifests. Do not substitute `latest`, a source
tag, or a locally built image.

Generate the new tuple through the existing generic interface. `RELEASE_VERSION` identifies the
already published image version, which the bundle keeps as the image tag beside the pinned digest.
Preparation reads the image's OCI revision again and stops before writing if it differs from
`RELEASE_IMAGE_SOURCE_COMMIT`:

```sh
make go-svc-release-prepare \
  RELEASE_SERVICE=product RELEASE_TARGET=qa \
  RELEASE_REPOSITORY=igor-baiborodine/insurance-hub \
  RELEASE_VERSION="$release_version" \
  RELEASE_SOURCE_COMMIT="$source_commit" \
  RELEASE_IMAGE_SOURCE_COMMIT="$image_source" \
  RELEASE_IMAGE_DIGEST="$image_digest" \
  RELEASE_OUTPUT=/tmp/product-release-paths
```

Review the complete generated bundle and its exact output path before staging anything:

```sh
git diff --check -- k8s/flux/qa/releases/product/release.yaml
git diff -- k8s/flux/qa/releases/product/release.yaml
make go-svc-deploy-check SVC_NAME=product
make go-svc-release-test
```

Require all of the following before proposing the tuple:

- the new source annotation and GitRepository `spec.ref.commit` equal `source_commit`;
- every new `insurance-hub.io/image-source-revision` equals `image_source`, and
  `PRODUCT_SERVICE_VERSION` is `git-<first 12 hex of image_source>`;
- the init and API image digests equal the previously published `image_digest`, with
  `release_version` as their tag;
- the migration and catalog annotation hashes equal the files at `source_commit`;
- target revision, credential revision, normalized timeout, and configured attempt have only the
  changes intended by the reviewed manifest work;
- the new full release identity is consistent on its source, init owner, and stable API owner;
- the stable API owner depends on the new exact initialization owner; and
- the bundle holds only the new source, its initialization owner and the stable API owner.

Regenerating with the same inputs must be idempotent. The emitted NUL-delimited path list is for
exact Git staging; it is not approval to commit, push, or activate. Those actions remain separately
reviewed and authorized. After activation, use the QA checks below to prove that Flux applied the
new configuration revision while the running image digest and runtime version stayed unchanged.

### Retry the same QA release

A reviewed retry increments `product.deploymentTargets.qa.initialization.attempt` in the catalog,
then regenerates the same release through the generic interface:

```sh
make go-svc-release-prepare \
  RELEASE_SERVICE=product RELEASE_TARGET=qa \
  RELEASE_REPOSITORY=igor-baiborodine/insurance-hub \
  RELEASE_VERSION='<1.x-semantic-version>' \
  RELEASE_SOURCE_COMMIT='<full-configuration-revision>' \
  RELEASE_IMAGE_SOURCE_COMMIT='<full-image-source-revision>' \
  RELEASE_IMAGE_DIGEST='sha256:<64-hex-digest>' \
  RELEASE_OUTPUT=/tmp/product-release-paths
```

Take both revisions and the digest from the release being retried: its GitRepository
`spec.ref.commit`, its `insurance-hub.io/image-source-revision` and its `images[0].digest`. The
retry's bundle replaces the failed attempt's owner, and Flux then prunes its Job, so inspect that
Job and its logs first.

`RELEASE_TARGET` optionally selects one registered target; omitting it uses `releaseTargets`.
`RELEASE_OUTPUT` receives the exact NUL-delimited path list consumed by Git staging. It is not the
bundle destination: destinations come from the validated catalog. The local prepare command writes
files only; commit/push and live activation remain separately authorized actions.

Do this only after inspecting the retained failed Job and proving the correction. Do not change
configuration revision, image source, image digest, assets, revisions, or timeout while calling
the result a retry of the same release. A manifest-only promotion changes the configuration
revision and release identity; a retry keeps those identities fixed and changes only the configured
attempt.

## Operate and verify QA

Product already uses its release bundle as the QA owner. Before advancing it, provision and verify
the QA administration profile, record sanitized before state, verify the published digest is
pullable, and render the complete Flux and QA desired state. Review and publish the generated
release bundle through the normal Git workflow, then let Flux reconcile; do not apply the Job or
API directly. Observe the exact source, prerequisite, and stable API owners:

```sh
release_source='qa-product-release-<id>'
initialization_job='qa-product-init-<id>-a<attempt>'
kubectl --context qa-insurance-hub -n flux-system get gitrepository "$release_source"
kubectl --context qa-insurance-hub -n flux-system get kustomization \
  "$initialization_job" qa-product-api
kubectl --context qa-insurance-hub -n qa-svc get job "$initialization_job"
```

Require the source revision and applied revisions to match the tuple, the exact Job to complete,
and `qa-product-api` to report that exact prerequisite in `dependsOn`. Record the Pod image ID and
digest, role proof, schema/history, accepted catalog identity, gateway reads, NetworkPolicy, and
stable resource UIDs. Then run the guarded QA status and verification commands with the complete QA
selection. Direct QA deployment, image load, and stop remain forbidden.

Status and verification render the overlay at the configuration revision, as Flux does, so the
checkout must contain that commit (`git fetch origin main`). Set `DEPLOY_SOURCE_REVISION` to the
full configuration revision reported by Flux, which equals
`qa-product-api`'s `insurance-hub.io/source-revision`. Set `DEPLOY_IMAGE_SOURCE_REVISION` to its
`insurance-hub.io/image-source-revision`, `RELEASE_VERSION` to its `images[0].newTag`, and
`DEPLOY_IMAGE_DIGEST` to its `images[0].digest`. The image is pinned as
`<registry>:<version>@<digest>`. Status and verification require these:

- the substituted runtime version is `git-<first 12 hex of DEPLOY_IMAGE_SOURCE_REVISION>`;
- every running, non-terminating `product-api` Pod reports that digest as its `imageID`, either
  bare or repository-qualified (`<repository>@<digest>`).

```sh
export DEPLOY_SOURCE_REVISION='<full-configuration-revision>'
export DEPLOY_IMAGE_SOURCE_REVISION='<full-image-source-revision>'
export RELEASE_VERSION='<published-1.x-version>'
export DEPLOY_IMAGE_DIGEST='sha256:<64-hex-release-digest>'
export DEPLOY_IMAGE_REF="ghcr.io/igor-baiborodine/insurance-hub/product-api:$RELEASE_VERSION@$DEPLOY_IMAGE_DIGEST"
make go-svc-deploy-status SVC_NAME=product
make go-svc-deploy-verify SVC_NAME=product
```

## Verify API access

The deploy verifier checks rendered and live access resources, the restricted database reader,
and catalog reads. For a separate HTTP/gRPC probe against a running instance, select the same
Kubernetes context and service namespace. Start these loopback-only forwards in separate
terminals with the same environment selection. Change the local ports if they are in use.

```sh
kubectl --context "$DEPLOY_CONTEXT" -n "$DEPLOY_SVC_NS" port-forward \
  --address 127.0.0.1 "svc/${DEPLOY_ENV}-product-api" 18080:80 19090:9090
```

```sh
kubectl --context "$DEPLOY_CONTEXT" -n "$DEPLOY_SVC_NS" port-forward \
  --address 127.0.0.1 "svc/${DEPLOY_ENV}-product-api-management" 18081:8081
```

```sh
unset PRODUCT_DATABASE_URL
export PRODUCT_SECURITY_EXPECTED_ENV="$DEPLOY_ENV"
export PRODUCT_SECURITY_TARGET_CONTEXT="$DEPLOY_CONTEXT"
export PRODUCT_SECURITY_TARGET_NAMESPACE="$DEPLOY_SVC_NS"
export PRODUCT_SECURITY_HTTP_ENDPOINT='http://127.0.0.1:18080'
export PRODUCT_SECURITY_GRPC_ENDPOINT='127.0.0.1:19090'
export PRODUCT_SECURITY_HEALTH_ENDPOINT='http://127.0.0.1:18081'
make -C services/product-service security-verify
```

Close any forwards you opened. Endpoint probes do not establish caller isolation on their own.
Verify the live NetworkPolicy and gateway allowlist separately using the deploy verifier.

## Abort, stop, and restoration

Abort on target/Cluster UID mismatch, incomplete role/Secret pairs, unexpected writer,
schema/history incompatibility, catalog drift, failed Job, image/source mismatch, or unavailable
release. Retain the failed Job and sanitized observations.

For an initialization failure:

1. Inspect Job conditions, events, redacted logs, target identity, role verification, and catalog
   snapshot. Never print Secret YAML or credential-bearing URLs.
2. Fix the external cause without destructive down migration, reset, or catalog overwrite.
3. Generate a new attempt identity with the same release inputs and review the tuple.
4. Reconcile and prove safe replay plus unchanged pre-existing catalog values.

API rollback selects a previously qualified Go image compatible with migration version 1. It does
not roll back schema, delete history, or reseed over existing rows. Backup restoration
is a separate platform operation. Keep the current and immediately previous successful release and
all unresolved failures. Prune older release Jobs/sources only after no dependency references them
and required evidence is retained.

Local `go-svc-stop` scales only the Go API to zero and preserves Product data; it does not provide a
serving fallback. Restore the accepted Go release through the guarded deployment path. In QA, change
the reviewed release tuple or activation resource through Git and Flux; never suspend reconciliation
or manufacture rollback with direct apply.

## Credential rotation and revocation

Resource rotation covers the reader, migrator, and seeder together and uses a protected unused
recovery file. A new pod-template credential revision is required so new API Pods and
administration Jobs open connections with the new Secrets.

```sh
export PRODUCT_RESOURCE_RECOVERY_FILE='/absolute/private-directory/product-before-rotation.json'
export PRODUCT_RESOURCE_CONFIRM="rotate-$PRODUCT_RESOURCE_ENV-product-resources"
make -C services/product-service resource-rotate
unset PRODUCT_RESOURCE_CONFIRM
make -C services/product-service resource-verify
```

Retain the mode-0600 recovery file through successful Job/API validation, then dispose of it
through the credential owner. Rotation attempts automatic restoration on partial failure; inspect
the result before retrying.

Resource revocation is a deliberate decommissioning action. It requires no Product API Deployment
or initialization Jobs to exist and exact confirmation:

```sh
export PRODUCT_RESOURCE_CONFIRM="revoke-$PRODUCT_RESOURCE_ENV-product-resources"
make -C services/product-service resource-revoke
unset PRODUCT_RESOURCE_CONFIRM
```

It removes the three roles, their workload Secrets, and the target-marker row/Secret while
preserving schema, history, and catalog data. It is not routine cleanup after a successful release.

## Evidence and handoff

Keep a sanitized operation record. Include UTC time, context and
namespaces, CNPG name/UID, target-contract and credential revisions, full source revision, image
reference/digest/ID, migration/catalog hashes, normalized timeout, release ID and attempt, Flux
source/applied revisions, Job UID/result, API Pod UIDs, role/SQLSTATE proof, schema/history/catalog
identity, gateway and network-policy observations, commands, outcomes, and cleanup.

Never retain passwords, tokens, credential-bearing URLs, raw Secrets, or full product definitions.
Separate offline render, fake-adapter, disposable Flux/CNPG, local-dev, and QA evidence. A later
environment cannot inherit an earlier environment's result, and an unexecuted live gate remains
open.
