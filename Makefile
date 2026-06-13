VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "v0.1.0-dev")
LDFLAGS := -X github.com/ajeetraina/kubezilla/internal/version.Version=$(VERSION)
BIN := bin/kubezilla

.PHONY: all
all: tidy build test ## tidy, build and test

.PHONY: tidy
tidy: ## resolve dependencies
	go mod tidy

.PHONY: build
build: ## build the kubezilla binary
	@mkdir -p bin
	go build -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/kubezilla

.PHONY: install
install: ## go install the CLI
	go install -ldflags "$(LDFLAGS)" ./cmd/kubezilla

.PHONY: test
test: ## run unit tests
	go test ./... -count=1

.PHONY: vet
vet: ## run go vet
	go vet ./...

.PHONY: lint
lint: ## run golangci-lint (if installed)
	@command -v golangci-lint >/dev/null 2>&1 && golangci-lint run || echo "golangci-lint not installed, skipping"

.PHONY: fmt
fmt: ## format the code
	gofmt -s -w .

.PHONY: run
run: build ## build and run analyze against current kubecontext
	$(BIN) analyze

.PHONY: demo
demo: build ## spin up a broken workload in kind and watch KubeZilla fix it
	$(BIN) demo

.PHONY: docker
docker: ## build the container image
	docker build -t ghcr.io/ajeetraina/kubezilla:$(VERSION) .

.PHONY: help
help: ## show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-12s\033[0m %s\n", $$1, $$2}'

.DEFAULT_GOAL := help
