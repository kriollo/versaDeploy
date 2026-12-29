package provision

import (
	"regexp"
	"strconv"
)

// Sizes are the server-wide settings of the services a run installs. A service that was
// already on the server keeps its own config: only `versa tune` with server_wide touches it.
type Sizes struct {
	FPMChildren, FPMStart    int // PHP-FPM's default pool, shared by the untuned projects
	FPMMinSpare, FPMMaxSpare int
	OPcacheMB, InternedMB    int
	DB                       DBSizes
	CacheMB, CacheThreads    int // Redis; Dragonfly with at least 256 MB per thread
	ApacheWorkers            int
}

// DBSizes are the memory and connection settings of PostgreSQL or MariaDB.
type DBSizes struct {
	SharedBuffersMB, EffectiveCacheMB, MaintenanceMB, WorkMemMB int // PostgreSQL
	InnoDBMB, InnoDBLogMB                                       int // MariaDB
	MaxConnections                                              int
}

func clamp(lo, n, hi int) int { return max(lo, min(n, hi)) }

// SizeServer sizes a new server's services. Budget: 40% of the RAM for PHP workers, 15%
// for PostgreSQL's buffers or 30% for InnoDB, 6% for Redis; the rest is the page cache,
// the app's services and the OS.
func SizeServer(cpus, memMB int) Sizes {
	if cpus < 1 || memMB < 1 {
		cpus, memMB = 2, 2048 // unknown: a small VPS
	}
	s := Sizes{
		// 5 is the distro's default: never fewer, or a small VPS would lose capacity
		FPMChildren:   max(5, min(4*cpus, memMB*40/100/PHPWorkerMB)),
		OPcacheMB:     clamp(128, memMB/32, 512),
		DB:            sizeDB(cpus, memMB),
		CacheMB:       clamp(64, memMB*6/100, 1024),
		ApacheWorkers: clamp(150, 100*cpus, 800),
	}
	s.FPMStart, s.FPMMinSpare, s.FPMMaxSpare = fpmSpares(s.FPMChildren)
	s.InternedMB = clamp(16, s.OPcacheMB/8, 64)
	s.CacheThreads = clamp(1, s.CacheMB/256, cpus)
	return s
}

func fpmSpares(children int) (start, minSpare, maxSpare int) {
	return max(1, children/4), max(1, children/4), min(children, max(2, children/2))
}

func sizeDB(cpus, memMB int) DBSizes {
	d := DBSizes{
		SharedBuffersMB:  memMB * 15 / 100,
		EffectiveCacheMB: memMB / 2,
		MaintenanceMB:    min(1024, memMB*5/100),
		InnoDBMB:         memMB * 30 / 100,
		MaxConnections:   clamp(100, 25*cpus, 400),
	}
	// a query can use it several times: a quarter of the RAM over every connection
	d.WorkMemMB = clamp(4, memMB/4/d.MaxConnections, 64)
	d.InnoDBLogMB = clamp(96, d.InnoDBMB/4, 1024)
	return d
}

// SwapMB is the size of provision.swap: "auto" (2 to 4 GB, like the RAM) or a size
// such as 1G or 512M; 0 when it isn't valid.
func SwapMB(swap string, memMB int) int {
	if swap == "auto" {
		return clamp(2048, memMB, 4096)
	}
	m := swapRe.FindStringSubmatch(swap)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	if m[2] == "G" {
		n *= 1024
	}
	return n
}

var swapRe = regexp.MustCompile(`^([1-9]\d{0,4})([MG])$`)

// ProjectCount is how many projects share the server's RAM: its named vhosts, counting
// this project even before it has one.
func (r *Report) ProjectCount(project, remotePath string) int {
	n, own := 0, false
	seen := map[string]bool{}
	for _, s := range r.Sites {
		if s.Names == "" || s.Names == "_" || seen[s.File] {
			continue
		}
		seen[s.File] = true
		n++
		own = own || s.File == project || s.File == project+".conf" || remotePath != "" && underDir(s.Root, remotePath)
	}
	if !own {
		n++
	}
	return n
}
