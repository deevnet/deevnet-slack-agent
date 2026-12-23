VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
BUILT   ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

NAME := deevnet-slack-agent
# The programs a release carries: the agent, and the session broker (ADR-0060).
BINS := deevnet-slack-agent deevnet-session-broker
ARCH := amd64

# The Builder's artifact tree, where the builder role finds the release.
ARTIFACTS_ROOT ?= /srv/deevnet-http
STAGE_DIR      := $(ARTIFACTS_ROOT)/binaries/$(NAME)
REPO           := deevnet/$(NAME)
# Downloads are throttled, as the image factory's are (INC-0005).
UPSTREAM_RATE  ?= 1500K

LDFLAGS := -s -w \
  -X github.com/deevnet/$(NAME)/internal/version.Version=$(VERSION) \
  -X github.com/deevnet/$(NAME)/internal/version.Commit=$(COMMIT) \
  -X github.com/deevnet/$(NAME)/internal/version.Built=$(BUILT)

.PHONY: default help test vet build dist stage clean

default: help

help:
	@echo "$(NAME)"
	@echo ""
	@echo "  test   go test ./..."
	@echo "  vet    go vet ./..."
	@echo "  build  static linux/$(ARCH) binaries in bin/: $(BINS)"
	@echo "  dist   the release files in dist/: each binary and its sha256 (CI runs this on a tag)"
	@echo "  stage  on the Builder: fetch release VERSION from GitHub, check it, and"
	@echo "         install it under $(STAGE_DIR) (sudo)"
	@echo ""
	@echo "VERSION=$(VERSION)"

test:
	go test ./...

vet:
	go vet ./...

build:
	@set -e; for b in $(BINS); do \
	  CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$$b ./cmd/$$b; \
	done

dist: build
	@case "$(VERSION)" in *-dirty|dev) echo "refusing to package VERSION=$(VERSION); commit and tag first" >&2; exit 1;; esac
	mkdir -p dist
	@set -e; for b in $(BINS); do \
	  f=$$b-$(VERSION)-linux-$(ARCH); cp bin/$$b dist/$$f; (cd dist && sha256sum $$f > $$f.sha256 && cat $$f.sha256); \
	done

# The Builder never builds what it deploys: it fetches the release CI built,
# checks the checksum CI published, and stages both.
stage:
	@case "$(VERSION)" in v[0-9]*.[0-9]*.[0-9]*) ;; *) echo "VERSION must be a release tag, such as v0.1.0: got $(VERSION)" >&2; exit 1;; esac
	@set -e; TMP=$$(mktemp -d); trap 'rm -rf "$$TMP"' EXIT; \
	  URL=https://github.com/$(REPO)/releases/download/$(VERSION); \
	  sudo install -d -o nginx -g nginx -m 0755 $(STAGE_DIR); \
	  for b in $(BINS); do \
	    f=$$b-$(VERSION)-linux-$(ARCH); \
	    curl -fsSL --limit-rate $(UPSTREAM_RATE) -o "$$TMP/$$f" "$$URL/$$f"; \
	    curl -fsSL -o "$$TMP/$$f.sha256" "$$URL/$$f.sha256"; \
	    (cd "$$TMP" && sha256sum -c $$f.sha256); \
	    sudo install -o nginx -g nginx -m 0644 "$$TMP/$$f" $(STAGE_DIR)/$$f; \
	    sudo install -o nginx -g nginx -m 0644 "$$TMP/$$f.sha256" $(STAGE_DIR)/$$f.sha256; \
	    echo "staged $(STAGE_DIR)/$$f"; \
	  done

clean:
	rm -rf bin dist
