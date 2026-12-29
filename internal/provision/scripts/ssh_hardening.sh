# SSH with keys only. versa itself signs in with a key, so this very session proves that
# one works; people who sign in with a password must add their key first.
main=/etc/ssh/sshd_config
dir=/etc/ssh/sshd_config.d
conf="$dir/00-versa.conf"
grep -qiE '^[[:space:]]*Include[[:space:]]+(/etc/ssh/)?sshd_config\.d/' "$main" || die "this sshd doesn't read ${dir} (OpenSSH 8.2+): set PasswordAuthentication no in ${main} by hand"
# reads it all: with grep -q sshd dies of SIGPIPE now and then, and pipefail reports it
sshd_has() { sshd -T 2>/dev/null | grep -x "$1" >/dev/null; }
mkdir -p /run/sshd # sshd -t needs it; missing while Ubuntu's ssh.socket is idle
# two-factor logins ask for the code through keyboard-interactive
if ! sshd_has 'authenticationmethods any'; then
    die "sshd uses AuthenticationMethods (two-factor?): SSH left as it is"
fi
sshd_has 'pubkeyauthentication yes' || die "sshd doesn't accept keys: SSH left as it is"
old=""; [ -f "$conf" ] && { old="$(mktemp)"; cp "$conf" "$old"; }
undo() { if [ -n "$old" ]; then cp "$old" "$conf"; else rm -f "$conf"; fi; }
root_login="$(sshd -T 2>/dev/null | awk '$1=="permitrootlogin" {print $2}')"
# sshd keeps the first value it reads: 00- goes before the provider's files (cloud-init
# turns passwords back on in 50-cloud-init.conf)
cat > "$conf" <<'SSHD_EOF'
# Generado por versaDeploy (provision.ssh_hardening)
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitEmptyPasswords no
LoginGraceTime 30
X11Forwarding no
SSHD_EOF
chmod 600 "$conf"
# an admin's "no" is stricter: it stays
[ "$root_login" = no ] || echo "PermitRootLogin prohibit-password" >> "$conf"
if ! sshd -t 2>&1; then undo; die "sshd rejected ${conf} — previous config restored"; fi
if ! sshd_has 'passwordauthentication no'; then
    undo; die "another setting in ${main} comes first and allows passwords — nothing changed"
fi
unit=sshd; [ "$PKG_MGR" != apt ] || unit=ssh
# open sessions stay up
if service_active "$unit"; then systemctl reload "$unit" || { undo; systemctl reload "$unit" || true; die "sshd could not be reloaded — previous config restored"; }; fi
[ -z "$old" ] || rm -f "$old"
ok "SSH: keys only, root only with a key (${conf})"
