#!/bin/sh
set -eu

# Install the RelayBot tarball layout into /opt/relaybot and enable the two
# systemd units. Run from the unpacked release directory as root.
if [ "$(id -u)" -ne 0 ]; then
    echo "install.sh must run as root" >&2
    exit 1
fi

ROOT=${RELAYBOT_ROOT:-/opt/relaybot}
CONF=/etc/relaybot
HERE=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)

install -d -m 0755 "$ROOT"
install -m 0755 "$HERE/relaybot" "$ROOT/relaybot"

# 许可文本随发行包分发，安装到程序目录旁边。
install -m 0644 "$HERE/LICENSE" "$ROOT/LICENSE"
install -m 0644 "$HERE/THIRD_PARTY_NOTICES.md" "$ROOT/THIRD_PARTY_NOTICES.md"
install -d -m 0755 "$ROOT/licenses"
cp -R "$HERE/licenses/." "$ROOT/licenses/"
chown -R root:root "$ROOT/licenses"
chmod -R a+rX "$ROOT/licenses"

if ! id relaybot >/dev/null 2>&1; then
    if command -v useradd >/dev/null 2>&1; then
        useradd --system --home "$ROOT" --shell /usr/sbin/nologin relaybot
    else
        adduser --system --home "$ROOT" --no-create-home --shell /usr/sbin/nologin relaybot
    fi
fi

install -d -o relaybot -g relaybot -m 0700 "$ROOT/data" "$ROOT/logs"
install -d -m 0750 -o root -g relaybot "$CONF"

# One random token, shared by the host and the runner. The files are only
# readable by root and the relaybot group. Never print the token.
if [ ! -f "$CONF/runner.env" ]; then
    TOKEN=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
    cat >"$CONF/host.env" <<EOF
RELAYBOT_DATA_DIR=$ROOT/data
RELAYBOT_LOG_DIR=$ROOT/logs
RELAYBOT_LISTEN=auto
RELAYBOT_PLUGIN_RUNNER_URL=http://127.0.0.1:8791
RELAYBOT_PLUGIN_RUNNER_TOKEN=$TOKEN
EOF
    cat >"$CONF/runner.env" <<EOF
RELAYBOT_RUNNER_LISTEN=127.0.0.1:8791
RELAYBOT_RUNNER_TOKEN=$TOKEN
RELAYBOT_PACKAGE_ROOT=$ROOT/data/packages
RELAYBOT_RUNNER_DATA_DIR=$ROOT/data/plugins
RELAYBOT_RUNNER_LOG_DIR=$ROOT/logs/plugins
EOF
    chown root:relaybot "$CONF/host.env" "$CONF/runner.env"
    chmod 0640 "$CONF/host.env" "$CONF/runner.env"
fi

install -m 0644 "$HERE/relaybot.service" /etc/systemd/system/relaybot.service
install -m 0644 "$HERE/relaybot-runner.service" /etc/systemd/system/relaybot-runner.service
systemctl daemon-reload
systemctl enable --now relaybot.service
systemctl enable --now relaybot-runner.service

echo "RelayBot installed in $ROOT"
echo "First run: sudo cat $ROOT/data/setup-token.txt"
echo "Setup page: http://127.0.0.1:8090/setup"
echo "If that port was busy, the host picked another loopback port;"
echo "read the actual listen address from $ROOT/data/runtime.json."
echo "Edit $CONF/host.env to pin a port or change the data directory."
