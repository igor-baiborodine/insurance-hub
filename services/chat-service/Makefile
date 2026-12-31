.DEFAULT_GOAL := help

GO ?= go
DOCKER ?= docker
KUBECTL ?= kubectl
DEPLOY_ENV ?=
INSURANCE_HUB_ROOT ?= ../..
INSURANCE_HUB_ROOT := $(abspath $(INSURANCE_HUB_ROOT))
export INSURANCE_HUB_ROOT
TOOLING_REPOSITORY_ROOT ?= $(INSURANCE_HUB_ROOT)
COMMON_GO_TOOLING_DIR := $(INSURANCE_HUB_ROOT)/scripts/go/module
PYTHON_TOOLING_FILES := $(wildcard scripts/chat_deployment_checks.py scripts/deployment.py \
	scripts/disposable_deployment.py scripts/test_deployment.py \
	scripts/test_disposable_deployment.py scripts/test_tooling.py)
PYTHON_FAST_TEST_FILES := $(wildcard scripts/test_deployment.py \
	scripts/test_disposable_deployment.py)

include $(INSURANCE_HUB_ROOT)/scripts/python/toolchain.mk

TOOLS_DIR := $(CURDIR)/.tools
TOOLS_BIN := $(TOOLS_DIR)/bin
GOLANGCI_LINT := $(TOOLS_BIN)/golangci-lint
GOVULNCHECK := $(TOOLS_BIN)/govulncheck
GOLANGCI_CONFIG := .golangci.yml

GO_VERSION := 1.27.5
GOLANGCI_LINT_VERSION := v2.14.0
GOVULNCHECK_VERSION := v1.8.0
GORILLA_WEBSOCKET_VERSION := v1.5.4-0.20240701034025-d67f41855da4
OTEL_VERSION := v1.47.0
SERVICEKIT_VERSION := v1.3.0
BUILD_EXECUTABLES := server
TEST_PACKAGES ?= ./...
COVERAGE_FILE ?= coverage.txt
COVERAGE_MINIMUM ?= 75
COVERAGE_EXCLUDE_PATHS := internal/testing
INTEGRATION_COVERAGE_FILE ?=

HEAD_REVISION := $(shell git -C $(INSURANCE_HUB_ROOT) rev-parse --verify HEAD 2>/dev/null)
HEAD_SHORT := $(shell git -C $(INSURANCE_HUB_ROOT) rev-parse --short=12 HEAD 2>/dev/null)
HEAD_CREATED := $(shell git -C $(INSURANCE_HUB_ROOT) show -s --format=%cI HEAD 2>/dev/null)
HEAD_VERSION := git-$(HEAD_SHORT)
IMAGE_NAME ?= insurance-hub-chat-api
SOURCE_REVISION ?= $(HEAD_REVISION)
SOURCE_CREATED ?= $(HEAD_CREATED)
SOURCE_REPOSITORY ?= https://github.com/igor-baiborodine/insurance-hub
SOURCE_VERSION ?= $(HEAD_VERSION)
IMAGE_TAG ?= 1.0.0-local.$(HEAD_SHORT)
IMAGE_REF ?= $(IMAGE_NAME):$(IMAGE_TAG)
DEPLOYMENT_SMOKE_IMAGE_REF ?=
DEPLOYMENT_SMOKE_SOURCE_REVISION ?=
DEPLOYMENT_SMOKE_EFFECTIVE_IMAGE_REF := $(or $(strip $(DEPLOYMENT_SMOKE_IMAGE_REF)),$(IMAGE_REF))
DEPLOYMENT_SMOKE_EFFECTIVE_SOURCE_REVISION := $(or $(strip $(DEPLOYMENT_SMOKE_SOURCE_REVISION)),$(SOURCE_REVISION))
DEPLOYMENT_SMOKE_IMAGE_PREREQUISITE := $(if $(strip $(DEPLOYMENT_SMOKE_IMAGE_REF)),,image-build)
TARGET_PLATFORM ?= linux/amd64
GO_SERVICE_TOOLING_CONFIG := $(CURDIR)/go-service-tooling.json

export IMAGE_NAME IMAGE_TAG IMAGE_REF SOURCE_CREATED SOURCE_REPOSITORY SOURCE_REVISION SOURCE_VERSION TARGET_PLATFORM

include $(COMMON_GO_TOOLING_DIR)/common.mk

# Chat owns no protobuf contract, generated source or copy step.
SHARED_CANDIDATE_GENERATED_TARGET := candidate-generated-inapplicable
SHARED_CANDIDATE_BREAKING_TARGET := candidate-breaking-inapplicable
SHARED_CANDIDATE_COPY_TARGET := candidate-copy-inapplicable
SERVICE_DEPLOYMENT_CHECKS := scripts/chat_deployment_checks.py
include $(INSURANCE_HUB_ROOT)/scripts/go/service/service.mk

.PHONY: update-deps test-integration check-go-pr check test-tooling _image-check-existing \
	deploy-test-tooling deploy-smoke candidate-generated-inapplicable candidate-breaking-inapplicable \
	candidate-copy-inapplicable

update-deps: ## Update the pinned Go dependencies and tidy go.mod
	GOWORK=off $(GO) get github.com/gorilla/websocket@$(GORILLA_WEBSOCKET_VERSION)
	GOWORK=off $(GO) get github.com/igor-baiborodine/insurance-hub/libs/servicekit@$(SERVICEKIT_VERSION)
	GOWORK=off $(GO) get go.opentelemetry.io/otel@$(OTEL_VERSION) \
		go.opentelemetry.io/otel/sdk@$(OTEL_VERSION) \
		go.opentelemetry.io/otel/sdk/metric@$(OTEL_VERSION) \
		go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc@$(OTEL_VERSION) \
		go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc@$(OTEL_VERSION)
	GOWORK=off $(GO) mod tidy

test-integration: ## Run the composition test that serves management and the WebSocket
	GOWORK=off $(GO) test -mod=readonly -count=1 -race ./internal/service \
		-run '^TestRun_ServesManagementAndExactChatWebSocket$$' \
		$(if $(strip $(INTEGRATION_COVERAGE_FILE)),-covermode=atomic -coverprofile="$(INTEGRATION_COVERAGE_FILE)")

_image-check-existing: dockerfile-check python-runtime-check
	@PYTHONPATH="$(INSURANCE_HUB_ROOT)" PYTHONDONTWRITEBYTECODE=1 DOCKER="$(DOCKER)" \
		"$(PYTHON)" -m scripts.go.service.image --config "$(GO_SERVICE_TOOLING_CONFIG)" check

deploy-test-tooling: python-toolchain-check ## Exercise the deployment guards with fake cluster adapters
	@cd "$(PYTHON_REPOSITORY_ROOT)" && PYTHONPATH="$(INSURANCE_HUB_ROOT)" \
		PYTHONDONTWRITEBYTECODE=1 "$(PYTHON)" -m pytest -q -p no:cacheprovider \
		-m 'not integration' services/chat-service/scripts/test_deployment.py \
		services/chat-service/scripts/test_disposable_deployment.py

deploy-smoke: python-toolchain-check $(DEPLOYMENT_SMOKE_IMAGE_PREREQUISITE) ## Smoke Chat in an owned disposable Kind namespace
	@cd "$(PYTHON_REPOSITORY_ROOT)" && PYTHONPATH="$(INSURANCE_HUB_ROOT):$(CURDIR)/scripts" \
		PYTHONDONTWRITEBYTECODE=1 IMAGE_REF="$(DEPLOYMENT_SMOKE_EFFECTIVE_IMAGE_REF)" \
		DEPLOYMENT_SMOKE_SOURCE_REVISION="$(DEPLOYMENT_SMOKE_EFFECTIVE_SOURCE_REVISION)" \
		KUBECTL="$(KUBECTL)" DOCKER="$(DOCKER)" "$(PYTHON)" -m pytest -q -s \
		-p no:cacheprovider -m integration \
		services/chat-service/scripts/test_disposable_deployment.py

candidate-generated-inapplicable: ## Report that the generated phase does not apply
	@echo 'generated phase: inapplicable because Chat owns no generated source or contract'

candidate-breaking-inapplicable: ## Report that the breaking phase does not apply
	@echo 'breaking phase: inapplicable because Chat publishes no protobuf or gateway contract'

candidate-copy-inapplicable: ## Report that the copy phase does not apply
	@echo 'copy phase: inapplicable because Chat owns its final source and retains provenance only'

test-tooling: verify-tools python-toolchain-check ## Exercise the module tooling against controlled defects
	@MODULE_ROOT="$(CURDIR)" INSURANCE_HUB_ROOT="$(INSURANCE_HUB_ROOT)" \
		COMMON_GO_TOOLING_DIR="$(COMMON_GO_TOOLING_DIR)" MAKE_COMMAND="$(MAKE)" \
		TOOLS_BIN="$(TOOLS_BIN)" GO="$(GO)" UV="$(UV)" PYTHON="$(PYTHON)" \
		./scripts/test-tooling.sh

check-go-pr: INTEGRATION_COVERAGE_FILE = integration-coverage.txt
check-go-pr: verify-tools dockerfile-check format-check lint coverage-check test-integration build check-deps vulncheck python-check check-servicekit ## Run the pull request validation gate

check: check-go-pr ## Run the module validation without source mutation
