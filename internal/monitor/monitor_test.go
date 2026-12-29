package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/user/versaDeploy/internal/provision"
)

var now = time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

// A small VPS with one of each problem.
const badServer = `@host
web1
@load
9.00 8.00 7.50 3/200 4000
@cpus
2
@stat
cpu  100 0 100 700 100 0 0 0 0 0
@uptime
86400.5 1000
@mem
MemTotal:        2048000 kB
MemFree:           30000 kB
MemAvailable:      50000 kB
SwapTotal:             0 kB
SwapFree:              0 kB
@net
lo 999 1 0 0 0 0 0 0 999 1 0 0 0 0 0 0
eth0 1000 1 0 0 0 0 0 0 2000 1 0 0 0 0 0 0
docker0 5555 1 0 0 0 0 0 0 5555 1 0 0 0 0 0 0
@df
/dev/vda1   40000000  38000000   2000000      95% /
tmpfs         500000         0    500000       0% /run
/dev/vda1   40000000  38000000   2000000      95% /mnt/same
@inodes
/dev/vda1    2000000    100000   1900000       5% /
@top
500000 12.5 postgres postgres
@failed
shop.service
snapd.service
@units
Id=shop.service
ActiveState=failed
UnitFileState=enabled
NRestarts=12
MemoryCurrent=18446744073709551615

Id=nginx.service
ActiveState=active
UnitFileState=enabled
NRestarts=0
MemoryCurrent=10485760
@projects
project=shop|/var/www/shop
release=v3
deploy={"started":"2026-12-29T10:00:00Z","status":"failure","commit":"abc","by":"ana@pc"}
backup_unit=success
backup=shop-1.sql.gz|1798300800|2048
@os
ID=ubuntu
VERSION_ID="20.04"
PRETTY_NAME="Ubuntu 20.04.6 LTS"
@kernel
5.4.0-200-generic
x86_64
@virt
none
@packages
openssl	1.1.1f-1	openssl	1.1.1f-1
linux-image-5.4.0-200-generic	5.4.0-200.220	linux-signed	5.4.0-200.220
linux-image-5.4.0-100-generic	5.4.0-100.113	linux-signed	5.4.0-100.113
@upgrades
openssl focal-security,focal-updates 1.1.1f-2
vim focal-updates 2:8
@reboot
yes
@auto_updates
no
@certs
shop.example.com|Jan  2 12:00:00 2027 GMT
@sshd
port 22
passwordauthentication yes
@listen
0.0.0.0:5432 users:(("postgres",pid=1,fd=5))
127.0.0.1:6379 users:(("redis-server",pid=2,fd=5))
[::]:80 users:(("nginx",pid=3,fd=5))
@firewall
@ssh_failed
42
@oom
2
@fpm
/etc/php/8.1/fpm/pool.d/www.conf 100
@postgres
version|12.22
shared_mb|128
max_connections|100
connections|95
db|shop|1048576
@runtimes
php 8.1.33
`

func ids(fs []Finding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Level+" "+f.ID)
	}
	return out
}

func TestCheckFindsProblems(t *testing.T) {
	s := Parse(badServer, now)
	if len(s.Disks) != 1 || s.rx != 1000 || s.Units[0].MemMB != 0 || s.Units[1].MemMB != 10 {
		t.Errorf("parsed %+v rx %d units %+v", s.Disks, s.rx, s.Units)
	}
	got := ids(Check(s, "en"))
	for _, want := range []string{"critical disk:/", "critical memory", "warning no-swap", "critical oom", "critical load", "critical unit:shop",
		"warning failed:snapd", "warning deploy:shop", "critical backup:shop", "critical cert:shop.example.com", "warning upgrades",
		"warning auto-updates", "warning reboot", "warning ssh-password", "warning firewall", "critical port:5432", "warning eol:ubuntu 20.04",
		"warning eol:php 8.1", "warning eol:postgres 12", "critical connections:postgres", "warning fpm-over", "info size:postgres"} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %q in %v", want, got)
		}
	}
	for _, never := range []string{"critical port:6379", "warning restarts:shop", "critical unit:nginx"} {
		if slices.Contains(got, never) {
			t.Errorf("false alarm %q", never)
		}
	}
	for i, f := range Check(s, "es") {
		if en := Check(s, "en")[i]; f.ID != en.ID || f.Title == en.Title || strings.Contains(f.Title, "%!") || strings.Contains(en.Title, "%!") {
			t.Errorf("translation of %s: %q / %q", f.ID, f.Title, en.Title)
		}
	}
}

func TestCheckHealthyServer(t *testing.T) {
	ok := `@host
web1
@load
0.1 0.1 0.1 1/1 1
@cpus
2
@mem
MemTotal: 4096000 kB
MemAvailable: 3000000 kB
SwapTotal: 2048000 kB
SwapFree: 2048000 kB
@df
/dev/vda1 40000000 8000000 32000000 20% /
@os
ID=debian
VERSION_ID="13"
@auto_updates
yes
@sshd
passwordauthentication no
@listen
127.0.0.1:5432 x
@firewall
ufw
`
	if fs := Check(Parse(ok, now), "en"); len(fs) != 0 {
		t.Errorf("findings on a healthy server: %v", ids(fs))
	}
}

// The probe runs as is in this machine's sh and its output parses.
func TestProbeRuns(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	cmd := exec.Command("sh")
	cmd.Stdin = strings.NewReader(ProbeScript(false, []Project{{"it's", t.TempDir()}}))
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	s := Parse(string(out), time.Now())
	if s.Mem.TotalMB == 0 || s.cpuTotal == 0 || len(s.Load) != 3 || len(s.Apps) != 1 || s.Apps[0].Name != "it's" {
		t.Errorf("parsed %+v", s)
	}
}

func TestSystemDepsWithoutKernel(t *testing.T) {
	want := []Dep{{"Ubuntu:20.04:LTS", "openssl", "1.1.1f-1", "system"}}
	if got := SystemDeps(Parse(badServer, now)); !slices.Equal(got, want) {
		t.Errorf("got %v", got)
	}
}

func TestCVSS3(t *testing.T) {
	for v, want := range map[string]string{
		"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H": "critical", // 9.8
		"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:N/I:N/A:H": "high",     // 7.5
		"CVSS:3.1/AV:N/AC:L/PR:N/UI:R/S:C/C:L/I:L/A:N": "medium",   // 6.1
		"CVSS:3.1/AV:N/AC:H/PR:N/UI:N/S:U/C:N/I:L/A:N": "low",      // 3.7
		"CVSS:3.1/AV:L/AC:L/PR:L/UI:N/S:C/C:H/I:H/A:H": "high",     // 8.8
		"garbage": "",
	} {
		if got := cvss3Severity(v); got != want {
			t.Errorf("%s = %q, want %q", v, got, want)
		}
	}
}

func TestScan(t *testing.T) {
	records := map[string]string{
		"UBUNTU-CVE-2024-1": `{"id":"UBUNTU-CVE-2024-1","upstream":["CVE-2024-1111"],"details":"Bad thing\nmore","severity":[{"type":"CVSS_V3","score":"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"},{"type":"Ubuntu","score":"medium"}],
			"affected":[{"package":{"name":"openssl","ecosystem":"Ubuntu:20.04:LTS"},"ranges":[{"events":[{"introduced":"0"},{"fixed":"1.1.1f-2"}]}]}]}`,
		"UBUNTU-CVE-2024-2": `{"id":"UBUNTU-CVE-2024-2","withdrawn":"2024-01-01T00:00:00Z"}`,
		"GHSA-aaaa":         `{"id":"GHSA-aaaa","aliases":["CVE-2024-3333"],"summary":"XSS","database_specific":{"severity":"HIGH"},"affected":[{"package":{"name":"laravel/framework","ecosystem":"Packagist"},"ranges":[{"events":[{"fixed":"10.1.0"}]},{"events":[{"fixed":"11.2.0"}]}]}]}`,
		"GHSA-bbbb":         `{"id":"GHSA-bbbb","aliases":["CVE-2024-3333"],"summary":"The same"}`,
		"RHSA-2026:1":       `{"id":"RHSA-2026:1","summary":"Important: glibc security update","upstream":["CVE-2026-5","CVE-2026-1234","CVE-2026-1235"]}`,
	}
	var fetched atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, "/v1/vulns/"); ok {
			fetched.Add(1)
			_, _ = w.Write([]byte(records[id]))
			return
		}
		var q struct {
			Queries []struct {
				Package struct{ Name string }
				Token   string `json:"page_token"`
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
		}
		var res []string
		for _, x := range q.Queries {
			switch {
			case x.Package.Name == "openssl" && x.Token == "":
				res = append(res, `{"vulns":[{"id":"UBUNTU-CVE-2024-1","modified":"m1"},{"id":"USN-1-1","modified":"m"}],"next_page_token":"p2"}`)
			case x.Package.Name == "openssl":
				res = append(res, `{"vulns":[{"id":"UBUNTU-CVE-2024-2","modified":"m1"}]}`)
			case x.Package.Name == "laravel/framework":
				res = append(res, `{"vulns":[{"id":"GHSA-aaaa","modified":"m1"},{"id":"GHSA-bbbb","modified":"m1"}]}`)
			default:
				res = append(res, `{}`)
			}
		}
		_, _ = w.Write([]byte(`{"results":[` + strings.Join(res, ",") + `]}`))
	}))
	defer srv.Close()
	c := NewScanner()
	c.API = srv.URL
	s := Parse(badServer, now)
	s.Upgrades = append(s.Upgrades, Upgrade{"glibc", "RHSA-2026:1", true}, Upgrade{"glibc-common", "RHSA-2026:1", true})
	deps := []Dep{{"Packagist", "laravel/framework", "10.0.0", "shop"}}
	var got []Vuln
	for range 2 { // the second time everything comes from the cache
		var err error
		if got, err = c.Scan(context.Background(), s, deps); err != nil {
			t.Fatal(err)
		}
	}
	if fetched.Load() != 5 {
		t.Errorf("%d records fetched, want 5 (cached the second time)", fetched.Load())
	}
	var lines []string
	for _, v := range got {
		lines = append(lines, strings.Join([]string{v.ID, v.Package, v.Installed, v.Fixed, v.Severity, v.Source}, " | "))
	}
	slices.Sort(lines)
	want := []string{
		"CVE-2024-1111 | openssl | 1.1.1f-1 | 1.1.1f-2 | medium | system",
		"CVE-2024-3333 | laravel/framework | 10.0.0 | 10.1.0, 11.2.0 | high | shop",
		"CVE-2026-1234 +1 | glibc +1 |  | RHSA-2026:1 | high | system",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("got\n%s", strings.Join(lines, "\n"))
	}
}

func TestAppDeps(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("reads the Linux server's own disk")
	}
	root := t.TempDir()
	rel := filepath.Join(root, "releases", "v1", "app")
	for name, data := range map[string]string{
		"vendor/composer/installed.json":                                         `{"packages":[{"name":"laravel/framework","version":"v11.0.0"}]}`,
		"node_modules/vue/package.json":                                          `{"name":"vue","version":"3.5.0"}`,
		"node_modules/@vue/shared/package.json":                                  `{"name":"@vue/shared","version":"3.5.1"}`,
		"node_modules/vue/dist/package.json":                                     `{"name":"not-a-package","version":"1.0.0"}`,
		"node_modules/.pnpm/a@1/node_modules/a/package.json":                     `{"name":"a","version":"1.0.0"}`,
		".venv/lib/python3.12/site-packages/django_filter-24.1.dist-info/RECORD": "",
		"package.json": `{"name":"the-app","version":"9.9.9"}`,
	} {
		f := filepath.Join(rel, name)
		if err := os.MkdirAll(filepath.Dir(f), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(root, "releases", "v1"), filepath.Join(root, "current")); err != nil {
		t.Skip(err) // Windows without the privilege
	}
	var got []string
	for _, d := range AppDeps(Project{"shop", root}) {
		got = append(got, d.Ecosystem+" "+d.Name+" "+d.Version)
	}
	slices.Sort(got)
	want := []string{"Packagist laravel/framework v11.0.0", "PyPI django-filter 24.1", "npm @vue/shared 3.5.1", "npm a 1.0.0", "npm vue 3.5.0"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
}

// A critical problem is sent once, a service must stay down to count, and the solution is
// sent once too, also after a restart of the monitor.
func TestAlerts(t *testing.T) {
	dir, data := t.TempDir(), t.TempDir()
	write := func(name, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("config.json", `{"language":"en"}`)
	write("projects/a.json", `{"name":"a","remote_path":"/a","webhook_url":"https://hook/1"}`)
	write("projects/b.json", `{"name":"b","remote_path":"/b","webhook_url":"https://hook/1"}`)
	write("projects/c.json", `{"name":"c","remote_path":"/c"}`)
	probe := func(disk, unit string) string {
		return "@host\nweb1\n@cpus\n1\n@mem\nMemTotal: 9000000 kB\nMemAvailable: 8000000 kB\n@df\n/dev/vda1 100 50 50 " + disk + "% /\n@units\nId=app.service\nActiveState=" + unit + "\nUnitFileState=enabled\n"
	}
	var sent []string
	var down error // the webhook's
	out := ""
	start := func() *Collector {
		c := NewCollector("test")
		c.Dir, c.Data = dir, data
		c.Send = func(_ provision.MonitorProject, text string) error {
			if down == nil {
				sent = append(sent, text)
			}
			return down
		}
		c.Run = func(context.Context, string) (string, error) { return out, nil }
		if err := c.load(); err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := start()
	tick := func(disk, unit string, wantSent int, why string) {
		t.Helper()
		out = probe(disk, unit)
		if err := c.Tick(context.Background(), false); err != nil {
			t.Fatal(err)
		}
		if len(sent) != wantSent {
			t.Fatalf("%s: %d messages, want %d: %q", why, len(sent), wantSent, sent)
		}
	}
	tick("50", "active", 0, "healthy")
	down = errors.New("webhook down")
	tick("95", "active", 0, "nobody received it")
	down = nil
	tick("95", "failed", 1, "a full disk is sent at once, a service isn't")
	if !strings.Contains(sent[0], "[web1]") || !strings.Contains(sent[0], "Disk / is 95% full") || strings.Contains(sent[0], "Service") {
		t.Errorf("message: %s", sent[0])
	}
	tick("96", "active", 1, "a deploy's restart isn't sent, the disk isn't repeated")
	c = start()
	tick("96", "failed", 1, "not repeated after a restart")
	tick("96", "failed", 1, "two minutes down")
	tick("96", "failed", 2, "three minutes down")
	tick("50", "active", 2, "solved, to be confirmed")
	tick("50", "active", 2, "solved, to be confirmed")
	tick("50", "active", 3, "solved")
	if !strings.Contains(sent[2], "solved") || strings.Count(sent[2], "🟢") != 2 {
		t.Errorf("message: %s", sent[2])
	}
	tick("50", "active", 3, "quiet again")
	var st State
	readJSON(filepath.Join(data, "state.json"), &st)
	if st.Snapshot == nil || st.Snapshot.Host != "web1" {
		t.Error("state.json wasn't written")
	}
}

// What a deploy user can do to the collector, which runs as root.
func TestAppDepsUntrustedTree(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("reads the Linux server's own disk")
	}
	base := t.TempDir()
	home, other := filepath.Join(base, "a"), filepath.Join(base, "b")
	for _, d := range []string{filepath.Join(home, "current"), filepath.Join(other, "vendor", "composer")} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	var pk []string
	for i := range 2 * maxDeps {
		pk = append(pk, fmt.Sprintf(`{"name":"p%d","version":"1"}`, i))
	}
	if err := os.WriteFile(filepath.Join(other, "vendor", "composer", "installed.json"), []byte(`{"packages":[`+strings.Join(pk, ",")+`]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(home, "current", "app")); err != nil {
		t.Skip(err) // Windows without the privilege
	}
	if got := AppDeps(Project{"a", home}); len(got) != 0 {
		t.Errorf("%d packages of another project", len(got))
	}
	if got := AppDeps(Project{"a", base}); len(got) != 0 {
		t.Errorf("no current/app: %d", len(got))
	}
	if err := os.Symlink(base, filepath.Join(base, "current")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(other, filepath.Join(base, "app")); err != nil {
		t.Fatal(err)
	}
	if got := AppDeps(Project{"a", base}); len(got) != maxDeps {
		t.Errorf("%d packages, want at most %d", len(got), maxDeps)
	}
}

func TestLoginFloodKeepsNewAddresses(t *testing.T) {
	s := &Server{fails: map[netip.Prefix]*failures{}}
	for i := range 10_050 {
		if !s.attempt(netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 0, byte(i >> 8), byte(i)}), 32)) {
			t.Fatalf("address %d refused", i)
		}
	}
	if len(s.fails) > 10_000 {
		t.Errorf("%d addresses remembered", len(s.fails))
	}
}

func TestCountLog(t *testing.T) {
	f := filepath.Join(t.TempDir(), "access.log")
	c := &Collector{logs: map[string]logPos{}}
	appendTo := func(s string) {
		t.Helper()
		h, err := os.OpenFile(f, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer h.Close()
		if _, err := h.WriteString(s); err != nil {
			t.Fatal(err)
		}
	}
	check := func(total, errs int) {
		t.Helper()
		if n, e := c.countLog(f); n != total || e != errs {
			t.Errorf("%d requests, %d errors; want %d, %d", n, e, total, errs)
		}
	}
	line := func(code string) string { return `1.2.3.4 - - [x] "GET /500 HTTP/1.1" ` + code + ` 12 "-" "ua"` + "\n" }
	appendTo(line("500"))
	check(0, 0) // what was there before doesn't count
	appendTo(line("200") + line("502") + `1.2.3.4 - - [x] "GET`)
	check(2, 1)
	appendTo(` / HTTP/1.1" 503 1 "-" "-"` + "\n")
	check(1, 1)
	if err := os.Rename(f, f+".1"); err != nil {
		t.Fatal(err)
	}
	appendTo(line("404"))
	check(1, 0)
}

func TestHistoryIsBounded(t *testing.T) {
	c := &Collector{Data: t.TempDir()}
	for i := range 80 {
		if err := c.appendPoint(tenFile, 50, Point{T: int64(i * 600), CPU: float64(i)}); err != nil {
			t.Fatal(err)
		}
	}
	ps, err := readPoints(filepath.Join(c.Data, tenFile))
	if err != nil || len(ps) > 56 || ps[len(ps)-1].CPU != 79 {
		t.Errorf("%d points, %v", len(ps), err)
	}
}

func TestDashboardAccess(t *testing.T) {
	dir, data := t.TempDir(), t.TempDir()
	hash, err := bcrypt.GenerateFromPassword([]byte("correct horse battery"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := json.Marshal(provision.MonitorSettings{Port: 9000, User: "admin", PasswordHash: string(hash), Language: "es"})
	if err := os.WriteFile(filepath.Join(dir, "config.json"), cfg, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "state.json"), []byte(`{"version":"secret-state"}`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(dir, data)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(s.Handler())
	defer srv.Close()
	client := srv.Client()
	client.Jar, _ = cookiejar.New(nil)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	do := func(req *http.Request) (*http.Response, string) {
		t.Helper()
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var b strings.Builder
		buf := make([]byte, 32<<10)
		for {
			n, err := res.Body.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		return res, b.String()
	}
	get := func(path string) (*http.Response, string) {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		return do(req)
	}
	login := func(user, pass, site string) *http.Response {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/login", strings.NewReader(url.Values{"username": {user}, "password": {pass}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if site != "" {
			req.Header.Set("Sec-Fetch-Site", site)
		}
		res, _ := do(req)
		return res
	}

	for path, code := range map[string]int{"/": 303, "/api/state": 401, "/api/history?range=1h": 401, "/login": 200, "/style.css": 200, "/web/index.html": 404, "/config.json": 404} {
		if res, body := get(path); res.StatusCode != code || strings.Contains(body, "secret-state") {
			t.Errorf("signed out, %s = %d, want %d", path, res.StatusCode, code)
		}
	}
	if res := login("admin", "correct horse battery", "cross-site"); res.StatusCode != 403 {
		t.Errorf("a form on another site = %d", res.StatusCode)
	}
	if res := login("root", "correct horse battery", ""); res.StatusCode != 401 {
		t.Errorf("wrong user = %d", res.StatusCode)
	}
	res := login("admin", "correct horse battery", "same-origin")
	cookie := res.Header.Get("Set-Cookie")
	if res.StatusCode != 303 || !strings.Contains(cookie, "Secure") || !strings.Contains(cookie, "HttpOnly") {
		t.Fatalf("login = %d, cookie %q", res.StatusCode, cookie)
	}
	if res, body := get("/api/state"); res.StatusCode != 200 || !strings.Contains(body, "secret-state") {
		t.Errorf("state = %d %s", res.StatusCode, body)
	}
	if res, body := get("/api/history?range=24h"); res.StatusCode != 200 || strings.TrimSpace(body) != "[]" {
		t.Errorf("history = %d %s", res.StatusCode, body)
	}
	if res, _ := get("/api/history?range=../../etc"); res.StatusCode != 400 {
		t.Errorf("bad range = %d", res.StatusCode)
	}
	if res, body := get("/"); res.StatusCode != 200 || !strings.Contains(body, `lang="es"`) || !strings.Contains(res.Header.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Errorf("index = %d", res.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/logout", nil)
	do(req)
	if res, _ := get("/api/state"); res.StatusCode != 401 {
		t.Errorf("after signing out, state = %d", res.StatusCode)
	}

	for i := range maxFails {
		if res := login("admin", "guess", ""); res.StatusCode != 401 {
			t.Fatalf("guess %d = %d", i, res.StatusCode)
		}
	}
	if res := login("admin", "correct horse battery", ""); res.StatusCode != 429 {
		t.Errorf("after %d wrong passwords = %d, want 429", maxFails, res.StatusCode)
	}
}

func TestAllowList(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"user":"a","password_hash":"x","allow":["10.0.0.0/8","2001:db8::1"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	for addr, want := range map[string]bool{"10.1.2.3:5": true, "[::ffff:10.1.2.3]:5": true, "11.0.0.1:5": false, "[2001:db8::1]:5": true, "[2001:db8::2]:5": false, "127.0.0.1:5": true, "junk": false} {
		if got := s.allowed(addr); got != want {
			t.Errorf("%s allowed = %v", addr, got)
		}
	}
}
