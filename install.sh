#!/bin/sh
# frp-auth 一键安装（SPEC 11.5）：官方 frps + frp-auth + Caddy，docker compose 部署。
#
#   curl -fsSL https://github.com/__REPO__/releases/download/__VERSION__/install.sh | sh
#
# 也可以先下载、阅读后再执行：sh install.sh [参数]。全部参数见 sh install.sh --help。
# 安装完成后用 frpauth 命令管理（status / logs / backup / upgrade ...）。
set -eu

# 发布时由 release 工作流替换为真实的仓库与版本号
REPO="__REPO__"
VERSION="__VERSION__"
FRPS_VERSION_DEFAULT="v0.72.0"
CADDY_VERSION_DEFAULT="2.8.4-alpine"
FRPC_DOWNLOAD_BASE_DEFAULT="https://github.com/fatedier/frp/releases/download"

say() { printf '\033[1;32m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m注意：\033[0m %s\n' "$*" >&2; }
die() { printf '\033[1;31m错误：\033[0m %s\n' "$*" >&2; exit 1; }

usage() {
	cat <<'EOF'
frp-auth 一键安装

用法：sh install.sh [参数]（不带参数时逐项询问）

  --domain 域名            主域名，如 example.com；自动推导 frp. / panel. / *.home.
  --frp-host 域名          frpc 连接用的域名（默认 frp.<主域名>）
  --panel-host 域名        管理面板域名（默认 panel.<主域名>）
  --subdomain-host 域名    家人 http 服务的子域名后缀（默认 home.<主域名>）
  --email 邮箱             申请 HTTPS 证书用的邮箱
  --ports 起-止            分给家人的端口范围（默认 10000-19999）
  --bind-port 端口         frpc 连接 frps 的端口（默认 7000，对公网开放）
  --vhost-port 端口        frps 网页转发端口（默认 8080，只给 Caddy 用，会被防火墙挡住）
  --dashboard-port 端口    frps Dashboard 端口（默认 7500，只监听本机）
  --plugin-port 端口       frp-auth 插件接口端口（默认 7200，只监听本机）
  --admin-port 端口        frp-auth 管理面板端口（默认 7300，只监听本机，由 Caddy 转发）
  --timezone 时区          默认取系统时区
  --dir 目录               安装目录（默认 /opt/frp-auth）
  --bin-dir 目录           frpauth 命令放在哪（默认 /usr/local/bin）
  --image 镜像             frp-auth 镜像（默认 ghcr.io/<仓库>:<版本>）
  --frps-version vX.Y.Z    frps 版本（默认本版本测试过的版本）
  --source 目录            从本地目录（仓库的 deploy/）复制部署文件，不从网上下载
  -y, --yes                不询问，全部用参数与默认值
  --skip-dns-check         不检查 DNS
  --skip-firewall          不配置防火墙（仍会列出需放行的端口）
  --tls-internal           用 Caddy 自签证书（仅测试用）
  --systemd                不用 Docker，改用 systemd 部署（显示手工步骤）
EOF
}

# ---------- 参数 ----------
DOMAIN="" FRP_HOST="" PANEL_HOST="" SUB_HOST="" EMAIL="" PORTS="" TZ_ARG=""
INSTALL_DIR="/opt/frp-auth" BIN_DIR="/usr/local/bin" IMAGE="" FRPS_VERSION="$FRPS_VERSION_DEFAULT"
SOURCE="" ASSUME_YES=0 SKIP_DNS=0 SKIP_FW=0 TLS_INTERNAL=0
BIND_PORT=7000 VHOST_PORT=8080 DASHBOARD_PORT=7500 PLUGIN_PORT=7200 ADMIN_PORT=7300
while [ $# -gt 0 ]; do
	case "$1" in
	--domain) DOMAIN="$2"; shift ;;
	--frp-host) FRP_HOST="$2"; shift ;;
	--panel-host) PANEL_HOST="$2"; shift ;;
	--subdomain-host) SUB_HOST="$2"; shift ;;
	--email) EMAIL="$2"; shift ;;
	--ports) PORTS="$2"; shift ;;
	--timezone) TZ_ARG="$2"; shift ;;
	--bind-port) BIND_PORT="$2"; shift ;;
	--vhost-port) VHOST_PORT="$2"; shift ;;
	--dashboard-port) DASHBOARD_PORT="$2"; shift ;;
	--plugin-port) PLUGIN_PORT="$2"; shift ;;
	--admin-port) ADMIN_PORT="$2"; shift ;;
	--dir) INSTALL_DIR="$2"; shift ;;
	--bin-dir) BIN_DIR="$2"; shift ;;
	--image) IMAGE="$2"; shift ;;
	--frps-version) FRPS_VERSION="$2"; shift ;;
	--source) SOURCE="$2"; shift ;;
	-y | --yes) ASSUME_YES=1 ;;
	--skip-dns-check) SKIP_DNS=1 ;;
	--skip-firewall) SKIP_FW=1 ;;
	--tls-internal) TLS_INTERNAL=1 ;;
	--systemd)
		cat <<'EOF'
systemd 方式需要手工完成几步（不使用 Docker）：

  1. 下载 frps 官方二进制与 frp-auth 二进制（Release 页面的 frp-auth-linux-<架构>）
  2. 复制仓库 deploy/systemd/ 下的 frp-auth.service、frps.service、frp-auth-firewall.service
  3. 按 README「不用 Docker：systemd 部署」一节写 /etc/frp-auth/*.env 并启动

推荐使用默认的 Docker 方式：升级、备份、回退都由 frpauth 命令自动完成。
EOF
		exit 0
		;;
	-h | --help) usage; exit 0 ;;
	*) die "未知参数：$1（sh install.sh --help 查看用法）" ;;
	esac
	shift
done

# ask 提示 默认值：从终端读一行（curl | sh 时标准输入是脚本本身，所以读 /dev/tty）
ask() {
	if [ "$ASSUME_YES" = 1 ]; then
		printf '%s' "$2"
		return
	fi
	if [ -n "$2" ]; then printf '%s [%s]：' "$1" "$2" >/dev/tty; else printf '%s：' "$1" >/dev/tty; fi
	read -r _a </dev/tty || _a=""
	printf '%s' "${_a:-$2}"
}

confirm() {
	[ "$ASSUME_YES" = 1 ] && return 0
	printf '%s [Y/n] ' "$1" >/dev/tty
	read -r _a </dev/tty || return 1
	case "$_a" in "" | y | Y | yes | YES) return 0 ;; *) return 1 ;; esac
}

need_root_cmd() {
	if [ "$(id -u)" = 0 ]; then "$@"; else sudo "$@"; fi
}

rand_alnum() { LC_ALL=C tr -dc 'A-Za-z0-9' </dev/urandom | head -c "$1"; }

# ---------- 1. 检查系统 ----------
check_system() {
	if [ "${FRPAUTH_SKIP_OS_CHECK:-0}" != 1 ]; then
		[ "$(uname -s)" = Linux ] || die "只支持 Linux 服务器"
		[ "$(id -u)" = 0 ] || die "请用 root 运行（sudo sh install.sh）"
		case "$(uname -m)" in
		x86_64 | amd64 | aarch64 | arm64) ;;
		*) die "不支持的架构 $(uname -m)（只支持 amd64 / arm64）" ;;
		esac
		_mem="$(awk '/MemTotal/ {print int($2/1024)}' /proc/meminfo 2>/dev/null || echo 0)"
		[ "$_mem" -ge 400 ] || warn "内存只有 ${_mem}MB，建议至少 512MB"
	fi
	command -v curl >/dev/null 2>&1 || die "缺少 curl"
	if ! command -v docker >/dev/null 2>&1; then
		[ "$(uname -s)" = Linux ] || die "未安装 Docker"
		confirm "未检测到 Docker，是否用官方脚本（get.docker.com）自动安装？" || die "请先安装 Docker 后重试"
		curl -fsSL https://get.docker.com | sh
		systemctl enable --now docker >/dev/null 2>&1 || true
	fi
	docker info >/dev/null 2>&1 || die "Docker 未运行（systemctl start docker）"
	docker compose version >/dev/null 2>&1 || die "缺少 docker compose 插件（Docker 20.10+ 自带，或安装 docker-compose-plugin）"
	[ ! -f "$INSTALL_DIR/.env" ] || die "$INSTALL_DIR 已有安装：日常管理请用 frpauth；要重装请先 frpauth uninstall"
}

# 固定端口（80 / 443 由 Caddy 签证书使用，不可改）与可配置的服务端口
service_ports() { echo "80 443 $BIND_PORT $VHOST_PORT $DASHBOARD_PORT $PLUGIN_PORT $ADMIN_PORT"; }

# 端口参数：必须是 1-65535 的数字，彼此不重复
validate_ports() {
	_seen=" "
	for p in $(service_ports); do
		case "$p" in "" | *[!0-9]*) die "端口必须是数字：$p" ;; esac
		[ "$p" -ge 1 ] && [ "$p" -le 65535 ] || die "端口超出范围：$p"
		case "$_seen" in *" $p "*) die "端口 $p 被重复使用（80 / 443 固定给 Caddy）" ;; esac
		_seen="$_seen$p "
	done
}

# 端口占用：上面这些端口必须空闲
check_ports() {
	validate_ports
	command -v ss >/dev/null 2>&1 || { warn "没有 ss 命令，跳过端口占用检查"; return; }
	_busy=""
	for p in $(service_ports); do
		if ss -Hltn "sport = :$p" 2>/dev/null | grep -q .; then _busy="$_busy $p"; fi
	done
	[ -z "$_busy" ] || die "端口已被占用：$_busy（可用 ss -ltnp 查看是哪个程序）"
}

# ---------- 2. 三个问题 ----------
ask_questions() {
	while [ -z "$DOMAIN" ]; do
		[ "$ASSUME_YES" = 1 ] && die "请用 --domain 指定主域名"
		DOMAIN="$(ask '主域名（如 example.com）' '')"
	done
	DOMAIN="$(printf '%s' "$DOMAIN" | tr 'A-Z' 'a-z')"
	echo "$DOMAIN" | grep -Eq '^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$' || die "域名格式不对：$DOMAIN"
	[ -n "$FRP_HOST" ] || FRP_HOST="$(ask 'frpc 连接用的域名' "frp.$DOMAIN")"
	[ -n "$PANEL_HOST" ] || PANEL_HOST="$(ask '管理面板域名' "panel.$DOMAIN")"
	[ -n "$SUB_HOST" ] || SUB_HOST="$(ask '家人 http 服务的子域名后缀（*.后缀）' "home.$DOMAIN")"
	while [ -z "$EMAIL" ]; do
		EMAIL="$(ask '证书邮箱（Let'"'"'s Encrypt 到期提醒用）' "")"
		[ "$ASSUME_YES" = 1 ] && [ -z "$EMAIL" ] && die "请用 --email 指定证书邮箱"
	done
	echo "$EMAIL" | grep -Eq '^[^@ ]+@[^@ ]+\.[^@ ]+$' || die "邮箱格式不对：$EMAIL"
	[ -n "$PORTS" ] || PORTS="$(ask '分给家人的端口范围' '10000-19999')"
	PORT_MIN="${PORTS%-*}" PORT_MAX="${PORTS#*-}"
	case "$PORT_MIN$PORT_MAX" in *[!0-9]* | "") die "端口范围格式不对：$PORTS（如 10000-19999）" ;; esac
	[ "$PORT_MIN" -ge 1024 ] && [ "$PORT_MAX" -le 65535 ] && [ "$PORT_MIN" -le "$PORT_MAX" ] || die "端口范围须在 1024-65535 之间：$PORTS"
	for p in $(service_ports); do
		if [ "$p" -ge "$PORT_MIN" ] && [ "$p" -le "$PORT_MAX" ]; then die "端口范围 $PORTS 不能包含服务端口 $p"; fi
	done
	if [ -z "$TZ_ARG" ]; then
		TZ_ARG="$(timedatectl show -p Timezone --value 2>/dev/null || cat /etc/timezone 2>/dev/null || true)"
		[ -n "$TZ_ARG" ] || TZ_ARG="Asia/Shanghai"
	fi
}

# ---------- 3. DNS ----------
resolve() {
	if command -v getent >/dev/null 2>&1; then
		getent ahostsv4 "$1" 2>/dev/null | awk '{print $1; exit}'
	elif command -v dig >/dev/null 2>&1; then
		dig +short A "$1" | tail -n 1
	else
		ping -c 1 -W 1 "$1" 2>/dev/null | sed -n '1s/.*(\([0-9.]*\)).*/\1/p'
	fi
}

check_dns() {
	[ "$SKIP_DNS" = 1 ] && return
	_ip="$(curl -4 -fsS --max-time 5 https://api.ipify.org 2>/dev/null || curl -4 -fsS --max-time 5 https://ifconfig.me 2>/dev/null || true)"
	if [ -z "$_ip" ]; then
		warn "无法获取本机公网 IP，跳过 DNS 检查"
		return
	fi
	while :; do
		_missing=""
		for h in "$FRP_HOST" "$PANEL_HOST" "dns-check.$SUB_HOST"; do
			[ "$(resolve "$h")" = "$_ip" ] || _missing="$_missing $h"
		done
		[ -n "$_missing" ] || { say "DNS 正常（$_ip）"; return; }
		echo "以下域名还没有解析到本机 $_ip，请在域名服务商处添加 A 记录："
		for h in $_missing; do
			case "$h" in dns-check.*) echo "  *.$SUB_HOST  →  $_ip   （泛解析）" ;; *) echo "  $h  →  $_ip" ;; esac
		done
		if [ "$ASSUME_YES" = 1 ]; then
			warn "继续安装；DNS 生效前无法签发证书，Caddy 会自动重试"
			return
		fi
		printf '配好后按回车重新检查，输入 s 跳过：' >/dev/tty
		read -r _a </dev/tty || _a=s
		[ "$_a" = s ] && return
	done
}

# ---------- 4. 部署文件与 .env ----------
fetch_files() {
	mkdir -p "$INSTALL_DIR"
	if [ -z "$SOURCE" ] && [ -f "$(dirname "$0")/deploy/docker-compose.yml" ]; then
		SOURCE="$(dirname "$0")/deploy"
	fi
	if [ -n "$SOURCE" ]; then
		for f in docker-compose.yml frps.toml Caddyfile frpauth systemd/frp-auth-firewall.service; do
			[ -f "$SOURCE/$f" ] || die "$SOURCE 中缺少 $f"
		done
		cp "$SOURCE/docker-compose.yml" "$SOURCE/frps.toml" "$SOURCE/Caddyfile" "$INSTALL_DIR/"
		cp "$SOURCE/frpauth" "$SOURCE/systemd/frp-auth-firewall.service" "$INSTALL_DIR/"
		# 可选的本机调整（如改网络），frpauth 会一并加载
		[ ! -f "$SOURCE/docker-compose.override.yml" ] || cp "$SOURCE/docker-compose.override.yml" "$INSTALL_DIR/"
		return
	fi
	case "$REPO$VERSION" in *__*) die "这是仓库中的未发布脚本：请用 --source deploy 指定部署文件目录，或下载 Release 中的 install.sh" ;; esac
	_url="https://github.com/$REPO/releases/download/$VERSION/frp-auth-deploy.tar.gz"
	say "下载部署文件 $_url"
	curl -fsSL "$_url" | tar -xz -C "$INSTALL_DIR" || die "下载部署文件失败"
	mv -f "$INSTALL_DIR/systemd/frp-auth-firewall.service" "$INSTALL_DIR/" && rm -rf "$INSTALL_DIR/systemd"
}

write_env() {
	if [ -z "$IMAGE" ]; then
		case "$REPO$VERSION" in *__*) die "请用 --image 指定 frp-auth 镜像" ;; esac
		IMAGE="ghcr.io/$(printf '%s' "$REPO" | tr 'A-Z' 'a-z'):$VERSION"
	fi
	_extra=""
	[ "$TLS_INTERNAL" = 1 ] && _extra="local_certs"
	_repo="$REPO"
	case "$_repo" in *__*) _repo="" ;; esac
	(
		umask 077
		cat >"$INSTALL_DIR/.env" <<EOF
# frp-auth 套装配置（由 install.sh 生成，含密钥，权限 600）。修改后执行 frpauth restart。
# 镜像与版本：升级请用 frpauth upgrade，会自动备份并在失败时回退
FRP_AUTH_IMAGE=$IMAGE
FRPAUTH_REPO=$_repo
FRPS_VERSION=$FRPS_VERSION
CADDY_VERSION=$CADDY_VERSION_DEFAULT

# 站点
TZ=$TZ_ARG
FRP_DOMAIN=$FRP_HOST
PANEL_DOMAIN=$PANEL_HOST
FRP_SUBDOMAIN_HOST=$SUB_HOST
FRP_PORT_MIN=$PORT_MIN
FRP_PORT_MAX=$PORT_MAX
ACME_EMAIL=$EMAIL
CADDY_GLOBAL_EXTRA=$_extra

# 端口：FRP_BIND_PORT 对公网开放；其余只在本机使用（网页转发端口由防火墙挡住）。修改后执行 frpauth restart
FRP_BIND_PORT=$BIND_PORT
FRP_VHOST_PORT=$VHOST_PORT
FRP_DASHBOARD_PORT=$DASHBOARD_PORT
FRP_AUTH_PLUGIN_PORT=$PLUGIN_PORT
FRP_AUTH_ADMIN_PORT=$ADMIN_PORT

# 家人一键安装 frpc 时下载的版本与地址（国内可换成镜像）
FRPC_VERSION=${FRPS_VERSION#v}
FRPC_DOWNLOAD_BASE=$FRPC_DOWNLOAD_BASE_DEFAULT

# 密钥：FRP_AUTH_SECRET_KEY 用于加密用户 token，丢失后无法恢复，请随 frpauth backup 一起备份
FRP_GLOBAL_TOKEN=$(rand_alnum 32)
FRP_DASHBOARD_PASSWORD=$(rand_alnum 32)
FRP_AUTH_SECRET_KEY=$(head -c 32 /dev/urandom | base64 | tr -d '\n')
EOF
	)
	chmod 600 "$INSTALL_DIR/.env"
	(umask 077 && mkdir -p "$INSTALL_DIR/data" "$INSTALL_DIR/backups" "$INSTALL_DIR/caddy/data" "$INSTALL_DIR/caddy/config")
	mkdir -p "$INSTALL_DIR/caddy/sites" "$INSTALL_DIR/caddy/srv"
	# frp-auth 镜像以 distroless 的 nonroot 用户（65532）运行
	if [ "$(id -u)" = 0 ]; then
		chown 65532:65532 "$INSTALL_DIR/data"
	else
		chmod 777 "$INSTALL_DIR/data"
	fi
	chmod 644 "$INSTALL_DIR/docker-compose.yml" "$INSTALL_DIR/frps.toml" "$INSTALL_DIR/Caddyfile"
}

install_frpauth() {
	mkdir -p "$BIN_DIR"
	# 把安装目录写进脚本，非默认目录也能直接用
	sed "s|^FRPAUTH_DIR=.*|FRPAUTH_DIR=\"\${FRPAUTH_DIR:-$INSTALL_DIR}\"|" "$INSTALL_DIR/frpauth" >"$BIN_DIR/frpauth"
	chmod 755 "$BIN_DIR/frpauth"
	rm -f "$INSTALL_DIR/frpauth"
}

# ---------- 6. 防火墙 ----------
setup_firewall() {
	if [ "$SKIP_FW" = 1 ]; then
		rm -f "$INSTALL_DIR/frp-auth-firewall.service"
		return
	fi
	if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -q 'Status: active'; then
		if confirm "检测到 ufw，是否自动放行 $BIND_PORT、80、443 与 $PORT_MIN-$PORT_MAX，并挡住 $VHOST_PORT？"; then
			ufw allow "$BIND_PORT/tcp" >/dev/null
			ufw allow 80/tcp >/dev/null
			ufw allow 443/tcp >/dev/null
			ufw allow "$PORT_MIN:$PORT_MAX/tcp" >/dev/null
			ufw allow "$PORT_MIN:$PORT_MAX/udp" >/dev/null
			ufw deny "$VHOST_PORT/tcp" >/dev/null
			say "ufw 已配置"
		fi
	elif command -v firewall-cmd >/dev/null 2>&1 && firewall-cmd --state >/dev/null 2>&1; then
		if confirm "检测到 firewalld，是否自动放行 $BIND_PORT、80、443 与 $PORT_MIN-$PORT_MAX？"; then
			for p in "$BIND_PORT/tcp" 80/tcp 443/tcp "$PORT_MIN-$PORT_MAX/tcp" "$PORT_MIN-$PORT_MAX/udp"; do
				firewall-cmd --permanent --add-port="$p" >/dev/null
			done
			firewall-cmd --reload >/dev/null
			say "firewalld 已配置（$VHOST_PORT 未放行，保持关闭）"
		fi
	elif command -v systemctl >/dev/null 2>&1 && command -v iptables >/dev/null 2>&1; then
		# 没有防火墙时，至少要挡住 frps 的网页转发端口：直连它会绕过 Caddy 的禁用与白名单检查
		sed "s/^Environment=BLOCK_PORTS=.*/Environment=BLOCK_PORTS=$VHOST_PORT,$DASHBOARD_PORT/" \
			"$INSTALL_DIR/frp-auth-firewall.service" >/etc/systemd/system/frp-auth-firewall.service
		systemctl daemon-reload
		systemctl enable --now frp-auth-firewall.service >/dev/null
		say "已安装 frp-auth-firewall 服务：挡住公网访问 $VHOST_PORT / $DASHBOARD_PORT"
	else
		warn "未找到 ufw / firewalld / iptables：请自行用防火墙挡住 $VHOST_PORT 端口"
	fi
	rm -f "$INSTALL_DIR/frp-auth-firewall.service"
}

main() {
	case "$VERSION" in *__*) say "frp-auth 安装（未发布的开发版，使用本地部署文件）" ;; *) say "frp-auth 安装（版本 $VERSION）" ;; esac
	check_system
	check_ports
	ask_questions
	echo
	echo "  frpc 连接地址：$FRP_HOST:$BIND_PORT"
	echo "  管理面板：    https://$PANEL_HOST"
	echo "  http 子域名： *.$SUB_HOST"
	echo "  端口范围：    $PORT_MIN-$PORT_MAX，时区 $TZ_ARG，安装到 $INSTALL_DIR"
	confirm "确认安装？" || die "已取消"
	check_dns
	fetch_files
	write_env
	install_frpauth
	setup_firewall
	say "启动服务（首次需要拉取镜像，约 1-3 分钟）"
	FRPAUTH_DIR="$INSTALL_DIR" "$BIN_DIR/frpauth" _up
	_code="$(FRPAUTH_DIR="$INSTALL_DIR" "$BIN_DIR/frpauth" setup-code 2>/dev/null || true)"
	cat <<EOF

========================================================
 安装完成

 管理面板：https://$PANEL_HOST
 一次性设置码：${_code:-（执行 frpauth setup-code 查看）}（24 小时内有效）

 请在云服务商的安全组 / 防火墙放行：
   TCP $BIND_PORT、80、443
   TCP + UDP $PORT_MIN-$PORT_MAX
 不要放行 $VHOST_PORT、$PLUGIN_PORT、$ADMIN_PORT、$DASHBOARD_PORT。

 日常管理：frpauth status | logs | backup | upgrade | restore
 密钥在 $INSTALL_DIR/.env，请定期执行 frpauth backup 并把备份文件保存到别处。
========================================================
EOF
}

main
