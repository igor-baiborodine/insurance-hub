<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Chat deployment runbook](#chat-deployment-runbook)
  - [Targets](#targets)
  - [Validate source](#validate-source)
  - [Deploy local-dev](#deploy-local-dev)
  - [Observe QA](#observe-qa)
    - [Promote a manifest-only QA change](#promote-a-manifest-only-qa-change)
  - [Failure and recovery](#failure-and-recovery)
  - [Evidence](#evidence)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Chat deployment runbook

This runbook covers normal Go Chat validation, local deployment, QA observation, recovery and
evidence. Image publication, shared-environment access and mutations require separate authorization.
Use the companion [observability runbook](observability-runbook.md) for monitoring operations.

## Targets

| Environment | Mode | Context | Namespace | Service |
| --- | --- | --- | --- | --- |
| local-dev | direct | `kind-local-dev-insurance-hub` | `local-dev-all` | `local-dev-chat-api` |
| QA | Flux | `qa-insurance-hub` | `qa-svc` | `qa-chat-api` |

Both renders require one replica and the `Recreate` strategy.

QA is owned by Chat's release bundle, `k8s/flux/qa/releases/chat/release.yaml`, which the
`flux-system` Kustomization applies. The bundle holds one GitRepository pinned to a full commit and
the stable `qa-chat-api` owner for `./k8s/overlays/qa/svc/chat`, with the image pinned as
`<registry>:<version>@<digest>`. Merging a change to `main` does not change QA; only a new bundle
does. Every bundle document records two revisions:

- **Image source revision** (`insurance-hub.io/image-source-revision`, the image's OCI revision).
  It identifies the executable. `CHAT_SERVICE_VERSION`, and so `SERVICE_VERSION`, the version
  labels and the telemetry `service.version`, is always `git-<first 12 hex of the image source>`.
- **Configuration revision** (GitRepository `spec.ref.commit` and
  `insurance-hub.io/source-revision`). It identifies the manifests Flux applies. Flux reports it
  as `qa-chat-api`'s `lastAppliedRevision`.

QA changes on two paths. Both write the bundle through `make go-svc-release-prepare`:

- **Image release.** A `main` push that changes Chat build inputs runs the Go Service Release. It
  publishes the image, then writes the bundle at that commit, so both revisions are equal.
- **Manifest-only promotion.** A reviewed pull request advances the configuration revision and
  keeps the published version, digest and runtime version. See
  [Promote a manifest-only QA change](#promote-a-manifest-only-qa-change).

## Validate source

Run the focused owners from the repository root:

```sh
make -C services/chat-service check FORMAT_SCOPE=all
make go-svc-image-check SVC_NAME=chat
make go-svc-deploy-check SVC_NAME=chat
make go-svc-deploy-test-tooling SVC_NAME=chat
make go-svc-deploy-smoke SVC_NAME=chat
```

The smoke target owns and removes its disposable Kind namespace. It does not mutate `local-dev-all`
or QA.

Record the accepted full source revision, `git-<first-12>` version, digest-qualified image reference
and `sha256:` registry digest. Reject placeholder, tag-only or mismatched values. OCI labels, runtime
configuration and the running image must identify the same accepted source.

## Deploy local-dev

Use the guarded direct-deployment sequence only with local-dev mutation authority:

```sh
export DEPLOY_ENV=local-dev
export DEPLOY_CONTEXT=kind-local-dev-insurance-hub
export DEPLOY_SVC_NS=local-dev-all
export DEPLOY_DATA_NS=local-dev-all
: "${DEPLOY_IMAGE_REF:?set the exact accepted source-derived image reference}"
export DEPLOY_PREVIOUS_IMAGE_REF="$(kubectl --context "$DEPLOY_CONTEXT" \
  -n "$DEPLOY_SVC_NS" get deployment/local-dev-chat-api \
  -o jsonpath='{.spec.template.spec.containers[0].image}')"
make go-svc-deploy-preflight SVC_NAME=chat
make go-svc-image-load SVC_NAME=chat
make go-svc-deploy SVC_NAME=chat
unset DEPLOY_PREVIOUS_IMAGE_REF
make go-svc-deploy-status SVC_NAME=chat
make go-svc-deploy-verify SVC_NAME=chat
```

`go-svc-stop SVC_NAME=chat` scales the Go Deployment to zero. It does not remove the namespace or
repository assets.

## Observe QA

QA desired state is Flux-owned. Do not run image-load, deploy or stop against QA, and do not patch
the Deployment. After the reviewed bundle is reconciled, use authorized status and verification.

Read the stable API owner `qa-chat-api` in the bundle:

- set `DEPLOY_IMAGE_SOURCE_REVISION` to its `insurance-hub.io/image-source-revision`;
- set `DEPLOY_SOURCE_REVISION` to its `insurance-hub.io/source-revision`;
- set `RELEASE_VERSION` to its `images[0].newTag`, and `DEPLOY_IMAGE_DIGEST` to its
  `images[0].digest`.

Status and verification render the overlay at the configuration revision, as Flux does, so the
checkout must contain that commit. They require these:

- `qa-chat-api` is Ready at the configuration revision;
- the ready Pod runs the pinned digest;
- the runtime version is `git-<first 12 hex of DEPLOY_IMAGE_SOURCE_REVISION>`.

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
export DEPLOY_IMAGE_REF="ghcr.io/igor-baiborodine/insurance-hub/chat-api:$RELEASE_VERSION@$DEPLOY_IMAGE_DIGEST"
kubectl --context qa-insurance-hub -n flux-system get kustomization qa-chat-api
make go-svc-deploy-status SVC_NAME=chat
make go-svc-deploy-verify SVC_NAME=chat
```

Repair QA through reviewed Git and Flux. Never live-patch the workload or public route.

### Promote a manifest-only QA change

The [manifest-only promotion](../../docs/go-implementation/kubernetes-deployment.md#manifest-only-promotion) section of the Kubernetes deployment guide explains when this path applies, its
inputs, its stop conditions and its identity outcome. The commands below are this service's own.

Use this when a reviewed change merged to `main` touches only Chat manifests, and the published
image is still the intended executable. The promotion advances the configuration revision to the
later commit, and keeps the published version, digest and runtime version. No image is built.

Start from a clean checkout at the canonical commit that owns the desired manifests. Take
`images[0].newTag`, `images[0].digest` and `insurance-hub.io/image-source-revision` from
`qa-chat-api` in `k8s/flux/qa/releases/chat/release.yaml`. Then run the stop checks:

```sh
git fetch origin main
source_commit="$(git rev-parse 'origin/main^{commit}')"
test "$(git rev-parse 'HEAD^{commit}')" = "$source_commit"
test -z "$(git status --porcelain --untracked-files=no)"
image=ghcr.io/igor-baiborodine/insurance-hub/chat-api
release_version='<images[0].newTag of qa-chat-api>'
image_digest='<images[0].digest of qa-chat-api>'
image_source='<insurance-hub.io/image-source-revision of qa-chat-api>'
# The registry still resolves the published version to the pinned digest.
test "$(docker buildx imagetools inspect "$image:$release_version" \
  --format '{{json .Manifest.Digest}}' | tr -d '"')" = "$image_digest"
# The pinned image was built from the recorded image source.
test "$(docker buildx imagetools inspect "$image@$image_digest" \
  --format '{{index .Image.Config.Labels "org.opencontainers.image.revision"}}')" = "$image_source"
# No Chat build input changed since the image source; such a change needs a release instead.
test -z "$(git diff --name-only "$image_source" "$source_commit" -- \
  services/chat-service/Dockerfile services/chat-service/.dockerignore \
  services/chat-service/go.mod services/chat-service/go.sum \
  services/chat-service/cmd services/chat-service/gen services/chat-service/internal \
  ':(exclude,glob)services/chat-service/**/*_test.go' \
  ':(exclude)services/chat-service/internal/testing')"
```

Stop if any check fails. Generate the bundle, then review it. Preparation reads the image's OCI
revision again, and stops before writing if it differs from `RELEASE_IMAGE_SOURCE_COMMIT`:

```sh
make go-svc-release-prepare \
  RELEASE_SERVICE=chat RELEASE_TARGET=qa \
  RELEASE_REPOSITORY=igor-baiborodine/insurance-hub \
  RELEASE_VERSION="$release_version" \
  RELEASE_SOURCE_COMMIT="$source_commit" \
  RELEASE_IMAGE_SOURCE_COMMIT="$image_source" \
  RELEASE_IMAGE_DIGEST="$image_digest" \
  RELEASE_OUTPUT=/tmp/chat-release-paths
git diff --check -- k8s/flux/qa/releases/chat/release.yaml
git diff -- k8s/flux/qa/releases/chat/release.yaml
make go-svc-deploy-check SVC_NAME=chat
```

Require all of the following before proposing the bundle:

- the bundle holds exactly one GitRepository and `qa-chat-api`, with no `dependsOn`;
- the GitRepository `spec.ref.commit` and every `insurance-hub.io/source-revision` equal
  `source_commit`;
- every `insurance-hub.io/image-source-revision` equals `image_source`;
- the image keeps `image_digest`, with `release_version` as its tag;
- `CHAT_SERVICE_VERSION` is `git-<first 12 hex of image_source>`.

Commit only the emitted bundle path through a reviewed pull request. Merging it is a separately
authorized QA activation. After Flux applies it, run [Observe QA](#observe-qa) with
`DEPLOY_SOURCE_REVISION="$source_commit"` and `DEPLOY_IMAGE_SOURCE_REVISION="$image_source"`.
The digest and runtime version must be unchanged, and `qa-chat-api` must report `source_commit`
as its `lastAppliedRevision`.

## Failure and recovery

Stop for a wrong target, source, version, digest, Pod inventory, strategy, readiness state or public
route. Preserve the first failure before recovery.

For local-dev, restore the captured accepted image through the same preflight, load, deploy, status
and verify targets. For QA, revert the bundle to the last verified release through a reviewed pull
request and allow Flux to reconcile.
Do not broaden a recovery action beyond Chat-owned resources.

## Evidence

Record only safe operational data:

- intended source revision and `git-<12>` version;
- mutable and digest-qualified image references, OCI identity and registry digest;
- environment, context, namespace and Service;
- the image source revision, the configuration revision and the applied revision for QA;
- Deployment UID, ready Pod UID, running image identity and runtime service version; and
- validation, deployment, verification, recovery and cleanup results.

Do not record credentials or message payloads. Report blocked or unavailable live evidence honestly.
