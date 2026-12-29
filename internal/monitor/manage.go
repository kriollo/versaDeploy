package monitor

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/user/versaDeploy/internal/provision"
)

// manageSocket is where the dashboard's process (no privileges) asks the collector (root)
// for an action. Only the dashboard's group can open it.
const manageSocket = "/run/versa-monitor/manage.sock"

const (
	unlockIdle = 15 * time.Minute // without using it
	unlockMax  = 2 * time.Hour
	jobsKept   = 20
	auditKept  = 500
)

// manager runs the dashboard's actions (provision.monitor.manage): a fixed list, each with
// checked arguments, never a command line. They need the password again: it is checked
// here, so taking over the dashboard's process isn't enough to use them.
type manager struct {
	c        *Collector
	language string
	hash     string
	jobs     string                                              // folder
	test     func(p provision.MonitorProject, text string) error // reports every channel that fails
	system   func(ctx context.Context, name string, args ...string) (string, error)
	fileOp   func(ctx context.Context, p provision.MonitorProject, op, rel, arg string, in io.Reader, out io.Writer) error

	jobMu     sync.Mutex // starting a job or a reboot
	rebooting bool

	mu     sync.Mutex // short: every request takes it
	tokens map[[32]byte]*grant
	fails  failures
	auditM sync.Mutex
}

type grant struct{ since, used time.Time }

func newManager(c *Collector) *manager {
	return &manager{c: c, language: c.cfg.Language, hash: c.cfg.PasswordHash, jobs: filepath.Join(c.Data, "jobs"), tokens: map[[32]byte]*grant{}, test: sendAll,
		system: func(ctx context.Context, name string, args ...string) (string, error) {
			cmd := exec.CommandContext(ctx, name, args...)
			cmd.WaitDelay = 5 * time.Second
			out, err := cmd.CombinedOutput()
			return string(out), err
		}, fileOp: runFileOp}
}

func (m *manager) listen(ctx context.Context) error {
	dir := filepath.Dir(manageSocket)
	group, err := os.Stat(m.c.Data) // root:versa-monitor
	if err != nil {
		return err
	}
	keepGroup(dir, group)
	if err := os.Chmod(dir, 0750); err != nil { //nolint:gosec // the dashboard's group goes in
		return err
	}
	_ = os.Remove(manageSocket) // of a previous run
	l, err := net.Listen("unix", manageSocket)
	if err != nil {
		return err
	}
	keepGroup(manageSocket, group)
	if err := os.Chmod(manageSocket, 0660); err != nil { //nolint:gosec // idem
		return err
	}
	srv := &http.Server{Handler: m.handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (m *manager) handler() http.Handler {
	mux := http.NewServeMux()
	handle := func(pattern string, f func(w http.ResponseWriter, r *http.Request) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			var out any
			err := error(&opError{code: "locked"})
			if strings.HasSuffix(pattern, "/unlock") || m.unlocked(r.Header.Get("X-Versa-Token")) {
				out, err = f(w, r)
			}
			var oe *opError
			switch {
			case err == nil && out == nil: // f wrote the answer
				return
			case err == nil:
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(out)
				return
			case !errors.As(err, &oe):
				oe = &opError{"failed", fmt.Sprintf("%.500s", err.Error())}
			}
			code := map[string]int{"locked": 403, "wrong": 403, "too_many": 429, "busy": 409, "changed": 409, "exists": 409, "missing": 404, "failed": 500}[oe.code]
			if code == 0 {
				code = 400
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": oe.code, "detail": oe.detail})
		})
	}
	const p = "/api/manage"
	handle("POST "+p+"/unlock", m.unlock)
	handle("POST "+p+"/service", m.service)
	handle("GET "+p+"/logs", m.logs)
	handle("POST "+p+"/backup", m.backup)
	handle("POST "+p+"/reboot", m.reboot)
	handle("POST "+p+"/upgrade", m.upgrade)
	handle("POST "+p+"/install", m.install)
	handle("POST "+p+"/test-alert", m.testAlert)
	handle("POST "+p+"/lock", m.lock)
	handle("GET "+p+"/jobs", func(http.ResponseWriter, *http.Request) (any, error) { return m.listJobs(), nil })
	handle("GET "+p+"/job", m.job)
	handle("GET "+p+"/audit", m.readAudit)
	handle("GET "+p+"/files", m.file("list"))
	handle("GET "+p+"/file", m.file("read"))
	handle("PUT "+p+"/file", m.file("write"))
	handle("DELETE "+p+"/file", m.file("delete"))
	handle("GET "+p+"/download", m.file("download"))
	handle("POST "+p+"/upload", m.file("upload"))
	return mux
}

// ---- access

func (m *manager) unlocked(token string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := sha256.Sum256([]byte(token))
	g := m.tokens[key]
	if g == nil {
		return false
	}
	now := time.Now()
	if now.Sub(g.used) > unlockIdle || now.Sub(g.since) > unlockMax {
		delete(m.tokens, key)
		return false
	}
	g.used = now
	return true
}

func (m *manager) unlock(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Password string }
	if err := body(r, &in); err != nil {
		return nil, err
	}
	ip := r.Header.Get("X-Versa-IP")
	now := time.Now()
	m.mu.Lock()
	if now.After(m.fails.until) {
		m.fails.n = 0
	}
	m.fails.n++ // before checking: parallel tries can't slip through
	n := m.fails.n
	if n <= maxFails+1 { // trying while locked doesn't extend it
		m.fails.until = now.Add(lockFor)
	}
	m.mu.Unlock()
	if n == maxFails+1 {
		m.tell("Administration locked: too many wrong passwords from "+ip, "Administración bloqueada: demasiadas claves incorrectas desde "+ip)
	}
	if n > maxFails {
		return nil, &opError{code: "too_many"}
	}
	if bcrypt.CompareHashAndPassword([]byte(m.hash), []byte(in.Password)) != nil {
		m.audit(r, "unlock", "", &opError{code: "wrong"})
		return nil, &opError{code: "wrong"}
	}
	token := rand.Text()
	m.mu.Lock()
	m.fails.n = 0
	for k, g := range m.tokens {
		if now.Sub(g.used) > unlockIdle || now.Sub(g.since) > unlockMax {
			delete(m.tokens, k)
		}
	}
	m.tokens[sha256.Sum256([]byte(token))] = &grant{now, now}
	m.mu.Unlock()
	m.audit(r, "unlock", "", nil)
	m.newAddress(ip)
	return map[string]string{"token": token}, nil
}

// lock ends the administration when its session signs out.
func (m *manager) lock(_ http.ResponseWriter, r *http.Request) (any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.tokens, sha256.Sum256([]byte(r.Header.Get("X-Versa-Token"))))
	return done, nil
}

// newAddress tells the alerts' destinations that somebody manages the server from an
// address not seen before.
func (m *manager) newAddress(ip string) {
	file := filepath.Join(m.c.Data, "known.json")
	m.auditM.Lock()
	var known []string
	readJSON(file, &known)
	seen := slices.Contains(known, ip)
	if !seen {
		known = append(known, ip)
		if err := m.c.write("known.json", known[max(0, len(known)-200):]); err != nil {
			log.Printf("known.json: %v", err)
		}
	}
	m.auditM.Unlock()
	if !seen {
		m.tell(fmt.Sprintf("Administration opened from a new address: %s", ip), fmt.Sprintf("Administración abierta desde una dirección nueva: %s", ip))
	}
}

func (m *manager) tell(en, es string) {
	if m.language == "es" {
		en = es
	}
	host := ""
	if s := m.c.latest.Load(); s != nil {
		host = "[" + s.Host + "] "
	}
	go notifyAll(readProjects(m.c.Dir), m.c.Send, host+en)
}

// AuditLine is one action done from the dashboard.
type AuditLine struct {
	Time   time.Time `json:"time"`
	IP     string    `json:"ip"`
	Action string    `json:"action"`
	Detail string    `json:"detail"`
	Error  string    `json:"error,omitempty"`
}

func (m *manager) audit(r *http.Request, action, detail string, err error) {
	l := AuditLine{Time: time.Now().UTC(), IP: r.Header.Get("X-Versa-IP"), Action: action, Detail: detail}
	if err != nil {
		l.Error = fmt.Sprintf("%.300s", err.Error())
	}
	log.Printf("dashboard: %s %q from %s %s", action, detail, l.IP, l.Error) // also in the journal
	m.auditM.Lock()
	defer m.auditM.Unlock()
	lines := append(m.auditLines(), l)
	var b bytes.Buffer
	for _, l := range lines[max(0, len(lines)-auditKept):] {
		data, err := json.Marshal(l)
		if err != nil {
			continue
		}
		b.Write(append(data, '\n'))
	}
	if err := writeFile(filepath.Join(m.c.Data, "audit.jsonl"), b.Bytes(), 0600); err != nil {
		log.Printf("audit.jsonl: %v", err)
	}
}

func (m *manager) auditLines() []AuditLine {
	out := []AuditLine{}
	data, _ := os.ReadFile(filepath.Join(m.c.Data, "audit.jsonl")) //nolint:gosec // our own file
	for line := range bytes.Lines(data) {
		var l AuditLine
		if json.Unmarshal(line, &l) == nil {
			out = append(out, l)
		}
	}
	return out
}

func (m *manager) readAudit(http.ResponseWriter, *http.Request) (any, error) {
	m.auditM.Lock()
	defer m.auditM.Unlock()
	lines := m.auditLines()
	slices.Reverse(lines)
	return lines[:min(len(lines), 100)], nil
}

func body(r *http.Request, into any) error {
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(into); err != nil {
		return &opError{"bad_request", err.Error()}
	}
	return nil
}

// ---- services

// unit accepts only the services the dashboard lists: the web server, databases, caches
// and the projects' own.
func (m *manager) unit(name string) error {
	if s := m.c.latest.Load(); s != nil && slices.ContainsFunc(s.Units, func(u Unit) bool { return u.Name == name }) && unitRe.MatchString(name) {
		return nil
	}
	return &opError{"missing", name}
}

var unitRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._-]*$`)

func (m *manager) service(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Unit, Action string }
	if err := body(r, &in); err != nil {
		return nil, err
	}
	if err := m.unit(in.Unit); err != nil {
		return nil, err
	}
	if !slices.Contains([]string{"start", "stop", "restart", "reload"}, in.Action) {
		return nil, &opError{"bad_request", in.Action}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 100*time.Second)
	defer cancel()
	out, err := m.system(ctx, "systemctl", in.Action, in.Unit+".service")
	if err != nil {
		err = &opError{"failed", strings.TrimSpace(out + " " + err.Error())}
	}
	m.audit(r, in.Action, in.Unit, err)
	m.refresh()
	return done, err
}

var done = map[string]bool{"ok": true}

// refresh asks the collector for a new sample.
func (m *manager) refresh() {
	select {
	case m.c.kick <- struct{}{}:
	default:
	}
}

func (m *manager) logs(_ http.ResponseWriter, r *http.Request) (any, error) {
	name := r.URL.Query().Get("unit")
	if err := m.unit(name); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	out, err := m.system(ctx, "journalctl", "-u", name+".service", "-n", "300", "--no-pager", "-o", "short-iso")
	if err != nil {
		return nil, err
	}
	return map[string]string{"log": out}, nil
}

func (m *manager) project(name string) (provision.MonitorProject, error) {
	for _, p := range readProjects(m.c.Dir) {
		if p.Name == name && unitRe.MatchString(name) {
			return p, nil
		}
	}
	return provision.MonitorProject{}, &opError{"missing", name}
}

func (m *manager) backup(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Project string }
	if err := body(r, &in); err != nil {
		return nil, err
	}
	p, err := m.project(in.Project)
	if err != nil {
		return nil, err
	}
	out, err := m.system(r.Context(), "systemctl", "start", "--no-block", "versa-backup-"+p.Name+".service")
	if err != nil {
		err = &opError{"failed", strings.TrimSpace(out)}
	}
	m.audit(r, "backup", p.Name, err)
	time.AfterFunc(20*time.Second, m.refresh)
	return done, err
}

func (m *manager) reboot(_ http.ResponseWriter, r *http.Request) (any, error) {
	m.jobMu.Lock()
	defer m.jobMu.Unlock()
	if m.rebooting || m.running() {
		return nil, &opError{code: "busy"}
	}
	// a few seconds later: this answer and the message leave first
	out, err := m.system(r.Context(), "systemd-run", "--quiet", "--collect", "--on-active=5", "systemctl", "reboot")
	if err != nil {
		err = &opError{"failed", strings.TrimSpace(out)}
	}
	m.audit(r, "reboot", "", err)
	if err == nil {
		m.rebooting = true
		ip := r.Header.Get("X-Versa-IP")
		m.tell("Reboot asked from the dashboard ("+ip+")", "Reinicio pedido desde el dashboard ("+ip+")")
	}
	return done, err
}

func (m *manager) testAlert(_ http.ResponseWriter, r *http.Request) (any, error) {
	var errs []error
	n := 0
	for _, p := range readProjects(m.c.Dir) {
		if p.WebhookURL == "" && p.Email == nil {
			continue
		}
		n++
		text := "versaDeploy: test alert from the dashboard"
		if m.language == "es" {
			text = "versaDeploy: alerta de prueba desde el dashboard"
		}
		if err := m.test(p, text); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p.Name, err))
		}
	}
	if n == 0 {
		return nil, &opError{code: "no_alerts"}
	}
	err := errors.Join(errs...)
	m.audit(r, "test-alert", "", err)
	return done, err
}

// ---- jobs: installs and updates, which take minutes

// Job is an install or update started from the dashboard.
type Job struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	Started time.Time `json:"started"`
	State   string    `json:"state"` // running | ok | failed
	Log     string    `json:"log,omitempty"`
}

var sshPortRe = regexp.MustCompile(`(?m)^port (\d{1,5})$`)

var jobRe = regexp.MustCompile(`^[0-9]{14}-[a-f0-9]{6}$`)

func (m *manager) upgrade(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Security bool }
	if err := body(r, &in); err != nil {
		return nil, err
	}
	title := "upgrade"
	if in.Security {
		title = "security upgrade"
	}
	return m.start(r, title, provision.SystemUpgradeBundle(in.Security))
}

func (m *manager) install(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Step, Package string }
	if err := body(r, &in); err != nil {
		return nil, err
	}
	var b provision.Bundle
	var err error
	if in.Package != "" {
		b, err = provision.PackageBundle(in.Package)
	} else {
		s := m.c.latest.Load()
		if s == nil {
			return nil, &opError{code: "busy"}
		}
		// asked to sshd: with socket activation (Ubuntu 24.04) systemd holds the port
		out, _ := m.system(r.Context(), "sshd", "-T")
		port := 22
		if p := sshPortRe.FindStringSubmatch(out); p != nil {
			port, _ = strconv.Atoi(p[1]) // digits
		}
		b, err = provision.ServerBundle(in.Step, r.Header.Get("X-Versa-IP"), port, s.CPUs, s.Mem.TotalMB)
	}
	if err != nil {
		return nil, &opError{"bad_request", err.Error()}
	}
	return m.start(r, "install "+in.Package+in.Step, b)
}

// start runs a bundle in its own systemd unit: it goes on if the monitor restarts, and
// the collector's sandbox doesn't apply to it. One at a time: they share apt's lock.
func (m *manager) start(r *http.Request, title string, b provision.Bundle) (any, error) {
	m.jobMu.Lock()
	defer m.jobMu.Unlock()
	if m.rebooting || m.running() {
		return nil, &opError{code: "busy"}
	}
	var rnd [3]byte
	_, _ = rand.Read(rnd[:]) // never fails (crypto/rand)
	j := Job{ID: time.Now().UTC().Format("20060102150405") + "-" + hex.EncodeToString(rnd[:]), Title: title, Started: time.Now()}
	dir := filepath.Join(m.jobs, j.ID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	meta, err := json.Marshal(j)
	if err != nil {
		return nil, err
	}
	for name, data := range b {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			return nil, err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "job.json"), meta, 0600); err != nil {
		return nil, err
	}
	out, err := m.system(r.Context(), "systemd-run", "--quiet", "--collect", "--unit=versa-job-"+j.ID, "--setenv=HOME=/root", "--property=RuntimeMaxSec=3600",
		"/bin/bash", "-c", `bash "$1/run.sh" > "$1/log" 2>&1 < /dev/null; echo $? > "$1/exit"; rm -f "$1/env" "$1/run.sh"`, "versa-job", dir)
	if err != nil {
		err = &opError{"failed", strings.TrimSpace(out)}
		_ = os.RemoveAll(dir)
	}
	m.audit(r, title, "", err)
	if err != nil {
		return nil, err
	}
	m.prune()
	go func() {
		for range 1800 {
			time.Sleep(2 * time.Second)
			if m.state(j.ID) != "running" {
				break
			}
		}
		m.refresh()
	}()
	return j, nil
}

func (m *manager) ids() []string {
	ds, _ := os.ReadDir(m.jobs)
	var out []string
	for _, d := range ds {
		if jobRe.MatchString(d.Name()) {
			out = append(out, d.Name())
		}
	}
	slices.Sort(out)
	slices.Reverse(out)
	return out
}

func (m *manager) prune() {
	for i, id := range m.ids() {
		if i >= jobsKept {
			if err := os.RemoveAll(filepath.Join(m.jobs, id)); err != nil {
				log.Printf("job %s: %v", id, err)
			}
		}
	}
}

func (m *manager) running() bool {
	ids := m.ids()
	return len(ids) > 0 && m.state(ids[0]) == "running"
}

func (m *manager) state(id string) string {
	exit := func() string {
		data, err := os.ReadFile(filepath.Join(m.jobs, id, "exit")) //nolint:gosec // our own file
		switch {
		case err != nil:
			return ""
		case strings.TrimSpace(string(data)) == "0":
			return "ok"
		}
		return "failed"
	}
	if s := exit(); s != "" {
		return s
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if out, _ := m.system(ctx, "systemctl", "is-active", "versa-job-"+id+".service"); strings.HasPrefix(out, "activ") {
		return "running"
	}
	if s := exit(); s != "" { // finished in between
		return s
	}
	return "failed" // cut by a reboot
}

func (m *manager) read(id string) (Job, error) {
	var j Job
	if !jobRe.MatchString(id) {
		return j, &opError{"missing", id}
	}
	readJSON(filepath.Join(m.jobs, id, "job.json"), &j)
	if j.ID == "" {
		return j, &opError{"missing", id}
	}
	j.State = m.state(id)
	return j, nil
}

func (m *manager) listJobs() []Job {
	out := []Job{}
	for _, id := range m.ids() {
		if j, err := m.read(id); err == nil {
			out = append(out, j)
		}
	}
	return out
}

func (m *manager) job(_ http.ResponseWriter, r *http.Request) (any, error) {
	j, err := m.read(r.URL.Query().Get("id"))
	if err != nil {
		return nil, err
	}
	data, _ := os.ReadFile(filepath.Join(m.jobs, j.ID, "log")) //nolint:gosec // our own file; empty at first
	j.Log = strings.ToValidUTF8(string(data[max(0, len(data)-200_000):]), "?")
	return j, nil
}

// ---- the projects' files

func (m *manager) file(op string) func(http.ResponseWriter, *http.Request) (any, error) {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		q := r.URL.Query()
		p, err := m.project(q.Get("project"))
		if err != nil {
			return nil, err
		}
		rel, arg := q.Get("path"), q.Get("arg")
		if strings.ContainsRune(rel, 0) || strings.ContainsRune(arg, 0) {
			return nil, &opError{code: "bad_request"}
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
		defer cancel()
		if op == "download" {
			// a failure after the first bytes can only cut the file
			dw := &downloadWriter{w: w, name: filepath.Base(rel)}
			err := m.fileOp(ctx, p, op, rel, arg, nil, dw)
			m.audit(r, op, p.Name+": "+rel, err)
			if err != nil && dw.started {
				panic(http.ErrAbortHandler)
			}
			if err == nil {
				dw.start() // an empty file
			}
			return nil, err
		}
		var out bytes.Buffer
		err = m.fileOp(ctx, p, op, rel, arg, r.Body, &out)
		if op != "list" {
			m.audit(r, op, p.Name+": "+rel, err)
		}
		if err != nil {
			return nil, err
		}
		if out.Len() == 0 {
			return done, nil
		}
		return json.RawMessage(out.Bytes()), nil
	}
}

type downloadWriter struct {
	w       http.ResponseWriter
	name    string
	started bool
}

func (d *downloadWriter) start() {
	if !d.started {
		d.started = true
		d.w.Header().Set("Content-Type", "application/octet-stream")
		d.w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+urlEscape(d.name))
	}
}

func (d *downloadWriter) Write(b []byte) (int, error) {
	d.start()
	return d.w.Write(b)
}

func urlEscape(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// fileUser is who opens a project's files: its deploy_user. The folder itself may belong
// to root on servers prepared by hand. Without one
// (registered by an older build), the folder's owner.
func fileUser(p provision.MonitorProject, root string) (string, error) {
	if p.User != "" {
		if u, err := user.Lookup(p.User); p.User == "root" || err == nil && u.Uid == "0" {
			return "", &opError{"root_user", p.User}
		}
		return p.User, nil
	}
	fi, err := os.Stat(root)
	if err != nil {
		return "", fileError(err)
	}
	uid, ok := ownerOf(fi)
	if !ok || uid == 0 {
		return "", &opError{"root_owned", root}
	}
	return strconv.Itoa(uid), nil
}

// runFileOp runs FileOp in a process of the project's user that can write only there.
func runFileOp(ctx context.Context, p provision.MonitorProject, op, rel, arg string, in io.Reader, out io.Writer) error {
	root, err := filepath.EvalSymlinks(p.RemotePath)
	if err != nil {
		return fileError(err)
	}
	uid, err := fileUser(p, root)
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "systemd-run", "--quiet", "--pipe", "--wait", "--collect", "--uid="+uid,
		"-p", "NoNewPrivileges=yes", "-p", "ProtectSystem=strict", "-p", "ReadWritePaths="+root, "-p", "PrivateTmp=yes", "-p", "PrivateDevices=yes", "-p", "UMask=0002",
		"-p", "MemoryMax=256M", "-p", "RuntimeMaxSec=600", self, "agent", "file", "--", op, root, rel, arg)
	var stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = in, out, &stderr, 5*time.Second
	if err := cmd.Run(); err != nil {
		if stderr.Len() == 0 {
			return err
		}
		return errorCode(stderr.String())
	}
	return nil
}
