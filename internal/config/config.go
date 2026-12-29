package config

import (
	"fmt"
	"net/mail"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	verserrors "github.com/user/versaDeploy/internal/errors"
	"gopkg.in/yaml.v3"
)

// Config represents the deploy.yml structure
type Config struct {
	Project      string                 `yaml:"project"`
	Environments map[string]Environment `yaml:"environments"`
}

// Environment represents a single deployment environment
type Environment struct {
	Local             bool               `yaml:"local"`      // If true, deploy writes a full build to LocalPath instead of over SSH
	LocalPath         string             `yaml:"local_path"` // Output directory for local deploys (replaced entirely on every deploy)
	SSH               SSHConfig          `yaml:"ssh"`
	RemotePath        string             `yaml:"remote_path"`
	Builds            BuildsConfig       `yaml:"builds"`
	PreDeployLocal    []HookConfig       `yaml:"pre_deploy_local"`  // Local commands run before cloning; abort on error
	PreDeployServer   []HookConfig       `yaml:"pre_deploy_server"` // Remote commands run before symlink switch; non-fatal
	PostDeploy        []HookConfig       `yaml:"post_deploy"`
	OnFailure         []HookConfig       `yaml:"on_failure"`      // Remote commands run in current/app after a failed deploy (e.g. php artisan up)
	DeployTags        string             `yaml:"deploy_tags"`     // Only deploy commits with a tag matching this pattern (e.g. "v*")
	ServicesReload    []string           `yaml:"services_reload"` // Commands to reload services after symlink switch (e.g. php-fpm, nginx, apache)
	Ignored           []string           `yaml:"ignored_paths"`
	SharedPaths       []string           `yaml:"shared_paths"`        // Paths to persist between releases (e.g. storage, uploads)
	PreservedPaths    []string           `yaml:"preserved_paths"`     // Paths to KEEP from previous release (overwriting artifact)
	RouteFiles        []string           `yaml:"route_files"`         // Files that trigger route cache regeneration
	HookTimeout       int                `yaml:"hook_timeout"`        // Timeout for post-deploy hooks in seconds
	DeployTimeout     int                `yaml:"deploy_timeout"`      // Global timeout for entire deploy in seconds (default: 600)
	HookExecutionMode string             `yaml:"hook_execution_mode"` // Deprecated: use pre_deploy_local/pre_deploy_server instead
	HealthCheck       HealthCheckConfig  `yaml:"health_check"`        // HTTP health check after deploy
	Notifications     NotificationConfig `yaml:"notifications"`       // Webhook notifications on deploy events
	ReleasesToKeep    int                `yaml:"releases_to_keep"`    // Releases kept on the server (default: 5)
	UploadWorkers     int                `yaml:"upload_workers"`      // Parallel SFTP uploads (default: 4)
	ChunkSizeMB       int                `yaml:"chunk_size_mb"`       // Archive chunk size in MB (default: 10)
	// IncrementalUpload uploads only files that changed since the previous release and
	// hardlinks the rest (cp -al). Hooks must not modify release files in place
	// (e.g. `echo >> file`), or the previous release is modified too.
	IncrementalUpload bool `yaml:"incremental_upload"`
	// Services are long-running processes (Go binaries, Python servers) that versa
	// installs in the server's init system, enables at boot and restarts on deploy.
	Services []ServiceConfig `yaml:"services"`
	// Provision describes the server stack the Services view installs (see internal/provision).
	Provision ProvisionConfig `yaml:"provision"`
}

// ServiceConfig describes a process run by the server's init system (systemd, OpenRC
// or SysV init). Paths in Exec and WorkingDir are relative to <remote_path>/current.
type ServiceConfig struct {
	Name        string            `yaml:"name"`         // Unit / init script name
	Exec        string            `yaml:"exec"`         // Command line; default derived from the go/python build
	WorkingDir  string            `yaml:"working_dir"`  // Default: app (or app/<python.root>)
	User        string            `yaml:"user"`         // Default: ssh.user
	EnvFile     string            `yaml:"env_file"`     // File under <remote_path>/shared loaded into the environment
	Environment map[string]string `yaml:"environment"`  // Extra environment variables
	StartWait   int               `yaml:"start_wait"`   // Seconds to wait before checking it's running (default: 3)
	StopTimeout int               `yaml:"stop_timeout"` // Seconds to wait for a graceful stop before SIGKILL (default: 30)
	// Reload is run (as the deploy user) instead of a restart on deploys and rollbacks
	// while the service is up, e.g. FrankenPHP's graceful reload; on failure it restarts
	Reload string `yaml:"reload"`
	// Capabilities the process keeps as a non-root user. Only CAP_NET_BIND_SERVICE
	// (ports below 1024): anything broader would hand root to whoever edits deploy.yml.
	Capabilities []string `yaml:"capabilities,omitempty"`
	Nice         int      `yaml:"nice,omitempty"`       // CPU priority, 0-19 (higher yields to the web server)
	IOClass      string   `yaml:"io_class,omitempty"`   // best-effort | idle
	CPUQuota     string   `yaml:"cpu_quota,omitempty"`  // systemd only: "200%" = two cores
	MemoryMax    string   `yaml:"memory_max,omitempty"` // systemd only: "2G"
	// CPUWeight is the share of CPU against other services under load (systemd default 100).
	// Unlike nice, it works between services whatever the kernel's autogroup does.
	CPUWeight int `yaml:"cpu_weight,omitempty"`
	// GracefulStop signals only the main process, so it can finish work in progress; its
	// children (ffmpeg) are killed only after stop_timeout.
	GracefulStop bool `yaml:"graceful_stop,omitempty"`
	OpenFiles    int  `yaml:"open_files,omitempty"` // LimitNOFILE
}

// TuningConfig sizes the stack from the server's CPU and RAM (versa tune). Off by default.
type TuningConfig struct {
	Profile   string `yaml:"profile,omitempty"`    // off | auto | small | event
	Share     string `yaml:"share,omitempty"`      // part of the server this project may use, default 100%
	UploadMax string `yaml:"upload_max,omitempty"` // one limit for nginx, Apache and PHP, default 200M
	PHP       struct {
		MaxThreads int    `yaml:"max_threads,omitempty"`
		MaxWait    string `yaml:"max_wait,omitempty"` // default 15s
	} `yaml:"php,omitempty"`
	Database struct {
		ServerWide bool `yaml:"server_wide,omitempty"` // may change memory shared with other apps
	} `yaml:"database,omitempty"`
}

// NginxTuning sizes nginx for traffic that shares an IP (an event's WiFi, mobile CGNAT).
type NginxTuning struct {
	Rate              string `yaml:"rate,omitempty"`               // per client IP, e.g. "500r/s": this project's own zone
	Burst             int    `yaml:"burst,omitempty"`              // default 50
	WorkerConnections int    `yaml:"worker_connections,omitempty"` // server-wide: only ever raised
	// ProxyPaths sends a path (and what is under it) to another local port, WebSockets included:
	// a second process of the app next to the main one (e.g. /ws → a Python WebSocket server).
	ProxyPaths []ProxyPath `yaml:"proxy_paths,omitempty"`
}

// ProxyPath is a vhost location proxied to 127.0.0.1:Port.
type ProxyPath struct {
	Path string `yaml:"path"` // "/ws": also matches /ws/...
	Port int    `yaml:"port"`
}

// OnDemandTLS serves customer domains added at runtime (white-label) from a dedicated
// FrankenPHP on :443. Its service needs capabilities: [CAP_NET_BIND_SERVICE].
type OnDemandTLS struct {
	Ask         string   `yaml:"ask"`                // local URL answering 200 for allowed domains
	PublicPaths []string `yaml:"public_paths"`       // paths proxied to the app; the rest answers 404
	Internal    bool     `yaml:"internal,omitempty"` // Caddy's internal CA (hosts without public DNS)
}

// ProvisionConfig is the desired server stack for an environment. Only the Services
// view reads it; deploys ignore it.
type ProvisionConfig struct {
	SSH            ProvisionSSHConfig `yaml:"ssh,omitempty"`
	Domain         string             `yaml:"domain,omitempty"`
	WebServer      string             `yaml:"web_server,omitempty"` // apache | nginx
	PHPVersion     string             `yaml:"php_version,omitempty"`
	DocRoot        string             `yaml:"doc_root,omitempty"` // relative to remote_path, default "current/app"
	Database       string             `yaml:"database,omitempty"` // postgres | mariadb | none
	DBName         string             `yaml:"db_name,omitempty"`
	DBUser         string             `yaml:"db_user,omitempty"`
	DBPassword     string             `yaml:"db_password,omitempty"` // use ${VAR}; the TUI never writes it
	Redis          bool               `yaml:"redis,omitempty"`
	Dragonfly      bool               `yaml:"dragonfly,omitempty"`       // Redis-compatible alternative (never both)
	RedisMaxmemory string             `yaml:"redis_maxmemory,omitempty"` // fresh Redis only, default 6% of the RAM
	RedisPolicy    string             `yaml:"redis_policy,omitempty"`    // fresh Redis only, default allkeys-lru
	PGExtensions   []string           `yaml:"pg_extensions,omitempty"`   // created by postgres in db_name (vector installs pgvector)
	FrankenPHP     bool               `yaml:"frankenphp,omitempty"`      // PHP app on FrankenPHP (a service behind nginx) instead of PHP-FPM
	SSL            bool               `yaml:"ssl,omitempty"`
	SSLSelfSigned  bool               `yaml:"ssl_self_signed,omitempty"` // staging/LAN without public DNS: no Let's Encrypt
	AdminEmail     string             `yaml:"admin_email,omitempty"`
	UFW            bool               `yaml:"ufw,omitempty"`
	Fail2ban       bool               `yaml:"fail2ban,omitempty"`        // ban SSH brute force and vulnerability scanners
	Fail2banIgnore []string           `yaml:"fail2ban_ignore,omitempty"` // IPs/CIDRs never banned (office, monitoring)
	DeployUser     string             `yaml:"deploy_user,omitempty"`     // default: ssh.user
	Backends       []string           `yaml:"backends,omitempty"`        // php | python | go | node
	ProxyPort      int                `yaml:"proxy_port,omitempty"`      // app port for reverse proxy (python/go/node)
	NodeMajor      string             `yaml:"node_major,omitempty"`
	PythonVersion  string             `yaml:"python_version,omitempty"` // installed next to the system python3 (Ubuntu: deadsnakes)
	Aliases        []string           `yaml:"aliases,omitempty"`        // extra domains served by the vhost
	Backup         bool               `yaml:"backup,omitempty"`         // daily DB dump timer
	BackupKeep     int                `yaml:"backup_keep,omitempty"`    // dumps kept (default 7)
	Packages       []string           `yaml:"packages,omitempty"`       // extra system packages, installed by the base step
	Cron           []string           `yaml:"cron,omitempty"`           // "<schedule> <command>", run as deploy_user in current/app
	Nginx          NginxTuning        `yaml:"nginx,omitempty"`          // rate limit and connections
	OnDemandTLS    *OnDemandTLS       `yaml:"on_demand_tls,omitempty"`  // customer domains on FrankenPHP
	Timezone       string             `yaml:"timezone,omitempty"`       // PHP and the backup timer
	BackupTime     string             `yaml:"backup_time,omitempty"`    // "HH:MM" in timezone; default: midnight + random delay
	BackupUpload   string             `yaml:"backup_upload,omitempty"`  // command run as deploy_user with $BACKUP_FILE (off-server copy)
	HSTSPreload    bool               `yaml:"hsts_preload,omitempty"`   // adds includeSubDomains; preload
	Tuning         TuningConfig       `yaml:"tuning,omitempty"`

	PostgresVersion string         `yaml:"postgres_version,omitempty"` // fresh PostgreSQL only: "17"
	MariaDBVersion  string         `yaml:"mariadb_version,omitempty"`  // fresh MariaDB only: "11.8"
	Swap            string         `yaml:"swap,omitempty"`             // auto | 2G: swap file (unless it has swap) and kernel settings
	AutoUpdates     bool           `yaml:"auto_updates,omitempty"`     // daily security updates, no reboot
	SSHHardening    bool           `yaml:"ssh_hardening,omitempty"`    // no password logins
	Alerts          bool           `yaml:"alerts,omitempty"`           // server problems go to notifications.webhook_url
	Monitor         *MonitorConfig `yaml:"monitor,omitempty"`          // dashboard on the server
}

// MonitorConfig is the optional dashboard served by the server itself (HTTPS).
type MonitorConfig struct {
	Port            int      `yaml:"port,omitempty"` // default 9000
	User            string   `yaml:"user,omitempty"` // default admin
	Password        string   `yaml:"password"`       // use ${VAR}; only its hash reaches the server
	Allow           []string `yaml:"allow,omitempty"`
	Language        string   `yaml:"language,omitempty"`        // en | es
	Vulnerabilities *bool    `yaml:"vulnerabilities,omitempty"` // default true: asks osv.dev about the installed packages
	Manage          bool     `yaml:"manage,omitempty"`          // services, updates, installs, reboot and the projects' files
}

// ProvisionSSHConfig overrides the environment's SSH settings for the admin (root)
// connection used to install services. Empty fields inherit from ssh.
type ProvisionSSHConfig struct {
	User    string `yaml:"user,omitempty"`
	KeyPath string `yaml:"key_path,omitempty"`
	Port    int    `yaml:"port,omitempty"`
}

// ProvisionSSH returns the SSH config of the admin connection: ssh with provision.ssh on top.
func (e *Environment) ProvisionSSH() SSHConfig {
	c := e.SSH
	if p := e.Provision.SSH; p.User != "" {
		c.User = p.User
	}
	if p := e.Provision.SSH; p.KeyPath != "" {
		c.KeyPath = p.KeyPath
	}
	if p := e.Provision.SSH; p.Port != 0 {
		c.Port = p.Port
	}
	// root sessions carry the DB password: never over an unverified host key
	c.StrictHostKey = true
	return c
}

// SSHConfig holds SSH connection details
type SSHConfig struct {
	Host           string `yaml:"host"`
	User           string `yaml:"user"`
	KeyPath        string `yaml:"key_path"`
	Port           int    `yaml:"port"`             // Default: 22
	KnownHostsFile string `yaml:"known_hosts_file"` // Optional: path to known_hosts file
	UseSSHAgent    bool   `yaml:"use_ssh_agent"`    // Optional: use SSH agent for authentication
	// LegacyAlgorithms enables SHA1 key exchanges, CBC ciphers and ssh-rsa/dss host keys
	// for old servers (OpenSSH < 7, e.g. RHEL/CentOS 5). Insecure: use only when required.
	LegacyAlgorithms bool `yaml:"legacy_algorithms"`
	// StrictHostKey refuses to connect when the host key can't be checked against
	// known_hosts (missing/unreadable file). Default false: connect with a warning.
	StrictHostKey bool `yaml:"strict_host_key"`
}

// BuildsConfig holds build configuration for each language
type BuildsConfig struct {
	PHP      PHPBuildConfig      `yaml:"php"`
	Go       GoBuildConfig       `yaml:"go"`
	Frontend FrontendBuildConfig `yaml:"frontend"`
	Python   PythonBuildConfig   `yaml:"python"`
}

// PHPBuildConfig holds PHP build settings
type PHPBuildConfig struct {
	Enabled         bool     `yaml:"enabled"`
	ProjectRoot     string   `yaml:"root"` // Subdirectory for composer.json
	ComposerCommand string   `yaml:"composer_command"`
	ReusablePaths   []string `yaml:"reusable_paths"` // Paths to recover from previous release (e.g. vendor)
}

// GoBuildConfig holds Go build settings
type GoBuildConfig struct {
	Enabled     bool   `yaml:"enabled"`
	ProjectRoot string `yaml:"root"`        // Subdirectory for go.mod
	DeployPath  string `yaml:"deploy_path"` // Relative path inside release for compiled binary (default: bin)
	TargetOS    string `yaml:"target_os"`
	TargetArch  string `yaml:"target_arch"`
	BinaryName  string `yaml:"binary_name"`
	BuildFlags  string `yaml:"build_flags"` // Optional additional flags
	CGO         bool   `yaml:"cgo"`         // Build with CGO_ENABLED=1 (default: 0, static binary)
}

// FrontendBuildConfig holds frontend build settings
type FrontendBuildConfig struct {
	Enabled           bool     `yaml:"enabled"`
	ProjectRoot       string   `yaml:"root"`            // Subdirectory for package.json
	CompileCommand    string   `yaml:"compile_command"` // {file} placeholder
	NPMCommand        string   `yaml:"npm_command"`
	CleanupDevDeps    bool     `yaml:"cleanup_dev_deps"`   // Remove dev deps after build
	ProductionCommand string   `yaml:"production_command"` // Command for production-only install
	ReusablePaths     []string `yaml:"reusable_paths"`     // Paths to recover from previous release (e.g. node_modules, dist)
	// ServerInstall installs node_modules on the server (e.g. "npm ci --omit=dev") instead
	// of shipping the local ones: native modules (sharp, bcrypt…) built on Windows/macOS
	// don't run on Linux. Reused from the previous release when the lockfile didn't change.
	ServerInstall string `yaml:"server_install"`
}

// PythonBuildConfig holds Python build settings
type PythonBuildConfig struct {
	Enabled          bool   `yaml:"enabled"`
	ProjectRoot      string `yaml:"root"`              // Subdirectory for Python project (within artifact)
	SourcePath       string `yaml:"source_path"`       // Local source path (default: repo root)
	DeployPath       string `yaml:"deploy_path"`       // Remote deployment path (overrides environment remote_path)
	PythonCommand    string `yaml:"python_command"`    // Default: python3
	PackageManager   string `yaml:"package_manager"`   // pip (default), poetry, pipenv
	RequirementsFile string `yaml:"requirements_file"` // Default: requirements.txt
	VenvPath         string `yaml:"venv_path"`         // Default: .venv

	// Web Server Configuration
	WebServer    bool   `yaml:"web_server"`    // Enable web server mode
	WebFramework string `yaml:"web_framework"` // django, flask, fastapi, uvicorn, gunicorn
	WebPort      int    `yaml:"web_port"`      // Port for web server (default: 8000)
	WebHost      string `yaml:"web_host"`      // Host for web server (default: 0.0.0.0)
	WebWorkers   int    `yaml:"web_workers"`   // Number of workers (for gunicorn)
	WebThreads   int    `yaml:"web_threads"`   // Threads per worker (for uvicorn)

	// Server Management (systemd, etc)
	RunCommand  string `yaml:"run_command"`  // Custom run command (e.g., "python manage.py runserver")
	StopCommand string `yaml:"stop_command"` // Custom stop command
	ServiceName string `yaml:"service_name"` // systemd service name

	// Binary Build (PyInstaller)
	BuildBinary          bool   `yaml:"build_binary"`           // Use PyInstaller for standalone binary
	EntryPoint           string `yaml:"entry_point"`            // e.g. main.py (required if build_binary: true)
	BinaryName           string `yaml:"binary_name"`            // Output binary name
	ExtraPyinstallerArgs string `yaml:"extra_pyinstaller_args"` // Extra flags for PyInstaller

	// WebSocket Support
	WebSocket      bool   `yaml:"websocket"`        // Enable WebSocket support
	WSProtocol     string `yaml:"ws_protocol"`      // websocket, socket.io, channels
	WSChannelLayer string `yaml:"ws_channel_layer"` // Django channels layer

	// Dependency Management
	InstallDevDeps bool   `yaml:"install_dev_deps"` // Install dev dependencies
	UseCache       bool   `yaml:"use_cache"`        // Use pip cache
	PyPIMirror     string `yaml:"pypi_mirror"`      // Custom PyPI mirror

	// PyTorch specific
	TorchIndex string `yaml:"torch_index"` // PyTorch index URL (e.g., https://download.pytorch.org/whl/cpu)

	// Extra options
	ExtraRequirements []string `yaml:"extra_requirements"` // Extra requirements files to install

	ReusablePaths []string `yaml:"reusable_paths"` // Paths to recover from previous release (e.g. .venv, __pycache__)
}

// Load reads and parses deploy.yml
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	// Interpolate environment variables
	for _, name := range unsetBareVars(string(data)) {
		fmt.Printf("[WARN] %s: $%s is not set here, so it becomes empty. For a variable of the server's shell write $$%s\n", path, name, name)
	}
	content := interpolateEnvVars(string(data))

	var cfg Config
	if err := yaml.Unmarshal([]byte(content), &cfg); err != nil {
		if strings.Contains(err.Error(), "into config.Environment") {
			// A key indented one level too little becomes a sibling "environment"
			return nil, verserrors.New(verserrors.CodeConfigInvalid, "Failed to parse YAML: environment keys are mis-indented",
				"An environment setting is probably indented at the same level as the environment name. Indent every key of an environment (ssh, remote_path, builds, hooks, ...) one level deeper than its name.", err)
		}
		return nil, fmt.Errorf("failed to parse YAML: %w", err)
	}

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("config validation failed: %w", err)
	}

	return &cfg, nil
}

// Validate performs validation on the configuration
func (c *Config) Validate() error {
	if c.Project == "" {
		return verserrors.New(verserrors.CodeConfigInvalid, "Project name is missing in config", "Add 'project: \"your-project-name\"' at the top of your deploy.yml", nil)
	}

	if len(c.Environments) == 0 {
		return fmt.Errorf("at least one environment must be defined")
	}

	// These names end up in root scripts, unit files and sudoers on the server.
	if strings.ContainsAny(c.Project, "'\"`$\\") || hasControl(c.Project) {
		return fmt.Errorf("project %q has quotes, $, backslashes or control characters", c.Project)
	}
	for envName := range c.Environments {
		if !envKeyRe.MatchString(envName) {
			return fmt.Errorf("environment name %q is invalid (use letters, digits, '-', '_', '.')", envName)
		}
		env := c.Environments[envName]
		if err := env.Validate(envName); err != nil {
			return err
		}
		c.Environments[envName] = env
	}

	return nil
}

// Validate validates a single environment configuration
func (e *Environment) Validate(envName string) error {
	if err := e.Notifications.Email.Validate(); err != nil {
		return fmt.Errorf("environment %s: %w", envName, err)
	}
	if _, err := path.Match(e.DeployTags, ""); err != nil {
		return verserrors.New(verserrors.CodeConfigInvalid, fmt.Sprintf("Environment %s: invalid deploy_tags pattern %q", envName, e.DeployTags), "Use a glob such as \"v*\" or \"release-*\".", err)
	}
	if e.Local {
		if e.LocalPath == "" {
			return verserrors.New(verserrors.CodeLocalPathInvalid, fmt.Sprintf("Environment %s: local_path is required when local is true", envName), "Add 'local_path: \"./dist/my-app\"' to your configuration.", nil)
		}
		if len(e.SharedPaths) > 0 || len(e.PreservedPaths) > 0 || len(e.PreDeployServer) > 0 {
			fmt.Printf("[WARN] environment %s: shared_paths/preserved_paths/pre_deploy_server have no effect in local mode (full replace, no release history)\n", envName)
		}
	} else {
		// SSH validation
		if e.SSH.Host == "" {
			return verserrors.New(verserrors.CodeConfigInvalid, fmt.Sprintf("Environment %s: ssh.host is required", envName), "Add 'ssh.host: \"1.2.3.4\"' to your configuration, or set 'local: true' for a local deploy.", nil)
		}
		if e.SSH.User == "" {
			return verserrors.New(verserrors.CodeConfigInvalid, fmt.Sprintf("Environment %s: ssh.user is required", envName), "Add 'ssh.user: \"deploy\"' to your configuration.", nil)
		}
		if e.SSH.KeyPath == "" {
			return verserrors.New(verserrors.CodeConfigInvalid, fmt.Sprintf("Environment %s: ssh.key_path is required", envName), "Add 'ssh.key_path: \"~/.ssh/id_rsa\"' to your configuration.", nil)
		}

		// Expand home directory in key path
		if strings.HasPrefix(e.SSH.KeyPath, "~/") {
			home, err := os.UserHomeDir()
			if err != nil {
				return fmt.Errorf("environment %s: failed to expand home directory: %w", envName, err)
			}
			e.SSH.KeyPath = filepath.Join(home, e.SSH.KeyPath[2:])
		}
		if strings.HasPrefix(e.SSH.KnownHostsFile, "~/") {
			home, err := os.UserHomeDir()
			if err != nil {
				return fmt.Errorf("environment %s: failed to expand home directory: %w", envName, err)
			}
			e.SSH.KnownHostsFile = filepath.Join(home, e.SSH.KnownHostsFile[2:])
		}

		// Validate SSH key exists
		if _, err := os.Stat(e.SSH.KeyPath); os.IsNotExist(err) {
			return verserrors.New(verserrors.CodeConfigInvalid, fmt.Sprintf("Environment %s: ssh key not found: %s", envName, e.SSH.KeyPath), "Check that ssh.key_path points to an existing private key file.", nil)
		}

		// Validate SSH key permissions (should be 0600 or stricter)
		info, err := os.Stat(e.SSH.KeyPath)
		if err != nil {
			return fmt.Errorf("environment %s: failed to stat ssh key: %w", envName, err)
		}
		mode := info.Mode().Perm()
		if runtime.GOOS != "windows" && mode&0077 != 0 {
			return verserrors.New(verserrors.CodeConfigInvalid, fmt.Sprintf("Environment %s: SSH key has insecure permissions (%o)", envName, mode), "Run 'chmod 600 "+e.SSH.KeyPath+"' to fix this.", nil)
		}

		// Default SSH port
		if e.SSH.Port == 0 {
			e.SSH.Port = 22
		}

		if hasControl(e.RemotePath) {
			return fmt.Errorf("environment %s: remote_path has control characters", envName)
		}
		// shared/preserved paths are rm -rf'd inside the release: they must stay in it
		for _, p := range append(append([]string{}, e.SharedPaths...), e.PreservedPaths...) {
			if err := checkReleaseRelPath(p); err != nil {
				return fmt.Errorf("environment %s: shared_paths/preserved_paths entry %q: %w", envName, p, err)
			}
		}

		// Remote path validation
		if e.RemotePath == "" {
			return verserrors.New(verserrors.CodeConfigInvalid, fmt.Sprintf("Environment %s: remote_path is required", envName), "Add 'remote_path: \"/path/to/app\"' to your configuration.", nil)
		}

		if !strings.HasPrefix(e.RemotePath, "/") && !strings.Contains(e.RemotePath, ":") {
			// Very basic check for absolute path (Unix or Windows-style remote)
			return verserrors.New(verserrors.CodeConfigInvalid, fmt.Sprintf("Environment %s: remote_path must be an absolute path", envName), "Ensure 'remote_path' starts with / (for Linux) or a drive letter (for Windows).", nil)
		}
	}

	// Hook system migration: handle deprecated hook_execution_mode
	hasNewHooks := len(e.PreDeployLocal) > 0 || len(e.PreDeployServer) > 0
	if e.HookExecutionMode != "" && hasNewHooks {
		return fmt.Errorf("environment %s: cannot use hook_execution_mode together with pre_deploy_local/pre_deploy_server; remove hook_execution_mode", envName)
	}
	if e.HookExecutionMode == "before_switch" && !hasNewHooks {
		// Migrate: move PostDeploy to PreDeployServer
		fmt.Printf("[WARN] environment %s: hook_execution_mode 'before_switch' is deprecated. Migrating post_deploy to pre_deploy_server.\n", envName)
		e.PreDeployServer = e.PostDeploy
		e.PostDeploy = nil
		e.HookExecutionMode = ""
	} else if e.HookExecutionMode == "after_switch" && !hasNewHooks {
		fmt.Printf("[WARN] environment %s: hook_execution_mode is deprecated. Remove it and use post_deploy directly.\n", envName)
		e.HookExecutionMode = ""
	} else if e.HookExecutionMode != "" && e.HookExecutionMode != "after_switch" && e.HookExecutionMode != "before_switch" {
		return fmt.Errorf("environment %s: hook_execution_mode must be 'after_switch' or 'before_switch'", envName)
	} else {
		e.HookExecutionMode = ""
	}

	// At least one build type must be enabled
	if !e.Builds.PHP.Enabled && !e.Builds.Go.Enabled && !e.Builds.Frontend.Enabled && !e.Builds.Python.Enabled {
		return fmt.Errorf("environment %s: at least one build type must be enabled", envName)
	}

	// Validate PHP config
	if e.Builds.PHP.Enabled {
		if e.Builds.PHP.ComposerCommand == "" {
			e.Builds.PHP.ComposerCommand = "composer install --no-dev --optimize-autoloader --classmap-authoritative"
		}
	}

	// Validate Go config
	if e.Builds.Go.Enabled {
		if e.Builds.Go.DeployPath == "" {
			e.Builds.Go.DeployPath = "bin"
		}
		e.Builds.Go.DeployPath = filepath.ToSlash(filepath.Clean(e.Builds.Go.DeployPath))
		if e.Builds.Go.DeployPath == "." {
			e.Builds.Go.DeployPath = "bin"
		}
		if strings.HasPrefix(e.Builds.Go.DeployPath, "/") || e.Builds.Go.DeployPath == ".." || strings.HasPrefix(e.Builds.Go.DeployPath, "../") {
			return fmt.Errorf("environment %s: go.deploy_path must be a relative path inside the release", envName)
		}
		if e.Builds.Go.TargetOS == "" {
			return fmt.Errorf("environment %s: go.target_os is required when go builds are enabled", envName)
		}
		if e.Builds.Go.TargetArch == "" {
			return fmt.Errorf("environment %s: go.target_arch is required when go builds are enabled", envName)
		}
		if e.Builds.Go.BinaryName == "" {
			return fmt.Errorf("environment %s: go.binary_name is required when go builds are enabled", envName)
		}
		// it goes into the build command line and service unit paths
		if !serviceNameRe.MatchString(e.Builds.Go.BinaryName) {
			return fmt.Errorf("environment %s: go.binary_name %q must be a file name of letters, digits, '-', '_', '.'", envName, e.Builds.Go.BinaryName)
		}
		if strings.ContainsAny(e.Builds.Go.DeployPath, "\"'`$\\") || hasControl(e.Builds.Go.DeployPath) {
			return fmt.Errorf("environment %s: go.deploy_path has quotes, $ or backslashes", envName)
		}
	}

	// Validate Frontend config
	if e.Builds.Frontend.Enabled {
		if e.Builds.Frontend.CompileCommand == "" {
			return fmt.Errorf("environment %s: frontend.compile_command is required when frontend builds are enabled", envName)
		}
		if e.Builds.Frontend.NPMCommand == "" {
			e.Builds.Frontend.NPMCommand = "npm ci --only=production"
		}
		// Set default production command if cleanup is enabled
		if e.Builds.Frontend.CleanupDevDeps && e.Builds.Frontend.ProductionCommand == "" {
			e.Builds.Frontend.ProductionCommand = "pnpm install --production"
		}
	}

	// Validate Python config
	if e.Builds.Python.Enabled {
		if e.Builds.Python.PythonCommand == "" {
			e.Builds.Python.PythonCommand = "python3"
		}
		if e.Builds.Python.PackageManager == "" {
			e.Builds.Python.PackageManager = "pip"
		}
		if e.Builds.Python.RequirementsFile == "" {
			e.Builds.Python.RequirementsFile = "requirements.txt"
		}
		if e.Builds.Python.VenvPath == "" {
			e.Builds.Python.VenvPath = ".venv"
		}
		if len(e.Builds.Python.ReusablePaths) == 0 && e.Builds.Python.VenvPath != "" {
			e.Builds.Python.ReusablePaths = []string{e.Builds.Python.VenvPath}
		}
		// Web server defaults
		if e.Builds.Python.WebServer {
			if e.Builds.Python.WebPort == 0 {
				e.Builds.Python.WebPort = 8000
			}
			if e.Builds.Python.WebHost == "" {
				e.Builds.Python.WebHost = "0.0.0.0"
			}
			if e.Builds.Python.WebFramework == "" {
				e.Builds.Python.WebFramework = "auto"
			}
		}
		if e.Builds.Python.BuildBinary {
			if e.Builds.Python.EntryPoint == "" {
				return fmt.Errorf("environment %s: python.entry_point is required when build_binary is enabled", envName)
			}
			if e.Builds.Python.BinaryName == "" {
				return fmt.Errorf("environment %s: python.binary_name is required when build_binary is enabled", envName)
			}
		}
	}

	if err := e.validateServices(envName); err != nil {
		return err
	}

	switch e.Provision.WebServer {
	case "", "apache", "nginx":
	default:
		return fmt.Errorf("environment %s: provision.web_server must be 'apache' or 'nginx'", envName)
	}
	switch e.Provision.Database {
	case "", "none", "postgres", "mariadb":
	default:
		return fmt.Errorf("environment %s: provision.database must be 'postgres', 'mariadb' or 'none'", envName)
	}
	if strings.HasPrefix(e.Provision.SSH.KeyPath, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			e.Provision.SSH.KeyPath = filepath.Join(home, e.Provision.SSH.KeyPath[2:])
		}
	}

	if e.ReleasesToKeep <= 0 {
		e.ReleasesToKeep = 5
	}
	if e.UploadWorkers <= 0 {
		e.UploadWorkers = 4
	}
	if e.ChunkSizeMB <= 0 {
		e.ChunkSizeMB = 10
	}

	// Default ignored paths
	if len(e.Ignored) == 0 {
		e.Ignored = []string{".git", "tests", "node_modules/.cache", "vendor/bin"}
	}

	return nil
}

var (
	serviceNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@-]*$`)
	unixUserRe    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)
	envNameRe     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	envKeyRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
)

// validateServices migrates the deprecated python.service_name and checks services.
func (e *Environment) validateServices(envName string) error {
	py := &e.Builds.Python
	if py.Enabled && py.ServiceName != "" {
		fmt.Printf("[WARN] environment %s: python.service_name is deprecated. Migrating it to services (see 'services' in the docs).\n", envName)
		found := false
		for _, s := range e.Services {
			found = found || s.Name == py.ServiceName
		}
		if !found {
			e.Services = append(e.Services, ServiceConfig{Name: py.ServiceName})
		}
		py.ServiceName = ""
	}
	if len(e.Services) == 0 {
		return nil
	}
	if e.Local {
		return fmt.Errorf("environment %s: services are not supported in local mode (there is no server to run them)", envName)
	}

	seen := map[string]bool{}
	for i := range e.Services {
		s := &e.Services[i]
		if !serviceNameRe.MatchString(s.Name) {
			return fmt.Errorf("environment %s: services[%d].name %q is invalid (use letters, digits, '-', '_', '.', '@')", envName, i, s.Name)
		}
		if seen[s.Name] {
			return fmt.Errorf("environment %s: service %q is defined twice", envName, s.Name)
		}
		seen[s.Name] = true
		if s.User == "" {
			s.User = e.SSH.User
		}
		if !unixUserRe.MatchString(s.User) {
			return fmt.Errorf("environment %s: service %s: invalid user %q", envName, s.Name, s.User)
		}
		// the deploy user writes the code and wrapper the service runs: as root, that
		// would let it run anything as root
		if s.User == "root" && e.SSH.User != "root" {
			return fmt.Errorf("environment %s: service %s runs as root but deploys as %s, which would let %s run anything as root: run it as %s (put the web server in front for ports below 1024)", envName, s.Name, e.SSH.User, e.SSH.User, e.SSH.User)
		}
		for k := range s.Environment {
			if !envNameRe.MatchString(k) {
				return fmt.Errorf("environment %s: service %s: invalid environment variable name %q", envName, s.Name, k)
			}
		}
		for _, p := range []string{s.WorkingDir, s.EnvFile} {
			if strings.HasPrefix(p, "/") || p == ".." || strings.HasPrefix(filepath.ToSlash(p), "../") {
				return fmt.Errorf("environment %s: service %s: working_dir and env_file must be relative paths (got %q)", envName, s.Name, p)
			}
		}
		if err := s.validateResources(); err != nil {
			return fmt.Errorf("environment %s: service %s: %w", envName, s.Name, err)
		}
		if s.StartWait <= 0 {
			s.StartWait = 3
		}
		if s.StopTimeout <= 0 {
			s.StopTimeout = 30
		}
		if s.Exec == "" {
			if _, err := e.DefaultServiceExec("current"); err != nil {
				return fmt.Errorf("environment %s: service %s: %w", envName, s.Name, err)
			}
		}
	}
	return nil
}

var (
	cpuQuotaRe  = regexp.MustCompile(`^[1-9][0-9]*%$`)
	memoryMaxRe = regexp.MustCompile(`^[1-9][0-9]*[KMGT]?$`)
)

// validateResources checks the limits: they end up in a unit file root installs.
func (s *ServiceConfig) validateResources() error {
	for _, c := range s.Capabilities {
		if c != "CAP_NET_BIND_SERVICE" {
			return fmt.Errorf("capability %q is not allowed (only CAP_NET_BIND_SERVICE)", c)
		}
	}
	switch {
	case s.Nice < 0 || s.Nice > 19:
		return fmt.Errorf("nice must be 0-19 (got %d)", s.Nice)
	case s.IOClass != "" && s.IOClass != "best-effort" && s.IOClass != "idle":
		return fmt.Errorf("io_class must be best-effort or idle (got %q)", s.IOClass)
	case s.CPUQuota != "" && !cpuQuotaRe.MatchString(s.CPUQuota):
		return fmt.Errorf("cpu_quota must look like 200%% (got %q)", s.CPUQuota)
	case s.MemoryMax != "" && !memoryMaxRe.MatchString(s.MemoryMax):
		return fmt.Errorf("memory_max must look like 2G (got %q)", s.MemoryMax)
	case s.CPUWeight != 0 && (s.CPUWeight < 1 || s.CPUWeight > 10000):
		return fmt.Errorf("cpu_weight must be 1-10000 (got %d)", s.CPUWeight)
	case s.OpenFiles != 0 && (s.OpenFiles < 1024 || s.OpenFiles > 1048576):
		return fmt.Errorf("open_files must be 1024-1048576 (got %d)", s.OpenFiles)
	}
	return nil
}

// DefaultServiceExec is the command a service runs when it sets no exec, with paths
// under current (<remote_path>/current): the Go binary, or the Python binary /
// run_server.sh / entry point. It fails when that's ambiguous (go and python both
// enabled) or undefined.
func (e *Environment) DefaultServiceExec(current string) (string, error) {
	g, py := e.Builds.Go, e.Builds.Python
	pyExec := ""
	if py.Enabled {
		root := current + "/" + filepath.ToSlash(filepath.Join("app", py.ProjectRoot))
		switch {
		case py.BuildBinary:
			pyExec = root + "/" + py.BinaryName
		case py.WebServer:
			pyExec = "/bin/sh " + root + "/run_server.sh"
		case py.EntryPoint != "":
			pyExec = root + "/" + filepath.ToSlash(py.VenvPath) + "/bin/python " + py.EntryPoint
		}
	}
	switch {
	case g.Enabled && pyExec != "":
		return "", fmt.Errorf("both go and python builds are enabled: set exec to say which one to run")
	case g.Enabled:
		return current + "/" + filepath.ToSlash(filepath.Join(g.DeployPath, g.BinaryName)), nil
	case pyExec != "":
		return pyExec, nil
	}
	return "", fmt.Errorf("exec is required (no go build, and no python web_server, build_binary or entry_point to derive it from)")
}

// GetEnvironment retrieves a specific environment configuration
func (c *Config) GetEnvironment(name string) (*Environment, error) {
	env, ok := c.Environments[name]
	if !ok {
		return nil, fmt.Errorf("environment '%s' not found in configuration", name)
	}
	return &env, nil
}

// HealthCheckConfig defines an HTTP health check to verify the app is working after deploy
type HealthCheckConfig struct {
	URL            string `yaml:"url"`             // URL to check (e.g. https://myapp.com/health)
	Command        string `yaml:"command"`         // Remote command run in the new release's app dir; exit 0 = healthy
	ExpectedStatus int    `yaml:"expected_status"` // Expected HTTP status code (default: 200)
	Timeout        int    `yaml:"timeout"`         // Request timeout in seconds (default: 10)
	Retries        int    `yaml:"retries"`         // Number of retries before failing (default: 3)
	RetryDelay     int    `yaml:"retry_delay"`     // Delay between retries in seconds (default: 2)
}

// NotificationConfig defines webhook notifications for deploy events
type NotificationConfig struct {
	WebhookURL string `yaml:"webhook_url"` // URL to POST deploy events to
	OnSuccess  bool   `yaml:"on_success"`  // Send notification on successful deploy
	OnFailure  bool   `yaml:"on_failure"`  // Send notification on failed deploy (and "recovered" on the next success)
	ChatID     string `yaml:"chat_id"`     // Telegram chat, with webhook_url https://api.telegram.org/bot<token>/sendMessage

	Email *EmailConfig `yaml:"email"` // the same messages by mail
}

// EmailConfig is an SMTP account that sends the notifications.
type EmailConfig struct {
	To       []string `yaml:"to"`
	From     string   `yaml:"from"` // default: user
	Host     string   `yaml:"host"`
	Port     int      `yaml:"port"` // default 587 (STARTTLS); 465 is TLS from the start
	User     string   `yaml:"user"`
	Password string   `yaml:"password"` // use ${VAR}
}

// Validate checks the account; the addresses end up in the message's headers.
func (e *EmailConfig) Validate() error {
	if e == nil {
		return nil
	}
	if e.From == "" {
		e.From = e.User
	}
	if e.Port == 0 {
		e.Port = 587
	}
	if e.Host == "" || len(e.To) == 0 {
		return fmt.Errorf("notifications.email needs host and to")
	}
	if e.Port < 1 || e.Port > 65535 {
		return fmt.Errorf("notifications.email.port must be 1-65535 (got %d)", e.Port)
	}
	for _, a := range append([]string{e.From}, e.To...) {
		if _, err := mail.ParseAddress(a); err != nil {
			return fmt.Errorf("notifications.email: %q is not an address", a)
		}
	}
	return nil
}

// HookConfig represents a single post-deploy hook, which can be a simple string or a parallel block
type HookConfig struct {
	Command  string
	Parallel []string
}

// UnmarshalYAML implements custom unmarshalling for HookConfig
func (h *HookConfig) UnmarshalYAML(value *yaml.Node) error {
	// Try unmarshalling as a simple string first
	var cmd string
	if err := value.Decode(&cmd); err == nil {
		h.Command = cmd
		return nil
	}

	// Otherwise, it must be a map with a "parallel" key
	var parallelMap struct {
		Parallel []string `yaml:"parallel"`
	}
	if err := value.Decode(&parallelMap); err != nil {
		return fmt.Errorf("hook must be a string or a map with a 'parallel' key")
	}

	h.Parallel = parallelMap.Parallel
	return nil
}

// envVarRef matches $$ (escaped $), ${NAME} and $NAME. Anything else after a $
// ($1, $@, $?, ${1} ...) is left as is, so shell syntax in hooks survives.
var envVarRef = regexp.MustCompile(`\$\$|\$\{([A-Za-z_][A-Za-z0-9_]*)\}|\$([A-Za-z_][A-Za-z0-9_]*)`)

// interpolateEnvVars replaces ${VAR} or $VAR with environment variable values
// (empty when unset) and $$ with a literal $.
func interpolateEnvVars(content string) string {
	return envVarRef.ReplaceAllStringFunc(content, func(m string) string {
		if m == "$$" {
			return "$"
		}
		return os.Getenv(strings.Trim(m, "${}"))
	})
}

// unsetBareVars lists the unset $NAME (no braces) outside comments: almost always a
// variable meant for the server's shell ($HOME, php -r '$x'), which needs $$NAME.
func unsetBareVars(content string) []string {
	var out []string
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		for _, m := range envVarRef.FindAllStringSubmatch(line, -1) {
			if name := m[2]; name != "" && !slices.Contains(out, name) {
				if _, ok := os.LookupEnv(name); !ok {
					out = append(out, name)
				}
			}
		}
	}
	return out
}

func hasControl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0
}

// checkReleaseRelPath accepts a path relative to the release's app dir that stays
// inside it (not the app dir itself).
func checkReleaseRelPath(p string) error {
	c := filepath.ToSlash(filepath.Clean(p))
	switch {
	case p == "" || hasControl(p):
		return fmt.Errorf("must be a non-empty path")
	case strings.HasPrefix(c, "/") || filepath.IsAbs(p):
		return fmt.Errorf("must be relative to the app dir")
	case c == "." || c == ".." || strings.HasPrefix(c, "../"):
		return fmt.Errorf("must be inside the app dir")
	}
	return nil
}
