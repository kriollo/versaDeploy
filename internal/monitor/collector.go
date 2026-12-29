package monitor

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/user/versaDeploy/internal/notify"
	"github.com/user/versaDeploy/internal/provision"
)

const (
	tick      = time.Minute
	slowEvery = 30 // ticks between full probes
	scanEvery = 12 * time.Hour
	// a problem that a deploy or a restart also causes must last this many ticks
	steadyTicks = 3
)

// Point is one sample of the charts. Short keys: thousands of them reach the browser.
type Point struct {
	T    int64   `json:"t"` // unix time
	CPU  float64 `json:"c"` // %
	Mem  float64 `json:"m"` // %
	Swap float64 `json:"s"` // %
	Load float64 `json:"l"`
	Disk float64 `json:"d"`  // % of the fullest one
	Rx   float64 `json:"rx"` // bytes/s
	Tx   float64 `json:"tx"`
	Req  float64 `json:"q"` // web requests/min
	Err  float64 `json:"e"` // of them, answered 5xx
}

// State is state.json: what the dashboard shows.
type State struct {
	Version  string    `json:"version"`
	Snapshot *Snapshot `json:"snapshot"`
	Findings []Finding `json:"findings"`
	Vulns    []Vuln    `json:"vulns"`
	Scanned  time.Time `json:"scanned"` // zero: not yet
	ScanErr  string    `json:"scan_error"`
	Scan     bool      `json:"scan"` // provision.monitor.vulnerabilities
}

// Collector reads the server every minute, keeps the history and sends the alerts.
type Collector struct {
	kick               chan struct{} // asks for a full sample now
	latest             atomic.Pointer[Snapshot]
	Dir, Data, Version string
	Send               func(p provision.MonitorProject, text string) error
	Run                func(ctx context.Context, script string) (string, error)

	cfg      provision.MonitorSettings
	projects []provision.MonitorProject
	prev     *Snapshot
	slow     Slow
	state    State
	scanner  *Scanner
	logs     map[string]logPos
	alerts   map[string]*alert
	nextScan time.Time
	ten      []Point
	scans    chan scanResult
}

type scanResult struct {
	vulns []Vuln
	err   error
}

// alert follows one critical finding. It is saved, so a restart doesn't repeat messages.
type alert struct {
	Title string `json:"title"`
	Seen  int    `json:"seen"` // consecutive ticks with the problem
	Gone  int    `json:"gone"` // consecutive ticks without it
	Sent  bool   `json:"sent"`
}

type logPos struct {
	info os.FileInfo
	off  int64
}

// NewCollector returns the collector of this server's monitor.
func NewCollector(version string) *Collector {
	return &Collector{Dir: provision.MonitorDir, Data: provision.MonitorDataDir, Version: version,
		Send: func(p provision.MonitorProject, text string) error {
			return sendAlert(p, text)
		},
		Run: func(ctx context.Context, script string) (string, error) {
			cmd := exec.CommandContext(ctx, "/bin/sh")
			cmd.Stdin = strings.NewReader(script)
			cmd.WaitDelay = 5 * time.Second
			out, err := cmd.Output()
			return string(out), err
		}}
}

// Loop collects until ctx ends.
func (c *Collector) Loop(ctx context.Context) error {
	if err := c.load(); err != nil {
		return err
	}
	c.kick = make(chan struct{}, 1)
	if c.cfg.Manage && c.cfg.PasswordHash != "" {
		go func() {
			if err := newManager(c).listen(ctx); err != nil {
				log.Printf("manage: %v", err)
			}
		}()
	}
	timer := time.NewTicker(tick)
	defer timer.Stop()
	full := true
	for n := 1; ; n++ {
		if err := c.Tick(ctx, full); err != nil && ctx.Err() == nil {
			log.Printf("collect: %v", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
			full = n%slowEvery == 0
		case <-c.kick: // an action changed something
			full = true
		}
	}
}

func (c *Collector) load() error {
	data, err := os.ReadFile(filepath.Join(c.Dir, "config.json"))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, &c.cfg); err != nil {
		return fmt.Errorf("config.json: %w", err)
	}
	c.logs, c.alerts, c.scanner, c.scans = map[string]logPos{}, map[string]*alert{}, NewScanner(), make(chan scanResult, 1)
	// all of these are rebuilt when missing or damaged
	readJSON(filepath.Join(c.Data, "alerts.json"), &c.alerts)
	readJSON(filepath.Join(c.Data, "osv.json"), &c.scanner.Cache)
	if c.alerts == nil {
		c.alerts = map[string]*alert{}
	}
	if c.scanner.Cache == nil {
		c.scanner.Cache = map[string]osvVuln{}
	}
	var old State
	readJSON(filepath.Join(c.Data, "state.json"), &old)
	c.state = State{Version: c.Version, Scan: c.cfg.Vulnerabilities}
	if c.cfg.Vulnerabilities {
		c.state.Vulns, c.state.Scanned = old.Vulns, old.Scanned
	}
	return nil
}

func readJSON(file string, into any) {
	if data, err := os.ReadFile(file); err == nil { //nolint:gosec // the monitor's own files
		_ = json.Unmarshal(data, into)
	}
}

// Tick takes one sample. With full it also reads what changes slowly.
func (c *Collector) Tick(ctx context.Context, full bool) error {
	c.projects = readProjects(c.Dir)
	var list []Project
	for _, p := range c.projects {
		list = append(list, Project{p.Name, p.RemotePath})
	}
	limit := 50 * time.Second
	if full {
		limit = 5 * time.Minute
	}
	pctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	out, err := c.Run(pctx, ProbeScript(full, list))
	if err != nil && out == "" {
		return err
	}
	s := Parse(out, time.Now())
	if s.Mem.TotalMB == 0 {
		return fmt.Errorf("the probe returned nothing useful")
	}
	if full {
		c.slow = s.Slow
		if err := c.ensureCert(s.Host); err != nil {
			log.Printf("certificate: %v", err)
		}
	} else {
		s.Slow = c.slow
	}
	if p, ok := c.point(s); ok {
		if err := c.record(p); err != nil {
			return err
		}
	}
	c.prev = s

	select {
	case r := <-c.scans:
		c.state.ScanErr = ""
		if r.err != nil {
			c.state.ScanErr = r.err.Error()
			log.Printf("vulnerabilities: %v", r.err)
			c.nextScan = time.Now().Add(time.Hour)
		} else {
			c.state.Vulns, c.state.Scanned = r.vulns, time.Now()
		}
		if err := c.write("osv.json", c.scanner.Cache); err != nil {
			return err
		}
	default:
	}
	if full && c.cfg.Vulnerabilities && time.Now().After(c.nextScan) {
		c.nextScan = time.Now().Add(scanEvery)
		go c.scan(ctx, *s, list)
	}

	c.state.Snapshot = s
	c.latest.Store(s)
	c.state.Findings = Check(s, c.cfg.Language)
	if f, ok := vulnFinding(c.state.Vulns, c.cfg.Language); ok {
		c.state.Findings = sortFindings(append(c.state.Findings, f))
	}
	if err := c.alert(); err != nil {
		return err
	}
	return c.write("state.json", c.state)
}

// scan runs apart: the first one downloads hundreds of records. The scanner is only used
// here until the result is received, and the next one starts hours later.
func (c *Collector) scan(ctx context.Context, s Snapshot, list []Project) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	var deps []Dep
	for _, p := range list {
		deps = append(deps, AppDeps(p)...)
	}
	vulns, err := c.scanner.Scan(ctx, &s, deps)
	select {
	case c.scans <- scanResult{vulns, err}:
	case <-ctx.Done():
	}
}

func vulnFinding(vs []Vuln, lang string) (Finding, bool) {
	n, critical := 0, 0
	for _, v := range vs {
		if v.Fixed != "" && (v.Severity == "critical" || v.Severity == "high") {
			n++
			if v.Severity == "critical" {
				critical++
			}
		}
	}
	if critical > 0 { // also an alert
		f := Finding{ID: "vulns-critical", Level: Critical, Title: fmt.Sprintf("%d critical vulnerabilities already have a fix (%d serious ones in all)", critical, n), Fix: "Update the packages in the vulnerability list"}
		if lang == "es" {
			f.Title, f.Fix = fmt.Sprintf("%d vulnerabilidades críticas ya tienen arreglo (%d graves en total)", critical, n), "Actualiza los paquetes de la lista de vulnerabilidades"
		}
		return f, true
	}
	f := Finding{ID: "vulns", Level: Warning, Title: fmt.Sprintf("%d serious vulnerabilities already have a fix", n), Fix: "Update the packages in the vulnerability list"}
	if lang == "es" {
		f.Title, f.Fix = fmt.Sprintf("%d vulnerabilidades graves ya tienen arreglo", n), "Actualiza los paquetes de la lista de vulnerabilidades"
	}
	return f, n > 0
}

func readProjects(dir string) (out []provision.MonitorProject) {
	files, _ := filepath.Glob(filepath.Join(dir, "projects", "*.json"))
	for _, f := range files {
		var p provision.MonitorProject
		if readJSON(f, &p); p.Name != "" {
			out = append(out, p)
		}
	}
	return out
}

// point turns two samples into rates; the first one after a start gives none.
func (c *Collector) point(s *Snapshot) (Point, bool) {
	req, errs := c.webRequests()
	p := c.prev
	if p == nil || s.cpuTotal <= p.cpuTotal || s.Uptime < p.Uptime {
		return Point{}, false
	}
	secs := s.Time.Sub(p.Time).Seconds()
	if secs < 1 {
		return Point{}, false
	}
	rate := func(now, before uint64) float64 {
		if now < before { // an interface went away
			return 0
		}
		return float64(now-before) / secs
	}
	pt := Point{T: s.Time.Unix(), CPU: 100 * float64(s.cpuBusy-min(s.cpuBusy, p.cpuBusy)) / float64(s.cpuTotal-p.cpuTotal),
		Mem: 100 * float64(s.Mem.TotalMB-s.Mem.AvailableMB) / float64(s.Mem.TotalMB), Rx: rate(s.rx, p.rx), Tx: rate(s.tx, p.tx),
		Req: float64(req) * 60 / secs, Err: float64(errs) * 60 / secs}
	if s.Mem.SwapMB > 0 {
		pt.Swap = 100 * float64(s.Mem.SwapMB-s.Mem.SwapFreeMB) / float64(s.Mem.SwapMB)
	}
	if len(s.Load) > 0 {
		pt.Load = s.Load[0]
	}
	for _, d := range s.Disks {
		pt.Disk = max(pt.Disk, float64(d.Used))
	}
	return pt.round(), true
}

func (p Point) round() Point {
	for _, f := range []*float64{&p.CPU, &p.Mem, &p.Swap, &p.Load, &p.Disk, &p.Rx, &p.Tx, &p.Req, &p.Err} {
		*f = float64(int64(*f*10+0.5)) / 10
	}
	return p
}

// webRequests counts the lines added to the access logs since the last call.
func (c *Collector) webRequests() (total, errs int) {
	files := []string{"/var/log/nginx/access.log"}
	apache, _ := filepath.Glob("/var/log/apache2/*access.log")
	for _, f := range append(files, apache...) {
		n, e := c.countLog(f)
		total, errs = total+n, errs+e
	}
	return total, errs
}

func (c *Collector) countLog(file string) (total, errs int) {
	f := openRegular(file)
	if f == nil {
		return 0, 0
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0, 0
	}
	pos, known := c.logs[file]
	switch {
	case !known: // from now on
		c.logs[file] = logPos{fi, fi.Size()}
		return 0, 0
	case !os.SameFile(pos.info, fi) || fi.Size() < pos.off: // rotated
		pos.off = 0
	}
	// ponytail: at most 64 MB per minute (some 5,000 requests/s); more are not counted
	data, _ := io.ReadAll(io.LimitReader(io.NewSectionReader(f, pos.off, fi.Size()-pos.off), 64<<20))
	end := bytes.LastIndexByte(data, '\n') + 1
	for line := range bytes.Lines(data[:end]) {
		total++
		// `"GET / HTTP/1.1" 502 157 …`: the first `" ` closes the request
		if i := bytes.Index(line, []byte(`" `)); i > 0 && len(line) > i+5 && line[i+2] == '5' && line[i+5] == ' ' {
			errs++
		}
	}
	next := pos.off + int64(end)
	if len(data) == 64<<20 {
		next = fi.Size()
	}
	c.logs[file] = logPos{fi, next}
	return total, errs
}

// The history: one point per minute for a day, one per ten minutes for a month.
const (
	minuteFile, minuteKeep = "minutes.jsonl", 24 * 60
	tenFile, tenKeep       = "tens.jsonl", 30 * 24 * 6
)

func (c *Collector) record(p Point) error {
	if err := c.appendPoint(minuteFile, minuteKeep, p); err != nil {
		return err
	}
	if c.ten = append(c.ten, p); len(c.ten) < 10 {
		return nil
	}
	avg := average(c.ten)
	c.ten = nil
	return c.appendPoint(tenFile, tenKeep, avg)
}

func average(ps []Point) Point {
	var a Point
	n := float64(len(ps))
	for _, p := range ps {
		a.CPU, a.Mem, a.Swap, a.Load, a.Disk = a.CPU+p.CPU/n, a.Mem+p.Mem/n, a.Swap+p.Swap/n, a.Load+p.Load/n, a.Disk+p.Disk/n
		a.Rx, a.Tx, a.Req, a.Err = a.Rx+p.Rx/n, a.Tx+p.Tx/n, a.Req+p.Req/n, a.Err+p.Err/n
	}
	a.T = ps[len(ps)-1].T
	return a.round()
}

func (c *Collector) appendPoint(name string, keep int, p Point) error {
	file := filepath.Join(c.Data, name)
	line, err := json.Marshal(p)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0640) //nolint:gosec // the dashboard's group reads it
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	// rewritten once in a while, not every minute
	if p.T/60%60 == 0 || name == tenFile {
		points, err := readPoints(file)
		if err != nil {
			return err
		}
		if len(points) > keep+keep/10 {
			var b bytes.Buffer
			for _, p := range points[len(points)-keep:] {
				l, err := json.Marshal(p)
				if err != nil {
					return err
				}
				b.Write(append(l, '\n'))
			}
			return writeFile(file, b.Bytes(), 0640)
		}
	}
	return nil
}

func readPoints(file string) ([]Point, error) {
	data, err := os.ReadFile(file) //nolint:gosec // the monitor's own files
	if err != nil {
		return nil, err
	}
	var out []Point
	for line := range bytes.Lines(data) {
		var p Point
		if json.Unmarshal(line, &p) == nil { // a line cut by a power loss is skipped
			out = append(out, p)
		}
	}
	return out, nil
}

func (c *Collector) write(name string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(c.Data, name), data, 0640)
}

// writeFile replaces the file at once: the dashboard never reads half of it.
func writeFile(file string, data []byte, mode os.FileMode) error {
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

// alert sends each critical finding once, and once more when it is solved.
func (c *Collector) alert() error {
	now := map[string]Finding{}
	for _, f := range c.state.Findings {
		if f.Level == Critical {
			now[f.ID] = f
		}
	}
	var bad, good []string
	var told []*alert
	for id, f := range now {
		a := c.alerts[id]
		if a == nil {
			a = &alert{}
			c.alerts[id] = a
		}
		a.Title, a.Gone = f.Title, 0
		a.Seen++
		if !a.Sent && (!f.Steady || a.Seen >= steadyTicks) {
			told = append(told, a)
			bad = append(bad, "🔴 "+f.Title+"\n   → "+f.Fix)
		}
	}
	for id, a := range c.alerts {
		if _, still := now[id]; still {
			continue
		}
		a.Seen = 0
		if a.Gone++; !a.Sent || a.Gone >= steadyTicks {
			if a.Sent {
				good = append(good, "🟢 "+a.Title)
			}
			delete(c.alerts, id)
		}
	}
	slices.Sort(bad)
	slices.Sort(good)
	for i, lines := range [][]string{bad, good} {
		if len(lines) == 0 {
			continue
		}
		head := []string{"needs attention", "solved"}[i]
		if c.cfg.Language == "es" {
			head = []string{"necesita atención", "resuelto"}[i]
		}
		// a problem nobody received is sent again in the next minute
		if notifyAll(c.projects, c.Send, fmt.Sprintf("[%s] %s\n%s", c.state.Snapshot.Host, head, strings.Join(lines, "\n"))) && i == 0 {
			for _, a := range told {
				a.Sent = true
			}
		}
	}
	return c.write("alerts.json", c.alerts)
}

// sendAlert reaches a project's webhook and mail. One of them is enough: the other one's
// failure must not repeat the message every minute.
func sendAlert(p provision.MonitorProject, text string) error {
	err := sendAll(p, text)
	var some *partialError
	if errors.As(err, &some) {
		log.Printf("alert for %s: %v", p.Name, err)
		return nil
	}
	return err
}

// partialError: one destination failed and the other one got the message.
type partialError struct{ error }

func sendAll(p provision.MonitorProject, text string) error {
	var errs []error
	n := 0
	if p.WebhookURL != "" {
		n++
		if err := notify.Send(p.WebhookURL, p.ChatID, text, map[string]any{"project": p.Name, "status": "alert"}); err != nil {
			errs = append(errs, fmt.Errorf("webhook: %w", err))
		}
	}
	if p.Email != nil {
		n++
		if err := notify.Mail(p.Email, text); err != nil {
			errs = append(errs, err)
		}
	}
	err := errors.Join(errs...)
	if len(errs) > 0 && len(errs) < n {
		return &partialError{err}
	}
	return err
}

// notifyAll sends text once per destination (several projects usually share one) and reports
// whether somebody received it, or nobody asked for alerts.
func notifyAll(projects []provision.MonitorProject, send func(provision.MonitorProject, string) error, text string) bool {
	sent := map[string]bool{}
	ok := false
	for _, p := range projects {
		key := p.WebhookURL + " " + p.ChatID
		if p.Email != nil {
			key += fmt.Sprint(*p.Email)
		}
		if p.WebhookURL == "" && p.Email == nil || sent[key] {
			continue
		}
		sent[key] = true
		if err := send(p, text); err != nil {
			log.Printf("alert for %s: %v", p.Name, err)
			continue
		}
		ok = true
	}
	return ok || len(sent) == 0
}

// ensureCert gives the dashboard its certificate: a copy of the domain's (its private key
// is readable only by root), or a self-signed one that lasts.
func (c *Collector) ensureCert(host string) error {
	if c.cfg.Port == 0 {
		return nil
	}
	dir := filepath.Join(c.Dir, "tls")
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if c.cfg.CertDir != "" {
		cert, err := os.ReadFile(filepath.Join(c.cfg.CertDir, "fullchain.pem"))
		key, kerr := os.ReadFile(filepath.Join(c.cfg.CertDir, "privkey.pem"))
		if err == nil && kerr == nil {
			if old, _ := os.ReadFile(certFile); bytes.Equal(old, cert) { //nolint:gosec // our own file
				if _, err := os.Stat(keyFile); err == nil {
					return nil
				}
			}
			return writePair(certFile, keyFile, cert, key)
		}
	}
	if old, err := os.ReadFile(certFile); err == nil { //nolint:gosec // our own file
		if b, _ := pem.Decode(old); b != nil {
			if x, err := x509.ParseCertificate(b.Bytes); err == nil && time.Until(x.NotAfter) > 30*24*time.Hour {
				if _, err := os.Stat(keyFile); err == nil {
					return nil
				}
			}
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return err
	}
	now := time.Now()
	tmpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "versa monitor " + host}, DNSNames: []string{host},
		NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(2, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	kder, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	return writePair(certFile, keyFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kder}))
}

// writePair writes both files readable by the dashboard's group (the directory's).
func writePair(certFile, keyFile string, cert, key []byte) error {
	dir, err := os.Stat(filepath.Dir(certFile))
	if err != nil {
		return err
	}
	for _, f := range []struct {
		name string
		data []byte
	}{{certFile, cert}, {keyFile, key}} {
		tmp := f.name + ".tmp"
		if err := os.WriteFile(tmp, f.data, 0600); err != nil {
			return err
		}
		if err := shareWithGroup(tmp, dir); err != nil {
			return err
		}
		if err := os.Rename(tmp, f.name); err != nil {
			return err
		}
	}
	return nil
}
