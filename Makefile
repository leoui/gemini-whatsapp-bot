.PHONY: build test audit web linux-arm64 linux-amd64 dist dist-amd64
build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/wabot ./cmd/wabot
test:
	go vet ./... && go test -race ./...
audit:
	go run golang.org/x/vuln/cmd/govulncheck@latest ./...
	go run github.com/securego/gosec/v2/cmd/gosec@latest ./...
web:
	wrangler pages deploy web --project-name botkita --branch main
linux-arm64:
	mkdir -p dist
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o dist/wabot ./cmd/wabot
linux-amd64:
	mkdir -p dist
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o dist/wabot ./cmd/wabot
dist: linux-arm64
	cp deploy/install.sh deploy/wabot.service dist/ && chmod +x dist/install.sh
dist-amd64: linux-amd64
	cp deploy/install.sh deploy/wabot.service dist/ \&\& chmod +x dist/install.sh
