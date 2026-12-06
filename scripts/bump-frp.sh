#!/bin/sh
# 把仓库中写死的 frp 版本统一改为新版本（frp 新版本检测工作流与手工升级共用）：
#   scripts/bump-frp.sh v0.73.0
# 改动：Makefile、install.sh 默认 frps 版本、集成 / 部署测试默认版本、frpc 一键安装默认版本、
# 并把新版本追加到 frpsapi.TestedVersions。README 中的说明需人工核对后修改。
set -eu
new="${1:?用法：scripts/bump-frp.sh vX.Y.Z}"
case "$new" in v[0-9]*.[0-9]*.[0-9]*) ;; *) echo "版本格式应为 vX.Y.Z" >&2; exit 1 ;; esac
num="${new#v}"
cd "$(dirname "$0")/.."
old="$(sed -n 's/^FRP_VERSION ?= v//p' Makefile)"
[ "$old" != "$num" ] || { echo "已是 $new"; exit 0; }

perl -pi -e "s/^FRP_VERSION \?= v\Q$old\E/FRP_VERSION ?= v$num/" Makefile
perl -pi -e "s/^FRPS_VERSION_DEFAULT=\"v\Q$old\E\"/FRPS_VERSION_DEFAULT=\"v$num\"/" install.sh
perl -pi -e "s/FRP_VERSION:-v\Q$old\E/FRP_VERSION:-v$num/g" test/deploy/e2e.sh test/integration/docker-compose.yml
perl -pi -e "s/os.Setenv\(\"FRP_VERSION\", \"v\Q$old\E\"\)/os.Setenv(\"FRP_VERSION\", \"v$num\")/" test/integration/*_test.go
perl -pi -e "s/FrpcVersion:  \"\Q$old\E\"/FrpcVersion:  \"$num\"/" internal/config/config.go
perl -pi -e "s/^frpc_version  = \"\Q$old\E\"/frpc_version  = \"$num\"/" deploy/frp-auth.toml.example
grep -q "\"$num\"" internal/frpsapi/frpsapi.go ||
	perl -pi -e "s/^(var TestedVersions = \[\]string\{.*)\}/\$1, \"$num\"}/" internal/frpsapi/frpsapi.go

echo "frp 版本：v$old → $new"
git --no-pager diff --stat 2>/dev/null || true
