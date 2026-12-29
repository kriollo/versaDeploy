# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

**versaDeploy** (`versa`) is a CLI deployment tool written in Go for deploying applications from Linux/Windows to remote Linux servers. It uses SSH/SFTP, supports PHP/Go/Frontend/Python multi-language builds, SHA256-based change detection, atomic symlink releases, and an optional BubbleTea TUI.

## Commands

```bash
# Build
go build -o versa ./cmd/versa

# Cross-compile (as done in CI)
GOOS=linux GOARCH=amd64 go build -o dist/versa_linux_amd64 ./cmd/versa

# Run tests
go test ./...
go test -v ./...
go test -v ./internal/deployer/...   # single package

# Run with race detector
go test -race ./...

# Run the binary
go run ./cmd/versa deploy [env]
go run ./cmd/versa --gui
```

## Architecture

Entry point: `cmd/versa/main.go` (Cobra CLI). All core logic lives under `internal/`.

### Deployment Pipeline

1. **Validation** — local tools, git repo, working directory cleanliness
2. **Change Detection** (`internal/changeset/`) — parallel SHA256 hashing of all files, categorized by language (PHP/Go/Frontend/Python), detects dependency manifest changes
3. **Build** (`internal/builder/`) — concurrent builds via `errgroup`; copies repo → artifact dir first, then each language builder runs. Language builders: `internal/builder/lang/{php,go,frontend,python}.go`
4. **Artifact** (`internal/artifact/`) — generates `manifest.json`, compresses to tar.gz in chunks (`chunk_size_mb`, default 10 MB); with `incremental_upload` only changed files are shipped over a hardlinked copy of the previous release
5. **Upload** — SFTP with `upload_workers` parallel workers (default 4), 256 KB buffers; disk space pre-checked with `df -Pk`
6. **Activation** — runs `pre_deploy_local` hooks locally, runs `pre_deploy_server` hooks on remote, atomically switches symlink `current → new-release`, runs `post_deploy` hooks
7. **Cleanup** — keeps `releases_to_keep` most recent releases (default 5), updates `deploy.lock`

### Key Packages

| Package | Purpose |
|---|---|
| `internal/config` | YAML config parsing, env var interpolation (`${VAR}`), SSH key validation |
| `internal/state` | `deploy.lock` — persists last deployment's file hashes and metadata |
| `internal/changeset` | SHA256 change detection, parallel workers with 30s per-file timeout, O(1) ignore lookup |
| `internal/builder` | Orchestrates concurrent builds; `LanguageBuilder` interface |
| `internal/deployer` | Full deployment orchestration end-to-end |
| `internal/ssh` | SSH/SFTP client wrapper (`golang.org/x/crypto`, `github.com/pkg/sftp`) |
| `internal/tui` | BubbleTea TUI — 8 views (Dashboard, Releases, File Browser, Shared Paths, Operations, Terminal, Config, Switch Config) |
| `internal/errors` | Custom error types with error codes, user-friendly messages, and fix suggestions |
| `internal/selfupdate` | Self-update mechanism from GitHub releases |

### TUI (`versa` or `versa --gui`)

TUI launches by default when running `versa` with no arguments. Use `--no-gui` to get help output instead. Uses BubbleTea (Elm architecture). State machine in `internal/tui/model.go`. Views accessible via ←/→ arrows (Switch Config included). The sidebar (`component_sidebar.go`, `sidebarRows`) lists every discovered deploy file with its environments (`config.EnvironmentNames`); Tab + ↑/↓ or a click on another file's environment loads that file (`loadConfigFile`). SSH connections are lazy per environment; reconnect with `c`. Styled with Lip Gloss (Tokyo Night palette). Mouse (`internal/tui/mouse.go`): click tabs and sidebar environments, wheel scrolls every view; the click geometry follows `View`/`renderTabBar`, covered by a test that clicks where each tab is drawn. Logger switches to TUI mode when GUI is active.

**TUI views:** Dashboard (F5 refresh), Releases (Enter=browse files, R=rollback), Files (browser with symlinks; Enter=view, e=edit + Ctrl+S, d=download, u=upload, Delete), Shared (shared/ + preserved_paths + missing shared_paths; Enter opens dirs and files — the `.env`/`config.json` editor), Operations (D=deploy, R=rollback, s=ssh-test, u=self-update, t=status + deploy history, h=re-run hooks, l=services reload), Terminal (remote shell; Enter=start typing, Esc=stop typing — until then ←/→ pass through), Services (Space=select, I=install, P=prepare server for deploy, U=upgrade service, S=security updates, Ctrl+R=apt update, L=logs, B=DB backup now, X=reset DB password, w=save `provision:`, a=add services_reload), Config (e=edit, Ctrl+S=save), Switch Config (Space=select, m=multi-deploy with one build).

User-facing docs live in `doc/` (CLI_REFERENCE.md, DEPLOY.md for config options) and `deploy.example.yml`; update them when adding commands, flags or config fields.

### Hook System

Three hook types (replaces deprecated `hook_execution_mode`):
- `pre_deploy_local` — local commands run before cloning; abort deploy on failure
- `pre_deploy_server` — remote commands run before symlink switch; non-fatal (warnings only)
- `post_deploy` — remote commands run after symlink switch; rollback on failure

`hook_execution_mode` is deprecated. If set to `before_switch`, post_deploy hooks are automatically migrated to `pre_deploy_server`.

### Configuration (`deploy.yml`)

Supports multiple environments. Each environment has: SSH config, `remote_path`, `builds` (php/go/frontend/python), `shared_paths`, `ignored_paths`, `pre_deploy_local`/`pre_deploy_server`/`post_deploy` hooks, `hook_timeout`.

The tool auto-discovers `*deploy*.yml` / `*deploy*.yaml` files (`internal/config/discovery.go`) in the current directory. Environment variables are interpolated at parse time.

### Old server compatibility

Remote commands generated by versa must work on old servers (RHEL/CentOS 5, coreutils 5.97, OpenSSH 4.3): use POSIX flags (`df -Pk`, not `-B1`), read `/proc` instead of `free -h`/`uptime -p`, and don't rely on `/etc/os-release`. `ssh.Client.ExecuteCommand` runs them under `/bin/sh -c`; user hooks go through `ExecuteCommandWithTimeout` in the login shell. `ssh.legacy_algorithms` enables SHA1/CBC algorithms for OpenSSH < 7.

### Python Builder

Locally it only writes `run_server.sh` (web servers: Django via gunicorn, Flask, FastAPI/Uvicorn, Gunicorn) and builds PyInstaller binaries (Linux only). Dependencies are installed **on the server**: `ensurePythonVenv` (`internal/deployer/python.go`) creates the release's virtualenv with pip/poetry/pipenv unless `reuseDependencies` hardlinked the previous one.

### Services

`services` (`internal/deployer/service.go`) run Go/Python processes through the server's init system. `renderService` generates a wrapper + systemd unit + OpenRC + SysV script into `<remote_path>/.versa/`; `serviceScript` builds the POSIX scripts that detect the init system on the server, enable, start/stop/restart and verify. Init files are installed by root only (`installScript`, run by `versa service <env> setup | ssh root@… sh` or the Services view's sudoers step): a non-root deploy stops with "needs root setup" when `.versa/` differs from what's installed, and sudoers never grants `install` (the deploy user owns `.versa/`, so it would be root). Services can't run as root unless `ssh.user` is root. Activation: switch → services_reload → post_deploy → services restart → health check; `afterRollback` reloads + restarts after any rollback. The automatic rollbacks (`Deployer.rollback`) delete the failed release; `versa rollback`/the TUI go to `ReleaseBefore` current (never forward). Tests run the generated scripts in `sh` with stubbed `sudo`/`systemctl`. `checkServicesInstalled` compares the rendered init files before uploading, so a service needing root never fails after `post_deploy` migrated the database. `capabilities` (only `CAP_NET_BIND_SERVICE`), `cpu_quota` and `memory_max` go in the unit; `nice` and `io_class` in the wrapper, on every init system.

### Services view / provisioning

`internal/provision` + `internal/tui/view_services.go` (user docs: `doc/SERVICES.md`). `versa provision <env>` (`cmd/versa/provision.go`) runs the same installs from the CLI: detection params, defaults/preselection and the bundle (conflicts + services sudoers/install) live in `internal/deployer/provision.go`, used by both; `Vars.Select` is what selecting a step changes. Detection is one POSIX round-trip over the deploy connection (or the admin one when it can't connect yet), like `serverinfo.go`. Installs run as root over `provision.ssh` (merged onto `ssh` by `Environment.ProvisionSSH()`) on apt (Debian/Ubuntu) and dnf (RHEL/Rocky/Alma 8+) servers — `common.sh` sets `PKG_MGR`, `pkg_install`/`pkg_available`/`dnf_candidate`, `selinux_label`; RHEL: nginx only (Apache/UFW refused in `Conflicts` and the scripts), PHP/Node from AppStream module streams, SELinux labels, firewalld; upgrades (U/S) stay apt only: the bundle (`run.sh` + `env` with secrets + rendered vhosts) is uploaded to a 0700 temp dir; each step (`scripts/<id>.sh`) runs as a function. Vhosts come from `templates/*.tmpl` (versaWYS configs). Python/Go/Node apps are NOT installed by provisioning: the view proposes their `services` entry (`provision.ProposedServices`, written by `w` via `config.SetServices`) and the sudoers step appends `deployer.SudoersScript`'s rules, so deploys install/restart them.

Scripts must be idempotent and safe on servers in use: `apt_install` skips installed packages (upgrades only via U/S); an already installed service keeps its config and is never restarted (reload only when needed); never install an alternative (nginx vs Apache, MariaDB over MySQL, Redis vs Dragonfly — `provision.Conflicts` + script guards); PHP-FPM versions, FrankenPHP and Node majors are per project, never alternatives (see "Per-project PHP/Node"); existing DB users keep their password unless `ResetDBPassword` (`X`); one vhost per domain. Several apps per server: per-project vhost, sudoers file (`<user>-<project>`), backup timer and cron file (`provision.cron` → `/etc/cron.d/versa-<project>`, jobs run as the deploy user in `current/app`). `provision.packages` adds OS packages in the base step; `provision.ssl_self_signed` replaces certbot for non-public hosts; `provision.fail2ban` (`scripts/fail2ban.sh`, one `/etc/fail2ban/jail.d/versa.conf` per server) bans failed SSH logins and scanner paths answered 404/403/444 only — never 429s, API errors, logins or webhooks (`TestFail2banScanFilter` checks versaSTORE-like traffic); `ADMIN_IP` (the admin's `SSH_CLIENT`, read before sudo by `provision.Run`) and `fail2ban_ignore` are never banned. `provision.dragonfly` installs Dragonfly (pinned release + sha256 in `scripts/dragonfly.sh`) instead of Redis (catalog group `cache`). Releases are extracted with `umask 002` and new PHP-FPMs get `UMask=0002`: the deploy user and the web server share files through group `www-data` on every distro. `config.SaveProvision`/`AddServicesReload`/`SetServices` edit deploy.yml through `yaml.Node` to keep comments.

E2E (Docker with systemd, not in CI): `go test -tags e2e -v -timeout 60m ./test/e2e/` — Ubuntu 24.04 (nginx+PostgreSQL+Redis), Rocky 9 (nginx+PostgreSQL+Redis) and Alma 9 (nginx+MariaDB+Dragonfly; both `Dockerfile.rhel`) each hosting fixture apps `test/e2e/apps/{php,python,go,node}` (Ubuntu and Alma also Next, Nuxt, Flask, FastAPI, Gin and Laravel), Debian 12 (Apache+MariaDB+Dragonfly) with `../versaTodo`, and `franken` (Ubuntu, nginx+FrankenPHP+PostgreSQL+Redis: versaTodo + Laravel; also checks history, `on_failure` and `deploy_tags`) (`VERSA_E2E_SERVERS=rocky,alma` limits the servers); checks HTTP, aliases, backups, logs, sites, re-runs that change nothing, and refused alternatives.

### nginx tuning and headers

`ensure_nginx_conf` (`scripts/common.sh`, before every vhost install) writes `conf.d/versa-security-headers.conf`: `map`s that leave a header empty when the upstream sent it, so nginx never duplicates the app's. Every `location` with its own `add_header` repeats the `nginx-security` template (nginx drops inherited ones). `provision.nginx.rate` gets the project its own `limit_req` zone; `worker_connections` is server-wide and only raised. The dirs step also installs `/etc/logrotate.d/versa-<project>`.

### Tuning and restore

`provision.tuning` (`internal/provision/tuning.go`) is off by default: `ComputeTuning` returns the zero `Tuned` and every config renders as before. `versa tune` (`cmd/versa/ops.go`) prints the plan by effect (live/reload/restart/others); `--apply` runs `scripts/tune.sh`, restarting only what `--restart` names. A tuned PHP-FPM project gets its own pool and socket (`ensure_php_pool`), written before the vhost that points at it. `versa db restore` (`scripts/restore.sh`) only targets a temporary database, and runs the dump as the deploy user's unprivileged role: that user can edit the file, so running it as postgres or root would be privilege escalation.

`SizeServer` (`internal/provision/sizing.go`) sizes what a run installs, tuning or not: it fills the `SIZE_*` variables the scripts use only on a fresh install, so an existing service keeps its config. `ComputeTuning` takes the number of projects (`Report.ProjectCount`, from the vhosts): without `tuning.share` they split the RAM for PHP, and the database is sized for the whole server. gunicorn's workers are computed by `run_server.sh` on the server.

### Monitor, alerts and `versa doctor`

`internal/monitor`: `probe.sh` (POSIX, one round-trip, `@section` output) → `Parse` → `Check` (findings en/es, levels critical/warning/info), shared by `versa doctor` (over SSH, `cmd/versa/monitor.go`) and the server's monitor. The monitor is opt-in (`provision.monitor`/`alerts`, catalog step `monitor`, `scripts/monitor.sh`): the versa binary itself in `/usr/local/libexec/versa-monitor`, uploaded when it is a static Linux build of the server's arch (`agentBinary`; `VERSA_AGENT_BINARY` overrides), else downloaded from the release. Two units: `agent collect` (root, no port; writes `/var/lib/versa-monitor`, sends alerts) and `agent serve` (user `versa-monitor`, HTTPS, no privileges). Webhooks stay in root-only `projects/*.json`; `SaveProvision` never writes `monitor` (the password is interpolated). Vulnerabilities come from osv.dev (`vulns.go`): only names and versions leave the server, the kernel is skipped (thousands of open CVEs), dnf servers use `updateinfo` advisories. With `monitor.manage` the web process proxies `/api/manage/*` to the collector's unix socket (`manage.go`): a fixed list of actions with checked arguments, never a command line; the root side verifies the password again (the token stays in the server's session). Files go through `FileOp` (`files.go`) in a `systemd-run --uid=<owner of remote_path>` process, never as root; installs run as `systemd-run` jobs with the provisioning scripts (`ServerBundle`, `PackageBundle`, `SystemUpgradeBundle`). Alerts and deploys also go by mail (`notify.Mail`, `notifications.email`). E2E: `TestMonitor`.

### Deploy history, tags and `on_failure`

`internal/deployer/history.go`: `beginAttempt` tees the deploy's log (`logger.Tee`) into a buffer; `endAttempt` (deferred right after `connectAndLock`, so it runs while the lock is held) runs the `on_failure` hooks in `current/app` after a failure and appends the attempt to `<remote_path>/history/history.jsonl` (100 entries) + `<id>.log` (last 20, 0600). No-change runs and dry runs aren't recorded. The previous attempt's status drives the "recovered" notification. `deploy_tags` (glob) is checked on the tags at the deployed commit (`git.TagsAt`), per server in multi-deploy (`PrebuiltArtifact.Tags`). `versa history [env] [id]`, TUI Operations → `t`. `install.sh` (repo root) installs a release checking its `.sha256`; `examples/github-actions.yml` uses it.

### FrankenPHP

`provision.frankenphp: true` replaces PHP-FPM for that app (catalog group `php`: one per app; other projects on the server may use PHP-FPM). `scripts/frankenphp.sh` installs the pinned static build (sha256), the project CLI `provision.FrankenPHPCLI` (`/usr/local/bin/frankenphp-php`: `exec -a <itself> frankenphp php-cli`: `PHP_BINARY` must be the wrapper, or `schedule:run`/`app:deploy:finish` run `frankenphp <script>`; `-v`/`-m` need PHP 8.6), the same as `/usr/local/bin/php` when no PHP CLI exists, production ini in `/etc/frankenphp/php.d/00-versa.ini` (the static build has no php.ini: errors on screen), and `/etc/frankenphp/<project>.Caddyfile` (`templates/frankenphp.Caddyfile.tmpl`: 127.0.0.1:`proxy_port`, `rewrite * /index.php`, client IP/HTTPS from nginx). The app is a `services` entry (`provision.FrankenPHPExec`, proposed by `ProposedServices`) whose `reload` (`services[].reload`: run instead of a restart while the service is up) is `opcache_reset()` through `<remote_path>/.frankenphp-opcache.sock`: a restart or `frankenphp reload` drops in-flight requests, so deploys never restart it and rely on `opcache.revalidate_path` + `realpath_cache_ttl 2`. The nginx template keeps the FPM branch's rules and proxies only `location = /index.php` with `$request_uri`. E2E server `franken` (Ubuntu) hosts versaTodo and Laravel. `provision.on_demand_tls` renders `frankenphp-tls.Caddyfile.tmpl` for a second FrankenPHP service in `:443` (customer domains; `ask` authorizes them, only `public_paths` reach the app).

### Shared paths and `.env`

`sharedLinkScript` (`internal/deployer/deployer.go`) seeds a missing `shared/<path>` once — from the release, else `<path>.example` (0640), else an empty `.env*` file (0640), else an empty g+w dir — and prints `new shared file:` for the deployer's warning. Never overwrites an existing shared path. `examples/deploy.*.yml` (Laravel, Next, Nuxt, Flask, FastAPI, Gin) are loaded with unknown-key checks by `internal/config/examples_test.go` and mirrored by the e2e `frameworkApps` (fixtures `test/e2e/apps/{flask,fastapi,gin}`, Laravel generated with `composer create-project`); keep both in sync.

### Per-project PHP/Node

Several projects on one server each run their PHP/Node version, with nothing to turn on. Install: `php.sh` adds `php<v>-fpm` next to other versions (apt; RHEL has one php-fpm: `Conflicts` refuses another version there) and restores the `php`/`phar` alternatives Debian would switch; `node.sh` puts each major in `provision.NodeDir` (`/opt/versa/node-<major>`, official build + SHASUMS256; the first one is also `/usr/local/bin/node` when the server has none). Deploy: `linkProjectRuntimes` (`internal/deployer/runtimes.go`) points `provision.ProjectBinDir` (`<remote_path>/.versa/bin`) at `provision.php_version`/`frankenphp`/`node_major`, warning when missing; `provision.ProjectPATH` puts it first in hooks (`hookCmd`), the health check command, `versa exec`, `server_install`, service wrappers, the TUI terminal and the cron file. Detection reports the project's version (`DetectParams.PHPVersion`/`NodeMajor`), so Preselect picks it when only other versions exist; the web server step is preselected while the project has no vhost, and sudoers by its own `<user>-<project>` file. E2E: `TestMultiVersion` (`test/e2e/multiversion_test.go`, the CLI: PHP-FPM 8.4/8.1/8.5, FrankenPHP, Node 22/20 on one Ubuntu).

### Node / SSR apps

`builds.frontend` builds locally; `server_install` (`ensureNodeDeps`, `internal/deployer/node.go`) drops `node_modules` from the artifact and installs it on the server before the switch, reused via `reuseDependencies` when the lockfile didn't change. SSR apps (Next, Nuxt) run as `services` behind the proxy; the nginx proxy template rate-limits `location /` but proxies static extensions without limit. E2E fixtures `test/e2e/apps/{next,nuxt}` on Ubuntu and Alma.

### Go Builder

Supports configurable `deploy_path` for binary isolation (enables multiple services in one repo). Cross-compiles for `target_os`/`target_arch` with `CGO_ENABLED=0` (static binary) unless `go.cgo: true`. Before building, `checkGoTarget` (`internal/deployer/gotarget.go`) validates the target against the server's `uname -srm` and the Go toolchain's minimum kernel.

## CI/CD

- `.github/workflows/test.yml` — tests on Linux (race detector), Windows (also runs `install.ps1`) and macOS, golangci-lint and govulncheck on push/PR. `toolchain` in `go.mod` pins the Go patch CI and releases build with: bump it when govulncheck fails on the standard library
- `.github/workflows/release.yml` — builds binaries for Linux/Windows/Darwin × amd64/arm64 on tag push
