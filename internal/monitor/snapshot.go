// Package monitor inspects a server: `versa doctor` runs it over SSH, and the optional
// monitor (provision.monitor / provision.alerts) runs it on the server itself.
package monitor

import (
	_ "embed"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	versassh "github.com/user/versaDeploy/internal/ssh"
)

//go:embed probe.sh
var probeScript string

// Project is an app on the server whose release, history and backups are checked.
type Project struct {
	Name       string `json:"name"`
	RemotePath string `json:"remote_path"`
}

// ProbeScript is the shell script that reads the server's state. The full one also reads
// what changes slowly: packages, certificates, databases, SSH.
func ProbeScript(full bool, projects []Project) string {
	mode := "fast"
	if full {
		mode = "full"
	}
	var list []string
	for _, p := range projects {
		if !strings.ContainsAny(p.Name+p.RemotePath, "|\n") {
			list = append(list, p.Name+"|"+p.RemotePath)
		}
	}
	return "mode=" + mode + "; projects=" + versassh.ShellQuote(strings.Join(list, "\n")) + "\n" + probeScript
}

// Snapshot is the state of a server at one moment.
type Snapshot struct {
	Time   time.Time `json:"time"`
	Host   string    `json:"host"`
	CPUs   int       `json:"cpus"`
	Load   []float64 `json:"load"` // 1, 5 and 15 minutes
	Uptime int64     `json:"uptime_s"`
	Mem    Mem       `json:"mem"`
	Disks  []Disk    `json:"disks"`
	Units  []Unit    `json:"units"`
	Failed []string  `json:"failed"` // failed systemd units
	Top    []Proc    `json:"top"`
	Apps   []App     `json:"apps"`

	cpuBusy, cpuTotal uint64
	rx, tx            uint64

	Slow
}

// Slow is the part of a Snapshot only the full probe reads.
type Slow struct {
	OSID        string    `json:"os_id"`
	OSVersion   string    `json:"os_version"`
	OSName      string    `json:"os_name"`
	Kernel      string    `json:"kernel"`
	Container   bool      `json:"container"`
	Packages    []Package `json:"-"`
	Upgrades    []Upgrade `json:"upgrades"`
	AptIndex    int64     `json:"-"` // unix time of the last apt-get update
	Reboot      bool      `json:"reboot"`
	AutoUpdates bool      `json:"auto_updates"`
	Certs       []Cert    `json:"certs"`
	SSHPassword bool      `json:"ssh_password"`
	SSHKnown    bool      `json:"-"`
	Listen      []Port    `json:"listen"`
	Firewall    string    `json:"firewall"`
	Jails       []Jail    `json:"jails"`
	SSHFailed   int       `json:"ssh_failed"` // failed logins in 24 h
	OOM         int       `json:"oom"`        // processes killed for lack of memory in 24 h
	FPMChildren int       `json:"fpm_children"`
	DBs         []DB      `json:"dbs"`
	Redis       *Redis    `json:"redis,omitempty"`
	Runtimes    []Runtime `json:"runtimes"`
	Root        bool      `json:"-"` // the probe could read what only root sees
}

type (
	Mem struct {
		TotalMB     int `json:"total_mb"`
		AvailableMB int `json:"available_mb"`
		SwapMB      int `json:"swap_mb"`
		SwapFreeMB  int `json:"swap_free_mb"`
		exact       bool
	}
	Disk struct {
		Mount  string `json:"mount"`
		Device string `json:"-"`
		SizeMB int    `json:"size_mb"`
		FreeMB int    `json:"free_mb"`
		Used   int    `json:"used"`   // %
		Inodes int    `json:"inodes"` // %
	}
	Unit struct {
		Name     string `json:"name"`
		State    string `json:"state"`
		Enabled  bool   `json:"enabled"`
		Restarts int    `json:"restarts"`
		MemMB    int    `json:"mem_mb"`
	}
	Proc struct {
		MemMB int     `json:"mem_mb"`
		CPU   float64 `json:"cpu"`
		User  string  `json:"user"`
		Name  string  `json:"name"`
	}
	App struct {
		Project
		Release      string    `json:"release"`
		DeployStatus string    `json:"deploy_status"`
		DeployTime   time.Time `json:"deploy_time"`
		DeployBy     string    `json:"deploy_by"`
		Commit       string    `json:"commit"`
		HasBackup    bool      `json:"has_backup"` // the daily timer is installed
		BackupResult string    `json:"backup_result"`
		BackupTime   time.Time `json:"backup_time"`
		BackupBytes  int64     `json:"backup_bytes"`
	}
	Package struct{ Name, Version, Source, SourceVersion string }
	Upgrade struct {
		Pkg      string `json:"pkg"`
		Version  string `json:"version"` // the advisory on dnf servers
		Security bool   `json:"security"`
	}
	Cert struct {
		Name    string    `json:"name"`
		Expires time.Time `json:"expires"`
	}
	Port struct {
		Addr    string `json:"addr"`
		Port    int    `json:"port"`
		Process string `json:"process"`
		Public  bool   `json:"public"`
	}
	Jail struct {
		Name   string `json:"name"`
		Banned int    `json:"banned"`
		Total  int    `json:"total"`
	}
	DB struct {
		Engine         string   `json:"engine"` // postgres | mysql
		Version        string   `json:"version"`
		BufferMB       int      `json:"buffer_mb"` // shared_buffers | innodb_buffer_pool_size
		MaxConnections int      `json:"max_connections"`
		Connections    int      `json:"connections"`
		Databases      []DBSize `json:"databases"`
	}
	DBSize struct {
		Name  string `json:"name"`
		Bytes int64  `json:"bytes"`
	}
	Redis struct {
		Version string `json:"version"`
		UsedMB  int    `json:"used_mb"`
		MaxMB   int    `json:"max_mb"`
		Clients int    `json:"clients"`
		Evicted int64  `json:"evicted"`
		Hits    int64  `json:"hits"`
		Misses  int64  `json:"misses"`
	}
	Runtime struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
)

func atoi(s string) int     { n, _ := strconv.Atoi(strings.TrimSpace(s)); return n }
func atoi64(s string) int64 { n, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64); return n }
func atou(s string) uint64  { n, _ := strconv.ParseUint(strings.TrimSpace(s), 10, 64); return n }
func atof(s string) float64 { n, _ := strconv.ParseFloat(strings.TrimSpace(s), 64); return n }

// Parse reads the probe's output. The server controls this text: control characters are
// dropped, and what doesn't parse is left empty.
func Parse(out string, now time.Time) *Snapshot {
	s := &Snapshot{Time: now}
	section := ""
	unit := map[string]string{}
	var db *DB
	addUnit := func() {
		if unit["Id"] != "" {
			mem := atou(unit["MemoryCurrent"])
			if mem > 1<<50 { // "not set" is the largest number
				mem = 0
			}
			s.Units = append(s.Units, Unit{Name: strings.TrimSuffix(unit["Id"], ".service"), State: unit["ActiveState"],
				Enabled: strings.HasPrefix(unit["UnitFileState"], "enabled"), Restarts: atoi(unit["NRestarts"]), MemMB: int(mem >> 20)}) //nolint:gosec // below 1<<50
		}
		unit = map[string]string{}
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.Map(func(r rune) rune {
			if r < 0x20 && r != '\t' || r >= 0x7f && r < 0xa0 {
				return -1
			}
			return r
		}, line)
		if name, ok := strings.CutPrefix(line, "@"); ok {
			if section == "units" {
				addUnit()
			}
			section = name
			switch name {
			case "postgres":
				s.DBs = append(s.DBs, DB{Engine: "postgres"})
			case "mysql":
				s.DBs = append(s.DBs, DB{Engine: "mysql"})
			}
			if len(s.DBs) > 0 {
				db = &s.DBs[len(s.DBs)-1]
			}
			continue
		}
		if line == "" {
			if section == "units" {
				addUnit()
			}
			continue
		}
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		switch section {
		case "host":
			s.Host = line
		case "load":
			for _, x := range f[:min(3, len(f))] {
				s.Load = append(s.Load, atof(x))
			}
		case "cpus":
			s.CPUs = atoi(line)
		case "stat":
			for i, x := range f[1:] {
				if i > 7 { // guest time is already in user
					break
				}
				n := atou(x)
				s.cpuTotal += n
				if i != 3 && i != 4 { // idle, iowait
					s.cpuBusy += n
				}
			}
		case "uptime":
			s.Uptime = int64(atof(f[0]))
		case "mem":
			s.parseMem(f)
		case "net":
			// containers' interfaces repeat the traffic of the physical one
			if len(f) > 9 && !slices.ContainsFunc([]string{"lo", "docker", "veth", "br-", "virbr", "tun", "wg"}, func(p string) bool { return strings.HasPrefix(f[0], p) }) {
				s.rx += atou(f[1])
				s.tx += atou(f[9])
			}
		case "df":
			s.parseDisk(f)
		case "inodes":
			if len(f) >= 6 {
				for i := range s.Disks {
					if s.Disks[i].Mount == strings.Join(f[5:], " ") {
						s.Disks[i].Inodes = atoi(strings.TrimSuffix(f[4], "%"))
					}
				}
			}
		case "top":
			if len(f) >= 4 {
				s.Top = append(s.Top, Proc{MemMB: atoi(f[0]) / 1024, CPU: atof(f[1]), User: f[2], Name: strings.Join(f[3:], " ")})
			}
		case "failed":
			s.Failed = append(s.Failed, line)
		case "units":
			unit[k] = v
		case "projects":
			s.parseApp(k, v)
		default:
			s.parseSlow(section, line, f, db)
		}
	}
	if section == "units" {
		addUnit()
	}
	return s
}

func (s *Snapshot) parseMem(f []string) {
	if len(f) < 2 {
		return
	}
	mb := atoi(f[1]) / 1024
	switch f[0] {
	case "MemTotal:":
		s.Mem.TotalMB = mb
	case "MemAvailable:":
		s.Mem.AvailableMB = mb
		s.Mem.exact = true
	case "MemFree:", "Buffers:", "Cached:":
		// kernels before 3.14 have no MemAvailable (it comes right after MemFree)
		if !s.Mem.exact {
			s.Mem.AvailableMB += mb
		}
	case "SwapTotal:":
		s.Mem.SwapMB = mb
	case "SwapFree:":
		s.Mem.SwapFreeMB = mb
	}
}

func (s *Snapshot) parseDisk(f []string) {
	if len(f) < 6 {
		return
	}
	mount := strings.Join(f[5:], " ")
	real := strings.HasPrefix(f[0], "/dev/") && !strings.HasPrefix(f[0], "/dev/loop")
	if !real && mount != "/" {
		return
	}
	if slices.ContainsFunc(s.Disks, func(d Disk) bool { return d.Device == f[0] }) {
		return // the same filesystem mounted twice (btrfs, bind mounts)
	}
	s.Disks = append(s.Disks, Disk{Mount: mount, Device: f[0], SizeMB: atoi(f[1]) / 1024, FreeMB: atoi(f[3]) / 1024, Used: atoi(strings.TrimSuffix(f[4], "%"))})
}

func (s *Snapshot) parseApp(k, v string) {
	if k == "project" {
		name, dir, _ := strings.Cut(v, "|")
		s.Apps = append(s.Apps, App{Project: Project{name, dir}})
		return
	}
	if len(s.Apps) == 0 {
		return
	}
	a := &s.Apps[len(s.Apps)-1]
	switch k {
	case "release":
		a.Release = v
	case "deploy":
		// only these fields: the file belongs to the deploy user
		var h struct {
			Started time.Time `json:"started"`
			Status  string    `json:"status"`
			Commit  string    `json:"commit"`
			By      string    `json:"by"`
		}
		if json.Unmarshal([]byte(v), &h) == nil {
			a.DeployStatus, a.DeployTime, a.DeployBy, a.Commit = h.Status, h.Started, h.By, h.Commit
		}
	case "backup_unit":
		a.HasBackup, a.BackupResult = true, v
	case "backup":
		if p := strings.Split(v, "|"); len(p) == 3 {
			a.BackupTime, a.BackupBytes = time.Unix(atoi64(p[1]), 0), atoi64(p[2])
		}
	}
}

func (s *Snapshot) parseSlow(section, line string, f []string, db *DB) {
	k, v, _ := strings.Cut(line, "=")
	switch section {
	case "os":
		v = strings.Trim(v, `"'`)
		switch k {
		case "ID":
			s.OSID = v
		case "VERSION_ID":
			s.OSVersion = v
		case "PRETTY_NAME":
			s.OSName = v
		}
	case "kernel":
		if s.Kernel == "" {
			s.Kernel = line
		}
	case "virt":
		s.Container = line != "none"
	case "packages":
		if p := strings.Split(line, "\t"); len(p) == 4 {
			s.Packages = append(s.Packages, Package{p[0], p[1], p[2], p[3]})
		}
	case "upgrades":
		if len(f) == 3 {
			s.Upgrades = append(s.Upgrades, Upgrade{Pkg: f[0], Version: f[2], Security: strings.Contains(f[1], "security")})
		}
	case "apt_age":
		s.AptIndex = atoi64(line)
	case "reboot":
		s.Reboot = true
	case "auto_updates":
		s.AutoUpdates = line == "yes"
	case "certs":
		name, exp, _ := strings.Cut(line, "|")
		if t, err := time.Parse("Jan _2 15:04:05 2006 MST", exp); err == nil {
			s.Certs = append(s.Certs, Cert{name, t})
		}
	case "sshd":
		s.Root, s.SSHKnown = true, true
		s.SSHPassword = s.SSHPassword || line == "passwordauthentication yes"
	case "listen":
		i := strings.LastIndex(f[0], ":")
		if i < 0 {
			return
		}
		addr := strings.Trim(f[0][:i], "[]")
		if j := strings.Index(addr, "%"); j >= 0 { // 127.0.0.53%lo
			addr = addr[:j]
		}
		p := Port{Addr: addr, Port: atoi(f[0][i+1:]), Public: !strings.HasPrefix(addr, "127.") && addr != "::1" && !strings.HasPrefix(addr, "::ffff:127.")}
		if len(f) > 1 {
			if q := strings.Split(f[1], `"`); len(q) > 1 {
				p.Process = q[1]
			} else if _, name, ok := strings.Cut(f[1], "/"); ok {
				p.Process = name
			}
		}
		if !slices.ContainsFunc(s.Listen, func(o Port) bool { return o.Port == p.Port && o.Public == p.Public }) {
			s.Listen = append(s.Listen, p)
		}
	case "firewall":
		s.Firewall = line
	case "fail2ban":
		if len(f) == 3 {
			s.Jails = append(s.Jails, Jail{f[0], atoi(f[1]), atoi(f[2])})
		}
	case "ssh_failed":
		s.SSHFailed = atoi(line)
	case "oom":
		s.OOM = atoi(line)
	case "fpm":
		if len(f) == 2 {
			s.FPMChildren += atoi(f[1])
		}
	case "postgres", "mysql":
		p := strings.Split(line, "|")
		if db == nil || len(p) < 2 {
			return
		}
		switch p[0] {
		case "version":
			db.Version = p[1]
		case "shared_mb", "innodb_mb":
			db.BufferMB = atoi(p[1])
		case "max_connections":
			db.MaxConnections = atoi(p[1])
		case "connections":
			db.Connections = atoi(p[1])
		case "db":
			if len(p) == 3 {
				db.Databases = append(db.Databases, DBSize{p[1], atoi64(p[2])})
			}
		}
	case "redis":
		if s.Redis == nil {
			s.Redis = &Redis{}
		}
		name, val, _ := strings.Cut(line, ":")
		switch name {
		case "redis_version":
			s.Redis.Version = val
		case "used_memory":
			s.Redis.UsedMB = int(atoi64(val) >> 20)
		case "maxmemory":
			s.Redis.MaxMB = int(atoi64(val) >> 20)
		case "connected_clients":
			s.Redis.Clients = atoi(val)
		case "evicted_keys":
			s.Redis.Evicted = atoi64(val)
		case "keyspace_hits":
			s.Redis.Hits = atoi64(val)
		case "keyspace_misses":
			s.Redis.Misses = atoi64(val)
		}
	case "runtimes":
		if len(f) == 2 {
			s.Runtimes = append(s.Runtimes, Runtime{f[0], f[1]})
		}
	}
}
