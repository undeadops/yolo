BIN  := bin
REPO := undeadops/yolo
PKG  := github.com/undeadops/yolo/internal/update

VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X $(PKG).Version=$(VERSION)

INSTALL_DIR ?= $(HOME)/.local/bin

.PHONY: build vet test clean install-src

build:
	go build -ldflags "$(LDFLAGS)" -o $(BIN)/yolo ./cmd/yolo

vet:
	go vet ./...

test:
	go test ./...

clean:
	rm -rf $(BIN) dist

# Build from source and install into INSTALL_DIR. Once a release exists,
# `yolo update` replaces this.
install-src: build
	@mkdir -p "$(INSTALL_DIR)"
	install -m 0755 $(BIN)/yolo "$(INSTALL_DIR)/"
	@echo "installed from source -> $(INSTALL_DIR)"
