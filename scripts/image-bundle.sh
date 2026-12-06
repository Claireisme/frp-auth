#!/bin/sh
# 导出 Docker 镜像离线包（供大陆服务器 docker load，DECISIONS 第 58 条）。
# 用 crane 直接从镜像仓库取指定架构，写成 docker load 可导入的 tar，再 gzip；
# 不经过本机 Docker：containerd 镜像存储下同一标签可含多个架构，docker save / inspect 的结果不可靠。
#
#   sh scripts/image-bundle.sh amd64 dist/frp-auth-images-amd64.tar.gz <镜像>...
set -eu
ARCH="${1:?用法：image-bundle.sh <amd64|arm64> <输出文件> <镜像>...}"
OUT="${2:?缺少输出文件}"
shift 2
[ $# -gt 0 ] || { echo "缺少镜像" >&2; exit 1; }
command -v crane >/dev/null 2>&1 || { echo "需要 crane（go install github.com/google/go-containerregistry/cmd/crane@latest）" >&2; exit 1; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
crane pull --platform "linux/$ARCH" "$@" "$TMP/images.tar"

# 校验：每个镜像都在、标签正确、架构是 $ARCH
python3 - "$TMP/images.tar" "$ARCH" "$@" <<'PY'
import json, sys, tarfile
path, arch, want = sys.argv[1], sys.argv[2], sys.argv[3:]
with tarfile.open(path) as t:
    manifest = json.load(t.extractfile("manifest.json"))
    tags = {}
    for m in manifest:
        cfg = json.load(t.extractfile(m["Config"]))
        for tag in m.get("RepoTags") or []:
            tags[tag] = cfg.get("architecture")
def norm(ref):
    # docker load 显示的标签：Docker Hub 官方镜像省略 docker.io/ 与 library/
    for p in ("docker.io/library/", "docker.io/", "index.docker.io/library/", "index.docker.io/"):
        if ref.startswith(p):
            return ref[len(p):]
    return ref
got = {norm(k): v for k, v in tags.items()}
bad = [w for w in want if got.get(norm(w)) != arch]
if bad:
    sys.exit("离线包校验失败：%s；包内为 %s" % (bad, got))
print("离线包内容：", ", ".join("%s (%s)" % kv for kv in sorted(got.items())))
PY
gzip -9 <"$TMP/images.tar" >"$OUT"
ls -l "$OUT"
