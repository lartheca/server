.PHONY: all check test go-test rust-test fmt run-engine run-api image proto

all: check

## check: format check, lint and tests for both sides
check: go-test rust-test

go-test:
	cd server-go && test -z "$$(gofmt -l .)" && go vet ./... && go test ./...

rust-test:
	cd stream-rust && cargo fmt --check && cargo clippy --all-targets -- -D warnings && cargo test

test: check

fmt:
	cd server-go && gofmt -w .
	cd stream-rust && cargo fmt

## run-engine / run-api: local development without Docker (two terminals)
SOCKET ?= /tmp/lartheca-engine.sock

run-engine:
	cd stream-rust && LARTHECA_ENGINE_SOCKET=$(SOCKET) cargo run

run-api:
	cd server-go && LARTHECA_ENGINE_SOCKET=$(SOCKET) LARTHECA_HTTP_ADDR=127.0.0.1:7700 go run ./cmd/lartheca

image:
	docker build -t lartheca/server:dev .

## proto: generate the Go gRPC client for the engine contract.
## Needs protoc, protoc-gen-go and protoc-gen-go-grpc on PATH.
proto:
	protoc -I contracts/protobuf \
	  --go_out=server-go --go_opt=module=github.com/lartheca/server/server-go \
	  --go-grpc_out=server-go --go-grpc_opt=module=github.com/lartheca/server/server-go \
	  contracts/protobuf/lartheca/engine/v1/engine.proto
