.PHONY: build test cover deps
SHELL=/bin/bash
export GOPRIVATE=github.com/xavier34s
export PATH:=deps:$(PATH)
export CGO_ENABLED:=1
BUILD_GOOS:=$(shell go env GOOS)
BUILD_GOARCH:=$(shell go env GOARCH)

ifeq ($(CGO_ENABLED), 0)
	TAGS:=-tags nographviz
else
	TAGS:=
endif

build:
	cd cmd/quarrydb-cli2 && GOOS=$(BUILD_GOOS) GOARCH=$(BUILD_GOARCH) go build -v $(TAGS) -o ../../bin/quarrydb-cli2
