# Security updates installed every day. Never reboots: `versa doctor` and the Services
# view say when a reboot is pending.
if [ "$PKG_MGR" = apt ]; then
    pkg_install unattended-upgrades
    # the package's own config picks the origins: the distro's security updates, not the
    # third-party repositories (PHP, PostgreSQL)
    cat > /etc/apt/apt.conf.d/20auto-upgrades <<'APT_EOF'
APT::Periodic::Update-Package-Lists "1";
APT::Periodic::Unattended-Upgrade "1";
APT::Periodic::AutocleanInterval "7";
APT_EOF
    systemctl enable --now unattended-upgrades >/dev/null 2>&1 || warn "unattended-upgrades could not be started"
    systemctl enable --now apt-daily.timer apt-daily-upgrade.timer >/dev/null 2>&1 || warn "apt's daily timers could not be enabled"
    unattended-upgrade --dry-run >/dev/null 2>&1 || warn "unattended-upgrade --dry-run failed: check /etc/apt/apt.conf.d"
else
    pkg_install dnf-automatic
    f=/etc/dnf/automatic.conf
    sed -i -e 's/^upgrade_type\s*=.*/upgrade_type = security/' -e 's/^apply_updates\s*=.*/apply_updates = yes/' "$f"
    grep -q '^upgrade_type = security' "$f" && grep -q '^apply_updates = yes' "$f" || die "couldn't set ${f}"
    # this timer reads apply_updates; -install would also work but ignores the file
    systemctl enable --now dnf-automatic.timer >/dev/null 2>&1 || warn "dnf-automatic.timer could not be enabled"
fi
ok "Security updates are installed every day (no automatic reboot)"
