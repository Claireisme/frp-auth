#!/bin/sh
# 部署端到端测试（make e2e）：用 install.sh 真实安装整套服务，再逐项验证 M4 验收项：
#   安装上线、家人 tcp / https 访问、frpauth status / backup / restore / upgrade（含失败自动回退）/
#   reset-password / uninstall。全部服务端口都用非默认值，验证端口可配置。
# 最后按 M5 重装为大陆 IP 模式：从本地镜像站（file://）取镜像离线包与 frpc，自签证书、公钥指纹校验、只有 tcp。
#
# 与生产唯一的差别：本机的 host 网络可能有端口被占用，所以三个服务改为共享一个专用容器的网络命名空间
# （docker-compose.override.yml），等价于一台独立的“服务器”；证书用 Caddy 自签（--tls-internal）。
set -eu

# Linux 上须以 root 运行（与生产一致）：数据库快照属于容器内的 nonroot 用户（65532），权限 600
if [ "$(uname -s)" = Linux ] && [ "$(id -u)" != 0 ]; then
	echo "请以 root 运行：sudo env \"PATH=\$PATH\" make e2e" >&2
	exit 1
fi

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
WORK="$ROOT/test/deploy/.work"
HOSTC=frpauth-e2e-host
FRPS_VERSION="${FRP_VERSION:-v0.72.0}"
ARCH="$(docker version --format '{{.Server.Arch}}')"
export ASSUME_YES=1 FRPAUTH_HEALTH_TIMEOUT=60 FRPAUTH_DIR="$WORK/opt"
PROBE_PASSWORD="$(LC_ALL=C tr -dc 'A-Za-z0-9' </dev/urandom | head -c 20)"
export PROBE_PASSWORD
# 非默认端口（默认 7000 / 8080 / 7500 / 7200 / 7300，家人端口 10000-19999）
BIND_PORT=7001 VHOST_PORT=8081 DASHBOARD_PORT=7501 PLUGIN_PORT=7201 ADMIN_PORT=7301
export PROBE_LOCAL_PORT="$ADMIN_PORT"
PORT_FLAGS="--bind-port $BIND_PORT --vhost-port $VHOST_PORT --dashboard-port $DASHBOARD_PORT --plugin-port $PLUGIN_PORT --admin-port $ADMIN_PORT"

step() { printf '\n\033[1;34m### %s\033[0m\n' "$*"; }
ok() { printf '\033[1;32m  ✓ %s\033[0m\n' "$*"; }
fail() { printf '\033[1;31m  ✗ %s\033[0m\n' "$*" >&2; exit 1; }

probe() {
	docker run --rm --network "container:$HOSTC" -e PROBE_PASSWORD -e PROBE_LOCAL_PORT -e PROBE_PANEL -e PROBE_PIN \
		-v "$WORK/probe:/probe:ro" busybox:1.37 /probe "$@"
}
frpauth() { "$WORK/bin/frpauth" "$@"; }

cleanup() {
	_rc=$?
	# 失败时先保存各服务日志（清理会删除容器）
	if [ "$_rc" != 0 ] && [ -f "$WORK/opt/docker-compose.yml" ]; then
		mkdir -p "$WORK/logs"
		docker logs frpauth-e2e-frpc >"$WORK/logs/frpc.log" 2>&1 || true
		for s in frp-auth frps caddy; do
			docker compose --project-directory "$WORK/opt" -f "$WORK/opt/docker-compose.yml" -f "$WORK/opt/docker-compose.override.yml" \
				logs --no-color "$s" >"$WORK/logs/$s.log" 2>&1 || true
		done
		echo "失败时的服务日志已保存到 $WORK/logs/" >&2
	fi
	docker rm -f frpauth-e2e-frpc >/dev/null 2>&1 || true
	if [ -f "$WORK/opt/docker-compose.yml" ]; then
		docker compose --project-directory "$WORK/opt" -f "$WORK/opt/docker-compose.yml" -f "$WORK/opt/docker-compose.override.yml" down --remove-orphans >/dev/null 2>&1 || true
	fi
	docker rm -f "$HOSTC" >/dev/null 2>&1 || true
}
trap cleanup EXIT

# wait_ok 描述 命令...：最多 60 秒重试直到成功
wait_ok() {
	_desc="$1"; shift
	_i=0
	until "$@" >/dev/null 2>&1; do
		_i=$((_i + 1))
		[ "$_i" -lt 30 ] || { "$@" || true; fail "$_desc"; }
		sleep 2
	done
	ok "$_desc"
}

users_has() { probe users | grep -x "$1" >/dev/null; }
users_lacks() { ! probe users | grep -x "$1" >/dev/null; }

start_frpc() {
	docker rm -f frpauth-e2e-frpc >/dev/null 2>&1 || true
	docker run -d --name frpauth-e2e-frpc --network "container:$HOSTC" -v "$WORK/cfg:/cfg:ro" \
		"fatedier/frpc:$FRPS_VERSION" -c /cfg/frpc.toml >/dev/null
}

step "准备：编译 frp-auth、probe，构建测试镜像"
cleanup
rm -rf "$WORK"
mkdir -p "$WORK/img" "$WORK/cfg" "$WORK/src"
(cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -ldflags "-s -w -X main.Version=e2e" -o "$WORK/img/frp-auth" ./cmd/frp-auth)
(cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -o "$WORK/probe" ./test/deploy/probe)
docker build -q -t frp-auth:e2e -f "$ROOT/test/integration/Dockerfile.it" "$WORK/img" >/dev/null
printf 'FROM busybox:1.37\nENTRYPOINT ["false"]\n' | docker build -q -t frp-auth:e2e-broken - >/dev/null
docker tag frp-auth:e2e frp-auth:e2e-next
docker run -d --name "$HOSTC" busybox:1.37 sleep 86400 >/dev/null

# 部署文件来自仓库 deploy/，外加把网络换成专用命名空间的 override
cp -R "$ROOT/deploy/." "$WORK/src/"
cat >"$WORK/src/docker-compose.override.yml" <<EOF
services:
  frp-auth: { network_mode: "container:$HOSTC" }
  frps: { network_mode: "container:$HOSTC" }
  caddy: { network_mode: "container:$HOSTC" }
EOF
ok "镜像 frp-auth:e2e（$ARCH）、frp-auth:e2e-broken（启动即退出）、frp-auth:e2e-next"

step "1. install.sh 安装（非默认端口）"
# shellcheck disable=SC2086
install() { FRPAUTH_SKIP_OS_CHECK=1 sh "$ROOT/install.sh" --yes --domain e2e.test --email ops@e2e.test \
	--timezone Asia/Shanghai --dir "$WORK/opt" --bin-dir "$WORK/bin" --image frp-auth:e2e --frps-version "$FRPS_VERSION" \
	--source "$WORK/src" --skip-dns-check --skip-firewall --tls-internal "$@"; }
install --ports 20000-20999 --bind-port 7001 --vhost-port 7001 >"$WORK/bad.log" 2>&1 && fail "重复端口应被拒绝"
grep -q "被重复使用" "$WORK/bad.log" && ok "重复端口被拒绝" || { cat "$WORK/bad.log"; fail "重复端口提示不符"; }
install --ports 7000-7999 --admin-port 7301 >"$WORK/bad.log" 2>&1 && fail "端口范围包含服务端口应被拒绝"
grep -q "不能包含服务端口" "$WORK/bad.log" && ok "端口范围与服务端口冲突被拒绝" || { cat "$WORK/bad.log"; fail "冲突提示不符"; }
[ ! -e "$WORK/opt/.env" ] || fail "参数错误时不应写入任何文件"
_t0=$(date +%s)
# shellcheck disable=SC2086
install --ports 20000-20999 $PORT_FLAGS >"$WORK/install.log" 2>&1 ||
	{ cat "$WORK/install.log"; fail "install.sh 失败"; }
ok "安装完成，用时 $(($(date +%s) - _t0)) 秒"
[ "$(stat -c %a "$WORK/opt/.env" 2>/dev/null || stat -f %Lp "$WORK/opt/.env")" = 600 ] && ok ".env 权限 600" || fail ".env 权限不是 600"
grep -q '一次性设置码：[A-Za-z0-9]\{6,\}' "$WORK/install.log" && ok "安装结束时显示了设置码" || fail "安装输出中没有设置码"
if grep -E "$(sed -n 's/^FRP_AUTH_SECRET_KEY=//p;s/^FRP_GLOBAL_TOKEN=//p' "$WORK/opt/.env" | tr '\n' '|' | sed 's/[+/]/./g;s/|$//')" "$WORK/install.log" >/dev/null; then
	fail "安装输出中出现了密钥"
fi
ok "安装输出不含密钥"

step "2. 管理面板（经 Caddy HTTPS）完成设置、创建家人账号"
probe setup "$(frpauth setup-code)" || fail "初始设置失败"
ok "设置码完成初始设置"
probe adduser alice web >"$WORK/cfg/frpc.toml" 2>"$WORK/alice.port"
PORT="$(sed -n 's/^port=//p' "$WORK/alice.port")"
grep -qx "serverPort = $BIND_PORT" "$WORK/cfg/frpc.toml" && ok "家人配置中的 serverPort 为 $BIND_PORT" || fail "serverPort 不是 $BIND_PORT"
[ "$PORT" -ge 20000 ] && [ "$PORT" -le 20999 ] && ok "分配的端口 $PORT 在 20000-20999 内" || fail "分配的端口 $PORT 不在范围内"
sed -i.bak 's/^serverAddr = .*/serverAddr = "127.0.0.1"/' "$WORK/cfg/frpc.toml"
start_frpc
wait_ok "tcp 代理可访问（127.0.0.1:$PORT）" probe get "http://127.0.0.1:$PORT/healthz"
wait_ok "https 子域名经 Caddy 访问（web.home.e2e.test）" probe get https://web.home.e2e.test/healthz

step "3. 端口与 frpauth status"
LISTEN="$(docker run --rm --network "container:$HOSTC" busybox:1.37 netstat -ltn)"
for p in $BIND_PORT $VHOST_PORT $DASHBOARD_PORT $PLUGIN_PORT $ADMIN_PORT 80 443; do
	echo "$LISTEN" | grep -q ":$p " || { echo "$LISTEN"; fail "端口 $p 没有监听"; }
done
ok "服务监听在 $BIND_PORT / $VHOST_PORT / $DASHBOARD_PORT / $PLUGIN_PORT / $ADMIN_PORT / 80 / 443"
for p in 7000 8080 7500 7200 7300; do
	echo "$LISTEN" | grep -q ":$p " && fail "默认端口 $p 仍在监听"
done
ok "默认端口 7000 / 8080 / 7500 / 7200 / 7300 均未使用"
frpauth status >"$WORK/status.log" 2>&1 || { cat "$WORK/status.log"; fail "status 失败"; }
grep -q "frps 状态正常" "$WORK/status.log" && ok "status 显示 frps 正常" || { cat "$WORK/status.log"; fail "status 输出不符"; }

step "4. 备份与恢复"
BK="$(frpauth backup | sed -n 's/.*备份完成：//p')"
[ -f "$BK" ] || fail "没有生成备份文件"
[ "$(stat -c %a "$BK" 2>/dev/null || stat -f %Lp "$BK")" = 600 ] && ok "备份文件 $(basename "$BK")，权限 600" || fail "备份文件权限不是 600"
tar -tzf "$BK" | grep -q '\.env' && tar -tzf "$BK" | grep -q 'frp-auth.db' && ok "备份包含数据库与 .env" || fail "备份内容不全"
probe adduser bob bob >/dev/null 2>&1 || fail "创建 bob 失败"
users_has bob || fail "创建 bob 失败"
ok "备份后新建用户 bob"
frpauth restore "$BK" -y >"$WORK/restore.log" 2>&1 || { cat "$WORK/restore.log"; fail "restore 失败"; }
users_lacks bob && users_has alice && ok "恢复后 bob 消失、alice 仍在" || fail "恢复结果不符"
wait_ok "恢复后 frpc 自动重连，tcp 代理可访问" probe get "http://127.0.0.1:$PORT/healthz"

step "5. 升级失败自动回退"
probe adduser carol carol >/dev/null 2>&1 || fail "创建 carol 失败"
if frpauth upgrade --image frp-auth:e2e-broken -y >"$WORK/upgrade-bad.log" 2>&1; then
	cat "$WORK/upgrade-bad.log"
	fail "坏镜像升级竟然成功"
fi
grep -q "已回退" "$WORK/upgrade-bad.log" && ok "升级失败并报告已回退" || { cat "$WORK/upgrade-bad.log"; fail "没有回退"; }
grep -qx 'FRP_AUTH_IMAGE=frp-auth:e2e' "$WORK/opt/.env" && ok ".env 中的镜像已改回 frp-auth:e2e" || fail ".env 未回退"
users_has carol && users_has alice && ok "回退后数据完整（升级前创建的 carol 仍在）" || fail "回退后数据不符"
wait_ok "回退后 tcp 代理恢复" probe get "http://127.0.0.1:$PORT/healthz"
wait_ok "回退后 https 子域名恢复" probe get https://web.home.e2e.test/healthz

step "6. 正常升级"
frpauth upgrade --image frp-auth:e2e-next -y >"$WORK/upgrade-ok.log" 2>&1 || { cat "$WORK/upgrade-ok.log"; fail "升级失败"; }
grep -qx 'FRP_AUTH_IMAGE=frp-auth:e2e-next' "$WORK/opt/.env" && ok "升级到 frp-auth:e2e-next" || fail ".env 未更新"
users_has carol || fail "升级后数据丢失"
ok "升级后数据保留"
wait_ok "升级后 tcp 代理可访问" probe get "http://127.0.0.1:$PORT/healthz"

step "7. reset-password"
NEWPW="$(frpauth reset-password admin | sed -n 2p)"
[ -n "$NEWPW" ] || fail "没有得到临时密码"
# 注意：POSIX sh 中写在函数调用前的赋值会保留下来，所以放进子 shell
(PROBE_PASSWORD="$NEWPW" && export PROBE_PASSWORD && probe login) || fail "临时密码无法登录"
ok "临时密码可以登录"
probe login 2>/dev/null && fail "旧密码仍能登录" || ok "旧密码已失效"

step "8. uninstall（保留数据）"
docker rm -f frpauth-e2e-frpc >/dev/null
frpauth uninstall >"$WORK/uninstall.log" 2>&1 || { cat "$WORK/uninstall.log"; fail "uninstall 失败"; }
[ -z "$(docker compose --project-directory "$WORK/opt" -f "$WORK/opt/docker-compose.yml" ps -q 2>/dev/null)" ] && ok "容器已移除" || fail "容器仍在"
[ -f "$WORK/opt/data/frp-auth.db" ] && [ -f "$WORK/opt/.env" ] && ok "数据与 .env 保留" || fail "数据被删除"
[ ! -e "$WORK/bin/frpauth" ] && ok "frpauth 命令已移除" || fail "frpauth 命令仍在"

step "9. 大陆 IP 模式：从镜像站安装（离线镜像包、本机 frpc 缓存、自签证书）"
rm -rf "$WORK/opt"
FRPS_DEFAULT="$(sed -n 's/^FRPS_VERSION_DEFAULT="\(.*\)"/\1/p' "$ROOT/install.sh")"
CADDY_VERSION="$(sed -n 's/^CADDY_VERSION_DEFAULT="\(.*\)"/\1/p' "$ROOT/install.sh")"
PANEL_PORT=8444
# 本地镜像站，目录结构同 GitHub Release：<镜像>/<版本>/<文件> + SHA256SUMS
MIR="$WORK/mirror/e2e"
mkdir -p "$MIR"
# frp-auth:e2e-ip 只存在于离线包里：安装能用上它，说明离线包确实被导入了
docker tag frp-auth:e2e frp-auth:e2e-ip
docker save frp-auth:e2e-ip "fatedier/frps:$FRPS_VERSION" "caddy:$CADDY_VERSION" | gzip >"$MIR/frp-auth-images-$ARCH.tar.gz"
docker rmi frp-auth:e2e-ip >/dev/null
sh "$ROOT/scripts/frpc-bundle.sh" "$FRPS_VERSION" "$MIR" "linux_$ARCH" >/dev/null
(cd "$MIR" && sha256sum -- * >SHA256SUMS)
ok "镜像站：镜像离线包（$ARCH）、frpc 安装包、SHA256SUMS"

# shellcheck disable=SC2086
install_ip() { FRPAUTH_TEST_VERSION=e2e FRPAUTH_FRPC_PLATFORMS="linux_$ARCH" FRPAUTH_SKIP_OS_CHECK=1 sh "$ROOT/install.sh" --yes \
	--region cn --mirror "file://$1" --mode ip --public-ip 127.0.0.1 --panel-port "$PANEL_PORT" --timezone Asia/Shanghai \
	--dir "$WORK/opt" --bin-dir "$WORK/bin" --image frp-auth:e2e-ip --frps-version "$FRPS_VERSION" \
	--source "$WORK/src" --skip-firewall --ports 20000-20999 $PORT_FLAGS; }

# 镜像站内容被改动（与 SHA256SUMS 不符）时必须停止
cp -R "$WORK/mirror" "$WORK/mirror-bad"
printf 'x' >>"$WORK/mirror-bad/e2e/frp-auth-images-$ARCH.tar.gz"
install_ip "$WORK/mirror-bad" >"$WORK/bad.log" 2>&1 && fail "镜像内容被改动时应拒绝安装"
grep -q "SHA256 与发布不一致" "$WORK/bad.log" && ok "镜像内容与 SHA256SUMS 不符时拒绝安装" || { cat "$WORK/bad.log"; fail "校验失败提示不符"; }
[ ! -e "$WORK/opt/.env" ] || fail "校验失败时不应写入 .env"
rm -rf "$WORK/opt"
docker image inspect frp-auth:e2e-ip >/dev/null 2>&1 && fail "校验失败时不应导入镜像"

install_ip "$WORK/mirror" >"$WORK/install-ip.log" 2>&1 || { cat "$WORK/install-ip.log"; fail "IP 模式安装失败"; }
grep -q "已导入镜像" "$WORK/install-ip.log" && docker image inspect frp-auth:e2e-ip >/dev/null 2>&1 &&
	ok "从镜像站导入了离线镜像包" || fail "没有导入离线镜像包"
FP="$(sed -n 's/^ *\(\([0-9A-F]\{2\}:\)\{31\}[0-9A-F]\{2\}\)$/\1/p' "$WORK/install-ip.log")"
[ -n "$FP" ] && ok "安装结束时显示了证书指纹" || { cat "$WORK/install-ip.log"; fail "没有显示证书指纹"; }
env_is() { grep -qx "$1" "$WORK/opt/.env" || fail ".env 中没有 $1"; }
env_is FRPAUTH_MODE=ip
env_is FRP_HTTP_PROXIES=false
env_is "FRPAUTH_MIRROR=file://$WORK/mirror"
env_is "FRP_DOMAIN=127.0.0.1"
ok ".env：IP 模式、不提供 http 代理、记录了镜像站"
if [ "$FRPS_VERSION" = "$FRPS_DEFAULT" ]; then
	env_is "FRPC_DOWNLOAD_BASE=https://127.0.0.1:$PANEL_PORT/dl/frpc"
	ok "家人设备从本机面板下载 frpc"
fi

LISTEN="$(docker run --rm --network "container:$HOSTC" busybox:1.37 netstat -ltn)"
echo "$LISTEN" | grep -q ":$PANEL_PORT " || { echo "$LISTEN"; fail "面板端口 $PANEL_PORT 没有监听"; }
for p in 80 443; do
	echo "$LISTEN" | grep -q ":$p " && fail "IP 模式不应监听 $p"
done
ok "面板监听 $PANEL_PORT，80 / 443 未占用"

PROBE_PANEL="https://127.0.0.1:$PANEL_PORT"
PROBE_PIN="$(docker run --rm -v "$WORK/opt/certs:/certs:ro" --entrypoint /frp-auth frp-auth:e2e-ip gencert --dir /certs | sed -n 's/^pubkey=//p')"
export PROBE_PANEL PROBE_PIN
probe get "$PROBE_PANEL/" >/dev/null || fail "按公钥指纹访问面板失败"
(PROBE_PIN="sha256//AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=" && export PROBE_PIN && probe get "$PROBE_PANEL/") >"$WORK/pin.log" 2>&1 &&
	fail "公钥指纹不符时竟然连上了面板"
grep -q "指纹不符" "$WORK/pin.log" && ok "面板证书与指纹一致；指纹不符的连接被拒绝" || { cat "$WORK/pin.log"; fail "指纹校验提示不符"; }
probe setup "$(frpauth setup-code)" || fail "IP 模式初始设置失败"
ok "按公钥指纹连接面板，完成初始设置"
probe adduser alice web >"$WORK/cfg/frpc.toml" 2>"$WORK/alice.port"
PORT="$(sed -n 's/^port=//p' "$WORK/alice.port")"
grep -qx 'serverAddr = "127.0.0.1"' "$WORK/cfg/frpc.toml" && ok "家人配置的 serverAddr 是服务器 IP" || fail "serverAddr 不是 IP"
if [ "$FRPS_VERSION" = "$FRPS_DEFAULT" ]; then
	probe ipmode "${FRPS_VERSION#v}" "$ARCH" >/dev/null || fail "IP 模式检查失败"
	ok "设置页显示指纹、默认只有 tcp/udp；安装脚本按指纹从本机下载 frpc，安装包可下载"
fi
start_frpc
wait_ok "IP 模式 tcp 代理可访问（127.0.0.1:$PORT）" probe get "http://127.0.0.1:$PORT/healthz"
wait_ok "http 代理被拒绝并提示用 tcp" sh -c "docker logs frpauth-e2e-frpc 2>&1 | grep -q 'IP mode'"

printf '\n\033[1;32m部署端到端测试全部通过\033[0m\n'
