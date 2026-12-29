# The optional monitor: a collector that runs as root and opens no port, and a dashboard
# that runs as its own user and reads what the collector writes. With provision.monitor.manage
# the collector also runs a fixed list of actions, asked through a local socket.
bin=/usr/local/libexec/versa-monitor
etc=/etc/versa-monitor
data=/var/lib/versa-monitor
muser=versa-monitor
sysd=/etc/systemd/system

# firewall rules carry this comment, so a new port or allow list replaces them
close_port() {
    local n
    if command -v ufw >/dev/null 2>&1; then
        while n="$(ufw status numbered 2>/dev/null | sed -n 's/^\[ *\([0-9]*\)\].*# versa-monitor$/\1/p' | tail -1)" && [ -n "$n" ]; do
            ufw --force delete "$n" >/dev/null
        done
    fi
    if service_active firewalld && [ -f "$etc/firewalld.rules" ]; then
        while read -r n; do firewall-cmd -q --permanent --remove-rich-rule="$n" 2>/dev/null || true; done < "$etc/firewalld.rules"
        firewall-cmd -q --reload
    fi
}

if [ "${MONITOR_REMOVE:-}" = true ]; then
    systemctl disable --now versa-monitor versa-monitor-web >/dev/null 2>&1 || true
    close_port
    rm -f "$sysd/versa-monitor.service" "$sysd/versa-monitor-web.service" "$bin"
    systemctl daemon-reload
    rm -rf "$etc" "$data"
    if id "$muser" >/dev/null 2>&1; then userdel "$muser"; fi
    ok "Monitor removed"
    return 0
fi

[ -d /run/systemd/system ] || die "the monitor needs systemd"
if [ "$MONITOR_PORT" != 0 ]; then
    used="$(ss -ltnpH "sport = :${MONITOR_PORT}" 2>/dev/null | sed -n 's/.*users:(("\([^"]*\)".*/\1/p' | head -1)"
    [ -z "$used" ] || [ "$used" = versa-monitor ] || die "port ${MONITOR_PORT} is used by ${used}: set another provision.monitor.port"
fi

mkdir -p "$(dirname "$bin")"
if [ -f versa-agent ]; then
    install -m 755 versa-agent "$bin.new"
else
    case "$(uname -m)" in x86_64) arch=amd64 ;; aarch64) arch=arm64 ;; *) die "no versa build for $(uname -m)" ;; esac
    command -v curl >/dev/null 2>&1 || pkg_install curl
    url="https://github.com/kriollo/versaDeploy/releases/download/v${VERSA_VERSION}/versa_linux_${arch}"
    info "Downloading versa ${VERSA_VERSION} (${arch})..."
    curl -fsSL -o "$bin.new" "$url" || die "download failed: ${url}"
    want="$(curl -fsSL "${url}.sha256" | cut -d' ' -f1)" || true
    if [ -z "$want" ] || [ "$want" != "$(sha256sum "$bin.new" | cut -d' ' -f1)" ]; then rm -f "$bin.new"; die "checksum mismatch: ${url}"; fi
    chmod 755 "$bin.new"
fi
"$bin.new" agent --help >/dev/null 2>&1 || { rm -f "$bin.new"; die "this server can't run the monitor (versa ${VERSA_VERSION})"; }
mv "$bin.new" "$bin"
if selinux_on; then restorecon "$bin"; fi

id "$muser" >/dev/null 2>&1 || useradd --system --no-create-home --home-dir "$data" --shell "$(command -v nologin || echo /bin/false)" "$muser"
install -d -m 755 "$etc" "$etc/projects"
install -d -m 750 -o root -g "$muser" "$etc/tls"
# setgid: what root writes here is readable by the dashboard's user and nobody else
install -d -m 2750 -o root -g "$muser" "$data"
install -m 600 monitor-project.json "$etc/projects/${PROJECT_NAME}.json"
# a project that only wants alerts leaves another project's dashboard as it is
if [ "$MONITOR_PORT" != 0 ] || [ ! -f "$etc/config.json" ]; then
    install -m 640 -o root -g "$muser" monitor.json "$etc/config.json"
fi

cat > "$sysd/versa-monitor.service" <<UNIT
# Generado por versaDeploy (provision.monitor / provision.alerts)
[Unit]
Description=versa monitor: collects the server's state and sends alerts
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=${bin} agent collect
Restart=always
RestartSec=10
Nice=10
IOSchedulingClass=idle
UMask=0027
MemoryMax=256M
ProtectSystem=full
ProtectHome=read-only
ProtectKernelModules=yes
ProtectClock=yes
ReadWritePaths=${etc}
RuntimeDirectory=versa-monitor

[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
systemctl enable versa-monitor >/dev/null 2>&1
systemctl restart versa-monitor
if [ "$MONITOR_PORT" = 0 ]; then
    echo "$VERSA_VERSION" > "$etc/version"
    sleep 2; service_active versa-monitor || die "the monitor didn't start — journalctl -u versa-monitor -n 30"
    ok "Alerts active (checked every minute)"
    return 0
fi

cat > "$sysd/versa-monitor-web.service" <<UNIT
# Generado por versaDeploy (provision.monitor)
[Unit]
Description=versa monitor: dashboard
After=network.target versa-monitor.service

[Service]
User=${muser}
ExecStart=${bin} agent serve
Restart=always
RestartSec=5
MemoryMax=128M
TasksMax=64
NoNewPrivileges=yes
CapabilityBoundingSet=
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectProc=invisible
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
RestrictNamespaces=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallFilter=@system-service
SystemCallArchitectures=native

[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
systemctl enable versa-monitor-web >/dev/null 2>&1
systemctl restart versa-monitor-web

echo "$MONITOR_PORT $MONITOR_ALLOW" > "$etc/firewall"
close_port
if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -q '^Status: active'; then
    if [ -z "$MONITOR_ALLOW" ]; then ufw allow "${MONITOR_PORT}/tcp" comment versa-monitor >/dev/null; fi
    for ip in $MONITOR_ALLOW; do ufw allow from "$ip" to any port "$MONITOR_PORT" proto tcp comment versa-monitor >/dev/null; done
elif service_active firewalld; then
    : > "$etc/firewalld.rules"
    [ -n "$MONITOR_ALLOW" ] || echo "rule port port=\"${MONITOR_PORT}\" protocol=\"tcp\" accept" >> "$etc/firewalld.rules"
    for ip in $MONITOR_ALLOW; do
        fam=ipv4; case "$ip" in *:*) fam=ipv6 ;; esac
        echo "rule family=\"${fam}\" source address=\"${ip}\" port port=\"${MONITOR_PORT}\" protocol=\"tcp\" accept" >> "$etc/firewalld.rules"
    done
    while read -r rule; do firewall-cmd -q --permanent --add-rich-rule="$rule"; done < "$etc/firewalld.rules"
    firewall-cmd -q --reload
fi

# the certificate is written by the collector when it starts
for _ in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do [ -f "$etc/tls/key.pem" ] && break; sleep 1; done
[ -f "$etc/tls/key.pem" ] || { journalctl -u versa-monitor -n 20 --no-pager || true; die "the collector didn't start"; }
sleep 1
service_active versa-monitor-web || { journalctl -u versa-monitor-web -n 20 --no-pager || true; die "the dashboard didn't start"; }
echo "$VERSA_VERSION" > "$etc/version"
ok "Dashboard: https://${DOMAIN:-$(hostname -f 2>/dev/null || hostname)}:${MONITOR_PORT}"
openssl x509 -in "$etc/tls/cert.pem" -noout -checkend 0 >/dev/null || warn "its certificate has expired"
info "Certificate: $(openssl x509 -in "$etc/tls/cert.pem" -noout -fingerprint -sha256)"
