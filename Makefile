.PHONY: build verify test

build:
	go build -trimpath -buildvcs=false -o bin/pluto ./cmd/pluto

test:
	go test -race -count=1 ./...

verify:
	@test -z "$$(gofmt -l .)" || { gofmt -l .; exit 1; }
	go mod tidy -diff
	go mod verify
	go vet ./...
	$(MAKE) test
	go run -buildvcs=false ./cmd/pluto check -c examples/pluto.yaml
