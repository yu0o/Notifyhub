#!/bin/sh
set -eu

APP="notifyhub-lite"
SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
BIN="/usr/local/bin/${APP}"
APP_DIR="/opt/${APP}"
DATA_DIR="/var/lib/${APP}"
LOG_DIR="/var/log/${APP}"
CONF="/etc/conf.d/${APP}"
CONF_DIR="/etc/${APP}"
PASSWORD_FILE="${CONF_DIR}/admin_password"
STATE_FILE="${DATA_DIR}/state.json"
DB_FILE="${DATA_DIR}/messages.db"
SERVICE="/etc/init.d/${APP}"
RUN_USER="${RUN_USER:-notifyhub}"
HOST="${HOST:-0.0.0.0}"
PORT="${PORT:-8000}"

if [ "$(id -u)" -ne 0 ]; then
	echo "请用 root 运行：doas sh install-alpine.sh（或 sudo sh install-alpine.sh）" >&2
	exit 1
fi

case "$(uname -m)" in
	x86_64|amd64) ARCH="amd64" ;;
	aarch64|arm64) ARCH="arm64" ;;
	*) echo "暂不支持架构：$(uname -m)" >&2; exit 1 ;;
esac

BIN_SRC="${SCRIPT_DIR}/bin/${APP}-linux-${ARCH}"
if [ ! -f "$BIN_SRC" ]; then
	echo "找不到二进制：$BIN_SRC" >&2
	echo "请使用发布包里的 bin/ 目录，或在源码目录执行：CGO_ENABLED=0 GOOS=linux GOARCH=${ARCH} go build -trimpath -ldflags='-s -w' -o bin/${APP}-linux-${ARCH} ." >&2
	exit 1
fi

if command -v apk >/dev/null 2>&1; then
	echo "==> 安装 CA 证书"
	apk add --no-cache ca-certificates >/dev/null 2>&1 || echo "警告：ca-certificates 安装失败，SMTP TLS 可能无法验证证书"
fi

echo "==> 创建运行用户"
if ! id "$RUN_USER" >/dev/null 2>&1; then
	addgroup -S "$RUN_USER" >/dev/null 2>&1 || true
	adduser -S -D -H -s /sbin/nologin -G "$RUN_USER" -h "$DATA_DIR" "$RUN_USER" >/dev/null
fi
RUN_GROUP=$(id -gn "$RUN_USER")

echo "==> 安装程序"
mkdir -p "$APP_DIR" "$DATA_DIR" "$LOG_DIR" "$CONF_DIR"
if command -v rc-service >/dev/null 2>&1 && rc-service "$APP" status >/dev/null 2>&1; then
	echo "==> 停止旧服务（升级时避免二进制被占用）"
	rc-service "$APP" stop >/dev/null 2>&1 || true
fi
cp "$BIN_SRC" "$BIN"
chmod 0755 "$BIN"
chown root:root "$BIN"
chown -R "$RUN_USER:$RUN_GROUP" "$DATA_DIR" "$LOG_DIR"
chmod 0750 "$DATA_DIR" "$LOG_DIR" "$CONF_DIR"
chown root:root "$CONF_DIR"

echo "==> 初始化管理员密码"
if [ -f "$STATE_FILE" ]; then
	if [ -s "$PASSWORD_FILE" ]; then
		ADMIN_PASSWORD=$(cat "$PASSWORD_FILE")
	else
		ADMIN_PASSWORD=""
	fi
	echo "检测到已有状态文件，密码不会被重装覆盖"
else
	if [ -n "${NOTIFYHUB_ADMIN_PASSWORD:-}" ]; then
		ADMIN_PASSWORD="$NOTIFYHUB_ADMIN_PASSWORD"
	elif [ -s "$PASSWORD_FILE" ]; then
		ADMIN_PASSWORD=$(cat "$PASSWORD_FILE")
	else
		ADMIN_PASSWORD=$(head -c 240 /dev/urandom | LC_ALL=C tr -d -c 'A-Za-z0-9' | head -c 20)
		if [ -z "$ADMIN_PASSWORD" ]; then
			echo "无法生成随机密码" >&2
			exit 1
		fi
	fi
	printf '%s' "$ADMIN_PASSWORD" > "$PASSWORD_FILE"
	chmod 0600 "$PASSWORD_FILE"
	chown root:root "$PASSWORD_FILE"
fi

echo "==> 初始化状态文件"
if [ ! -f "$STATE_FILE" ]; then
	printf '%s' "$ADMIN_PASSWORD" | "$BIN" -init -state "$STATE_FILE" -password-stdin
	chown "$RUN_USER:$RUN_GROUP" "$STATE_FILE"
	chmod 0600 "$STATE_FILE"
else
	echo "保留已有配置和状态：$STATE_FILE"
fi
if [ -f "$DB_FILE" ]; then
	chown "$RUN_USER:$RUN_GROUP" "$DB_FILE"
	chmod 0600 "$DB_FILE" 2>/dev/null || true
fi

echo "==> 写入 OpenRC 配置"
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
	echo "保留已有配置：$CONF"
fi

echo "==> 注册 OpenRC 服务"
cp "${SCRIPT_DIR}/packaging/${APP}.openrc" "$SERVICE"
chmod 0755 "$SERVICE"
rc-update add "$APP" default >/dev/null 2>&1 || true
if rc-service "$APP" status >/dev/null 2>&1; then
	rc-service "$APP" restart
else
	rc-service "$APP" start
fi

sleep 1
if rc-service "$APP" status >/dev/null 2>&1; then
	STATUS="运行中"
else
	STATUS="未启动，请查看 ${LOG_DIR}/${APP}.err"
fi

echo
echo "=============================================="
echo " NotifyHub Lite 已安装"
echo " 状态：${STATUS}"
echo " 面板：http://${HOST}:${PORT}  （HOST 为 0.0.0.0 时用服务器 IP）"
echo " 密码：${PASSWORD_FILE}"
echo " 服务：rc-service ${APP} {start|stop|restart|status}"
echo " 配置：${CONF}"
echo " 数据：${STATE_FILE}"
echo " 消息：${DB_FILE}"
echo "=============================================="
echo
if [ -n "$ADMIN_PASSWORD" ]; then
	echo "初始密码：${ADMIN_PASSWORD}（若已在面板改过密码，以面板密码为准）"
else
	echo "初始密码：状态文件已存在，但 ${PASSWORD_FILE} 缺失；请沿用原密码或在面板外重置。"
fi
echo "提示：首次登录后请在面板里修改密码，并确认防火墙只开放必要端口。"
