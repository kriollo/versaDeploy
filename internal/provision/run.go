package provision

import (
	"bytes"
	"cmp"
	"embed"
	"fmt"
	"io"
	"maps"
	"net"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/user/versaDeploy/internal/config"
	versassh "github.com/user/versaDeploy/internal/ssh"
)

//go:embed scripts/*.sh templates/*.tmpl
var assets embed.FS

var templates = template.Must(template.ParseFS(assets, "templates/*.tmpl"))

// FrankenPHPConfig is the project's FrankenPHP config, installed by the frankenphp step.
func FrankenPHPConfig(project string) string { return "/etc/frankenphp/" + project + ".Caddyfile" }

// FrankenPHPExec is the command line of the FrankenPHP service (deploy.yml services).
func FrankenPHPExec(project string) string {
	return "/usr/local/bin/frankenphp run --config " + FrankenPHPConfig(project)
}

// FrankenPHPTLSConfig is the config of the project's on-demand TLS server.
func FrankenPHPTLSConfig(project string) string {
	return "/etc/frankenphp/" + project + "-tls.Caddyfile"
}

// FrankenPHPTLSExec is the command line of the on-demand TLS service.
func FrankenPHPTLSExec(project string) string {
	return "/usr/local/bin/frankenphp run --config " + FrankenPHPTLSConfig(project) + " --adapter caddyfile"
}

// FrankenPHPResetSocket is the project's owner-only socket that runs opcache_reset().
func FrankenPHPResetSocket(remotePath string) string {
	return path.Join(remotePath, ".frankenphp-opcache.sock")
}

// FrankenPHPReload is what deploys run instead of restarting FrankenPHP (services[].reload):
// opcache_reset(), which PHP applies once no script is running, so no request is
// dropped. The new release already runs without it (opcache.revalidate_path).
func FrankenPHPReload(remotePath string) string {
	return "curl -fsS --unix-socket " + FrankenPHPResetSocket(remotePath) + " http://localhost/"
}

// Vars are the parameters of an install run. They reach the scripts as shell variables.
type Vars struct {
	Project    string
	Domain     string
	WebServer  string // apache | nginx
	PHPVersion string
	RemotePath string
	DocRoot    string // relative to RemotePath, default DefaultDocRoot
	DeployUser string
	Database   string // postgres | mariadb | none
	DBName     string
	DBUser     string
	DBPassword string
	AdminEmail string
	SSHPort    int    // port of the admin connection, kept open by UFW
	PubKey     string // added to the deploy user's authorized_keys
	Backend    string // php | python | go | node (first detected)
	ProxyPort  int    // reverse proxy target; 0 = PHP-FPM
	AppService string // name of the app's service (deploy.yml services), for detection and logs
	// ServicesSudoers is the script printing the sudoers lines `services` need
	// (deployer.SudoersScript); the sudoers step installs them.
	ServicesSudoers string
	// ServicesInstall is the script installing their init files as root
	// (deployer.ServiceInstallScript): deploys only restart them.
	ServicesInstall string
	NodeMajor       string
	// PythonVersion is installed next to the system Python ("" = system python3)
	PythonVersion string
	Redis         bool
	Dragonfly     bool // Redis-compatible server instead of Redis
	// RedisMaxmemory/RedisPolicy apply to a Redis installed by this run (an existing one keeps its config)
	RedisMaxmemory string
	RedisPolicy    string
	PGExtensions   []string // CREATE EXTENSION as postgres in DBName ("vector" also installs pgvector)
	ProxyPaths     []config.ProxyPath
	FrankenPHP     bool     // PHP app runs on FrankenPHP (a service on ProxyPort) instead of PHP-FPM
	Aliases        []string // extra server names (www.example.com, other.com)
	// ResetDBPassword sets DBPassword on an existing DB user; by default an existing
	// user keeps its password, so other apps using it don't lose access.
	ResetDBPassword bool
	BackupKeep      int      // daily DB backups kept (default 7)
	SSLSelfSigned   bool     // ssl step: self-signed certificate instead of Let's Encrypt
	Fail2banIgnore  []string // IPs/CIDRs fail2ban never bans (besides localhost and the admin)
	Packages        []string // extra system packages (base step)
	Cron            []string // "<schedule> <command>" lines (cron step)
	NginxRate       string   // this project's limit per IP ("500r/s"); "" = the shared zone
	NginxBurst      int      // limit_req burst (0 = 50)
	// NginxWorkerConnections is server-wide, so the nginx step only ever raises it.
	NginxWorkerConnections int
	OnDemandTLS            *config.OnDemandTLS // customer domains on a FrankenPHP in :443
	Timezone               string              // PHP and the backup timer
	BackupTime             string              // "HH:MM" in Timezone
	BackupUpload           string              // off-server copy: run as DeployUser with $BACKUP_FILE
	HSTSPreload            bool
	Tuning                 config.TuningConfig
	Tune                   Tuned // Tuning resolved for this server
	CPUs, MemMB            int   // the server's: they size the services this run installs
	Arch                   string
	PostgresVersion        string // a fresh PostgreSQL's major ("" = the distro's)
	MariaDBVersion         string
	Swap                   string // auto | 2G
	Alerts                 bool
	Monitor                *config.MonitorConfig
	Notifications          config.NotificationConfig
}

// LimitZone is the limit_req zone of the vhost: the project's own when it sets a rate,
// so one app's event doesn't change the limits of the others on the server.
func (v Vars) LimitZone() string {
	if v.NginxRate == "" {
		return "general"
	}
	return "versa_" + nginxIdent.ReplaceAllString(v.Project, "_")
}

// LimitBurst is the limit_req burst of the vhost.
func (v Vars) LimitBurst() int {
	if v.NginxBurst > 0 {
		return v.NginxBurst
	}
	return 50
}

var nginxIdent = regexp.MustCompile(`[^A-Za-z0-9_]`)

// ProjectBinDir holds the project's own `php`, `node`, `npm`… (its versions, next to
// other projects' on the same server): versa puts it
// first in PATH for hooks, cron jobs, services and versa exec.
func ProjectBinDir(remotePath string) string { return path.Clean(remotePath) + "/.versa/bin" }

// ProjectPATH is the shell prefix that runs a command with ProjectBinDir first in PATH
// (harmless when the directory doesn't exist).
func ProjectPATH(remotePath string) string {
	return "export PATH=" + versassh.ShellQuote(ProjectBinDir(remotePath)) + `:"$PATH" && `
}

// DefaultDocRoot is where releases keep the app code (versaDeploy uploads it under app/).
const DefaultDocRoot = "current/app"

// DocRootPath is the absolute document root.
func (v Vars) DocRootPath() string {
	d := strings.Trim(v.DocRoot, "/")
	if d == "" {
		d = DefaultDocRoot
	}
	return path.Join(v.RemotePath, d)
}

var identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

var emailRe = regexp.MustCompile(`^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+$`)

// Values the server reports end up in root scripts: accept only what apt and
// systemd can actually print.
var (
	phpVersionRe = regexp.MustCompile(`^\d+\.\d+$`)
	debPkgRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]+$`)
)

// pkgNameRe: apt and rpm package names (rpm allows upper case: perl-Data-Dumper)
var pkgNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+._-]*$`)

// cronRe: "<min> <hour> <day> <month> <weekday> <command>" or "@daily <command>". Letters
// only as month/day names, so a 4-field typo can't turn the command into the weekday.
var cronRe = func() *regexp.Regexp {
	f := `(?i:[0-9*/,-]|jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec|sun|mon|tue|wed|thu|fri|sat)+`
	return regexp.MustCompile(`^\s*(@[a-z]+|(?:` + f + `\s+){4}` + f + `)\s+(\S.*?)\s*$`)
}()

var cronKeywords = []string{"@reboot", "@yearly", "@annually", "@monthly", "@weekly", "@daily", "@midnight", "@hourly"}

// cronLine splits a provision.cron entry. The command can't hold a line break or an
// unescaped % (cron turns % into newlines).
func cronLine(l string) (schedule, cmd string, err error) {
	m := cronRe.FindStringSubmatch(l)
	switch {
	case m == nil:
		return "", "", fmt.Errorf(`want "<minute> <hour> <day> <month> <weekday> <command>" or "@daily <command>"`)
	case strings.HasPrefix(m[1], "@") && !slices.Contains(cronKeywords, m[1]):
		return "", "", fmt.Errorf("unknown schedule %s", m[1])
	case strings.ContainsAny(m[2], "\r\n") || strings.Contains(strings.ReplaceAll(m[2], `\%`, ""), "%"):
		return "", "", fmt.Errorf(`the command can't hold line breaks or %% (write \%%)`)
	}
	return strings.Join(strings.Fields(m[1]), " "), m[2], nil
}

// CronFile is the project's crontab in /etc/cron.d (Debian's run-parts skips names with dots).
func CronFile(project string) string {
	return "/etc/cron.d/versa-" + strings.ReplaceAll(project, ".", "_")
}

// cronTab renders CronFile: every job runs as the deploy user in the live release's app dir.
func (v Vars) cronTab() string {
	var b strings.Builder
	// the project's own php/node come first, as in hooks and services
	fmt.Fprintf(&b, "# Generado por versaDeploy — %s (provision.cron)\nSHELL=/bin/sh\nPATH=%s:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\n", v.Project, ProjectBinDir(v.RemotePath))
	dir := versassh.ShellQuote(path.Join(v.RemotePath, DefaultDocRoot)) // the app, whatever the doc root
	for _, l := range v.Cron {
		if sched, cmd, err := cronLine(l); err == nil {
			// umask 002: what the jobs create stays writable for PHP-FPM (same group)
			fmt.Fprintf(&b, "%s %s cd %s && umask 002 && %s\n", sched, v.DeployUser, dir, cmd)
		}
	}
	return b.String()
}

// pathRe: remote_path and doc_root end up in vhosts and root scripts
var pathRe = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// systemDirs are never a remote_path: the dirs step chowns it to the deploy user.
var systemDirs = map[string]bool{"bin": true, "boot": true, "dev": true, "etc": true, "lib": true,
	"lib64": true, "proc": true, "root": true, "run": true, "sbin": true, "sys": true, "usr": true}

func checkRemotePath(p string) error {
	c := path.Clean(p)
	parts := strings.Split(strings.Trim(c, "/"), "/")
	switch {
	case !strings.HasPrefix(p, "/") || !pathRe.MatchString(p):
		return fmt.Errorf("remote_path must be an absolute path of letters, digits, . _ - /")
	case len(parts) < 2 || systemDirs[parts[0]] || c == "/var/lib" || c == "/var/log":
		return fmt.Errorf("remote_path %q is a system directory: use one for the project, e.g. /var/www/app", p)
	}
	return nil
}

// Validate checks the vars the selected steps need. Names end up in config files and
// SQL, so they are restricted to safe characters.
func (v Vars) Validate(steps []string) error {
	need := func(cond bool, msg string) error {
		if !cond {
			return fmt.Errorf("%s", msg)
		}
		return nil
	}
	for _, s := range steps {
		var err error
		switch s {
		case "php":
			err = need(v.PHPVersion != "", "php_version is required (e.g. 8.4)")
		case "frankenphp":
			if err = need(v.WebServer == "nginx", "FrankenPHP is served behind nginx (web_server: nginx)"); err == nil {
				err = need(v.ProxyPort > 0 && v.AppService != "", "proxy_port and the app service are required")
			}
			if err == nil {
				// unix socket paths are limited to 107 bytes
				err = need(len(FrankenPHPResetSocket(v.RemotePath)) < 100, "remote_path is too long for FrankenPHP's socket (keep it under 75 characters)")
			}
		case "apache", "nginx", "ssl":
			if err = need(nameRe.MatchString(v.Domain), "domain is required (e.g. app.example.com)"); err == nil && s != "ssl" && v.ProxyPort == 0 {
				err = need(v.PHPVersion != "", "php_version is required for a PHP-FPM vhost (or set proxy_port)")
			}
		case "postgres", "mariadb":
			// the password is checked on the server: an existing user doesn't need one
			if err = need(identRe.MatchString(v.DBName) && identRe.MatchString(v.DBUser), "db_name and db_user must be letters, digits or _"); err == nil && v.ResetDBPassword {
				err = need(v.DBPassword != "", "db_password is required to reset the password")
			}
		case "deploy_user":
			if err = need(nameRe.MatchString(v.DeployUser), "deploy_user is required"); err == nil {
				err = need(strings.HasPrefix(strings.TrimSpace(v.PubKey), "ssh-") || strings.HasPrefix(strings.TrimSpace(v.PubKey), "ecdsa-"),
					"no public key: the deploy user is created with <ssh.key_path>.pub from this machine (create it with ssh-keygen -y -f KEY > KEY.pub)")
			}
		case "sudoers":
			err = need(nameRe.MatchString(v.DeployUser), "deploy_user is required")
		case "dirs":
			err = need(v.RemotePath != "", "remote_path is required")
		case "system":
			err = need(v.Swap == "" || SwapMB(v.Swap, v.MemMB) > 0, "provision.swap must be auto or a size like 2G (got "+v.Swap+")")
		case "monitor":
			err = v.validateMonitor()
		case "cron":
			if err = need(len(v.Cron) > 0, "add the jobs to provision.cron in deploy.yml"); err == nil {
				err = need(v.RemotePath != "" && nameRe.MatchString(v.DeployUser), "remote_path and deploy_user are required")
			}
		case "backup":
			if err = need(v.Database == "postgres" || v.Database == "mariadb", "select PostgreSQL or MariaDB for backups"); err == nil {
				err = need(identRe.MatchString(v.DBName) && v.RemotePath != "" && nameRe.MatchString(v.DeployUser), "db_name, remote_path and deploy_user are required")
			}
		}
		if err != nil {
			return fmt.Errorf("%s: %w", s, err)
		}
	}
	// checked for every step: they also reach sudoers, unit names and vhosts
	format := []struct {
		val string
		re  string
		msg string
	}{
		{v.PHPVersion, `^\d\.\d$`, "php_version must look like 8.4"},
		{v.PythonVersion, `^3\.\d+$`, "python_version must look like 3.13"},
		{v.PostgresVersion, `^\d{2}$`, "postgres_version must be a major version like 17"},
		{v.MariaDBVersion, `^1\d\.\d{1,2}$`, "mariadb_version must look like 11.8"},
		{v.NodeMajor, `^\d+$`, "node_major must be a number like 24"},
		{v.Project, nameRe.String(), "project must be letters, digits, . _ -"},
		{v.WebServer, `^(nginx|apache)$`, "web_server must be nginx or apache"},
		{v.AppService, nameRe.String(), "invalid service name"},
	}
	for _, f := range format {
		if f.val != "" && !regexp.MustCompile(f.re).MatchString(f.val) {
			return fmt.Errorf("%s (got %q)", f.msg, f.val)
		}
	}
	if v.RemotePath != "" {
		if err := checkRemotePath(v.RemotePath); err != nil {
			return err
		}
	}
	if d := v.DocRoot; d != "" && (!pathRe.MatchString(d) || strings.Contains("/"+d+"/", "/../")) {
		return fmt.Errorf("doc_root must be a relative path inside remote_path (got %q)", d)
	}
	if strings.ContainsAny(strings.TrimSpace(v.PubKey), "\r\n") {
		return fmt.Errorf("the public key file must hold a single key")
	}
	for _, a := range v.Aliases {
		if !nameRe.MatchString(a) {
			return fmt.Errorf("invalid alias %q", a)
		}
	}
	for _, p := range v.Packages {
		if !pkgNameRe.MatchString(p) {
			return fmt.Errorf("invalid package name %q in provision.packages", p)
		}
	}
	for _, ip := range v.Fail2banIgnore {
		if net.ParseIP(ip) == nil {
			if _, _, err := net.ParseCIDR(ip); err != nil {
				return fmt.Errorf("provision.fail2ban_ignore: %q is not an IP or CIDR", ip)
			}
		}
	}
	for _, l := range v.Cron {
		if _, _, err := cronLine(l); err != nil {
			return fmt.Errorf("provision.cron %q: %w", l, err)
		}
	}
	if err := v.validateTuning(steps); err != nil {
		return err
	}
	if err := validTuning(v.Tuning); err != nil {
		return err
	}
	if v.Timezone != "" && !timezoneRe.MatchString(v.Timezone) {
		return fmt.Errorf("provision.timezone: invalid zone %q", v.Timezone)
	}
	if v.BackupTime != "" && !backupAtRe.MatchString(v.BackupTime) {
		return fmt.Errorf("provision.backup_time must look like 04:30 (got %q)", v.BackupTime)
	}
	if strings.ContainsAny(v.BackupUpload, "\r\n") {
		return fmt.Errorf("provision.backup_upload must be a single line")
	}
	// vhosts are rendered whenever a web server is set, whatever the steps
	if v.Domain != "" && !nameRe.MatchString(v.Domain) {
		return fmt.Errorf("invalid domain %q", v.Domain)
	}
	if v.AdminEmail != "" && !emailRe.MatchString(v.AdminEmail) {
		return fmt.Errorf("invalid admin_email %q", v.AdminEmail)
	}
	// sudoers reads ALL (and other reserved words) as "every user"
	if u := strings.ToUpper(v.DeployUser); u == "ALL" || u == "ROOT" && v.DeployUser != "root" {
		return fmt.Errorf("deploy_user %q is reserved", v.DeployUser)
	}
	if s := v.SSHPort; s == 0 {
		return fmt.Errorf("ssh port unknown")
	}
	return nil
}

var (
	nginxRateRe  = regexp.MustCompile(`^[1-9][0-9]*r/[sm]$`)
	tlsAskRe     = regexp.MustCompile(`^https?://(127\.0\.0\.1|localhost)(:[0-9]+)?/[A-Za-z0-9._~/-]*$`)
	publicPathRe = regexp.MustCompile(`^/[A-Za-z0-9._/*-]*$`)
	proxyPathRe  = regexp.MustCompile(`^/[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
	redisMemRe   = regexp.MustCompile(`^[1-9][0-9]*(mb|gb)$`)
	pgExtRe      = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	// noeviction/volatile-*: keys without a TTL (queues, state) are never evicted
	redisPolicies = []string{"noeviction", "allkeys-lru", "allkeys-lfu", "volatile-lru", "volatile-lfu", "volatile-ttl"}
)

// validateTuning checks provision.nginx and on_demand_tls: they reach root-installed configs.
func (v Vars) validateTuning(steps []string) error {
	tuned := v.NginxRate != "" || v.NginxBurst != 0 || v.NginxWorkerConnections != 0 || len(v.ProxyPaths) > 0
	switch {
	case tuned && v.WebServer != "nginx":
		return fmt.Errorf("provision.nginx needs web_server: nginx")
	case v.NginxRate != "" && !nginxRateRe.MatchString(v.NginxRate):
		return fmt.Errorf(`provision.nginx.rate must look like 500r/s (got %q)`, v.NginxRate)
	case v.NginxBurst < 0 || v.NginxBurst > 1_000_000:
		return fmt.Errorf("provision.nginx.burst out of range (got %d)", v.NginxBurst)
	case v.NginxWorkerConnections != 0 && (v.NginxWorkerConnections < 512 || v.NginxWorkerConnections > 1_048_576):
		return fmt.Errorf("provision.nginx.worker_connections must be 512-1048576 (got %d)", v.NginxWorkerConnections)
	}
	for _, p := range v.ProxyPaths {
		if !proxyPathRe.MatchString(p.Path) || p.Port < 1 || p.Port > 65535 {
			return fmt.Errorf("provision.nginx.proxy_paths: path like /ws and port 1-65535 (got %q:%d)", p.Path, p.Port)
		}
	}
	switch {
	case (v.RedisMaxmemory != "" || v.RedisPolicy != "") && !v.Redis:
		return fmt.Errorf("provision.redis_maxmemory/redis_policy need redis: true")
	case v.RedisMaxmemory != "" && !redisMemRe.MatchString(v.RedisMaxmemory):
		return fmt.Errorf("provision.redis_maxmemory must look like 512mb or 2gb (got %q)", v.RedisMaxmemory)
	case v.RedisPolicy != "" && !slices.Contains(redisPolicies, v.RedisPolicy):
		return fmt.Errorf("provision.redis_policy must be one of %s (got %q)", strings.Join(redisPolicies, ", "), v.RedisPolicy)
	case len(v.PGExtensions) > 0 && v.Database != "postgres":
		return fmt.Errorf("provision.pg_extensions needs database: postgres")
	}
	for _, e := range v.PGExtensions {
		if !pgExtRe.MatchString(e) {
			return fmt.Errorf("provision.pg_extensions: invalid name %q", e)
		}
	}
	t := v.OnDemandTLS
	if t == nil {
		return nil
	}
	switch {
	case !v.FrankenPHP || v.ProxyPort == 0:
		return fmt.Errorf("on_demand_tls needs frankenphp: true")
	case slices.Contains(steps, "ssl"):
		return fmt.Errorf("on_demand_tls and the SSL step both use port 443: pick one")
	case !tlsAskRe.MatchString(t.Ask):
		return fmt.Errorf("on_demand_tls.ask must be a local URL, e.g. http://127.0.0.1:8000/tls/check (got %q)", t.Ask)
	case len(t.PublicPaths) == 0:
		return fmt.Errorf("on_demand_tls.public_paths is required: customer domains reach only those paths")
	}
	for _, p := range t.PublicPaths {
		if !publicPathRe.MatchString(p) {
			return fmt.Errorf("on_demand_tls.public_paths: invalid path %q", p)
		}
	}
	return nil
}

// Bundle is what an install run uploads: file name → content. run.sh is the entry point.
type Bundle map[string][]byte

// Build assembles the install bundle for the selected steps, run in catalog order.
func Build(selected []string, v Vars) (Bundle, error) {
	steps := ordered(selected)
	if len(steps) == 0 {
		return nil, fmt.Errorf("nothing selected")
	}
	if v.AdminEmail == "" && v.Domain != "" {
		v.AdminEmail = "admin@" + v.Domain
	}
	if err := v.Validate(steps); err != nil {
		return nil, err
	}
	b := Bundle{"env": []byte(v.env())}

	var script bytes.Buffer
	common, _ := assets.ReadFile("scripts/common.sh")
	script.Write(common)
	for _, id := range steps {
		if id == "app_service" {
			continue // installed and restarted by every deploy (deploy.yml services)
		}
		body, err := assets.ReadFile("scripts/" + id + ".sh")
		if err != nil {
			return nil, fmt.Errorf("no script for %s", id)
		}
		svc, _ := Lookup(id)
		// each step is a function, so a step can end early with `return`
		fmt.Fprintf(&script, "\nsection %s\nstep_%s() {\n", versassh.ShellQuote(svc.Label), id)
		script.Write(body)
		fmt.Fprintf(&script, "\n}\nstep_%s\n", id)
		if id == "dirs" {
			script.WriteString("install_logrotate\n")
		}
	}
	script.WriteString("\nsection 'Done'\nok 'Provisioning finished'\n")
	b["run.sh"] = script.Bytes()

	if v.WebServer != "" {
		for _, ssl := range []bool{false, true} {
			out, err := RenderVhost(v, ssl)
			if err != nil {
				return nil, err
			}
			name := "vhost.conf"
			if ssl {
				name = "vhost-ssl.conf"
			}
			b[name] = []byte(out)
		}
	}
	if v.FrankenPHP && slices.Contains(steps, "frankenphp") {
		caddy, err := renderCaddyfile(v)
		if err != nil {
			return nil, err
		}
		b["Caddyfile"] = caddy
		if v.OnDemandTLS != nil {
			var tls bytes.Buffer
			if err := templates.ExecuteTemplate(&tls, "frankenphp-tls.Caddyfile.tmpl", struct {
				Vars
				DocRootPath string
			}{v, v.DocRootPath()}); err != nil {
				return nil, err
			}
			b["Caddyfile-tls"] = tls.Bytes()
		}
	}
	if slices.Contains(steps, "monitor") {
		files, err := v.monitorFiles()
		if err != nil {
			return nil, err
		}
		maps.Copy(b, files)
	}
	if v.ServicesSudoers != "" {
		b["services-sudoers.sh"] = []byte(v.ServicesSudoers)
	}
	if v.ServicesInstall != "" {
		b["services-install.sh"] = []byte(v.ServicesInstall)
	}
	return b, nil
}

func renderCaddyfile(v Vars) ([]byte, error) {
	var out bytes.Buffer
	err := templates.ExecuteTemplate(&out, "frankenphp.Caddyfile.tmpl", struct {
		Vars
		DocRootPath, ResetSocket string
	}{v, v.DocRootPath(), FrankenPHPResetSocket(v.RemotePath)})
	return out.Bytes(), err
}

// CertDir holds the domain's certificate: Let's Encrypt's, or the self-signed one.
func (v Vars) CertDir() string {
	if v.SSLSelfSigned {
		return "/etc/ssl/versa/" + v.Domain
	}
	return "/etc/letsencrypt/live/" + v.Domain
}

// RenderVhost renders the web server config, with or without the SSL server blocks.
func RenderVhost(v Vars, ssl bool) (string, error) {
	data := struct {
		Vars
		SSL         bool
		DocRootPath string
		CertDir     string // fullchain.pem + privkey.pem
	}{v, ssl, v.DocRootPath(), v.CertDir()}
	var out bytes.Buffer
	if err := templates.ExecuteTemplate(&out, v.WebServer+".conf.tmpl", data); err != nil {
		return "", err
	}
	return out.String(), nil
}

// UpgradeBundle upgrades the given packages and reloads units. With refreshOnly it only
// refreshes the apt index (apt-get update).
func UpgradeBundle(pkgs, units []string, refreshOnly bool) Bundle {
	var s strings.Builder
	common, _ := assets.ReadFile("scripts/common.sh")
	s.Write(common)
	s.WriteString("ok 'Package index refreshed'\n") // common.sh runs apt-get update
	if !refreshOnly {
		var q []string
		for _, p := range pkgs {
			if debPkgRe.MatchString(p) {
				q = append(q, versassh.ShellQuote(p))
			}
		}
		fmt.Fprintf(&s, "\nsection 'Upgrade'\napt-get install --only-upgrade -y -o Dpkg::Options::=--force-confold %s\n", strings.Join(q, " "))
		for _, u := range units {
			if !nameRe.MatchString(u) {
				continue
			}
			fmt.Fprintf(&s, "systemctl try-reload-or-restart %s 2>/dev/null && ok %s || true\n", versassh.ShellQuote(u), versassh.ShellQuote("Reloaded "+u))
		}
		s.WriteString("[ -f /var/run/reboot-required ] && warn 'A reboot is required to finish the upgrade'\nok 'Upgrade finished'\n")
	}
	return Bundle{"env": nil, "run.sh": []byte(s.String())}
}

// Exec runs one command as root over the admin connection, streaming its output.
func Exec(client *versassh.Client, user, cmd string, w io.Writer) error {
	if user != "root" {
		cmd = "sudo -n /bin/sh -c " + versassh.ShellQuote(cmd)
	}
	// stdout and stderr are copied by separate goroutines: serialize them, or a plain
	// bytes.Buffer loses output
	sw := &syncWriter{w: w}
	return client.ExecuteCommandStreaming("/bin/sh -c "+versassh.ShellQuote(cmd), sw, sw)
}

// Run uploads the bundle to a private temp dir and runs run.sh as root, streaming the
// output to w. Secrets travel in the env file, never on a command line.
func Run(client *versassh.Client, user string, b Bundle, w io.Writer) error {
	dir := fmt.Sprintf("/tmp/versa-provision-%d", time.Now().UnixNano())
	if _, err := client.ExecuteCommand("umask 077 && mkdir " + dir); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	// the admin's address as the server sees it (fail2ban never bans it); read before
	// sudo, which drops SSH_CLIENT
	if out, err := client.ExecuteCommand(`echo "${SSH_CLIENT%% *}"`); err == nil && b["env"] != nil {
		if ip := net.ParseIP(strings.TrimSpace(out)); ip != nil {
			b = maps.Clone(b)
			b["env"] = append(slices.Clone(b["env"]), []byte("ADMIN_IP="+ip.String()+"\n")...)
		}
	}
	for name, data := range b {
		// 0600: env holds the DB password (the dir is 0700 too)
		if err := client.WriteRemoteFileMode(dir+"/"+name, data, 0600); err != nil {
			if _, rmErr := client.ExecuteCommand("rm -rf " + dir); rmErr != nil {
				return fmt.Errorf("upload %s: %w (remove %s on the server by hand: it can hold the database password)", name, err, dir)
			}
			return fmt.Errorf("upload %s: %w", name, err)
		}
	}
	// The trap also removes the bundle (and its secrets) when the SSH session drops.
	return Exec(client, user, fmt.Sprintf("trap 'rm -rf %[1]s' EXIT HUP INT TERM; bash %[1]s/run.sh", dir), w)
}

// SuggestedReload returns the services_reload commands matching v.
func SuggestedReload(v Vars) []string {
	var out []string
	if v.PHPVersion != "" && v.ProxyPort == 0 && v.WebServer != "" {
		out = append(out, "sudo systemctl reload php"+v.PHPVersion+"-fpm")
	}
	switch v.WebServer {
	case "nginx":
		out = append(out, "sudo systemctl reload nginx")
	case "apache":
		out = append(out, "sudo systemctl reload apache2")
	}
	return out
}

func (v Vars) env() string {
	q := versassh.ShellQuote
	sz := SizeServer(v.CPUs, v.MemMB)
	n := strconv.Itoa
	kv := [][2]string{
		{"PROJECT_NAME", v.Project}, {"DOMAIN", v.Domain}, {"WEB_SERVER", v.WebServer},
		{"PHP_VERSION", v.PHPVersion}, {"REMOTE_PATH", path.Clean(v.RemotePath)}, {"DOC_ROOT", v.DocRootPath()},
		{"DEPLOY_USER", v.DeployUser}, {"DATABASE", v.Database}, {"DB_NAME", v.DBName},
		{"DB_USER", v.DBUser}, {"DB_PASS", v.DBPassword}, {"ADMIN_EMAIL", v.AdminEmail},
		{"SSH_PORT", strconv.Itoa(v.SSHPort)}, {"PUBKEY", strings.TrimSpace(v.PubKey)},
		{"PROXY_PORT", strconv.Itoa(v.ProxyPort)},
		{"NODE_MAJOR", v.NodeMajor}, {"INSTALL_REDIS", strconv.FormatBool(v.Redis || v.Dragonfly)},
		{"REDIS_MAXMEMORY", cmp.Or(v.RedisMaxmemory, n(sz.CacheMB)+"mb")}, {"REDIS_POLICY", cmp.Or(v.RedisPolicy, "allkeys-lru")},
		{"PG_EXTENSIONS", strings.Join(v.PGExtensions, " ")},
		{"ALIASES", strings.Join(v.Aliases, " ")}, {"BACKUP_KEEP", strconv.Itoa(v.keep())},
		{"RESET_DB_PASSWORD", strconv.FormatBool(v.ResetDBPassword)},
		{"PYTHON_VERSION", v.PythonVersion},
		{"PACKAGES", strings.Join(v.Packages, " ")}, {"SSL_SELF_SIGNED", strconv.FormatBool(v.SSLSelfSigned)}, {"CERT_DIR", v.CertDir()},
		{"CRON_PATH", CronFile(v.Project)}, {"CRON_FILE", v.cronTab()},
		{"FAIL2BAN_IGNORE", strings.Join(v.Fail2banIgnore, " ")},
		{"FRANKENPHP", strconv.FormatBool(v.FrankenPHP)}, {"FRANKENPHP_CLI", FrankenPHPCLI},
		{"NGINX_RATE", v.NginxRate}, {"NGINX_ZONE", v.LimitZone()},
		{"NGINX_WORKER_CONNECTIONS", strconv.Itoa(v.NginxWorkerConnections)},
		{"PHP_TIMEZONE", v.PHPTimezone()}, {"UPLOAD_MAX", v.UploadMax()}, {"FPM_SOCKET", v.FPMSocket()},
		{"BACKUP_TIME", v.BackupTime}, {"BACKUP_TZ", v.Timezone}, {"BACKUP_UPLOAD", v.BackupUpload},
		{"TUNE_FPM_CHILDREN", strconv.Itoa(v.Tune.FPMChildren)}, {"TUNE_FPM_START", strconv.Itoa(v.Tune.FPMStart)},
		{"TUNE_FPM_MIN", strconv.Itoa(v.Tune.FPMMinSpare)}, {"TUNE_FPM_MAX", strconv.Itoa(v.Tune.FPMMaxSpare)},
		{"TUNE_SERVER_WIDE", strconv.FormatBool(v.Tune.ServerWide)}, {"TUNE_PG_SHARED", strconv.Itoa(v.Tune.SharedBuffersMB)},
		{"TUNE_PG_CACHE", strconv.Itoa(v.Tune.EffectiveCacheMB)}, {"TUNE_PG_MAINT", strconv.Itoa(v.Tune.MaintenanceMB)},
		{"TUNE_INNODB", n(v.Tune.InnoDBMB)},
		{"TUNE_PG_WORK", n(v.Tune.WorkMemMB)}, {"TUNE_DB_CONNS", n(v.Tune.MaxConnections)},
		// services installed by this run (an existing one keeps its config)
		{"SIZE_FPM_CHILDREN", n(sz.FPMChildren)}, {"SIZE_FPM_START", n(sz.FPMStart)},
		{"SIZE_FPM_MIN", n(sz.FPMMinSpare)}, {"SIZE_FPM_MAX", n(sz.FPMMaxSpare)},
		{"SIZE_OPCACHE", n(sz.OPcacheMB)}, {"SIZE_INTERNED", n(sz.InternedMB)},
		{"SIZE_PG_SHARED", n(sz.DB.SharedBuffersMB)}, {"SIZE_PG_CACHE", n(sz.DB.EffectiveCacheMB)},
		{"SIZE_PG_MAINT", n(sz.DB.MaintenanceMB)}, {"SIZE_PG_WORK", n(sz.DB.WorkMemMB)},
		{"SIZE_INNODB", n(sz.DB.InnoDBMB)}, {"SIZE_INNODB_LOG", n(sz.DB.InnoDBLogMB)}, {"SIZE_DB_CONNS", n(sz.DB.MaxConnections)},
		{"SIZE_DFLY_MB", n(max(256, sz.CacheMB))}, {"SIZE_DFLY_THREADS", n(sz.CacheThreads)},
		{"SIZE_APACHE_WORKERS", n(sz.ApacheWorkers)},
		{"POSTGRES_VERSION", v.PostgresVersion}, {"MARIADB_VERSION", v.MariaDBVersion},
		{"SWAP_MB", n(SwapMB(cmp.Or(v.Swap, "auto"), v.MemMB))},
		{"VERSA_VERSION", monitorVersion()}, {"MONITOR_PORT", n(v.monitorPort())}, {"MONITOR_ALLOW", v.monitorAllow()},
	}
	var s strings.Builder
	for _, p := range kv {
		fmt.Fprintf(&s, "%s=%s\n", p[0], q(p[1]))
	}
	return s.String()
}

func ordered(selected []string) []string {
	var out []string
	for _, s := range Catalog {
		for _, id := range selected {
			if id == s.ID {
				out = append(out, id)
				break
			}
		}
	}
	return out
}

func (v Vars) keep() int {
	if v.BackupKeep > 0 {
		return v.BackupKeep
	}
	return 7
}

// BackupUnit is the systemd unit that dumps the project's database.
func BackupUnit(project string) string { return "versa-backup-" + project }

// BackupNowCommand runs the backup script installed by the backup step; it prints its
// own result (reading the journal right after `systemctl start` races).
func BackupNowCommand(project string) string {
	return versassh.ShellQuote("/usr/local/sbin/" + BackupUnit(project))
}

// LogsCommand prints the recent logs of a service: its systemd journal and log files.
// ponytail: snapshot of the last lines, no follow mode; add one when the SSH client can
// cancel a streaming command.
func LogsCommand(id string, v Vars, phpVersion string) string {
	svc, _ := Lookup(id)
	units := svc.UnitNames(phpVersion)
	var files []string
	switch id {
	case "nginx":
		files = []string{"/var/log/nginx/error.log", "/var/log/nginx/access.log"}
	case "apache":
		files = []string{"/var/log/apache2/" + v.Domain + "-error.log", "/var/log/apache2/error.log"}
	case "php": // Debian, then RHEL (only the files that exist are shown)
		files = []string{"/var/log/php" + phpVersion + "-fpm.log", "/var/log/php-fpm/error.log", "/var/log/php-fpm/www-error.log"}
	case "redis":
		units = append(units, "redis") // the unit's name on RHEL
		files = []string{"/var/log/redis/redis-server.log", "/var/log/redis/redis.log"}
	case "dragonfly":
		files = []string{"/var/log/dragonfly/dragonfly.WARNING", "/var/log/dragonfly/dragonfly.INFO"}
	case "app_service", "frankenphp":
		units = []string{v.AppService}
	case "backup":
		units = []string{BackupUnit(v.Project) + ".service"}
	case "ssl":
		files = []string{"/var/log/letsencrypt/letsencrypt.log"}
	case "ufw":
		files = []string{"/var/log/ufw.log"}
	case "updates":
		files = []string{"/var/log/unattended-upgrades/unattended-upgrades.log", "/var/log/dnf.rpm.log"}
	case "fail2ban":
		files = []string{"/var/log/fail2ban.log"}
	}
	q := versassh.ShellQuote
	var s strings.Builder
	for _, u := range units {
		if u == "" {
			continue
		}
		fmt.Fprintf(&s, "echo; echo %s; journalctl -u %s -n 100 --no-pager -o short-iso 2>&1 | tail -n 100\n", q("══════ journalctl -u "+u+" ══════"), q(u))
	}
	for _, f := range files {
		fmt.Fprintf(&s, "if [ -f %s ]; then echo; echo %s; tail -n 100 %s; fi\n", q(f), q("══════ "+f+" ══════"), q(f))
	}
	if s.Len() == 0 {
		return "echo 'No logs for this service'"
	}
	return s.String()
}

// Conflicts reports selected services that would add an alternative to one already on
// the server: a second web server or cache server. PHP-FPM versions, FrankenPHP and Node
// majors are per project, not alternatives. MySQL vs MariaDB is handled by the MariaDB
// step, which reuses an existing MySQL.
func Conflicts(r *Report, selected []string, v Vars) error {
	if r == nil {
		return nil
	}
	has := func(id string) bool {
		for _, s := range selected {
			if s == id {
				return true
			}
		}
		return false
	}
	switch {
	case !r.Apt && r.Dnf && has("apache"):
		return fmt.Errorf("Apache is installed only on Debian/Ubuntu: use nginx (web_server: nginx) on this server")
	case !r.Apt && r.Dnf && has("ufw"):
		return fmt.Errorf("UFW is for Debian/Ubuntu: this server uses firewalld (the nginx step opens 80/443)")
	case has("redis") && has("dragonfly"):
		return fmt.Errorf("Redis and Dragonfly both use port 6379: pick one")
	case has("dragonfly") && r.Get("redis").Status != Absent:
		return fmt.Errorf("Redis is already installed on this server: use it instead of Dragonfly")
	case has("redis") && r.Get("dragonfly").Status != Absent:
		return fmt.Errorf("Dragonfly is already installed on this server: use it instead of Redis")
	case has("nginx") && r.Get("apache").Status != Absent:
		return fmt.Errorf("Apache is already installed on this server: use it instead of nginx")
	case has("apache") && r.Get("nginx").Status != Absent:
		return fmt.Errorf("nginx is already installed on this server: use it instead of Apache")
	case has("php") && has("frankenphp"):
		return fmt.Errorf("PHP-FPM and FrankenPHP: pick one PHP for the app")
	case has("frankenphp") && v.WebServer != "nginx":
		return fmt.Errorf("FrankenPHP is served behind nginx: set web_server: nginx")
	case has("php") && !r.Apt && r.Dnf && r.PHPVersion != "" && v.PHPVersion != r.PHPVersion:
		// Debian/Ubuntu install each PHP-FPM version next to the others (php8.1-fpm,
		// php8.4-fpm); RHEL's module streams install one php-fpm per server
		return fmt.Errorf("PHP-FPM %s is already installed and RHEL has one PHP-FPM per server: set PHP version to %s, or use FrankenPHP for this app", r.PHPVersion, r.PHPVersion)
	}
	// PHP-FPM versions, FrankenPHP next to PHP-FPM and Node majors are per project, never an
	// alternative: each app gets its own in <remote_path>/.versa/bin
	return nil
}

// syncWriter serializes writes coming from the stdout and stderr goroutines.
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// FrankenPHPCLI is FrankenPHP's PHP CLI for a project's hooks and cron (ProjectBinDir/php
// points at it): `frankenphp php-cli` with PHP_BINARY = this wrapper.
const FrankenPHPCLI = "/usr/local/bin/frankenphp-php"

// NodeDir is where the node step installs a Node major (official build), next to other
// majors: each project's ProjectBinDir links the one it uses.
func NodeDir(major string) string { return "/opt/versa/node-" + major }
