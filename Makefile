SHELL := /bin/bash
VERSION ?= dev
ARCH ?= $(shell go env GOARCH)
IMAGE ?= borelace:dev
GOFLAGS := -trimpath -buildvcs=false

.PHONY: build test check image lint-chart artifacts e2e
build:
	mkdir -p bin
	CGO_ENABLED=0 go build $(GOFLAGS) -ldflags="-s -w -X main.version=$(VERSION)" -o bin/borelace ./cmd/borelace

test:
	go test -race -count=1 -timeout=2m ./...

check: lint-chart
	test -z "$$(gofmt -l api cmd examples internal)"
	go mod verify
	go vet ./...
	go test -count=1 ./...

lint-chart:
	helm lint charts/borelace --set domain=tunnels.example.com
	helm template borelace charts/borelace --set domain=tunnels.example.com --set ingress.enabled=true,ingress.className=example,ingress.tlsSecret=wildcard >/dev/null
	helm template borelace charts/borelace --set domain=tunnels.example.com,join.tokenSecret=borelace-join | grep -q -- --join-tokens=/etc/borelace/join

image:
	mkdir -p dist
	GOOS=linux GOARCH=$(ARCH) CGO_ENABLED=0 go build $(GOFLAGS) -ldflags="-s -w" -o dist/operator-linux-$(ARCH) ./cmd/operator
	GOOS=linux GOARCH=$(ARCH) CGO_ENABLED=0 go build $(GOFLAGS) -ldflags="-s -w -X main.version=$(VERSION)" -o dist/borelace-linux-$(ARCH) ./cmd/borelace
	docker build --platform linux/$(ARCH) -t $(IMAGE) .

artifacts:
	bash hack/artifacts.sh "$(VERSION)"

e2e: build
	bash hack/e2e.sh
