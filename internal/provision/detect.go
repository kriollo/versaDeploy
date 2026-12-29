package provision

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	versassh "github.com/user/versaDeploy/internal/ssh"
)

// Service states reported by detection.
const (
	Absent    = "absent"
	Installed = "installed" // present; for daemons: not running
	Active    = "active"    // daemon running
)

// State is the detected state of one service.
type State struct {
	Status  string
	Version string
}

// Upgrade is one pending apt upgrade.
type Upgrade struct {
	Pkg, From, To string
	Security      bool
}

// Report is everything one detection round-trip learns about the server.
type Report struct {
	Services       map[string]State
	PHPVersion     string // php-fpm version found on the server, e.g. "8.4"
	Apt            bool   // apt-get available: installs and upgrades are supported
	Dnf            bool   // dnf available (RHEL family 8+): installs are supported, upgrades aren't
	Yum            bool   // yum available (also on dnf servers, as an alias)
	OSID           string // ID from /etc/os-release
	Upgrades       []Upgrade
	RebootRequired bool
	RebootPkgs     []string
	Unattended     string // active | inactive | "" (not installed)
	AptAge         int64  // seconds since the last apt index refresh, -1 unknown
	Vhost          string // nginx | apache when a vhost for the project exists
	Sites          []Site // vhosts enabled on the server (every app it hosts)
	BackupLast     string // newest dump in remote_path/backups, "name size"
	ProjectSite    string // site file serving remote_path when not named after the project
	CPUs           int    // online CPUs
	MemMB          int    // RAM
	Arch           string // uname -m
}

// Site is one enabled vhost.
type Site struct {
	File  string
	Names string // server_name / ServerName
	Root  string
}

// DetectParams names what the probe looks for.
type DetectParams struct {
	Project    string
	RemotePath string
	DeployUser string
	AppService string
	// The project's PHP version and Node major (provision.php_version / node_major):
	// the php and node rows report those, not another project's version.
	PHPVersion string
	NodeMajor  string
	// Packages (provision.packages): the base step is pending while one is missing
	Packages []string
}

// detectScript avoids non-POSIX tools so it runs on old servers. sbin is added to PATH
// because nginx/apache2/php-fpm live there and the deploy user's PATH usually lacks it.
const detectScript = `PATH=$PATH:/usr/sbin:/sbin:/usr/local/sbin
has() { command -v "$1" >/dev/null 2>&1; }
svc() { # id "units" version present
  if [ "$4" != 1 ]; then echo "svc_$1=absent $3"; return; fi
  s=installed
  for u in $2; do
    if [ -d /run/systemd/system ]; then systemctl is-active --quiet "$u" 2>/dev/null && s=active
    elif service "$u" status >/dev/null 2>&1; then s=active; fi
  done
  echo "svc_$1=$s $3"
}
[ -f /etc/os-release ] && echo "os_id=$(. /etc/os-release; echo $ID)"
echo "cpus=$(grep -c '^processor' /proc/cpuinfo 2>/dev/null)"
echo "mem_kb=$(awk '/^MemTotal:/{print $2}' /proc/meminfo 2>/dev/null)"
has apt-get && echo "apt=1"
has dnf && echo "dnf=1"
has yum && echo "yum=1"
# base: the essentials, and provision.packages ($pkgs) — one added later makes it pending
miss=""
for pk in $pkgs; do
  if has dpkg-query; then dpkg-query -W -f='${Status}' "$pk" 2>/dev/null | grep -q "ok installed" || miss="$miss $pk"
  elif has rpm; then rpm -q "$pk" >/dev/null 2>&1 || miss="$miss $pk"; fi
done
if [ -n "$miss" ]; then echo "svc_base=absent (missing:$miss)"
elif has curl && has git && has unzip; then echo "svc_base=installed"; fi
has nginx && svc nginx nginx "$(nginx -v 2>&1 | sed 's|.*/||')" 1
if has apache2; then svc apache apache2 "$( (apache2ctl -v || apache2 -v) 2>/dev/null | sed -n 's|^Server version: Apache/\([^ ]*\).*|\1|p')" 1
elif has httpd; then svc apache httpd "$(httpd -v 2>/dev/null | sed -n 's|^Server version: Apache/\([^ ]*\).*|\1|p')" 1; fi
fpm=""
if [ -n "$phpv" ]; then has php-fpm$phpv && fpm=$phpv
else for v in 8.5 8.4 8.3 8.2 8.1 8.0 7.4; do if has php-fpm$v; then fpm=$v; break; fi; done; fi
others=$(for f in /usr/sbin/php-fpm[0-9]*; do [ -x "$f" ] && echo "${f#/usr/sbin/php-fpm}"; done | grep -vx "$fpm" | tr '\n' ' ')
if [ -n "$fpm" ]; then echo "php_fpm=$fpm"; svc php "php$fpm-fpm" "$(php-fpm$fpm -v 2>/dev/null | head -1 | awk '{print $2}')" 1
elif has php-fpm; then fv=$(php-fpm -v 2>/dev/null | head -1 | awk '{print $2}'); echo "php_fpm=$(echo "$fv" | cut -d. -f1,2)"; svc php php-fpm "$fv" 1
elif [ -n "$others" ]; then echo "svc_php=absent (other projects: $others)"
elif has php && ! grep -qs 'frankenphp php-cli' "$(command -v php)"; then echo "svc_php=absent $(php -v 2>/dev/null | head -1 | awk '{print $2}') (cli only)"; fi
# FrankenPHP: running = the project's service is up
[ -x /usr/local/bin/frankenphp ] && svc frankenphp "$app" "$(/usr/local/bin/frankenphp version 2>/dev/null | awk '{print $2, $3, $4}')" 1
if has certbot; then echo "svc_ssl=installed $(certbot --version 2>&1 | awk '{print $2}')"
elif ls /etc/ssl/versa/*/fullchain.pem >/dev/null 2>&1; then echo "svc_ssl=installed self-signed"; fi
pgv=$(psql --version 2>/dev/null | awk '{print $3}')
if ls -d /usr/lib/postgresql/*/bin/postgres >/dev/null 2>&1 || has postgres || has postmaster; then svc postgres postgresql "$pgv" 1; fi
if has mariadbd || has mysqld; then svc mariadb "mariadb mysql mysqld" "$(mysql --version 2>/dev/null | sed 's/^mysql *//')" 1; fi
has redis-server && svc redis "redis-server redis" "$(redis-server --version 2>/dev/null | sed -n 's/.*v=\([^ ]*\).*/\1/p')" 1
# dragonfly --version is colored: "dragonfly ESC[0;32mv2.1-<sha>ESC[m"
{ has dragonfly || [ -x /usr/local/bin/dragonfly ]; } && svc dragonfly dragonfly "$( (dragonfly --version || /usr/local/bin/dragonfly --version) 2>/dev/null | head -1 | awk '{print $2}' | tr -d '\033' | sed 's/\[[0-9;]*m//g; s/-.*//')" 1
if has python3; then pv=$(python3 -V 2>&1 | awk '{print $2}')
  if python3 -c 'import ensurepip' >/dev/null 2>&1; then echo "svc_python=installed $pv"; else echo "svc_python=absent $pv (no venv)"; fi; fi
# Node: the project's major, the server's node or /opt/versa/node-<major> (node.sh)
nv=$(node -v 2>/dev/null)
if [ -n "$nodem" ] && [ -x "/opt/versa/node-$nodem/bin/node" ]; then echo "svc_node=installed $(/opt/versa/node-$nodem/bin/node -v)"
elif [ -n "$nv" ] && { [ -z "$nodem" ] || [ "$(echo "$nv" | sed 's/^v//; s/\..*//')" = "$nodem" ]; }; then echo "svc_node=installed $nv"
elif [ -n "$nv" ]; then echo "svc_node=absent (server: $nv)"; fi
if [ -n "$app" ] && [ -f "/etc/systemd/system/$app.service" ]; then svc app_service "$app" "$app" 1; fi
[ -n "$user" ] && id "$user" >/dev/null 2>&1 && echo "svc_deploy_user=installed $user"
# this project's file (sudoers.sh): another project's rules don't cover its services. When
# sudoers.d can't be read (RHEL, as the deploy user), the user's rules stand in.
sf="/etc/sudoers.d/$(printf '%s-%s' "$user" "$proj" | tr -c 'A-Za-z0-9_-' '_')"
if [ -n "$user" ] && { [ -f "$sf" ] || { [ ! -x /etc/sudoers.d ] && [ "$(id -un)" = "$user" ] && sudo -n -l 2>/dev/null | grep -q systemctl; }; }; then echo "svc_sudoers=installed"; fi
[ -f /etc/sysctl.d/60-versa.conf ] && echo "svc_system=installed $(awk 'NR>1 {s+=$3} END {printf "swap %d MB", s/1024}' /proc/swaps 2>/dev/null)"
[ -f /etc/ssh/sshd_config.d/00-versa.conf ] && echo "svc_ssh_hardening=installed"
if grep -qs 'Unattended-Upgrade "1"' /etc/apt/apt.conf.d/20auto-upgrades || systemctl is-enabled --quiet dnf-automatic.timer 2>/dev/null; then echo "svc_updates=installed"; fi
# the monitor is one per server; each project adds its own file
if [ -f /etc/versa-monitor/version ]; then
  if [ -f "/etc/versa-monitor/projects/$proj.json" ]; then svc monitor versa-monitor "$(cat /etc/versa-monitor/version)" 1; else echo "svc_monitor=absent (installed by another project)"; fi
fi
echo "arch=$(uname -m)"
[ -d "$p" ] && echo "svc_dirs=installed $p"
has ufw && svc ufw ufw "" 1
has fail2ban-client && svc fail2ban fail2ban "$(fail2ban-client --version 2>/dev/null | head -1 | sed 's/^[^0-9]*//')" 1
if [ -n "$proj" ] && [ -f "/etc/cron.d/versa-$(echo "$proj" | tr . _)" ]; then echo "svc_cron=installed $(grep -c "^[@0-9*]" "/etc/cron.d/versa-$(echo "$proj" | tr . _)") job(s)"; fi
if [ -n "$proj" ] && [ -f "/etc/systemd/system/versa-backup-$proj.timer" ]; then svc backup "versa-backup-$proj.timer" "" 1; fi
if [ -d "$p/backups" ]; then b=$(ls -1t "$p/backups" 2>/dev/null | head -1); [ -n "$b" ] && echo "backup_last=$b $(du -h "$p/backups/$b" 2>/dev/null | cut -f1)"; fi
for f in /etc/nginx/sites-enabled/* /etc/apache2/sites-enabled/* /etc/nginx/conf.d/*.conf; do
  [ -f "$f" ] || continue
  n=$(sed -n -e 's/^[[:space:]]*server_name[[:space:]]*\([^;]*\);.*/\1/p' -e 's/^[[:space:]]*ServerName[[:space:]]*\([^[:space:]]*\).*/\1/p' "$f" | head -1)
  case $f in /etc/nginx/conf.d/*) [ -n "$n" ] || continue ;; esac # RHEL's sites; skip global snippets
  r=$(sed -n -e 's/^[[:space:]]*root[[:space:]]*\([^;]*\);.*/\1/p' -e 's/^[[:space:]]*DocumentRoot[[:space:]]*\([^[:space:]]*\).*/\1/p' "$f" | head -1)
  echo "site=$(basename "$f")|$n|$r"
done
if [ -n "$proj" ]; then
  if [ -f "/etc/nginx/sites-available/$proj" ] || [ -f "/etc/nginx/conf.d/$proj.conf" ]; then echo "vhost=nginx"; elif [ -f "/etc/apache2/sites-available/$proj.conf" ]; then echo "vhost=apache"; fi
fi
if has apt-get; then
  apt list --upgradable 2>/dev/null | sed -n 's|^\([^ ]*/.*upgradable.*\)$|upg \1|p'
  [ -f /var/run/reboot-required ] && echo "reboot=1" && echo "reboot_pkgs=$(cat /var/run/reboot-required.pkgs 2>/dev/null | tr '\n' ' ')"
  [ -f /usr/bin/unattended-upgrade ] && if systemctl is-active --quiet unattended-upgrades 2>/dev/null; then echo "unattended=active"; else echo "unattended=inactive"; fi
  [ -f /var/cache/apt/pkgcache.bin ] && echo "apt_age=$(( $(date +%s) - $(stat -c %Y /var/cache/apt/pkgcache.bin) ))"
fi
true`

// DetectScript returns the probe script for p.
func DetectScript(p DetectParams) string {
	q := versassh.ShellQuote
	// they reach a shell probe: only well-formed versions
	phpv, nodem := p.PHPVersion, p.NodeMajor
	if !phpVersionRe.MatchString(phpv) {
		phpv = ""
	}
	if !regexp.MustCompile(`^\d+$`).MatchString(nodem) {
		nodem = ""
	}
	var pkgs []string
	for _, pk := range p.Packages {
		if pkgNameRe.MatchString(pk) {
			pkgs = append(pkgs, pk)
		}
	}
	return "proj=" + q(p.Project) + "; p=" + q(p.RemotePath) + "; user=" + q(p.DeployUser) + "; app=" + q(p.AppService) +
		"; phpv=" + q(phpv) + "; nodem=" + q(nodem) + "; pkgs=" + q(strings.Join(pkgs, " ")) + "\n" + detectScript
}

// Detect probes the server in one round-trip.
func Detect(client *versassh.Client, p DetectParams) (*Report, error) {
	out, err := client.ExecuteCommand(DetectScript(p))
	if err != nil && out == "" {
		return nil, err
	}
	r := ParseReport(out)
	r.matchProjectSite(p.RemotePath)
	return r, nil
}

// matchProjectSite finds a vhost made by hand or by certbot under another name, by its
// document root.
func (r *Report) matchProjectSite(remotePath string) {
	if r.Vhost != "" || remotePath == "" {
		return
	}
	for _, s := range r.Sites {
		if underDir(s.Root, remotePath) {
			r.Vhost = siteServer(s.File, r)
			r.ProjectSite = s.File
			return
		}
	}
}

func underDir(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

// siteServer guesses which web server owns a site file.
func siteServer(file string, r *Report) string {
	if strings.HasSuffix(file, ".conf") && r.Get("apache").Status != Absent {
		return "apache"
	}
	if r.Get("nginx").Status != Absent {
		return "nginx"
	}
	return "apache"
}

// CanInstall reports whether the install scripts support this server's package manager.
func (r *Report) CanInstall() bool { return r.Apt || r.Dnf }

// ParseReport parses the probe output.
func ParseReport(out string) *Report {
	r := &Report{Services: map[string]State{}, AptAge: -1}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		// the server controls this text and the TUI prints it: no escape sequences
		line = strings.Map(func(r rune) rune {
			if r < 0x20 && r != '\t' || r == 0x7f || r >= 0x80 && r < 0xa0 {
				return -1
			}
			return r
		}, line)
		if rest, ok := strings.CutPrefix(line, "upg "); ok {
			if u, ok := parseUpgrade(rest); ok {
				r.Upgrades = append(r.Upgrades, u)
			}
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if id, ok := strings.CutPrefix(k, "svc_"); ok {
			st, ver, _ := strings.Cut(v, " ")
			r.Services[id] = State{Status: st, Version: strings.TrimSpace(ver)}
			continue
		}
		switch k {
		case "cpus":
			r.CPUs, _ = strconv.Atoi(v)
		case "mem_kb":
			kb, _ := strconv.Atoi(v)
			r.MemMB = kb / 1024
		case "arch":
			r.Arch = v
		case "os_id":
			r.OSID = v
		case "apt":
			r.Apt = v == "1"
		case "dnf":
			r.Dnf = v == "1"
		case "yum":
			r.Yum = v == "1"
		case "php_fpm":
			if phpVersionRe.MatchString(v) { // ends up in unit names of root scripts
				r.PHPVersion = v
			}
		case "reboot":
			r.RebootRequired = v == "1"
		case "reboot_pkgs":
			r.RebootPkgs = strings.Fields(v)
		case "unattended":
			r.Unattended = v
		case "apt_age":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				r.AptAge = n
			}
		case "vhost":
			r.Vhost = v
		case "backup_last":
			r.BackupLast = v
		case "site":
			f := strings.SplitN(v, "|", 3)
			for len(f) < 3 {
				f = append(f, "")
			}
			r.Sites = append(r.Sites, Site{File: f[0], Names: strings.TrimSpace(f[1]), Root: strings.TrimSpace(f[2])})
		}
	}
	return r
}

// parseUpgrade parses one `apt list --upgradable` line:
// nginx/noble-updates,noble-security 1.24.0-2ubuntu7.1 amd64 [upgradable from: 1.24.0-2ubuntu7]
func parseUpgrade(line string) (Upgrade, bool) {
	f := strings.Fields(line)
	if len(f) < 2 {
		return Upgrade{}, false
	}
	pkg, suites, ok := strings.Cut(f[0], "/")
	if !ok || !debPkgRe.MatchString(pkg) {
		return Upgrade{}, false
	}
	u := Upgrade{Pkg: pkg, To: f[1], Security: strings.Contains(suites, "-security")}
	if i := strings.Index(line, "from: "); i >= 0 {
		u.From = strings.TrimSuffix(strings.TrimSpace(line[i+6:]), "]")
	}
	return u, true
}

// Get returns the state of id, Absent when it wasn't reported.
func (r *Report) Get(id string) State {
	if s, ok := r.Services[id]; ok && s.Status != "" {
		return s
	}
	return State{Status: Absent}
}

// UpgradesFor returns the pending upgrades owned by service id.
func (r *Report) UpgradesFor(id string) []Upgrade {
	svc, ok := Lookup(id)
	if !ok {
		return nil
	}
	var out []Upgrade
	for _, u := range r.Upgrades {
		if svc.Owns(u.Pkg, r.PHPVersion) {
			out = append(out, u)
		}
	}
	return out
}

// SecurityUpgrades returns the pending security upgrades (any package).
func (r *Report) SecurityUpgrades() []Upgrade {
	var out []Upgrade
	for _, u := range r.Upgrades {
		if u.Security {
			out = append(out, u)
		}
	}
	return out
}

// CertExpiry checks the certificate a domain serves on :443, from this machine.
// It reports what visitors get, so it needs no access to /etc/letsencrypt.
func CertExpiry(domain string) (exp time.Time, untrusted bool, err error) {
	dial := func(insecure bool) (*tls.Conn, error) {
		d := &net.Dialer{Timeout: 5 * time.Second}
		return tls.DialWithDialer(d, "tcp", net.JoinHostPort(domain, "443"), &tls.Config{ServerName: domain, InsecureSkipVerify: insecure}) //nolint:gosec // only reads the expiry of a cert this machine doesn't trust
	}
	conn, err := dial(false)
	var unknown x509.UnknownAuthorityError
	if errors.As(err, &unknown) {
		// self-signed (ssl_self_signed) or a private CA: still worth showing its expiry
		untrusted = true
		conn, err = dial(true)
	}
	if err != nil {
		return time.Time{}, false, err
	}
	defer conn.Close()
	return conn.ConnectionState().PeerCertificates[0].NotAfter, untrusted, nil
}
