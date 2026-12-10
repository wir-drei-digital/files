.PHONY: build build-proxyonly test check cross proxyonly-deps fmt secrets

MODULE  := github.com/wir-drei-digital/files
VERSION ?= dev
LDFLAGS := -s -w -X $(MODULE)/internal/cli.Version=$(VERSION)

export CGO_ENABLED=0

build:
	go build -ldflags "$(LDFLAGS)" -o bin/files ./cmd/files

build-proxyonly:
	go build -tags proxyonly -ldflags "$(LDFLAGS)" -o bin/files-proxyonly ./cmd/files

test:
	go test ./...
	go test -tags proxyonly ./...

cross:
	GOOS=linux   GOARCH=amd64 go build -o /dev/null ./cmd/files
	GOOS=linux   GOARCH=arm64 go build -o /dev/null ./cmd/files
	GOOS=darwin  GOARCH=amd64 go build -o /dev/null ./cmd/files
	GOOS=darwin  GOARCH=arm64 go build -o /dev/null ./cmd/files
	GOOS=windows GOARCH=amd64 go build -o /dev/null ./cmd/files
	GOOS=linux   GOARCH=amd64 go build -tags proxyonly -o /dev/null ./cmd/files
	GOOS=linux   GOARCH=arm64 go build -tags proxyonly -o /dev/null ./cmd/files

# The proxyonly build must not link a keychain, MSAL or sign-in code.
proxyonly-deps:
	@if go list -deps -tags proxyonly ./cmd/files | grep -E 'microsoft-authentication-library|go-keyring|internal/(auth|store)$$'; then \
		echo "proxyonly build links sign-in code"; exit 1; \
	else echo "proxyonly-deps: ok"; fi

fmt:
	@out="$$(gofmt -l $$(git ls-files '*.go'))"; \
	if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; else echo "fmt: ok"; fi

secrets:
	@if command -v gitleaks >/dev/null 2>&1; then gitleaks detect --source . --no-banner --redact; \
	else echo "secrets: gitleaks not installed, skipped (CI runs it)"; fi

check:
	$(MAKE) fmt
	go vet ./...
	go vet -tags proxyonly ./...
	go run honnef.co/go/tools/cmd/staticcheck@latest ./...
	go run honnef.co/go/tools/cmd/staticcheck@latest -tags proxyonly ./...
	$(MAKE) test
	$(MAKE) proxyonly-deps
	$(MAKE) cross
	$(MAKE) secrets
