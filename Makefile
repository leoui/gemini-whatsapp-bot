.PHONY: build test audit web
build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/wabot ./cmd/wabot
test:
	go vet ./... && go test -race ./...
audit:
	go run golang.org/x/vuln/cmd/govulncheck@latest ./...
	go run github.com/securego/gosec/v2/cmd/gosec@latest ./...
web:
	wrangler pages deploy web --project-name wabot --branch main
