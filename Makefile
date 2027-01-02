VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
PKG     := github.com/Disdemon/DokForge/internal/version
LDFLAGS := -s -w -X $(PKG).Version=$(VERSION) -X $(PKG).Commit=$(COMMIT) -X $(PKG).Date=$(DATE)

.PHONY: build test vet fmt proto web site site-cli dev-db clean

build: ## Build dokd, dok-agent and dok into ./bin (run make web first to embed the dashboard)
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

web: ## Build the dashboard into internal/webui/dist, which dokd embeds
	cd web && pnpm install && pnpm build

site: ## Build the website (landing page and docs) into site/dist
	cd site && pnpm install && pnpm build

site-cli: ## Regenerate the docs' CLI reference from dok's help text
	sh site/scripts/cli-reference.sh

dev-db: ## Start a local Postgres for dokd
	docker compose -f deploy/dev/compose.yaml up -d

clean:
	rm -rf bin dist internal/webui/dist/assets internal/webui/dist/index.html
