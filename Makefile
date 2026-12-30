# Image `make docker-build` builds.
IMG ?= ghcr.io/ken501/proxmox-operator:dev
# Kubernetes version of the API server the tests run against.
ENVTEST_K8S_VERSION ?= 1.36
# Sets KUBEBUILDER_ASSETS to the directory of that API server, which is downloaded when
# needed. A failed download is tried again.
ENVTEST_ASSETS = for wait in 5 15 30 60 0; do \
		KUBEBUILDER_ASSETS="$$($(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN) -p path)" && break; \
		KUBEBUILDER_ASSETS=; sleep $$wait; \
	done; \
	[ -n "$$KUBEBUILDER_ASSETS" ] || { echo "The API server for the tests can't be downloaded; see the errors above."; exit 1; }; \
	export KUBEBUILDER_ASSETS

# Tools are installed into ./bin at these versions.
LOCALBIN ?= $(CURDIR)/bin
CONTROLLER_TOOLS_VERSION ?= v0.22.0
CRD_REF_DOCS_VERSION ?= v0.3.0
GOLANGCI_LINT_VERSION ?= v2.14.0
ENVTEST_VERSION ?= release-0.25
GOVULNCHECK_VERSION ?= v1.11.0

CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen
CRD_REF_DOCS ?= $(LOCALBIN)/crd-ref-docs
GOLANGCI_LINT ?= $(LOCALBIN)/golangci-lint
SETUP_ENVTEST ?= $(LOCALBIN)/setup-envtest

CHART := charts/proxmox-operator
GENERATED := api $(CHART)/crds docs/reference/api.md

.PHONY: all
all: generate build

.PHONY: help
help: ## Show this help.
	@awk 'BEGIN {FS = ":.*##"} /^[a-zA-Z_-]+:.*##/ {printf "  %-16s %s\n", $$1, $$2} /^##@/ {printf "\n%s\n", substr($$0, 5)}' $(MAKEFILE_LIST)

##@ Generate

.PHONY: generate
generate: controller-gen crd-ref-docs ## Generate the DeepCopy code, the CRDs and docs/reference/api.md.
	$(CONTROLLER_GEN) object paths="./api/..."
	$(CONTROLLER_GEN) crd paths="./api/..." output:crd:artifacts:config=$(CHART)/crds
	$(CRD_REF_DOCS) --source-path=./api --config=hack/crd-ref-docs.yaml --renderer=markdown --output-path=docs/reference/api.md

.PHONY: verify
verify: generate ## Fail when the generated files differ from what is committed.
	@if [ -n "$$(git status --porcelain -- $(GENERATED))" ]; then \
		git status --short -- $(GENERATED); git --no-pager diff -- $(GENERATED); \
		echo "Generated files are out of date: run 'make generate' and commit the result."; exit 1; \
	fi

##@ Develop

.PHONY: fmt
fmt: ## Format the code.
	go fmt ./...

.PHONY: lint
lint: golangci-lint ## Lint the code.
	$(GOLANGCI_LINT) run

.PHONY: vulncheck
vulncheck: ## Look for known vulnerabilities that the code is affected by.
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

.PHONY: website
website: ## Build the documentation website into website/build/site. Needs Python 3.11 or later.
	python3 -m venv $(LOCALBIN)/website
	$(LOCALBIN)/website/bin/pip install -q --require-hashes -r website/requirements.txt
	PATH="$(LOCALBIN)/website/bin:$$PATH" python3 website/build.py

.PHONY: test
test: setup-envtest ## Run the tests against a local API server.
	@$(ENVTEST_ASSETS); hack/test.sh

.PHONY: e2e
e2e: setup-envtest ## Run the end-to-end test against a real Proxmox (creates VMs; see docs/development.md).
	@$(ENVTEST_ASSETS); set -x; go test -tags e2e ./test/e2e/ -v -count=1 -timeout 180m

.PHONY: e2e-kind
e2e-kind: ## Run the HostConfig end-to-end test in kind (needs Docker, kind and Helm).
	test/kind/run.sh

.PHONY: build
build: ## Build the operator binary into ./bin.
	go build -o $(LOCALBIN)/manager ./cmd

.PHONY: run
run: ## Run the operator against the current kubeconfig; pass flags in ARGS (see docs/development.md).
	go run ./cmd $(ARGS)

.PHONY: docker-build
docker-build: ## Build the image.
	docker build -t $(IMG) .

.PHONY: helm-lint
helm-lint: ## Lint and render the Helm chart.
	helm lint $(CHART) --strict
	@helm dependency list $(CHART) | awk 'NR > 1 && NF && $$NF != "ok" { print; bad = 1 } END { exit bad }' || { echo "The archives in $(CHART)/charts don't match Chart.yaml: run 'make chart-dependencies' and commit the result."; exit 1; }
	helm template proxmox-operator $(CHART) --namespace proxmox-operator -f test/chart/sign-in.yaml > /dev/null
	helm template proxmox-operator $(CHART) --namespace proxmox-operator --set proxmox.url=https://pve.example.com:8006 --set proxmox.existingSecret=proxmox-credentials > /dev/null
	helm template proxmox-operator $(CHART) --namespace proxmox-operator --set proxmox.url=https://pve.example.com:8006 --set proxmox.existingSecret=proxmox-credentials --set metrics.serviceMonitor.enabled=true --set metrics.dashboard.enabled=true --set metrics.prometheusRule.enabled=true > /dev/null

.PHONY: chart-dependencies
chart-dependencies: ## Fetch the versions of the subcharts in Chart.yaml into the chart.
	HELM_REPOSITORY_CONFIG=$$(mktemp -u) helm dependency update $(CHART)

##@ Tools

$(LOCALBIN):
	mkdir -p $(LOCALBIN)

.PHONY: controller-gen
controller-gen: $(LOCALBIN) ## Install controller-gen.
	@test -x $(CONTROLLER_GEN) && $(CONTROLLER_GEN) --version | grep -q $(CONTROLLER_TOOLS_VERSION) || GOBIN=$(LOCALBIN) go install sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_TOOLS_VERSION)

.PHONY: crd-ref-docs
crd-ref-docs: $(LOCALBIN) ## Install crd-ref-docs.
	@test -x $(CRD_REF_DOCS) || GOBIN=$(LOCALBIN) go install github.com/elastic/crd-ref-docs@$(CRD_REF_DOCS_VERSION)

.PHONY: golangci-lint
golangci-lint: $(LOCALBIN) ## Install golangci-lint.
	@test -x $(GOLANGCI_LINT) && $(GOLANGCI_LINT) version | grep -q $(GOLANGCI_LINT_VERSION:v%=%) || GOBIN=$(LOCALBIN) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

.PHONY: setup-envtest
setup-envtest: $(LOCALBIN) ## Install setup-envtest.
	@test -x $(SETUP_ENVTEST) || GOBIN=$(LOCALBIN) go install sigs.k8s.io/controller-runtime/tools/setup-envtest@$(ENVTEST_VERSION)
