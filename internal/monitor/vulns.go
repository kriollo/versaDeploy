package monitor

import (
	"bytes"
	"cmp"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

// Vuln is a known vulnerability of something installed on the server.
type Vuln struct {
	ID        string `json:"id"` // CVE when it has one
	Package   string `json:"package"`
	Installed string `json:"installed"`
	Fixed     string `json:"fixed"`    // version that fixes it; "" = no fix published
	Severity  string `json:"severity"` // critical | high | medium | low | unknown
	Summary   string `json:"summary"`
	Source    string `json:"source"` // "system", or the project's name
	URL       string `json:"url"`
}

// Dep is an installed package as OSV (osv.dev) names it.
type Dep struct{ Ecosystem, Name, Version, Source string }

const osvAPI = "https://api.osv.dev"

// Scanner asks OSV for the vulnerabilities of the installed packages. Only package names
// and versions leave the server.
type Scanner struct {
	API    string
	Client *http.Client
	Cache  map[string]osvVuln // by OSV id; saved between runs
}

// NewScanner returns a scanner for the public OSV API.
func NewScanner() *Scanner {
	return &Scanner{API: osvAPI, Client: &http.Client{Timeout: 60 * time.Second}, Cache: map[string]osvVuln{}}
}

// osvVuln is what is kept of an OSV record.
type osvVuln struct {
	Modified string            `json:"modified"`
	CVE      string            `json:"cve"`
	CVEs     int               `json:"cves"`
	Severity string            `json:"severity"`
	Summary  string            `json:"summary"`
	Fixed    map[string]string `json:"fixed"` // "ecosystem|package" → versions
	Ignore   bool              `json:"ignore"`
}

// SystemDeps are the distro's packages: Debian's and Ubuntu's advisories are per source
// package. dnf servers have their own advisories (see Scan).
func SystemDeps(s *Snapshot) []Dep {
	eco := ""
	switch s.OSID {
	case "debian":
		eco = "Debian:" + s.OSVersion
	case "ubuntu":
		eco = "Ubuntu:" + s.OSVersion
		if y, m, _ := strings.Cut(s.OSVersion, "."); m == "04" && atoi(y)%2 == 0 {
			eco += ":LTS"
		}
	default:
		return nil
	}
	var out []Dep
	seen := map[Dep]bool{}
	for _, p := range s.Packages {
		d := Dep{eco, p.Source, p.SourceVersion, "system"}
		if kernelSourceRe.MatchString(p.Source) {
			continue // thousands open in every kernel, also an updated one: Check covers it (upgrades, reboot)
		}
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

var kernelSourceRe = regexp.MustCompile(`^linux(-(signed|meta|restricted|hwe|aws|gcp|azure|oracle|ibm|kvm|raspi|lowlatency|virtual|firmware).*)?$`)

// Scan returns the vulnerabilities of the system's packages and of deps (the apps'),
// the ones with a fix first.
func (c *Scanner) Scan(ctx context.Context, s *Snapshot, deps []Dep) ([]Vuln, error) {
	deps = append(SystemDeps(s), deps...)
	var out []Vuln
	used := map[string]bool{}
	found := map[string][]Dep{}
	need := map[string]string{} // id → modified
	for batch := range slices.Chunk(deps, 500) {
		type pkg struct {
			Name      string `json:"name"`
			Ecosystem string `json:"ecosystem"`
		}
		type query struct {
			Package   pkg    `json:"package"`
			Version   string `json:"version"`
			PageToken string `json:"page_token,omitempty"`
		}
		var qs []query
		for _, d := range batch {
			qs = append(qs, query{Package: pkg{d.Name, d.Ecosystem}, Version: d.Version})
		}
		for page := 0; len(qs) > 0 && page < 10; page++ {
			var res struct {
				Results []struct {
					Vulns []struct{ ID, Modified string } `json:"vulns"`
					Next  string                          `json:"next_page_token"`
				} `json:"results"`
			}
			if err := c.call(ctx, "/v1/querybatch", map[string]any{"queries": qs}, &res); err != nil {
				return nil, err
			}
			if len(res.Results) != len(qs) {
				return nil, fmt.Errorf("osv.dev answered %d results for %d packages", len(res.Results), len(qs))
			}
			var next []query
			var nextBatch []Dep
			for i, r := range res.Results {
				for _, v := range r.Vulns {
					// distro bulletins repeat the CVEs, which come one by one
					if !osvIDRe.MatchString(v.ID) || strings.HasPrefix(v.ID, "DSA-") || strings.HasPrefix(v.ID, "DLA-") || strings.HasPrefix(v.ID, "USN-") {
						continue
					}
					found[v.ID] = append(found[v.ID], batch[i])
					need[v.ID] = v.Modified
				}
				if r.Next != "" {
					qs[i].PageToken = r.Next
					next, nextBatch = append(next, qs[i]), append(nextBatch, batch[i])
				}
			}
			qs, batch = next, nextBatch
		}
	}
	// dnf knows which advisories apply to the enabled repositories and module streams
	advisories := map[string][]string{}
	for _, u := range s.Upgrades {
		if u.Security && advisoryRe.MatchString(u.Version) {
			advisories[u.Version] = append(advisories[u.Version], u.Pkg)
			need[u.Version] = ""
		}
	}
	if err := c.load(ctx, need); err != nil {
		return nil, err
	}

	for id, ds := range found {
		used[id] = true
		o := c.Cache[id]
		if o.Ignore {
			continue
		}
		for _, d := range ds {
			out = append(out, Vuln{ID: cmp.Or(o.CVE, id), Package: d.Name, Installed: d.Version, Fixed: o.Fixed[d.Ecosystem+"|"+d.Name],
				Severity: cmp.Or(o.Severity, "unknown"), Summary: o.Summary, Source: d.Source, URL: "https://osv.dev/vulnerability/" + id})
		}
	}
	for id, pkgs := range advisories {
		used[id] = true
		o := c.Cache[id]
		slices.Sort(pkgs)
		name := pkgs[0]
		if len(pkgs) > 1 {
			name = fmt.Sprintf("%s +%d", name, len(pkgs)-1)
		}
		title := id
		if o.CVE != "" {
			title = o.CVE
			if o.CVEs > 1 {
				title = fmt.Sprintf("%s +%d", o.CVE, o.CVEs-1)
			}
		}
		out = append(out, Vuln{ID: title, Package: name, Fixed: id, Severity: cmp.Or(o.Severity, "unknown"), Summary: o.Summary, Source: "system", URL: "https://osv.dev/vulnerability/" + id})
	}
	for id := range c.Cache {
		if !used[id] {
			delete(c.Cache, id)
		}
	}
	return sortVulns(out), nil
}

var (
	osvIDRe    = regexp.MustCompile(`^[A-Za-z0-9:._-]{4,80}$`)
	advisoryRe = regexp.MustCompile(`^(RHSA|RLSA|ALSA|ELSA|FEDORA)-[A-Za-z0-9:.-]+$`)
	cveRe      = regexp.MustCompile(`CVE-\d{4}-\d{4,}`)
)

var severityRank = map[string]int{"critical": 0, "high": 1, "medium": 2, "low": 3, "unknown": 4}

func sortVulns(vs []Vuln) []Vuln {
	noFix := func(v Vuln) int {
		if v.Fixed == "" {
			return 1
		}
		return 0
	}
	slices.SortFunc(vs, func(a, b Vuln) int {
		return cmp.Or(cmp.Compare(noFix(a), noFix(b)), cmp.Compare(severityRank[a.Severity], severityRank[b.Severity]),
			cmp.Compare(a.Source, b.Source), cmp.Compare(a.Package, b.Package), cmp.Compare(b.ID, a.ID))
	})
	// GitHub, PyPI and Go databases describe the same CVE
	seen := map[[3]string]bool{}
	return slices.DeleteFunc(vs, func(v Vuln) bool {
		k := [3]string{v.ID, v.Package, v.Source}
		dup := seen[k]
		seen[k] = true
		return dup
	})
}

func (c *Scanner) call(ctx context.Context, path string, body, into any) error {
	method, r := http.MethodGet, io.Reader(nil)
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		method, r = http.MethodPost, bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.API+path, r)
	if err != nil {
		return err
	}
	resp, err := c.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &httpError{resp.StatusCode}
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(into)
}

type httpError struct{ code int }

func (e *httpError) Error() string { return fmt.Sprintf("osv.dev answered %d", e.code) }

// load fetches the records missing from the cache or changed since.
func (c *Scanner) load(ctx context.Context, need map[string]string) error {
	type item struct {
		id string
		v  osvVuln
	}
	results := make(chan item, len(need))
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(16)
	for id, modified := range need {
		if old, ok := c.Cache[id]; ok && (modified == "" || old.Modified == modified) {
			continue
		}
		g.Go(func() error {
			var raw osvRecord
			err := c.call(ctx, "/v1/vulns/"+url.PathEscape(id), nil, &raw)
			if he, ok := err.(*httpError); ok && he.code == http.StatusNotFound {
				err = nil // e.g. a Fedora advisory: listed without details
			}
			if err == nil {
				v := raw.compact()
				v.Modified = cmp.Or(modified, v.Modified)
				results <- item{id, v}
			}
			return err
		})
	}
	err := g.Wait()
	close(results)
	for r := range results { // what arrived is kept, even after an error
		c.Cache[r.id] = r.v
	}
	return err
}

type osvRecord struct {
	ID, Modified, Withdrawn, Summary, Details string
	Aliases, Upstream, Related                []string
	Severity                                  []struct{ Type, Score string }
	DatabaseSpecific                          struct{ Severity any } `json:"database_specific"`
	Affected                                  []struct {
		Package struct{ Name, Ecosystem string }
		Ranges  []struct {
			Events []struct{ Fixed string }
		}
		EcosystemSpecific struct{ Urgency any } `json:"ecosystem_specific"`
	}
}

func (r osvRecord) compact() osvVuln {
	v := osvVuln{Modified: r.Modified, Ignore: r.Withdrawn != "", Summary: r.Summary, Fixed: map[string]string{}}
	cves := map[string]bool{}
	for _, id := range slices.Concat([]string{r.ID}, r.Aliases, r.Upstream, r.Related) {
		if cve := cveRe.FindString(id); cve != "" {
			v.CVE = cmp.Or(v.CVE, cve)
			cves[cve] = true
		}
	}
	v.CVEs = len(cves)
	if v.Summary == "" {
		v.Summary = r.Details
	}
	if first, _, ok := strings.Cut(v.Summary, "\n"); ok {
		v.Summary = first
	}
	if s := []rune(v.Summary); len(s) > 220 {
		v.Summary = string(s[:220]) + "…"
	}
	if s, ok := r.DatabaseSpecific.Severity.(string); ok {
		v.Severity = severityName(s)
	}
	for _, s := range r.Severity {
		switch {
		case s.Type == "Ubuntu": // the distro's own judgement of its build
			v.Severity = severityName(s.Score)
		case s.Type == "CVSS_V3" && v.Severity == "":
			v.Severity = cvss3Severity(s.Score)
		}
	}
	if v.Severity == "" { // "Moderate: gcc security update" (RHEL family)
		word, _, _ := strings.Cut(r.Summary, ":")
		v.Severity = severityName(word)
	}
	for _, a := range r.Affected {
		if a.EcosystemSpecific.Urgency == "unimportant" { // Debian: no security impact in its build
			v.Ignore = true
		}
		key := a.Package.Ecosystem + "|" + a.Package.Name
		var fixed []string
		for _, rg := range a.Ranges {
			for _, e := range rg.Events {
				if e.Fixed != "" && e.Fixed != "0" && !slices.Contains(fixed, e.Fixed) && len(fixed) < 4 {
					fixed = append(fixed, e.Fixed)
				}
			}
		}
		if len(fixed) > 0 {
			if old := v.Fixed[key]; old != "" && !slices.Contains(fixed, old) {
				fixed = append([]string{old}, fixed...)
			}
			v.Fixed[key] = strings.Join(fixed, ", ")
		}
	}
	return v
}

func severityName(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "critical":
		return "critical"
	case "high", "important":
		return "high"
	case "medium", "moderate":
		return "medium"
	case "low", "negligible":
		return "low"
	}
	return ""
}

// cvss3Severity computes the CVSS 3.x base score of a vector (first.org's formula).
func cvss3Severity(vector string) string {
	m := map[string]string{}
	for _, p := range strings.Split(vector, "/") {
		if k, v, ok := strings.Cut(p, ":"); ok {
			m[k] = v
		}
	}
	changed := m["S"] == "C"
	w := func(metric string, values map[string]float64) float64 { return values[m[metric]] }
	cia := map[string]float64{"H": 0.56, "L": 0.22}
	pr := map[string]float64{"N": 0.85, "L": 0.62, "H": 0.27}
	if changed {
		pr = map[string]float64{"N": 0.85, "L": 0.68, "H": 0.5}
	}
	iss := 1 - (1-w("C", cia))*(1-w("I", cia))*(1-w("A", cia))
	impact := 6.42 * iss
	if changed {
		impact = 7.52*(iss-0.029) - 3.25*math.Pow(iss-0.02, 15)
	}
	if m["AV"] == "" || impact <= 0 {
		return ""
	}
	exploit := 8.22 * w("AV", map[string]float64{"N": 0.85, "A": 0.62, "L": 0.55, "P": 0.2}) * w("AC", map[string]float64{"L": 0.77, "H": 0.44}) * pr[m["PR"]] * w("UI", map[string]float64{"N": 0.85, "R": 0.62})
	score := impact + exploit
	if changed {
		score *= 1.08
	}
	score = math.Ceil(min(score, 10)*10-1e-6) / 10
	switch {
	case score >= 9:
		return "critical"
	case score >= 7:
		return "high"
	case score >= 4:
		return "medium"
	}
	return "low"
}

// maxDeps is far more than a real app has, and little memory.
const maxDeps = 10_000

// AppDeps lists the packages installed with an app's live release: Composer, npm, Python
// and the modules inside Go binaries. The tree belongs to the deploy user and this runs as
// root, so only names and versions are taken, from regular files of a limited size.
func AppDeps(p Project) []Dep {
	root, err := filepath.EvalSymlinks(filepath.Join(p.RemotePath, "current", "app"))
	if err != nil {
		return nil
	}
	// the deploy user owns the link: it must not send root through the rest of the server
	home, err := filepath.EvalSymlinks(p.RemotePath)
	if err != nil || !strings.HasPrefix(root, home+string(filepath.Separator)) {
		return nil
	}
	seen := map[Dep]bool{}
	add := func(eco, name, version string) {
		if len(seen) < maxDeps && name != "" && version != "" && len(name)+len(version) < 300 {
			seen[Dep{eco, name, version, p.Name}] = true
		}
	}
	files := 0
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // an unreadable folder is skipped
		}
		if files++; files > 300_000 {
			return filepath.SkipAll
		}
		rel, _ := filepath.Rel(root, path)
		depth := strings.Count(rel, "/")
		base := d.Name()
		if d.IsDir() {
			if name, version, ok := distInfo(base); ok {
				add("PyPI", name, version)
				return filepath.SkipDir
			}
			// sources and data, far from where packages live
			if base == ".git" || depth > 4 && !strings.Contains(rel, "node_modules") && !strings.Contains(rel, "site-packages") {
				return filepath.SkipDir
			}
			return nil
		}
		dir := filepath.Dir(rel)
		switch {
		case base == "installed.json" && strings.HasSuffix(dir, "vendor/composer"):
			var c struct {
				Packages []struct{ Name, Version string }
			}
			if json.Unmarshal(readFile(path, 8<<20), &c) == nil {
				for _, k := range c.Packages {
					add("Packagist", k.Name, k.Version)
				}
			}
		case base == "package.json" && npmPackageRe.MatchString(filepath.ToSlash(rel)):
			var k struct{ Name, Version string }
			if json.Unmarshal(readFile(path, 1<<20), &k) == nil {
				add("npm", k.Name, k.Version)
			}
		case depth < 3 && d.Type().IsRegular():
			if fi, err := d.Info(); err == nil && fi.Mode()&0111 != 0 && fi.Size() > 1<<20 {
				goDeps(path, add)
			}
		}
		return nil
	})
	out := make([]Dep, 0, len(seen))
	for d := range seen {
		out = append(out, d)
	}
	return out
}

// npmPackageRe: a package's own package.json, not one of its folders'
var npmPackageRe = regexp.MustCompile(`(^|/)node_modules/(@[^/]+/)?[^/@.][^/]*/package\.json$`)

// distInfo reads "Django-5.0.1.dist-info", what pip leaves next to each package.
func distInfo(dir string) (name, version string, ok bool) {
	s, ok := strings.CutSuffix(dir, ".dist-info")
	if !ok {
		return "", "", false
	}
	name, version, ok = strings.Cut(s, "-")
	return strings.ToLower(strings.ReplaceAll(name, "_", "-")), version, ok
}

func goDeps(path string, add func(eco, name, version string)) {
	f := openRegular(path)
	if f == nil {
		return
	}
	defer f.Close()
	bi, err := buildinfo.Read(f)
	if err != nil {
		return
	}
	goVersion, _, _ := strings.Cut(bi.GoVersion, " ") // "go1.26.0 X:experiment"
	add("Go", "stdlib", strings.TrimPrefix(goVersion, "go"))
	for _, m := range bi.Deps {
		if m.Replace != nil {
			m = m.Replace
		}
		add("Go", m.Path, strings.TrimPrefix(m.Version, "v"))
	}
}

// openRegular never follows a link in the last component nor waits on a pipe.
func openRegular(path string) *os.File {
	f, err := os.OpenFile(path, os.O_RDONLY|noFollow, 0) //nolint:gosec // see AppDeps
	if err != nil {
		return nil
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil
	}
	return f
}

func readFile(path string, limit int64) []byte {
	f := openRegular(path)
	if f == nil {
		return nil
	}
	defer f.Close()
	data, _ := io.ReadAll(io.LimitReader(f, limit)) // a cut file doesn't parse
	return data
}
