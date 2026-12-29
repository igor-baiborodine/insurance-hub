<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Service architecture](#service-architecture)
  - [Dependency rule](#dependency-rule)
    - [Operational support imports](#operational-support-imports)
  - [Screaming names](#screaming-names)
  - [Package responsibilities](#package-responsibilities)
  - [Use cases](#use-cases)
  - [Ports and adapters](#ports-and-adapters)
  - [Permitted variations](#permitted-variations)
  - [README architecture sections](#readme-architecture-sections)
  - [Inspecting a module](#inspecting-a-module)
  - [Why this approach](#why-this-approach)
  - [Service references](#service-references)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Service architecture

This guide describes how every Insurance Hub Go service and the
[Go service scaffold](../../templates/go-service) arrange their packages: the dependency rule, the
names that state each service's business, the use-case and port shapes, the composition root and
the permitted variations. It also says what a README architecture section shows and how to inspect
a module. Each service's README owns its own capabilities, package map, diagram and request
walkthrough; the [service references](#service-references) link to them.

The structure is a lightweight Clean architecture with hexagonal ports and screaming names. The
[Go architecture rule](../../ai/framework/rules/go/architecture.md) states the general policy;
this guide records how the services apply it. For dependency failure mapping, diagnostics and
telemetry, see [Dependency access](dependency-access.md#failure-mapping-and-diagnostics).

## Dependency rule

Source dependencies point inward, toward the business core:

| Package | May import from its own module |
| --- | --- |
| `internal/domain` | Nothing. Only the standard library and pure libraries, such as `shopspring/decimal` in Dashboard and Pricing |
| `internal/application` | `internal/domain`, plus pure libraries, such as `libs/mvel` in Pricing |
| Adapters | The core packages, generated API packages, their own generated storage package (such as `internal/postgres/dbgen`), `internal/config` and `internal/telemetry` |
| `internal/service` | Everything it constructs |

- No core package imports a transport, a generated API or storage package, a driver, configuration,
  an adapter or the composition root. Aliases, embedded fields and port signatures count as imports:
  a port never exposes a protobuf message, a generated row or an adapter type.
- Adapters do not import each other. Only `internal/service` imports and constructs concrete
  adapters.
- Go's `internal` visibility does not enforce this rule. The [inspection](#inspecting-a-module)
  does.

```mermaid
flowchart LR
    composition["internal/service"] --> inbound["inbound adapters<br/>grpc, kafka, importer"]
    composition --> outbound["outbound adapters<br/>postgres, objectstore, elasticsearch"]
    composition --> application["internal/application"]
    inbound --> application
    outbound --> application
    outbound --> domain["internal/domain"]
    application --> domain
    application -.->|"runtime: calls a port"| outbound
```

Solid arrows are source imports, from the importing package to the imported one. The dashed arrow
is a runtime call through an application-owned port; the outbound adapter satisfies the port
implicitly, so the call adds no application import of the adapter.

### Operational support imports

`internal/telemetry` and `internal/administration` are support packages, not adapters on the
request path. They may import core types, and an adapter's exported outcome or decoding types,
when they observe or check that adapter's work. Each such adapter import has a reason:

| Service | Import | Reason |
| --- | --- | --- |
| Payment | `telemetry` → `importer` | Records the bounded `importer.Outcome` of each statement-import tick in its signals |
| Chat | `telemetry` → `websocket` | Records the bounded handshake outcomes and close reasons in its signals |
| Product | `administration` → `postgres` | Checks the seed catalog with `postgres.DecodeProduct`, the decoder the runtime reader uses |

A new adapter import outside `internal/service` needs the same kind of reason, recorded in the
service's README. Imports of core types, such as Product's `telemetry` classifying application
errors, need none.

## Screaming names

A reader can list a service's capabilities and use cases from its names alone:

| Level | Names the business | Example |
| --- | --- | --- |
| Module | The service's capability | `payment-service` |
| Core files | One capability or use case each | `list_accounts.go`, `import_statement.go` |
| Core types | Values, use cases and ports | `BankStatement`, `ImportStatement`, `StatementObjects` |
| Use-case method | Always `Execute` | `ImportStatement.Execute` |

Packages inside a service keep their layer and technology names, such as `application`,
`postgres` and `grpc`, so the same package plays the same role in every service. Identifiers and
comments describe the service's own contract, for example the response shape or the number format
it produces.

## Package responsibilities

| Package | Responsibility |
| --- | --- |
| `cmd/server`, `cmd/migrate`, `cmd/seed` | Thin entry points: load settings, own signals and the exit code, delegate to the composition root |
| `internal/service` | Composition root: acquires shared resources, constructs adapters and use cases, wires them, and owns readiness, startup rollback and shutdown |
| `internal/domain` | Business values, their invariants and domain errors, such as Payment's `NewBankStatement` and Dashboard's `RoundPremiumAmount` |
| `internal/application` | The use cases, the ports they consume, and application errors |
| `internal/grpc` | Inbound: protobuf validation, mapping to and from core values, deadlines, limits and safe status mapping |
| `internal/gateway` | Inbound HTTP: the generated gRPC-Gateway client over a process-local gRPC connection, the HTTP contract and its safe error bodies |
| `internal/kafka` | Inbound consumers (Dashboard, Document, Payment, Policy Search) decode the event envelope; Policy's outbound publisher sends its outbox intents |
| `internal/importer`, `internal/websocket` | Inbound: Payment's statement scheduler and Chat's WebSocket sessions |
| `internal/postgres`, `internal/elasticsearch`, `internal/objectstore`, `internal/jsreport`, `internal/providers` | Outbound: implement the ports, own drivers, generated rows and external payload decoding, and translate failures into the port's errors |
| `internal/config`, `internal/logger`, `internal/telemetry`, `internal/administration` | Settings, safe logs, telemetry, and administrative jobs such as schema migration and seeding |
| `api/`, `gen/` | The versioned protobuf contract and its generated code |
| `internal/testing` | Integration test support, outside the production dependency closure |

A service has only the packages it needs. Policy reaches Product and Pricing through
`internal/providers`; Document renders through `internal/jsreport`.

## Use cases

Each use case is one type named after what it does, with a constructor and one method:

- `New<UseCase>` takes the ports, clocks and limits the use case needs and rejects a missing one.
- `Execute` runs the use case. It takes and returns domain values, primitives and its own input
  and output types only where it needs them, such as Policy's `IssuePolicyCommand` or Document's
  `GenerationResult`.

Inbound adapters receive each use case as a function type that they declare and name after the
use case, for example Payment's `grpc.ListAccounts` and `kafka.RegisterPolicy`, or Policy
Search's `kafka.ProjectPolicy`:

```go
// ListAccounts invokes the application use case without exposing transport types to it.
type ListAccounts func(context.Context) ([]domain.Account, error)
```

- A signature uses only core types, `context.Context` and primitives.
- The composition root injects the use case's `Execute` method value, such as
  `listAccounts.Execute`.
- A wrapper in the composition root may add telemetry around `Execute` and nothing else, as
  Product's application spans and Policy Search's `productionQuery` do. A business decision there
  is a defect.

## Ports and adapters

- **Ports** are interfaces declared in `internal/application`, with only the operations their
  consumers call. They are named for their business purpose: `ProductReader`, `TariffReader`,
  `StatementObjects`, `PolicyRenderer`. A use case consumes most ports. A port may also serve an
  adapter-driven worker: Policy's `internal/kafka` publisher drains committed event intents
  through `application.EventIntentStore`, which `internal/postgres` satisfies. The port stays in
  `application` because it carries the application's `EventIntent` value, and it keeps the two
  adapters from importing each other. An adapter may also declare a small interface of its own
  for a collaborator it drives, using only core types and primitives: Payment's
  `internal/importer` scheduler finds its work through `SourceCatalog` and `PostedSourceReader`,
  which `internal/objectstore` and `internal/postgres` satisfy and the composition root injects,
  so the adapters still import nothing of each other.
- **Outbound adapters** satisfy a port implicitly and return their concrete type from their
  constructor. They map storage and external formats to core values, for example Payment's object
  store decodes the bank's CSV file into rows for `domain.NewBankStatement`.
- **Inbound adapters** validate their protocol, map wire formats to core values and back, and map
  core errors to safe protocol statuses. Every transport of one capability calls the same use case.
- **Errors** are translated at the adapter: an outbound adapter returns the port's error, such as
  `application.ErrAccountNotFound`, keeping the cause inspectable, and an inbound adapter maps it
  to its protocol. [Dependency access](dependency-access.md#failure-mapping-and-diagnostics) owns
  the failure classes and their [telemetry](dependency-access.md#dependency-telemetry).

## Permitted variations

- **Chat** has one core package, `internal/chat`, with the room hub and its sessions, instead of
  `domain` and `application`. Its behavior is a process-local broadcast with no use-case logic
  beyond the hub, so it has no use-case types: `internal/websocket` calls the hub directly. The
  dependency rule still applies; `internal/chat` imports only the standard library.
- **The scaffold** has no business packages. A service created from it adds `internal/domain`
  and `internal/application` when it gains business behavior.

## README architecture sections

Each service README has an architecture section with:

- the business capabilities and their use cases;
- a package map naming each package's responsibility;
- a Mermaid component diagram;
- one request walkthrough, from the entry point through the use case to the adapter.

In the diagram, solid arrows are source dependencies: the importing package points at the package
it imports. Every solid arrow matches an import in the [inspection](#inspecting-a-module), and
every import between the module packages the diagram shows has an arrow.
Dashed arrows are runtime calls, startup injection or infrastructure, and carry a label. A
sentence above the diagram states this notation. A component diagram is not a deployment diagram.

## Inspecting a module

Run the read-only inspection from the module directory:

```bash
GOWORK=off go list -f '{{.ImportPath}}: {{join .Imports " "}}' ./cmd/... ./internal/...
```

Then check the output and the code:

1. `internal/domain` imports no package of the module, and `internal/application` imports only
   `internal/domain` and pure libraries.
2. Every import of an adapter outside `internal/service` is a listed
   [operational support import](#operational-support-imports).
3. The port signatures in `internal/application` use only core types.
4. Each use case has `New<UseCase>` and `Execute`, and each inbound adapter declares one function
   type per use case it calls.
5. Each solid arrow in the README diagram, including those from the `cmd/` entry points, matches
   an import, and each import between the drawn module packages has one.

The inspection is a review aid, not an automated gate. Go's `internal` rule and the module checks
do not enforce layering inside a module, and an import list does not prove runtime behavior; the
module's tests do.

## Why this approach

The structure combines a few ideas, each kept for a concrete reason:

- **The inward dependency rule** keeps business policy free of infrastructure. Payment's
  `application` posts statements to PostgreSQL and archives them in MinIO, yet imports only its
  `domain`, so its use-case tests run against fakes of its ports.
- **The domain at the center**, as in Onion architecture, gives the business values and rules one
  home that every adapter shares. Payment's statement and premium rules, Dashboard's premium
  rounding and Policy's offer and termination rules live there, and their adapters only decode.
- **Use-case types**, as in Clean architecture, give each operation one named entry point.
  Policy's `CreateOffer`, `IssuePolicy`, `GetPolicy` and `TerminatePolicy` serve both gRPC and
  HTTP through one call each.
- **Hexagonal ports** let a use case depend on what it needs, not on a technology. Document's
  generation reaches the PDF renderer, the object store and PostgreSQL through `PolicyRenderer`,
  `DocumentUploader` and `DocumentMetadataWriter`.
- **Screaming names** make the business visible. Payment's `application` files read as its use
  cases: `list_accounts.go`, `get_account_balance.go`, `register_policy.go`,
  `import_statement.go` and `post_statement.go`.

Some parts of these architectures are left out, because the services are small:

- **Presenters and per-layer boundary objects.** Adapters map core values straight to protobuf or
  HTTP. Product maps its domain `Product` to protobuf, and its gateway maps that to the HTTP shape.
- **A ring of domain services.** Rules are constructors and functions on values, such as
  `domain.ParsePremium`.
- **Command buses and generic handlers.** The composition root injects `Execute` directly, so a
  call can be followed in the editor.
- **Feature packages inside a service.** Each service is one bounded capability with at most five
  use cases, so one `application` package stays readable.

A layered design, where the business layer calls a persistence layer below it, does not fit: the
business code would import the database adapter. With ports, Pricing's `CalculatePrice` reads its
tariffs through `TariffReader` and does not know they come from PostgreSQL.

The trade-offs are more interfaces and more mapping code. Payment has six ports, and a Product
read crosses four representations: stored JSONB, domain values, protobuf and the HTTP response.
In return, every boundary has one owner, and a change to storage or a wire format stays in its
adapter.

## Service references

| Service | Architecture section |
| --- | --- |
| Chat | [Architecture and ownership](../../services/chat-service/README.md#architecture-and-ownership) |
| Dashboard | [Package map](../../services/dashboard-service/README.md#package-map) |
| Document | [Architecture and ownership](../../services/document-service/README.md#architecture-and-ownership) |
| Payment | [Service architecture](../../services/payment-service/README.md#service-architecture) |
| Policy | [Package map and request walkthrough](../../services/policy-service/README.md#package-map-and-request-walkthrough) |
| Policy Search | [Architecture and ownership](../../services/policy-search-service/README.md#architecture-and-ownership) |
| Pricing | [Package map and request walkthrough](../../services/pricing-service/README.md#package-map-and-request-walkthrough) |
| Product | [Product catalog architecture](../../services/product-service/README.md#product-catalog-architecture) |
| Scaffold | [Package map and request walkthrough](../../templates/go-service/README.md#package-map-and-request-walkthrough) |
