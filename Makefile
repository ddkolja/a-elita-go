SHELL := /bin/bash
SHA ?= $(shell git rev-parse --short HEAD)

.PHONY: check lint test test-integration build run generate vuln fmt tidy

fmt:
	go fmt ./...

tidy:
	go mod tidy

lint:
	@test -z "$$(gofmt -l .)" || { echo "gofmt required:"; gofmt -l .; exit 1; }
	go vet ./...
	go tool staticcheck ./...
	go tool golangci-lint run ./...

vuln:
	go tool govulncheck ./...

test:
	go test -race ./...

test-integration:
	go test -race -tags integration ./...

build:
	mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o bin/a-elita-go-$(SHA) ./cmd/server
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o bin/a-elita-worker-$(SHA) ./cmd/worker
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o bin/a-elita-migrate-$(SHA) ./cmd/migrate
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o bin/a-elita-acct-$(SHA) ./cmd/acct

generate:
	go tool sqlc generate

check: lint test test-integration vuln
