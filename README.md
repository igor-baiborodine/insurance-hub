<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Insurance Hub](#insurance-hub)
  - [Migration status](#migration-status)
  - [Implemented Go services](#implemented-go-services)
  - [Current container architecture](#current-container-architecture)
  - [Implementation guides](#implementation-guides)
  - [Getting started](#getting-started)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Insurance Hub

[![Go version](https://img.shields.io/github/go-mod/go-version/igor-baiborodine/insurance-hub/main?filename=services%2Fproduct-service%2Fgo.mod&label=Go)](services/product-service/go.mod)
[![Go Module PR Check](https://github.com/igor-baiborodine/insurance-hub/actions/workflows/go-pr-mod.yml/badge.svg?event=pull_request)](https://github.com/igor-baiborodine/insurance-hub/actions/workflows/go-pr-mod.yml)
[![Go Report Card](https://github.com/igor-baiborodine/insurance-hub/actions/workflows/go-report-card.yml/badge.svg?branch=main)](https://github.com/igor-baiborodine/insurance-hub/actions/workflows/go-report-card.yml)
[![Go coverage on main](https://codecov.io/gh/igor-baiborodine/insurance-hub/branch/main/graph/badge.svg)](https://codecov.io/gh/igor-baiborodine/insurance-hub/branch/main)

Insurance Hub is a learning project that migrates the [Micronaut Microservices POC](https://github.com/asc-lab/micronaut-microservices-poc) from Java to Go. An insurance agent can browse products, price an offer, issue a policy, and retrieve its documents through a Vue portal. Issuing a policy also starts the work of opening its payment account, indexing it for search, and updating sales figures.

> Follow the migration from Java to Go in the blog series [Insurance Hub: The Way to Go](https://www.kiroule.com/series/insurance-hub-the-way-to-go/).

## Migration status

**Phase 4 is nearly complete.** All eight business services have completed their Go migrations and own their workloads in local-dev and QA. The remaining Phase 4 work brings their configuration, Make targets, tests, and operator documentation into alignment so a developer can move between services more easily. [Phase 4 tracker](https://github.com/igor-baiborodine/insurance-hub/issues/109) · [Phase 4.10 scope](https://github.com/igor-baiborodine/insurance-hub/issues/509)

The Vue portal, Micronaut Agent Portal Gateway, and Micronaut Auth service still handle user access. The roadmap places edge and identity modernization, including Envoy and Keycloak, in Phase 5. [System overview and migration roadmap](docs/system-overview-and-migration-analysis.md)

## Implemented Go services

| Service | Responsibility |
| --- | --- |
| [Chat](services/chat-service/README.md) | Exchanges messages between agents over WebSockets. |
| [Dashboard](services/dashboard-service/README.md) | Reports sales statistics from registered policies. |
| [Document](services/document-service/README.md) | Generates policy PDFs and retrieves them for the portal. |
| [Payment](services/payment-service/README.md) | Opens policy accounts, records expected debits, and imports bank statements. |
| [Policy](services/policy-service/README.md) | Creates offers, issues policies, and handles terminations. |
| [Policy Search](services/policy-search-service/README.md) | Indexes policy events and serves policy searches. |
| [Pricing](services/pricing-service/README.md) | Calculates premiums from the tariff catalog. |
| [Product](services/product-service/README.md) | Serves the product catalog and coverage definitions. |

## Current container architecture

Nginx serves the Vue app and sends login, business API requests, and chat connections to three different destinations. Each PostgreSQL-backed service owns its database. The two Elasticsearch clients maintain separate indexes. [Frontend routing](legacy/web-vue/nginx-app.conf) · [QA gateway routes](k8s/overlays/qa/svc/agent-portal-gateway/legacy/application.yml) · [QA service overlays](k8s/overlays/qa/svc/)

```mermaid
flowchart LR
    agent(["Insurance agent"])
    subgraph edge["Agent portal and access"]
        web["Vue portal / Nginx"]
        auth["Auth · Micronaut"]
        gateway["Agent Portal Gateway · Micronaut"]
    end
    subgraph services["Go business services"]
        chat["Chat"]
        policy["Policy"]
        product["Product"]
        pricing["Pricing"]
        search["Policy Search"]
        dashboard["Dashboard"]
        document["Document"]
        payment["Payment"]
    end
    subgraph storage["Insurance Hub data stores"]
        pg[("PostgreSQL · service-owned databases")]
        es[("Elasticsearch")]
        policies_bucket[("policies bucket · Document MinIO tenant")]
        payments_import_bucket[("payments-import bucket · Payment MinIO tenant")]
    end
    subgraph platform["Messaging and rendering"]
        kafka[["Apache Kafka"]]
        renderer["JSReport · PDF rendering"]
    end

    agent --> web
    web -->|/login| auth
    web -->|/api/| gateway
    web -->|WebSocket| chat
    gateway -->|HTTP| policy & product & search & dashboard & document & payment
    policy -->|gRPC| product & pricing
    policy -->|policy events| kafka
    kafka -->|registered and terminated| search
    kafka -->|registered| dashboard & document & payment
    auth & policy & product & pricing & document & payment --> pg
    search -->|policy views| es
    dashboard -->|sales statistics| es
    document -->|render policy PDF| renderer
    document -->|store and retrieve PDFs| policies_bucket
    payment -->|import bank statements| payments_import_bucket
```

For a service-by-service view of these connections, see the [C4 container diagram](docs/go-c4-diagrams/container/insurance-hub-container-diagram.puml) and its [container analysis](docs/go-c4-diagrams/container/insurance-hub-container-analysis.md).

An offer uses two synchronous calls. Policy reads the product definition from Product and asks Pricing to calculate the premium from its PostgreSQL tariff catalog. Once a policy is issued, Policy publishes `policy-registered` to Kafka. Document renders the PDF, Payment creates the account and expected debit, and Policy Search and Dashboard update their projections. Policy Search also consumes `policy-terminated`. [Policy](services/policy-service/README.md) · [Document](services/document-service/README.md) · [Payment](services/payment-service/README.md) · [Kafka messaging](docs/go-implementation/kafka-messaging.md)

## Implementation guides

These cross-service guides describe how the Go services implement a shared capability. Each one links to the service READMEs and runbooks for service-specific steps.

| Guide | Covers |
| --- | --- |
| [Dependency access](docs/go-implementation/dependency-access.md) | How the services reach PostgreSQL, Elasticsearch, MinIO, the PDF renderer and upstream gRPC: configuration and trust, bounds, readiness, failure mapping, telemetry, egress and the schema model. |
| [Kafka messaging](docs/go-implementation/kafka-messaging.md) | The policy event topics, the Policy producer and the four consumers, and how they handle failures, replays and data loss. |
| [Kubernetes deployment](docs/go-implementation/kubernetes-deployment.md) | The manifest layout, local-dev direct deployment, QA release bundles and both promotion paths, the release identity, workload conventions and the Secrets each service needs. |
| [Dependency resource administration](docs/go-implementation/dependency-resource-administration.md) | The shared `resource-*` interface for database, search and storage identities, workload Secrets and trust, with its naming and safety rules. |
| [Service identity](docs/go-implementation/service-identity.md) | The runtime identity every service emits, who validates it, and how a release sets the version. |
| [Service architecture](docs/go-implementation/service-architecture.md) | How each service arranges its packages: the inward dependency rule, business names, use cases and ports, the composition root, the README architecture sections and how to inspect a module. |
| [Observability](docs/go-implementation/observability.md) | The traces, metrics and logs every service emits, their naming, units, buckets and labels, the alert and dashboard conventions, trace propagation and log correlation, how to verify a service and the intentional differences. |

## Getting started

1. Follow [CONTRIBUTING](CONTRIBUTING.md#getting-started) to set up the pinned Go and Python toolchains and Docker. Each Go service has its own module and Makefile.
2. Start with the [Product README](services/product-service/README.md) for a small end-to-end example. It follows a catalog read from HTTP through gRPC to PostgreSQL and links to the deployment and observability runbooks. The [module guide](docs/go-module-topology.md) covers the other services, shared libraries, scaffold, and CI checks.
3. To run the platform, use the [cluster setup guide](k8s/base-cluster-how-tos.md) for local-dev on Kind or QA on K3s. The [cluster application guide](k8s/cluster-apps-how-tos.md) covers shared dependencies, Flux delivery in QA, and monitoring with Alloy, Prometheus, Loki, Tempo, and Grafana.

The [business flows](docs/business-flows/) describe the insurance workflows behind the services. The [original application README](legacy/README.md) documents the project's starting point.
