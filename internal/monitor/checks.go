package monitor

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/user/versaDeploy/internal/provision"
)

// Levels of a Finding, worst first. Critical ones are sent as alerts.
const (
	Critical = "critical"
	Warning  = "warning"
	Info     = "info"
)

// Finding is one thing to fix on a server.
type Finding struct {
	ID     string `json:"id"` // stable while the problem lasts: alerts are sent once
	Level  string `json:"level"`
	Title  string `json:"title"`
	Fix    string `json:"fix"`
	Steady bool   `json:"-"` // alert only when it lasts: a deploy restarts services
}

// end of security support by the project itself: month's last day unless published.
// ponytail: a table to extend with every release of versa; unknown versions say nothing
var endOfLife = map[string]string{
	"php 7.4": "2022-11-28", "php 8.0": "2023-11-26", "php 8.1": "2025-12-31", "php 8.2": "2026-12-31",
	"php 8.3": "2027-12-31", "php 8.4": "2028-12-31", "php 8.5": "2029-12-31",
	"node 16": "2023-09-11", "node 18": "2025-04-30", "node 20": "2026-04-30", "node 22": "2027-04-30", "node 24": "2028-04-30",
	"postgres 12": "2024-11-21", "postgres 13": "2025-11-13", "postgres 14": "2026-11-12", "postgres 15": "2027-11-11",
	"postgres 16": "2028-11-09", "postgres 17": "2029-11-08", "postgres 18": "2030-11-14",
	"ubuntu 18.04": "2023-05-31", "ubuntu 20.04": "2025-05-31", "ubuntu 22.04": "2027-04-30", "ubuntu 24.04": "2029-04-30",
	"debian 10": "2024-06-30", "debian 11": "2026-08-31", "debian 12": "2028-06-30", "debian 13": "2030-06-30",
	"rocky 8": "2029-05-31", "rocky 9": "2032-05-31", "almalinux 8": "2029-05-31", "almalinux 9": "2032-05-31",
	"centos 7": "2024-06-30", "centos 8": "2021-12-31",
}

func eol(name, version string) (key string, end time.Time, ok bool) {
	parts := strings.Split(version, ".")
	for _, n := range []int{2, 1} {
		if len(parts) >= n {
			key = name + " " + strings.Join(parts[:n], ".")
			if d, found := endOfLife[key]; found {
				end, _ = time.Parse(time.DateOnly, d)
				return key, end, true
			}
		}
	}
	return "", time.Time{}, false
}

// Services that must stay reachable only from the server itself.
var privatePorts = map[int]string{5432: "PostgreSQL", 3306: "MySQL/MariaDB", 6379: "Redis", 11211: "Memcached", 27017: "MongoDB", 9200: "Elasticsearch"}

// Check returns what needs attention, worst first, in lang (en | es).
func Check(s *Snapshot, lang string) []Finding {
	var out []Finding
	t := func(en, es string, args ...any) string {
		if lang == "es" {
			en = es
		}
		if len(args) == 0 {
			return en
		}
		return fmt.Sprintf(en, args...)
	}
	add := func(id, level, title, fix string) {
		out = append(out, Finding{ID: id, Level: level, Title: title, Fix: fix})
	}
	steady := func(id, level, title, fix string) {
		out = append(out, Finding{ID: id, Level: level, Title: title, Fix: fix, Steady: true})
	}
	now := s.Time

	// memory, disk and load
	for _, d := range s.Disks {
		fix := t("Delete old logs, dumps or releases (releases_to_keep), or enlarge the disk", "Borra registros, respaldos o versiones antiguas (releases_to_keep), o agranda el disco")
		switch {
		case d.Used >= 90:
			add("disk:"+d.Mount, Critical, t("Disk %s is %d%% full (%d MB free)", "El disco %s está al %d%% (quedan %d MB)", d.Mount, d.Used, d.FreeMB), fix)
		case d.Used >= 80:
			add("disk-warn:"+d.Mount, Warning, t("Disk %s is %d%% full (%d MB free)", "El disco %s está al %d%% (quedan %d MB)", d.Mount, d.Used, d.FreeMB), fix)
		}
		if d.Inodes >= 90 {
			add("inodes:"+d.Mount, Critical, t("Disk %s has used %d%% of its files (inodes)", "El disco %s usó el %d%% de sus archivos posibles (inodos)", d.Mount, d.Inodes), t("Look for folders with many small files: sessions, cache, mail", "Busca carpetas con muchos archivos pequeños: sesiones, caché, correo"))
		}
	}
	if m := s.Mem; m.TotalMB > 0 {
		noSwap := t("Add provision.swap: auto to deploy.yml and run versa provision", "Agrega provision.swap: auto en deploy.yml y ejecuta versa provision")
		if free := m.AvailableMB * 100 / m.TotalMB; free < 5 {
			steady("memory", Critical, t("Only %d MB of RAM left of %d", "Quedan solo %d MB de RAM de %d", m.AvailableMB, m.TotalMB), t("See the processes that use the most; run versa tune to fit the services to this server", "Mira qué procesos usan más; ejecuta versa tune para ajustar los servicios a este servidor"))
		} else if free < 10 {
			add("memory-warn", Warning, t("Little RAM left: %d MB of %d", "Queda poca RAM: %d MB de %d", m.AvailableMB, m.TotalMB), t("Run versa tune, or add RAM", "Ejecuta versa tune o agrega RAM"))
		}
		if m.SwapMB == 0 && m.TotalMB < 8000 && !s.Container {
			add("no-swap", Warning, t("No swap: a memory peak kills a process (often the database)", "Sin swap: si la memoria se agota, el sistema mata un proceso (a menudo la base de datos)"), noSwap)
		} else if m.SwapMB > 0 && m.SwapFreeMB*100/m.SwapMB < 20 {
			add("swap", Warning, t("Swap is almost full (%d MB free of %d)", "La swap está casi llena (quedan %d MB de %d)", m.SwapFreeMB, m.SwapMB), t("The server needs more RAM or fewer processes: versa tune", "El servidor necesita más RAM o menos procesos: versa tune"))
		}
	}
	if s.OOM > 0 {
		add("oom", Critical, t("The system killed %d process(es) for lack of memory in the last 24 hours", "El sistema mató %d proceso(s) por falta de memoria en las últimas 24 horas", s.OOM), t("Run versa tune; add swap (provision.swap: auto) or RAM", "Ejecuta versa tune; agrega swap (provision.swap: auto) o RAM"))
	}
	if len(s.Load) == 3 && s.CPUs > 0 && s.Load[2] > float64(2*s.CPUs) {
		steady("load", Critical, t("Overloaded for 15 minutes: load %.1f with %d CPU(s)", "Sobrecargado desde hace 15 minutos: carga %.1f con %d CPU", s.Load[2], s.CPUs), t("See the processes that use the most CPU", "Mira qué procesos usan más CPU"))
	}

	// services
	watched := map[string]bool{}
	for _, u := range s.Units {
		watched[u.Name] = true
		failed := slices.Contains(s.Failed, u.Name+".service")
		if failed || u.Enabled && u.State != "active" && u.State != "activating" && u.State != "reloading" {
			steady("unit:"+u.Name, Critical, t("Service %s is down", "El servicio %s está caído", u.Name), "journalctl -u "+u.Name+" -n 50")
		} else if u.Restarts >= 10 {
			add("restarts:"+u.Name, Warning, t("Service %s has restarted %d times by itself", "El servicio %s se reinició solo %d veces", u.Name, u.Restarts), "journalctl -u "+u.Name+" -n 100")
		}
	}
	for _, f := range s.Failed {
		name := strings.TrimSuffix(f, ".service")
		if !watched[name] && !strings.HasPrefix(name, "versa-backup-") {
			add("failed:"+name, Warning, t("%s failed", "%s falló", f), "journalctl -u "+f+" -n 50")
		}
	}

	// the apps: backups and last deploy
	anyBackup := false
	for _, a := range s.Apps {
		if a.DeployStatus == "failure" {
			add("deploy:"+a.Name, Warning, t("%s: the last deploy failed", "%s: el último deploy falló", a.Name), "versa history <env>")
		}
		if !a.HasBackup {
			continue
		}
		anyBackup = true
		logs := "journalctl -u versa-backup-" + a.Name + ".service -n 30"
		switch {
		case a.BackupResult != "" && a.BackupResult != "success":
			add("backup:"+a.Name, Critical, t("%s: the last database backup failed", "%s: el último respaldo de la base falló", a.Name), logs)
		case a.BackupTime.IsZero():
			add("backup:"+a.Name, Critical, t("%s: there is no database backup yet", "%s: todavía no hay ningún respaldo de la base", a.Name), logs)
		case now.Sub(a.BackupTime) > 36*time.Hour:
			add("backup:"+a.Name, Critical, t("%s: the last database backup is %d hours old", "%s: el último respaldo de la base tiene %d horas", a.Name, int(now.Sub(a.BackupTime).Hours())), logs)
		}
	}
	hasData := slices.ContainsFunc(s.DBs, func(d DB) bool { return len(d.Databases) > 0 })
	if hasData && !anyBackup && len(s.Apps) > 0 {
		add("no-backup", Warning, t("The databases have no daily backup", "Las bases de datos no tienen respaldo diario"), t("Add provision.backup: true and run versa provision", "Agrega provision.backup: true y ejecuta versa provision"))
	}

	for _, c := range s.Certs {
		days := int(c.Expires.Sub(now).Hours() / 24)
		fix := t("certbot renew; check that the domain points to this server and port 80 is open", "certbot renew; revisa que el dominio apunte a este servidor y el puerto 80 esté abierto")
		switch {
		case now.After(c.Expires):
			add("cert:"+c.Name, Critical, t("The certificate of %s has expired", "El certificado de %s venció", c.Name), fix)
		case days < 10:
			add("cert:"+c.Name, Critical, t("The certificate of %s expires in %d days", "El certificado de %s vence en %d días", c.Name, days), fix)
		case days < 25: // certbot renews 30 days before
			add("cert-warn:"+c.Name, Warning, t("The certificate of %s wasn't renewed: %d days left", "El certificado de %s no se renovó: quedan %d días", c.Name, days), fix)
		}
	}
	out = append(out, checkSecurity(s, t)...)
	out = append(out, checkSizes(s, t)...)
	return sortFindings(out)
}

type translate func(en, es string, args ...any) string

func checkSecurity(s *Snapshot, t translate) []Finding {
	var out []Finding
	add := func(id, level, title, fix string) {
		out = append(out, Finding{ID: id, Level: level, Title: title, Fix: fix})
	}
	if n := s.SecurityUpgrades(); n > 0 {
		add("upgrades", Warning, t("%d security update(s) pending", "%d actualización(es) de seguridad pendientes", n), t("Services view → S, or provision.auto_updates: true to install them every day", "Vista Services → S, o provision.auto_updates: true para instalarlas cada día"))
	}
	if s.OSID != "" && !s.AutoUpdates {
		add("auto-updates", Warning, t("Security updates aren't installed automatically", "Las actualizaciones de seguridad no se instalan solas"), t("Add provision.auto_updates: true and run versa provision", "Agrega provision.auto_updates: true y ejecuta versa provision"))
	}
	if s.Reboot {
		add("reboot", Warning, t("A reboot is needed to finish an update (kernel or system library)", "Falta reiniciar el servidor para terminar una actualización (kernel o biblioteca del sistema)"), t("Reboot at a quiet hour", "Reinicia en un horario de poco uso"))
	}
	if s.SSHPassword {
		add("ssh-password", Warning, t("SSH accepts passwords", "SSH acepta contraseñas"), t("Add provision.ssh_hardening: true (check first that everyone has a key)", "Agrega provision.ssh_hardening: true (antes, revisa que todos tengan su llave)"))
	}
	if s.Root && s.Firewall == "" && !s.Container {
		add("firewall", Warning, t("No firewall on the server", "El servidor no tiene firewall"), t("Add provision.ufw: true (Debian/Ubuntu), or use the provider's", "Agrega provision.ufw: true (Debian/Ubuntu) o usa el del proveedor"))
	}
	for _, p := range s.Listen {
		name := privatePorts[p.Port]
		// Docker publishes ports ahead of ufw's rules
		if name == "" || !p.Public || s.Firewall != "" && p.Process != "docker-proxy" {
			continue
		}
		add(fmt.Sprintf("port:%d", p.Port), Critical, t("%s accepts connections from the internet (port %d)", "%s acepta conexiones desde internet (puerto %d)", name, p.Port), t("Bind it to 127.0.0.1 or close the port in the firewall", "Hazlo escuchar en 127.0.0.1 o cierra el puerto en el firewall"))
	}
	type product struct{ name, version, label string }
	check := []product{{s.OSID, s.OSVersion, s.OSName}}
	for _, r := range s.Runtimes {
		check = append(check, product{r.Name, r.Version, cmp.Or(map[string]string{"php": "PHP", "node": "Node.js"}[r.Name], r.Name) + " " + r.Version})
	}
	for _, d := range s.DBs {
		if d.Engine == "postgres" {
			check = append(check, product{"postgres", d.Version, "PostgreSQL " + d.Version})
		}
	}
	seen := map[string]bool{}
	for _, p := range check {
		key, end, ok := eol(p.name, p.version)
		if !ok || seen[key] {
			continue
		}
		seen[key] = true
		if s.Time.After(end) {
			add("eol:"+key, Warning, t("%s stopped getting security fixes from its authors on %s", "%s dejó de recibir arreglos de seguridad de sus autores el %s", p.label, end.Format(time.DateOnly)), t("Plan the move to a supported version", "Planifica el cambio a una versión con soporte"))
		} else if end.Sub(s.Time) < 90*24*time.Hour {
			add("eol:"+key, Info, t("%s stops getting security fixes on %s", "%s deja de recibir arreglos de seguridad el %s", p.label, end.Format(time.DateOnly)), t("Plan the move to a supported version", "Planifica el cambio a una versión con soporte"))
		}
	}
	return out
}

// checkSizes compares the services' settings with what versa would give this server.
func checkSizes(s *Snapshot, t translate) []Finding {
	var out []Finding
	add := func(id, level, title, fix string) {
		out = append(out, Finding{ID: id, Level: level, Title: title, Fix: fix})
	}
	if s.Mem.TotalMB == 0 || s.OSID == "" {
		return nil
	}
	want := provision.SizeServer(s.CPUs, s.Mem.TotalMB)
	tune := t("versa tune <env> shows the plan (tuning.server_wide: true for the database)", "versa tune <env> muestra el plan (tuning.server_wide: true para la base)")
	for _, d := range s.DBs {
		name, size, setting := "PostgreSQL", want.DB.SharedBuffersMB, "shared_buffers"
		if d.Engine == "mysql" {
			name, size, setting = "MySQL/MariaDB", want.DB.InnoDBMB, "innodb_buffer_pool_size"
		}
		if d.BufferMB > 0 && d.BufferMB < size/2 {
			add("size:"+d.Engine, Info, t("%s uses little memory for this server: %s is %d MB (%d MB fits)", "%s usa poca memoria para este servidor: %s es %d MB (caben %d MB)", name, setting, d.BufferMB, size), tune)
		}
		if d.BufferMB > s.Mem.TotalMB*3/4 {
			add("oversize:"+d.Engine, Warning, t("%s can take %d MB of the server's %d", "%s puede tomar %d MB de los %d del servidor", name, d.BufferMB, s.Mem.TotalMB), tune)
		}
		if d.MaxConnections > 0 && d.Connections*100/d.MaxConnections >= 80 {
			out = append(out, Finding{ID: "connections:" + d.Engine, Level: Critical, Steady: true, Title: t("%s is running out of connections: %d of %d", "A %s se le acaban las conexiones: %d de %d", name, d.Connections, d.MaxConnections), Fix: tune})
		}
	}
	if s.FPMChildren > 0 {
		if mb := s.FPMChildren * provision.PHPWorkerMB; mb > s.Mem.TotalMB {
			add("fpm-over", Warning, t("PHP-FPM can start %d workers: more RAM (about %d MB) than the server has", "PHP-FPM puede abrir %d procesos: más RAM (unos %d MB) que la del servidor", s.FPMChildren, mb), tune)
		} else if s.FPMChildren < want.FPMChildren/2 {
			add("fpm-under", Info, t("PHP-FPM only opens %d workers; this server fits %d", "PHP-FPM abre solo %d procesos; en este servidor caben %d", s.FPMChildren, want.FPMChildren), tune)
		}
	}
	if s.Redis != nil && s.Redis.Version != "" && s.Redis.MaxMB == 0 {
		add("redis-max", Warning, t("Redis has no memory limit (maxmemory)", "Redis no tiene límite de memoria (maxmemory)"), t("Set maxmemory in redis.conf, e.g. %dmb", "Pon maxmemory en redis.conf, por ejemplo %dmb", want.CacheMB))
	}
	return out
}

// SecurityUpgrades counts the packages with a pending security update.
func (s *Snapshot) SecurityUpgrades() int {
	pkgs := map[string]bool{}
	for _, u := range s.Upgrades {
		if u.Security {
			pkgs[u.Pkg] = true
		}
	}
	return len(pkgs)
}

func sortFindings(fs []Finding) []Finding {
	rank := map[string]int{Critical: 0, Warning: 1, Info: 2}
	slices.SortStableFunc(fs, func(a, b Finding) int { return cmp.Compare(rank[a.Level], rank[b.Level]) })
	return fs
}
