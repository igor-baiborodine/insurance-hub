<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Insurance Hub container analysis](#insurance-hub-container-analysis)
  - [Portal routes](#portal-routes)
  - [Offer and policy lifecycle](#offer-and-policy-lifecycle)
  - [Policy event consumers](#policy-event-consumers)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

# Insurance Hub container analysis

The [C4 container diagram](insurance-hub-container-diagram.puml) shows how the portal, eight Go business services, and their dependencies interact. The Vue portal, Agent Portal Gateway, and Auth service still provide user access. Envoy and Keycloak are planned for Phase 5. [Project overview and service READMEs](../../../README.md#implemented-go-services)

## Portal routes

Nginx serves the Vue application and forwards requests according to their path. [Nginx configuration](../../../legacy/web-vue/nginx-app.conf) · [QA gateway upstreams](../../../k8s/overlays/qa/svc/agent-portal-gateway/legacy/application.yml)

| Portal path | Destination | What happens there |
| --- | --- | --- |
| `/login` | Auth (Micronaut) | Auth authenticates the agent against its PostgreSQL database and issues a token. |
| `/api/` | Agent Portal Gateway (Micronaut) | The gateway calls Product, Policy, Policy Search, Payment, Document, or Dashboard over HTTP. |
| `/ws/chat/` | Chat (Go) | Nginx forwards the WebSocket upgrade directly to Chat, which broadcasts messages to connected agents. |

## Offer and policy lifecycle

1. An agent browses products through the gateway. Product reads the catalog from its PostgreSQL database.
2. To create an offer, Policy calls Product for the coverage definition and Pricing for the premium over gRPC. Pricing reads its own PostgreSQL tariff catalog.
3. When the agent converts the offer into a policy, Policy saves the policy and its registration event together in its PostgreSQL database. Its outbox publisher sends the event to Kafka on `policy-registered`. Termination follows the same pattern using `policy-terminated`. [Policy lifecycle and outbox](../../../services/policy-service/README.md)

## Policy event consumers

Each consumer processes policy events independently. Policy Search and Dashboard share Elasticsearch and own separate indexes. [Policy Search](../../../services/policy-search-service/README.md) · [Dashboard](../../../services/dashboard-service/README.md)

| Consumer | Kafka topics | Result |
| --- | --- | --- |
| Policy Search | `policy-registered`, `policy-terminated` | Replaces the policy document in `policy-views` using a writer identity. Portal searches query that index with a reader identity. |
| Dashboard | `policy-registered` | Updates `policy_stats` and queries that index for sales reports. |
| Payment | `policy-registered` | Creates the policy account and its expected debit in its PostgreSQL database. |
| Document | `policy-registered` | Calls JSReport over HTTP to render the policy PDF, stores the PDF in MinIO, and records its metadata in PostgreSQL. |

The Insurance Hub boundary includes each service’s logical data stores, including its PostgreSQL database and any MinIO bucket it owns. Document and Payment each have a dedicated MinIO tenant. Document uses its database metadata to retrieve PDFs from the `policies` bucket. Payment imports bank statements from the `payments-import` bucket. [Document tenant configuration](../../../k8s/overlays/qa/infra/minio/document/kustomization.yaml) · [Payment tenant configuration](../../../k8s/overlays/qa/infra/minio/payment/kustomization.yaml)
