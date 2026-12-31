.DEFAULT_GOAL := help

GO ?= go
DOCKER ?= docker
KUBECTL ?= kubectl
DEPLOY_ENV ?=
INSURANCE_HUB_ROOT ?= ../..
INSURANCE_HUB_ROOT := $(abspath $(INSURANCE_HUB_ROOT))
export INSURANCE_HUB_ROOT
TOOLING_REPOSITORY_ROOT ?= $(abspath $(CURDIR)/../..)
PYTHON_TOOLING_FILES := $(wildcard scripts/check_gateway_contract.py \
	scripts/test_check_gateway_contract.py scripts/document_deployment_checks.py scripts/deployment.py \
	scripts/disposable_deployment.py scripts/test_deployment.py \
	scripts/test_disposable_deployment.py scripts/test_tooling.py scripts/resource_administration.py \
	scripts/test_resource_administration.py scripts/test_administration_integration.py \
	scripts/test_pdf_extraction.py)
PYTHON_FAST_TEST_FILES := $(wildcard scripts/test_check_gateway_contract.py \
	scripts/test_deployment.py scripts/test_disposable_deployment.py scripts/test_resource_administration.py \
	scripts/test_pdf_extraction.py)

include $(INSURANCE_HUB_ROOT)/scripts/python/toolchain.mk

TOOLS_DIR := $(CURDIR)/.tools
TOOLS_BIN := $(TOOLS_DIR)/bin
BUF := $(TOOLS_BIN)/buf
PROTOC_GEN_GO := $(TOOLS_BIN)/protoc-gen-go
PROTOC_GEN_GO_GRPC := $(TOOLS_BIN)/protoc-gen-go-grpc
PROTOC_GEN_GRPC_GATEWAY := $(TOOLS_BIN)/protoc-gen-grpc-gateway
PROTOC_GEN_OPENAPIV2 := $(TOOLS_BIN)/protoc-gen-openapiv2
GOLANGCI_LINT := $(TOOLS_BIN)/golangci-lint
GOVULNCHECK := $(TOOLS_BIN)/govulncheck
GOLANGCI_CONFIG := .golangci.yml

PROTO_SCHEMA := api/document/v1/document_service.proto
CONTRACT_BASELINE_DIR := testdata/contract-baseline
GENERATED_PROTO_FILES := \
	gen/document/v1/document_service.pb.go \
	gen/document/v1/document_service.pb.gw.go \
	gen/document/v1/document_service_grpc.pb.go \
	gen/openapiv2/document/v1/document_service.swagger.json

GO_VERSION := 1.27.5
BUF_VERSION := v1.73.0
PROTOC_GEN_GO_VERSION := v1.36.12
PROTOC_GEN_GO_GRPC_VERSION := v1.6.2
GRPC_GATEWAY_VERSION := v2.30.0
GOLANGCI_LINT_VERSION := v2.14.0
GOVULNCHECK_VERSION := v1.8.0

PROTOBUF_GO_VERSION := v1.36.12
GRPC_GO_VERSION := v1.83.2
PROTOVALIDATE_GO_VERSION := v1.4.0
PROTOVALIDATE_SCHEMA_GO_VERSION := v1.36.12-20260825204119-511051f7f437.1
OTEL_VERSION := v1.47.0
OTEL_GRPC_VERSION := v0.71.0
OTEL_HTTP_VERSION := v0.70.0
X_NET_VERSION := v0.64.0
X_TEXT_VERSION := v0.44.0
SERVICEKIT_VERSION := v1.3.0
GENPROTO_GOOGLEAPIS_API_VERSION := v0.0.0-20260928230214-8a89bd6388cc
PGX_VERSION := v5.11.0
GOOSE_VERSION := v3.27.0
MINIO_GO_VERSION := v7.4.1
FRANZ_GO_VERSION := v1.22.2
KMSG_VERSION := v1.15.0
BUILD_EXECUTABLES := server migrate
MIGRATOR_OUTPUT ?= $(CURDIR)/.tools/document-migrate
SERVER_OUTPUT ?= $(CURDIR)/.tools/document-server
RESOURCE_TEST_ARGS ?=
POSTGRES_IMAGE ?= postgres:17.10-alpine@sha256:742f40ea20b9ff2ff31db5458d127452988a2164df9e17441e191f3b72252193
MINIO_IMAGE ?= cgr.dev/chainguard/minio@sha256:7ad2a5efd83f0ca1b8e00af9f7ec7fc3ff977c38ed29b942b0c47460ad2f8f3e
MINIO_CLIENT_IMAGE ?= cgr.dev/chainguard/minio-client@sha256:2e433473835685d7daf6a266dbbf44fc9d5479b24cb351b7d170492f4fe971d4
JSREPORT_IMAGE ?= jsreport/jsreport:4.10.1@sha256:f32e243d5e1600eeaaf7ee7ea0cf2b529bbe0b9ab89cc2823dff982880fd74f6
KAFKA_IMAGE ?= apache/kafka:4.1.0@sha256:bff074a5d0051dbc0bbbcd25b045bb1fe84833ec0d3c7c965d1797dd289ec88f
PDF_TEXT_IMAGE ?= ghcr.io/randomcontainers/poppler:26.11.0-alpine3.24@sha256:e1c8434466222f6ace15f91b892bc41a0d4ac102e9147eb38e44ff76f1a6ea5a
GENERATION_TEST_OUTPUT ?= $(CURDIR)/.tools/document-generation-integration.test
EVENT_TEST_OUTPUT ?= $(CURDIR)/.tools/document-event-integration.test
TEST_PACKAGES ?= ./...
COVERAGE_PACKAGES = $(filter-out %/internal/testing/cmd/observabilityprobe,$(shell GOWORK=off $(GO) list ./...))
COVERAGE_EXCLUDE_PATHS := gen internal/testing
INTEGRATION_COVERAGE_FILE ?=
HEAD_REVISION := $(shell git -C $(INSURANCE_HUB_ROOT) rev-parse --verify HEAD 2>/dev/null)
HEAD_SHORT := $(shell git -C $(INSURANCE_HUB_ROOT) rev-parse --short=12 HEAD 2>/dev/null)
HEAD_CREATED := $(shell git -C $(INSURANCE_HUB_ROOT) show -s --format=%cI HEAD 2>/dev/null)
HEAD_VERSION := git-$(HEAD_SHORT)
IMAGE_NAME ?= insurance-hub-document-api
SOURCE_REVISION ?= $(HEAD_REVISION)
SOURCE_CREATED ?= $(HEAD_CREATED)
SOURCE_REPOSITORY ?= https://github.com/igor-baiborodine/insurance-hub
SOURCE_VERSION ?= $(HEAD_VERSION)
IMAGE_TAG ?= 1.0.0-local.$(HEAD_SHORT)
IMAGE_REF ?= $(IMAGE_NAME):$(IMAGE_TAG)
TARGET_PLATFORM ?= linux/amd64
GO_SERVICE_TOOLING_CONFIG := $(CURDIR)/go-service-tooling.json

EXTRA_TOOL_PACKAGES := \
	github.com/grpc-ecosystem/grpc-gateway/v2/protoc-gen-grpc-gateway@$(GRPC_GATEWAY_VERSION) \
	github.com/grpc-ecosystem/grpc-gateway/v2/protoc-gen-openapiv2@$(GRPC_GATEWAY_VERSION)
VERIFY_EXTRA_TOOL_SPECS := \
	protoc-gen-grpc-gateway|$(PROTOC_GEN_GRPC_GATEWAY)|Version $(GRPC_GATEWAY_VERSION), commit unknown, built at unknown|--version;\
	protoc-gen-openapiv2|$(PROTOC_GEN_OPENAPIV2)|Version $(GRPC_GATEWAY_VERSION), commit unknown, built at unknown|--version
PROTO_GENERATION_TOOLS := \
	buf protoc-gen-go protoc-gen-go-grpc protoc-gen-grpc-gateway protoc-gen-openapiv2
GENERATED_PROTO_PATTERN := gen/*

COMMON_GO_TOOLING_DIR ?= $(INSURANCE_HUB_ROOT)/scripts/go/module
COMMON_GO_TOOLING_DIR := $(abspath $(COMMON_GO_TOOLING_DIR))
include $(COMMON_GO_TOOLING_DIR)/common.mk

SERVICE_DEPLOYMENT_CHECKS := scripts/document_deployment_checks.py
SERVICE_RESOURCE_ADMINISTRATION := scripts/resource_administration.py
include $(INSURANCE_HUB_ROOT)/scripts/go/service/service.mk

.PHONY: bootstrap-go-tools bootstrap-tools verify-tools format format-check update-deps check-deps \
	update-proto-deps format-proto format-proto-check lint-proto check-proto-breaking gen-proto \
	check-proto-drift check-gateway-contract lint test test-race coverage coverage-validate \
	coverage-check test-coverage-tooling test-integration build vulncheck check-go-pr check \
	test-tooling _image-check-existing deploy-test-tooling deploy-smoke

export IMAGE_NAME IMAGE_TAG IMAGE_REF SOURCE_CREATED SOURCE_REPOSITORY SOURCE_REVISION SOURCE_VERSION TARGET_PLATFORM

_image-check-existing: dockerfile-check python-runtime-check build-migrator
	@PYTHONPATH="$(INSURANCE_HUB_ROOT)" PYTHONDONTWRITEBYTECODE=1 DOCKER="$(DOCKER)" \
		"$(PYTHON)" -m scripts.go.service.image --config "$(GO_SERVICE_TOOLING_CONFIG)" inspect
	@PYTHONPATH="$(INSURANCE_HUB_ROOT):$(CURDIR)/scripts" PYTHONDONTWRITEBYTECODE=1 \
		POSTGRES_IMAGE="$(POSTGRES_IMAGE)" MINIO_IMAGE="$(MINIO_IMAGE)" \
		MINIO_CLIENT_IMAGE="$(MINIO_CLIENT_IMAGE)" \
		MIGRATOR_OUTPUT="$(MIGRATOR_OUTPUT)" SERVER_IMAGE="$(IMAGE_REF)" DOCKER="$(DOCKER)" \
		SOURCE_VERSION="$(SOURCE_VERSION)" "$(PYTHON)" -m pytest -q -m integration \
		scripts/test_administration_integration.py -k lookup_traverses_real_rpc_postgres_and_minio

deploy-test-tooling: python-toolchain-check ## Exercise fail-closed Document deployment guards
	@PYTHONPATH="$(INSURANCE_HUB_ROOT):$(CURDIR)/scripts" PYTHONDONTWRITEBYTECODE=1 \
		KUBECTL="$(KUBECTL)" "$(PYTHON)" -m pytest -q -m 'not integration' \
		scripts/test_deployment.py scripts/test_disposable_deployment.py

deploy-smoke: python-toolchain-check image-check ## Smoke Document in an owned disposable namespace
	@PYTHONPATH="$(INSURANCE_HUB_ROOT):$(CURDIR)/scripts" PYTHONDONTWRITEBYTECODE=1 \
		IMAGE_REF="$(IMAGE_REF)" QUALIFICATION_SOURCE_REVISION="$(SOURCE_REVISION)" \
		KUBECTL="$(KUBECTL)" "$(PYTHON)" -m pytest -q -m integration \
		scripts/test_disposable_deployment.py

update-deps: ## Update the pinned Go dependencies and tidy go.mod
	GOWORK=off $(GO) get \
		github.com/jackc/pgx/v5@$(PGX_VERSION) \
		github.com/pressly/goose/v3@$(GOOSE_VERSION) \
		github.com/minio/minio-go/v7@$(MINIO_GO_VERSION) \
		github.com/twmb/franz-go@$(FRANZ_GO_VERSION) \
		github.com/twmb/franz-go/pkg/kmsg@$(KMSG_VERSION) \
		buf.build/go/protovalidate@$(PROTOVALIDATE_GO_VERSION) \
		buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go@$(PROTOVALIDATE_SCHEMA_GO_VERSION) \
		github.com/grpc-ecosystem/grpc-gateway/v2@$(GRPC_GATEWAY_VERSION) \
		go.opentelemetry.io/otel@$(OTEL_VERSION) \
		go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc@$(OTEL_GRPC_VERSION) \
		go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp@$(OTEL_HTTP_VERSION) \
		go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc@$(OTEL_VERSION) \
		go.opentelemetry.io/otel/sdk@$(OTEL_VERSION) \
		go.opentelemetry.io/otel/sdk/metric@$(OTEL_VERSION) \
		go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc@$(OTEL_VERSION) \
		google.golang.org/grpc@$(GRPC_GO_VERSION) \
		google.golang.org/protobuf@$(PROTOBUF_GO_VERSION) \
		google.golang.org/genproto/googleapis/api@$(GENPROTO_GOOGLEAPIS_API_VERSION) \
		golang.org/x/net@$(X_NET_VERSION) \
		golang.org/x/text@$(X_TEXT_VERSION)
	GOWORK=off $(GO) get github.com/igor-baiborodine/insurance-hub/libs/servicekit@$(SERVICEKIT_VERSION)
	GOWORK=off $(GO) mod tidy

check-go-pr: INTEGRATION_COVERAGE_FILE = integration-coverage.txt
check-go-pr: ## Run the pull request validation gate
check-go-pr: verify-tools dockerfile-check format-check format-proto-check lint lint-proto coverage-check test-integration build \
	check-deps check-proto-drift check-proto-breaking check-gateway-contract vulncheck python-check check-servicekit

check-gateway-contract: python-runtime-check ## Check the generated Swagger against the HTTP contract fixture
	@PYTHONDONTWRITEBYTECODE=1 "$(PYTHON)" scripts/check_gateway_contract.py \
		--contract testdata/http-contract.json \
		--swagger gen/openapiv2/document/v1/document_service.swagger.json

check: check-go-pr ## Run the module validation without source mutation

test-integration: python-toolchain-check build-migrator build-integration-server build-generation-integration-test build-event-integration-test ## Exercise real lookup, generation and event handling with disposable dependencies
	@if [ -n "$(strip $(INTEGRATION_COVERAGE_FILE))" ]; then \
		mkdir -p "$(dir $(INTEGRATION_COVERAGE_FILE))"; \
	fi
	GOWORK=off $(GO) test -mod=readonly -count=1 -race ./internal/service \
		$(if $(strip $(INTEGRATION_COVERAGE_FILE)),-covermode=atomic -coverprofile="$(INTEGRATION_COVERAGE_FILE)")
	@PYTHONPATH="$(INSURANCE_HUB_ROOT):$(CURDIR)/scripts" PYTHONDONTWRITEBYTECODE=1 \
		POSTGRES_IMAGE="$(POSTGRES_IMAGE)" MINIO_IMAGE="$(MINIO_IMAGE)" \
		MINIO_CLIENT_IMAGE="$(MINIO_CLIENT_IMAGE)" \
		JSREPORT_IMAGE="$(JSREPORT_IMAGE)" KAFKA_IMAGE="$(KAFKA_IMAGE)" \
		PDF_TEXT_IMAGE="$(PDF_TEXT_IMAGE)" \
		GENERATION_TEST_OUTPUT="$(GENERATION_TEST_OUTPUT)" EVENT_TEST_OUTPUT="$(EVENT_TEST_OUTPUT)" \
		MIGRATOR_OUTPUT="$(MIGRATOR_OUTPUT)" SERVER_OUTPUT="$(SERVER_OUTPUT)" DOCKER="$(DOCKER)" \
		"$(PYTHON)" -m pytest -q -m integration scripts/test_administration_integration.py \
		-k 'lookup_traverses_real_rpc_postgres_and_minio or generation_traverses_real_dependencies or event_worker_traverses_owned_kafka or event_to_http_lookup_traverses_real_dependencies'


test-tooling: verify-tools python-toolchain-check ## Exercise the module tooling against controlled defects
	@MODULE_ROOT="$(CURDIR)" INSURANCE_HUB_ROOT="$(INSURANCE_HUB_ROOT)" \
		COMMON_GO_TOOLING_DIR="$(COMMON_GO_TOOLING_DIR)" \
		MAKE_COMMAND="$(MAKE)" TOOLS_BIN="$(TOOLS_BIN)" \
		GO="$(GO)" UV="$(UV)" \
		COMMON_GO_TOOLING_PYTHON="$(COMMON_GO_TOOLING_PYTHON)" \
		PYTHONPATH="$(INSURANCE_HUB_ROOT)" PYTHONDONTWRITEBYTECODE=1 "$(PYTHON)" \
		-m scripts.go.service.tooling_runner --config "$(GO_SERVICE_TOOLING_CONFIG)" \
		--repository-root "$(TOOLING_REPOSITORY_ROOT)" --tooling-root "$(INSURANCE_HUB_ROOT)" suite
	@$(MAKE) --no-print-directory test-coverage-tooling



.PHONY: build-migrator build-integration-server build-generation-integration-test \
	build-event-integration-test resource-test-fast resource-test-integration check-migration-schema

build-migrator: ## Build the migrator for disposable administration tests and the image check
	@test -n "$(strip $(MIGRATOR_OUTPUT))" || { echo 'MIGRATOR_OUTPUT is required' >&2; exit 1; }
	GOWORK=off $(GO) build -mod=readonly -o "$(MIGRATOR_OUTPUT)" ./cmd/migrate

build-integration-server: ## Build the API only for owned disposable dependency smoke
	@test -n "$(strip $(SERVER_OUTPUT))" || { echo 'SERVER_OUTPUT is required' >&2; exit 1; }
	GOWORK=off $(GO) build -mod=readonly -o "$(SERVER_OUTPUT)" ./cmd/server

build-generation-integration-test: ## Build the owned generation smoke outside the API image
	@test -n "$(strip $(GENERATION_TEST_OUTPUT))" || { echo 'GENERATION_TEST_OUTPUT is required' >&2; exit 1; }
	GOWORK=off $(GO) test -mod=readonly -tags=integration -c \
		-o "$(GENERATION_TEST_OUTPUT)" ./internal/application

build-event-integration-test: ## Build the owned Kafka worker smoke outside the API image
	@test -n "$(strip $(EVENT_TEST_OUTPUT))" || { echo 'EVENT_TEST_OUTPUT is required' >&2; exit 1; }
	GOWORK=off $(GO) test -mod=readonly -tags=integration -c \
		-o "$(EVENT_TEST_OUTPUT)" ./internal/testing

resource-test-fast: python-toolchain-check ## Exercise Document administration guards without contact
	@PYTHONPATH="$(INSURANCE_HUB_ROOT):$(CURDIR)/scripts" PYTHONDONTWRITEBYTECODE=1 \
		"$(PYTHON)" -m pytest -q -m 'not integration and not acceptance' scripts/test_resource_administration.py

resource-test-integration: python-toolchain-check build-migrator build-integration-server build-generation-integration-test build-event-integration-test ## Disposable dependency administration, lookup, generation and event smoke
	@PYTHONPATH="$(INSURANCE_HUB_ROOT):$(CURDIR)/scripts" PYTHONDONTWRITEBYTECODE=1 \
		POSTGRES_IMAGE="$(POSTGRES_IMAGE)" MINIO_IMAGE="$(MINIO_IMAGE)" \
		JSREPORT_IMAGE="$(JSREPORT_IMAGE)" KAFKA_IMAGE="$(KAFKA_IMAGE)" \
		PDF_TEXT_IMAGE="$(PDF_TEXT_IMAGE)" \
		GENERATION_TEST_OUTPUT="$(GENERATION_TEST_OUTPUT)" EVENT_TEST_OUTPUT="$(EVENT_TEST_OUTPUT)" \
		MIGRATOR_OUTPUT="$(MIGRATOR_OUTPUT)" SERVER_OUTPUT="$(SERVER_OUTPUT)" DOCKER="$(DOCKER)" \
		"$(PYTHON)" -m pytest -q -m integration scripts/test_administration_integration.py $(RESOURCE_TEST_ARGS)

check-migration-schema: RESOURCE_TEST_ARGS := -k 'fresh_refusal or rejects_unsafe'
check-migration-schema: resource-test-integration ## Run the migration refusal cases of the resource integration suite

.PHONY: test-administration
test-administration: verify-tools ## Focused command, connection-guard and common-logger smoke
	GOWORK=off $(GO) test -mod=readonly -count=1 -v \
		./cmd/migrate ./internal/administration ./internal/postgres ./internal/logger ./cmd/server
	GOWORK=off $(GO) test -mod=readonly -count=1 -v \
		-run '^TestRunMigration_' ./internal/service

check-go-pr: test-administration
