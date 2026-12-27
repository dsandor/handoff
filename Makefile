.PHONY: build install test docker
VERSION := $(shell python3 -c 'import json;print(json.load(open("plugin/.claude-plugin/plugin.json"))["version"])')
LDFLAGS := -X main.version=$(VERSION)
build:
	go build -ldflags "$(LDFLAGS)" -o bin/handoff ./cmd/handoff
install:
	go install -ldflags "$(LDFLAGS)" ./cmd/handoff
test:
	test -z "$$(gofmt -l .)" && go vet ./... && go test -race ./... && python3 -m unittest discover -s plugin/tests
docker:
	docker build --build-arg VERSION=$(VERSION) -t handoff:latest -t ghcr.io/dsandor/handoff:$(VERSION) .
