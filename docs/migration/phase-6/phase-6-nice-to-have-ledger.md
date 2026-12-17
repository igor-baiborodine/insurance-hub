<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Phase 6 nice-to-have requirements ledger](#phase-6-nice-to-have-requirements-ledger)
  - [Maintaining the ledger](#maintaining-the-ledger)
  - [Ad hoc repository improvements](#ad-hoc-repository-improvements)
    - [Public demo environment](#public-demo-environment)
      - [adhoc-public-demo-N01 Public demo on the Oracle ARM free tier](#adhoc-public-demo-n01-public-demo-on-the-oracle-arm-free-tier)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Phase 6 nice-to-have requirements ledger

This ledger tracks optional improvements identified during Phase 6 ticket scoping, grouped by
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

## Ad hoc repository improvements

### Public demo environment

Origin: an ad hoc review of low-cost public hosting options on 2026-12-17. The QA environment
runs on three VMs sized for about 40 GiB of memory in total. A snapshot of the running local-dev
Kind cluster, which excludes the observability stack, used about 5.8 GiB of memory and less than
half a CPU core on one node, including the Kubernetes control plane. That footprint fits a single
Oracle Cloud Always Free Ampere A1 instance.

Related sources: [Phase 6 architecture](../../system-overview-and-migration-analysis.md#phase-6-finalization-automation-and-optimization),
[Oracle Cloud Free Tier](https://www.oracle.com/cloud/free/), and
[Always Free resources](https://docs.oracle.com/en-us/iaas/Content/FreeTier/freetier_topics-Always_Free_Resources.htm).

| Ledger ID | Improvement | Status | Follow-up ticket or disposition |
| --- | --- | --- | --- |
| [adhoc-public-demo-N01](#adhoc-public-demo-n01-public-demo-on-the-oracle-arm-free-tier) | Public demo on the Oracle ARM free tier | Deferred | Unassigned |

#### adhoc-public-demo-N01 Public demo on the Oracle ARM free tier

**Requirement:** Provide a publicly reachable Insurance Hub demo on one Oracle Cloud Always Free
Ampere A1 instance (`VM.Standard.A1.Flex`, up to the free allowance of 4 OCPUs and 24 GB of
memory) running a single-node k3s cluster. Deploy the local-dev component set without the
observability stack, pulling published images as QA does rather than locally loaded images.
Publish `linux/arm64` variants of every repository-owned image alongside `linux/amd64`, and
confirm arm64 availability for the third-party images and operators the demo uses. Expose only
the web frontend and its gateway over TLS; keep databases, Kafka, Elasticsearch, MinIO, jsreport,
and administrative interfaces private. Use demo-only credentials and synthetic data, keep
persistent volumes on durable instance storage, and document bootstrap, data-reset, and teardown
procedures. Upgrade the account to Pay As You Go with a budget alert so that idle Always Free
instances are not reclaimed while usage stays within the free limits.

**Why deferred:** A public demo helps present the project, but no migration phase depends on it.
The release workflows currently publish amd64-only images, so the demo first requires
multi-architecture builds. It also adds internet-facing hardening and the operation of another
environment. Free ARM capacity is not guaranteed in every region, and the home region cannot be
changed after sign-up.

**Reconsider when:** A public demo is needed for a presentation, portfolio, or external review, or
after Phase 5 replaces the Java gateway and authentication service and fewer Java images need
arm64 builds.

**Acceptance evidence:** The instance stays within the Always Free limits, a budget alert is
configured, and the billing account shows no charges over a full billing cycle. Every deployed
image resolves to an arm64 manifest, and the documented bootstrap starts the demo without amd64
emulation. An external smoke test loads the frontend over TLS and completes a representative
business flow, such as creating an offer and searching for the resulting policy, while an external
check finds no other public endpoints. Measured steady-state memory leaves headroom within the
instance, the reset procedure restores the seeded demo data, and teardown removes only resources
owned by the demo.
