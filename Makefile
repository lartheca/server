.PHONY: all check test go-test rust-test fmt run-engine run-api run-native import-docker-native image proto video-hardware-test video-dynamic-hdr-test video-apple-test video-apple-selftest video-apple-hdr-selftest video-apple-hdr-load test-native-import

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
API_SOCKET ?= /tmp/lartheca-api.sock

run-engine:
	cd stream-rust && LARTHECA_ENGINE_SOCKET=$(SOCKET) LARTHECA_API_SOCKET=$(API_SOCKET) \
	  LARTHECA_CONFIG_DIR=$(CURDIR)/data/config cargo run

run-api:
	cd server-go && LARTHECA_ENGINE_SOCKET=$(SOCKET) LARTHECA_API_SOCKET=$(API_SOCKET) \
	  LARTHECA_HTTP_ADDR=127.0.0.1:7700 \
	  LARTHECA_CONFIG_DIR=$(CURDIR)/data/config LARTHECA_MIGRATIONS_DIR=$(CURDIR)/migrations \
	  go run ./cmd/lartheca

## run-native: build and supervise the existing two processes on macOS
run-native:
	bash scripts/run-native.sh

## import-docker-native: offline copy of the default Docker SQLite installation
import-docker-native:
	bash scripts/import-docker-native.sh

image:
	docker build -t lartheca/server:dev .

## proto: regenerate the Go gRPC client for the engine contract
## (server-go/internal/gen, committed). Needs protoc; installs the pinned
## plugins into GOBIN. Keep these versions in step with server-go/go.mod.
PROTOC_GEN_GO ?= v1.36.12
PROTOC_GEN_GO_GRPC ?= v1.6.1
GOBIN ?= $(shell go env GOPATH)/bin

proto:
	go install google.golang.org/protobuf/cmd/protoc-gen-go@$(PROTOC_GEN_GO)
	go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@$(PROTOC_GEN_GO_GRPC)
	protoc -I contracts/protobuf \
	  --plugin=protoc-gen-go=$(GOBIN)/protoc-gen-go \
	  --plugin=protoc-gen-go-grpc=$(GOBIN)/protoc-gen-go-grpc \
	  --go_out=server-go --go_opt=module=github.com/lartheca/server/server-go \
	  --go-grpc_out=server-go --go-grpc_opt=module=github.com/lartheca/server/server-go \
	  contracts/protobuf/lartheca/engine/v1/engine.proto

## Real GPU acceptance tests. Require explicit sample and backend; no fallback.
video-hardware-test:
	cd stream-rust && cargo test hardware_video_matrix -- --ignored --nocapture

video-dynamic-hdr-test:
	cd stream-rust && cargo test dynamic_hdr_video_smoke -- --ignored --nocapture

## Native Apple SDR decoding/encoding test (no software fallback).
video-apple-test:
	cd stream-rust && cargo test apple_video_matrix -- --ignored --nocapture

## Offline importer regression test, with a stub Docker inspection command.
test-native-import:
	bash scripts/test-native-import.sh

## Generate disposable SDR samples and run the Apple matrix for both inputs.
video-apple-selftest:
	bash scripts/test-apple-video.sh

## Generate 4K Main10 PQ/HLG samples and test native Apple HDR-to-SDR paths.
video-apple-hdr-selftest:
	bash scripts/test-apple-hdr.sh

## Measure concurrent native HDR sessions; default 1, 2 and 4, explicit max 8.
video-apple-hdr-load:
	bash scripts/test-apple-hdr-load.sh
