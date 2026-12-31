# Shared non-runtime Go module tooling. Including modules retain their own pins, caches, and
# service-specific targets. A module that sets PROTO_SCHEMA also gets the protobuf tools and
# targets; a module without a protobuf contract leaves it empty.

PROTO_SCHEMA ?=
EXTRA_TOOL_PACKAGES ?=
VERIFY_EXTRA_TOOL_SPECS ?=
PROTO_GENERATION_TOOLS ?= buf protoc-gen-go protoc-gen-go-grpc
GENERATED_PROTO_PATTERN ?= gen/*.go
PROTO_GENERATION_INPUTS ?= $(PROTO_SCHEMA)
COVERAGE_FILE ?= coverage.txt
COVERAGE_MINIMUM ?= 75
COVERAGE_PACKAGES ?= ./...
COVERAGE_EXCLUDE_PATHS ?=
BUILD_EXECUTABLES ?= server
PYTHON ?= $(abspath $(COMMON_GO_TOOLING_DIR)/../../../.venv/bin/python)
COMMON_GO_TOOLING_PYTHON ?= $(PYTHON)
COMMON_PYTHON_VERSION := 3.14.8

COMMON_PROTO_TOOL_PACKAGES = \
	github.com/bufbuild/buf/cmd/buf@$(BUF_VERSION) \
	google.golang.org/protobuf/cmd/protoc-gen-go@$(PROTOC_GEN_GO_VERSION) \
	google.golang.org/grpc/cmd/protoc-gen-go-grpc@$(PROTOC_GEN_GO_GRPC_VERSION)
COMMON_TOOL_PACKAGES = \
	$(if $(strip $(PROTO_SCHEMA)),$(COMMON_PROTO_TOOL_PACKAGES)) \
	github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) \
	golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)

.PHONY: bootstrap-go-tools bootstrap-tools verify-tools format format-check check-deps \
	lint test test-race coverage coverage-validate coverage-check \
	test-coverage-tooling build vulncheck _common-python-check

_common-python-check:
	@test -x "$(COMMON_GO_TOOLING_PYTHON)" || { \
		echo "shared Go tooling requires managed CPython $(COMMON_PYTHON_VERSION); set COMMON_GO_TOOLING_PYTHON to its executable" >&2; \
		exit 1; \
	}
	@PYTHONDONTWRITEBYTECODE=1 "$(COMMON_GO_TOOLING_PYTHON)" -c 'import platform; expected = ("CPython", "$(COMMON_PYTHON_VERSION)"); actual = (platform.python_implementation(), platform.python_version()); raise SystemExit(0 if actual == expected else "shared Go tooling requires %s %s; got %s %s" % (*expected, *actual))'

bootstrap-go-tools: ## Install the module's pinned Go tools into .tools/bin
	mkdir -p "$(TOOLS_BIN)"
	@set -eu; \
	for package in $(COMMON_TOOL_PACKAGES) $(EXTRA_TOOL_PACKAGES); do \
		GOWORK=off GOBIN="$(TOOLS_BIN)" $(GO) install "$$package"; \
	done
	@$(MAKE) --no-print-directory verify-tools

bootstrap-tools: bootstrap-go-tools ## Install the module's pinned tools explicitly

verify-tools: _common-python-check ## Verify the pinned Go version, tools and linter configuration
	@MODULE_ROOT="$(CURDIR)" \
		GO="$(GO)" \
		BUF="$(BUF)" \
		PROTOC_GEN_GO="$(PROTOC_GEN_GO)" \
		PROTOC_GEN_GO_GRPC="$(PROTOC_GEN_GO_GRPC)" \
		GOLANGCI_LINT="$(GOLANGCI_LINT)" \
		GOVULNCHECK="$(GOVULNCHECK)" \
		GOLANGCI_CONFIG="$(GOLANGCI_CONFIG)" \
		GO_VERSION="$(GO_VERSION)" \
		BUF_VERSION="$(BUF_VERSION)" \
		PROTOC_GEN_GO_VERSION="$(PROTOC_GEN_GO_VERSION)" \
		PROTOC_GEN_GO_GRPC_VERSION="$(PROTOC_GEN_GO_GRPC_VERSION)" \
		GOLANGCI_LINT_VERSION="$(GOLANGCI_LINT_VERSION)" \
		GOVULNCHECK_VERSION="$(GOVULNCHECK_VERSION)" \
		EXTRA_TOOL_SPECS="$(VERIFY_EXTRA_TOOL_SPECS)" \
		VERIFY_PROTO_TOOLS="$(if $(strip $(PROTO_SCHEMA)),1,0)" \
		PYTHON="$(COMMON_GO_TOOLING_PYTHON)" \
		"$(COMMON_GO_TOOLING_DIR)/verify-tools.sh"

format: verify-tools ## Format the module's Go source (FORMAT_FILES selects files)
	@MODULE_ROOT="$(CURDIR)" \
		GOWORK=off \
		GOLANGCI_LINT="$(GOLANGCI_LINT)" \
		GOLANGCI_CONFIG="$(GOLANGCI_CONFIG)" \
		FORMAT_FILES_SET="$(if $(filter undefined,$(origin FORMAT_FILES)),0,1)" \
		PYTHON="$(COMMON_GO_TOOLING_PYTHON)" \
		"$(COMMON_GO_TOOLING_DIR)/format-go.sh" format

format-check: verify-tools ## Check the module's Go formatting without changes
	@MODULE_ROOT="$(CURDIR)" \
		GOWORK=off \
		GOLANGCI_LINT="$(GOLANGCI_LINT)" \
		GOLANGCI_CONFIG="$(GOLANGCI_CONFIG)" \
		FORMAT_FILES_SET="$(if $(filter undefined,$(origin FORMAT_FILES)),0,1)" \
		PYTHON="$(COMMON_GO_TOOLING_PYTHON)" \
		"$(COMMON_GO_TOOLING_DIR)/format-go.sh" check

check-deps: verify-tools ## Check that go.mod and go.sum match update-deps
	@MODULE_ROOT="$(CURDIR)" \
		COMMON_GO_TOOLING_DIR="$(COMMON_GO_TOOLING_DIR)" \
		GO="$(GO)" \
		MAKE_COMMAND="$(MAKE)" \
		PYTHON="$(COMMON_GO_TOOLING_PYTHON)" \
		"$(COMMON_GO_TOOLING_DIR)/check-deps.sh"

# Targets a generated help hides when the module has no protobuf contract.
COMMON_PROTO_TARGETS := update-proto-deps format-proto format-proto-check lint-proto \
	check-proto-breaking gen-proto check-proto-drift
COMMON_HIDDEN_TARGETS = $(if $(strip $(PROTO_SCHEMA)),,$(COMMON_PROTO_TARGETS))

ifneq ($(strip $(PROTO_SCHEMA)),)
.PHONY: update-proto-deps format-proto format-proto-check lint-proto check-proto-breaking \
	gen-proto check-proto-drift

update-proto-deps: ## Update the pinned protobuf dependencies
	@test "$$($(BUF) --version)" = "$(patsubst v%,%,$(BUF_VERSION))"
	$(BUF) dep update

format-proto: verify-tools ## Format the protobuf schema
	$(BUF) format --write "$(PROTO_SCHEMA)"

format-proto-check: verify-tools ## Check the protobuf schema formatting
	$(BUF) format --diff --exit-code "$(PROTO_SCHEMA)"

lint-proto: verify-tools ## Lint the protobuf schema
	$(BUF) lint "$(PROTO_SCHEMA)"

check-proto-breaking: verify-tools ## Check the protobuf schema against its contract baseline
	@for path in \
		"$(CONTRACT_BASELINE_DIR)/buf.yaml" \
		"$(CONTRACT_BASELINE_DIR)/buf.lock" \
		"$(CONTRACT_BASELINE_DIR)/$(PROTO_SCHEMA)"; do \
		if test ! -f "$$path" || test ! -r "$$path"; then \
			echo "check-proto-breaking: missing or unreadable baseline file: $$path" >&2; \
			exit 1; \
		fi; \
	done
	$(BUF) breaking "$(PROTO_SCHEMA)" --against \
		"$(CONTRACT_BASELINE_DIR)/$(PROTO_SCHEMA)"

gen-proto: ## Regenerate the protobuf, gRPC, gateway and OpenAPI output
	@test "$$($(BUF) --version)" = "$(patsubst v%,%,$(BUF_VERSION))"
	@test "$$($(PROTOC_GEN_GO) --version)" = "protoc-gen-go $(PROTOC_GEN_GO_VERSION)"
	@test "$$($(PROTOC_GEN_GO_GRPC) --version)" = \
		"protoc-gen-go-grpc $(patsubst v%,%,$(PROTOC_GEN_GO_GRPC_VERSION))"
	rm -f $(GENERATED_PROTO_FILES)
	$(BUF) generate

check-proto-drift: verify-tools ## Check that the generated protobuf output is current
	@MODULE_ROOT="$(CURDIR)" \
		COMMON_GO_TOOLING_DIR="$(COMMON_GO_TOOLING_DIR)" \
		MAKE_COMMAND="$(MAKE)" \
		TOOLS_BIN="$(TOOLS_BIN)" \
		CHECK_NAME="check-proto-drift" \
		GENERATION_TARGET="gen-proto" \
		GENERATION_INPUTS="Makefile buf.gen.yaml buf.yaml buf.lock $(PROTO_GENERATION_INPUTS)" \
		GENERATION_TOOLS="$(PROTO_GENERATION_TOOLS)" \
		GENERATED_ROOT="gen" \
		GENERATED_PATTERN="$(GENERATED_PROTO_PATTERN)" \
		GENERATED_FILES="$(GENERATED_PROTO_FILES)" \
		STALE_GENERATED_PATTERN='^// Code generated .* DO NOT EDIT\.$$' \
		PYTHON="$(COMMON_GO_TOOLING_PYTHON)" \
		"$(COMMON_GO_TOOLING_DIR)/check-generated-drift.sh"
endif

lint: verify-tools ## Lint the module's Go source
	GOWORK=off $(GOLANGCI_LINT) run --config "$(GOLANGCI_CONFIG)" ./...

test: ## Run the unit tests (TEST_PACKAGES selects packages)
	@test -n "$(strip $(TEST_PACKAGES))" || { echo "TEST_PACKAGES must not be empty" >&2; exit 1; }
	GOWORK=off $(GO) test -mod=readonly -count=1 $(TEST_PACKAGES)

test-race: ## Run the unit tests with the race detector
	GOWORK=off $(GO) test -mod=readonly -count=1 -race ./...

coverage: ## Write the race coverage profile to COVERAGE_FILE
	@test -n "$(strip $(COVERAGE_FILE))" || { echo "COVERAGE_FILE must not be empty" >&2; exit 1; }
	@mkdir -p "$(dir $(COVERAGE_FILE))"
	GOWORK=off $(GO) test -mod=readonly -count=1 -race \
		-covermode=atomic -coverprofile="$(COVERAGE_FILE)" $(COVERAGE_PACKAGES)

coverage-validate: _common-python-check ## Enforce COVERAGE_MINIMUM on COVERAGE_FILE
	@module_path="$$(GOWORK=off $(GO) list -mod=readonly -m -f '{{.Path}}')"; \
		PYTHON="$(COMMON_GO_TOOLING_PYTHON)" "$(COMMON_GO_TOOLING_DIR)/check-coverage.sh" \
		"$(COVERAGE_FILE)" "$(COVERAGE_MINIMUM)" "$$module_path" $(COVERAGE_EXCLUDE_PATHS)

coverage-check: coverage ## Generate the coverage profile and enforce its minimum
	@$(MAKE) --no-print-directory coverage-validate

test-coverage-tooling: _common-python-check ## Test the shared coverage tooling
	@COMMON_GO_TOOLING_DIR="$(COMMON_GO_TOOLING_DIR)" GO="$(GO)" \
		MAKE_COMMAND="$(MAKE)" PYTHON="$(COMMON_GO_TOOLING_PYTHON)" "$(COMMON_GO_TOOLING_DIR)/test-coverage.sh"

build: _common-python-check ## Build the module's executables
	@MODULE_ROOT="$(CURDIR)" GO="$(GO)" BUILD_EXECUTABLES="$(BUILD_EXECUTABLES)" \
		PYTHONDONTWRITEBYTECODE=1 \
		"$(COMMON_GO_TOOLING_PYTHON)" "$(COMMON_GO_TOOLING_DIR)/module_tooling.py" build

vulncheck: verify-tools ## Scan the module for known vulnerabilities
	GOWORK=off GOFLAGS=-mod=readonly $(GOVULNCHECK) ./...
