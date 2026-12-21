# Cluster Apps How-To's

<!-- START doctoc generated TOC please keep comment here to allow auto update -->
<!-- DON'T EDIT THIS SECTION, INSTEAD RE-RUN doctoc TO UPDATE -->

- [Automated Deployment](#automated-deployment)
- [Step-by-Step Deployment](#step-by-step-deployment)
  - [Continuous Delivery (QA)](#continuous-delivery-qa)
  - [Observability (QA)](#observability-qa)
    - [Prometheus & Grafana](#prometheus--grafana)
    - [Loki](#loki)
    - [Tempo](#tempo)
    - [Zipkin (legacy)](#zipkin-legacy)
    - [Alloy](#alloy)
  - [Infra](#infra)
    - [Postgres](#postgres)
    - [MongoDB (legacy)](#mongodb-legacy)
    - [Elasticsearch](#elasticsearch)
    - [MinIO](#minio)
    - [Kafka](#kafka)
  - [Services](#services)
- [Cluster Load Monitoring](#cluster-load-monitoring)
  - [Local Dev (Kind)](#local-dev-kind)
  - [QA (K3s)](#qa-k3s)

<!-- END doctoc generated TOC please keep comment here to allow auto update -->

> Use either automated or step-by-step sequence of [Make](https://www.gnu.org/software/make/) 
targets and shell commands to deploy cluster apps including cluster monitoring (QA only) 
and "Insurance Hub" infrastructure and services.

## Automated Deployment

Create the local-dev and/or QA base clusters first. See
[`base-cluster-how-tos.md`](base-cluster-how-tos.md), including its QA clock checks.

Build every legacy artifact and Docker image from the repository root with the supported Node.js
version:

```bash
source "$HOME/.nvm/nvm.sh"
nvm install 12.22.12
nvm use 12.22.12
node --version
make legacy-all-build
```

Create protected credential files once per reconstruction. Each prompt is silent, and the files
are created under a private temporary directory:

```bash
credential_dir=$(mktemp -d)
chmod 700 "$credential_dir"

write_secret() {
  secret_name=$1
  secret_prompt=$2
  read -rsp "$secret_prompt: " secret_value
  printf '\n'
  (umask 077 && printf '%s\n' "$secret_value" > "$credential_dir/$secret_name")
  unset secret_value
}

write_secret pg-svc-user-pwd 'PostgreSQL service password'
write_secret minio-console-access-key 'MinIO console access key'
write_secret minio-console-secret-key 'MinIO console secret key'
write_secret minio-root-user-pwd 'MinIO root password'
write_secret minio-svc-access-key 'MinIO service access key'
write_secret minio-svc-secret-key 'MinIO service secret key'
write_secret zipkin-es-user-pwd 'Zipkin Elasticsearch password'
write_secret github-token 'GitHub token'

export PG_SVC_USER_PWD_FILE="$credential_dir/pg-svc-user-pwd"
export MINIO_CONSOLE_ACCESS_KEY_FILE="$credential_dir/minio-console-access-key"
export MINIO_CONSOLE_SECRET_KEY_FILE="$credential_dir/minio-console-secret-key"
export MINIO_ROOT_USER=insurance-hub-admin
export MINIO_ROOT_USER_PWD_FILE="$credential_dir/minio-root-user-pwd"
export MINIO_SVC_ACCESS_KEY_FILE="$credential_dir/minio-svc-access-key"
export MINIO_SVC_SECRET_KEY_FILE="$credential_dir/minio-svc-secret-key"
export ZIPKIN_ES_USER_PWD_FILE="$credential_dir/zipkin-es-user-pwd"
export GITHUB_TOKEN_FILE="$credential_dir/github-token"
```

Deploy local-dev from `k8s`:

```bash
cd k8s
kubectl config use-context kind-local-dev-insurance-hub
make cluster-infra-deploy
make cluster-svc-deploy
kubectl get deployments,statefulsets -A
kubectl get pods -A
kubectl top nodes
```

Deploy QA from `k8s`. `cluster-svc-deploy` loads every locally built application image into all QA
nodes before applying the workloads:

```bash
kubectl config use-context qa-insurance-hub
make prereq-k8s-flux
```

Load the GitHub token from its protected file only for the bootstrap process, then remove the local
copy after Flux has stored its authentication Secret in the QA cluster:

```bash
IFS= read -r GITHUB_TOKEN < "$GITHUB_TOKEN_FILE"
export GITHUB_TOKEN
make flux-bootstrap
unset GITHUB_TOKEN
rm -f "$GITHUB_TOKEN_FILE"
unset GITHUB_TOKEN_FILE
make flux-status
make cluster-qa-monitoring-deploy
make cluster-infra-deploy
export PRODUCT_RESOURCE_ENV=qa
export PRODUCT_RESOURCE_CONTEXT=qa-insurance-hub
export PRODUCT_RESOURCE_DATA_NS=qa-data
export PRODUCT_RESOURCE_SVC_NS=qa-svc
export PRODUCT_RESOURCE_CLUSTER=qa-postgres-product
export PRODUCT_RESOURCE_READER_SECRET=qa-postgres-product-reader-creds
export PRODUCT_RESOURCE_DB_HOST=qa-postgres-product-rw.qa-data.svc.cluster.local
export PRODUCT_RESOURCE_CONFIRM=ensure-qa-product-resources
make -C services/product-service resource-ensure
unset PRODUCT_RESOURCE_CONFIRM
make -C services/product-service resource-verify
unset PRODUCT_RESOURCE_ENV PRODUCT_RESOURCE_CONTEXT PRODUCT_RESOURCE_DATA_NS
unset PRODUCT_RESOURCE_SVC_NS PRODUCT_RESOURCE_CLUSTER PRODUCT_RESOURCE_READER_SECRET
unset PRODUCT_RESOURCE_DB_HOST
make cluster-svc-deploy
make flux-reconcile
make flux-status
kubectl get deployments,statefulsets -A
kubectl get pods -A
kubectl top nodes
```

After both environments are complete, remove the credential files and their exported paths:

```bash
rm -rf "$credential_dir"
unset credential_dir PG_SVC_USER_PWD_FILE MINIO_CONSOLE_ACCESS_KEY_FILE
unset MINIO_CONSOLE_SECRET_KEY_FILE MINIO_ROOT_USER MINIO_ROOT_USER_PWD_FILE
unset MINIO_SVC_ACCESS_KEY_FILE MINIO_SVC_SECRET_KEY_FILE
unset ZIPKIN_ES_USER_PWD_FILE GITHUB_TOKEN_FILE
```

## Step-by-Step Deployment

> ⚠️ Arguments in square brackets are optional. When omitted, the default value is used. The
> default value can be found by searching argument name in the corresponding `Makefile`.

Snapshot targets are optional recovery checkpoints. Skip them during clean reconstruction
validation because copying all three QA VMs substantially increases the validation time.

- `cd k8s`

### Continuous Delivery (QA)

**Prerequisites**: Create the QA cluster and pull its kubeconfig as described in
[`base-cluster-how-tos.md`](base-cluster-how-tos.md). Create a GitHub personal access token that is
authorized to update `igor-baiborodine/insurance-hub`. For a fine-grained token, grant the target
repository Administration read-only, Contents read-write, and Metadata read-only permissions, as
described by the
[Flux GitHub bootstrap documentation](https://fluxcd.io/flux/installation/bootstrap/github/).

- `make prereq-k8s-flux`
- `kubectl config use-context qa-insurance-hub`
- `kubectl get nodes`
- `flux check --pre`

`prereq-k8s-flux` installs the repository-pinned
[Flux CLI 2.9.6](https://github.com/fluxcd/flux2/releases/tag/v2.9.6). `flux-bootstrap` also passes
that version explicitly so its generated controller manifests do not depend on a different CLI
already present on the host.

- Create a protected token file without echoing the token or placing it in shell history. Reuse the
  existing `credential_dir` from [Automated Deployment](#automated-deployment), or create one here:
    ```bash
    credential_dir=${credential_dir:-$(mktemp -d)}
    chmod 700 "$credential_dir"
    GITHUB_TOKEN_FILE="$credential_dir/github-token"
    read -rsp 'GitHub token: ' github_token
    printf '\n'
    (umask 077 && printf '%s\n' "$github_token" > "$GITHUB_TOKEN_FILE")
    unset github_token
    export GITHUB_TOKEN_FILE
    ```
- Load the token into the environment only while bootstrap is running, then remove the local file:
    ```bash
    IFS= read -r GITHUB_TOKEN < "$GITHUB_TOKEN_FILE"
    export GITHUB_TOKEN
    make flux-bootstrap
    unset GITHUB_TOKEN
    rm -f "$GITHUB_TOKEN_FILE"
    unset GITHUB_TOKEN_FILE
    ```
- `make flux-status`
- `kubectl get deployments -n flux-system`
- `flux get sources git -n flux-system`
- `flux get kustomizations -n flux-system`
- **QA/Snapshot**: `make -C bootstrap qa-nodes-snapshot QA_SNAPSHOT_NAME=flux-bootstrap-<iso-date>`

The bootstrap target installs Flux in the cluster and configures reconciliation from the `main`
branch under `k8s/flux/qa`. It may commit and push generated bootstrap manifest changes directly to
`main`; review the remote commit and synchronize the local checkout afterward. The `qa-svc`
Kustomization may begin reconciling service resources, whose readiness is checked after the
dependencies in [Infra](#infra) are installed.

### Observability (QA)

The monitoring releases use exact chart versions from their upstream Helm repositories. The
version pins in `k8s/Makefile` are authoritative; no checked-in kube-prometheus-stack chart copy is
used. Prometheus Operator CRDs and kube-prometheus-stack come from `prometheus-community`, Loki and
Tempo come from `grafana-community`, and Alloy remains on `grafana`.

For the issue #154 upgrade, do not use `cluster-qa-monitoring-deploy`. Apply and prove the stages in
this order: Prometheus Operator CRDs and kube-prometheus-stack, clean Loki replacement, clean Tempo
replacement, then Alloy. The Loki and Tempo runbooks contain the one-time PVC and bucket cleanup
commands. Complete each component's readiness, fresh-signal, persistence, resource, and recovery
checks before continuing.

#### Prometheus & Grafana

- Target charts: Prometheus Operator CRDs `32.0.1` and kube-prometheus-stack `92.6.0`.
- `make prometheus-stack-install`
- `make prometheus-stack-status`
- `kubectl get pods -n qa-monitoring | grep prometheus`
    ```shell
    NAME                                                     READY   STATUS    RESTARTS   AGE
    alertmanager-qa-prometheus-kube-prometh-alertmanager-0   2/2     Running   0          4m29s
    prometheus-qa-prometheus-kube-prometh-prometheus-0       2/2     Running   0          4m29s
    qa-prometheus-grafana-6595b55444-tlb9t                   3/3     Running   0          5m28s
    qa-prometheus-kube-prometh-operator-779bb6fd9c-5lthm     1/1     Running   0          5m28s
    qa-prometheus-kube-state-metrics-79cf8d8f9b-dqgm7        1/1     Running   0          5m28s
    qa-prometheus-prometheus-node-exporter-97p7f             1/1     Running   0          5m28s
    qa-prometheus-prometheus-node-exporter-hn696             1/1     Running   0          5m28s
    qa-prometheus-prometheus-node-exporter-zcd5z             1/1     Running   0          5m28s    
    ```
- **QA/Snapshot**: `make -C bootstrap qa-nodes-snapshot QA_SNAPSHOT_NAME=observability-install-<iso-date>`

#### Loki

**Prerequisites**: MinIO Loki tenant and its credentials, see [MinIO](#minio).

- Target chart/application: Grafana Community Loki `18.15.1` / Loki `3.7.8`.
- `make loki-install`
- `make loki-status`
- `make loki-ui` and go to `http://localhost:3100/ready`
- **QA/Snapshot**: `make -C bootstrap qa-nodes-snapshot QA_SNAPSHOT_NAME=loki-install-<iso-date>`
  
For verification, see [Loki runbook](tests/infra/verify-loki-logs/verify-loki-logs.md).

#### Tempo

**Prerequisites**: MinIO Tempo tenant and its credentials, see [MinIO](#minio).

- Target chart/application: Grafana Community Tempo `3.2.0` / Tempo `3.1.0`.
- `make tempo-install`
- `make tempo-status`
- `make tempo-ui` and go to `http://localhost:3200/ready`
- **QA/Snapshot**: `make -C bootstrap qa-nodes-snapshot QA_SNAPSHOT_NAME=tempo-install-<iso-date>`

For verification, see [Tempo runbook](tests/infra/verify-tempo-traces/verify-tempo-traces.md).

#### Zipkin (legacy)

**Prerequisites**: [Elasticsearch](#elasticsearch) 
 
- `make zipkin-es-user-secret-create ZIPKIN_ES_USER_PWD_FILE=</absolute/mode-0600-file>`
- `make zipkin-es-user-create`
- `make zipkin-install`
- `make zipkin-status`
- `make zipkin-ui` and go to `http://localhost:9411`
- **QA/Snapshot**: `make -C bootstrap qa-nodes-snapshot QA_SNAPSHOT_NAME=zipkin-install-<iso-date>`

#### Alloy

**Prerequisites**: Loki, Tempo, and Zipkin must already be reachable in `qa-monitoring`.

- Target chart/application: Grafana Alloy `1.13.1` / Alloy `v1.20.1`.
- `make alloy-install`
- `make alloy-status`
- `make alloy-ui` and go to `http://localhost:12345/-/ready`
- **QA/Snapshot**: `make -C bootstrap qa-nodes-snapshot QA_SNAPSHOT_NAME=alloy-install-<iso-date>`

For verification, see [Alloy runbook](tests/infra/verify-alloy-traces/verify-alloy-traces.md).

### Infra

Credential targets accept protected files through the documented `*_FILE` variables. Each path
must be absolute and point to a regular file owned by the invoking user with mode `0600`; the file
must contain exactly one non-empty line. Create and remove these files outside the Make targets.
For compatibility, the corresponding raw variable may instead be exported in the invoking
environment. Raw secret-bearing Make command-line assignments are rejected, and a raw variable
cannot be combined with its `*_FILE` variable.

#### Postgres

- `make postgres-operator-deploy`

  1. **auth** service: 
  - `make postgres-svc-secret-create SVC_NAME=auth PG_SVC_USER_PWD_FILE=</absolute/mode-0600-file>`
  - `make postgres-svc-deploy SVC_NAME=auth`, wait at least one minute for the cluster to be ready.
  
  2. **document** service: 
  - `make postgres-svc-secret-create SVC_NAME=document PG_SVC_USER_PWD_FILE=</absolute/mode-0600-file>`
  - `make postgres-svc-deploy SVC_NAME=document`, wait at least one minute for the cluster to be ready.
  
  3. **payment** service: 
  - `make postgres-svc-secret-create SVC_NAME=payment PG_SVC_USER_PWD_FILE=</absolute/mode-0600-file>`
  - `make postgres-svc-deploy SVC_NAME=payment`, wait at least one minute for the cluster to be ready.
  
  4. **policy** service: 
  - `make postgres-svc-secret-create SVC_NAME=policy PG_SVC_USER_PWD_FILE=</absolute/mode-0600-file>`
  - `make postgres-svc-deploy SVC_NAME=policy`

  5. **pricing** service:
  - `make postgres-svc-secret-create SVC_NAME=pricing PG_SVC_USER_PWD_FILE=</absolute/mode-0600-file>`
  - `make postgres-svc-deploy SVC_NAME=pricing`, wait at least one minute for the cluster to be ready.
  - `make postgres-svc-status SVC_NAME=pricing`
  - Enroll and verify the separate reader, migrator and seeder roles with the exact target variables
    in the [Pricing resource administration guide](../services/pricing-service/deployment-runbook.md#postgresql-resource-administration).

  6. **product** service: 
  - `make postgres-svc-secret-create SVC_NAME=product PG_SVC_USER_PWD_FILE=</absolute/mode-0600-file>`
  - `make postgres-svc-deploy SVC_NAME=product`, wait at least one minute for the cluster to be ready.

`cluster-infra-deploy` waits for every CloudNativePG cluster and the Strimzi Kafka cluster to report
Ready before it returns. On QA, provision the restricted reader used by the Flux-managed Go Product
deployment after that aggregate succeeds and before running `cluster-svc-deploy`:

```bash
export PRODUCT_RESOURCE_ENV=qa
export PRODUCT_RESOURCE_CONTEXT=qa-insurance-hub
export PRODUCT_RESOURCE_DATA_NS=qa-data
export PRODUCT_RESOURCE_SVC_NS=qa-svc
export PRODUCT_RESOURCE_CLUSTER=qa-postgres-product
export PRODUCT_RESOURCE_READER_SECRET=qa-postgres-product-reader-creds
export PRODUCT_RESOURCE_DB_HOST=qa-postgres-product-rw.qa-data.svc.cluster.local
export PRODUCT_RESOURCE_CONFIRM=ensure-qa-product-resources
make -C services/product-service resource-ensure
unset PRODUCT_RESOURCE_CONFIRM
make -C services/product-service resource-verify
unset PRODUCT_RESOURCE_ENV PRODUCT_RESOURCE_CONTEXT PRODUCT_RESOURCE_DATA_NS
unset PRODUCT_RESOURCE_SVC_NS PRODUCT_RESOURCE_CLUSTER PRODUCT_RESOURCE_READER_SECRET
unset PRODUCT_RESOURCE_DB_HOST
```

The provision target creates a random credential and the two-key workload Secret without printing
either value. Ordinary reapplication preserves the credential. After all services are Available,
run `make flux-reconcile` so Flux records the healthy QA revision.
 
- **QA**: `make grafana-ui`
- **QA/Grafana**: In _Dashboards > New > Import_, add the "CloudNativePG" dashboard using the following
  URL: https://grafana.com/grafana/dashboards/20417-cloudnativepg/.
- **QA/Snapshot**: `make -C bootstrap qa-nodes-snapshot QA_SNAPSHOT_NAME=postgres-deploy-<iso-date>`

#### MongoDB (legacy)

MongoDB has been replaced by the PostgreSQL service databases. Skip the MongoDB operator,
credentials, and workload during local-dev and QA reconstruction. The individual MongoDB Make
targets remain only for troubleshooting historical deployments; `cluster-infra-deploy` does not
invoke them or require MongoDB credentials.

#### Elasticsearch

- `make es-deploy`
- `make es-status`
- **QA**: `make es-exporter-deploy`
- **QA**: `make grafana-ui`
- **QA/Grafana**: In _Dashboards > New > Import_, add the "ElasticSearch" dashboard using the following
  URL: https://grafana.com/grafana/dashboards/2322-elasticsearch/.
- **QA/Snapshot**: `make -C bootstrap qa-nodes-snapshot QA_SNAPSHOT_NAME=elasticsearch-deploy-<iso-date>`

#### MinIO

Tenant pods use a digest-pinned Chainguard MinIO image. Its development variant contains MinIO,
`mc`, a shell, and the core utilities required by the protected administrative targets. Update the
digest only after verifying the reported MinIO version and these runtime tools.

- `make minio-operator-deploy`
  
  1. **document** service:
  - `make minio-storage-user-secret-create SVC_NAME=document MINIO_CONSOLE_ACCESS_KEY_FILE=</absolute/mode-0600-file> MINIO_CONSOLE_SECRET_KEY_FILE=</absolute/mode-0600-file>`
  - `make minio-storage-config-secret-create SVC_NAME=document MINIO_ROOT_USER=<user-name> MINIO_ROOT_USER_PWD_FILE=</absolute/mode-0600-file>`
  - `make minio-tenant-deploy SVC_NAME=document`
  - `make minio-tenant-status SVC_NAME=document`
  - `make minio-svc-bucket-create SVC_NAME=document BUCKET_NAME=policies`
  - `make minio-svc-user-secret-create SVC_NAME=document MINIO_SVC_ACCESS_KEY_FILE=</absolute/mode-0600-file> MINIO_SVC_SECRET_KEY_FILE=</absolute/mode-0600-file>`
  - `make minio-svc-user-with-policy-create SVC_NAME=document POLICY_FILE=apps/svc/document/minio/s3-policy-policies.json`

  2. **payment** service:
  - `make minio-storage-user-secret-create SVC_NAME=payment MINIO_CONSOLE_ACCESS_KEY_FILE=</absolute/mode-0600-file> MINIO_CONSOLE_SECRET_KEY_FILE=</absolute/mode-0600-file>`
  - `make minio-storage-config-secret-create SVC_NAME=payment MINIO_ROOT_USER=<user-name> MINIO_ROOT_USER_PWD_FILE=</absolute/mode-0600-file>`
  - `make minio-tenant-deploy SVC_NAME=payment`
  - `make minio-tenant-status SVC_NAME=payment`
  - `make minio-svc-bucket-create SVC_NAME=payment BUCKET_NAME=payments-import`
  - `make minio-svc-user-secret-create SVC_NAME=payment MINIO_SVC_ACCESS_KEY_FILE=</absolute/mode-0600-file> MINIO_SVC_SECRET_KEY_FILE=</absolute/mode-0600-file>`
  - `make minio-svc-user-with-policy-create SVC_NAME=payment POLICY_FILE=apps/svc/payment/minio/s3-policy-payments-import.json`

  3. **QA/loki** service:
  - `make minio-storage-user-secret-create SVC_NAME=loki MINIO_CONSOLE_ACCESS_KEY_FILE=</absolute/mode-0600-file> MINIO_CONSOLE_SECRET_KEY_FILE=</absolute/mode-0600-file>`
  - `make minio-storage-config-secret-create SVC_NAME=loki MINIO_ROOT_USER=<user-name> MINIO_ROOT_USER_PWD_FILE=</absolute/mode-0600-file>`
  - `make minio-tenant-deploy SVC_NAME=loki`
  - `make minio-tenant-status SVC_NAME=loki`
  - `make minio-svc-bucket-create SVC_NAME=loki BUCKET_NAME=loki-logs`
  - `make minio-svc-user-secret-create SVC_NAME=loki COPY_SECRET_NS=qa-monitoring MINIO_SVC_ACCESS_KEY_FILE=</absolute/mode-0600-file> MINIO_SVC_SECRET_KEY_FILE=</absolute/mode-0600-file>`
  - `make minio-svc-user-with-policy-create SVC_NAME=loki POLICY_FILE=apps/infra/loki/minio/s3-policy-loki-logs.json`
  - `kubectl get secret qa-minio-loki-svc-user-creds -n qa-minio-loki`
  - `kubectl get secret qa-minio-loki-svc-user-creds -n qa-monitoring`

  4. **QA/tempo** service:
  - `make minio-storage-user-secret-create SVC_NAME=tempo MINIO_CONSOLE_ACCESS_KEY_FILE=</absolute/mode-0600-file> MINIO_CONSOLE_SECRET_KEY_FILE=</absolute/mode-0600-file>`
  - `make minio-storage-config-secret-create SVC_NAME=tempo MINIO_ROOT_USER=<user-name> MINIO_ROOT_USER_PWD_FILE=</absolute/mode-0600-file>`
  - `make minio-tenant-deploy SVC_NAME=tempo`
  - `make minio-tenant-status SVC_NAME=tempo`
  - `make minio-svc-bucket-create SVC_NAME=tempo BUCKET_NAME=tempo-traces`
  - `make minio-svc-user-secret-create SVC_NAME=tempo COPY_SECRET_NS=qa-monitoring MINIO_SVC_ACCESS_KEY_FILE=</absolute/mode-0600-file> MINIO_SVC_SECRET_KEY_FILE=</absolute/mode-0600-file>`
  - `make minio-svc-user-with-policy-create SVC_NAME=tempo POLICY_FILE=apps/infra/tempo/minio/s3-policy-tempo-traces.json`
  - `kubectl get secret qa-minio-tempo-svc-user-creds -n qa-minio-tempo`
  - `kubectl get secret qa-minio-tempo-svc-user-creds -n qa-monitoring`

- **QA/Grafana**: In _Dashboards > New > Import_, add dashboards using the following URLs: 
    - https://grafana.com/grafana/dashboards/13502-minio-dashboard/
    - https://grafana.com/grafana/dashboards/19237-minio-bucket-dashboard/
- **QA/Snapshot**: `make -C bootstrap qa-nodes-snapshot QA_SNAPSHOT_NAME=minio-deploy-<iso-date>`

#### Kafka
- `make kafka-strimzi-operator-install`
- `make kafka-deploy`
- `make kafka-status`
- `make kafka-topics-deploy` - after the Kafka cluster is Ready, applies the `policy-registered` and
  `policy-terminated` KafkaTopics and waits until they are Ready; `make cluster-infra-deploy` runs it
  automatically. It is safe to rerun, and `kafka-delete` and `kafka-purge` leave the topics in place.
- **QA/Grafana**: `make grafana-ui`
- **QA/Grafana**: In _Dashboards > New > Import_, add the "Strimzi Kafka" dashboard using the
  following [JSON](https://github.com/strimzi/strimzi-kafka-operator/blob/0.48.0/examples/metrics/grafana-dashboards/strimzi-kafka.json) file
- **QA/Snapshot**: `make -C bootstrap qa-nodes-snapshot QA_SNAPSHOT_NAME=elasticsearch-deploy-<iso-date>`

### Services

- `cd ..` - from the project root
- `make java-all-build`
- `make frontend-build`
- `make docker-frontend-build`
- `cd k8s`
- `make svc-image-local-dev-load SVC_NAME=web-vue`
- `make svc-image-qa-load SVC_NAME=web-vue`

**Until Docker images publishing to a registry is implemented, for all services, except `jsreport`**:
- `cd ..` - from the project root
- `make docker-java-svc-build SVC_NAME=<svc-name>`
- `cd k8s`
- `make svc-image-local-dev-load SVC_NAME=<svc-name>` 
- `make svc-image-qa-load SVC_NAME=<svc-name>`

**1. jsreport**

- `make jsreport-deploy`

**2. web-vue**

- `make svc-deploy SVC_NAME=web-vue`

**3. agent-portal-getaway**

- `make svc-deploy SVC_NAME=agent-portal-gateway`

**4. auth**

- `make svc-deploy SVC_NAME=auth`

**5. document**

- `make minio-console-ui SVC_NAME=document`
  - Go to `http://localhost:9090`
  - Log in with the credentials provided in the `minio-svc-user-secret-create` target.
- `make svc-deploy SVC_NAME=document` 
- **QA/Snapshot**: `make -C bootstrap qa-nodes-snapshot QA_SNAPSHOT_NAME=document-deploy-<iso-date>``

**6. payment**

- `make minio-console-ui SVC_NAME=payment`
    - Go to `http://localhost:9090`
    - Log in with the credentials provided in the `minio-svc-user-secret-create` target.
- `make svc-deploy SVC_NAME=payment`
- **QA/Snapshot**: `make -C bootstrap qa-nodes-snapshot QA_SNAPSHOT_NAME=payment-deploy-<iso-date>``

**7. product**

- `make svc-deploy SVC_NAME=product`

**8. policy-search**

- Built-in Elasticsearch's user `elastic` is used for the service. Therefore, no additional user
  secrets are required.
- `make svc-deploy SVC_NAME=policy-search`

**9. dashboard**
- Built-in Elasticsearch's user `elastic` is used for the service. Therefore, no additional user
  secrets are required.
- `make svc-deploy SVC_NAME=dashboard`

**10. policy**

- `make svc-deploy SVC_NAME=policy`

**11. pricing**

- Pricing uses the cataloged Go deployment interface. Set the target and source-matched image
  variables documented in the [Pricing deployment runbook](../services/pricing-service/deployment-runbook.md),
  then run `make go-svc-deploy-preflight SVC_NAME=pricing`, `make go-svc-image-load SVC_NAME=pricing`,
  `make go-svc-deploy SVC_NAME=pricing`, `make go-svc-deploy-status SVC_NAME=pricing` and
  `make go-svc-deploy-verify SVC_NAME=pricing` in that order.

**12. chat**

- `make svc-deploy SVC_NAME=chat`

## Cluster Load Monitoring

### Local Dev (Kind)

- `kubectl get apiservice v1beta1.metrics.k8s.io` to verify that the Metrics API service is available.
- `kubectl get nodes`
- `kubectl top pods -A` to verify workload metrics.

### QA (K3s)

1. **Prometheus**

- `cd k8s`
- `make prometheus-ui` and go to `http://localhost:9090`
- In Prometheus UI, go to `Status -> Target Health` and verify that all targets are `UP`

2. **Grafana**

- `make grafana-ui` and go to `http://localhost:3000`
- In Grafana UI, go to `Home -> Manage -> Dashboard` and verify that the default dashboards are
  available:
    - Kubernetes / Compute Resources / Cluster
    - Kubernetes / Compute Resources / Node
    - Kubernetes / Compute Resources / Pod
    - etc.

3. **htop & df**

- `kubectl get nodes`
- `lxc exec <node-name> -- /bin/bash`
    ```shell
    lxc exec qa-master -- /bin/bash
    root@qa-master:~# htop
    root@qa-master:~# df -h
    ```
- Verify node capacity and limits:
    ```shell
    kubectl get nodes -o jsonpath='{range .items[*]}{.metadata.name}: {.status.allocatable.cpu}{"\n"}{end}'
    qa-master: 6
    qa-worker1: 3
    qa-worker2: 3
    ```
- Check current pod CPU usage:
    ```shell
    kubectl top nodes
    kubectl top pod --all-namespaces  
    ```
