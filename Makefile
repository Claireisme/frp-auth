# frp-auth 构建脚本
FRP_VERSION ?= v0.72.0
VERSION     ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS     := -s -w -X main.Version=$(VERSION)
DOCKER_ARCH ?= $(shell docker info --format '{{.Architecture}}' 2>/dev/null | sed 's/x86_64/amd64/;s/aarch64/arm64/')

.PHONY: web build test cover it release clean

# 前端：构建产物输出到 web/dist，由 go:embed 打进二进制
web:
	cd web && npm ci && npm run build
	touch web/dist/.gitkeep

build: web
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/frp-auth ./cmd/frp-auth

test:
	go vet ./...
	go test -race ./...

cover:
	go test -coverprofile=coverage.out ./internal/policy
	go tool cover -func=coverage.out | tail -1

# 集成测试：真实 frps / frpc（版本写死，可用 FRP_VERSION 覆盖）
it: web
	mkdir -p test/integration/.work
	CGO_ENABLED=0 GOOS=linux GOARCH=$(DOCKER_ARCH) go build -trimpath -ldflags "$(LDFLAGS)" -o test/integration/.work/frp-auth ./cmd/frp-auth
	cd test/integration && FRP_VERSION=$(FRP_VERSION) go test -tags integration -count=1 -v -timeout 15m $(IT_ARGS) .

release: web
	@for arch in amd64 arm64; do \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" -o bin/frp-auth-linux-$$arch ./cmd/frp-auth || exit 1; \
	done
	@ls -l bin/

clean:
	rm -rf bin test/integration/.work coverage.out
	find web/dist -mindepth 1 ! -name .gitkeep -delete
