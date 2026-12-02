# Makefile for AI Codebase Brain

BINARY  := ai-codebase-brain
PKG     := ./cmd/ai-codebase-brain
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all build test race vet check clean install windows macos linux

all: windows macos linux

## build: build for the current platform
build:
	go build -ldflags="$(LDFLAGS)" -o $(BINARY) $(PKG)

## test: run all tests
test:
	go test ./...

## race: run all tests with the race detector
race:
	go test -race ./...

## vet: run go vet
vet:
	go vet ./...

## check: everything CI runs
check: vet test race

## install: install into $GOBIN (or $GOPATH/bin)
install:
	go install -ldflags="$(LDFLAGS)" $(PKG)

windows:
	GOOS=windows GOARCH=amd64 go build -ldflags="$(LDFLAGS)" -o dist/$(BINARY)-$(VERSION)-windows-amd64.exe $(PKG)
	GOOS=windows GOARCH=arm64 go build -ldflags="$(LDFLAGS)" -o dist/$(BINARY)-$(VERSION)-windows-arm64.exe $(PKG)

macos:
	GOOS=darwin GOARCH=amd64 go build -ldflags="$(LDFLAGS)" -o dist/$(BINARY)-$(VERSION)-darwin-amd64 $(PKG)
	GOOS=darwin GOARCH=arm64 go build -ldflags="$(LDFLAGS)" -o dist/$(BINARY)-$(VERSION)-darwin-arm64 $(PKG)

linux:
	GOOS=linux GOARCH=amd64 go build -ldflags="$(LDFLAGS)" -o dist/$(BINARY)-$(VERSION)-linux-amd64 $(PKG)
	GOOS=linux GOARCH=arm64 go build -ldflags="$(LDFLAGS)" -o dist/$(BINARY)-$(VERSION)-linux-arm64 $(PKG)

clean:
	rm -rf dist/ $(BINARY) $(BINARY).exe
