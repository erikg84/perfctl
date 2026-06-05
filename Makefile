BINARY     := perfctl
INSTALL_DIR := $(HOME)/.local/bin
CMD_DIR    := ./cmd/perfctl
PKG_DIR    := ./pkg/perfctl

.PHONY: build install test clean tidy

## build: compile the perfctl binary to ./bin/perfctl
build:
	@mkdir -p bin
	cd $(CMD_DIR) && go build -o ../../bin/$(BINARY) .
	@echo "Built: bin/$(BINARY)"

## install: build and install to ~/.local/bin
install: build
	@mkdir -p $(INSTALL_DIR)
	cp bin/$(BINARY) $(INSTALL_DIR)/$(BINARY)
	@echo "Installed: $(INSTALL_DIR)/$(BINARY)"

## test: run all tests across both modules
test:
	cd $(PKG_DIR) && go test ./...
	cd $(CMD_DIR) && go test ./...

## tidy: tidy go.mod files in both modules
tidy:
	cd $(PKG_DIR) && go mod tidy
	cd $(CMD_DIR) && go mod tidy

## clean: remove build artifacts
clean:
	rm -rf bin/
	@echo "Cleaned."

## help: show this help
help:
	@grep -E '^##' Makefile | sed 's/^## //'
