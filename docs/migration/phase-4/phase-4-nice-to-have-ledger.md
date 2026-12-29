<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Phase 4 nice-to-have requirements ledger](#phase-4-nice-to-have-requirements-ledger)
  - [Maintaining the ledger](#maintaining-the-ledger)
  - [Sub-epic 4.2 Product catalog read pilot in Go](#sub-epic-42-product-catalog-read-pilot-in-go)
    - [Issue 134 Deploy Product Go alongside Java](#issue-134-deploy-product-go-alongside-java)
      - [issue-134-N01 Go package publication](#issue-134-n01-go-package-publication)
      - [issue-134-N02 Source metadata and release evidence](#issue-134-n02-source-metadata-and-release-evidence)
      - [issue-134-N03 Immutable digest verification and QA pinning](#issue-134-n03-immutable-digest-verification-and-qa-pinning)
      - [issue-134-N04 Historical-revision recovery](#issue-134-n04-historical-revision-recovery)
      - [issue-134-N05 Serialized and idempotent release repair](#issue-134-n05-serialized-and-idempotent-release-repair)
      - [issue-134-N06 Full validation replay during publication](#issue-134-n06-full-validation-replay-during-publication)
      - [issue-134-N07 Hosted disposable deployment validation](#issue-134-n07-hosted-disposable-deployment-validation)
      - [issue-134-N08 Signed supply-chain evidence](#issue-134-n08-signed-supply-chain-evidence)
    - [Issue 135 Product observability through Alloy](#issue-135-product-observability-through-alloy)
      - [issue-135-N01 Persistent local observability stack](#issue-135-n01-persistent-local-observability-stack)
      - [issue-135-N02 External alert notifications](#issue-135-n02-external-alert-notifications)
      - [issue-135-N03 Advanced trace sampling](#issue-135-n03-advanced-trace-sampling)
      - [issue-135-N04 Enhanced navigation between signals](#issue-135-n04-enhanced-navigation-between-signals)
      - [issue-135-N05 Extended runtime and database diagnostics](#issue-135-n05-extended-runtime-and-database-diagnostics)
      - [issue-135-N06 Production SLO and capacity analysis](#issue-135-n06-production-slo-and-capacity-analysis)
    - [Issue 154 Upgrade the QA observability platform](#issue-154-upgrade-the-qa-observability-platform)
      - [issue-154-N01 Rotate Loki MinIO service credentials](#issue-154-n01-rotate-loki-minio-service-credentials)
    - [Issue 156 Simplify CI workflows](#issue-156-simplify-ci-workflows)
      - [issue-156-N01 Automatic added-module selection](#issue-156-n01-automatic-added-module-selection)
      - [issue-156-N02 Automatic removed-module outcome](#issue-156-n02-automatic-removed-module-outcome)
      - [issue-156-N03 Module move and identity correlation](#issue-156-n03-module-move-and-identity-correlation)
    - [Issue 174 Standardize auxiliary tooling on Python](#issue-174-standardize-auxiliary-tooling-on-python)
      - [issue-174-N01 Python static-check CI workflow](#issue-174-n01-python-static-check-ci-workflow)
  - [Sub-epic 4.3 Shared Go runtime and further service migrations](#sub-epic-43-shared-go-runtime-and-further-service-migrations)
    - [Issue 214 Share Go service runtime foundations](#issue-214-share-go-service-runtime-foundations)
      - [issue-214-N01 gRPC deadline and drain helpers](#issue-214-n01-grpc-deadline-and-drain-helpers)
      - [issue-214-N02 Shared disposable test support](#issue-214-n02-shared-disposable-test-support)
      - [issue-214-N03 Shared integration client configuration](#issue-214-n03-shared-integration-client-configuration)
    - [Issue 215 Migrate policy-search along the shared Go runtime](#issue-215-migrate-policy-search-along-the-shared-go-runtime)
      - [issue-215-N01 Search pagination and streaming](#issue-215-n01-search-pagination-and-streaming)
      - [issue-215-N03 Search relevance and user experience](#issue-215-n03-search-relevance-and-user-experience)
      - [issue-215-N04 Per-agent policy-search authorization](#issue-215-n04-per-agent-policy-search-authorization)
      - [issue-215-N05 Dashboard migration using policy-search lessons](#issue-215-n05-dashboard-migration-using-policy-search-lessons)
      - [issue-215-N06 Remaining business-service migrations](#issue-215-n06-remaining-business-service-migrations)
      - [issue-215-N07 Evidence-based persistence evolution](#issue-215-n07-evidence-based-persistence-evolution)
      - [issue-215-N08 Bounded search caching](#issue-215-n08-bounded-search-caching)
      - [issue-215-N09 Phase 5 identity and edge modernization](#issue-215-n09-phase-5-identity-and-edge-modernization)
      - [issue-215-N10 Compatibility-driven platform and dependency upgrades](#issue-215-n10-compatibility-driven-platform-and-dependency-upgrades)
      - [issue-215-N11 Durable policy event publication](#issue-215-n11-durable-policy-event-publication)
      - [issue-215-N12 Additional guarded search administration automation](#issue-215-n12-additional-guarded-search-administration-automation)
      - [issue-215-N13 Java policy-search retirement](#issue-215-n13-java-policy-search-retirement)
      - [issue-215-N14 Authoritative Go-era recovery](#issue-215-n14-authoritative-go-era-recovery)
      - [issue-215-N15 Policy event commit-failure telemetry](#issue-215-n15-policy-event-commit-failure-telemetry)
  - [Sub-epic 4.4 Dashboard migration to Go](#sub-epic-44-dashboard-migration-to-go)
    - [Issue 266 Migrate Dashboard using Policy Search principles](#issue-266-migrate-dashboard-using-policy-search-principles)
      - [issue-266-N01 Dashboard analytics corrections](#issue-266-n01-dashboard-analytics-corrections)
      - [issue-266-N02 Additional Dashboard analytics and delivery capabilities](#issue-266-n02-additional-dashboard-analytics-and-delivery-capabilities)
      - [issue-266-N04 Dashboard recovery and stronger event guarantees](#issue-266-n04-dashboard-recovery-and-stronger-event-guarantees)
    - [Issue 247 Centralize reusable Go-service repository tooling](#issue-247-centralize-reusable-go-service-repository-tooling)
      - [issue-247-N01 Docker Bake orchestration](#issue-247-n01-docker-bake-orchestration)
      - [issue-247-N02 Internal builder and runtime base image](#issue-247-n02-internal-builder-and-runtime-base-image)
    - [Issue 288 Exact Dashboard monetary storage](#issue-288-exact-dashboard-monetary-storage)
      - [issue-288-N01 Exact monetary storage and aggregation semantics](#issue-288-n01-exact-monetary-storage-and-aggregation-semantics)
  - [Sub-epic 4.6 Chat migration to Go](#sub-epic-46-chat-migration-to-go)
    - [Issue 388 Migrate Chat to Go and retire its Java service](#issue-388-migrate-chat-to-go-and-retire-its-java-service)
      - [issue-388-N01 Shared fanout and multi-replica ordering](#issue-388-n01-shared-fanout-and-multi-replica-ordering)
      - [issue-388-N02 Persistent chat history and retention](#issue-388-n02-persistent-chat-history-and-retention)
      - [issue-388-N03 Internal gRPC streaming API](#issue-388-n03-internal-grpc-streaming-api)
  - [Sub-epic 4.8 Policy migration to Go](#sub-epic-48-policy-migration-to-go)
    - [Issue 439 Establish Policy storage and failure baselines](#issue-439-establish-policy-storage-and-failure-baselines)
      - [issue-439-N01 Repeat-safe termination commands](#issue-439-n01-repeat-safe-termination-commands)
      - [issue-439-N02 Concurrent termination protection](#issue-439-n02-concurrent-termination-protection)
      - [issue-439-N03 Explicit natural-expiry termination semantics](#issue-439-n03-explicit-natural-expiry-termination-semantics)
    - [Issue 440 Adopt the Policy PostgreSQL schema and data](#issue-440-adopt-the-policy-postgresql-schema-and-data)
      - [issue-440-N01 Align PostgreSQL CA and managed-Secret boundaries](#issue-440-n01-align-postgresql-ca-and-managed-secret-boundaries)
  - [Sub-epic 4.10 Go service standardization](#sub-epic-410-go-service-standardization)
    - [Issue 550 Start Kafka consumers from the earliest offset](#issue-550-start-kafka-consumers-from-the-earliest-offset)
      - [issue-550-N01 Long consumer offset retention](#issue-550-n01-long-consumer-offset-retention)
      - [issue-550-N02 Policy Search offset reset warning](#issue-550-n02-policy-search-offset-reset-warning)
      - [issue-550-N03 Shared Kafka consumer options](#issue-550-n03-shared-kafka-consumer-options)
      - [issue-550-N04 Dead-letter topic for malformed records](#issue-550-n04-dead-letter-topic-for-malformed-records)
    - [Issue 519 Align service-specific capabilities and their deployment resources](#issue-519-align-service-specific-capabilities-and-their-deployment-resources)
      - [issue-519-N02 Credential rotation for every credentialed service](#issue-519-n02-credential-rotation-for-every-credentialed-service)
    - [Issue 520 Make business capabilities visible in each Go service](#issue-520-make-business-capabilities-visible-in-each-go-service)
      - [issue-520-N01 Automated import-direction check](#issue-520-n01-automated-import-direction-check)
  - [Ad hoc repository improvements](#ad-hoc-repository-improvements)
    - [Commit-message policy enforcement](#commit-message-policy-enforcement)
      - [adhoc-commit-msg-N01 Commit-message hook](#adhoc-commit-msg-n01-commit-message-hook)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Phase 4 nice-to-have requirements ledger

This ledger tracks optional improvements identified during Phase 4 ticket scoping, grouped by
their originating sub-epic and ticket. It preserves the requirement, reason for deferral, and
evidence needed if the improvement is selected later.

An entry does not add work to a ticket's accepted mandatory scope or block its completion.
Selecting an entry for delivery requires updating the receiving ticket's scope and acceptance
criteria. Mandatory requirements and unresolved completion blockers belong in their owning
ticket, not in this ledger.

## Maintaining the ledger

- Add a sub-epic section and a ticket subsection when optional requirements are identified.
  Keep entries under their originating ticket even if a different ticket later implements them.
- Use stable IDs in the form `issue-<number>-N<nn>` for ticket-originated entries and
  `adhoc-<topic>-N<nn>` for repository improvements without a ticket. Preserve IDs from the source
  requirements; assign the next unused number within that source or topic to new entries and never
  reuse a retired ID.
- For each entry, record the requirement, deferral rationale, reconsideration trigger, and
  acceptance evidence. Treat triggers as planning guidance, not automatic commitments.
- Maintain status and follow-up links in the ticket's index. When scheduling work, link the
  receiving ticket and record the decision date. When closing an entry, record the date and
  delivery evidence or the reason it was dropped. Retain the entry for traceability.
- If another ticket identifies the same improvement, reference the existing entry and add that
  ticket as a related source instead of creating a duplicate. Do not infer optional requirements
  for tickets whose scope has not yet been reviewed.

| Status | Meaning |
| --- | --- |
| Deferred | Retained for future consideration; no delivery commitment. |
| Scheduled | Included in an identified ticket's accepted delivery scope. |
| Delivered | Acceptance evidence is linked and the selected work is complete. |
| Dropped | Deliberately declined or superseded; the reason or replacement is recorded. |

## Sub-epic 4.2 Product catalog read pilot in Go

Parent: [issue 130](https://github.com/igor-baiborodine/insurance-hub/issues/130),
“Implement and qualify the Product catalog read pilot in Go.”

### Issue 134 Deploy Product Go alongside Java

Origin: the revised issue-134 requirements, optional items N01–N08. They were reclassified on
2026-10-14 when the Product-specific release and deployment workflows were replaced in the
specification by a lightweight generic Go service release model. These entries preserve the
removed release-hardening capabilities without adding them back to issue 134's mandatory scope.

Source ticket: [issue 134](https://github.com/igor-baiborodine/insurance-hub/issues/134).

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [issue-134-N01](#issue-134-n01-go-package-publication) | Go package publication | Deferred | Unassigned |
| [issue-134-N02](#issue-134-n02-source-metadata-and-release-evidence) | Source metadata and release evidence | Deferred | Unassigned |
| [issue-134-N03](#issue-134-n03-immutable-digest-verification-and-qa-pinning) | Immutable digest verification and QA pinning | Deferred | Unassigned |
| [issue-134-N04](#issue-134-n04-historical-revision-recovery) | Historical-revision recovery | Deferred | Unassigned |
| [issue-134-N05](#issue-134-n05-serialized-and-idempotent-release-repair) | Serialized and idempotent release repair | Deferred | Unassigned |
| [issue-134-N06](#issue-134-n06-full-validation-replay-during-publication) | Full validation replay during publication | Deferred | Unassigned |
| [issue-134-N07](#issue-134-n07-hosted-disposable-deployment-validation) | Hosted disposable deployment validation | Deferred | Unassigned |
| [issue-134-N08](#issue-134-n08-signed-supply-chain-evidence) | Signed supply-chain evidence | Deferred | Unassigned |

#### issue-134-N01 Go package publication

**Requirement:** Publish a versioned Go module or another reusable Go package artifact as part of
the selected service's release.

**Why deferred:** Product is deployed as a container and no external consumer requires a published
Go package. Package coordinates, compatibility guarantees, access, retention, and ownership would
add release work without supporting the current pilot.

**Reconsider when:** A named consumer must import a repository Go module independently of the
service image, and its compatibility and distribution requirements are agreed.

**Acceptance evidence:** The consumer resolves the versioned package from the agreed registry;
module identity, compatibility, access, retention, and deprecation policy are documented; and
container-only services remain unaffected.

#### issue-134-N02 Source metadata and release evidence

**Requirement:** Preserve the full source commit and detailed release identity in OCI labels and an
uploaded evidence bundle that correlates the source, image tags, QA manifest commit, scoped Git
tag, and GitHub Release.

**Why deferred:** The mandatory scoped source tag, short-SHA image tag, semantic image tag, QA bot
commit, and GitHub Release provide sufficient traceability for the pilot. Building, validating,
uploading, retaining, and later discovering a separate evidence bundle increases runner time and
storage.

**Reconsider when:** Audit, incident response, or promotion workflows repeatedly need a durable
machine-readable release record that cannot be reconstructed reliably from Git, GHCR, and GitHub
Release identities.

**Acceptance evidence:** OCI labels and the evidence bundle agree with the source tag, both image
tags, QA commit, and GitHub Release. The schema, redaction rules, retention, discovery procedure,
and owner are documented and tested.

#### issue-134-N03 Immutable digest verification and QA pinning

**Requirement:** Resolve the registry digest after publication, prove the semantic and short-SHA
tags resolve to the same image, pull and validate that digest using QA-equivalent access, and commit
the digest as QA desired state.

**Why deferred:** Issue 134 accepts an immutable-by-convention semantic version for non-production
QA. Registry pullback, digest inspection, metadata correlation, and digest-oriented manifest
finalization materially increased workflow duration and implementation complexity.

**Reconsider when:** The service enters a promotion stage that requires cryptographic artifact
identity, tags are observed moving or resolving inconsistently, or an environment policy requires
digest-only deployment.

**Acceptance evidence:** Both published tags resolve to one digest; pullback and runtime-image
checks pass using the intended access path; QA records that digest; Flux deploys it; and the running
Pod image ID is correlated with the release record.

#### issue-134-N04 Historical-revision recovery

**Requirement:** Allow an operator to select an earlier full source revision from canonical
`main`, build it from an isolated or detached checkout, and recover its incomplete release without
using current source files as build inputs.

**Why deferred:** The pilot can recover through a reviewed corrective merge and a new release.
Historical-revision recovery introduced detached-worktree, environment, and recursive-Make identity
problems and consumed substantial debugging time without a demonstrated operational need.

**Reconsider when:** Releasing a corrective commit cannot restore a required missing artifact, or
an operational policy requires exact recovery of a previously accepted source revision.

**Acceptance evidence:** The selected revision is proven to belong to canonical `main`; every build
and release input comes from that revision; trusted current automation cannot contaminate it; and
the resulting tag, image, release, and QA identities remain unambiguous.

#### issue-134-N05 Serialized and idempotent release repair

**Requirement:** Serialize releases and make retries detect, validate, and safely converge existing
Git tags, GitHub Releases, image tags, metadata, and QA manifest commits after interruption or
partial success.

**Why deferred:** One-service-at-a-time delivery and corrective releases are sufficient for the
current repository. Transaction-style ordering, collision detection, fake adapters, and automatic
repair were the main sources of complexity in the Product-specific workflow.

**Reconsider when:** Concurrent releases become normal, partial external side effects occur often,
or manual cleanup creates unacceptable risk or operator effort.

**Acceptance evidence:** Controlled concurrent and interrupted executions never move an accepted
identity, overwrite a different image, or create conflicting desired state. Retries converge from
every tested failure boundary, with documented abort and manual recovery procedures.

#### issue-134-N06 Full validation replay during publication

**Requirement:** Re-run the complete Go module, coverage, tooling, release fake-adapter, manifest,
database, security, image, and lifecycle validation suites inside the publishing workflow before
release mutations.

**Why deferred:** Pull-request and canonical-main CI plus owning Make targets already validate the
source. Replaying the full suite during publication substantially increases hosted execution time
and third-party CI cost without supplying a distinct acceptance environment.

**Reconsider when:** A release-specific failure repeatedly escapes existing CI, or publication uses
inputs or an environment materially different from the validated source build.

**Acceptance evidence:** The duplicated gate is tied to a demonstrated failure mode, blocks the
release when reproduced, and has measured runtime and cost. Test ownership, cache behavior, and
the reason ordinary CI cannot own the check are documented.

#### issue-134-N07 Hosted disposable deployment validation

**Requirement:** Run a dedicated hosted workflow that creates disposable Kubernetes and database
resources, builds or loads the service image, and exercises deployment, exposure, reader,
lifecycle, drain, and cleanup behavior for every relevant change.

**Why deferred:** The completed foundation and targeted acceptance work already provide disposable
lifecycle evidence. Recreating Kind, PostgreSQL, images, fixtures, and service tests on routine
changes consumes substantial hosted time and duplicates local or module validation.

**Reconsider when:** Deployment tooling changes frequently, a regression escapes existing render
and targeted checks, or hosted validation becomes cheaper than maintaining the equivalent local
acceptance procedure.

**Acceptance evidence:** The workflow covers a specific otherwise-uncovered risk, uses bounded
runtime and resources, cleans up after success and failure, produces actionable results, and never
mutates shared local-dev or QA infrastructure.

#### issue-134-N08 Signed supply-chain evidence

**Requirement:** Sign service images and release metadata and publish an SBOM, provenance statement,
or other attestation that can be verified before deployment or promotion.

**Why deferred:** No consumer or policy currently requires signed artifacts for the Product pilot.
Signing identities, keyless or key-based trust, verification enforcement, retention, and
revocation would broaden the release and operational scope.

**Reconsider when:** A security policy, external consumer, preproduction promotion gate, or
compliance requirement names the expected evidence and verification boundary.

**Acceptance evidence:** Images and metadata are signed or attested by an agreed identity; SBOM and
provenance content is reproducible; verification is enforced at the agreed boundary; and identity
rotation, revocation, retention, and incident response are documented.

### Issue 135 Product observability through Alloy

Origin: the accepted issue-135 requirements, optional items N01–N06. The requirements were accepted
on 2026-10-13; these six items remain optional and unscheduled. The entries below preserve their
scope and evidence expectations, with planning triggers for later reconsideration.

Source ticket: [issue 135](https://github.com/igor-baiborodine/insurance-hub/issues/135).

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [issue-135-N01](#issue-135-n01-persistent-local-observability-stack) | Persistent local observability stack | Deferred | Unassigned |
| [issue-135-N02](#issue-135-n02-external-alert-notifications) | External alert notifications | Deferred | Unassigned |
| [issue-135-N03](#issue-135-n03-advanced-trace-sampling) | Advanced trace sampling | Deferred | Unassigned |
| [issue-135-N04](#issue-135-n04-enhanced-navigation-between-signals) | Enhanced navigation between signals | Deferred | Unassigned |
| [issue-135-N05](#issue-135-n05-extended-runtime-and-database-diagnostics) | Extended runtime and database diagnostics | Deferred | Unassigned |
| [issue-135-N06](#issue-135-n06-production-slo-and-capacity-analysis) | Production SLO and capacity analysis | Deferred | Unassigned |

#### issue-135-N01 Persistent local observability stack

**Requirement:** Provide a one-command persistent local Alloy, Loki, Tempo, Prometheus, and
Grafana stack for telemetry exploration.

**Why deferred:** Issue 135 already requires a collector-independent disabled mode, safe local
logs, and disposable enabled telemetry tests. Those capabilities meet the local-development
requirement with less resource use on the maintainer's laptop.

**Reconsider when:** Repeated local debugging needs interactive backend queries and dashboards,
and measured laptop capacity supports keeping the stack running.

**Acceptance evidence:** The stack starts without QA dependencies, has documented CPU/memory and
storage requirements, and cleanup removes only resources owned by the local stack.

#### issue-135-N02 External alert notifications

**Requirement:** Deliver alert notifications to an agreed email or chat destination, with
escalation routing and operational ownership.

**Why deferred:** Issue 135's mandatory evaluated alert rules and runbook make pilot failure
conditions actionable. Notification destinations, credentials, and on-call responsibilities
require a separate operational decision.

**Reconsider when:** Monitoring must support unattended operation or a named responder needs
notifications outside Grafana or the alerting interface.

**Acceptance evidence:** An agreed test destination receives firing and resolved notifications
without sensitive data. Routing, escalation, and ownership are documented.

#### issue-135-N03 Advanced trace sampling

**Requirement:** Add tail or adaptive sampling with preferential retention of slow or failed
traces.

**Why deferred:** Explicit parent-aware sampling and deterministic test captures meet the pilot's
correlation needs. Advanced sampling adds collector state, resource use, and tuning work that
should be justified by actual trace volume or diagnostic gaps.

**Reconsider when:** Trace volume exceeds the agreed budget, or the existing sampling policy
repeatedly misses slow or failed requests needed for diagnosis.

**Acceptance evidence:** Representative traffic demonstrates a measurable retention benefit,
bounded collector memory, and preserved trace continuity.

#### issue-135-N04 Enhanced navigation between signals

**Requirement:** Add metric exemplars, automated service maps, and richer navigation between
metrics, traces, and logs.

**Why deferred:** Basic trace-ID log queries and investigation links are already mandatory for
issue 135. Richer navigation improves convenience without determining whether an operator can
investigate a failure.

**Reconsider when:** Operators repeatedly need manual correlation steps, or additional migrated
services make the request topology difficult to follow.

**Acceptance evidence:** Links and maps work for HTTP and gRPC paths without introducing
unbounded metric dimensions or indexed log labels.

#### issue-135-N05 Extended runtime and database diagnostics

**Requirement:** Add detailed garbage-collection or database-pool panels, or additional internal
spans, to address demonstrated diagnostic gaps.

**Why deferred:** Mandatory instrumentation already covers transport, database access, and basic
resource diagnosis. More detail should answer a concrete operational question rather than add
instrumentation to every function.

**Reconsider when:** A repeatable performance or reliability problem cannot be explained by the
existing transport, database, pool, and runtime signals.

**Acceptance evidence:** The additional signals answer the identified diagnostic question, use
a bounded field set, and have measured overhead.

#### issue-135-N06 Production SLO and capacity analysis

**Requirement:** Add production service-level-objective (SLO) burn-rate alerts, long-term trends,
and capacity forecasting.

**Why deferred:** The read pilot keeps existing traffic on Java and has no qualified production
workload. Issue 135 owns basic pilot thresholds;
[issue 136](https://github.com/igor-baiborodine/insurance-hub/issues/136) owns integrated
performance qualification, and
[issue 137](https://github.com/igor-baiborodine/insurance-hub/issues/137) owns cutover criteria.
Those dependencies do not assign this optional work to either ticket.

**Reconsider when:** A representative workload, service objectives, observation windows, and
retention needs have been agreed, with sufficient measurements to support longer-term analysis.

**Acceptance evidence:** Record the agreed workload, SLO and evaluation window, retention, and
capacity measurements. Production conclusions must be supported by representative evidence;
the four-product pilot fixture alone is insufficient.

### Issue 154 Upgrade the QA observability platform

Origin: issue-154 Step 3 execution evidence from 2026-10-15. A read-only Kubernetes preflight
command intended to list Secret key names rendered the Loki MinIO service-user Secret's base64
data in the maintainer-visible interactive output. The ticket owner reclassified credential
rotation as optional follow-up after the clean Loki replacement and retained route passed all
runtime security, ingestion, query, persistence, resource, and recovery gates.

Source ticket: [issue 154](https://github.com/igor-baiborodine/insurance-hub/issues/154).

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [issue-154-N01](#issue-154-n01-rotate-loki-minio-service-credentials) | Rotate Loki MinIO service credentials | Deferred | Unassigned |

#### issue-154-N01 Rotate Loki MinIO service credentials

**Requirement:** Rotate the QA Loki MinIO service-user credentials with controlled old/new overlap.
Preserve tenant `qa-minio-loki`, bucket `loki-logs`, policy `s3-policy-loki-logs`, and the fixed
Secret name `qa-minio-loki-svc-user-creds` in its source and `qa-monitoring` copy. Restart Loki
after updating both Secret copies, prove ingestion, query, restart persistence, and bucket access,
then revoke the old user and prove its credentials no longer work. Keep credential values out of
commands, process listings, logs, and recorded evidence.

**Why deferred:** The affected credentials remain functional only in the QA observability path,
and issue 154's mandatory platform-upgrade behavior passed with the existing scoped user, policy,
tenant, bucket, and runtime security boundary. Rotation would add a separate credential lifecycle
mutation after the Loki stage had passed and is not required to qualify the pinned observability
baseline.

**Reconsider when:** The QA MinIO credential workflow is hardened, Loki moves beyond this isolated
QA boundary, a security review requires revocation after maintainer-visible exposure, or another
change already needs to rotate or replace the Loki service user.

**Acceptance evidence:** A redacted before/after inventory identifies both fixed-name Secret
copies and the scoped policy without printing values. The replacement user authenticates only to
the allowed bucket; Loki remains Ready and fresh direct and Alloy logs remain queryable across a
restart; the old user is revoked and denied; unrelated buckets, users, policies, tenants, and
workloads are unchanged; and no credential material appears in retained output.

### Issue 156 Simplify CI workflows

Origin: the revised issue-156 requirements. Go module lifecycle handling was reclassified on
2026-10-15. Automatic added-service selection was promoted into issue 156 after the workflow scope
was expanded to existing and upcoming `services/*-service` modules. Decommissioning, directory
movement, identity changes, and rename correlation remain uncommon and deferred.

Source ticket: [issue 156](https://github.com/igor-baiborodine/insurance-hub/issues/156).

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [issue-156-N01](#issue-156-n01-automatic-added-module-selection) | Automatic added-module selection | Promoted | Included in issue 156 step 3 |
| [issue-156-N02](#issue-156-n02-automatic-removed-module-outcome) | Automatic removed-module outcome | Deferred | Unassigned |
| [issue-156-N03](#issue-156-n03-module-move-and-identity-correlation) | Module move and identity correlation | Deferred | Unassigned |

#### issue-156-N01 Automatic added-module selection

**Requirement:** Automatically select and validate a newly added immediate
`services/<name>-service` module through the standard Make capabilities while still enforcing the
one-module rule. Inventory ownership and standalone resolution remain mandatory onboarding checks.

**Disposition:** Included in the revised issue-156 scope. Generic qualifying paths and inline
module-root derivation select an immediate `services/<name>-service` module without a workflow edit.
The module must still provide the standard Make capabilities and complete inventory and ownership
onboarding.

**Delivered when:** Step 3's workflow and validators prove a future standard service is triggered,
selected, and assigned generic business-service metadata while preserving the one-module rule.

**Acceptance evidence:** Workflow fixtures prove existing and future service selection, generic
business-service metadata, and mixed existing/new module rejection without service-specific
workflow logic. Existing topology checks continue to reject missing inventory ownership,
standalone-resolution failures, and missing owning validation capabilities.

#### issue-156-N02 Automatic removed-module outcome

**Requirement:** Recognize a complete Go module removal with matching inventory removal as one
logical lifecycle change, report a successful removed-module outcome, and avoid bootstrapping or
validating the deleted directory while rejecting partial removal and stale ownership.

**Why deferred:** Module decommissioning is rare and requires deliberate consumer, topology,
documentation, release, and deployment review outside ordinary PR validation. Those checks remain
with the local decommissioning procedure rather than being embedded in ordinary workflow selection.

**Reconsider when:** Multiple Go modules are scheduled for decommissioning or repeated removals show
that manual coordination adds material effort without improving review quality.

**Acceptance evidence:** Base/head fixtures prove complete removal, partial deletion, stale
inventory, remaining consumers, and mixed-module changes. Only a complete approved removal returns
the removed outcome, invokes no module setup, and preserves required local topology evidence.

#### issue-156-N03 Module move and identity correlation

**Requirement:** Correlate base/head inventory and `go.mod` identity so a pure module-directory move
is treated as one logical module, while a module identity change is treated as removal plus addition.

**Why deferred:** Directory and module-identity migrations are exceptional repository maintenance.
Automatic correlation and rejection rules add substantial policy and test surface to the common PR
path without a current migration need.

**Reconsider when:** A planned repository restructuring or module-path migration needs hosted
validation during the move and its identity, consumer, import, and rollback rules are agreed.

**Acceptance evidence:** Disposable Git histories prove pure directory moves, moves with content
changes, identity-preserving and identity-changing cases, stale inventory, and ambiguous ownership.
Only the agreed lifecycle forms produce a selected outcome; other cases fail before bootstrap with
explicit diagnostics.

### Issue 174 Standardize auxiliary tooling on Python

Origin: issue-174 requirements refinement on 2026-10-19. Hosted enforcement of mechanically
checkable Python rules is retained as a separate follow-up to the ticket's local tooling and
policy work.

Source ticket: [issue 174](https://github.com/igor-baiborodine/insurance-hub/issues/174).

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [issue-174-N01](#issue-174-n01-python-static-check-ci-workflow) | Python static-check CI workflow | Deferred | Unassigned |

#### issue-174-N01 Python static-check CI workflow

**Requirement:** Add a dedicated CI workflow that enforces the mechanically checkable Python
rules established by issue 174 through non-mutating static checks, including Ruff formatting
verification and linting. Reuse the canonical configuration, pinned tooling, and owning Make
targets, with a dedicated static-only target where existing targets also execute repository code.
Define triggers for relevant Python source, tooling configuration, dependency pins, Make targets,
and workflow changes. Document checked paths and justified exclusions so new auxiliary Python
files cannot silently escape validation.

The workflow may execute the installed formatter/linter and necessary setup tools, but must not
execute or import repository Python scripts or modules, collect or run pytest tests, or invoke
operational, integration, or acceptance runners. It must not start application infrastructure or
perform deployment or administrative mutations. Formatting checks must not rewrite source, and
linting must not apply fixes. Keep behavioral rules and conventions that static tools cannot
establish, including meaningful Given/When/Then separation, under local validation and review.

**Why deferred:** Issue 174 establishes local Python checks and explicitly excludes a new Python
CI workflow while preserving issue 156's CI boundaries. Hosted static enforcement requires a
separately accepted follow-up scope; this ledger entry does not expand issue 174 or change
existing workflow triggers.

**Reconsider when:** Issue 174's canonical Python rules, pinned tools, and static Make targets
are available, and hosted enforcement is selected for a follow-up ticket.

**Acceptance evidence:** Hosted runs accept compliant files and reject representative formatting
and lint violations with actionable diagnostics using the same configuration and pins as local
checks. Trigger and scope evidence covers relevant source/configuration changes, newly added
Python files, and documented exclusions. Workflow and invoked-target inspection, supported by
run logs and a harmless execution sentinel, proves repository Python code is neither imported
nor executed, including through setup or transitive Make dependencies; no test collection or
infrastructure startup occurs. Checks leave source files unchanged. Document enforced rules,
rules reserved for review or runtime tests, and measured workflow duration; existing Go, legacy,
and release workflow behavior remains unchanged.

## Sub-epic 4.3 Shared Go runtime and further service migrations

Parent: [issue 215](https://github.com/igor-baiborodine/insurance-hub/issues/215).
Issue 214 supplies the shared runtime foundation. The issue-215 requirements assessment selects
policy-search migration, including separately gated cutover and subsequent Java policy-search
retirement. The revised parent specification and numbered child issues now record this scope;
delivery remains separately gated.

### Issue 214 Share Go service runtime foundations

Origin: reuse assessment N01–N03, initially assessed as ad hoc work and assigned to issue 214
on 2026-10-28. The source IDs remain N01–N03; their ledger-qualified IDs are issue-214-N01–N03.
The user requested retention here without promoting these items into mandatory delivery.

Source ticket: [issue 214](https://github.com/igor-baiborodine/insurance-hub/issues/214).
Local assessment: `ai/artifacts/epic-4.3/issue-214/issue-214-requirements.md` (ignored local evidence).

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [issue-214-N01](#issue-214-n01-grpc-deadline-and-drain-helpers) | gRPC, deadline and drain helpers | Deferred | Unassigned |
| [issue-214-N02](#issue-214-n02-shared-disposable-test-support) | Shared disposable test support | Deferred | Unassigned |
| [issue-214-N03](#issue-214-n03-shared-integration-client-configuration) | Shared integration/client configuration | Deferred | Unassigned |

#### issue-214-N01 gRPC deadline and drain helpers

**Requirement:** Extract narrowly reusable gRPC setup, request deadline or server-drain mechanics
where multiple consumers demonstrate the same contract. Preserve service-owned registration,
business error mapping, final transport status, cancellation and resource ownership.

**Why deferred:** Transport and lifecycle implementations have materially different responsibilities.
Extracting them now risks changing final-status or cleanup behavior and is not necessary to share
configuration, logging, telemetry providers and health handlers.

**Reconsider when:** Core runtime adoption is stable and another consumer demonstrates the same
bounded transport or lifecycle helper requirement.

**Acceptance evidence:** Real transport tests in all affected consumers preserve final status,
including decoding and response-size failures, caller deadlines and cancellation, and bounded
graceful/forced shutdown. The helper neither imports a business service nor takes implicit
ownership of its resources.

#### issue-214-N02 Shared disposable test support

**Requirement:** Share PostgreSQL or OTLP collector test-support mechanics when repeated fixture
setup has a stable cross-consumer contract, keeping provisioning outside production imports.

**Why deferred:** Existing service and SDK fixtures have different ownership and assumptions.
Current mandatory tests remain required; this entry concerns reuse of their support code only.

**Reconsider when:** Multiple consumers repeat equivalent test setup and a small shared interface
can preserve their independent assertions and fixture provenance.

**Acceptance evidence:** Disposable tests remain isolated, bounded and reproducible, clean up on
success and failure, and use no shared/live data. Dependency inspection proves test provisioning
does not enter production packages or executables; independent consumer behavior checks remain.

#### issue-214-N03 Shared integration client configuration

**Requirement:** Reuse configuration or client-construction mechanics for storage, messaging or
search integrations only where actual Java-to-Go migrations establish matching requirements.

**Why deferred:** Product does not establish future services' persistence, transaction, replay,
security or integration contracts. A speculative abstraction could impose the wrong behavior.

**Reconsider when:** Two migrations provide compatible requirements and independently captured
parity fixtures for the same integration boundary.

**Acceptance evidence:** Each consumer's success, failure, timeout, cancellation, replay and
security cases pass against its own baseline. Shared code preserves service ownership and safe
configuration without introducing shared business models or forcing a persistence-stack change.

### Issue 215 Migrate policy-search along the shared Go runtime

Origin: issue-215 requirements N01/N03–N13 and the user's 2026-10-30 requests to retain
per-agent visibility and turn useful migration exclusions into deferred future work. N04 retains
the previously accepted access-model decision. The user subsequently promoted N13 into issue
215's mandatory retirement scope on 2026-10-30; the other deferred entries do not expand its
mandatory delivery scope. N14 preserves the later recovery finding. N15 was added on 2026-11-07
after the Dashboard migration exposed a useful Policy Search commit-failure observability gap.

Source ticket: [issue 215](https://github.com/igor-baiborodine/insurance-hub/issues/215).
Local assessment: `ai/artifacts/epic-4.3/issue-215-requirements.md`, optional requirements and
accepted Q04/Q05 (ignored local evidence).

Related requirement N02 reuses [issue-214-N02](#issue-214-n02-shared-disposable-test-support)
and [issue-214-N03](#issue-214-n03-shared-integration-client-configuration). No duplicate shared
client or test-support entry is created. Other-service and Phase 5 items below are deferred
relative to issue 215; existing roadmap commitments keep their own priority and required gates.

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [issue-215-N01](#issue-215-n01-search-pagination-and-streaming) | Search pagination and streaming | Deferred | Unassigned; select through a separately accepted receiving scope |
| [issue-215-N03](#issue-215-n03-search-relevance-and-user-experience) | Search relevance and user experience | Deferred | Unassigned; select through a separately accepted receiving scope |
| [issue-215-N04](#issue-215-n04-per-agent-policy-search-authorization) | Per-agent policy-search authorization | Deferred | Unassigned; select through a separately accepted receiving scope |
| [issue-215-N05](#issue-215-n05-dashboard-migration-using-policy-search-lessons) | Dashboard migration using policy-search lessons | Deferred | Unassigned; select through a separately accepted receiving scope |
| [issue-215-N06](#issue-215-n06-remaining-business-service-migrations) | Remaining business-service migrations | Deferred | Unassigned; select through a separately accepted receiving scope |
| [issue-215-N07](#issue-215-n07-evidence-based-persistence-evolution) | Evidence-based persistence evolution | Deferred | Unassigned; select through a separately accepted receiving scope |
| [issue-215-N08](#issue-215-n08-bounded-search-caching) | Bounded search caching | Deferred | Unassigned; select through a separately accepted receiving scope |
| [issue-215-N09](#issue-215-n09-phase-5-identity-and-edge-modernization) | Phase 5 identity and edge modernization | Deferred | Unassigned; select through a separately accepted receiving scope |
| [issue-215-N10](#issue-215-n10-compatibility-driven-platform-and-dependency-upgrades) | Compatibility-driven platform and dependency upgrades | Deferred | Unassigned; select through a separately accepted receiving scope |
| [issue-215-N11](#issue-215-n11-durable-policy-event-publication) | Durable policy event publication | Deferred | Unassigned; select through a separately accepted receiving scope |
| [issue-215-N12](#issue-215-n12-additional-guarded-search-administration-automation) | Additional guarded search administration automation | Deferred | Unassigned; select through a separately accepted receiving scope |
| [issue-215-N13](#issue-215-n13-java-policy-search-retirement) | Java policy-search retirement | Scheduled | Promoted on 2026-10-30 into [issue 215](https://github.com/igor-baiborodine/insurance-hub/issues/215): mandatory M17, child [#236](https://github.com/igor-baiborodine/insurance-hub/issues/236) (C09); not delivered |
| [issue-215-N14](#issue-215-n14-authoritative-go-era-recovery) | Authoritative Go-era recovery source and rebuild | Deferred | Unassigned; select only through a separately accepted future scope; does not gate #215 or #228–#236 |
| [issue-215-N15](#issue-215-n15-policy-event-commit-failure-telemetry) | Policy event commit-failure telemetry | Delivered | Delivered on 2026-12-22 by [issue 550](https://github.com/igor-baiborodine/insurance-hub/issues/550) PR6, [#569](https://github.com/igor-baiborodine/insurance-hub/pull/569) |

#### issue-215-N01 Search pagination and streaming

**Requirement:** Provide an explicitly versioned way to retrieve more than the current 100 search
hits. Select stable cursor/PIT pagination first when it meets the consumer need; add streaming only
for a demonstrated bulk-consumption use case, with defined ordering, framing, cancellation and
backpressure.

**Why deferred:** Accepted D01 keeps a relevance-first 100-hit limit but introduces explicit
date/number tie-breakers as a migration difference. Retrieval beyond that cap changes result
membership, ordering and client behavior and is independently deliverable.

**Reconsider when:** Users need access to results beyond the cap, or measured payload/workload
evidence justifies a bulk interface.

**Acceptance evidence:** Independent fixtures cover more than 100 matches, page boundaries,
concurrent index updates, cursor expiry and missing/duplicate results. Gateway and browser clients
implement the agreed contract; any stream proves bounded memory, cancellation and slow-reader
handling. Preserve the legacy route until its replacement is explicitly accepted.

#### issue-215-N03 Search relevance and user experience

**Requirement:** Improve relevance, query construction and the policy-search UI through an
explicitly accepted product contract. Candidate improvements include structured filters, safer query
input and clearer ranking; select individual changes based on user needs. Accepted D01 already
requires a visible search-unavailable error in place of the gateway's empty-result fallback, so
that error behavior is mandatory migration scope rather than a deferred option.

**Why deferred:** The remaining relevance, query-construction and UI candidates change observable
behavior beyond the accepted D01 migration contract. Backend error visibility and privacy remain
mandatory during the Java-to-Go transition.

**Reconsider when:** User feedback identifies poor results, confusing query syntax or outages
mistaken for an empty result set.

**Acceptance evidence:** Approved before/after request/result/error fixtures and a representative
search corpus establish expected relevance and query semantics. Mandatory D01 browser/gateway
tests distinguish no matches from failures; any later UI change preserves accessibility and safe
rendering. Verify that query text or policy data does not leak through telemetry.

#### issue-215-N04 Per-agent policy-search authorization

**Requirement:** If policy visibility is to be restricted to an agent's own policies, define
explicit authorization rules and any permitted supervisor or shared-access exceptions. Propagate
trusted caller identity to each applicable search boundary, supply authoritative ownership data
in the search projection, and enforce the accepted visibility rules consistently through HTTP
and gRPC. Define ownership backfill, reassignment and event replay behavior; do not trust a
caller-supplied agent identifier as authorization evidence.

**Why deferred:** The accepted migration preserves authenticated Java gateway access, internal-only
Go endpoints and existing search results without adding role or per-agent filtering. Restricting
results changes business behavior and requires identity and ownership contracts beyond query
parity. Existing authentication, internal exposure controls, privacy and dependency permissions
remain mandatory; this deferral does not weaken those safeguards.

**Reconsider when:** The product/security owner requests own-policy visibility or an applicable
access requirement establishes that restriction. Accept the policy and receiving ticket's scope
before implementation; an applicable mandatory protection must not remain optional merely because
it was originally recorded here.

**Acceptance evidence:** Independent fixtures prove an agent can find permitted policies but
cannot retrieve another agent's policies through either reachable transport, including wildcard
and crafted queries. Tests reject missing or forged identity and spoofed agent headers, verify
any explicitly authorized exceptions, and define safe denial for missing/unknown ownership.
Backfill, ownership changes and replay preserve correct visibility without broadening access;
direct backend calls cannot bypass the accepted authorization policy.

#### issue-215-N05 Dashboard migration using policy-search lessons

**Requirement:** Assess and separately scope migration of dashboard-service to Go using the
validated Elasticsearch, event-processing and runtime lessons from policy-search. Capture
dashboard-specific aggregation, bucket-limit, date/timezone, rounding and attribution behavior
before selecting reusable mechanics.

**Why deferred:** Dashboard is the next recommended service in the Phase 4 review, but its analytics
contract and read model are independent of policy-search. Deferral is relative to issue 215, not a
cancellation or optional reclassification of the wider migration roadmap.

**Reconsider when:** Policy-search qualification provides reusable evidence and the roadmap owner
selects the dashboard migration.

**Acceptance evidence:** A receiving requirements/specification set identifies independent Java
oracles, policy_stats ownership, isolated event consumption and dashboard consumers. Its eventual
delivery proves aggregation/rounding/timezone parity, recovery, access controls and separately gated
cutover; passing policy-search tests alone does not qualify dashboard.

#### issue-215-N06 Remaining business-service migrations

**Requirement:** Scope the remaining Go migrations as independent service initiatives, including
policy creation/details/termination, pricing, payments, documents and other selected business
services. Preserve service-owned business rules and producer/consumer contracts while applying
proven runtime and operational patterns.

**Why deferred:** These services introduce separate write, monetary, expression, document/storage or
realtime responsibilities. They cannot be delivered or qualified as extensions of the policy-search
query migration; existing roadmap commitments retain their own priority.

**Reconsider when:** The roadmap owner selects a service and its Phase 4 adoption prerequisites can
be assessed.

**Acceptance evidence:** Each receiving ticket records source-specific behavior, affected callers,
state/event ownership, mandatory safeguards, measurable acceptance and rollback gates. Compatibility
fixtures cover interactions with migrated policy-search, including policy events; no blanket
business-rule redesign or automatic migration of every service follows from this entry.

#### issue-215-N07 Evidence-based persistence evolution

**Requirement:** Evaluate PostgreSQL ownership changes or an alternative relational search
projection only for a demonstrated operational or product need. Compare the existing Elasticsearch
design with bounded alternatives using representative data and queries before proposing a storage
change.

**Why deferred:** Policy-search currently owns a derived Elasticsearch view, not the authoritative
policy database. Introducing a relational store or transferring PostgreSQL ownership has no
established need in issue 215.

**Reconsider when:** Measured cost, recovery, query limitations or a separately accepted service
migration creates a concrete persistence requirement.

**Acceptance evidence:** A decision record compares query semantics, relevance, latency, freshness,
recovery and operating cost against the existing store. Any selected change has an identified
schema/data owner, migration and consistency strategy, least-privilege access, representative parity
tests and a reversible handoff; an inconclusive comparison does not authorize replacement.

#### issue-215-N08 Bounded search caching

**Requirement:** Add a bounded cache for approved search operations only when it reduces measured
load or latency. Define freshness/TTL, invalidation after registration and termination, capacity
limits, bypass behavior and cache-key isolation appropriate to the accepted access model.

**Why deferred:** Caching creates an additional stale-state and data-isolation boundary without
evidence that the existing bounded query path needs it.

**Reconsider when:** Representative workloads miss accepted latency or capacity objectives and
profiling identifies repeated cacheable queries as a material cause.

**Acceptance evidence:** Before/after measurements demonstrate the benefit. Tests cover termination
visibility, expiration/invalidation, concurrent updates, eviction, cold starts, backend failure and
bypass without treating cached success as proof of fresh indexing. Keys/results respect any future
ownership policy and avoid sensitive telemetry.

#### issue-215-N09 Phase 5 identity and edge modernization

**Requirement:** Assess and separately adopt the Phase 5 identity provider, edge translation and
service-mesh/workload-trust changes where selected by that phase. Give each transition explicit
user/workload identity, route, credential and mixed Java/Go compatibility contracts.

**Why deferred:** Issue 215 retains the Java gateway and accepted search access behavior. Platform
replacement is a separate migration; current authentication, verified trust and internal exposure
controls remain mandatory.

**Reconsider when:** Phase 5 owners approve a concrete identity, gateway or mesh adoption scope and
its interoperability prerequisites are available.

**Acceptance evidence:** Positive/negative identity and direct-backend tests, credential lifecycle
and mixed-peer trust tests, HTTP/gRPC mapping parity and independently rehearsed rollback qualify
each selected transition. Coordinate with issue-215-N04 if per-agent authorization is selected;
workload identity alone does not establish policy ownership.

#### issue-215-N10 Compatibility-driven platform and dependency upgrades

**Requirement:** Plan justified Elasticsearch, Kafka, shared runtime/library and tool upgrades
separately from search migration, with an explicit compatibility matrix and affected-consumer scope.
Select releases for a documented support, security or capability need rather than upgrading
unrelated dependencies opportunistically.

**Why deferred:** Unrelated version churn obscures migration evidence. Selecting compatible, secure
initial pins and satisfying required vulnerability checks are already mandatory.

**Reconsider when:** Support policy, an advisory, incompatibility or an accepted capability
requirement calls for an upgrade.

**Acceptance evidence:** Exact version and dependency identities, relevant advisory assessment and
all affected query/event/runtime/consumer gates pass. Platform data/configuration compatibility and
rollback or supported forward recovery are demonstrated. If an upgrade is required for safe
delivery, promote it to a mandatory prerequisite instead of leaving it deferred.

#### issue-215-N11 Durable policy event publication

**Requirement:** Strengthen policy-service publication with a transactional outbox or another
explicitly justified durable publication mechanism when the desired guarantee exceeds the accepted
producer baseline. Define publication atomicity, relay ownership, event identity/order, retries,
deduplication and reconciliation while retaining Java/Go consumer compatibility.

**Why deferred:** The policy producer belongs to another service. Search consumer retries cannot
repair events that were never published, but a producer redesign is not automatically required when
accepted recovery objectives are already met.

**Reconsider when:** Baseline analysis finds an unacceptable DB-to-broker loss window, or a later
requirement demands stronger publication guarantees.

**Acceptance evidence:** Fault injection covers process crashes before/after DB commit, broker
failure, ambiguous sends, relay restart and duplicate delivery; every committed eligible policy
change eventually reaches the required consumers under the accepted guarantee. The design records
schema/relay ownership and rollout/rollback. If issue 215's accepted recovery objectives require
this, it becomes a separately scoped mandatory dependency before ownership transfer.

#### issue-215-N12 Additional guarded search administration automation

**Requirement:** Add operator conveniences beyond the mandatory migration runbooks: previewable
index maintenance, controlled replay/offset administration, and reusable deployment or
route-transition orchestration where repeated operations justify them. Give each operation explicit
targets, permissions, resource ownership, preconditions and recovery behavior.

**Why deferred:** Baseline index provisioning, complete rebuild/replay, deployment, cutover and
rollback remain covered by M08–M15/C05/C07/C08. This entry covers only additional reusable
automation; it does not defer those capabilities or make destructive actions a feature by
themselves.

**Reconsider when:** Repeated maintenance or release operations expose a concrete automation gap
after the required migration procedures work.

**Acceptance evidence:** Disposable tests prove target guards, a non-mutating preview, least
privilege, interruption/partial-failure recovery and preservation of unrelated indices/groups. Any
deletion or offset change requires a reviewed recovery/retention contract. Live execution still
needs its own scope and authorization; an optional tool or ledger entry grants neither.

#### issue-215-N13 Java policy-search retirement

**Disposition:** Scheduled. On 2026-10-30 the user explicitly included Java policy-search
retirement in issue 215. The parent specification promotes this item to mandatory M17 and child
[#236](https://github.com/igor-baiborodine/insurance-hub/issues/236) (C09), after separately gated
cutover child [#235](https://github.com/igor-baiborodine/insurance-hub/issues/235) (C08). No
retirement has been executed or verified.
This entry retains its original ID as promotion history and is no longer deferred optional work.

**Requirement:** Retire the legacy policy-search workload and obsolete service-specific
configuration only after Go cutover and the accepted rollback window close. Inventory remaining
callers, consumer groups, routes, secrets and retained index/history requirements; distinguish
stopping a workload from destructive resource/data cleanup.

**Why originally deferred:** Java remains a rollback option during qualification and cutover;
accepting C08 alone did not select retirement. The user's subsequent instruction explicitly
includes retirement within issue 215.

**Execution gate:** Go meets the agreed cutover observation/rollback criteria, the rollback
window closes, and the service/release owner verifies the retirement resource inventory and
recovery/retention responsibilities. Scope selection does not authorize live deletion or cleanup.

**Acceptance evidence:** Fresh inventory proves no required Java callers or active legacy consumers
remain. Go-only query/event operation and restart/recovery pass; retention/archive/restore
responsibilities and the final recovery path are accepted. Remove only approved resources,
preserving shared topics, indices, secrets and other services' dependencies.

#### issue-215-N14 Authoritative Go-era recovery

**Requirement:** If a future recovery objective is accepted, establish a durable post-switch
cohort, transaction-consistent policy and policy-version snapshot, coordinated source change-stream
position and replay, retained-history limits, missing-publication repair, Go-owned projection and
checkpoints, and isolated rebuild/restore. Issue 228's withdrawn D03/N14 inventory records the
absent publication/slot and cohort marker in local development and the unexecuted C228-06
experiment; it is historical evidence, not an approved design or migration prerequisite.

**Why deferred:** Recovery, rebuild, reconciliation, backfill and historical-completeness work are
explicitly excluded from the current as-is policy-search migration, including as indirect cutover
or retirement prerequisites. The accepted migration preserves current documents and consumer
progress through ordinary handover and retains shared data/history during retirement without
adding a recovery subsystem.

**Reconsider when:** A separately accepted product or operational requirement calls for
authoritative rebuild, missing-publication repair or historical completeness beyond current
behavior, or an index/history loss demonstrates that need. Do not select this work merely because
the existing migration reaches cutover or Java retirement.

**Acceptance evidence:** The future receiving ticket identifies source/cohort ownership and a
retention contract, proves a consistent snapshot/replay boundary and isolated rebuild/restore,
covers interrupted restart and missing-publication repair, and rejects history gaps or inconsistent
watermarks. Preserve index isolation, permissions and data privacy. Kafka's current seven-day
delete retention and PostgreSQL logical WAL setting alone do not establish this capability.

#### issue-215-N15 Policy event commit-failure telemetry

**Requirement:** Report Policy Search Kafka offset commit failures through a bounded telemetry
observer for both periodic auto-commit callbacks and the explicit shutdown commit. Preserve the
current returned errors, safe fallback logging, commit timing and weak delivery guarantees. Add a
fixed event-type counter and actionable alert without recording topics, groups, offsets, broker
details, event payloads or arbitrary error text. Prefer the Dashboard consumer's independently
validated behavior while choosing one consistent observer contract for both services.

**Why deferred:** Policy Search currently logs periodic commit failures and returns shutdown commit
errors, which preserves failure behavior but does not provide a dedicated metric or alert. Its
accepted migration scope did not require that signal. Dashboard issue 290 added the bounded signal
for its own explicit observability requirements and exposed this parity improvement; applying it
retroactively is useful but does not block Policy Search migration, cutover or retirement.

**Reconsider when:** Policy Search event observability is next revised, operators need an alert for
possible replay after a failed commit, or consumer telemetry is deliberately aligned across the two
services.

**Acceptance evidence:** Unit tests cover periodic and shutdown commit failures, returned-error and
fallback-log behavior, bounded labels and successful commits that emit no failure. Provider,
transport and monitoring tests prove the counter reaches the supported backend and triggers only
the intended alert. A real or controlled Kafka failure scenario demonstrates the signal without
changing offsets, retry behavior or delivery guarantees, double-counting one failure, or leaking
sensitive values. Existing Policy Search event processing and lifecycle checks remain green.

**Related source:** Dashboard issue 290 introduced the corresponding bounded observer after direct
comparison with Policy Search. This entry records the reusable improvement without adding it to
issue 290 or silently expanding issue 215.

**Delivered:** On 2026-12-22, at the user's request, issue 550 PR6
([#569](https://github.com/igor-baiborodine/insurance-hub/pull/569), merge commit `6710e3b7`)
added the signal while moving Policy Search to one commit model.

- **What it added:** the `insurance_hub.policy_search.event.commit.failures` counter by fixed event
  type, with a zero baseline for `registered` and `terminated` at startup, and the
  `PolicySearchEventCommitFailure` alert on any increase within five minutes. The rule test,
  acceptance entry, fixture series and dashboard query were added with it.
- **Superseded parts:** the same PR replaced auto-commit with a per-record commit after handling
  and removed the shutdown commit. The requirement's periodic auto-commit callbacks and explicit
  shutdown commit therefore no longer exist. A commit failure now stops the worker as uncertain
  and is counted once.
- **Evidence:** focused telemetry and worker tests, including a mutation that drops the hook; the
  Policy Search monitoring checks; and, after the QA release, `0` for both event types on
  `insurance_hub_policy_search_event_commit_failures_total` at `git-6710e3b739db`. All are recorded
  in issue 550's Step 11A, 11AA and 11B evidence.

## Sub-epic 4.4 Dashboard migration to Go

Parent: [issue 266](https://github.com/igor-baiborodine/insurance-hub/issues/266).
The migration preserves existing Dashboard behavior through deployed MVP increments, with
separately gated ownership transfer and Java retirement. The optional improvements below do not
change that base scope.

### Issue 266 Migrate Dashboard using Policy Search principles

Origin: issue-266 requirements assessment N01, N02 and N04, retained here at the user's request
on 2026-11-04. Source IDs are preserved; N03 (Java/Go comparative benchmarking) remains only in
the local assessment.

Source ticket: [issue 266](https://github.com/igor-baiborodine/insurance-hub/issues/266).
Local assessment: `ai/artifacts/epic-4.4/issue-266-requirements.md` (ignored local evidence).

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [issue-266-N01](#issue-266-n01-dashboard-analytics-corrections) | Dashboard analytics corrections | Deferred | Unassigned; requires approved before/after behavior |
| [issue-266-N02](#issue-266-n02-additional-dashboard-analytics-and-delivery-capabilities) | Additional analytics, export, pagination or streaming | Deferred | Unassigned; select for a concrete consumer need |
| [issue-266-N04](#issue-266-n04-dashboard-recovery-and-stronger-event-guarantees) | Dashboard recovery and stronger event guarantees | Deferred | Unassigned; separately scope beyond migration semantics |

#### issue-266-N01 Dashboard analytics corrections

**Requirement:** Separately select corrections to truncated total/product or agent buckets,
standardized rounding or timezone behavior, or missing agent attribution. Define each selected
change's before/after analytics contract and any producer or historical-data work it requires.

**Why deferred:** These changes alter business results or producer/history ownership. The base
migration preserves totals accumulated from returned product buckets, default terms limits,
operation-specific rounding, existing date conversion and null agent attribution. A language or
client rewrite does not authorize correcting those limitations.

**Reconsider when:** The product owner explicitly requests a correction and approves its expected
behavior and affected consumers.

**Acceptance evidence:** Independent query/event fixtures establish the approved revised results,
including relevant over-limit buckets, fractional amounts, date/timezone boundaries and missing
agent cases. Document historical-data treatment and producer ownership where affected; verify
existing HTTP/gRPC and dashboard consumers against the accepted compatibility contract.

#### issue-266-N02 Additional Dashboard analytics and delivery capabilities

**Requirement:** Add selected analytics, export, pagination or streaming capabilities when a
concrete Dashboard consumer needs them. Define the new request/result contract, data-access
boundary and bounded workload for each selected capability.

**Why deferred:** The existing three analytics queries meet the migration's caller requirements.
New query surfaces or delivery modes add product and operational behavior without an established
consumer or volume need.

**Reconsider when:** A named consumer or demonstrated data-volume constraint establishes a
specific capability requirement.

**Acceptance evidence:** Approved consumer contracts and independent fixtures verify results,
ordering and limits as applicable. A bounded workload demonstrates the selected delivery mode;
access/privacy and HTTP/gRPC compatibility checks cover affected consumers. Selecting one
capability does not commit the others.

#### issue-266-N04 Dashboard recovery and stronger event guarantees

**Requirement:** Separately assess Dashboard projection replay, rebuild, reconciliation,
quarantine or stronger event-processing guarantees when an accepted recovery or business objective
requires them. Define the selected state, source-history and authority model for `policy_stats`
and its registration consumer before introducing new recovery behavior.

**Why deferred:** These capabilities exceed the accepted migration's event semantics. Preserving
existing documents and consumer progress during ordinary processing, handover and retirement
remains mandatory; those obligations do not imply a new recovery subsystem or stronger ordering,
deduplication or delivery guarantees.

**Reconsider when:** An accepted business or operational requirement identifies a recovery or
event-guarantee gap beyond existing behavior. Cutover or Java retirement alone is not a trigger.

**Acceptance evidence:** The receiving ticket defines state/source ownership, retention,
permissions and the precise guarantee. Independent failure cases and operator validation prove
the selected recovery path, interruption/restart behavior and preservation of unrelated state;
history gaps and unsupported guarantees are reported explicitly.

**Related entries:** [issue-215-N14](#issue-215-n14-authoritative-go-era-recovery) concerns the
Policy Search projection, while [issue-215-N11](#issue-215-n11-durable-policy-event-publication)
owns the optional producer-publication improvement. Reuse or coordinate those scopes if needed;
this Dashboard entry does not duplicate their delivery commitments or select a producer redesign.

### Issue 247 Centralize reusable Go-service repository tooling

Origin: issue-247 requirements assessment N01 and N02, added after the three-service scope
reassessment on 2026-11-10. The entries remain separate from issue 247's mandatory generic-script,
Dockerfile-generation, configuration and compatibility scope.

Source ticket: [issue 247](https://github.com/igor-baiborodine/insurance-hub/issues/247).
Local assessment: `ai/artifacts/epic-4.4/issue-247/issue-247-requirements.md` (ignored local
evidence).

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [issue-247-N01](#issue-247-n01-docker-bake-orchestration) | Docker Bake orchestration | Deferred | Unassigned; reconsider for a measured concurrent multi-service build need |
| [issue-247-N02](#issue-247-n02-internal-builder-and-runtime-base-image) | Internal builder and runtime base image | Deferred | Unassigned; requires publication, provenance, patching and vulnerability ownership |

#### issue-247-N01 Docker Bake orchestration

**Requirement:** Add Docker Bake configuration for concurrent or coordinated multi-service image
builds while preserving each service's build context, arguments, tags, generated Dockerfile and
Make-owned checks.

**Why deferred:** Bake coordinates build invocation but does not replace the shared Dockerfile
renderer or other generic repository tooling required by issue 247. Existing Make owners support
the current one-service-at-a-time workflow, so another orchestration interface would add complexity
without a demonstrated delivery benefit.

**Reconsider when:** Concurrent multi-service builds become a measured developer or CI need and
the existing service-selected Make workflow is a material bottleneck.

**Acceptance evidence:** Representative service and multi-service builds prove that Bake preserves
contexts, arguments, tags, release identity and owning checks. Measured runtime or maintenance
benefit justifies the extra interface, and documented Make/Bake ownership prevents divergent build
paths.

#### issue-247-N02 Internal builder and runtime base image

**Requirement:** Publish and maintain pinned internal builder and runtime base images for common Go
service image layers when repeated installed tooling or runtime content warrants a shared artifact.

**Why deferred:** A shared base image adds registry publication, provenance, patching,
vulnerability response and consumer-upgrade ownership. Current commonality can be expressed by the
required typed Dockerfile renderer without adding this release dependency or erasing
service-specific build instructions.

**Reconsider when:** Common installed tooling or runtime content becomes substantial and repeated,
and measurements show that a maintained base image materially improves build time, image size or
patch management.

**Acceptance evidence:** Published images are pinned and traceable to reviewed source, supported
service builds consume them without losing release identity or service-specific instructions, and
measured benefit justifies the dependency. Ownership covers compatibility, vulnerability response,
patch cadence, retention and consumer upgrades.

### Issue 288 Exact Dashboard monetary storage

Origin: issue-288 PR1 independent review and maintainer follow-up on 2026-11-06. The current agent
sales increment deliberately preserves the legacy Elasticsearch `double` aggregation and Java
`BigDecimal.valueOf(double)` output contract; this entry records the separately scoped data-model
improvement without changing PR1 parity.

Source ticket: [issue 288](https://github.com/igor-baiborodine/insurance-hub/issues/288).

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [issue-288-N01](#issue-288-n01-exact-monetary-storage-and-aggregation-semantics) | Exact monetary storage and aggregation semantics | Deferred | Unassigned; requires an approved currency/scale contract and data migration |

#### issue-288-N01 Exact monetary storage and aggregation semantics

**Requirement:** Define the authoritative monetary unit, currency handling, maximum magnitude and
required fractional scale for Dashboard premiums. Replace binary floating-point storage and
aggregation in `policy_stats` with an explicit exact representation, preferably signed `long` minor
units when one fixed business scale is accepted, or a separately justified fixed-scale mapping.
Update every producer, mapping, reader and consumer together; preserve currency identity where more
than one currency can occur.

**Why deferred:** Issue 288 is a behavior-preserving migration. Its accepted oracle intentionally
retains legacy values such as `1.005`, `1.0E-7` and `0.30000000000000004`; selecting cents or another
scale would change results. The current ticket does not own the projection writer, historical
reindexing or a product decision about rounding and fractional precision. Elasticsearch
`scaled_float` also rounds to its configured factor and can saturate at `long` limits, so adopting it
without those bounds would replace one implicit precision rule with another.

**Reconsider when:** The product/data owner defines premium currency and scale, a measured precision
error affects accepted analytics, or the Dashboard projection writer and reindex lifecycle are
selected for coordinated change.

**Acceptance evidence:** A decision record compares explicit minor units and any fixed-scale
alternative against representative production ranges and currencies. Independent fixtures prove
write, reindex, sum, filter and API behavior at fractional, rounding, negative, zero, maximum-total
and overflow boundaries; totals remain exact within the selected aggregation range. Delivery
identifies the authoritative writer, dual-read or cutover sequence, historical-data treatment,
index/template and least-privilege changes, consumer compatibility, rollback and post-cutover
verification. Elasticsearch's double-based aggregation limits and `scaled_float` rounding/saturation
are measured rather than assumed away.

## Sub-epic 4.6 Chat migration to Go

Parent: [issue 388](https://github.com/igor-baiborodine/insurance-hub/issues/388).
The base migration preserves the single-replica, process-local Java Chat behavior exactly. The
optional capabilities below were identified during issue-388 assessment and remain outside its
parity-only scope.

### Issue 388 Migrate Chat to Go and retire its Java service

Origin: issue-388 requirements assessment N01–N03, added to this ledger at the user's request on
2026-11-17. Source IDs are preserved. Recording these entries does not select them for Phase 4.6
delivery or change the requirement that its Go implementation match Java functionality without
enhancements.

Source ticket: [issue 388](https://github.com/igor-baiborodine/insurance-hub/issues/388).

Local assessment: `ai/artifacts/epic-4.6/issue-388-requirements.md` (ignored local evidence).

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [issue-388-N01](#issue-388-n01-shared-fanout-and-multi-replica-ordering) | Shared fanout and multi-replica ordering | Deferred | Unassigned; requires a concrete availability or capacity need |
| [issue-388-N02](#issue-388-n02-persistent-chat-history-and-retention) | Persistent chat history and retention | Deferred | Unassigned; requires a product need and data policy |
| [issue-388-N03](#issue-388-n03-internal-grpc-streaming-api) | Internal gRPC streaming API | Deferred | Unassigned; requires a named caller and approved contract |

#### issue-388-N01 Shared fanout and multi-replica ordering

**Requirement:** Add a shared fanout mechanism and an explicit cross-replica ordering/delivery
contract when Chat must run more than one active replica. Preserve case-insensitive room identity,
sender exclusion and the selected join/message/disconnect representation across replicas. Define
broker or transport ownership, bounded buffering, failure/reconnect behavior and rollout from the
process-local implementation.

**Why deferred:** The Java workload and the parity-only Go migration use one active replica with
process-local rooms. A shared fanout dependency would add state, failure modes and delivery
semantics without a current functional or measured capacity requirement.

**Reconsider when:** An accepted availability, maintenance or measured capacity objective requires
more than one active Chat replica.

**Acceptance evidence:** At least two active replicas pass independently specified room-isolation,
sender-exclusion, ordering, duplicate/loss, slow-consumer, replica-failure and reconnect scenarios
without relying on session affinity. Deployment, readiness, observability and recovery evidence
identify the shared fanout owner and prove that a partial outage does not silently split rooms.

#### issue-388-N02 Persistent chat history and retention

**Requirement:** Add persistent Chat history only with an approved user experience, data model,
authorization, retention/deletion policy and retrieval contract. Define message identity, ordering,
storage ownership, limits and treatment of existing live-only sessions.

**Why deferred:** The Java service has no inspected database or history endpoint, and Phase 4.6 is
an exact functional migration. Persistence would introduce durable personal data and new product,
privacy, storage and operational behavior.

**Reconsider when:** A product owner identifies a concrete history use case and approves who may
read/delete messages, how long they are retained and which clients consume them.

**Acceptance evidence:** Independent fixtures and access tests prove authorized bounded history,
ordering, pagination or other selected limits, retention expiry, deletion and denied cross-user or
cross-room access. Migration, backup/recovery, telemetry redaction and operating ownership are
accepted without changing live delivery implicitly.

#### issue-388-N03 Internal gRPC streaming API

**Requirement:** Introduce a versioned internal gRPC streaming API only for a named caller with an
approved framing, identity, authorization, ordering, cancellation, backpressure and error contract.
Keep its business behavior consistent with the selected Chat model without forcing the browser
WebSocket through a loopback RPC solely for code reuse.

**Why deferred:** No internal stream caller exists. The browser WebSocket is the complete current
business boundary, so adding protobuf, gRPC and another transport would expand rather than migrate
the Java service.

**Reconsider when:** A concrete internal consumer cannot use the WebSocket boundary and supplies
observable requirements that justify a streaming contract.

**Acceptance evidence:** The receiving ticket names the caller and contract owner. Generated-code,
wire-compatibility and real-stream tests cover framing, cancellation, backpressure, status mapping,
authorization and lifecycle, while browser WebSocket parity remains intact. Deployment and
telemetry evidence distinguish the two transports and show no unapproved direct access.

## Sub-epic 4.8 Policy migration to Go

Parent: [issue 437](https://github.com/igor-baiborodine/insurance-hub/issues/437).
The migration preserves the accepted Policy lifecycle while establishing explicit Go persistence,
transaction and event-publication ownership. The optional command, domain and administration
refinements below do not change the mandatory termination safeguards or baseline scope.

### Issue 439 Establish Policy storage and failure baselines

Origin: issue-439 Step 3 termination review, added on 2026-11-23 after the Java runtime baseline
could not execute the termination domain operation. These entries separate retry, concurrent-write
and exact natural-expiry decisions from the mandatory Go aggregate, transaction, event and clock
safeguards.

Source ticket: [issue 439](https://github.com/igor-baiborodine/insurance-hub/issues/439).
Local evidence: `ai/artifacts/epic-4.8/issue-439/issue-439-step-03-wire-baseline.md` (ignored local
evidence).

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [issue-439-N01](#issue-439-n01-repeat-safe-termination-commands) | Repeat-safe termination commands | Deferred | Unassigned; select when command retry/idempotency semantics are approved |
| [issue-439-N02](#issue-439-n02-concurrent-termination-protection) | Concurrent termination protection | Deferred | Unassigned; select when concurrent-write behavior becomes an accepted requirement |
| [issue-439-N03](#issue-439-n03-explicit-natural-expiry-termination-semantics) | Explicit natural-expiry termination semantics | Deferred | Unassigned; requires an approved domain outcome for a request on the coverage-end date |

#### issue-439-N01 Repeat-safe termination commands

**Requirement:** Make the Go termination command retry-safe when this capability is selected. If a
policy is already terminated for the same effective date, return the existing successful result
without inserting another version, cover or termination outbox record. Return a typed conflict for
a later command that proposes a different termination date after termination. Use a stable
operation or event-intent key where needed so an ambiguous caller or publisher retry cannot create
a second logical termination effect.

**Why deferred:** The Java runtime failure prevented repeated termination from reaching the domain,
and issue 439 has not yet measured an accepted caller-retry contract. A single successful Go
termination can preserve the established lifecycle without defining broader command idempotency.
Policy Search demonstrates the narrower projection pattern: identical termination events replace
one policy-number document and therefore converge to one effective view, but every event is still
processed and the pattern does not deduplicate Policy versions or producer records.

**Reconsider when:** Gateway or client retries can repeat an ambiguous termination, publication
recovery needs a stable operation identity, or duplicate terminal versions/events are observed.

**Acceptance evidence:** Focused Go application tests and a disposable PostgreSQL/outbox scenario
exercise the original command, an identical repeat, a different-date repeat and an ambiguous
post-commit retry. The accepted outcomes create exactly one logical terminal transition and event
intent, preserve prior history, expose the approved typed conflict and map consistently through the
private API and Gateway. A consumer observation distinguishes one published event from two records
with the same key.

**Related reference:** Policy Search's
[projection use case](../../../services/policy-search-service/internal/application/projection_test.go)
and
[real replacement fixture](../../../services/policy-search-service/internal/testing/event_fixture_integration_test.go)
prove duplicate replacement by policy number. They are a projection precedent, not a producer or
aggregate idempotency guarantee.

#### issue-439-N02 Concurrent termination protection

**Requirement:** When selected, serialize or detect competing Go termination commands before they
can append the same next policy version. Use either a repository row lock such as
`SELECT ... FOR UPDATE` or an explicit optimistic concurrency token, re-evaluate the domain
invariant inside the SQL transaction, enforce uniqueness for `(policy_id, version_number)` and use
a stable uniqueness key for the termination outbox record. Map a detected loser to the approved
idempotent or typed-conflict result; do not retry a non-idempotent transition outside its owning
application transaction.

**Why deferred:** The Java lazy-loading failure preempted the planned concurrent-termination probe,
so no accepted legacy outcome or demonstrated traffic need currently requires this stronger
guarantee. The mandatory Go transaction still owns one command's aggregate and outbox atomicity.
Policy Search is a caution rather than a solution: it deliberately has no lifecycle guard or
cross-topic ordering rule, and a later registration replaces an earlier termination.

**Reconsider when:** Multiple replicas or callers can terminate the same policy concurrently, a
duplicate-version or outbox collision is observed, or the Policy owner selects a formal conflict
or retry contract.

**Acceptance evidence:** A disposable PostgreSQL integration test releases at least two competing
commands against the same initial version and proves the approved winner/loser results, exactly one
new version number, the correct covers, one event intent and no orphan rows. The same test proves
the real uniqueness constraint and selected lock or optimistic-conflict path; focused transport
tests verify the approved conflict mapping.

**Related reference:** Policy Search's number-keyed
[Elasticsearch writer](../../../services/policy-search-service/internal/elasticsearch/writer.go)
keeps one current document, but its accepted registration-after-termination behavior shows why
replacement alone is not an ordering or aggregate-concurrency guard.

#### issue-439-N03 Explicit natural-expiry termination semantics

**Requirement:** Define the Policy result when termination is requested exactly on the current
coverage end date. Select and document one observable rule—an idempotent/no-op success, a typed
domain rejection, or another explicitly approved terminal representation—and apply it consistently
to the private API, Gateway response, aggregate history and `policy-terminated` event behavior.
Do not create an invalid next-day terminal version outside the policy's natural coverage solely to
reuse the ordinary early-termination transition.

**Why deferred:** The Java date range includes its end date, but its terminal-version calculation
starts the new validity period on the following day. The observed Java runtime fails earlier on
lazy aggregate access, so it supplies no wire, state or event oracle for this equality case. The Go
migration can safely implement ordinary in-coverage termination and deterministic business time
without inventing this separate product rule. Repeat protection and concurrency control remain
separately deferred in `issue-439-N01` and `issue-439-N02`.

**Reconsider when:** The Policy owner defines natural-expiry handling, a caller needs an explicit
response for this boundary, or implementation of the ordinary termination path reaches the
coverage-end equality case.

**Acceptance evidence:** Owner-approved API, state and event expectations cover the day before
natural expiry, the exact coverage-end date and the following day. Focused Go domain and
application tests prove the selected equality outcome, no invalid version or cover is created, and
the HTTP/Gateway mapping and event count match the approved contract. If `issue-439-N01` or
`issue-439-N02` is also selected, combined checks prove that the equality rule preserves its
accepted repeat and concurrency outcomes.

### Issue 440 Adopt the Policy PostgreSQL schema and data

Origin: issue-440 Step 5 fresh local-dev qualification, added on 2026-11-24 after comparing the
Product, Pricing, Document and Policy PostgreSQL administration implementations. Policy was aligned
within issue 440; this entry preserves the broader cross-service consistency improvement without
expanding that ticket.

Source ticket: [issue 440](https://github.com/igor-baiborodine/insurance-hub/issues/440).

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [issue-440-N01](#issue-440-n01-align-postgresql-ca-and-managed-secret-boundaries) | Align PostgreSQL CA and managed-Secret boundaries | Deferred | Unassigned; use Pricing administration as the reference behavior |

#### issue-440-N01 Align PostgreSQL CA and managed-Secret boundaries

**Requirement:** Align every PostgreSQL-based service with the Pricing administration boundary.
After validating the exact environment, context, namespaces, CNPG cluster and database endpoint,
read the cluster-derived CA Secret by its canonical name without requiring application ownership
labels. Apply service ownership and application labels only to target, role credential and other
Secrets created and managed by that service. Preserve each service's distinct roles, grants,
database contract and operational interfaces; alignment does not require copying unrelated Pricing
behavior or introducing a shared abstraction.

**Why deferred:** Issue 440 needed only the Policy correction required by its fresh local-dev
qualification. Product and Document already read the canonical CNPG CA without application labels,
but their managed-Secret checks and administration structures differ; reviewing and aligning every
PostgreSQL service would cross multiple completed migration scopes without fixing a current blocker.

**Reconsider when:** A PostgreSQL service next changes its resource-administration tooling, a fresh
installation exposes inconsistent CA or Secret ownership behavior, or repeated implementations
justify a separately scoped common contract.

**Acceptance evidence:** A checked-in service matrix identifies every PostgreSQL administration
owner and proves that each validates its exact cluster coordinates before reading the canonical CA.
Focused tests accept an unlabeled CNPG-generated CA, reject a foreign or mislabeled service-managed
Secret, preserve wrong-target refusal before mutation and cover fresh and split data/service
namespace layouts where supported. The owning format, lint and fast-test gates pass for every
changed service, and a bounded disposable or local fresh-cluster check confirms at least one
representative end-to-end administration flow without changing QA or unrelated resources.

## Sub-epic 4.10 Go service standardization

Parent: [issue 509](https://github.com/igor-baiborodine/insurance-hub/issues/509).
The standardization aligns common runtime, Kubernetes and service-specific conventions across the
eight Go services. The optional Kafka consumer refinements below do not change the mandatory
earliest-offset start, topic provisioning or replay safeguards.

### Issue 550 Start Kafka consumers from the earliest offset

Origin: the issue-550 requirements assessment on 2026-12-20. Dashboard, Payment and Document move
to an earliest-offset start with a safe reset warning, and a dedicated Make target provisions the
two policy event topics. These entries retain the improvements that issue 550 does not need for a
working new cluster. N04 was added on 2026-12-22, when issue 550 gave all four consumers one record
classification that skips and commits a permanently malformed record.

Source ticket: [issue 550](https://github.com/igor-baiborodine/insurance-hub/issues/550).

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [issue-550-N01](#issue-550-n01-long-consumer-offset-retention) | Long consumer offset retention | Deferred | Unassigned; conflicts with issue 550's Kafka retention exclusion |
| [issue-550-N02](#issue-550-n02-policy-search-offset-reset-warning) | Policy Search offset reset warning | Delivered | Delivered on 2026-12-22 by [issue 550](https://github.com/igor-baiborodine/insurance-hub/issues/550) PR13, [#576](https://github.com/igor-baiborodine/insurance-hub/pull/576) |
| [issue-550-N03](#issue-550-n03-shared-kafka-consumer-options) | Shared Kafka consumer options | Deferred | Candidate for [issue 519](https://github.com/igor-baiborodine/insurance-hub/issues/519) |
| [issue-550-N04](#issue-550-n04-dead-letter-topic-for-malformed-records) | Dead-letter topic for malformed records | Deferred | Unassigned; select through a separately accepted receiving scope |

#### issue-550-N01 Long consumer offset retention

**Requirement:** Set the broker's `offsets.retention.minutes` to `2147483647` in the local-dev and
QA Kafka overlays. An empty consumer group then keeps its committed positions instead of losing
them 7 days after its last member leaves. Kafka has no unlimited value for this setting, and
Kafka 4.x has no per-group retention.

**Why deferred:** It covers only offset expiry. It does not help a new cluster, a group that never
committed, which Kafka removes when its last member leaves, local-dev's ephemeral storage, a
deleted or renamed group, or a position below the log start after log retention. The
earliest-offset start already handles all of those cases. A replay is also harmless, because
Dashboard and Payment are idempotent and Document skips a duplicate metadata row. The setting
is broker-wide, needs a rolling broker restart in QA, keeps retired groups indefinitely, and
conflicts with issue 550's exclusion of Kafka retention settings.

**Reconsider when:** Consumers are routinely stopped for more than 7 days, or a replay after
offset expiry becomes costly.

**Acceptance evidence:** The rendered Kafka resources and broker configuration show the value in
both environments. A group that stays empty for longer than the default 7 days keeps its committed
positions and resumes from them. The QA broker rollout completes with no lost topic data or
committed progress.

#### issue-550-N02 Policy Search offset reset warning

**Requirement:** Apply issue 550's safe `kgo.Logger` adapter to both Policy Search consumers. An
out-of-range reset then logs the same fixed warning as Dashboard, Payment and Document, without a
topic, group, partition, offset, payload or raw error.

**Why deferred:** Policy Search already starts and resets from the earliest offset, so the
new-cluster outcome does not depend on it. Adding the warning needs another Policy Search release
beyond issue 550's minimum scope.

**Reconsider when:** Issue 519 maps the service-specific worker capabilities, or an unexplained
Policy Search replay needs diagnosis.

**Acceptance evidence:** A disposable Kafka case with an out-of-range committed position shows that
each Policy Search worker resumes from the earliest retained offset and logs the fixed warning once
with no identifying values. Readiness and the existing projection behavior are unchanged.

**Delivered:** On 2026-12-22, at the user's request, issue 550 PR13
([#576](https://github.com/igor-baiborodine/insurance-hub/pull/576)) added the adapter while
aligning Policy Search with the other consumers.

- **What it added:** both Policy Search consumers use the service-local `resetLogger`. It
  recognizes only franz-go's `received OFFSET_OUT_OF_RANGE` messages, emits the fixed
  `kafka offset reset to earliest` warning and drops every key/value pair.
- **Evidence:** a unit test covers both reset messages, ignored messages and the absence of
  franz-go values. The disposable Kafka case commits a position below each topic's log start; both
  workers resume from the earliest retained offset, the deleted records are not handled, and the
  logs hold exactly two warnings with no topic, group or policy number. Forwarding the key/value
  pairs or removing the adapter fails a test.

#### issue-550-N03 Shared Kafka consumer options

**Requirement:** Provide the common earliest-offset start and reset options and the safe reset
logger from ServiceKit, and adopt them in Policy Search, Dashboard, Payment and Document. Each
service keeps its own group, topics, handlers, commit model and readiness rules.

**Why deferred:** Issue 550 needs only three service-local changes. A ServiceKit release and its
adoption by four services is a separate consolidation with its own release sequence.

**Reconsider when:** Issue 519 or issue 521 consolidates overlapping worker capabilities, or a
further consumer is added.

**Acceptance evidence:** A ServiceKit release provides the options with focused tests. The four
services use them with unchanged behavior: their disposable Kafka cases for missing,
out-of-range and existing positions pass, and their logs keep the same fixed messages.

#### issue-550-N04 Dead-letter topic for malformed records

**Requirement:** Before committing a record that it skips as permanently malformed, each consumer
writes a copy to a per-topic dead-letter topic, one for `policy-registered` and one for
`policy-terminated`.

- The copy keeps the original key, value and trace headers.
- It adds fixed failure headers: the consuming service, a bounded reason such as
  `invalid_envelope` or `missing_policy`, and the source topic, partition and offset.
- The consumer commits the source record only after the dead-letter write is acknowledged. A
  failed write holds the record as a handling failure.
- Logs and metric labels still carry no payload.
- `kafka-topics-deploy` provisions the dead-letter topics with their own retention. Access to their
  payloads follows the same rules as the source topics.
- A documented, separately authorized procedure inspects, replays or discards dead-letter records.

**Why deferred:**

- Since issue 550, Policy Search, Dashboard, Payment and Document skip and commit a malformed
  record with the `malformed` outcome and one fixed warning, so a permanent failure no longer
  blocks its partition. Policy, the system of record, is the repair source.
- Policy writes the envelope from a typed structure, so a malformed record is not expected from it.
  One would come from another producer on the shared topics or from a contract change.
- A dead-letter topic needs two new topics, a producer in each of the four consumers, retention and
  payload-access rules, alerts and a replay procedure. That is beyond issue 550's commit model.

**Reconsider when:** a consumer records a `malformed` outcome in QA, another producer writes to the
policy event topics, or the event contract changes.

**Acceptance evidence:**

- For each consumer, a disposable Kafka case sends an invalid record and then a valid one:
  - the invalid record appears once on the dead-letter topic with its original key, value and the
    failure headers;
  - its source offset is committed only after the dead-letter acknowledgement;
  - the valid record is handled.
- A failed dead-letter write holds the source record without a commit.
- Logs and metric labels carry no payload.
- The dead-letter topics are Ready in local-dev and QA.
- The replay procedure is documented and exercised against a disposable broker.

**Related source:** The cross-service
[Kafka messaging guide](../../go-implementation/kafka-messaging.md#record-handling-and-commits)
names a dead-letter topic as an optional future improvement.

### Issue 519 Align service-specific capabilities and their deployment resources

Origin: the issue-519 requirements assessment on 2026-12-25. Issue 519 aligns the capabilities that
two or more Go services share and explains the intentional differences. Its optional item N01 is
the existing [issue-550-N03](#issue-550-n03-shared-kafka-consumer-options) entry, so the ledger
holds no duplicate of it. Issue 519 keeps it deferred.

Source ticket: [issue 519](https://github.com/igor-baiborodine/insurance-hub/issues/519).

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [issue-519-N02](#issue-519-n02-credential-rotation-for-every-credentialed-service) | Credential rotation for every credentialed service | Deferred | Unassigned; issue 519 explains the current difference instead |

#### issue-519-N02 Credential rotation for every credentialed service

**Requirement:** Every service whose resource administration manages a credential can rotate it the
same way:

- a `resource-rotate` target with guarded recovery, as Product and Dashboard have;
- a credential-revision annotation on the Pod template, which rolls the Pod once after a rotation,
  as Product, Pricing and Document have.

The services with managed credentials are Product, Pricing, Policy, Payment and Document
(PostgreSQL, and MinIO for Payment and Document), and Policy Search and Dashboard (Elasticsearch).
Chat has none.

**Why deferred:** At revision `cccf1b3c`, only Product and Dashboard have `resource-rotate`, and only
Product, Pricing and Document carry a credential-revision annotation. Closing the gap adds a
rotation capability, with its recovery path and tests, to five services. Issue 519 needs only an
explanation of the difference to meet its acceptance criteria, and no rotation is scheduled.

**Reconsider when:** a credential is exposed or must be rotated, a rotation procedure is required
for an environment, or a production environment is planned.

**Acceptance evidence:**

- For each credentialed service, `resource-rotate` replaces each managed credential with its exact
  confirmation, and its recovery restores service after a failure injected at each stage.
- The Pod rolls once through the revision annotation, `resource-verify` passes with the new
  credential, and the old credential is rejected.
- The focused `resource-test-fast` cases cover the rotation guards and recovery.
- The deployment runbooks describe the rotation for each service.

### Issue 520 Make business capabilities visible in each Go service

Origin: the issue-520 requirements assessment on 2026-12-26. Issue 520 records each service's
capabilities, keeps the inward dependency direction inspectable through a recorded import
inspection and review, and adds the service architecture guide. The issue puts a new import
analyzer out of scope, so the automated check is retained here.

Source ticket: [issue 520](https://github.com/igor-baiborodine/insurance-hub/issues/520).

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [issue-520-N01](#issue-520-n01-automated-import-direction-check) | Automated import-direction check | Deferred | Unassigned |

#### issue-520-N01 Automated import-direction check

**Requirement:** An owning Make target checks each Go service module and the scaffold, and fails
when:

- `internal/domain` imports a package of its module;
- `internal/application` imports a module package other than `internal/domain`;
- a package other than `internal/service` imports an adapter, apart from the operational support
  imports listed in the
  [service architecture guide](../../go-implementation/service-architecture.md#operational-support-imports).

**Why deferred:** The eight services conform, and the guide's read-only inspection, run at review
time, finds a violation with one command per module. An analyzer adds a tool and its exceptions
list to every module's checks.

**Reconsider when:** a review finds an outward import, or a new service is added.

**Acceptance evidence:** The target fails on a seeded outward core import and on an unlisted
adapter import, names the offending package, and passes on every module at the revision where it
is introduced.

## Ad hoc repository improvements

### Commit-message policy enforcement

Origin: an ad hoc repository-maintenance review of the commit-message rules and existing
`.githooks` installation mechanism on 2026-10-19. The repository currently relies on authors and
reviewers to validate commit messages manually.

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [adhoc-commit-msg-N01](#adhoc-commit-msg-n01-commit-message-hook) | Commit-message hook | Deferred | Unassigned |

#### adhoc-commit-msg-N01 Commit-message hook

**Requirement:** Add a checked-in `.githooks/commit-msg` hook that validates the mechanically
enforceable parts of the repository's commit-message policy: the eight allowed types, optional
lowercase scope, breaking-change marker placement, optional literal `[issue-<number>]` reference,
required spacing, a non-empty subject, and omission of a final period. Require a breaking-change
body or `BREAKING CHANGE:` footer when the subject uses `!`. Define explicit handling for
Git-generated merge and revert messages and for `fixup!` and `squash!` autosquash messages. Add a
focused disposable-repository test harness, an owning Make target, and synchronized guidance in
the Git rules and `CONTRIBUTING.md`. Keep imperative mood, identifier casing, scope quality, commit
coherence, explanation adequacy, and issue-closing semantics under human review.

**Why deferred:** The current written policy and review process remain usable, and the existing
hook installation mechanism requires no immediate migration. Implementing the hook still needs an
agreed exception policy for Git-generated and temporary commits plus tests that prevent valid Git
workflows from being blocked.

**Reconsider when:** Invalid commit messages repeatedly reach review, automated release or audit
tooling begins to depend on parsed commit subjects, or the repository agrees on merge, revert, and
autosquash behavior.

**Acceptance evidence:** Disposable Git-repository tests prove every documented valid subject and
agreed exceptional message is accepted, malformed types, scopes, markers, issue references,
spacing, empty subjects, final periods, and incomplete breaking changes are rejected, and hook
failures leave the commit message available for correction. The documented installation path
activates both existing and new repository hooks without replacing another configured hooks path;
the Make target runs the focused suite; the Git rules and contributor guidance match the enforced
behavior; and the rules reserved for human review remain clearly identified.
