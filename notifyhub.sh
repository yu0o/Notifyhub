#!/bin/sh
# NotifyHub Lite 管理脚本
# 作者：李安之 · https://github.com/yu0o/Notifyhub
#
# 用法：sudo sh notifyhub.sh
# 功能：安装 / 卸载 / 更新；自动识别架构与 OpenRC/systemd；安装后开机自启。

set -u

APP="notifyhub-lite"
REPO_URL="https://github.com/yu0o/Notifyhub"
RELEASE_BASE="https://github.com/yu0o/Notifyhub/releases/latest/download"

BIN="/usr/local/bin/${APP}"
APP_DIR="/opt/${APP}"
DATA_DIR="/var/lib/${APP}"
LOG_DIR="/var/log/${APP}"
CONF_DIR="/etc/${APP}"
PASSWORD_FILE="${CONF_DIR}/admin_password"
STATE_FILE="${DATA_DIR}/state.json"
DB_FILE="${DATA_DIR}/messages.db"
RUN_USER="${RUN_USER:-notifyhub}"
RUN_GROUP=""
HOST="${HOST:-0.0.0.0}"
PORT="${PORT:-8000}"

ARCH=""
SERVICE_TYPE=""
GH_ACCEL=""
TMP_DIR=""

info()  { printf '\033[36m==>\033[0m %s\n' "$*"; }
ok()    { printf '\033[32m[OK]\033[0m %s\n' "$*"; }
warn()  { printf '\033[33m[!]\033[0m %s\n' "$*"; }
error() { printf '\033[31m[错误]\033[0m %s\n' "$*" >&2; }

die() {
	error "$*"
	exit 1
}

cleanup() {
	[ -n "${TMP_DIR:-}" ] && rm -rf "$TMP_DIR"
}
trap cleanup EXIT HUP INT TERM

require_root() {
	if [ "$(id -u)" -ne 0 ]; then
		die "请使用 root 运行：sudo sh $0（Alpine 可用 doas sh $0）"
		return 1
	fi
}

detect_platform() {
	case "$(uname -m)" in
		x86_64|amd64) ARCH="amd64" ;;
		aarch64|arm64) ARCH="arm64" ;;
		*) die "暂不支持当前架构：$(uname -m)（仅支持 amd64 / arm64）" ;;
	esac

	if command -v rc-service >/dev/null 2>&1 && command -v rc-update >/dev/null 2>&1; then
		SERVICE_TYPE="openrc"
	elif command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
		SERVICE_TYPE="systemd"
	else
		die "未检测到 OpenRC 或 systemd，无法自动安装服务。"
	fi
}

ensure_deps() {
	if command -v curl >/dev/null 2>&1; then
		return 0
	fi
	info "未检测到 curl，正在安装"
	if command -v apk >/dev/null 2>&1; then
		apk add --no-cache curl ca-certificates >/dev/null 2>&1 || die "curl 安装失败，请先执行：apk add curl ca-certificates"
	elif command -v apt-get >/dev/null 2>&1; then
		apt-get update >/dev/null 2>&1 || true
		apt-get install -y curl ca-certificates >/dev/null 2>&1 || die "curl 安装失败，请先安装 curl"
	elif command -v dnf >/dev/null 2>&1; then
		dnf install -y curl ca-certificates >/dev/null 2>&1 || die "curl 安装失败，请先安装 curl"
	elif command -v yum >/dev/null 2>&1; then
		yum install -y curl ca-certificates >/dev/null 2>&1 || die "curl 安装失败，请先安装 curl"
	else
		die "无法自动安装 curl，请手动安装后重试。"
	fi
}

ask_accel() {
	GH_ACCEL=""
	printf '\nGitHub 加速地址（例：https://ghproxy.net；直接回车不使用）: '
	read -r GH_ACCEL || GH_ACCEL=""
	GH_ACCEL=$(printf '%s' "$GH_ACCEL" | sed 's/^[[:space:]]*//; s/[[:space:]]*$//')
	if [ -n "$GH_ACCEL" ]; then
		ok "使用 GitHub 加速：$GH_ACCEL"
	else
		info "使用 GitHub 直连"
	fi
}

proxy_url() {
	_url="$1"
	if [ -z "$GH_ACCEL" ]; then
		printf '%s' "$_url"
		return 0
	fi
	case "$GH_ACCEL" in
		*'{url}'*)
			printf '%s' "$GH_ACCEL" | sed "s|{url}|$_url|g"
			;;
		*)
			printf '%s/%s' "${GH_ACCEL%/}" "$_url"
			;;
	esac
}

download() {
	_url="$1"
	_out="$2"
	_real_url=$(proxy_url "$_url")
	if ! curl -fL --progress-bar --retry 2 --connect-timeout 15 --max-time 300 \
		-H 'Cache-Control: no-cache' \
		-A 'NotifyHub-Manager/1.0' \
		-o "$_out" "$_real_url"; then
		return 1
	fi
}

download_release() {
	TMP_DIR=$(mktemp -d) || die "无法创建临时目录"
	ASSET="${APP}-linux-${ARCH}"
	CHECKSUMS="checksums.txt"

	info "下载 ${ASSET}"
	download "${RELEASE_BASE}/${ASSET}" "${TMP_DIR}/${ASSET}" || die "二进制下载失败，请检查网络或加速地址。"
	BIN_FILE="${TMP_DIR}/${ASSET}"

	if download "${RELEASE_BASE}/${CHECKSUMS}" "${TMP_DIR}/${CHECKSUMS}" >/dev/null 2>&1; then
		EXPECTED=$(awk -v f="$ASSET" '$2 == f { print $1; exit }' "${TMP_DIR}/${CHECKSUMS}" 2>/dev/null || true)
		if [ -n "$EXPECTED" ] && command -v sha256sum >/dev/null 2>&1; then
			ACTUAL=$(sha256sum "$BIN_FILE" | awk '{print $1}')
			if [ "$ACTUAL" != "$EXPECTED" ]; then
				die "SHA256 校验失败，下载文件可能不完整。"
			fi
			ok "SHA256 校验通过"
		else
			warn "未找到当前架构的校验值，跳过 SHA256 校验"
		fi
	else
		warn "未获取 checksums.txt，跳过 SHA256 校验"
	fi
}

service_active() {
	if [ "$SERVICE_TYPE" = "openrc" ]; then
		rc-service "$APP" status >/dev/null 2>&1
	else
		systemctl is-active --quiet "$APP" 2>/dev/null
	fi
}

service_stop() {
	if [ "$SERVICE_TYPE" = "openrc" ]; then
		if rc-service "$APP" status >/dev/null 2>&1; then
			rc-service "$APP" stop >/dev/null 2>&1 || true
		fi
	else
		if systemctl is-active --quiet "$APP" 2>/dev/null; then
			systemctl stop "$APP" >/dev/null 2>&1 || true
		fi
	fi
}

service_start() {
	if [ "$SERVICE_TYPE" = "openrc" ]; then
		if rc-service "$APP" status >/dev/null 2>&1; then
			rc-service "$APP" restart
		else
			rc-service "$APP" start
		fi
	else
		if systemctl is-active --quiet "$APP" 2>/dev/null; then
			systemctl restart "$APP"
		else
			systemctl start "$APP"
		fi
	fi
}

service_enable() {
	if [ "$SERVICE_TYPE" = "openrc" ]; then
		rc-update add "$APP" default >/dev/null 2>&1 || true
	else
		systemctl daemon-reload
		systemctl enable "$APP" >/dev/null 2>&1 || true
	fi
}

prepare_user_dirs() {
	info "创建运行用户和数据目录"
	mkdir -p "$APP_DIR" "$DATA_DIR" "$LOG_DIR" "$CONF_DIR"

	if ! id "$RUN_USER" >/dev/null 2>&1; then
		if [ "$SERVICE_TYPE" = "openrc" ]; then
			addgroup -S "$RUN_USER" >/dev/null 2>&1 || true
			adduser -S -D -H -s /sbin/nologin -G "$RUN_USER" -h "$DATA_DIR" "$RUN_USER" >/dev/null 2>&1 || true
		else
			useradd --system --home-dir "$DATA_DIR" --shell /sbin/nologin --user-group "$RUN_USER" >/dev/null 2>&1 || true
		fi
	fi

	if ! id "$RUN_USER" >/dev/null 2>&1; then
		die "创建运行用户 ${RUN_USER} 失败"
	fi
	RUN_GROUP=$(id -gn "$RUN_USER")

	chown -R "$RUN_USER:$RUN_GROUP" "$DATA_DIR" "$LOG_DIR" 2>/dev/null || true
	chmod 0750 "$DATA_DIR" "$LOG_DIR" "$CONF_DIR" 2>/dev/null || true
	chown root:root "$CONF_DIR" 2>/dev/null || true
}

install_binary() {
	info "安装二进制到 ${BIN}"
	cp "$BIN_FILE" "$BIN"
	chmod 0755 "$BIN"
	chown root:root "$BIN" 2>/dev/null || true
}

init_state() {
	if [ -f "$STATE_FILE" ]; then
		info "检测到已有状态文件，保留账号、Token 和 SMTP 配置"
		if [ ! -s "$PASSWORD_FILE" ]; then
			warn "未找到 ${PASSWORD_FILE}；请沿用原管理员密码。"
		fi
	else
		info "初始化管理员账号"
		if [ -n "${NOTIFYHUB_ADMIN_PASSWORD:-}" ]; then
			ADMIN_PASSWORD="$NOTIFYHUB_ADMIN_PASSWORD"
		elif [ -s "$PASSWORD_FILE" ]; then
			ADMIN_PASSWORD=$(cat "$PASSWORD_FILE")
		else
			ADMIN_PASSWORD=$(head -c 240 /dev/urandom | LC_ALL=C tr -d -c 'A-Za-z0-9' | head -c 20)
			if [ -z "$ADMIN_PASSWORD" ]; then
				die "无法生成随机管理员密码"
			fi
			printf '%s' "$ADMIN_PASSWORD" > "$PASSWORD_FILE"
			chmod 0600 "$PASSWORD_FILE"
			chown root:root "$PASSWORD_FILE" 2>/dev/null || true
		fi

		printf '%s' "$ADMIN_PASSWORD" | "$BIN" -init -state "$STATE_FILE" -password-stdin || die "初始化状态文件失败"
		chown "$RUN_USER:$RUN_GROUP" "$STATE_FILE" 2>/dev/null || true
		chmod 0600 "$STATE_FILE"
	fi

	if [ -f "$DB_FILE" ]; then
		chown "$RUN_USER:$RUN_GROUP" "$DB_FILE" 2>/dev/null || true
		chmod 0600 "$DB_FILE" 2>/dev/null || true
	fi
}

write_openrc_service() {
	CONF="/etc/conf.d/${APP}"
	SERVICE="/etc/init.d/${APP}"

	if [ ! -f "$CONF" ]; then
		cat > "$CONF" <<EOF
HOST="${HOST}"
PORT="${PORT}"
STATE_FILE="${STATE_FILE}"
DB_FILE="${DB_FILE}"
RUN_USER="${RUN_USER}"
TZ="${TZ:-Asia/Shanghai}"
EOF
		chmod 0644 "$CONF"
	else
		info "保留已有 OpenRC 配置：$CONF"
	fi

	cat > "$SERVICE" <<EOF
#!/sbin/openrc-run

name="NotifyHub Lite"
description="Webhook to SMTP notification gateway"

[ -f "/etc/conf.d/\${RC_SVCNAME}" ] && . "/etc/conf.d/\${RC_SVCNAME}"

HOST="\${HOST:-127.0.0.1}"
PORT="\${PORT:-8000}"
STATE_FILE="\${STATE_FILE:-/var/lib/notifyhub-lite/state.json}"
DB_FILE="\${DB_FILE:-/var/lib/notifyhub-lite/messages.db}"
RUN_USER="\${RUN_USER:-notifyhub}"
TZ="\${TZ:-Asia/Shanghai}"
export TZ

command="/usr/local/bin/notifyhub-lite"
command_args="-addr \${HOST}:\${PORT} -state \${STATE_FILE} -db \${DB_FILE}"
command_user="\${RUN_USER}"
directory="/var/lib/notifyhub-lite"

supervisor="supervise-daemon"
respawn_delay=5
respawn_max=0
output_log="/var/log/notifyhub-lite/notifyhub-lite.log"
error_log="/var/log/notifyhub-lite/notifyhub-lite.err"
pidfile="/run/notifyhub-lite.pid"

depend need net

start_pre() {
	checkpath --directory --mode 0750 --owner "\${command_user}" "\${directory}"
	checkpath --file --mode 0640 --owner "\${command_user}" "\${output_log}"
	checkpath --file --mode 0640 --owner "\${command_user}" "\${error_log}"
}
EOF
	chmod 0755 "$SERVICE"
	service_enable
}

write_systemd_service() {
	CONF="/etc/default/${APP}"
	SERVICE="/etc/systemd/system/${APP}.service"

	if [ ! -f "$CONF" ]; then
		cat > "$CONF" <<EOF
HOST="${HOST}"
PORT="${PORT}"
STATE_FILE="${STATE_FILE}"
DB_FILE="${DB_FILE}"
TZ="Asia/Shanghai"
EOF
		chmod 0644 "$CONF"
	else
		info "保留已有 systemd 配置：$CONF"
	fi

	cat > "$SERVICE" <<EOF
[Unit]
Description=NotifyHub Lite - Webhook to SMTP gateway
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=${RUN_USER}
Group=${RUN_GROUP}
Environment=HOST=${HOST}
Environment=PORT=${PORT}
Environment=STATE_FILE=${STATE_FILE}
Environment=DB_FILE=${DB_FILE}
Environment=TZ=Asia/Shanghai
EnvironmentFile=-/etc/default/${APP}
ExecStart=/bin/sh -c 'exec /usr/local/bin/${APP} -addr "\${HOST}:\${PORT}" -state "\${STATE_FILE}" -db "\${DB_FILE}"'
Restart=on-failure
RestartSec=5
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=${DATA_DIR} ${LOG_DIR}
LimitNOFILE=65535

[Install]
WantedBy=multi-user.target
EOF
	chmod 0644 "$SERVICE"
	service_enable
}

write_service() {
	if [ "$SERVICE_TYPE" = "openrc" ]; then
		write_openrc_service
	else
		write_systemd_service
	fi
}

show_result() {
	sleep 1
	if service_active; then
		STATUS="运行中"
	else
		STATUS="未启动"
		warn "服务启动失败，请查看日志："
		if [ "$SERVICE_TYPE" = "openrc" ]; then
			printf '  tail -n 50 %s/notifyhub-lite.err\n' "$LOG_DIR"
		else
			printf '  journalctl -u %s -n 50\n' "$APP"
		fi
	fi

	printf '\n'
	printf '============================================\n'
	printf ' NotifyHub Lite 已安装\n'
	printf ' 状态：%s\n' "$STATUS"
	printf ' 面板：http://%s:%s （HOST 为 0.0.0.0 时使用服务器 IP）\n' "$HOST" "$PORT"
	printf ' 密码文件：%s\n' "$PASSWORD_FILE"
	if [ "$SERVICE_TYPE" = "openrc" ]; then
		printf ' 服务：rc-service %s {start|stop|restart|status}\n' "$APP"
		printf ' 自启：已加入 default 运行级别\n'
	else
		printf ' 服务：systemctl {start|stop|restart|status} %s\n' "$APP"
		printf ' 自启：已执行 systemctl enable\n'
	fi
	printf ' 数据：%s\n' "$STATE_FILE"
	printf ' 消息：%s\n' "$DB_FILE"
	printf '============================================\n'
	if [ -n "${ADMIN_PASSWORD:-}" ]; then
		printf ' 初始密码：%s（首次登录后请修改）\n' "$ADMIN_PASSWORD"
	else
		printf ' 初始密码：沿用原有配置，未重置。\n'
	fi
	printf '\n'
}

install_app() {
	require_root
	ensure_deps
	ask_accel
	download_release
	prepare_user_dirs

	service_stop
	install_binary
	init_state
	write_service
	service_start
	show_result
}

update_app() {
	require_root
	ensure_deps

	if [ ! -x "$BIN" ]; then
		warn "未检测到已安装的 ${BIN}"
		if confirm "是否现在安装？" "Y"; then
			install_app
		fi
		return 0
	fi

	ask_accel

	# 允许通过相同 checksum 判断是否已是最新，但没有 checksum 时也会正常更新。
	download_release

	if command -v sha256sum >/dev/null 2>&1; then
		CURRENT_HASH=$(sha256sum "$BIN" | awk '{print $1}')
		NEW_HASH=$(sha256sum "$BIN_FILE" | awk '{print $1}')
		if [ "$CURRENT_HASH" = "$NEW_HASH" ]; then
			ok "当前已是最新版本，无需更新"
			return 0
		fi
	fi

	info "停止服务并备份旧二进制"
	service_stop
	cp "$BIN" "${BIN}.bak" 2>/dev/null || true

	info "替换二进制"
	install_binary
	if id "$RUN_USER" >/dev/null 2>&1; then
		RUN_GROUP=$(id -gn "$RUN_USER" 2>/dev/null || true)
		chown "$RUN_USER:$RUN_GROUP" "$DATA_DIR" "$LOG_DIR" 2>/dev/null || true
	fi

	info "启动服务"
	service_start
	sleep 1

	if service_active; then
		rm -f "${BIN}.bak"
		ok "更新完成"
		if [ "$SERVICE_TYPE" = "openrc" ]; then
			printf ' 状态查看：rc-service %s status\n' "$APP"
		else
			printf ' 状态查看：systemctl status %s\n' "$APP"
		fi
	else
		warn "新版本启动失败，正在回滚"
		service_stop
		if [ -f "${BIN}.bak" ]; then
			cp "${BIN}.bak" "$BIN"
			chmod 0755 "$BIN"
			chown root:root "$BIN" 2>/dev/null || true
			service_start >/dev/null 2>&1 || true
			warn "已回滚到旧版本，请检查日志后重试。"
		else
			warn "未找到备份，无法回滚，请检查日志。"
		fi
		return 1
	fi
}

confirm() {
	_msg="$1"
	_default="${2:-N}"
	printf '%s' "$_msg"
	if [ "$_default" = "Y" ]; then
		printf ' [Y/n]: '
	else
		printf ' [y/N]: '
	fi
	read -r _ans || _ans=""
	[ -z "$_ans" ] && _ans="$_default"
	case "$_ans" in
		y|Y|yes|YES) return 0 ;;
		*) return 1 ;;
	esac
}

uninstall_app() {
	require_root

	if [ ! -x "$BIN" ] && [ ! -f "/etc/systemd/system/${APP}.service" ] && [ ! -f "/etc/init.d/${APP}" ]; then
		warn "未检测到 NotifyHub Lite，可能已经卸载。"
		return 0
	fi

	if ! confirm "确认卸载 NotifyHub Lite？" "N"; then
		info "已取消"
		return 0
	fi

	info "停止并移除服务"
	if [ "$SERVICE_TYPE" = "openrc" ]; then
		rc-service "$APP" stop >/dev/null 2>&1 || true
		rc-update del "$APP" default >/dev/null 2>&1 || true
		rm -f "/etc/init.d/${APP}" "/etc/conf.d/${APP}"
	else
		systemctl stop "$APP" >/dev/null 2>&1 || true
		systemctl disable "$APP" >/dev/null 2>&1 || true
		rm -f "/etc/systemd/system/${APP}.service" "/etc/default/${APP}"
		systemctl daemon-reload >/dev/null 2>&1 || true
	fi

	rm -f "$BIN" "${BIN}.bak"
	rm -rf "$APP_DIR" "$LOG_DIR"

	if confirm "是否同时删除数据（账号、Token、SMTP 配置、消息库）？" "N"; then
		rm -rf "$DATA_DIR" "$CONF_DIR"
		if id "$RUN_USER" >/dev/null 2>&1; then
			if command -v deluser >/dev/null 2>&1; then
				deluser "$RUN_USER" >/dev/null 2>&1 || true
			elif command -v userdel >/dev/null 2>&1; then
				userdel "$RUN_USER" >/dev/null 2>&1 || true
			fi
		fi
		ok "服务和数据已删除"
	else
		ok "服务已卸载，数据已保留：$DATA_DIR"
		printf ' 密码文件保留：%s\n' "$PASSWORD_FILE"
	fi
}

pause() {
	printf '\n按 Enter 返回菜单...'
	read -r _ || true
}

show_menu() {
	printf '\n'
	printf '============================================\n'
	printf '  NotifyHub Lite 管理脚本\n'
	printf '  李安之 · %s\n' "$REPO_URL"
	printf '  系统：%s  架构：%s\n' "$SERVICE_TYPE" "$ARCH"
	printf '============================================\n'
	printf '  1) 安装\n'
	printf '  2) 卸载\n'
	printf '  3) 更新\n'
	printf '  0) 退出\n'
	printf '============================================\n'
	printf '请输入选项 [0-3]: '
}

main() {
	require_root
	detect_platform

	while :; do
		show_menu
		read -r CHOICE || exit 0
		case "$CHOICE" in
			1) install_app; pause ;;
			2) uninstall_app; pause ;;
			3) update_app; pause ;;
			0) info "退出"; exit 0 ;;
			*) warn "无效选项，请输入 0-3"; ;;
		esac
	done
}

main "$@"
