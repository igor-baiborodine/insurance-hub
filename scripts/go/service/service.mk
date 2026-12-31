# Shared Go service tooling. Each service Makefile, and the scaffold, includes this fragment
# after scripts/go/module/common.mk and keeps its own pins, variables and service-specific
# targets. Define the variables below before the include.
#
# Required: INSURANCE_HUB_ROOT, TOOLING_REPOSITORY_ROOT, GO_SERVICE_TOOLING_CONFIG,
# SERVICEKIT_VERSION, TOOLS_DIR, PYTHON_TOOLING_FILES, PYTHON_FAST_TEST_FILES and the Python
# toolchain variables.
# Optional:
#   SERVICE_DEPLOYMENT_CHECKS        script that renders and checks the deployment overlays;
#                                    set it to get the deploy-* targets
#   SERVICE_RESOURCE_ADMINISTRATION  script behind resource-inspect, -ensure and -verify; set
#                                    it to get those targets and run-resource-administration
#   SHARED_CANDIDATE_<PHASE>_TARGET  local target behind a delegated candidate phase; set
#                                    SHARED_CANDIDATE_COPY_TARGET to get shared-candidate-copy

SERVICE_TOOLING_MK := $(abspath $(lastword $(MAKEFILE_LIST)))
GO ?= go
DOCKER ?= docker
KUBECTL ?= kubectl
SERVICE_DEPLOYMENT_CHECKS ?=
SERVICE_RESOURCE_ADMINISTRATION ?=
SHARED_CANDIDATE_GENERATED_TARGET ?= check-proto-drift
SHARED_CANDIDATE_BREAKING_TARGET ?= check-proto-breaking
SHARED_CANDIDATE_INTEGRATION_TARGET ?= test-integration
SHARED_CANDIDATE_IMAGE_TARGET ?= image-check
SHARED_CANDIDATE_COPY_TARGET ?=
SERVICE_TOOLING_CLOSE := )
# The deployment scripts receive the make command for their own child runs. Passing it through a
# variable keeps make -n from executing a live deployment, as a literal $(MAKE) line would.
SERVICE_DEPLOYMENT_MAKE = $(MAKE)
SERVICE_DEPLOYMENT_TARGETS := deploy-render deploy-check deploy-preflight deploy-status image-load \
	deploy deploy-verify stop
SERVICE_RESOURCE_TARGETS := resource-inspect resource-ensure resource-verify
# Targets the generated help hides because their condition is not met in this module.
SERVICE_HIDDEN_TARGETS = $(COMMON_HIDDEN_TARGETS) \
	$(if $(strip $(SERVICE_DEPLOYMENT_CHECKS)),,$(SERVICE_DEPLOYMENT_TARGETS)) \
	$(if $(strip $(SERVICE_RESOURCE_ADMINISTRATION)),,$(SERVICE_RESOURCE_TARGETS)) \
	$(if $(strip $(SHARED_CANDIDATE_COPY_TARGET)),,shared-candidate-copy)

.PHONY: help run check-servicekit check-candidate-servicekit dockerfile-generate dockerfile-check \
	image-build image-check python-tooling-format-check python-tooling-lint \
	python-tooling-lint-fix python-tooling-test-fast python-check shared-fast-build \
	shared-fast-unit shared-candidate-format shared-candidate-lint shared-candidate-race \
	shared-candidate-dependency shared-candidate-vulnerability shared-candidate-generated \
	shared-candidate-breaking shared-candidate-integration shared-candidate-image

help: ## Show this module's Make targets
	@echo "Available Make targets:"
	@grep -h -E '^[A-Za-z0-9][A-Za-z0-9_.-]*:.*## ' $(firstword $(MAKEFILE_LIST)) \
		"$(SERVICE_TOOLING_MK)" "$(COMMON_GO_TOOLING_DIR)/common.mk" | sort -u | \
		awk -v hidden="$(strip $(SERVICE_HIDDEN_TARGETS))" 'BEGIN {FS = ":.*## "; \
			count = split(hidden, names, " "); for (i = 1; i <= count; i++) skip[names[i]] = 1} \
			!($$1 in skip) {printf "  \033[36m%-32s\033[0m %s\n", $$1, $$2}'

run: ## Start the server locally with environment configuration
	GOWORK=off $(GO) run -mod=readonly ./cmd/server

bootstrap-go-tools bootstrap-tools: python-toolchain-setup

check-servicekit: ## Check that the module selects the pinned public ServiceKit release
	@case "$${GOWORK:-}" in ''|off) ;; *) echo 'check-servicekit: workspace override rejected' >&2; exit 1;; esac
	@case " $${GOFLAGS:-} " in *-modfile*) echo 'check-servicekit: alternate module file rejected' >&2; exit 1;; esac
	@test "$$(GOWORK=off $(GO) list -mod=readonly -m -f '{{.Version}}{{if .Replace}} replaced{{end}}' github.com/igor-baiborodine/insurance-hub/libs/servicekit)" = "$(SERVICEKIT_VERSION)" || { echo 'check-servicekit: selected version or source differs' >&2; exit 1; }
	@GOWORK=off $(GO) mod verify
	@echo "check-servicekit: selected public servicekit $(SERVICEKIT_VERSION) with verified modules"

check-candidate-servicekit: ## Check that the module selects the candidate ServiceKit directory
	@test -n "$${SERVICEKIT_CANDIDATE_LIBRARY:-}" && test -d "$$SERVICEKIT_CANDIDATE_LIBRARY" || { echo 'check-candidate-servicekit: candidate library missing' >&2; exit 1; }
	@test "$$(GOWORK=off $(GO) list -m -f '{{.Replace.Dir}}' github.com/igor-baiborodine/insurance-hub/libs/servicekit)" = "$$SERVICEKIT_CANDIDATE_LIBRARY" || { echo 'check-candidate-servicekit: wrong library source selected' >&2; exit 1; }
	@echo 'check-candidate-servicekit: selected verified candidate directory'

dockerfile-generate: python-runtime-check ## Generate the Dockerfile from go-service-tooling.json
	@PYTHONPATH="$(INSURANCE_HUB_ROOT)" PYTHONDONTWRITEBYTECODE=1 \
		"$(PYTHON)" -m scripts.go.service.dockerfile \
		--config "$(GO_SERVICE_TOOLING_CONFIG)" --repository-root "$(TOOLING_REPOSITORY_ROOT)" generate

dockerfile-check: python-runtime-check ## Check that the Dockerfile matches go-service-tooling.json
	@PYTHONPATH="$(INSURANCE_HUB_ROOT)" PYTHONDONTWRITEBYTECODE=1 \
		"$(PYTHON)" -m scripts.go.service.dockerfile \
		--config "$(GO_SERVICE_TOOLING_CONFIG)" --repository-root "$(TOOLING_REPOSITORY_ROOT)" check

image-build: dockerfile-check python-runtime-check ## Build the pinned linux/amd64 runtime image
	@PYTHONPATH="$(INSURANCE_HUB_ROOT)" PYTHONDONTWRITEBYTECODE=1 DOCKER="$(DOCKER)" \
		"$(PYTHON)" -m scripts.go.service.image --config "$(GO_SERVICE_TOOLING_CONFIG)" build

image-check: image-build ## Build the image and validate its identity, contents and lifecycle
	@$(MAKE) --no-print-directory _image-check-existing

python-tooling-format-check: python-toolchain-check ## Check the formatting of the module's Python tooling
	@cd "$(CURDIR)" && RUFF_CACHE_DIR="$(TOOLS_DIR)/ruff-cache" \
		PYTHONDONTWRITEBYTECODE=1 "$(PYTHON)" -m ruff format --check \
		--config "$(PYTHON_REPOSITORY_ROOT)/pyproject.toml" -- $(PYTHON_TOOLING_FILES)

python-tooling-lint: python-toolchain-check ## Lint the module's Python tooling
	@cd "$(CURDIR)" && RUFF_CACHE_DIR="$(TOOLS_DIR)/ruff-cache" \
		PYTHONDONTWRITEBYTECODE=1 "$(PYTHON)" -m ruff check \
		--config "$(PYTHON_REPOSITORY_ROOT)/pyproject.toml" -- $(PYTHON_TOOLING_FILES)

python-tooling-lint-fix: python-toolchain-check ## Apply the safe lint fixes to the module's Python tooling
	@cd "$(CURDIR)" && RUFF_CACHE_DIR="$(TOOLS_DIR)/ruff-cache" \
		PYTHONDONTWRITEBYTECODE=1 "$(PYTHON)" -m ruff check --fix \
		--config "$(PYTHON_REPOSITORY_ROOT)/pyproject.toml" -- $(PYTHON_TOOLING_FILES)

python-tooling-test-fast: python-toolchain-check ## Run the fast tests of the module's Python tooling
	@cd "$(CURDIR)" && PYTHONPATH="$(INSURANCE_HUB_ROOT):$(CURDIR)/scripts" PYTHONDONTWRITEBYTECODE=1 \
		"$(PYTHON)" -m pytest -q -p no:cacheprovider \
		-c "$(PYTHON_REPOSITORY_ROOT)/pyproject.toml" --rootdir "$(CURDIR)" \
		-m 'not integration and not acceptance' $(PYTHON_FAST_TEST_FILES)

python-check: python-tooling-format-check python-tooling-lint python-tooling-test-fast ## Check the module's Python tooling

shared-fast-build: ## Run the shared build phase, or build when run outside it
	@if [ -n "$$SERVICEKIT_CONTEXT_SOCKET" ]; then \
		SERVICEKIT_PHASE=build PYTHONPATH="$(INSURANCE_HUB_ROOT)/scripts/go" "$(PYTHON)" "$(INSURANCE_HUB_ROOT)/scripts/go/shared_cli.py" phase; \
	else $(MAKE) --no-print-directory build; fi

shared-fast-unit: ## Run the shared unit phase, or the unit tests when run outside it
	@if [ -n "$$SERVICEKIT_CONTEXT_SOCKET" ]; then \
		SERVICEKIT_PHASE=unit PYTHONPATH="$(INSURANCE_HUB_ROOT)/scripts/go" "$(PYTHON)" "$(INSURANCE_HUB_ROOT)/scripts/go/shared_cli.py" phase; \
	else $(MAKE) --no-print-directory test; fi

shared-candidate-format: ## Run the shared format phase, or format-check outside it
shared-candidate-lint: ## Run the shared lint phase, or lint outside it
shared-candidate-race: ## Run the shared race phase, or test-race outside it
shared-candidate-dependency: ## Run the shared dependency phase, or check-deps outside it
shared-candidate-vulnerability: ## Run the shared vulnerability phase, or vulncheck outside it
shared-candidate-format shared-candidate-lint shared-candidate-race shared-candidate-dependency shared-candidate-vulnerability:
	@phase="$(@:shared-candidate-%=%)"; \
	if [ -n "$$SERVICEKIT_CONTEXT_SOCKET" ]; then \
		SERVICEKIT_PHASE="$$phase" PYTHONPATH="$(INSURANCE_HUB_ROOT)/scripts/go" "$(PYTHON)" "$(INSURANCE_HUB_ROOT)/scripts/go/shared_cli.py" phase; \
	else case "$$phase" in format) target=format-check;; race) target=test-race;; dependency) target=check-deps;; vulnerability) target=vulncheck;; *) target="$$phase";; esac; \
		$(MAKE) --no-print-directory "$$target"; fi

# The delegated phases run the module's declared phase target inside the shared phase and the
# SHARED_CANDIDATE_<PHASE>_TARGET fallback outside it. The + keeps the recursive make visible
# to make -n, as a literal $(MAKE) line would.
define run-delegated-candidate-phase
+@phase="$(@:shared-candidate-%=%)"; \
if [ -n "$$SERVICEKIT_CONTEXT_SOCKET" ]; then \
	PYTHONPATH="$(INSURANCE_HUB_ROOT)" PYTHONDONTWRITEBYTECODE=1 \
		"$(PYTHON)" -m scripts.go.service.shared_phase \
		--config "$(GO_SERVICE_TOOLING_CONFIG)" "$$phase"; \
else case "$$phase" in generated) target=$(SHARED_CANDIDATE_GENERATED_TARGET);; breaking) target=$(SHARED_CANDIDATE_BREAKING_TARGET);; integration) target=$(SHARED_CANDIDATE_INTEGRATION_TARGET);;$(if $(strip $(SHARED_CANDIDATE_COPY_TARGET)), copy$(SERVICE_TOOLING_CLOSE) target=$(SHARED_CANDIDATE_COPY_TARGET);;) image) target=$(SHARED_CANDIDATE_IMAGE_TARGET);; esac; \
	$(MAKE) --no-print-directory "$$target"; fi
endef

shared-candidate-generated: ## Run the shared generated phase, or its local target outside it
shared-candidate-breaking: ## Run the shared breaking phase, or its local target outside it
shared-candidate-integration: ## Run the shared integration phase, or its local target outside it
shared-candidate-image: ## Run the shared image phase, or its local target outside it
shared-candidate-generated shared-candidate-breaking shared-candidate-integration shared-candidate-image:
	$(run-delegated-candidate-phase)

ifneq ($(strip $(SHARED_CANDIDATE_COPY_TARGET)),)
.PHONY: shared-candidate-copy
shared-candidate-copy: ## Run the shared copy phase, or its local target outside it
	$(run-delegated-candidate-phase)
endif

ifneq ($(strip $(SERVICE_DEPLOYMENT_CHECKS)),)
.PHONY: $(SERVICE_DEPLOYMENT_TARGETS)

deploy-render: python-runtime-check ## Render one deployment overlay without applying it (DEPLOY_ENV)
deploy-check: python-runtime-check ## Validate the deployment overlays and their safeguards
deploy-render deploy-check:
	@PYTHONPATH="$(INSURANCE_HUB_ROOT):$(CURDIR)/scripts" PYTHONDONTWRITEBYTECODE=1 KUBECTL="$(KUBECTL)" \
		"$(PYTHON)" $(SERVICE_DEPLOYMENT_CHECKS) '$(@:deploy-%=%)'

deploy-preflight: python-runtime-check ## Check the exact target, ownership, image and prerequisites without changes
deploy-status: python-runtime-check ## Show the selected workload's owner, source, image, Pod and version
image-load: python-runtime-check ## Load the selected image into its configured Kind target
deploy: python-runtime-check ## Apply the selected direct target and wait for the rollout
deploy-verify: python-runtime-check ## Verify the selected workload's health, reads and runtime identity
stop: python-runtime-check ## Scale the selected direct-target Deployment to zero
deploy-preflight deploy-status image-load deploy deploy-verify stop:
	@PYTHONPATH="$(INSURANCE_HUB_ROOT):$(CURDIR)/scripts" PYTHONDONTWRITEBYTECODE=1 \
		KUBECTL="$(KUBECTL)" DOCKER="$(DOCKER)" GO="$(GO)" MAKE_COMMAND="$(SERVICE_DEPLOYMENT_MAKE)" \
		"$(PYTHON)" scripts/deployment.py '$@'
endif

ifneq ($(strip $(SERVICE_RESOURCE_ADMINISTRATION)),)
.PHONY: $(SERVICE_RESOURCE_TARGETS)

# A service with an extra resource operation, such as resource-rotate, declares that target
# and uses this recipe.
define run-resource-administration
@PYTHONPATH="$(INSURANCE_HUB_ROOT):$(CURDIR)/scripts" PYTHONDONTWRITEBYTECODE=1 KUBECTL="$(KUBECTL)" "$(PYTHON)" $(SERVICE_RESOURCE_ADMINISTRATION) '$(@:resource-%=%)'
endef

resource-inspect: python-runtime-check ## Inspect the service's dependency resources without mutation
resource-ensure: python-runtime-check ## Ensure the service's dependency resources and workload Secrets
resource-verify: python-runtime-check ## Verify the service's resources and effective workload permissions
resource-inspect resource-ensure resource-verify:
	$(run-resource-administration)
endif
