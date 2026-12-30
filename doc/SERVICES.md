# 🧩 Services: server setup, updates and backups

The **Services** view of the TUI (`versa`, tab *Services*) turns versaDeploy into a small, agentless server panel: it detects what the server runs, installs the stack your app needs, applies updates, warns about security issues, shows logs and schedules database backups. Everything goes over SSH — nothing is installed permanently on the server besides the services you pick.

> [!NOTE]
> Detection works on any Linux server. **Installing and backups need Debian/Ubuntu (apt) or RHEL/Rocky/Alma 8+ (dnf)**; upgrades from the view (`U`/`S`/`Ctrl+R`) are apt only. On other systems the view is read-only. RHEL family specifics: [§5.1](#51-rhel-family-rockyalma).

---

## 1. Requirements

| What | Why |
| :--- | :-- |
| An environment in `deploy.yml` with `ssh` and `remote_path` | The view works on the active environment. |
| `provision.ssh` with a root (or passwordless-sudo) user | Installs and upgrades run as root. Detection uses the normal deploy connection. |
| The server in your `known_hosts` | versa refuses unknown host keys: `ssh-keyscan -p PORT HOST >> ~/.ssh/known_hosts`. |
| `<ssh.key_path>.pub` next to your private key | It becomes the deploy user's `authorized_keys` when versa creates that user. |

Minimal block:

```yaml
environments:
  production:
    ssh: { host: 203.0.113.10, user: deploy, key_path: ~/.ssh/id_ed25519 }
    remote_path: /var/www/myapp
    provision:
      ssh: { user: root }          # host, port and key are inherited from ssh
      domain: myapp.com
```

---

## 2. From a fresh server to the first deploy

1. Point the domain's DNS to the server and run `ssh-keyscan` (see above).
2. Run `versa` and open **Services** (← / → or click the tab). The deploy user doesn't exist yet: the view detects through the root connection and shows *"Deploy user … does not exist yet"*.
3. Check the preselected services (they come from your app's backend, see §4), adjust the **Parameters** and press **`I`** → **`Y`**. The log streams live.
4. Or press **`P`** (*prepare for deploy*) to create only the deploy user (with your public key), its sudoers rules and the project directory.
5. Press **`w`** to save the `provision:` block and **`a`** to add the suggested `services_reload` commands to `deploy.yml`. Commit `deploy.yml`.
6. Go to **Operations**, enable **Initial deploy** and press **`D`**.

Without the TUI (CI, scripts), `versa provision <env>` runs the same steps: the preselection, `--only <ids>`, `--prepare` (`P`) or `--reset-db-password` (`X`), with `--dry-run` to see them first. See the [CLI reference](CLI_REFERENCE.md#versa-provision).

---

## 3. Keys

| Key | Action |
| :-- | :----- |
| `↑` `↓` | Move between services and parameters |
| `Space` | Select / unselect a service (web server and database groups are exclusive) |
| `Enter` | On a service: select. On a parameter: edit it. On a version: next version |
| `e` | Type a parameter value (also for versions) |
| `I` | Install / configure the selection (confirmation first) |
| `P` | Prepare the server for deploy: deploy user + key, sudoers, directory |
| `U` | Upgrade the service under the cursor (only its packages) |
| `S` | Apply every pending **security** update |
| `Ctrl+R` | Refresh the package index (`apt-get update`) |
| `L` | Show the last log lines of the service under the cursor (journal + log files) |
| `B` | Run a database backup now |
| `X` | Reset the database user's password (explicit, see §6) |
| `w` | Save the parameters as `provision:` in `deploy.yml` (comments are kept) |
| `a` | Add the missing `services_reload` commands to `deploy.yml` |
| `F5` | Detect again |
| `Esc` | Close the log / cancel a confirmation |

---

## 4. What it detects

One SSH round-trip (POSIX shell, works on old servers too) reports:

- **Services** — state (`● active`, `● stopped`, `○ absent`) and version of nginx, Apache, PHP-FPM, FrankenPHP, PostgreSQL, MariaDB/MySQL, Redis, Dragonfly, Certbot, Python, Node.js, UFW, Fail2ban, the app's service (from `services`), the deploy user, its sudoers, the project directory and the backup timer.
- **Pending updates** per service (`↑ N update(s)`), in red when they are security updates.
- **Security banner** (also on the Dashboard): pending security updates, *reboot required*, unattended-upgrades off, package index older than 7 days.
- **Sites on this server** — every enabled vhost with its domains and document root. A vhost made by hand or by certbot under another name is matched to your app by its document root.
- **SSL** — the certificate your domain serves (checked from your machine), with its expiry date. Red under 14 days.
- **Backend of the app** — from `deploy.yml` builds, or from the repo files when there are none:

| Backend | Detected from | Preselected |
| :------ | :------------ | :---------- |
| PHP | `builds.php` / `composer.json` | PHP-FPM + web server with FastCGI |
| Python | `builds.python` / `pyproject.toml`, `requirements.txt`, `Pipfile` | Python + reverse proxy to `web_port` + a [`services`](DEPLOY.md#services-services) entry |
| Go | `builds.go` / `go.mod` | reverse proxy + a `services` entry for the binary |
| Node | `package.json` with a `start` script, a `services` entry that runs `node`/`npm` (e.g. Nuxt's `.output/server`), or `provision.node_major` (not a static frontend) | Node.js + reverse proxy + a `services` entry running `npm start` |

Python, Go and Node apps run as deploy.yml [`services`](DEPLOY.md#services-services): **each deploy** restarts them (systemd, OpenRC or SysV) and rolls back if they don't stay up. When the environment has no `services`, the view proposes one (name, `exec` for Node, `PORT` = `proxy_port`), and `w` writes it to `deploy.yml`. The *Sudoers* step, run as root, installs and enables their init files and adds the rules deploys need. It does the same as `versa service <env> setup`. The deploy user can only start/stop/restart them: it never writes a file that root runs.

Services that are already active are never preselected.

---

## 5. Installable services

| Service | What it does |
| :------ | :----------- |
| Base packages | curl, git, unzip, build-essential, ufw, cron (for app schedulers)…, plus `provision.packages` (no system upgrade: use `U`/`S`) |
| PHP-FPM + OPCache | PHP from ondrej (Ubuntu) or sury (Debian), extensions for your DB and Redis, production `php.ini` and OPCache tuned for symlink deploys (`revalidate_path=1`). The project's version goes **next to** other projects' (`php8.1-fpm`, `php8.4-fpm`…) and the server's `php` stays what it was (§7) |
| FrankenPHP | This app's PHP instead of PHP-FPM (`frankenphp: true`), next to other projects' PHP-FPM: the official static build (pinned version, sha256 checked: PHP 8.5 with pdo_pgsql/mysql, redis, intl, gd, opcache, zip…) in `/usr/local/bin`, the project's `php` for hooks and cron (`/usr/local/bin/frankenphp-php`: `frankenphp php-cli`; also the server's `php` when it has none), and the project's config `/etc/frankenphp/<project>.Caddyfile`: 127.0.0.1:`proxy_port` (default 8000), production `php_ini`, client IP and `HTTPS` from nginx. The app runs as a `services` entry (`w` proposes it) that deploys **never restart**: OPcache keys scripts by their real path (`opcache.revalidate_path`), so requests run the new release within 2 s of the switch, each one entirely in one release, and the deploy then frees the old release's scripts with `opcache_reset()` (`reload`) through the project's owner-only socket `<remote_path>/.frankenphp-opcache.sock`. No request is dropped (a FrankenPHP restart or `frankenphp reload` drops the ones in flight). The nginx vhost keeps the versaWYS/Laravel rules and serves the static files; only `/index.php` is proxied, with the original URI, and FrankenPHP runs `index.php` for every request. nginx only; x86_64 and arm64 |
| Apache2 / Nginx | Web server + the project's vhost (from the versaWYS templates): security headers, rate limiting (nginx: 10 req/s per IP, burst 50, only on requests that reach the app — static files are never limited, also behind a proxy: Next/Nuxt chunks), caching, sensitive files blocked, `$realpath_root` for PHP. Re-running the step regenerates the vhost (with a backup) without touching the web server |
| SSL | `certbot certonly` for the domain and the aliases that resolve to the server, then the SSL vhost. Skipped with a hint when DNS doesn't point here. With `ssl_self_signed: true` (staging, LAN, Docker): a self-signed certificate in `/etc/ssl/versa/<domain>/`, trusted by the server itself. Browsers ask to accept it; to trust it on your machine, download `fullchain.pem` (Files → `/etc/ssl/versa/<domain>/` → `d`) and import it (Fedora: `sudo trust anchor fullchain.pem`; Debian/Ubuntu: copy it to `/usr/local/share/ca-certificates/<domain>.crt` and `sudo update-ca-certificates`; Firefox: Settings → Certificates) |
| PostgreSQL | Server + database + user, `pg_hba.conf` rule for 127.0.0.1. A new server is sized for the hardware (§5.2) |
| MariaDB / MySQL | MariaDB, or the MySQL already on the server; database (utf8mb4) + user. A new MariaDB is sized for the hardware (§5.2) |
| Redis | Bound to 127.0.0.1, protected mode, `maxmemory` 6% of the RAM (64 MB to 1 GB) |
| Dragonfly | Redis-compatible alternative (same protocol and port, multi-threaded): the official release package (pinned version, sha256 checked), bound to 127.0.0.1, `maxmemory` 6% of the RAM (256 MB to 1 GB) with one thread per 256 MB, `cache_mode` (evicts like `allkeys-lru`), no version phone-home. x86_64 and arm64 (Debian/Ubuntu); x86_64 on RHEL. Apps keep using phpredis or any Redis client |
| Python 3 | System Python, or another version next to it (Ubuntu: deadsnakes) |
| Node.js | The official build of the project's major in `/opt/versa/node-<major>` (checked against nodejs.org's SHASUMS256), next to other projects' majors, with corepack (pnpm, yarn). The first one becomes the server's `node`/`npm` (`/usr/local/bin`) when it has none; a server `node` of the same major is used as is |
| Deploy user + SSH key | Creates the user, adds it to `www-data`, installs your public key |
| Sudoers | `reload`/`restart` of the web server and PHP-FPM, plus the rules for the environment's `services`, validated with `visudo -c`. One file per project |
| Project directory | `remote_path` owned by the deploy user, group `www-data`, setgid. Releases are extracted with `umask 002`, and a new PHP-FPM gets `UMask=0002` (systemd drop-in), so the deploy user (hooks, cron) and PHP-FPM can write each other's files on every distro |
| DB backups | Daily systemd timer dumping the database to `remote_path/backups` (§8) |
| Cron jobs | `provision.cron` in `/etc/cron.d/versa-<project>`: each job runs as the deploy user in `current/app` (e.g. versaWYS `app:schedule:run`). Rewritten whole on every run |
| UFW firewall | Allows SSH (the port in use), 80 and 443 |
| Fail2ban | Bans only unambiguous abuse, never an app's normal traffic (§6.1): failed SSH logins (`sshd` jail on the systemd journal, the SSH port in use, 5 tries in 10 min) and vulnerability scanners (`versa-scan`: 3 requests in 10 min for `.env`, `.git/`, phpMyAdmin, `vendor/phpunit`, `wp-login.php`… **that answered 404/403/444** — a path an app really serves never counts). Bans start at 1 h (scanners 1 day) and grow up to a week for repeat offenders. Bans through UFW, firewalld or nftables, whichever the server uses. Never banned: localhost, the admin's IP while provisioning, `provision.fail2ban_ignore`. One config per server (`/etc/fail2ban/jail.d/versa.conf`); a fail2ban set up by hand is left untouched |
| System settings | `provision.swap`: a swap file when the server has none (`auto`: like the RAM, 2 to 4 GB, at most a quarter of the free disk), low swappiness, a longer connection queue and, with Redis, `overcommit_memory`. Existing swap is left alone |
| SSH with keys only | `provision.ssh_hardening`: no password logins, root only with a key. Validated with `sshd -t` and undone if anything fails; refused when sshd uses two-factor. **Make sure everybody has a key first** |
| Automatic security updates | `provision.auto_updates`: `unattended-upgrades` (apt) or `dnf-automatic` (dnf), only the distro's security updates. Never reboots |
| Monitor | `provision.monitor` / `provision.alerts`: the dashboard and the alerts (§11) |

### Distro support

| Service | Debian / Ubuntu (apt) | RHEL / Rocky / Alma 8+ (dnf) | e2e |
| :------ | :-------------------- | :--------------------------- | :-- |
| Base packages, `provision.packages` | ✅ | ✅ (+ EPEL) | all |
| PHP-FPM + OPCache | ✅ ondrej (Ubuntu) / sury (Debian) | ✅ AppStream, or Remi for other versions and phpredis | Ubuntu, Debian 8.4 · Rocky 8.3 · Alma 8.4 |
| FrankenPHP | ✅ | ✅ (nginx; check SELinux on enforcing servers) | Ubuntu (versaTodo + Laravel) |
| Nginx | ✅ | ✅ | Ubuntu, Rocky, Alma |
| Apache2 | ✅ | ❌ refused: use nginx | Debian |
| SSL — Let's Encrypt | ✅ | ✅ (certbot from EPEL) | — (needs public DNS) |
| SSL — self-signed | ✅ | ✅ | manual (AlmaLinux) |
| PostgreSQL | ✅ | ✅ | Ubuntu, Rocky |
| MariaDB / MySQL | ✅ | ✅ | Debian, Alma |
| Redis | ✅ | ✅ | Ubuntu, Rocky |
| Dragonfly | ✅ x86_64 + arm64 (.deb) | ✅ x86_64 (.rpm) | Debian, Alma |
| Python 3 + venv | ✅ system, or deadsnakes (Ubuntu) | ✅ system, or AppStream `python3.X` | Ubuntu, Rocky, Alma |
| Node.js | ✅ official build, per major | ✅ official build, per major | Ubuntu, Rocky, Alma |
| Several PHP versions | ✅ PHP-FPM per version, FrankenPHP next to them | FrankenPHP next to the one PHP-FPM | Ubuntu (`TestMultiVersion`) |
| Deploy user, sudoers, project dir, backups, cron jobs | ✅ | ✅ (+ SELinux labels) | all |
| UFW | ✅ | ❌ refused: firewalld (nginx opens 80/443) | — |
| Fail2ban | ✅ (UFW or nftables) | ✅ EPEL (firewalld or nftables) | all (a real scanner is banned) |
| Upgrades `U` / `S` / `ctrl+r` | ✅ | ❌ `dnf upgrade` by hand | Ubuntu, Debian |

Deploys (builds, releases, hooks, `services`, rollback) are the same on both: they only need SSH and
POSIX tools on the server.

### 5.1 RHEL family (Rocky/Alma)

Same steps over `dnf`, with these differences:

- **Web server: nginx only.** Apache is provisioned on Debian/Ubuntu only (the vhost goes to `/etc/nginx/conf.d/<project>.conf`). UFW is refused: the nginx step opens `http`/`https` in firewalld when it's active.
- **PHP and Node.js come from AppStream module streams** (`php:8.3`, `nodejs:22`): the step checks the repos offer the requested version before installing, and never switches the stream of an installed one. When AppStream lacks the PHP version (EL9 stops at 8.3) or the app needs Redis/Dragonfly (phpredis), **Remi's repository** is added (`php:remi-8.4`, like ondrej/sury on Debian). `php-process` (posix/pcntl) and `php-sodium` are installed too: on RHEL they don't ship in `php-common`.
- PHP-FPM listens on `/run/php/php<v>-fpm.sock` and answers to `php<v>-fpm` like on Debian (tmpfiles.d keeps `/run/php` across reboots). The pool keeps running as `apache:apache` (its sessions dir is group `apache`) and `apache` joins `www-data`.
- **EPEL** is enabled for nginx's headers-more module, certbot and htop (Rocky/Alma ship it; on RHEL enable it by hand).
- **SELinux**: `remote_path` is labeled `httpd_sys_rw_content_t`, `/run/php` `httpd_var_run_t`, `~/.ssh` restored, and `httpd_can_network_connect` is set for apps behind a proxy. The e2e runs in Docker without SELinux, so check `ausearch -m avc` on a first enforcing server.
- Upgrades: `dnf upgrade` by hand (the view's `U`/`S` are apt only).

### 5.2 Sizes of a new server

What a run installs is sized from the server's CPU and RAM. A service that was already there keeps its config (§6): use `versa tune` for those.

| Setting | Formula | 2 vCPU / 4 GB | 4 vCPU / 8 GB |
| :------ | :------ | ------------: | ------------: |
| PHP-FPM workers (default pool) | `min(4 × CPU, 40% RAM / 80 MB)`, at least 5 | 8 | 16 |
| OPcache | RAM / 32, 128 to 512 MB | 128 MB | 256 MB |
| PostgreSQL `shared_buffers` / `work_mem` | 15% RAM / (25% RAM / connections) | 614 / 10 MB | 1228 / 20 MB |
| MariaDB `innodb_buffer_pool_size` | 30% RAM | 1228 MB | 2457 MB |
| Database `max_connections` | 25 × CPU, 100 to 400 (MariaDB: at least 151) | 100 | 100 |
| Redis `maxmemory` | 6% RAM, 64 MB to 1 GB | 245 MB | 491 MB |
| nginx `worker_connections` | fixed | 4096 | 4096 |
| Apache `MaxRequestWorkers` | 100 × CPU, 150 to 800 | 200 | 400 |
| gunicorn workers (`web_workers` unset) | `min(2 × CPU + 1, RAM / 512 MB, 12)` | 5 | 9 |

### Versions

Version parameters cycle with `Enter` through the **supported** releases, newest first, always at least three:

- **PHP** — e.g. `8.5 8.4 8.3 8.2`
- **Node.js** — LTS majors only, e.g. `26 24 22`
- **Python** — `system` plus e.g. `3.15 3.14 3.13 3.12 3.11` (other than the system one: Ubuntu via deadsnakes, RHEL family when AppStream packages it, e.g. `python3.12`)

The list comes from [endoflife.date](https://endoflife.date) (once per session, 4 s timeout) and falls back to a built-in list offline. When the app uses another Python version, set `builds.python.python_command: python3.13` too.

---

## 6. Safety rules on servers already in use

The scripts are written to be re-run on production servers:

- **Never an alternative**: Apache installed → nginx is refused (and the opposite); Redis installed → Dragonfly is refused (and the opposite: both want port 6379); MySQL installed → it is reused, MariaDB is never installed over it; The TUI blocks the selection and the server script aborts before `apt-get`. PHP and Node **versions** aren't alternatives: each project gets its own next to the others (§7).
- **No surprise upgrades**: packages that are already installed are skipped, never upgraded. Upgrades only happen with `U` / `S`.
- **Existing services keep their config and keep running**: no changes to `php.ini`, OPCache, `postgresql.conf`, MySQL/MariaDB or Redis config, no restarts. Only what's missing is added (a PHP extension, an Apache module), followed by a graceful reload when needed.
- **Existing database users keep their password** — other apps may use them. The database and privileges are ensured. Changing the password is an explicit action: **`X`** (then update every `.env` that uses it).
- **One vhost per domain**: if another vhost already serves the domain, the install stops and names it. Vhosts are backed up before being replaced and restored when the new one fails `nginx -t` / `apachectl configtest`. The stock default site is only removed on a web server installed in the same run.
- **Firewall**: an active UFW keeps its policy and rules; only SSH, 80 and 443 are allowed.
- **Fail2ban never bans normal traffic**: no jail counts 429 (nginx's rate limit), the 401/403/422 of APIs and dashboards, logins, or payment webhooks (Transbank, Mercado Pago, Flow…), so a busy dashboard or customers behind one NAT IP are never locked out. Only failed SSH logins and requests for scanner paths that don't exist on the server count. An existing fail2ban configured by hand keeps its jails.
- **`versa tune` shows its plan first**: without `--apply` it changes nothing, it writes only the project's own files, and it restarts only the services named in `--restart`.
- **`current/` is never created by hand**: it stays a symlink created by the first deploy.
- **Secrets**: the DB password travels in a file inside a private (0700) temp dir that is removed after the run — never on a command line. `w` never writes `db_password` to `deploy.yml`: keep it as `${DB_PASS}`.

---

## 7. Several apps on one server

Each project gets its own vhost (`sites-available/<project>`), sudoers file (`/etc/sudoers.d/<user>-<project>`), `services` and backup timer. Create one environment (or config file) per app with its own `project`, `remote_path` and `provision.domain`, and install from each one. *Sites on this server* lists them all.

### Each project its PHP and Node version

Projects on one server can run different versions: PHP-FPM 8.1 for one, 8.4 for another, FrankenPHP (PHP 8.5) for a third, Node 20 and 22. There's nothing to turn on: set the project's `provision.php_version`, `frankenphp` or `node_major` and install from its environment (Services → **I**, or `versa provision <env>`).

- **Install**: PHP-FPM of each version next to the others (Debian/Ubuntu: `php<version>-fpm`, its own socket, which the project's vhost uses). The server's `php` doesn't change when a newer version arrives (Debian would switch it). Node majors go to `/opt/versa/node-<major>`.
- **Deploy**: every deploy points `<remote_path>/.versa/bin` at the project's runtimes: `php` → `/usr/bin/php8.1` (or FrankenPHP's `frankenphp-php`), `node`/`npm`/`npx`/`pnpm` → `/opt/versa/node-20/bin`. Hooks, `server_install`, the health check command, `versa exec`, the TUI terminal, the project's cron jobs and its `services` all run with that directory first in `PATH`, so `php artisan migrate` runs the project's PHP. When a version isn't installed, the deploy warns and those use the server's default.
- **Changing version**: change `php_version` / `node_major`, install it, and deploy: the links follow.
- **RHEL / Rocky / Alma** have one PHP-FPM per server (module streams): another version is refused there; FrankenPHP can run next to it. FrankenPHP needs PHP 8.2 or newer (PHP 8.1 only on PHP-FPM), and every FrankenPHP app on a server runs the same pinned build (PHP 8.5).

Extra domains go in `provision.aliases` (e.g. `www.myapp.com`): they are added to the vhost, and to the certificate when they resolve to the server.

---

## 8. Backups

The **DB backups** step installs `/usr/local/sbin/versa-backup-<project>` and a daily systemd timer (`versa-backup-<project>.timer`, randomized up to 30 min, catches up after downtime). Each run writes `remote_path/backups/<db>-<date>.sql.gz` (`pg_dump` / `mysqldump --single-transaction`) and keeps the newest `backup_keep` dumps (default 7).

- `B` runs a backup now and prints its size.
- The folder belongs to the deploy user (`0700`; the remote path is setgid `www-data`, so the dumps are kept private to it): download dumps from the **Files** view.
- Dumps run at low CPU and disk priority and are checked with `gzip -t` before replacing anything.
- `provision.backup_time: "04:30"` picks the hour (in `provision.timezone`), and `provision.backup_upload` copies each dump off the server: a command run as the deploy user with `$BACKUP_FILE`, e.g. `aws s3 cp "$BACKUP_FILE" s3://bucket/app/`.
- `versa db restore <env>` lists the dumps. `versa db restore <env> <file>` restores one into a **temporary** database, compares row counts with the live one and drops it (`--keep` leaves it). The dump's SQL runs as an unprivileged role.
- Replacing the live database stays manual on purpose, e.g. `gunzip -c dump.sql.gz | sudo -u postgres psql mydb`.

---

## 9. `provision` reference

| Field | Default | Description |
| :---- | :------ | :---------- |
| `ssh.user` / `ssh.key_path` / `ssh.port` | from `ssh` | Admin (root) connection for installs and upgrades |
| `domain` | - | Main domain of the vhost and the certificate |
| `aliases` | `[]` | Extra domains (vhost + certificate) |
| `web_server` | detected, else `nginx` | `nginx` or `apache` |
| `php_version` | installed one, else newest supported | This project's PHP-FPM version (next to other projects', §7); also its `php` in hooks and cron |
| `frankenphp` | `false` | Run the PHP app on FrankenPHP (a service on `proxy_port`, default 8000) instead of PHP-FPM; see [examples/deploy.laravel-frankenphp.yml](../examples/deploy.laravel-frankenphp.yml) |
| `python_version` | system | Python installed next to the system one |
| `node_major` | `engines.node`, else newest LTS | This project's Node.js major (in `/opt/versa/node-<major>`, §7); its `node`/`npm` in hooks, `server_install` and services |
| `doc_root` | `current/app` | Document root relative to `remote_path` (releases keep the code in `app/`; e.g. `current/app/public` for Laravel) |
| `database` | detected | `postgres`, `mariadb` or `none` |
| `db_name` / `db_user` | from `project` | Database and user names (letters, digits, `_`) |
| `db_password` | - | Password for a **new** user (use `${VAR}`; never written by the TUI) |
| `redis` / `dragonfly` / `ssl` / `ufw` / `fail2ban` / `backup` | `false` | Preselect these services (`redis` and `dragonfly` exclude each other) |
| `redis_maxmemory` / `redis_policy` | 6% of the RAM / `allkeys-lru` | Memory and eviction of a Redis installed by this run. Apps that keep queues or state in Redis want `volatile-lru` (only keys with a TTL are evicted) or `noeviction`. An existing Redis keeps its config: the step warns when its policy differs |
| `pg_extensions` | `[]` | Extensions created by `postgres` in `db_name` (the app's user can't create untrusted ones). `vector` also installs pgvector (`postgresql-<major>-pgvector`) |
| `fail2ban_ignore` | `[]` | IPs or CIDRs fail2ban never bans (office, monitoring, CI), besides localhost and the admin's IP |
| `postgres_version` / `mariadb_version` | the distro's | Major PostgreSQL (`"17"`) or MariaDB (`"11.8"`) for a **fresh** install: from the projects' own repositories on apt, from the module streams or packages on dnf. An existing server is never upgraded |
| `swap` | - | `auto` or a size (`2G`) |
| `auto_updates` / `ssh_hardening` | `false` | See §5 |
| `alerts` | `false` | Send the server's problems to `notifications.webhook_url` and `notifications.email` (§11) |
| `monitor.password` | - | Turns the dashboard on. 12 to 72 characters; use `${VAR}` |
| `monitor.port` / `user` / `language` | `9000` / `admin` / `en` | Language of the dashboard and the alerts: `en` or `es` |
| `monitor.allow` | `[]` | IPs or CIDRs that may connect; empty: any |
| `monitor.vulnerabilities` | `true` | Ask osv.dev about the installed packages |
| `monitor.manage` | `false` | Services, updates, installs, reboot and the projects' files from the dashboard (§11) |
| `backup_keep` | `7` | Dumps kept |
| `ssl_self_signed` | `false` | SSL step makes a self-signed certificate instead of asking Let's Encrypt |
| `packages` | `[]` | Extra system packages the app needs (OCR, image tools…), installed by the base step, never upgraded. One added later makes the base step pending (`absent (missing: zbar-tools)`): Services → `I` or `versa provision <env>` installs only what's missing |
| `cron` | `[]` | `"<min> <hour> <day> <month> <weekday> <command>"` or `"@daily <command>"`, run as `deploy_user` in `current/app`; write `%` as `\%` |
| `deploy_user` | `ssh.user` | User that owns the releases |
| `backends` | detected | Written by the TUI for reference |
| `timezone` | `America/Santiago` | PHP's `date.timezone` and the backup timer |
| `backup_time` | midnight + random delay | `"HH:MM"` of the daily dump |
| `backup_upload` | - | Command that copies each dump off the server (`$BACKUP_FILE`) |
| `hsts_preload` | `false` | Adds `includeSubDomains; preload` to HSTS (affects every subdomain) |
| `tuning.profile` | `off` | `auto`, `small` or `event`: sizes PHP and the database from the server's CPU and RAM (`versa tune`) |
| `tuning.share` | split evenly | Part of the server this project may use. Without it, the server's projects (its vhosts) split the RAM for PHP, and the database is sized for the whole server |
| `tuning.upload_max` | `200M` | One upload limit for nginx, Apache and PHP |
| `tuning.php.max_threads` / `max_wait` | from the profile / `15s` | Override the PHP workers and how long a request waits for one |
| `tuning.database.server_wide` | `false` | Allow memory settings shared with other apps on the server |
| `nginx.rate` | shared zone, `10r/s` | Limit per client IP for this project (`500r/s`), in its own zone: other apps keep theirs |
| `nginx.burst` | `50` | `limit_req` burst of this project |
| `nginx.worker_connections` | distro's | Server-wide, only ever raised (also sets `worker_rlimit_nofile`) |
| `nginx.proxy_paths` | `[]` | `[{path: /ws, port: 8083}]`: the path and what's under it go to another local process of the app, WebSockets included (1 h idle timeout, no rate limit), e.g. a WebSocket server next to a PHP app |
| `on_demand_tls.ask` | - | Local URL that answers 200 for the domains allowed a certificate. Needs `frankenphp: true`; excludes the SSL step |
| `on_demand_tls.public_paths` | - | Paths customer domains can reach; anything else answers 404 (static files under `/public/` are served) |
| `on_demand_tls.internal` | `false` | Caddy's internal CA, for hosts without public DNS |
| `proxy_port` | builds / per backend | Port of a Python/Go/Node app behind the web server (passed to its service as `PORT`), or FrankenPHP's |

---

## 10. Events and traffic peaks

For apps that get thousands of requests or uploads at once, usually from one shared IP (a venue's WiFi, mobile CGNAT). Everything here is opt-in: without these fields, a server keeps its current setup.

```yaml
provision:
  timezone: America/Santiago
  backup: true
  backup_time: "04:30"
  backup_upload: 'aws s3 cp "$BACKUP_FILE" s3://my-bucket/app/'
  nginx:
    rate: "500r/s"            # per IP, in this project's own zone
    burst: 2000
    worker_connections: 8192  # server-wide, only ever raised
  tuning:
    profile: event            # off (default) | auto | small | event
    share: 100%               # part of the server this project may use
    upload_max: 200M
    database:
      server_wide: true       # may change memory shared with other apps

services:
  - name: video-worker
    exec: ./bin/worker
    cpu_weight: 20            # yields CPU to the web service under load
    nice: 10
    io_class: best-effort
    graceful_stop: true       # finishes the job in progress on deploys
    stop_timeout: 900
```

**Sizing (`versa tune`).** It reads the server's CPU and RAM and prints a plan before changing anything:

| Label | Effect |
| :---- | :----- |
| `[live]` | Applies now (per-role database limits) |
| `[reload]` | No request is dropped (nginx, PHP-FPM) |
| `[restart]` | Applied only when named: `--restart anima,postgresql` |
| `[others]` | Affects other apps on the server (`server_wide`) |

| Server | Profile | FrankenPHP threads / FPM workers | `shared_buffers` | `effective_cache_size` |
| :----- | :------ | ----------: | ---------------: | ---------------------: |
| 2 vCPU / 4 GB | `small` | 4 / 8 | 614 MB | 2 GB |
| 4 vCPU / 8 GB | `auto` | 8 / 16 | 1.2 GB | 4 GB |
| 4 vCPU / 8 GB | `event` | 16 / 32 | 1.2 GB | 4 GB |
| 6 vCPU / 16 GB | `event` | 24 / 48 | 2.4 GB | 8 GB |

FrankenPHP threads are `min(factor × CPU, 40 % of the project's RAM / 80 MB)`, with factor 2 (`small`, `auto`) or 4 (`event`); PHP-FPM gets twice the factor, because a worker blocks while it waits for the database. With `server_wide`, `versa tune` also sets `work_mem`, SSD planner costs and `max_connections` (only ever raised). Check them against your app's memory use. With PHP-FPM a tuned project gets its own pool and socket, so other apps on the same PHP version keep their limits. Proxied apps also reuse connections from nginx (`upstream` with `keepalive`), and WebSockets keep working.

**What every project gets, with no configuration:**

- Security headers aren't duplicated: when the app sends one, the web server doesn't add its own. Static files keep them on nginx.
- `/public/manifest.json` is served, so PWAs install. Every other `.json` stays blocked.
- FrankenPHP reads the client IP from the right of `X-Forwarded-For`, so a client can't forge it.
- nginx, Apache and PHP share one upload limit (`tuning.upload_max`, default 200 MB).
- HSTS no longer forces `includeSubDomains; preload` (`hsts_preload: true` adds them).
- Logs in `shared/` rotate daily (14 days, 100 MB cap) through `/etc/logrotate.d/versa-<project>`.
- apt retries when a package mirror fails for a moment.
- A deploy checks that root installed the services **before uploading anything**, so it can't leave a migrated database under the previous code.

**Customer domains (white-label).** `provision.on_demand_tls` runs a second FrankenPHP on `:443`. The app decides in `ask` which domains get a certificate, and those domains reach only `public_paths`:

```yaml
provision:
  frankenphp: true
  on_demand_tls:
    ask: "http://127.0.0.1:8000/tls/check"
    public_paths: ["/web/*", "/status"]
    # internal: true          # Caddy's CA, for hosts without public DNS

services:
  - name: app-tls
    exec: /usr/local/bin/frankenphp run --config /etc/frankenphp/app-tls.Caddyfile --adapter caddyfile
    capabilities: [CAP_NET_BIND_SERVICE]
```

---

## 11. Monitor, alerts and `versa doctor`

`versa doctor <env>` checks a server from your machine and installs nothing: disk, memory, swap, overload, services down or restarting, failed deploys and backups, certificates about to expire, pending security updates and reboots, versions without support, databases open to the internet, SSH passwords, and PHP or database sizes that don't fit the server. Each finding comes with its fix. The exit code is 1 when something is critical.

The monitor runs the same checks **on the server**, only if you ask for it:

```yaml
environments:
  production:
    notifications:
      webhook_url: ${WEBHOOK_URL}
    provision:
      alerts: true                 # Slack, Discord, Telegram…
      monitor:                     # dashboard: https://<domain>:9000
        password: ${MONITOR_PASS}
        allow: ["203.0.113.10"]    # optional
```

```bash
MONITOR_PASS=… versa provision production --only monitor
versa monitor production            # address, state and certificate
versa monitor production --remove   # uninstalls it and its history
```

It opens at **`https://your-domain:9000`** (port **9000**), with the user `admin` and your password. Versa opens that port in the server's firewall; if your provider has its own firewall, open it there too. `monitor.port` and `monitor.user` change them; run `versa provision production --only monitor` again to apply it.

The dashboard shows CPU, memory, disk, load, network and web requests (last hour to 30 days), what needs attention, known vulnerabilities, projects with their last deploy and backup, services, databases, disks, processes, open ports, certificates and versions.

- **Alerts**: a critical problem is sent once, and once more when it is solved. A service has to be down for 3 minutes, so a deploy's restart doesn't count. `alerts` works without the dashboard, and then no port is opened.
- **Vulnerabilities**: twice a day the monitor sends the **names and versions** of the installed packages (system, Composer, npm, pip and Go binaries) to [osv.dev](https://osv.dev), nothing else. Rocky, Alma and RHEL use their own `dnf` advisories, whose details also come from osv.dev. `vulnerabilities: false` turns it off. The kernel isn't listed (any kernel has thousands of open CVEs): pending updates and reboots cover it.
- **Security**: HTTPS only, 5 wrong passwords lock an address for 15 minutes, and only the password's hash reaches the server. The dashboard runs as its own unprivileged user and reads files written by the collector, which runs as root and opens no port. Set `allow` when you can: it also limits the firewall rule. If your provider has its own firewall, open the port there too.
- **Certificate**: the domain's Let's Encrypt certificate when the server has it. Otherwise a self-signed one: the browser warns once; compare the fingerprint with the one `versa monitor` shows.
- **One monitor per server**: each project adds itself with its own `versa provision`, and its alerts go to its own webhook. `versa provision` updates it after a versa update.
- **Cost**: one short check per minute with low priority. History takes a few MB in `/var/lib/versa-monitor`.

### Administration

`monitor.manage: true` adds two sections to the dashboard:

- **Projects**: browse each project's folder, edit text files up to 1 MB, upload (200 MB), download and delete files, and back up its database now. Files are opened **as the project's `deploy_user`**, never as root, and links that leave the project are refused. What you change outside `shared/` lasts until the next deploy.
- **Manage**: start, stop, restart, reload and read the logs of the web server, databases, caches and your apps' services; install security updates or all of them; install Redis, Fail2ban, UFW, automatic updates, swap, Python, Node.js or any package of the server's repositories; reboot; send a test alert.

It asks for the password again and stays open 15 minutes without use (2 hours at most) or until you sign out. Every action is written to **Activity** with the address it came from, and to `journalctl -u versa-monitor`. With alerts on, you get a message when somebody administers from a new address, when the server is rebooted, or after 5 wrong passwords.

> Whoever has the password can change the server. Use a long one, and set `monitor.allow` to your addresses when they are fixed.

There is no web terminal, and databases, PHP and the web server are still installed with `versa provision`: they depend on your `deploy.yml`.

### E-mail

```yaml
environments:
  production:
    notifications:
      email:
        to: [you@example.com]
        host: smtp.gmail.com
        port: 587                  # 465 for TLS from the start
        user: you@gmail.com
        password: ${SMTP_PASS}     # Gmail: an app password
```

`provision.alerts: true` sends the server's critical problems there: disk, memory or CPU saturated, a service down, a failed backup, an expiring certificate, or a critical vulnerability that has a fix. The same account sends the deploys' results. The SMTP password is stored on the server in a file only root can read.

## 12. Testing

`go test ./...` covers detection parsing, templates, bundles (`bash -n`), conflicts and the TUI view. The end-to-end test needs Docker able to run systemd containers:

```bash
go test -tags e2e -v -timeout 60m ./test/e2e/
```

It provisions five servers in parallel: **Ubuntu 24.04** (nginx + PostgreSQL + Redis), **Rocky Linux 9** (nginx + PostgreSQL + Redis over dnf, PHP 8.3 from Remi) and **AlmaLinux 9** (nginx + MariaDB + Dragonfly, PHP 8.4 from Remi), each hosting four sample apps — PHP, Python, Go and Node, each with its own domain (Ubuntu and Alma also Laravel, Next, Nuxt, Flask, FastAPI and Gin) — **Debian 12** (Apache + MariaDB + Dragonfly) with versaTodo (`../versaTodo`, skipped when missing), and **franken** (Ubuntu with FrankenPHP: versaTodo and Laravel). It deploys them and checks every page as a browser loads it (redirects, content and every asset), no failed request during a deploy, fail2ban (a real scanner is banned, the e2e's own traffic never is), HTTP and PHP sessions, aliases, backups, cron jobs and extra packages, phpredis against the cache server (and that it only listens on 127.0.0.1), group-writable releases and PHP-FPM's umask, logs, the sites listing, that re-running keeps passwords/configs/processes untouched, and that an alternative web server is refused. `VERSA_E2E_KEEP=1` keeps the containers; `VERSA_E2E_SERVERS=rocky` runs only those servers.
