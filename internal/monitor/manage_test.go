//go:build unix

package monitor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/user/versaDeploy/internal/provision"
)

func TestFileOp(t *testing.T) {
	base := t.TempDir()
	root, out := filepath.Join(base, "app"), filepath.Join(base, "app-other")
	for _, d := range []string{"releases/1", "shared/logs"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(out, 0755); err != nil {
		t.Fatal(err)
	}
	put := func(p, text string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(text), 0640); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(root, "shared/.env"), "A=1\n")
	put(filepath.Join(root, "shared/photo.png"), "\x89PNG\x00")
	put(filepath.Join(out, "secret"), "no")
	for link, to := range map[string]string{"current": "releases/1", "releases/1/.env": "../../shared/.env", "releases/1/etc": out, "releases/1/secret": filepath.Join(out, "secret")} {
		if err := os.Symlink(to, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	do := func(op, rel, arg, in string) (string, string) {
		var b bytes.Buffer
		err := FileOp(op, root, rel, arg, strings.NewReader(in), &b)
		var oe *opError
		if errors.As(err, &oe) {
			return "", oe.code
		} else if err != nil {
			t.Fatalf("%s %s: %v", op, rel, err)
		}
		return b.String(), ""
	}
	for _, c := range []struct{ op, rel, arg, want string }{
		{"list", "current/etc", "", "outside"}, {"read", "current/secret", "", "outside"}, {"download", "current/etc/secret", "", "outside"},
		{"upload", "current/etc/x", "", "outside"}, {"delete", "current/etc/secret", "", "outside"}, {"read", "../app-other/secret", "", "missing"},
		{"delete", "", "", "outside"}, {"delete", "current", "", "not_file"}, {"delete", "shared/logs", "", "not_file"}, {"upload", "shared/.env", "", "exists"},
		{"upload", "current/secret", "overwrite", "not_file"}, {"read", "shared/photo.png", "", "binary"}, {"read", "shared", "", "not_file"}, {"write", "current/.env", "old", "changed"},
		{"exec", "shared", "", "unknown"},
	} {
		if _, code := do(c.op, c.rel, c.arg, "x"); code != c.want {
			t.Errorf("%s %q: %q, want %q", c.op, c.rel, code, c.want)
		}
	}

	var f File
	text, _ := do("read", "current/.env", "", "")
	if err := json.Unmarshal([]byte(text), &f); err != nil || f.Content != "A=1\n" || f.Real != "shared/.env" {
		t.Fatalf("%q %v", text, err)
	}
	if _, code := do("write", "current/.env", f.SHA, "A=2\n"); code != "" {
		t.Fatal(code)
	}
	// the link stays a link, and the shared file keeps its mode
	if fi, err := os.Lstat(filepath.Join(root, "releases/1/.env")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Error("the save replaced the link")
	}
	fi, err := os.Stat(filepath.Join(root, "shared/.env"))
	if data, _ := os.ReadFile(filepath.Join(root, "shared/.env")); err != nil || string(data) != "A=2\n" || fi.Mode().Perm() != 0640 {
		t.Errorf("%q %v %v", data, fi, err)
	}
	if _, code := do("upload", "shared/new.txt", "", "hi"); code != "" {
		t.Error(code)
	}
	if got, _ := do("download", "shared/new.txt", "", ""); got != "hi" {
		t.Errorf("downloaded %q", got)
	}
	if _, code := do("delete", "shared/new.txt", "", ""); code != "" {
		t.Error(code)
	}
	if _, code := do("write", "shared/.env", shaOf([]byte("A=2\n")), strings.Repeat("x", maxEdit+1)); code != "too_large" {
		t.Error("saved a file it couldn't open again:", code)
	}
	// somebody else saves while this content is still arriving
	text, _ = do("read", "shared/.env", "", "")
	if err := json.Unmarshal([]byte(text), &f); err != nil {
		t.Fatal(err)
	}
	slow := readerFunc(func([]byte) (int, error) {
		put(filepath.Join(root, "shared/.env"), "theirs")
		return 0, io.EOF
	})
	var oe *opError
	if err := FileOp("write", root, "shared/.env", f.SHA, slow, io.Discard); !errors.As(err, &oe) || oe.code != "changed" {
		t.Error("overwrote their change:", err)
	}
	do("upload", "shared/.env.bak", "", "KEY=1")
	if fi, err := os.Stat(filepath.Join(root, "shared/.env.bak")); err != nil || fi.Mode().Perm() != 0640 {
		t.Error("an uploaded .env is readable by everybody:", fi, err)
	}
	left, _ := filepath.Glob(filepath.Join(root, "shared", ".versa-*"))
	if len(left) > 0 {
		t.Error("temporary files left:", left)
	}
}

// managed is a dashboard whose actions reach a collector with stubbed commands.
type managed struct {
	url    string
	client *http.Client
	m      *manager
	mu     sync.Mutex
	calls  []string
	sent   []string
}

func (x *managed) ran() string {
	x.mu.Lock()
	defer x.mu.Unlock()
	return strings.Join(x.calls, "\n")
}

func (x *managed) do(t *testing.T, method, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, x.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Versa-Token", "forged")
	req.Header.Set("X-Versa-IP", "6.6.6.6")
	res, err := x.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(data)
}

func newManaged(t *testing.T) *managed {
	t.Helper()
	dir, data := t.TempDir(), t.TempDir()
	hash, err := bcrypt.GenerateFromPassword([]byte("a-long-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := json.Marshal(provision.MonitorSettings{Port: 9000, User: "admin", PasswordHash: string(hash), Manage: true})
	p, _ := json.Marshal(provision.MonitorProject{Name: "shop", RemotePath: "/var/www/shop", WebhookURL: "https://hooks.test/x"})
	for name, b := range map[string][]byte{"config.json": cfg, "projects/shop.json": p} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	x := &managed{}
	c := NewCollector("test")
	c.Dir, c.Data, c.kick = dir, data, make(chan struct{}, 1)
	c.Send = func(_ provision.MonitorProject, text string) error {
		x.mu.Lock()
		defer x.mu.Unlock()
		x.sent = append(x.sent, text)
		return nil
	}
	if err := c.load(); err != nil {
		t.Fatal(err)
	}
	c.latest.Store(&Snapshot{Host: "web1", CPUs: 2, Units: []Unit{{Name: "nginx", State: "active"}}})
	x.m = newManager(c)
	x.m.system = func(_ context.Context, name string, args ...string) (string, error) {
		x.mu.Lock()
		defer x.mu.Unlock()
		x.calls = append(x.calls, name+" "+strings.Join(args, " "))
		if name == "sshd" {
			return "port 2222\naddressfamily any\n", nil
		}
		if args[0] == "is-active" {
			return "active\n", nil
		}
		return "", nil
	}
	x.m.fileOp = func(_ context.Context, p provision.MonitorProject, op, rel, arg string, in io.Reader, out io.Writer) error {
		x.mu.Lock()
		defer x.mu.Unlock()
		x.calls = append(x.calls, strings.Join([]string{"file", p.Name, op, rel, arg}, " "))
		if op == "write" {
			return &opError{code: "changed"}
		}
		_, err := io.WriteString(out, `["ok"]`)
		return err
	}
	sock := filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	root := &http.Server{Handler: x.m.handler(), ReadHeaderTimeout: time.Second}
	go func() { _ = root.Serve(l) }()
	t.Cleanup(func() { _ = root.Close() })
	s, err := NewServer(dir, data)
	if err != nil {
		t.Fatal(err)
	}
	s.socket = sock
	web := httptest.NewTLSServer(s.Handler())
	t.Cleanup(web.Close)
	x.url, x.client = web.URL, web.Client()
	x.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return x
}

func (x *managed) signIn(t *testing.T) {
	t.Helper()
	res, err := x.client.PostForm(x.url+"/login", map[string][]string{"username": {"admin"}, "password": {"a-long-password"}})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusSeeOther || len(res.Cookies()) == 0 {
		t.Fatal("login:", res.StatusCode)
	}
	cookie := res.Cookies()[0]
	next := x.client.Transport
	x.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		r.AddCookie(cookie)
		return next.RoundTrip(r)
	})
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(b []byte) (int, error) { return f(b) }

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestManage(t *testing.T) {
	x := newManaged(t)
	const restart = `{"unit":"nginx","action":"restart"}`
	if code, _ := x.do(t, "POST", "/api/manage/service", restart); code != http.StatusUnauthorized {
		t.Error("without a session:", code)
	}
	x.signIn(t)
	for _, r := range [][2]string{{"POST", "service"}, {"POST", "reboot"}, {"GET", "file?project=shop&path=.env"}, {"GET", "audit"}} {
		if code, body := x.do(t, r[0], "/api/manage/"+r[1], restart); code != http.StatusForbidden || !strings.Contains(body, "locked") {
			t.Error("still locked:", r, code, body)
		}
	}
	if code, body := x.do(t, "POST", "/api/manage/unlock", `{"password":"nope"}`); code != 403 || !strings.Contains(body, "wrong") {
		t.Error(code, body)
	}
	if x.ran() != "" {
		t.Fatal("something ran while locked: ", x.ran())
	}
	code, body := x.do(t, "POST", "/api/manage/unlock", `{"password":"a-long-password"}`)
	if code != 200 || strings.TrimSpace(body) != `{"ok":true}` {
		t.Fatal("the token must stay in the server:", code, body)
	}

	for _, c := range []struct {
		method, path, body string
		code               int
		ran                string
	}{
		{"POST", "service", restart, 200, "systemctl restart nginx.service"},
		{"POST", "service", `{"unit":"ssh","action":"stop"}`, 404, ""},
		{"POST", "service", `{"unit":"nginx","action":"mask"}`, 400, ""},
		{"GET", "logs?unit=nginx", "", 200, "journalctl -u nginx.service"},
		{"GET", "logs?unit=--file=/etc/shadow", "", 404, ""},
		{"POST", "backup", `{"project":"shop"}`, 200, "versa-backup-shop.service"},
		{"POST", "backup", `{"project":"../x"}`, 404, ""},
		{"GET", "files?project=shop&path=shared", "", 200, "file shop list shared"},
		{"GET", "files?project=other&path=", "", 404, ""},
		{"PUT", "file?project=shop&path=shared/.env&arg=abc", "A=1", 409, "file shop write shared/.env abc"},
		{"POST", "install", `{"step":"ssh_hardening"}`, 400, ""},
		{"POST", "install", `{"package":"htop; reboot"}`, 400, ""},
		{"POST", "install", `{"package":"--force"}`, 400, ""},
		{"GET", "job?id=../../etc", "", 404, ""},
		{"POST", "install", `{"step":"ufw"}`, 200, "systemd-run --quiet --collect --unit=versa-job-"},
		{"POST", "upgrade", `{"security":true}`, 409, ""}, // the other one is running
		{"POST", "reboot", `{}`, 409, ""},
		{"POST", "nothing", `{}`, 404, ""},
	} {
		x.mu.Lock()
		x.calls = nil
		x.mu.Unlock()
		code, body := x.do(t, c.method, "/api/manage/"+c.path, c.body)
		ran := strings.TrimPrefix(x.ran(), "systemctl is-active")
		if code != c.code || !strings.Contains(ran, c.ran) || c.ran == "" && strings.Contains(ran, "restart") {
			t.Errorf("%s %s %s: %d %s, ran %q", c.method, c.path, c.body, code, body, ran)
		}
	}

	// the job's bundle knows the real SSH port and the client's address, not a forged one
	env, err := os.ReadFile(filepath.Join(x.m.jobs, x.m.ids()[0], "env"))
	if err != nil || !strings.Contains(string(env), "2222") || !strings.Contains(string(env), "ADMIN_IP=127.0.0.1") {
		t.Errorf("%s %v", env, err)
	}
	if code, body := x.do(t, "GET", "/api/manage/audit", ""); code != 200 || !strings.Contains(body, `"restart"`) || strings.Contains(body, "6.6.6.6") {
		t.Error(code, body)
	}
	time.Sleep(50 * time.Millisecond) // sent in the background
	x.mu.Lock()
	if len(x.sent) != 1 || !strings.Contains(x.sent[0], "new address") {
		t.Error("new address notice:", x.sent)
	}
	x.mu.Unlock()

	x.m.test = func(provision.MonitorProject, string) error { return &partialError{errors.New("webhook: gone")} }
	if code, body := x.do(t, "POST", "/api/manage/test-alert", "{}"); code != 500 || !strings.Contains(body, "webhook: gone") {
		t.Error("the test alert hid a failure:", code, body)
	}

	x.m.mu.Lock()
	for _, g := range x.m.tokens {
		g.used = time.Now().Add(-unlockIdle - time.Second)
	}
	x.m.mu.Unlock()
	if code, _ := x.do(t, "GET", "/api/manage/jobs", ""); code != 403 {
		t.Error("the unlock didn't expire:", code)
	}
}

func TestUnlockLimit(t *testing.T) {
	x := newManaged(t)
	x.signIn(t)
	for range maxFails {
		x.do(t, "POST", "/api/manage/unlock", `{"password":"nope"}`)
	}
	if code, body := x.do(t, "POST", "/api/manage/unlock", `{"password":"a-long-password"}`); code != 429 {
		t.Error(code, body)
	}
}

func TestSignOutLocksAndRebootBlocksJobs(t *testing.T) {
	x := newManaged(t)
	x.signIn(t)
	x.do(t, "POST", "/api/manage/unlock", `{"password":"a-long-password"}`)
	if code, body := x.do(t, "POST", "/api/manage/reboot", "{}"); code != 200 {
		t.Fatal(code, body)
	}
	if code, _ := x.do(t, "POST", "/api/manage/upgrade", "{}"); code != 409 {
		t.Error("an upgrade started with a reboot on its way:", code)
	}
	x.do(t, "POST", "/logout", "")
	x.m.mu.Lock()
	defer x.m.mu.Unlock()
	if len(x.m.tokens) != 0 {
		t.Error("signing out left the administration open")
	}
}

func TestFileUser(t *testing.T) {
	dir := t.TempDir()
	for name, want := range map[string]string{"versadeploy": "versadeploy", "": strconv.Itoa(os.Getuid())} {
		if got, err := fileUser(provision.MonitorProject{User: name}, dir); got != want || err != nil {
			t.Errorf("%q: %q %v", name, got, err)
		}
	}
	// the user decides, whoever owns the folder
	if got, err := fileUser(provision.MonitorProject{User: "versadeploy"}, "/"); got != "versadeploy" || err != nil {
		t.Errorf("%q %v", got, err)
	}
	for _, name := range []string{"root", ""} {
		if got, err := fileUser(provision.MonitorProject{User: name}, "/"); err == nil {
			t.Errorf("%q opens files as %q", name, got)
		}
	}
}
