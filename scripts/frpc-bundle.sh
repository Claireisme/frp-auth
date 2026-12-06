#!/bin/sh
# 打包家人设备用的 frpc 安装包（随 frp-auth 发布，供大陆服务器缓存，DECISIONS 第 60 条）：
# 从 fatedier/frp 官方发布下载、按官方 frp_sha256_checksums.txt 校验，只保留 frpc 与 LICENSE，
# 以原文件名与原目录结构重新打包，家人端安装脚本无需区分来源。
#
#   sh scripts/frpc-bundle.sh v0.72.0 dist [linux_amd64 ...]
set -eu

VER="${1:?用法：frpc-bundle.sh vX.Y.Z 输出目录 [平台...]}"
OUT="${2:?缺少输出目录}"
shift 2
PLATFORMS="${*:-linux_amd64 linux_arm64 linux_arm darwin_amd64 darwin_arm64 windows_amd64 windows_arm64}"
V="${VER#v}"
BASE="${FRP_DOWNLOAD_BASE:-https://github.com/fatedier/frp/releases/download}/v$V"

sha256_of() { if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | awk '{print $1}'; }

mkdir -p "$OUT"
OUT="$(cd "$OUT" && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
curl -fsSL --retry 3 -o "$TMP/sums.txt" "$BASE/frp_sha256_checksums.txt"

for p in $PLATFORMS; do
	dir="frp_${V}_$p"
	case "$p" in windows_*) f="$dir.zip" ;; *) f="$dir.tar.gz" ;; esac
	curl -fsSL --retry 3 -o "$TMP/$f" "$BASE/$f"
	want="$(awk -v f="$f" '$2 == f {print $1; exit}' "$TMP/sums.txt")"
	[ -n "$want" ] && [ "$(sha256_of "$TMP/$f")" = "$want" ] || { echo "校验失败：$f" >&2; exit 1; }
	rm -rf "${TMP:?}/x" && mkdir "$TMP/x"
	case "$f" in
	*.zip)
		(cd "$TMP/x" && unzip -q "$TMP/$f" "$dir/frpc.exe" "$dir/LICENSE")
		rm -f "$OUT/$f"
		(cd "$TMP/x" && zip -q -X "$OUT/$f" "$dir/frpc.exe" "$dir/LICENSE")
		;;
	*)
		tar -xzf "$TMP/$f" -C "$TMP/x" "$dir/frpc" "$dir/LICENSE"
		tar -czf "$OUT/$f" -C "$TMP/x" "$dir/frpc" "$dir/LICENSE"
		;;
	esac
	echo "$f"
done
