#!/bin/sh
# 导出 Docker 镜像离线包（供大陆服务器 docker load，DECISIONS 第 58 条）：拉取指定架构的镜像后 docker save | gzip。
#
#   sh scripts/image-bundle.sh amd64 dist/frp-auth-images-amd64.tar.gz <镜像>...
set -eu
ARCH="${1:?用法：image-bundle.sh <amd64|arm64> <输出文件> <镜像>...}"
OUT="${2:?缺少输出文件}"
shift 2
[ $# -gt 0 ] || { echo "缺少镜像" >&2; exit 1; }
for img in "$@"; do
	docker pull -q --platform "linux/$ARCH" "$img" >/dev/null
	got="$(docker image inspect --format '{{.Architecture}}' "$img")"
	[ "$got" = "$ARCH" ] || { echo "$img 的架构是 $got，不是 $ARCH" >&2; exit 1; }
done
docker save "$@" | gzip -9 >"$OUT"
ls -l "$OUT"
