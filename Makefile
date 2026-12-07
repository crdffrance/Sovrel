.PHONY: test build release

test:
	go test ./...

build:
	go build -trimpath -o bin/sovrel ./cmd/sovrel

release:
	mkdir -p dist/linux-amd64 dist/linux-arm64
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/linux-amd64/sovrel ./cmd/sovrel
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o dist/linux-arm64/sovrel ./cmd/sovrel
	cd dist && if command -v sha256sum >/dev/null; then sha256sum linux-amd64/sovrel linux-arm64/sovrel; else shasum -a 256 linux-amd64/sovrel linux-arm64/sovrel; fi > SHA256SUMS
