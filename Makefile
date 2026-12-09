VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
PKG     := github.com/Disdemon/Slipway/internal/version
LDFLAGS := -s -w -X $(PKG).Version=$(VERSION) -X $(PKG).Commit=$(COMMIT) -X $(PKG).Date=$(DATE)

.PHONY: build test vet fmt proto web dev-db clean

build: ## Build slipd, slip-agent and slip into ./bin
	go build -ldflags "$(LDFLAGS)" -o bin/ ./cmd/...

test:
	go test -race ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

proto: ## Lint the .proto files and regenerate gen/go
	go tool -modfile=tools/go.mod buf lint
	go tool -modfile=tools/go.mod buf generate

web:
	cd web && pnpm install && pnpm build

dev-db: ## Start a local Postgres for slipd
	docker compose -f deploy/dev/compose.yaml up -d

clean:
	rm -rf bin dist web/dist
