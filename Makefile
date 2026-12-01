BINARY := bosun

.PHONY: build test lint fmt install release clean

build:
	go build -o $(BINARY) ./cmd/bosun

test:
	go test ./... -count=1 -race

lint:
	golangci-lint run ./...
	go mod tidy -diff

fmt:
	golangci-lint fmt ./...

install: build
	mkdir -p $(HOME)/bin
	install -m 0755 $(BINARY) $(HOME)/bin/$(BINARY)

# Builds ./bosun for this machine with the same settings as a tagged release
# (.goreleaser.yaml), stamped with a snapshot of the nearest tag's version.
release:
	goreleaser build --snapshot --clean --single-target --output $(BINARY)

clean:
	rm -rf $(BINARY) dist
