#!/bin/sh
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)

if [ "$(id -u)" -ne 0 ]; then
	echo "请用 root 运行：sudo sh install.sh" >&2
	exit 1
fi

# Alpine / OpenRC
if command -v apk >/dev/null 2>&1 && command -v rc-service >/dev/null 2>&1; then
	exec sh "${SCRIPT_DIR}/install-alpine.sh"
fi

# Debian / Ubuntu / RHEL / Rocky / Alma / CentOS Stream 等 systemd 发行版
if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
	exec sh "${SCRIPT_DIR}/install-systemd.sh"
fi

cat >&2 <<'EOF'
没有检测到 OpenRC 或 systemd。
可以手动运行：
  /usr/local/bin/notifyhub-lite -addr 0.0.0.0:8000 \
    -state /var/lib/notifyhub-lite/state.json \
    -db /var/lib/notifyhub-lite/messages.db
首次运行前需要：
  notifyhub-lite -init -state /var/lib/notifyhub-lite/state.json -password-stdin
EOF
exit 1
