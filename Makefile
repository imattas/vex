.PHONY: test build check fmt runtime-test

test:
	go test ./...

build:
	go build -o bin/vex ./cmd/vex

check:
	go run ./cmd/vex check examples/sum.vx

fmt:
	test -z "$$(gofmt -l $$(find cmd compiler internal scripts tests -name '*.go' -type f))"

runtime-test: build
	bash tests/runtime/smoke-linux.sh bin/vex
