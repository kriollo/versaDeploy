package provision

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/user/versaDeploy/internal/config"
)

func TestSizeServer(t *testing.T) {
	for _, c := range []struct {
		cpus, mem                                               int
		fpm, opcache, shared, work, innodb, conns, cache, dflyN int
	}{
		{1, 1024, 5, 128, 153, 4, 307, 100, 64, 1},
		{2, 4096, 8, 128, 614, 10, 1228, 100, 245, 1},
		{4, 8192, 16, 256, 1228, 20, 2457, 100, 491, 1},
		{16, 65536, 64, 512, 9830, 40, 19660, 400, 1024, 4},
	} {
		s := SizeServer(c.cpus, c.mem)
		got := []int{s.FPMChildren, s.OPcacheMB, s.DB.SharedBuffersMB, s.DB.WorkMemMB, s.DB.InnoDBMB, s.DB.MaxConnections, s.CacheMB, s.CacheThreads}
		want := []int{c.fpm, c.opcache, c.shared, c.work, c.innodb, c.conns, c.cache, c.dflyN}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("%d vCPU %d MB: got %v, want %v", c.cpus, c.mem, got, want)
				break
			}
		}
		// PHP + InnoDB + cache + OPcache leave RAM for the OS and the app's services
		if used := s.FPMChildren*PHPWorkerMB + s.DB.InnoDBMB + s.CacheMB + s.OPcacheMB; used > c.mem*90/100 {
			t.Errorf("%d MB server: %d MB promised", c.mem, used)
		}
	}
	if SizeServer(0, 0).FPMChildren < 5 {
		t.Error("unknown hardware must still get sane sizes")
	}
}

// Projects on the same server split the RAM for PHP; the database serves them all.
func TestTuningSplitsAmongProjects(t *testing.T) {
	r := ParseReport("site=default|_|/var/www/html\nsite=shop|shop.cl|/var/www/shop/current/app\nsite=blog.conf|blog.cl|/srv/blog\n")
	if n := r.ProjectCount("shop", "/var/www/shop"); n != 2 {
		t.Errorf("projects = %d, want 2", n)
	}
	if n := r.ProjectCount("new", "/var/www/new"); n != 3 {
		t.Errorf("a new project must count itself: %d, want 3", n)
	}
	one := ComputeTuning(config.TuningConfig{Profile: "event"}, 8, 4096, 1)
	four := ComputeTuning(config.TuningConfig{Profile: "event"}, 8, 4096, 4)
	if four.FPMChildren >= one.FPMChildren || four.SharedBuffersMB != one.SharedBuffersMB {
		t.Errorf("4 projects: %d workers (alone %d), shared_buffers %d (alone %d)", four.FPMChildren, one.FPMChildren, four.SharedBuffersMB, one.SharedBuffersMB)
	}
	// PHP-FPM refuses to start with more spare workers than children
	single := config.TuningConfig{Profile: "auto"}
	single.PHP.MaxThreads = 1
	if got := ComputeTuning(single, 2, 4096, 1); got.FPMMaxSpare > got.FPMChildren {
		t.Errorf("max_threads 1: %d spare workers of %d", got.FPMMaxSpare, got.FPMChildren)
	}
	byHand := ComputeTuning(config.TuningConfig{Profile: "event", Share: "100%"}, 8, 4096, 4)
	if byHand.FPMChildren != one.FPMChildren {
		t.Errorf("an explicit share must win: %d", byHand.FPMChildren)
	}
}

// size_fpm_pool against both distros' stock pools.
func TestSizeFPMPool(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("server-side script (GNU sed)")
	}
	common, _ := assets.ReadFile("scripts/common.sh")
	s := string(common)
	fn := s[strings.Index(s, "size_fpm_pool() {"):]
	fn = fn[:strings.Index(fn, "\n}\n")+3]
	for name, stock := range map[string]string{
		"debian": "[www]\npm = dynamic\npm.max_children = 5\npm.start_servers = 2\npm.min_spare_servers = 1\npm.max_spare_servers = 3\n;pm.max_requests = 500\n",
		"rhel":   "[www]\npm = dynamic\npm.max_children = 50\npm.start_servers = 5\npm.min_spare_servers = 5\npm.max_spare_servers = 35\n;pm.max_requests = 500\n",
	} {
		f := filepath.Join(t.TempDir(), "www.conf")
		os.WriteFile(f, []byte(stock), 0o600)
		cmd := exec.Command("bash", "-c", "ok() { :; }\nSIZE_FPM_CHILDREN=8 SIZE_FPM_START=2 SIZE_FPM_MIN=2 SIZE_FPM_MAX=4\n"+fn+"size_fpm_pool "+f)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", name, err, out)
		}
		got, _ := os.ReadFile(f)
		want := "[www]\npm = dynamic\npm.max_children = 8\npm.start_servers = 2\npm.min_spare_servers = 2\npm.max_spare_servers = 4\npm.max_requests = 1000\n"
		if string(got) != want {
			t.Errorf("%s:\n%s", name, got)
		}
	}
}

func TestVhostsServeIPv6AndAuthorization(t *testing.T) {
	v := testVars()
	for _, ssl := range []bool{false, true} {
		out, _ := RenderVhost(v, ssl)
		if strings.Count(out, "listen [::]:") != strings.Count(out, "listen 80;")+strings.Count(out, "listen 443 ssl;") {
			t.Errorf("ssl=%v: every listen needs its IPv6 one", ssl)
		}
	}
	v.WebServer = "apache"
	if out, _ := RenderVhost(v, false); !strings.Contains(out, "CGIPassAuth On") {
		t.Error("Apache drops the Authorization header before PHP")
	}
}
