# Image URL to use all building/pushing image targets
IMG ?= controller:latest
# Image for the React UI (Dockerfile at repo root)
IMG_UI ?= frame-ui:latest
# Image for authd, the Cluster Control UI's auth surface (Dockerfile.authd)
IMG_AUTHD ?= cluster-control-auth:latest
# Image for the node-tuning agent (Dockerfile.agent). Matches the image name
# the DaemonSet declares, so `kustomize edit set image frame-agent=...` and
# this variable name the same thing.
IMG_AGENT ?= frame-agent:latest
# Image for uiproxy, the authenticating reverse proxy between the UI and the
# apiserver (Dockerfile.uiproxy).
IMG_UIPROXY ?= frame-uiproxy:latest
# Image for frame-provisiond, which assembles per-machine installer images
# and serves them to a machine's BMC (Dockerfile.provisiond). Matches the
# image name config/provisiond/deployment.yaml declares.
IMG_PROVISIOND ?= frame-provisiond:latest
# Image for frame-updater, which applies FrameUpdate requests (Dockerfile.updater).
IMG_UPDATER ?= frame-updater:latest
# Image for node-updates, the read-only pending-updates DaemonSet (Dockerfile.node-updates).
IMG_NODE_UPDATES ?= frame-node-updates:latest
# YEAR defines the year value used for substituting the YEAR placeholder in the boilerplate header.
YEAR ?= $(shell date +%Y)

# Get the currently used golang install path (in GOPATH/bin, unless GOBIN is set)
ifeq (,$(shell go env GOBIN))
GOBIN=$(shell go env GOPATH)/bin
else
GOBIN=$(shell go env GOBIN)
endif

# CONTAINER_TOOL defines the container tool to be used for building images.
# Be aware that the target commands are only tested with Docker which is
# scaffolded by default. However, you might want to replace it to use other
# tools. (i.e. podman)
CONTAINER_TOOL ?= docker

# Setting SHELL to bash allows bash commands to be executed by recipes.
# Options are set to exit when a recipe line exits non-zero or a piped command fails.
SHELL = /usr/bin/env bash -o pipefail
.SHELLFLAGS = -ec

.PHONY: all
all: build

##@ General

# The help target prints out all targets with their descriptions organized
# beneath their categories. The categories are represented by '##@' and the
# target descriptions by '##'. The awk command is responsible for reading the
# entire set of makefiles included in this invocation, looking for lines of the
# file as xyz: ## something, and then pretty-format the target and help. Then,
# if there's a line with ##@ something, that gets pretty-printed as a category.
# More info on the usage of ANSI control characters for terminal formatting:
# https://en.wikipedia.org/wiki/ANSI_escape_code#SGR_parameters
# More info on the awk command:
# http://linuxcommand.org/lc3_adv_awk.php

.PHONY: help
help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Development

.PHONY: manifests
manifests: controller-gen ## Generate WebhookConfiguration, ClusterRole and CustomResourceDefinition objects.
	"$(CONTROLLER_GEN)" rbac:roleName=manager-role crd webhook paths="./..." output:crd:artifacts:config=config/crd/bases
	$(MAKE) helm-sync-crds

.PHONY: generate
generate: controller-gen ## Generate code containing DeepCopy, DeepCopyInto, and DeepCopyObject method implementations.
	"$(CONTROLLER_GEN)" object:headerFile="hack/boilerplate.go.txt",year=$(YEAR) paths="./..."

.PHONY: fmt
fmt: ## Run go fmt against code.
	go fmt ./...

.PHONY: vet
vet: ## Run go vet against code.
	go vet ./...

CRD_RENDER_DIR := $(shell pwd)/bin/crd-render

.PHONY: crd-render
crd-render: manifests kustomize ## Render the CRDs as kustomize builds them (with conversion patches) into bin/crd-render for envtest.
	@rm -rf "$(CRD_RENDER_DIR)"
	@mkdir -p "$(CRD_RENDER_DIR)"
	@"$(KUSTOMIZE)" build config/crd > "$(CRD_RENDER_DIR)/crds.yaml"
	@# envtest reads every YAML document in the directory, so one multi-doc
	@# file is enough and keeps the target trivially idempotent.
	@test -s "$(CRD_RENDER_DIR)/crds.yaml" || { echo "kustomize build config/crd produced nothing"; exit 1; }
	@echo "Rendered $$(grep -c '^kind: CustomResourceDefinition' "$(CRD_RENDER_DIR)/crds.yaml") CRDs into $(CRD_RENDER_DIR)"

.PHONY: test
test: manifests generate fmt vet crd-render setup-envtest ## Run tests.
	KUBEBUILDER_ASSETS="$(shell "$(ENVTEST)" use $(ENVTEST_K8S_VERSION) --bin-dir "$(LOCALBIN)" -p path)" go test $$(go list ./... | grep -v /e2e) -coverprofile cover.out

# TODO(user): To use a different vendor for e2e tests, modify the setup under 'tests/e2e'.
# The default setup assumes Kind is pre-installed and builds/loads the Manager Docker image locally.
# kubectl kuberc is disabled by default for test isolation; enable with:
# - KUBECTL_KUBERC=true
# CertManager is installed by default; skip with:
# - CERT_MANAGER_INSTALL_SKIP=true
KIND_CLUSTER ?= frame-test-e2e

.PHONY: setup-test-e2e
setup-test-e2e: ## Set up a Kind cluster for e2e tests if it does not exist
	@command -v $(KIND) >/dev/null 2>&1 || { \
		echo "Kind is not installed. Please install Kind manually."; \
		exit 1; \
	}
	@case "$$($(KIND) get clusters)" in \
		*"$(KIND_CLUSTER)"*) \
			echo "Kind cluster '$(KIND_CLUSTER)' already exists. Skipping creation." ;; \
		*) \
			echo "Creating Kind cluster '$(KIND_CLUSTER)'..."; \
			$(KIND) create cluster --name $(KIND_CLUSTER) ;; \
	esac

.PHONY: demo
demo: ## Try Hearthrack without hardware: a throwaway Kind cluster with the whole stack (see hack/demo.sh)
	./hack/demo.sh up

.PHONY: demo-verify
demo-verify: ## Check the demo install end to end (sign-in, read through the console); uses the one-shot admin token
	./hack/demo.sh verify

.PHONY: demo-down
demo-down: ## Delete the demo cluster
	./hack/demo.sh down

.PHONY: test-e2e
test-e2e: setup-test-e2e manifests generate fmt vet ## Run the e2e tests. Expected an isolated environment using Kind.
	KIND=$(KIND) KIND_CLUSTER=$(KIND_CLUSTER) go test -tags=e2e -timeout 30m ./test/e2e/ -v -ginkgo.v
	$(MAKE) cleanup-test-e2e

.PHONY: test-upgrade
test-upgrade: ## Install the operator at N-1 (merge base with main), upgrade to this tree, roll back (Kind; hack/upgrade-e2e.sh).
	./hack/upgrade-e2e.sh

.PHONY: cleanup-test-e2e
cleanup-test-e2e: ## Tear down the Kind cluster used for e2e tests
	@$(KIND) delete cluster --name $(KIND_CLUSTER)

.PHONY: lint
lint: golangci-lint ## Run golangci-lint linter
	"$(GOLANGCI_LINT)" run

.PHONY: lint-fix
lint-fix: golangci-lint ## Run golangci-lint linter and perform fixes
	"$(GOLANGCI_LINT)" run --fix

.PHONY: lint-config
lint-config: golangci-lint ## Verify golangci-lint linter configuration
	"$(GOLANGCI_LINT)" config verify

##@ Build

.PHONY: build
build: manifests generate fmt vet ## Build manager binary.
	go build -o bin/manager cmd/main.go

.PHONY: bootstrap
bootstrap: fmt vet ## Build frame-bootstrap: installs node zero, or reinstalls a node that rejoins a cluster, from a laptop.
	go build -o bin/frame-bootstrap ./cmd/bootstrap

.PHONY: run
run: manifests generate fmt vet ## Run a controller from your host.
	go run ./cmd/main.go

# If you wish to build the manager image targeting other platforms you can use the --platform flag.
# (i.e. docker build --platform linux/arm64). However, you must enable docker buildKit for it.
# More info: https://docs.docker.com/develop/develop-images/build_enhancements/
.PHONY: docker-build
docker-build: ## Build docker image with the manager.
	$(CONTAINER_TOOL) build -f Dockerfile.controller -t ${IMG} .

.PHONY: docker-push
docker-push: ## Push docker image with the manager.
	$(CONTAINER_TOOL) push ${IMG}

.PHONY: docker-build-ui
docker-build-ui: ## Build the Hearthrack UI Docker image
	$(CONTAINER_TOOL) build -t $(IMG_UI) .

.PHONY: docker-push-ui
docker-push-ui: ## Push the Hearthrack UI Docker image
	$(CONTAINER_TOOL) push $(IMG_UI)

.PHONY: docker-build-authd
docker-build-authd: ## Build the authd Docker image
	$(CONTAINER_TOOL) build -f Dockerfile.authd -t $(IMG_AUTHD) .

.PHONY: docker-build-agent
docker-build-agent: ## Build the node-tuning agent Docker image
	$(CONTAINER_TOOL) build -f Dockerfile.agent -t $(IMG_AGENT) .

.PHONY: docker-push-agent
docker-push-agent: ## Push the node-tuning agent Docker image
	$(CONTAINER_TOOL) push $(IMG_AGENT)

.PHONY: docker-push-authd
docker-push-authd: ## Push the authd Docker image
	$(CONTAINER_TOOL) push $(IMG_AUTHD)

.PHONY: docker-build-uiproxy
docker-build-uiproxy: ## Build the uiproxy Docker image
	$(CONTAINER_TOOL) build -f Dockerfile.uiproxy -t $(IMG_UIPROXY) .

.PHONY: docker-push-uiproxy
docker-push-uiproxy: ## Push the uiproxy Docker image
	$(CONTAINER_TOOL) push $(IMG_UIPROXY)

.PHONY: docker-build-provisiond
docker-build-provisiond: ## Build the frame-provisiond Docker image
	$(CONTAINER_TOOL) build -f Dockerfile.provisiond -t $(IMG_PROVISIOND) .

.PHONY: docker-push-provisiond
docker-push-provisiond: ## Push the frame-provisiond Docker image
	$(CONTAINER_TOOL) push $(IMG_PROVISIOND)

.PHONY: docker-build-updater
docker-build-updater: ## Build the frame-updater Docker image
	$(CONTAINER_TOOL) build -f Dockerfile.updater -t $(IMG_UPDATER) .

.PHONY: docker-push-updater
docker-push-updater: ## Push the frame-updater Docker image
	$(CONTAINER_TOOL) push $(IMG_UPDATER)

.PHONY: docker-build-node-updates
docker-build-node-updates: ## Build the node-updates Docker image
	$(CONTAINER_TOOL) build -f Dockerfile.node-updates -t $(IMG_NODE_UPDATES) .

.PHONY: docker-push-node-updates
docker-push-node-updates: ## Push the node-updates Docker image
	$(CONTAINER_TOOL) push $(IMG_NODE_UPDATES)

.PHONY: set-image-ui
set-image-ui: ## Set UI image in development overlay (requires IMG_UI)
	cd deploy/kubernetes/overlays/development && kustomize edit set image cluster-control=$(IMG_UI)

.PHONY: set-image-ui-prod
set-image-ui-prod: ## Set UI image in production overlay (requires IMG_UI)
	cd deploy/kubernetes/overlays/production && kustomize edit set image cluster-control=$(IMG_UI)

.PHONY: set-image-authd
set-image-authd: ## Set authd image in its kustomize target (requires IMG_AUTHD)
	cd deploy/kubernetes/authd && kustomize edit set image cluster-control-auth=$(IMG_AUTHD)

# The uiproxy sidecar lives in the same Deployment as the UI, so its image has
# to be retagged in the same overlay and in the same step — a deploy that sets
# one and not the other rolls out a pod that cannot start. See
# docs/deployment.md's rollout order.
.PHONY: set-image-uiproxy
set-image-uiproxy: ## Set uiproxy image in development overlay (requires IMG_UIPROXY)
	cd deploy/kubernetes/overlays/development && kustomize edit set image frame-uiproxy=$(IMG_UIPROXY)

.PHONY: set-image-uiproxy-prod
set-image-uiproxy-prod: ## Set uiproxy image in production overlay (requires IMG_UIPROXY)
	cd deploy/kubernetes/overlays/production && kustomize edit set image frame-uiproxy=$(IMG_UIPROXY)

# PLATFORMS defines the target platforms for the manager image be built to provide support to multiple
# architectures. (i.e. make docker-buildx IMG=myregistry/mypoperator:0.0.1). To use this option you need to:
# - be able to use docker buildx. More info: https://docs.docker.com/build/buildx/
# - have enabled BuildKit. More info: https://docs.docker.com/develop/develop-images/build_enhancements/
# - be able to push the image to your registry (i.e. if you do not set a valid value via IMG=<myregistry/image:<tag>> then the export will fail)
# To adequately provide solutions that are compatible with multiple platforms, you should consider using this option.
PLATFORMS ?= linux/arm64,linux/amd64,linux/s390x,linux/ppc64le
.PHONY: docker-buildx
docker-buildx: ## Build and push docker image for the manager for cross-platform support
	# copy existing Dockerfile and insert --platform=${BUILDPLATFORM} into Dockerfile.cross, and preserve the original Dockerfile
	sed -e '1 s/\(^FROM\)/FROM --platform=\$$\{BUILDPLATFORM\}/; t' -e ' 1,// s//FROM --platform=\$$\{BUILDPLATFORM\}/' Dockerfile.controller > Dockerfile.cross
	- $(CONTAINER_TOOL) buildx create --name frame-builder
	$(CONTAINER_TOOL) buildx use frame-builder
	- $(CONTAINER_TOOL) buildx build --push --platform=$(PLATFORMS) --tag ${IMG} -f Dockerfile.cross .
	- $(CONTAINER_TOOL) buildx rm frame-builder
	rm Dockerfile.cross

.PHONY: build-installer
build-installer: manifests generate kustomize ## Generate a consolidated YAML with CRDs and deployment.
	mkdir -p dist
	cd config/manager && "$(KUSTOMIZE)" edit set image controller=${IMG}
	"$(KUSTOMIZE)" build config/default > dist/install.yaml

##@ Security

# These are the same checks CI runs, so a finding can be reproduced and fixed
# locally instead of only ever being seen in a workflow log.

.PHONY: vuln
vuln: govulncheck ## Scan Go dependencies and code for known vulnerabilities.
	"$(GOVULNCHECK)" ./...

# docker-images builds all eight images the security targets below inspect, so
# `make sbom` and `make scan` work from a clean tree instead of failing on
# whichever image happens not to be in the local daemon. uiproxy holds an
# impersonation grant to the apiserver, so it gets the same coverage as the
# others rather than being left out; provisiond runs xorriso against
# attacker-reachable input (the Spec a build request carries) inside a
# non-distroless base, which is its own reason not to be left out either.
.PHONY: docker-images
docker-images: docker-build docker-build-ui docker-build-authd docker-build-uiproxy docker-build-provisiond docker-build-agent docker-build-updater docker-build-node-updates ## Build all eight images (controller, UI, authd, uiproxy, provisiond, agent, updater, node-updates).

.PHONY: sbom
sbom: syft docker-images ## Write a CycloneDX SBOM for each image to dist/.
	@mkdir -p dist
	@for pair in "controller:$(IMG)" "ui:$(IMG_UI)" "authd:$(IMG_AUTHD)" "uiproxy:$(IMG_UIPROXY)" "provisiond:$(IMG_PROVISIOND)" "agent:$(IMG_AGENT)" "updater:$(IMG_UPDATER)" "node-updates:$(IMG_NODE_UPDATES)"; do \
		name="$${pair%%:*}"; image="$${pair#*:}"; \
		echo "SBOM for $${name} ($${image})"; \
		"$(SYFT)" scan "$(CONTAINER_TOOL):$${image}" -o cyclonedx-json="dist/sbom-$${name}.cyclonedx.json"; \
	done

# Trivy runs from its own image rather than through go-install-tool like every
# other tool here. Not a style lapse: `go install` of trivy does not build on
# this module's Go toolchain — it reaches encoding/json/v2, which is behind a
# build constraint — so there is no pinned-source install to use. The official
# image is the upstream-supported distribution, and it is what the CI action
# runs too. The docker socket is mounted because the images being scanned live
# in the local daemon, not a registry.
#
# Same severities, same .trivyignore and the same blocking --exit-code 1 as the
# scan job in .github/workflows/build.yml, so a finding that fails CI fails
# here first. Divergence between the two would make this target worse than
# useless: it would say "clean" about a build CI is about to reject.
.PHONY: scan
scan: docker-images ## Scan all eight images for CRITICAL/HIGH vulnerabilities (fails on anything outside .trivyignore).
	@for pair in "controller:$(IMG)" "ui:$(IMG_UI)" "authd:$(IMG_AUTHD)" "uiproxy:$(IMG_UIPROXY)" "provisiond:$(IMG_PROVISIOND)" "agent:$(IMG_AGENT)" "updater:$(IMG_UPDATER)" "node-updates:$(IMG_NODE_UPDATES)"; do \
		name="$${pair%%:*}"; image="$${pair#*:}"; \
		echo "=== $${name} ($${image}) ==="; \
		$(CONTAINER_TOOL) run --rm \
			-v /var/run/docker.sock:/var/run/docker.sock \
			-v "$(PWD)/.trivyignore:/.trivyignore:ro" \
			-e TRIVY_IGNOREFILE=/.trivyignore \
			ghcr.io/aquasecurity/trivy:$(TRIVY_VERSION_BARE) \
			image --severity CRITICAL,HIGH --ignore-unfixed --exit-code 1 "$${image}"; \
	done

##@ Deployment

ifndef ignore-not-found
  ignore-not-found = false
endif

.PHONY: install
install: manifests kustomize ## Install CRDs into the K8s cluster specified in ~/.kube/config.
	@out="$$( "$(KUSTOMIZE)" build config/crd 2>/dev/null || true )"; \
	if [ -n "$$out" ]; then echo "$$out" | "$(KUBECTL)" apply -f -; else echo "No CRDs to install; skipping."; fi

.PHONY: uninstall
uninstall: manifests kustomize ## Uninstall CRDs from the K8s cluster specified in ~/.kube/config. Call with ignore-not-found=true to ignore resource not found errors during deletion.
	@out="$$( "$(KUSTOMIZE)" build config/crd 2>/dev/null || true )"; \
	if [ -n "$$out" ]; then echo "$$out" | "$(KUBECTL)" delete --ignore-not-found=$(ignore-not-found) -f -; else echo "No CRDs to delete; skipping."; fi

# `deploy` renders config/default, which grants the manager no Secret access
# outside frame-system: on a cluster with FrameMachines or FrameServices in
# other namespaces it silently cuts their credentials (BMC polling, power
# control, API keys). So it refuses unless asked for explicitly with
# DEPLOY_DEFAULT=1 — what the e2e suite (a kind cluster with none of those)
# does. A real cluster deploys its overlay: `make deploy-production`.
# Refusing costs one variable in two e2e call sites; warning instead would
# be one line in a scroll of `kubectl apply` output.
.PHONY: deploy
deploy: manifests kustomize ## Deploy config/default (dev/e2e only: DEPLOY_DEFAULT=1). Real clusters: make deploy-production.
	@[ "$(DEPLOY_DEFAULT)" = "1" ] || { echo "make deploy renders config/default, which binds the manager to no Secret outside frame-system (BMC credentials, FrameService keys would go Forbidden). For a real cluster: make deploy-production IMG=... ; for a throwaway dev/e2e cluster: make deploy DEPLOY_DEFAULT=1 IMG=..." >&2; exit 1; }
	KUSTOMIZE="$(KUSTOMIZE)" ./hack/render-overlay.sh default "$(IMG)" | "$(KUBECTL)" apply -f -

.PHONY: undeploy
undeploy: kustomize ## Undeploy config/default (dev/e2e). Call with ignore-not-found=true to ignore resource not found errors during deletion.
	KUSTOMIZE="$(KUSTOMIZE)" ./hack/render-overlay.sh default undeploy.invalid/frame:unused | "$(KUBECTL)" delete --ignore-not-found=$(ignore-not-found) -f -

# The recommended install (config/overlays/production): config/default
# + the manager's per-namespace Secret access, frame-provisiond included
# (the overlay documents how to leave it out). IMG and IMG_PROVISIOND are
# required and never a placeholder or :latest: the overlay carries no image
# (no registry address is written into this repository), and
# hack/render-overlay.sh sets both in a mktemp copy.
.PHONY: deploy-production
deploy-production: manifests kustomize ## Deploy config/overlays/production. IMG=<registry>/frame-controller:<tag> and IMG_PROVISIOND=<registry>/frame-provisiond:<tag> required.
	@case "$(IMG)" in ""|controller:latest|example.com/*|*:latest) echo "deploy-production: IMG=<registry>/frame-controller:<tag> required, not '$(IMG)'" >&2; exit 1;; esac
	@case "$(IMG_PROVISIOND)" in ""|*:latest) echo "deploy-production: IMG_PROVISIOND=<registry>/frame-provisiond:<tag> required, not '$(IMG_PROVISIOND)'" >&2; exit 1;; esac
	KUSTOMIZE="$(KUSTOMIZE)" ./hack/render-overlay.sh overlays/production "$(IMG)" "$(IMG_PROVISIOND)" | "$(KUBECTL)" apply -f -

.PHONY: diff-production
diff-production: kustomize ## Show what deploy-production would change (kubectl diff: read only). IMG and IMG_PROVISIOND required.
	@case "$(IMG)" in ""|controller:latest|example.com/*|*:latest) echo "diff-production: IMG=<registry>/frame-controller:<tag> required, not '$(IMG)'" >&2; exit 1;; esac
	@case "$(IMG_PROVISIOND)" in ""|*:latest) echo "diff-production: IMG_PROVISIOND=<registry>/frame-provisiond:<tag> required, not '$(IMG_PROVISIOND)'" >&2; exit 1;; esac
	KUSTOMIZE="$(KUSTOMIZE)" ./hack/render-overlay.sh overlays/production "$(IMG)" "$(IMG_PROVISIOND)" | "$(KUBECTL)" diff -f -

.PHONY: undeploy-production
undeploy-production: kustomize ## Remove config/overlays/production. Call with ignore-not-found=true to ignore missing resources.
	KUSTOMIZE="$(KUSTOMIZE)" ./hack/render-overlay.sh overlays/production undeploy.invalid/frame:unused | "$(KUBECTL)" delete --ignore-not-found=$(ignore-not-found) -f -

##@ Helm

HELM ?= helm
CHART_DIR := charts/hearthrack
CRD_SRC_DIR := config/crd/bases
CRD_DST_DIR := $(CHART_DIR)/files/crds
# image.repository has no real default (see charts/hearthrack/values.yaml) and the
# Deployment template `required`s it, so render-only checks (helm lint,
# helm template in hack/helm-parity.sh) need a stand-in value to get past
# that guard. Not a real image, never used to actually run anything.
CI_PLACEHOLDER_IMAGE := ci-placeholder.invalid/frame

.PHONY: helm-sync-crds
helm-sync-crds: ## Copy config/crd/bases/*.yaml into the Helm chart verbatim.
	@mkdir -p "$(CRD_DST_DIR)"
	@rm -f "$(CRD_DST_DIR)"/*.yaml
	@cp "$(CRD_SRC_DIR)"/*.yaml "$(CRD_DST_DIR)"/

.PHONY: helm-crds-check
helm-crds-check: ## Fail if the chart's CRD copies have drifted from config/crd/bases (including newly added ones).
	@$(MAKE) helm-sync-crds
	@drift="$$(git status --porcelain -- "$(CRD_DST_DIR)")"; \
	if [ -n "$$drift" ]; then \
		echo ""; \
		echo "Helm chart CRDs are stale relative to config/crd/bases:"; \
		echo "$$drift"; \
		echo "Run 'make manifests' (or 'make helm-sync-crds') and commit the result."; \
		exit 1; \
	fi
	@# `git diff` alone is blind to untracked (newly added) files; `git status
	@# --porcelain` catches additions, modifications and deletions alike.

.PHONY: helm-lint
helm-lint: ## Lint the Helm chart.
	"$(HELM)" lint "$(CHART_DIR)" --set image.repository=$(CI_PLACEHOLDER_IMAGE)

.PHONY: helm-parity
helm-parity: kustomize ## Diff `helm template` against `kustomize build config/default` to catch drift between the two install paths.
	KUSTOMIZE="$(KUSTOMIZE)" HELM="$(HELM)" CI_PLACEHOLDER_IMAGE="$(CI_PLACEHOLDER_IMAGE)" ./hack/helm-parity.sh

##@ Dependencies

## Location to install dependencies to
LOCALBIN ?= $(shell pwd)/bin
$(LOCALBIN):
	mkdir -p "$(LOCALBIN)"

## Tool Binaries
KUBECTL ?= kubectl
# Prefer a kind in ./bin, where every other tool this repo drives lives, and
# fall back to one on PATH. Without this `make test-e2e` fails on a checkout
# that has bin/kind but no kind installed system-wide, which is every developer
# machine set up by following docs/development.md.
KIND ?= $(shell test -x "$(LOCALBIN)/kind" && echo "$(LOCALBIN)/kind" || echo kind)
KUSTOMIZE ?= $(LOCALBIN)/kustomize
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen
ENVTEST ?= $(LOCALBIN)/setup-envtest
GOLANGCI_LINT = $(LOCALBIN)/golangci-lint
GOVULNCHECK ?= $(LOCALBIN)/govulncheck
SYFT ?= $(LOCALBIN)/syft

## Tool Versions
KUSTOMIZE_VERSION ?= v5.8.1
CONTROLLER_TOOLS_VERSION ?= v0.20.1

#ENVTEST_VERSION is the version of controller-runtime release branch to fetch the envtest setup script (i.e. release-0.20)
ENVTEST_VERSION ?= $(shell v='$(call gomodver,sigs.k8s.io/controller-runtime)'; \
  [ -n "$$v" ] || { echo "Set ENVTEST_VERSION manually (controller-runtime replace has no tag)" >&2; exit 1; }; \
  printf '%s\n' "$$v" | sed -E 's/^v?([0-9]+)\.([0-9]+).*/release-\1.\2/')

#ENVTEST_K8S_VERSION is the version of Kubernetes to use for setting up ENVTEST binaries (i.e. 1.31)
ENVTEST_K8S_VERSION ?= $(shell v='$(call gomodver,k8s.io/api)'; \
  [ -n "$$v" ] || { echo "Set ENVTEST_K8S_VERSION manually (k8s.io/api replace has no tag)" >&2; exit 1; }; \
  printf '%s\n' "$$v" | sed -E 's/^v?[0-9]+\.([0-9]+).*/1.\1/')

GOLANGCI_LINT_VERSION ?= v2.11.4
# Security tooling. Pinned like every other tool here, and installed through
# go-install-tool so they go through the Go module checksum database rather
# than a curl-pipe-sh.
GOVULNCHECK_VERSION ?= v1.6.0
SYFT_VERSION ?= v1.50.0
# Trivy's published image tags carry no leading "v"; see the scan target for
# why trivy is not installed from source like the others.
TRIVY_VERSION_BARE ?= 0.73.0
.PHONY: kustomize
kustomize: $(KUSTOMIZE) ## Download kustomize locally if necessary.
$(KUSTOMIZE): $(LOCALBIN)
	$(call go-install-tool,$(KUSTOMIZE),sigs.k8s.io/kustomize/kustomize/v5,$(KUSTOMIZE_VERSION))

.PHONY: controller-gen
controller-gen: $(CONTROLLER_GEN) ## Download controller-gen locally if necessary.
$(CONTROLLER_GEN): $(LOCALBIN)
	$(call go-install-tool,$(CONTROLLER_GEN),sigs.k8s.io/controller-tools/cmd/controller-gen,$(CONTROLLER_TOOLS_VERSION))

.PHONY: setup-envtest
setup-envtest: envtest ## Download the binaries required for ENVTEST in the local bin directory.
	@echo "Setting up envtest binaries for Kubernetes version $(ENVTEST_K8S_VERSION)..."
	@"$(ENVTEST)" use $(ENVTEST_K8S_VERSION) --bin-dir "$(LOCALBIN)" -p path || { \
		echo "Error: Failed to set up envtest binaries for version $(ENVTEST_K8S_VERSION)."; \
		exit 1; \
	}

.PHONY: envtest
envtest: $(ENVTEST) ## Download setup-envtest locally if necessary.
$(ENVTEST): $(LOCALBIN)
	$(call go-install-tool,$(ENVTEST),sigs.k8s.io/controller-runtime/tools/setup-envtest,$(ENVTEST_VERSION))

.PHONY: govulncheck
govulncheck: $(GOVULNCHECK) ## Download govulncheck locally if necessary.
$(GOVULNCHECK): $(LOCALBIN)
	$(call go-install-tool,$(GOVULNCHECK),golang.org/x/vuln/cmd/govulncheck,$(GOVULNCHECK_VERSION))

.PHONY: syft
syft: $(SYFT) ## Download syft locally if necessary.
$(SYFT): $(LOCALBIN)
	$(call go-install-tool,$(SYFT),github.com/anchore/syft/cmd/syft,$(SYFT_VERSION))

.PHONY: golangci-lint
golangci-lint: $(GOLANGCI_LINT) ## Download golangci-lint locally if necessary.
$(GOLANGCI_LINT): $(LOCALBIN)
	$(call go-install-tool,$(GOLANGCI_LINT),github.com/golangci/golangci-lint/v2/cmd/golangci-lint,$(GOLANGCI_LINT_VERSION))
	@test -f .custom-gcl.yml && { \
		echo "Building custom golangci-lint with plugins..." && \
		$(GOLANGCI_LINT) custom --destination $(LOCALBIN) --name golangci-lint-custom && \
		mv -f $(LOCALBIN)/golangci-lint-custom $(GOLANGCI_LINT); \
	} || true

# go-install-tool will 'go install' any package with custom target and name of binary, if it doesn't exist
# $1 - target path with name of binary
# $2 - package url which can be installed
# $3 - specific version of package
define go-install-tool
@[ -f "$(1)-$(3)" ] && [ "$$(readlink -- "$(1)" 2>/dev/null)" = "$(1)-$(3)" ] || { \
set -e; \
package=$(2)@$(3) ;\
echo "Downloading $${package}" ;\
rm -f "$(1)" ;\
GOBIN="$(LOCALBIN)" go install $${package} ;\
mv "$(LOCALBIN)/$$(basename "$(1)")" "$(1)-$(3)" ;\
} ;\
ln -sf "$$(realpath "$(1)-$(3)")" "$(1)"
endef

define gomodver
$(shell go list -m -f '{{if .Replace}}{{.Replace.Version}}{{else}}{{.Version}}{{end}}' $(1) 2>/dev/null)
endef
