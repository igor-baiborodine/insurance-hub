<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Phase 5 nice-to-have requirements ledger](#phase-5-nice-to-have-requirements-ledger)
  - [Maintaining the ledger](#maintaining-the-ledger)
  - [Policy service](#policy-service)
    - [phase-5-N01 Policy command idempotency](#phase-5-n01-policy-command-idempotency)
  - [Pricing service](#pricing-service)
    - [phase-5-N02 Analyst-managed tariffs](#phase-5-n02-analyst-managed-tariffs)
  - [Offer endpoint rate limiting](#offer-endpoint-rate-limiting)
    - [phase-5-N03 Offer load shedding in Policy](#phase-5-n03-offer-load-shedding-in-policy)
    - [phase-5-N04 Per-agent offer rate limit at the edge](#phase-5-n04-per-agent-offer-rate-limit-at-the-edge)
    - [phase-5-N05 Mesh inbound rate limit for Policy](#phase-5-n05-mesh-inbound-rate-limit-for-policy)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Phase 5 nice-to-have requirements ledger

This ledger tracks optional improvements identified for Phase 5. It preserves each requirement,
the reason for deferral, the trigger for reconsidering it, and the evidence required if it is
selected later.

An entry does not add work to an accepted ticket scope or block its completion. Selecting an entry
for delivery requires an owning ticket with agreed scope and acceptance criteria. Mandatory
requirements and unresolved completion blockers belong in that ticket, not in this ledger.

## Maintaining the ledger

- Use stable IDs in the form `phase-5-N<nn>` for phase-level entries. Preserve IDs from source
  requirements, assign the next unused number, and never reuse a retired ID.
- For each entry, record the requirement, deferral rationale, reconsideration trigger, and
  acceptance evidence. Treat triggers as planning guidance, not automatic commitments.
- Maintain status and follow-up links in the index. When scheduling work, link the receiving ticket
  and record the decision date. When closing an entry, record the date and delivery evidence or the
  reason it was dropped. Retain the entry for traceability.
- If another source identifies the same improvement, reference the existing entry and add that
  source rather than creating a duplicate.

| Status | Meaning |
| --- | --- |
| Deferred | Retained for future consideration; no delivery commitment. |
| Scheduled | Included in an identified ticket's accepted delivery scope. |
| Delivered | Acceptance evidence is linked and the selected work is complete. |
| Dropped | Deliberately declined or superseded; the reason or replacement is recorded. |

## Policy service

Origin: issue 442 review follow-up, added after Policy lifecycle PR1 confirmed that the existing
Go API intentionally creates a new result for every successful mutation invocation. Phase 5 will
replace the Java Agent Portal Gateway with Envoy and introduce Linkerd, so command identity and
retry ownership must be agreed before either layer may replay Policy writes.

Related sources: [issue 442](https://github.com/igor-baiborodine/insurance-hub/issues/442),
[Phase 5 architecture](../../system-overview-and-migration-analysis.md#phase-5-modernize-edge-and-authentication-add-service-mesh),
and the Phase 4 termination-specific entries
[`issue-439-N01`](../phase-4/phase-4-nice-to-have-ledger.md#issue-439-n01-repeat-safe-termination-commands)
and
[`issue-439-N02`](../phase-4/phase-4-nice-to-have-ledger.md#issue-439-n02-concurrent-termination-protection).

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [phase-5-N01](#phase-5-n01-policy-command-idempotency) | Policy command idempotency | Deferred | Unassigned; select before enabling retries that can replay Policy mutations |

### phase-5-N01 Policy command idempotency

**Requirement:** Define request-level idempotency for the mutable Policy operations `POST /offers`,
`POST /policies`, and `POST /policies/terminate` before Envoy, Linkerd, or another caller may retry
them after an ambiguous outcome. Add an opaque caller-generated command identity to the versioned
Go contract and propagate it unchanged across the trusted edge and mesh boundaries. In the owning
Policy transaction, persist the operation, command identity, a deterministic fingerprint of the
validated request, the command result, and its stable logical outbox intent.

An identical identity and payload must return the original successful result without another
offer, policy, version, cover, or logical event intent. Reusing an identity with different input
must fail with an approved typed conflict and no additional writes. Concurrent copies must
converge on the same result. Different command identities must continue to represent intentional
distinct commands, including two valid issuances from one offer. Termination must incorporate the
approved repeat and concurrency outcomes from `issue-439-N01` and `issue-439-N02` rather than
introducing a second termination contract. `GET /policies/{policyNumber}` remains a read-only,
side-effect-idempotent lookup and does not require a command record. Physical Kafka redelivery of
one stable intent remains governed by the accepted at-least-once publication contract.

**Why deferred:** Issue 442 explicitly excludes public command idempotency and delivers the
private lifecycle without a command identity. The Phase 5 Envoy routes, Linkerd retry policy,
trusted identity propagation, retention period, conflict response, and database ownership for
deduplication have not yet been accepted. Adding only an issuance guard now would leave offer and
termination retries inconsistent and would pre-empt the termination-specific decisions already
retained in the Phase 4 ledger.

**Reconsider when:** Phase 5 defines the Envoy-to-Go contract and Linkerd retry ownership, before
any retry policy can replay a Policy mutation, before the Java Agent Portal Gateway is removed, or
when an ambiguous response or concurrent caller produces a duplicate Policy effect.

**Acceptance evidence:** A focused disposable PostgreSQL/outbox smoke exercises each mutable
operation's first command, a lost-response replay, concurrent identical copies, and command-identity
reuse with different input. It proves one accepted result and one logical effect for identical
copies, an approved conflict with no new writes for mismatched input, and distinct results for
intentional commands with different identities. The termination cases also prove the selected
repeat and concurrent outcomes from the Phase 4 entries. A repeated lookup produces no writes.
Focused HTTP and gRPC checks verify identity propagation and sanitized conflicts, while an isolated
Envoy/Linkerd route proves that retry configuration cannot replay a mutation unless the
idempotency contract is active. Evidence compares aggregate, version, cover, command, and outbox
counts without retaining request payloads, command identities, or personal data.

## Pricing service

The [original container diagram](../../go-c4-diagrams/container/insurance-hub-container-diagram.puml)
proposed Tarantool for tariff storage. Today [Pricing](../../../services/pricing-service/README.md)
reads ordered rules from PostgreSQL, evaluates their expressions with the
[Go MVEL library](../../../libs/mvel/README.md), and seeds an embedded catalog during deployment.

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [phase-5-N02](#phase-5-n02-analyst-managed-tariffs) | Analyst-managed tariffs and final premium calculation | Deferred | Unassigned |

### phase-5-N02 Analyst-managed tariffs

**Requirement.** Give authorized pricing analysts or administrators an editor to draft an ordered
tariff decision table, compare sample quotes against the active revision, and publish it with an
effective date. Routine changes to rates, conditions and rule order should take effect without a
code change or service or library release. Publish each revision atomically, record who published
it, and retain its ID with the quoted cover premiums and total on the offer. Once the same workflow
can publish the first live tariff, retire the deployment seeder and keep sample tariffs as fixtures.

Evaluate Tarantool as a rating engine: a stable Lua function would select the applicable revision
and calculate the final cover premiums and total using exact decimal arithmetic. Analysts would
edit table entries through the same interface for every revision. Compare this with evaluating the
same tables in Go over PostgreSQL. Either design could remove Pricing’s dependency on `libs/mvel`
if the tables express the supported tariffs and preserve their behavior.

**Why deferred.** The current service delivers the accepted quote contract. Analyst publication
introduces a new business capability. Tarantool would also introduce a datastore and a Lua runtime
for the team to operate.

**Reconsider when** a pricing owner needs to change a tariff independently of a software release.
Agree which changes analysts may publish and which date selects the revision for a quote.

**Acceptance evidence.** Compare both approaches against the
[four reference tariffs](../../../services/pricing-service/internal/administration/testdata/accepted-tariffs.json).
Check first-matching base rules, ordered markups, half-up rounding per cover after each markup,
totals, and a representative invalid input. In an analyst walkthrough, change the European travel
rate for cover C1 from 26 to 27. For two adults, preview a change from 52 to 54 and verify an
unaffected destination. Publish the revision, reproduce an earlier offer at its original premium,
and show that a later service deployment preserves the published rules. Record the chosen engine
and the maintenance and operational trade-offs that justified it.

## Offer endpoint rate limiting

Origin: design discussion on protecting `POST /offers` from request floods. Every offer calls
Product and Pricing, so a flood mainly exhausts Pricing. Today only the Java Agent Portal Gateway
may reach `policy-api`, and Policy strips caller identity and forwarding headers, so Policy cannot
tell one agent from another. The entries below divide the work by layer: per-agent limits at the
edge, a workload-level backstop in the mesh, and in-process load shedding in Policy. Protection
against volumetric DDoS belongs to a managed edge service in front of a public deployment and is
outside this ledger.

Related sources:
[Phase 5 architecture](../../system-overview-and-migration-analysis.md#phase-5-modernize-edge-and-authentication-add-service-mesh),
the edge and mesh prerequisites in `SEC-17-04` of the
[Phase 4 implementation review](../phase-4/phase-4-implementation-review.md), and
[`phase-5-N01`](#phase-5-n01-policy-command-idempotency) for retry safety.

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [phase-5-N03](#phase-5-n03-offer-load-shedding-in-policy) | Offer load shedding in Policy | Deferred | Unassigned |
| [phase-5-N04](#phase-5-n04-per-agent-offer-rate-limit-at-the-edge) | Per-agent offer rate limit at the edge | Deferred | Unassigned; select with the Envoy offer route |
| [phase-5-N05](#phase-5-n05-mesh-inbound-rate-limit-for-policy) | Mesh inbound rate limit for Policy | Deferred | Unassigned; select after Linkerd default-deny policy for `policy-api` |

### phase-5-N03 Offer load shedding in Policy

**Requirement:** Guard only the `POST /offers` route in `policy-api` with a per-pod token bucket
and a cap on in-flight offers. Over the rate, return `429` with `Retry-After`. At the in-flight cap,
return `503` with `Retry-After`. Reject before the body is decoded or Product and Pricing are
called. Keep rejected requests visible in the route's existing metrics and traces. Load the rate,
burst, and in-flight limits through the bounded service configuration. Size them from the measured
capacity of one pod and Pricing, not from per-user expectations. Bound each Product and Pricing
call with a deadline so that slow dependencies release their slots.

**Why deferred:** No load test has measured offer capacity, and no incident has shown offer
saturation. A per-pod guard cannot attribute requests to an agent, so it protects capacity but
cannot provide fairness.

**Reconsider when:** offer traffic is exposed beyond trusted QA users, a load test or incident shows
that Pricing or Policy is saturated by offers, or before the Envoy route in
[`phase-5-N04`](#phase-5-n04-per-agent-offer-rate-limit-at-the-edge) exists.

**Acceptance evidence:** A focused smoke test sends requests over the configured rate and receives
`429` with `Retry-After`. It holds requests in a stubbed slow Pricing until the in-flight cap is
reached and receives `503`, with no Pricing call for the rejected requests. Requests within the
limits still produce offers. The configuration rejects out-of-range limits. Record the measured
capacity and the chosen limits.

### phase-5-N04 Per-agent offer rate limit at the edge

**Requirement:** On the Envoy route for `POST /offers`, limit offers per authenticated agent. Use
the subject of the validated JWT as the rate-limit key, and apply a looser per-client-IP limit
before authentication. Return `429` with `Retry-After`. Use Envoy's local rate limit filter while
Envoy runs as one replica or when per-replica limits are acceptable. Use a global rate limit
service only when several replicas need an exact shared limit. Set request timeouts, header size
limits, and connection limits on the edge listener. Do not let Envoy or Linkerd retry a `429` or an
ambiguous failure of `POST /offers` unless
[`phase-5-N01`](#phase-5-n01-policy-command-idempotency) is active.

Enable the rate-limit response headers (`x-ratelimit-limit`, `x-ratelimit-remaining`, and
`x-ratelimit-reset`, from IETF draft 03) on the per-agent limit. Derive `Retry-After` on a `429`
from the remaining reset time rather than a fixed value when the window is longer than one second.
When several limits apply, the headers describe the most restrictive one. With the local filter and
more than one Envoy replica, `remaining` reflects only that replica's bucket. If the web client
reads these headers on cross-origin responses, list them in `Access-Control-Expose-Headers`.
Document `Retry-After` as the signal clients must honor, and the other headers as informational.
Decide whether the unauthenticated per-IP limit also exposes them.

**Why deferred:** The Envoy gateway does not exist yet. The Java Agent Portal Gateway is a legacy
component and will not gain new behavior.

**Reconsider when:** Phase 5 defines the Envoy routes and JWT validation for Policy.

**Acceptance evidence:** Against an isolated Envoy route, one agent's requests above the limit
receive `429` with `Retry-After`, while a second agent within its own limit is still served.
Successful and rejected offers carry `x-ratelimit-limit`, `x-ratelimit-remaining`, and
`x-ratelimit-reset` values that match the configured limit. `Retry-After` on a `429` matches the
reported reset time within one second. When the web client is cross-origin, a browser check shows
that it can read the exposed headers. Unauthenticated requests over the per-IP limit are rejected
before JWT validation. Edge metrics show the rejections by route. No retry of a rejected or failed
offer reaches Policy.

### phase-5-N05 Mesh inbound rate limit for Policy

**Requirement:** After Linkerd protects `policy-api` with a `Server` and default-deny authorization,
attach an `HTTPLocalRateLimitPolicy` to that `Server`. Set a total per-pod limit for the port and a
per-client-identity default. Override the default for the edge gateway's service account, which
carries all agent traffic. The limit counts per proxy, so the effective total grows with the
replica count. It covers every route on the port, so it is a backstop and does not replace
[`phase-5-N03`](#phase-5-n03-offer-load-shedding-in-policy) or
[`phase-5-N04`](#phase-5-n04-per-agent-offer-rate-limit-at-the-edge). Do not add `429` to the
retryable statuses for Policy mutations.

**Why deferred:** Linkerd is not installed. Creating a `Server` changes authorization for its port,
and `SEC-17-04` requires proof of mixed meshed and unmeshed traffic, health probes, and workload
identities first.

**Reconsider when:** Linkerd meshes `policy-api` and its authorization policy is accepted, or when
an in-cluster workload other than the gateway can call `policy-api`.

**Acceptance evidence:** In a meshed test namespace, requests from a test client identity above its
limit receive `429` from the proxy and never reach the Go process. The gateway identity keeps its
override. Health probes and authorized callers are unaffected. Linkerd metrics show the rate-limited
requests for the `Server`.
