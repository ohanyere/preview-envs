export GOMAXPROCS := 2
.PHONY: build test lint fmt e2e run
build:
	go build -p 1 -o bin/manager ./cmd/manager
test:
	go test -race -p 1 ./...
lint:
	test -z "$$(gofmt -l api cmd internal tests)"
	go vet -p 1 ./...
	golangci-lint run ./...
fmt:
	gofmt -w api cmd internal tests
e2e:
	go test -p 1 -tags integration -timeout 30m -count=1 -v ./tests
run:
	go run ./cmd/manager
