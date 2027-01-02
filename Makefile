# Go rejects this repo's calendar tags as module versions, so the version is passed in explicitly.
# The leading v is dropped to match goreleaser's {{ .Version }}.
VERSION ?= $(patsubst v%,%,$(shell git describe --tags --always --dirty))

generate-proto:
	protoc -I./samples --go_out=./samples --go_opt=paths=source_relative ./samples/data/v1/data.proto

imports:
	goimports -w -l -local github.com/ripta/rt .

install: hyper

install-protoc:
	go install -v google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12

hyper:
	go install -v -ldflags "-X 'github.com/ripta/rt/pkg/version.Version=$(VERSION)'" ./hypercmd/rt

fast-test:
	go test -v -tags skipnative ./...

test:
	go test -v ./...

samples:
	echo ABCDEFGHIJKLMNOPQRSTUVWXYZ abcdefghijklmnopqrstuvwxyz 0123456789 | go run ./cmd/uni map -a > samples/uni.txt

lint:
	go vet ./...

update-schema:
	go test ./pkg/cg/approvecmd -run TestCommittedSchema -update

.PHONY: generate-proto imports install install-protoc hyper fast-test test samples lint update-schema
