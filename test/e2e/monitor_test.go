//go:build e2e

package e2e

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/user/versaDeploy/internal/monitor"
)

// The optional server steps on each distro: chosen database versions, automatic updates,
// SSH with keys only, the monitor (dashboard, alerts, removal) and `versa doctor`.
func TestMonitor(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not available")
	}
	dir := t.TempDir()
	key := filepath.Join(dir, "id")
	run(t, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key)
	ctx := filepath.Join(dir, "ctx")
	os.MkdirAll(ctx, 0o755)
	run(t, "cp", key+".pub", filepath.Join(ctx, "id.pub"))
	versa := filepath.Join(dir, "versa")
	build := exec.Command("go", "build", "-o", versa, "../../cmd/versa")
	build.Env = append(os.Environ(), "CGO_ENABLED=0") // static, as released: it uploads itself
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	for _, c := range []struct {
		name, base, dockerfile, db, version, dbVersionCmd, extra, firewall string
		ssh, web                                                           int
	}{
		{"ubuntu", "ubuntu:24.04", "Dockerfile", "postgres", "17", `cd /tmp && sudo -u postgres psql -tAc 'SHOW server_version'`, "", "", 12260, 19260},
		{"debian", "debian:12", "Dockerfile", "mariadb", "11.8", `mariadb -N -e 'SELECT VERSION()'`, "ufw: true", "ufw status | grep 9000", 12261, 19261},
		{"rocky", "rockylinux:9", "Dockerfile.rhel", "postgres", "16", `cd /tmp && sudo -u postgres psql -tAc 'SHOW server_version'`, "", "firewall-cmd --list-rich-rules | grep 9000", 12262, 19262},
		{"alma", "almalinux:9", "Dockerfile.rhel", "mariadb", "10.11", `mariadb -N -e 'SELECT VERSION()'`, "", "", 12263, 19263},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			img := "versa-e2e-mon-" + c.name
			df, _ := filepath.Abs(c.dockerfile)
			run(t, "docker", "build", "-q", "-t", img, "--build-arg", "BASE="+c.base, "-f", df, ctx)
			exec.Command("docker", "rm", "-f", img).Run()
			run(t, "docker", "run", "-d", "--name", img, "--privileged", "--cgroupns=host",
				"-v", "/sys/fs/cgroup:/sys/fs/cgroup:rw", "--tmpfs", "/run", "--tmpfs", "/run/lock",
				"-p", fmt.Sprintf("127.0.0.1:%d:22", c.ssh), "-p", fmt.Sprintf("127.0.0.1:%d:9000", c.web), img)
			if os.Getenv("VERSA_E2E_KEEP") == "" {
				t.Cleanup(func() { exec.Command("docker", "rm", "-f", img).Run() })
			}
			known := filepath.Join(dir, c.name+"_known_hosts")
			var keys []byte
			for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline) && len(keys) == 0; time.Sleep(2 * time.Second) {
				keys, _ = exec.Command("ssh-keyscan", "-p", fmt.Sprint(c.ssh), "127.0.0.1").Output()
			}
			os.WriteFile(known, keys, 0o600)
			root := func(cmd string) string {
				out, _ := exec.Command("ssh", "-p", fmt.Sprint(c.ssh), "-i", key, "-o", "UserKnownHostsFile="+known,
					"-o", "BatchMode=yes", "root@127.0.0.1", cmd).CombinedOutput()
				return strings.TrimSpace(string(out))
			}
			if c.name == "rocky" {
				root("dnf -yq install firewalld && systemctl enable --now firewalld")
			}
			repo := filepath.Join(dir, "repo-"+c.name)
			os.MkdirAll(repo, 0o755)
			os.WriteFile(filepath.Join(repo, "deploy.yml"), []byte(fmt.Sprintf(`project: mon
environments:
  vps:
    ssh: { host: 127.0.0.1, port: %d, user: deploy, key_path: %s, known_hosts_file: %s, strict_host_key: true }
    remote_path: /var/www/mon
    notifications: { webhook_url: "http://127.0.0.1:8999/hook", email: { to: [ops@example.com], from: versa@example.com, host: 127.0.0.1, port: 2525 } }
    builds:
      php: { enabled: true, root: '.', composer_command: 'true' }
    provision:
      ssh: { user: root }
      domain: mon.localhost
      web_server: nginx
      php_version: "8.3"
      database: %s
      %s_version: "%s"
      db_name: mon
      db_user: mon_user
      db_password: e2e-secret
      deploy_user: deploy
      swap: 512M
      auto_updates: true
      ssh_hardening: true
      alerts: true
      monitor: { password: "${MON_PASS}", language: es, vulnerabilities: false, manage: true }
      %s
`, c.ssh, key, known, c.db, c.db, c.version, c.extra)), 0o644)
			versaRun := func(args ...string) (string, error) {
				cmd := exec.Command(versa, args...)
				cmd.Dir = repo
				cmd.Env = append(os.Environ(), "MON_PASS=correct horse battery", "LANG=C", "LC_ALL=")
				out, err := cmd.CombinedOutput()
				return string(out), err
			}
			out, err := versaRun("provision", "vps", "-y")
			if err != nil {
				t.Fatalf("provision: %v\n%s", err, out)
			}
			for _, x := range []struct{ what, cmd, want string }{
				{"database version", c.dbVersionCmd, c.version},
				{"sshd", "sshd -T | grep ^passwordauthentication", "passwordauthentication no"},
				{"swappiness", "cat /etc/sysctl.d/60-versa.conf", "vm.swappiness = 10"},
				{"collector", "systemctl is-active versa-monitor", "active"},
				{"dashboard user", "ps -o user:20= -C versa-monitor | sort -u | tail -1", "versa-monitor"},
				{"private data", "stat -c '%a %U:%G' /var/lib/versa-monitor", "2750 root:versa-monitor"},
				{"private webhook", "stat -c %a /etc/versa-monitor/projects/mon.json", "600"},
				{"no clear password", "grep -rl 'correct horse' /etc/versa-monitor || echo none", "none"},
				{"updates", "systemctl is-enabled apt-daily-upgrade.timer 2>/dev/null || systemctl is-enabled dnf-automatic.timer", "enabled"},
			} {
				if got := root(x.cmd); !strings.Contains(got, x.want) {
					t.Errorf("%s: got %q, want %q", x.what, got, x.want)
				}
			}
			if c.firewall != "" {
				if got := root(c.firewall); got == "" {
					t.Error("the dashboard's port isn't open in the firewall")
				}
			}

			jar, _ := cookiejar.New(nil)
			web := &http.Client{Jar: jar, Timeout: 20 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // self-signed
			base := fmt.Sprintf("https://127.0.0.1:%d", c.web)
			fetchURL := func(path string) (int, string) {
				resp, err := web.Get(base + path)
				if err != nil {
					return 0, err.Error()
				}
				defer resp.Body.Close()
				b, _ := io.ReadAll(resp.Body)
				return resp.StatusCode, string(b)
			}
			if code, body := fetchURL("/api/state"); code != 401 {
				t.Errorf("state without a session = %d %s", code, body)
			}
			resp, err := web.PostForm(base+"/login", url.Values{"username": {"admin"}, "password": {"correct horse battery"}})
			if err != nil {
				t.Fatalf("login: %v\n%s", err, root("journalctl -u versa-monitor-web -n 30 --no-pager"))
			}
			resp.Body.Close()
			var st monitor.State
			for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline); time.Sleep(3 * time.Second) {
				if code, body := fetchURL("/api/state"); code == 200 {
					if err := json.Unmarshal([]byte(body), &st); err != nil {
						t.Fatal(err)
					}
					break
				}
			}
			s := st.Snapshot
			if s == nil {
				t.Fatalf("no state\n%s", root("journalctl -u versa-monitor -n 30 --no-pager"))
			}
			if s.OSVersion == "" || s.Mem.TotalMB == 0 || len(s.Disks) == 0 || len(s.Listen) == 0 || len(s.DBs) != 1 || !strings.HasPrefix(s.DBs[0].Version, c.version) || s.SSHPassword || !s.AutoUpdates || len(s.Packages) != 0 {
				b, _ := json.Marshal(s)
				t.Errorf("snapshot: %s", b)
			}
			for _, f := range st.Findings {
				t.Logf("%s %s: %s", f.Level, f.ID, f.Title)
			}

			// a service that stays down is sent once, and once more when it is back
			root(`cat > /tmp/hook.py <<'PY'
import http.server, socketserver, threading
class M(socketserver.StreamRequestHandler):
    def handle(self):
        say = lambda t: self.wfile.write(t.encode() + b'\r\n'); say('220 x'); data = False
        for line in self.rfile:
            line = line.strip()
            open('/tmp/mails','ab').write(line + b'\n')
            if data and line != b'.': continue
            data = line == b'DATA'
            say('354 go' if data else '250 ok')
            if line == b'QUIT': return
threading.Thread(target=socketserver.ThreadingTCPServer(('127.0.0.1',2525),M).serve_forever).start()
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        open('/tmp/hooks','ab').write(self.rfile.read(int(self.headers['Content-Length']))+b'\n'); self.send_response(200); self.end_headers()
http.server.HTTPServer(('127.0.0.1',8999),H).serve_forever()
PY
systemd-run -q --unit=hook $(command -v python3 || echo /usr/libexec/platform-python) /tmp/hook.py; systemctl stop nginx`)
			wait := func(want string) {
				t.Helper()
				for deadline := time.Now().Add(6 * time.Minute); time.Now().Before(deadline); time.Sleep(5 * time.Second) {
					if strings.Contains(root("cat /tmp/hooks"), want) {
						return
					}
				}
				t.Errorf("no alert with %q: %s\n%s", want, root("cat /tmp/hooks"), root("journalctl -u versa-monitor -n 20 --no-pager"))
			}
			wait("nginx está caído")
			if out, err := versaRun("doctor", "vps"); err == nil || !strings.Contains(out, "nginx") {
				t.Errorf("doctor with nginx down: %v\n%s", err, out)
			}
			root("systemctl start nginx")
			wait("🟢")
			if n := root("grep -c 'nginx está caído' /tmp/hooks"); n != "2" { // a message per line
				t.Errorf("%s messages, want 2 (down, solved)", n)
			}

			// administration: nothing without the password again, and files only as the project's owner
			call := func(method, path, body string) (int, string) {
				t.Helper()
				req, _ := http.NewRequest(method, base+"/api/manage/"+path, strings.NewReader(body))
				resp, err := web.Do(req)
				if err != nil {
					return 0, err.Error()
				}
				defer resp.Body.Close()
				b, _ := io.ReadAll(resp.Body)
				return resp.StatusCode, string(b)
			}
			web.Timeout = 2 * time.Minute
			must := func(code int, want, method, path, body string) string {
				t.Helper()
				got, out := call(method, path, body)
				if got != code || !strings.Contains(out, want) {
					t.Errorf("%s %s = %d %s, want %d %s", method, path, got, out, code, want)
				}
				return out
			}
			job := func(path, body, want string) {
				t.Helper()
				var j monitor.Job
				if err := json.Unmarshal([]byte(must(200, `"id"`, "POST", path, body)), &j); err != nil {
					return
				}
				for deadline := time.Now().Add(8 * time.Minute); time.Now().Before(deadline); time.Sleep(3 * time.Second) {
					_, out := call("GET", "job?id="+j.ID, "")
					_ = json.Unmarshal([]byte(out), &j)
					if j.State != "running" {
						break
					}
				}
				if j.State != want {
					t.Errorf("%s %s: %s\n%s", path, body, j.State, j.Log)
				}
			}
			root(`cd /var/www/mon && mkdir -p shared && echo A=1 > shared/.env && chown -R deploy shared && chmod 640 shared/.env && echo x > shared/root-only && chmod 600 shared/root-only && ln -sfn /etc shared/out && chown root:root .`)
			must(403, "locked", "POST", "service", `{"unit":"nginx","action":"restart"}`)
			must(200, "ok", "POST", "unlock", `{"password":"correct horse battery"}`)
			pid := root("systemctl show -p MainPID nginx")
			must(200, "ok", "POST", "service", `{"unit":"nginx","action":"restart"}`)
			if root("systemctl show -p MainPID nginx") == pid {
				t.Error("nginx wasn't restarted")
			}
			must(404, "missing", "POST", "service", `{"unit":"sshd","action":"stop"}`)
			must(200, "nginx", "GET", "logs?unit=nginx", "")
			must(200, ".env", "GET", "files?project=mon&path=shared", "")
			must(400, "outside", "GET", "files?project=mon&path=shared/out", "")
			must(400, "denied", "GET", "file?project=mon&path=shared/root-only", "")
			var f monitor.File
			_ = json.Unmarshal([]byte(must(200, "A=1", "GET", "file?project=mon&path=shared/.env", "")), &f)
			must(200, "sha", "PUT", "file?project=mon&path=shared/.env&arg="+f.SHA, "A=2\n")
			must(409, "changed", "PUT", "file?project=mon&path=shared/.env&arg="+f.SHA, "A=3\n")
			must(200, "ok", "POST", "upload?project=mon&path=shared/up.bin", strings.Repeat("x", 3<<20))
			if code, out := call("GET", "download?project=mon&path=shared/up.bin", ""); code != 200 || len(out) != 3<<20 {
				t.Errorf("download: %d, %d bytes", code, len(out))
			}
			if got := root("cd /var/www/mon/shared && cat .env && stat -c '%a %U' .env up.bin"); got != "A=2\n640 deploy\n664 deploy" {
				t.Errorf("files: %q", got)
			}
			must(200, "ok", "DELETE", "file?project=mon&path=shared/up.bin", "")
			must(200, "ok", "POST", "test-alert", "{}")
			if got := root("cat /tmp/mails"); !strings.Contains(got, "RCPT TO:<ops@example.com>") || !strings.Contains(got, "alerta de prueba") {
				t.Errorf("mail: %s", got)
			}
			job("install", `{"package":"tree"}`, "ok")
			if got := root("command -v tree"); got == "" {
				t.Error("tree isn't installed")
			}
			job("install", `{"package":"no-such-package"}`, "failed")
			if c.name == "ubuntu" {
				job("install", `{"step":"ufw"}`, "ok")
				if got := root("ufw status"); !strings.Contains(got, "Status: active") || !strings.Contains(got, "9000/tcp") {
					t.Errorf("the firewall closed the dashboard: %s", got)
				}
			}
			job("upgrade", `{"security":true}`, "ok")
			must(200, "test-alert", "GET", "audit", "")
			if got := root("stat -c '%a %U:%G' /run/versa-monitor /run/versa-monitor/manage.sock"); got != "750 root:versa-monitor\n660 root:versa-monitor" {
				t.Errorf("socket: %q", got)
			}

			if out, err := versaRun("provision", "vps", "-y"); err != nil || strings.Contains(out, "ssh_hardening") {
				t.Errorf("second run: %v\n%s", err, out)
			}
			if out, err := versaRun("monitor", "vps"); err != nil || !strings.Contains(out, ":9000") {
				t.Errorf("monitor: %v\n%s", err, out)
			}
			if out, err := versaRun("monitor", "vps", "--remove", "-y"); err != nil {
				t.Errorf("remove: %v\n%s", err, out)
			}
			if got := root("ls -d /etc/versa-monitor /var/lib/versa-monitor /usr/local/libexec/versa-monitor /etc/systemd/system/versa-monitor* 2>/dev/null; id versa-monitor 2>/dev/null; " + strings.ReplaceAll(c.firewall, "''", "true")); got != "" {
				t.Errorf("left behind: %s", got)
			}
		})
	}
}
