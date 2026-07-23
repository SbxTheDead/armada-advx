# Armada — build and cross-compile the personal daemon.
# Requires Go 1.26+. No external tooling, no third-party dependencies.

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
BINDIR  := bin

.PHONY: all build arm64 install test vet cover clean

all: build

# Build the single armada binary for this machine.
build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(BINDIR)/armada ./cmd/armada

# Cross-compile for the Orange Pi 3B (and any other ARM64 Linux board). Pure Go,
# so this works from macOS/Windows/Linux with no cross toolchain. Copy the result
# to the board and run deploy/install.sh there.
arm64:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 \
		go build -trimpath -ldflags "$(LDFLAGS)" -o $(BINDIR)/armada-linux-arm64 ./cmd/armada
	@echo "built $(BINDIR)/armada-linux-arm64 — scp it to the Pi, then run deploy/install.sh"

# Install the locally-built binary + boot service on this machine (Linux).
install: build
	sudo install -m0755 $(BINDIR)/armada /usr/local/bin/armada
	@echo "installed /usr/local/bin/armada — run deploy/install.sh to enable the boot service"

test:
	go test ./...

vet:
	go vet ./...

cover:
	go test -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out | tail -1

clean:
	rm -rf $(BINDIR) coverage.out
