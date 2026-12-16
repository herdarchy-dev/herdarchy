.PHONY: check fmt-check vet test build fmt

# check runs every check that CI runs.
check: fmt-check vet test

fmt-check:
	@unformatted="$$(gofmt -l .)"; \
	if [ -n "$$unformatted" ]; then echo "gofmt needed:"; echo "$$unformatted"; exit 1; fi

vet:
	go vet ./...

test:
	go test -race ./...

build:
	go build -o bin/herdarchy ./cmd/herdarchy

fmt:
	gofmt -w .
