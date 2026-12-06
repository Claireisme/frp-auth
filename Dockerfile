# syntax=docker/dockerfile:1
# frp-auth 镜像：多阶段构建（SPEC 11.4）。
#   docker buildx build --platform linux/amd64,linux/arm64 -t frp-auth .
# 前端与 Go 都在构建机原生架构上编译（Go 交叉编译），不需要 QEMU。

FROM --platform=$BUILDPLATFORM node:22-bookworm-slim AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.Version=${VERSION}" -o /out/frp-auth ./cmd/frp-auth

# distroless/static：无 shell，以非 root（uid 65532）运行
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/frp-auth /frp-auth
VOLUME ["/data"]
ENTRYPOINT ["/frp-auth"]
CMD ["serve"]
