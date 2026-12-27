<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Dependency resource administration](#dependency-resource-administration)
  - [Ownership and location](#ownership-and-location)
  - [Standard interface](#standard-interface)
  - [Target selection](#target-selection)
  - [Confirmation](#confirmation)
  - [Naming](#naming)
  - [Managed Secrets](#managed-secrets)
  - [Operation pattern](#operation-pattern)
  - [Effective verification](#effective-verification)
  - [Schema migration and seed data](#schema-migration-and-seed-data)
  - [Focused tests](#focused-tests)
  - [Service references](#service-references)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Dependency resource administration

This guide describes how the Insurance Hub Go services administer the dependency resources they
consume: PostgreSQL roles and grants, Elasticsearch indexes, roles and users, MinIO policies and
users, workload Secrets and dependency trust. It owns the shared interface, naming and safety
rules. Each service's README and deployment runbook own its resource inventory, exact commands and
recovery; the [service references](#service-references) link to them.

Resource administration is separate from application startup and ordinary deployment. A service
never creates or repairs dependency resources while starting, and no Flux owner or release bundle
creates, changes or prunes them. Schema migration and seed data have their own interfaces (see
[schema migration and seed data](#schema-migration-and-seed-data)); they are not part of
resource administration.

## Ownership and location

Each service owns the contract for the resources it consumes and the identities that may access
them. The public targets, scripts, tests and service-specific resource definitions live in the
service module:

```text
services/<service>-service/
  Makefile
  scripts/
    administration.py            # optional shared mechanics for this service
    resource_administration.py   # command entry point
    test_resource_administration.py
```

`resource_administration.py` is the command entry point. Reusable mechanics for one service, such
as command execution and Kubernetes helpers, go in `administration.py` only when the entry point
would otherwise become hard to read; Dashboard, Pricing and Product use one.

Shared repository tooling provides generic catalog helpers in
[`scripts/go/service/configuration.py`](../../scripts/go/service/configuration.py):
`resource_target`, `ResourceTarget` and `require_resource_confirmation`. The shared
`scripts/go/service/Makefile` contains no service name, resource inventory or credential rule. The
`resource-*` targets are not catalog dispatch capabilities: run them with
`make -C services/<service>-service resource-<operation>`.

## Standard interface

Every service with dependency resources provides these service-local targets:

| Target | Contract |
| --- | --- |
| `resource-inspect` | Read the complete managed boundary with the administrative identity and report compatibility, ownership and drift. Never mutate. |
| `resource-ensure` | Create missing resources and reapply exact access definitions after a guarded preflight. Preserve compatible populated resources and existing recoverable credentials. Requires its confirmation. |
| `resource-verify` | Use the workload identities to prove the required access and the rejection of unrelated or administrative access. Never mutate. |
| `resource-test-fast` | Run the administration guard tests with fake adapters, without cluster contact. |

Two optional mutations exist only where the service needs them, each with its own confirmation:

| Target | Contract | Provided by |
| --- | --- | --- |
| `resource-rotate` | Explicit credential rotation with recovery or rollback. Never a side effect of `ensure`. | Dashboard (reader), Product (all roles) |
| `resource-revoke` | Destructive removal for an approved retirement scope. Rejects active consumers. | Product |

A service whose administration needs a real dependency to prove its behavior adds
`resource-test-integration` with disposable dependencies (Document, Product). There is no generic
`delete`, `reset` or `recreate` operation.

Each service Makefile follows this shape:

```make
.PHONY: resource-inspect resource-ensure resource-verify resource-test-fast

resource-inspect: ## Inspect <Service> resources without mutation
resource-ensure: ## Create missing <Service> resources without changing compatible state (confirmed)
resource-verify: ## Verify <Service> resources and effective workload permissions
resource-inspect resource-ensure resource-verify: python-runtime-check
	@PYTHONPATH="$(INSURANCE_HUB_ROOT)" PYTHONDONTWRITEBYTECODE=1 KUBECTL="$(KUBECTL)" \
		"$(PYTHON)" scripts/resource_administration.py '$(@:resource-%=%)'

resource-test-fast: python-toolchain-check ## Exercise <Service> resource guards with fake adapters
	@cd "$(CURDIR)" && PYTHONPATH="$(INSURANCE_HUB_ROOT)" PYTHONDONTWRITEBYTECODE=1 "$(PYTHON)" -m pytest -q \
		-p no:cacheprovider -c "$(PYTHON_REPOSITORY_ROOT)/pyproject.toml" --rootdir "$(CURDIR)" \
		-m 'not integration and not acceptance' scripts/test_resource_administration.py
```

Add the scripts to the service's Python format, lint and fast-test file lists.

## Target selection

The operator names the target explicitly, and the administration checks every name against the
[service catalog](../../scripts/go/service/catalog.json) before any cluster contact:

| Input | Must equal |
| --- | --- |
| `<SERVICE>_RESOURCE_ENV` | one of the catalog record's `environments` |
| `<SERVICE>_RESOURCE_CONTEXT` | the target's `context` |
| `<SERVICE>_RESOURCE_SVC_NS` | the target's `namespace` |
| `<SERVICE>_RESOURCE_DATA_NS` | the target's `dataNamespace` |

`<SERVICE>` is the catalog service name in upper case with hyphens changed to underscores, for
example `POLICY_SEARCH_RESOURCE_ENV`. `resource_target` performs these checks and returns a
`ResourceTarget`.

The dependency coordinates come only from the target's `resourceAdministration` catalog block,
never from operator variables or tables in the script. Shared catalog validation checks the
block's shape: lower-camel keys, and values that are names, hosts, endpoints or positive integers.
Each service requires and validates its own keys. For example, Payment's QA target holds:

```json
"resourceAdministration": {
  "postgresCluster": "qa-postgres-payment",
  "postgresHost": "qa-postgres-payment-rw.qa-data.svc.cluster.local",
  "kafkaPublicCASecret": "qa-kafka-cluster-ca-cert",
  "minioNamespace": "qa-minio-payment",
  "minioEndpoint": "https://minio.qa-minio-payment.svc.cluster.local:443"
}
```

The block holds infrastructure coordinates only. Identity constants (owner, roles, users, index,
topics, consumer group) live in the service's code, and the managed Secret names are derived from
the [naming rules](#naming).

A service may need further operation inputs that are not target coordinates, for example
`PRODUCT_RESOURCE_RECOVERY_FILE` for a rotation recovery file or `DOCUMENT_RESOURCE_PROBE_KEY` for
a verification fixture. Its runbook documents them.

## Confirmation

Each mutation requires an exact value, checked before target selection and any cluster contact:

```text
<SERVICE>_RESOURCE_CONFIRM=<operation>-<environment>-<service>-resources
```

For example, `PAYMENT_RESOURCE_CONFIRM=ensure-qa-payment-resources` or
`DASHBOARD_RESOURCE_CONFIRM=rotate-local-dev-dashboard-resources`. `require_resource_confirmation`
implements the check, so a value for another operation or environment is rejected.

## Naming

Use stable domain and access names. Do not put issue numbers, migration stages, `cutover`,
`temporary` or environment names into logical resource identities. The environment belongs in the
deployed Secret name and the catalog target.

For a domain named `<service>`:

| Resource | Pattern | Example |
| --- | --- | --- |
| Service directory and logical application | `<service>-service` | `policy-search-service` |
| Kubernetes application label | `<service>-api` | `policy-search-api` |
| PostgreSQL or Elasticsearch role and user | `go_<service>_<access>`, hyphens changed to underscores | `go_payment_writer`, `go_policy_search_reader` |
| MinIO policy and user | `<service>-<access>` | `document-writer`, `payment-reader` |
| Kafka consumer group | `<service>-service` | `dashboard-service` |
| Credential Secret | `<environment>-<service>-<dependency>-<access>-creds` | `qa-pricing-postgres-seeder-creds` |
| Trust Secret | `<environment>-<service>-<dependency>-ca` | `qa-dashboard-elasticsearch-ca` |
| PostgreSQL enrollment marker | `<environment>-<service>-postgres-admin-target` | `local-dev-policy-postgres-admin-target` |
| Target inputs and confirmation | `<SERVICE>_RESOURCE_<INPUT>` | `DOCUMENT_RESOURCE_CONFIRM` |

`<access>` names what the identity does: `reader`, `writer`, `migrator` or `seeder`. Add a purpose
token, as in `go_<service>_<purpose>_<access>`, only when one service needs two identities with
the same access on different resources. No service needs one today.

Secrets owned by a database cluster, such as the CloudNativePG `<environment>-postgres-<service>-ca`,
keep their cluster's names. Resource administration reads them but does not manage them.

## Managed Secrets

Every Secret that resource administration manages lives in the service namespace and carries the
same labels:

```yaml
metadata:
  labels:
    app.kubernetes.io/name: <service>-api
    app.kubernetes.io/component: <dependency>-<access>
    insurance-hub.io/owner: <service>
```

The component is `<dependency>-trust` for a CA-only Secret and `postgres-administration` for the
enrollment marker. A Secret with a managed name but without these labels is foreign, and
`resource-ensure` stops instead of adopting it.

Each Secret holds only the keys its reader uses:

| Secret | Keys |
| --- | --- |
| PostgreSQL credential | `database-url`, `ca.crt` |
| Elasticsearch credential | `username`, `password` |
| MinIO credential | `endpoint`, `access-key`, `secret-key`, `ca.crt` |
| Trust | `ca.crt` |
| PostgreSQL enrollment marker | `target.json` |

Use the stable service token for ownership metadata. Ownership records who may administer the
resource; it does not change when the implementation changes.

## Operation pattern

The entry point follows one small sequence:

```python
from scripts.go.service.configuration import require_resource_confirmation, resource_target

MUTATING_OPERATIONS = {"ensure"}


def execute(operation: str) -> None:
    if operation in MUTATING_OPERATIONS:
        require_resource_confirmation(SERVICE, operation, os.environ)
    target = resource_target(ROOT, SERVICE, os.environ)
    manager = Administration(target)  # verifies the live cluster, namespaces and dependencies
    current = inspect_managed_boundary(manager)

    if operation == "inspect":
        report(current)
    elif operation == "ensure":
        reject_incompatible_or_foreign_state(current)
        ensure_missing_resources(manager, current)
        verify_managed_boundary(manager)
    else:
        verify_managed_boundary(manager)
```

Apply these rules in order:

1. Validate the operation and the exact confirmation for a mutation.
2. Select one explicit target and check its coordinates against the catalog.
3. Verify the live context, namespaces and dependency identities.
4. Inspect the complete managed boundary before the first mutation.
5. Reject incompatible definitions, foreign ownership and ambiguous partial state.
6. Preserve compatible populated resources and existing recoverable credentials.
7. Create only missing state, or reapply the exact owned role and access definition.
8. Verify through the workload identity and report a redacted result.

When creating a remote identity could leave an unrecoverable password after an interruption,
persist the generated credential in its workload Secret before enabling that identity. A retry
then reuses it. For an update, keep the previous credential until the new credential and Secret
are both verified, and restore it if the update fails. Never print credentials or pass them in
command arguments.

Send Secret manifests and sensitive API bodies through standard input. Use argument arrays rather
than shell command strings, a minimal environment, command deadlines, bounded output, and reliable
cleanup for port-forwards and child process groups. Error messages may name the failed resource or
input but never include Secret values, authorization headers or sensitive response bodies.

For PostgreSQL, the managed role definition includes a `statement_timeout` on every API runtime
role, above the service's `DB_QUERY_TIMEOUT` and below its `REQUEST_TIMEOUT`. `resource-ensure`
applies it, and `resource-inspect` reports it (`statementTimeouts`, or `writerStatementTimeout` for
Policy's and Payment's single writer). `resource-verify` checks it on the role and in a session,
and checks that the server cancels a statement that outlasts it. The
[dependency access guide](dependency-access.md#server-side-statement-timeout) lists the values.

`resource-ensure` never deletes or resets indexes, tables, topics, documents, objects or messages.
It never replaces a compatible mapping or rotates an existing usable credential. If existing state
cannot be proved compatible and owned, it stops before the first mutation and reports the
mismatch.

Kafka topics belong to the infrastructure manifests (`k8s/overlays/<environment>/infra/kafka/topics.yaml`).
Resource administration never creates them. Dashboard, for example, requires its topic to exist,
be Ready and equal the manifest before it continues.

## Effective verification

Verification proves behavior, not only stored configuration:

- Check the exact index mapping, grants, policy or other service-owned resource definition.
- Compare trust material byte for byte with the selected environment's public CA source.
- Authenticate as each workload identity using the credentials from its workload Secret.
- Prove every required read or write action against the owned resource.
- Prove the rejection of unrelated resources and administrative actions. For PostgreSQL, a denial
  is SQLSTATE `42501`, observed inside a rolled-back transaction.
- Check the exact Secret keys, labels and namespace.
- Leave resources, credentials and data unchanged.

Administrative inspection may use a privileged identity. Effective verification uses the same
identity and Secret that the workload uses, so a correct-looking role definition cannot hide a bad
binding or credential.

## Schema migration and seed data

Schema migration and seed data run outside resource administration, after it has prepared the
roles and Secrets. For Document, Payment, Policy, Pricing and Product, migration runs as the
initialization Job of the service's release, followed by the seed for Pricing and Product. The Job
uses the enrollment and migrator Secrets, and the seeder Secret where it seeds, that resource
administration publishes. `resource-inspect` reports the migration state read-only, from the
service's history table: `goose_db_version` for Product and Document, `<service>_schema_version`
for Pricing, Policy and Payment (see
[dependency access](dependency-access.md#schema-migration-and-seed-data)).

## Focused tests

Keep `resource-test-fast` small and centered on failure boundaries:

- Reject a wrong environment, context or namespace before target access, and name the input that
  differs.
- Require the exact mutation confirmation before target selection, and accept the correct one for
  each environment.
- Pin the coordinates and derived Secret names that each catalog target produces.
- Create an absent resource set and preserve compatible populated state.
- Reject incompatible or foreign state before the first mutation.
- Recover safely from a credential Secret or remote identity missing on only one side.
- Apply exact Secret keys, labels and trust data without exposing credentials.
- Prove the required permissions and the rejection of unrelated and administrative access.
- Clean up child processes and redact bounded command failures.
- If rotation exists, prove a successful replacement and a rollback after a failed update.

Use fakes for these tests. Add a disposable dependency smoke (`resource-test-integration`) only
when the resource behavior cannot be established with fakes. Ordinary application tests do not
exercise privileged administration.

## Service references

| Service | Dependencies administered | Optional targets | References |
| --- | --- | --- | --- |
| Dashboard | Elasticsearch `policy_stats` index, reader and writer; Elasticsearch and Kafka trust | `resource-rotate` | [README](../../services/dashboard-service/README.md), [Prepare ordinary resources](../../services/dashboard-service/deployment-runbook.md#prepare-ordinary-resources) |
| Document | PostgreSQL reader, migrator and writer; MinIO reader and writer; JSReport template; Kafka trust | `resource-test-integration` | [README](../../services/document-service/README.md), [Explicit database, writer and template administration](../../services/document-service/deployment-runbook.md#explicit-database-writer-and-template-administration) |
| Payment | PostgreSQL migrator and writer; MinIO reader; Kafka trust | — | [README](../../services/payment-service/README.md), [Dependency access](../../services/payment-service/deployment-runbook.md#dependency-access) |
| Policy | PostgreSQL migrator and writer; Kafka trust | — | [README](../../services/policy-service/README.md), [PostgreSQL storage](../../services/policy-service/deployment-runbook.md#postgresql-storage) |
| Policy Search | Elasticsearch `policy-views` index, reader and writer; Elasticsearch and Kafka trust | — | [README](../../services/policy-search-service/README.md), [Provision and verify dependency resources](../../services/policy-search-service/deployment-runbook.md#provision-and-verify-dependency-resources) |
| Pricing | PostgreSQL reader, migrator and seeder | — | [README](../../services/pricing-service/README.md), [PostgreSQL resource administration](../../services/pricing-service/deployment-runbook.md#postgresql-resource-administration) |
| Product | PostgreSQL reader, migrator and seeder | `resource-rotate`, `resource-revoke`, `resource-test-integration` | [README](../../services/product-service/README.md), [Provision and verify roles, marker, and Secrets](../../services/product-service/deployment-runbook.md#provision-and-verify-roles-marker-and-secrets) |

Chat consumes no administered dependency and has no `resource-*` targets.
