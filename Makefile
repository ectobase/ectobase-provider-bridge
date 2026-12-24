# Copyright ectobase contributors
# SPDX-License-Identifier: Apache-2.0

GO ?= go
LOCALBIN := $(CURDIR)/bin
ENVTEST_K8S_VERSION ?= 1.33.0
CHART := deploy/helm/ectobase-provider-bridge
# hack/test-chart.sh's arguments: the chart, a namespace, and the values in
# ci/ that the golden file is rendered with.
CHART_TEST := $(CHART) ectobase-bridge-system example

.PHONY: all
all: build

.PHONY: build
build: ## Build every package
	$(GO) build ./...

.PHONY: generate
generate: ## Generate the CRD (into the chart) and the deepcopy functions
	$(GO) tool controller-gen object:headerFile=hack/boilerplate.go.txt paths=./api/... crd:crdVersions=v1 output:crd:dir=$(CHART)/crds

.PHONY: fmt
fmt: ## Format the sources
	golangci-lint fmt ./...

.PHONY: lint
lint: ## Run golangci-lint, the VM test's sources included
	golangci-lint run ./...
	golangci-lint run --build-tags vmtest ./...

.PHONY: tidy
tidy: ## Tidy go.mod (never prompts for git credentials)
	GOWORK=off GIT_TERMINAL_PROMPT=0 $(GO) mod tidy

.PHONY: envtest-assets
envtest-assets: ## Download envtest's kube-apiserver and etcd into bin/k8s and print their directory
	@$(GO) tool setup-envtest use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN) -p path

.PHONY: test
test: ## Run every test but the VM's: no root, no kernel devices
	KUBEBUILDER_ASSETS="$$($(MAKE) -s envtest-assets)" $(GO) test -timeout 15m ./... $(testargs)

# The node agent against real bridges and taps, only ever inside a NixOS VM
# (nix/vmtest). The driver keeps the VM's state in XDG_RUNTIME_DIR: a short,
# private one for each run.
VMTEST_BIN := $(LOCALBIN)/vmtest

.PHONY: test-vm
test-vm: ## Run the node agent's kernel tests in a NixOS VM (needs /dev/kvm, no root)
	mkdir -p $(VMTEST_BIN)
	CGO_ENABLED=0 $(GO) test -c -tags vmtest -o $(VMTEST_BIN)/node.test ./internal/node
	CGO_ENABLED=0 $(GO) build -o $(VMTEST_BIN)/ ./cmd/ectobase-bridge-node
	rt="$$(mktemp -d /tmp/vmt.XXXX)" && trap 'rm -rf "$$rt"' EXIT && \
		driver="$$(nix build --no-link --print-out-paths .#checks.x86_64-linux.vm-node.driver)" && \
		cd $(VMTEST_BIN) && XDG_RUNTIME_DIR="$$rt" "$$driver/bin/nixos-test-driver"

.PHONY: test-chart
test-chart: ## Lint, render and validate the chart, and compare its golden file
	SKIP_DEFAULTS=1 hack/test-chart.sh $(CHART_TEST)

.PHONY: chart-golden
chart-golden: ## Rewrite the chart's golden file (deploy/helm/testdata) from its render
	SKIP_DEFAULTS=1 UPDATE_GOLDEN=1 hack/test-chart.sh $(CHART_TEST)

.PHONY: vendor-hash
vendor-hash: ## Set nix/vendor-hash to the Go modules of go.mod and go.sum (after every change of them)
	hack/update-vendor-hash.sh ectobase-provider-bridge

IMAGES := ectobase-bridge-controller ectobase-bridge-node

.PHONY: images
images: ## Build every image with Nix and load it into Docker
	@set -e; for i in $(IMAGES); do docker load -i "$$(nix build --no-link --print-out-paths .#image-$$i)"; done

.PHONY: test-images
test-images: images ## Run each image's binary with --help
	@set -e; for i in $(IMAGES); do \
		ref="ghcr.io/ectobase/$$i:$$(nix eval --raw .#image-$$i.imageTag)"; \
		out="$$(docker run --rm "$$ref" --help 2>&1)" || { echo "$$ref --help failed: $$out"; exit 1; }; \
		test -n "$$out" || { echo "$$ref --help printed nothing"; exit 1; }; \
		echo "ok $$ref"; \
	done

.PHONY: bump-core
bump-core: ## Require core and its ERI module at REV, a pushed core commit: go.mod, go.sum and nix/vendor-hash
	@test -n "$(REV)" || { echo "usage: make bump-core REV=<core commit>"; exit 2; }
	hack/bump-core.sh $(REV) ectobase-provider-bridge
