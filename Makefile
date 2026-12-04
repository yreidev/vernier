.PHONY: gen check-spec vet-go test-go test-web test-actions build-web build check

GOFLAGS ?= -p=4

VERSION ?= $(shell sed -n 's/.*DefaultVersion[[:space:]]*=[[:space:]]*"\([^"]*\)".*/\1/p' internal/release/version.go 2>/dev/null | head -n 1)
ifeq ($(strip $(VERSION)),)
VERSION := $(shell sed -n 's/^var[[:space:]][[:space:]]*version[[:space:]]*=[[:space:]]*"\([^"]*\)".*/\1/p' cmd/vernier/main.go 2>/dev/null | head -n 1)
endif
ifeq ($(strip $(VERSION)),)
VERSION := 0.1.0
endif

REPO_SLUG ?= yreidev/vernier
LDFLAGS := -s -w -X main.version=$(VERSION)
ifneq ($(strip $(REPO_SLUG)),)
LDFLAGS += -X main.repoSlug=$(REPO_SLUG)
endif

gen:
	GOFLAGS=$(GOFLAGS) go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@latest -config internal/admin/gen/cfg.yaml docs/specs/openapi.yaml
	pnpm --dir web run generate:api

check-spec:
	@TMP_DIR=$$(mktemp -d "$${TMPDIR:-$$HOME/.cache/agent-tmp}/spec-check.XXXXXX"); \
	trap 'rm -rf "$$TMP_DIR"' EXIT; \
	cp internal/admin/gen/api.gen.go "$$TMP_DIR/api.gen.go"; \
	cp web/src/api/schema.d.ts "$$TMP_DIR/schema.d.ts"; \
	$(MAKE) gen; \
	diff -u "$$TMP_DIR/api.gen.go" internal/admin/gen/api.gen.go; \
	diff -u "$$TMP_DIR/schema.d.ts" web/src/api/schema.d.ts; \
	echo "Spec check passed: zero drift."

vet-go:
	GOFLAGS=$(GOFLAGS) go vet ./...

test-go:
	GOFLAGS=$(GOFLAGS) go test ./...

test-web:
	pnpm --dir web run typecheck
	pnpm --dir web run test

test-actions:
	bash -n .github/scripts/*.sh scripts/install-linux.sh
	node --test .github/scripts/*.test.mjs

build-web:
	pnpm --dir web run build
	rm -rf internal/webembed/dist/*
	cp -r web/dist/* internal/webembed/dist/
	touch internal/webembed/dist/.gitkeep

build: build-web
	mkdir -p bin
	GOFLAGS=$(GOFLAGS) go build -trimpath -buildvcs=false -ldflags "$(LDFLAGS)" -o bin/vernier ./cmd/vernier

check: check-spec vet-go test-actions test-go test-web
