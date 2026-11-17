# Image URL to use for building/pushing the operator image.
IMG ?= registry.opic-dev.ccoe.vip:18700/opic/3fs-operator:dev

# Tool versions match go.mod / CI.
CONTROLLER_TOOLS_VERSION ?= v0.23.0

LOCALBIN ?= $(shell pwd)/bin
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen

.PHONY: all
all: build

##@ Development

.PHONY: fmt
fmt: ## Run gofmt against the code.
	go fmt ./...

.PHONY: vet
vet: ## Run go vet against the code.
	go vet ./...

.PHONY: test
test: fmt vet ## Run unit tests.
	go test ./... -count=1

.PHONY: test-race
test-race: fmt vet ## Run unit tests with the race detector.
	go test ./... -count=1 -race

##@ Code generation

.PHONY: controller-gen
controller-gen: ## Download controller-gen locally if needed.
	@test -s $(CONTROLLER_GEN) || GOBIN=$(LOCALBIN) go install sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_TOOLS_VERSION)

.PHONY: generate
generate: controller-gen ## Generate DeepCopy implementations.
	$(CONTROLLER_GEN) object:headerFile="hack/boilerplate.go.txt" paths="./api/..."

.PHONY: manifests
manifests: controller-gen ## Generate CRDs and RBAC.
	$(CONTROLLER_GEN) crd paths="./api/..." output:crd:artifacts:config=config/crd/bases
	$(CONTROLLER_GEN) rbac:roleName=manager-role paths="./internal/controller/..." output:rbac:artifacts:config=config/rbac

##@ Build

.PHONY: build
build: generate manifests ## Build the manager binary.
	go build -o bin/manager ./cmd/manager

.PHONY: run
run: generate ## Run the manager against the current kubeconfig (out of cluster).
	go run ./cmd/manager --leader-elect=false

.PHONY: docker-build
docker-build: ## Build the operator image.
	docker build -t $(IMG) .

.PHONY: docker-push
docker-push: ## Push the operator image.
	docker push $(IMG)

##@ Deployment

.PHONY: install
install: manifests ## Install CRDs into the cluster.
	kubectl apply -k config/crd

.PHONY: uninstall
uninstall: ## Remove CRDs from the cluster (deletes all CRs).
	kubectl delete -k config/crd --ignore-not-found

.PHONY: deploy
deploy: manifests ## Deploy the operator (CRDs, RBAC, Deployment).
	kubectl apply -k config/default

.PHONY: undeploy
undeploy: ## Remove the operator, keeping CRDs.
	kubectl delete -k config/default --ignore-not-found

.PHONY: help
help: ## Show this help.
	@awk 'BEGIN {FS = ":.*##"} /^[a-zA-Z0-9_.-]+:.*?##/ {printf "\033[36m%-18s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)
