package provision

import (
	"bytes"
	"cmp"
	"debug/elf"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"github.com/user/versaDeploy/internal/config"
	"github.com/user/versaDeploy/internal/version"
)

// The optional monitor: `versa agent collect` (root, no network port) reads the server and
// sends the alerts; `versa agent serve` (its own unprivileged user) shows what the first
// one wrote, over HTTPS.
const (
	MonitorDir     = "/etc/versa-monitor"
	MonitorDataDir = "/var/lib/versa-monitor"
	MonitorPort    = 9000
)

// MonitorSettings is MonitorDir/config.json, read by both processes.
type MonitorSettings struct {
	Port            int      `json:"port,omitempty"` // 0: alerts only, no dashboard
	User            string   `json:"user,omitempty"`
	PasswordHash    string   `json:"password_hash,omitempty"` // bcrypt
	Allow           []string `json:"allow,omitempty"`
	Language        string   `json:"language,omitempty"`
	Vulnerabilities bool     `json:"vulnerabilities"`
	CertDir         string   `json:"cert_dir,omitempty"` // the domain's certificate, when it has one
	Manage          bool     `json:"manage,omitempty"`   // the collector runs the dashboard's actions
}

// MonitorProject is MonitorDir/projects/<name>.json (root only: the webhook is a secret).
type MonitorProject struct {
	Name       string              `json:"name"`
	RemotePath string              `json:"remote_path"`
	User       string              `json:"user,omitempty"` // deploy_user: the dashboard opens the files as this user
	WebhookURL string              `json:"webhook_url,omitempty"`
	ChatID     string              `json:"chat_id,omitempty"`
	Email      *config.EmailConfig `json:"email,omitempty"`
}

func (v Vars) monitorPort() int {
	if v.Monitor == nil {
		return 0
	}
	return cmp.Or(v.Monitor.Port, MonitorPort)
}

func (v Vars) monitorAllow() string {
	if v.Monitor == nil {
		return ""
	}
	return strings.Join(v.Monitor.Allow, " ")
}

// monitorVersion is what the monitor step leaves in MonitorDir/version.
func monitorVersion() string { return strings.TrimPrefix(version.Version, "v") }

func (v Vars) validateMonitor() error {
	if v.Alerts {
		n := v.Notifications
		if n.Email == nil && n.WebhookURL == "" {
			return fmt.Errorf("provision.alerts needs notifications.email or notifications.webhook_url in the environment")
		}
		if u, err := url.Parse(n.WebhookURL); n.WebhookURL != "" && (err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http") {
			return fmt.Errorf("notifications.webhook_url is not a URL")
		}
		if err := n.Email.Validate(); err != nil {
			return err
		}
	}
	m := v.Monitor
	if m == nil {
		if !v.Alerts {
			return fmt.Errorf("add provision.monitor (dashboard) or provision.alerts: true to deploy.yml")
		}
		return nil
	}
	switch p := v.monitorPort(); {
	case p < 1024 || p > 65535:
		return fmt.Errorf("provision.monitor.port must be 1024-65535 (got %d)", p)
	case len(m.Password) < 12:
		return fmt.Errorf("provision.monitor.password needs 12 characters or more: the dashboard is open to the internet (use ${MONITOR_PASS})")
	case len(m.Password) > 72:
		return fmt.Errorf("provision.monitor.password: 72 characters at most")
	case m.User != "" && !nameRe.MatchString(m.User):
		return fmt.Errorf("provision.monitor.user: letters, digits, . _ - (got %q)", m.User)
	case !slices.Contains([]string{"", "en", "es"}, m.Language):
		return fmt.Errorf("provision.monitor.language must be en or es (got %q)", m.Language)
	}
	for _, ip := range m.Allow {
		if net.ParseIP(ip) == nil {
			if _, _, err := net.ParseCIDR(ip); err != nil {
				return fmt.Errorf("provision.monitor.allow: %q is not an IP or CIDR", ip)
			}
		}
	}
	return nil
}

// monitorFiles are the monitor step's files in the bundle.
func (v Vars) monitorFiles() (Bundle, error) {
	cfg := MonitorSettings{Language: "en", Vulnerabilities: true}
	if m := v.Monitor; m != nil {
		hash, err := bcrypt.GenerateFromPassword([]byte(m.Password), 12)
		if err != nil {
			return nil, err
		}
		cfg.Port, cfg.User, cfg.PasswordHash = v.monitorPort(), cmp.Or(m.User, "admin"), string(hash)
		cfg.Allow, cfg.Language = m.Allow, cmp.Or(m.Language, "en")
		cfg.Manage = m.Manage
		cfg.Vulnerabilities = m.Vulnerabilities == nil || *m.Vulnerabilities
		if v.Domain != "" {
			cfg.CertDir = v.CertDir()
		}
	}
	p := MonitorProject{Name: v.Project, RemotePath: v.RemotePath, User: v.DeployUser}
	if v.Alerts {
		p.WebhookURL, p.ChatID, p.Email = v.Notifications.WebhookURL, v.Notifications.ChatID, v.Notifications.Email
	}
	b := Bundle{}
	for name, x := range map[string]any{"monitor.json": cfg, "monitor-project.json": p} {
		data, err := json.MarshalIndent(x, "", "  ")
		if err != nil {
			return nil, err
		}
		b[name] = append(data, '\n')
	}
	if bin := agentBinary(v.Arch); bin != nil {
		b["versa-agent"] = bin
	}
	return b, nil
}

// agentBinary returns this very program when the server can run it: a static Linux build
// for its architecture (the releases are). Otherwise nil, and the step downloads this
// version's release. VERSA_AGENT_BINARY names another file (development).
func agentBinary(arch string) []byte {
	file := os.Getenv("VERSA_AGENT_BINARY")
	if file == "" {
		file, _ = os.Executable()
	}
	data, err := os.ReadFile(file) //nolint:gosec // versa itself, or the user's own choice
	if err != nil {
		return nil
	}
	f, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		return nil // Windows, macOS
	}
	machine := map[string]elf.Machine{"x86_64": elf.EM_X86_64, "aarch64": elf.EM_AARCH64}[arch]
	if f.Machine != machine || machine == 0 || slices.ContainsFunc(f.Progs, func(p *elf.Prog) bool { return p.Type == elf.PT_INTERP }) {
		return nil
	}
	return data
}

// MonitorURL is where the dashboard answers.
func MonitorURL(host string, port int) string {
	return "https://" + net.JoinHostPort(host, fmt.Sprint(cmp.Or(port, MonitorPort)))
}

// MonitorStatusCommand prints the monitor's version, services and certificate fingerprint.
const MonitorStatusCommand = `[ -f ` + MonitorDir + `/version ] || { echo "The monitor isn't installed"; exit 1; }
echo "Version:   $(cat ` + MonitorDir + `/version)"
echo "Collector: $(systemctl is-active versa-monitor)"
[ -f /etc/systemd/system/versa-monitor-web.service ] && echo "Dashboard: $(systemctl is-active versa-monitor-web)"
[ -f ` + MonitorDir + `/tls/cert.pem ] && openssl x509 -in ` + MonitorDir + `/tls/cert.pem -noout -issuer -enddate -fingerprint -sha256
true`

// MonitorRemoveBundle uninstalls the monitor and its data.
func MonitorRemoveBundle() Bundle {
	common, _ := assets.ReadFile("scripts/common.sh")
	body, _ := assets.ReadFile("scripts/monitor.sh")
	return Bundle{"env": []byte("MONITOR_REMOVE=true\n"), "run.sh": slices.Concat(common, []byte("\nstep_monitor() {\n"), body, []byte("\n}\nstep_monitor\n"))}
}

// ServerSteps are the catalog steps the dashboard can install: they need nothing from a
// project's deploy.yml. A web server, PHP or a database belong to a project.
var ServerSteps = []string{"redis", "fail2ban", "ufw", "updates", "system", "python", "node"}

// ServerBundle installs one of ServerSteps. adminIP is never banned by fail2ban.
func ServerBundle(step, adminIP string, sshPort, cpus, memMB int) (Bundle, error) {
	if !slices.Contains(ServerSteps, step) {
		return nil, fmt.Errorf("%q can't be installed from the dashboard", step)
	}
	b, err := Build([]string{step}, Vars{SSHPort: sshPort, CPUs: cpus, MemMB: memMB, Swap: "auto", Redis: step == "redis", NodeMajor: Versions("node")[0]})
	if err != nil {
		return nil, err
	}
	if ip := net.ParseIP(adminIP); ip != nil {
		b["env"] = append(b["env"], []byte("ADMIN_IP="+ip.String()+"\n")...)
	}
	return b, nil
}

// PackageBundle installs one package of the server's repositories.
func PackageBundle(name string) (Bundle, error) {
	if !pkgNameRe.MatchString(name) || len(name) > 100 {
		return nil, fmt.Errorf("invalid package name %q", name)
	}
	return scriptBundle(fmt.Sprintf(`section 'Install %[1]s'
if package_installed %[1]s; then ok "Already installed"; return 0; fi
pkg_available %[1]s || die "%[1]s is not in this server's repositories"
pkg_install %[1]s
ok "Installed"
`, name)), nil
}

// SystemUpgradeBundle installs the pending updates, or only the security ones. Configs
// changed by hand are kept, and it never reboots.
func SystemUpgradeBundle(security bool) Bundle {
	only, flag := "", ""
	if security {
		only, flag = "1", " --security"
	}
	return scriptBundle(`section 'Upgrade'
if [ "$PKG_MGR" = apt ]; then
    if [ -n "` + only + `" ]; then
        pkgs="$(apt list --upgradable 2>/dev/null | grep -E '^[^/]+/[^ ]*-security' | cut -d/ -f1 | sort -u || true)"
        # shellcheck disable=SC2086 # one word per package
        if [ -n "$pkgs" ]; then apt-get install --only-upgrade -y -o Dpkg::Options::=--force-confold $pkgs; fi
    else
        apt-get upgrade -y --with-new-pkgs -o Dpkg::Options::=--force-confold
    fi
else
    dnf upgrade -y` + flag + `
fi
[ ! -f /var/run/reboot-required ] || warn 'A reboot is required to finish the upgrade'
ok 'Up to date'
`)
}

func scriptBundle(body string) Bundle {
	common, _ := assets.ReadFile("scripts/common.sh")
	return Bundle{"env": nil, "run.sh": slices.Concat(common, []byte("\nstep_main() {\n"+body+"}\nstep_main\n"))}
}
