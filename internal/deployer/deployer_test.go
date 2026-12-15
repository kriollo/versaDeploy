package deployer

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/user/versaDeploy/internal/config"
	"github.com/user/versaDeploy/internal/logger"
)

func TestNewDeployer(t *testing.T) {
	cfg := &config.Config{
		Project: "test-project",
		Environments: map[string]config.Environment{
			"prod": {
				RemotePath: "/var/www",
			},
		},
	}
	log, _ := logger.NewLogger("", false, false)

	// Valid environment
	d, err := NewDeployer(cfg, "prod", "repo/path", false, false, false, false, log)
	if err != nil {
		t.Fatalf("NewDeployer failed: %v", err)
	}
	if d.envName != "prod" {
		t.Errorf("expected prod, got %s", d.envName)
	}

	// Invalid environment
	_, err = NewDeployer(cfg, "staging", "repo/path", false, false, false, false, log)
	if err == nil {
		t.Error("expected error for invalid environment")
	}
}

func TestDeployer_ValidateLocalTools(t *testing.T) {
	log, _ := logger.NewLogger("", false, false)
	cfg := &config.Config{
		Project: "test",
		Environments: map[string]config.Environment{
			"prod": {
				RemotePath: "/var/www",
				Builds: config.BuildsConfig{
					PHP: config.PHPBuildConfig{Enabled: false},
				},
			},
		},
	}

	d, _ := NewDeployer(cfg, "prod", ".", false, false, false, false, log)

	err := d.validateLocalTools()
	t.Logf("validateLocalTools returned: %v", err)
}

func TestDeployer_CalculateDirectorySize(t *testing.T) {
	tmpDir := t.TempDir()
	os.WriteFile(filepath.Join(tmpDir, "f1.txt"), []byte("123"), 0644)
	os.MkdirAll(filepath.Join(tmpDir, "sub"), 0775)
	os.WriteFile(filepath.Join(tmpDir, "sub/f2.txt"), []byte("45"), 0644)

	d := &Deployer{}
	size, err := d.calculateDirectorySize(tmpDir)
	if err != nil {
		t.Fatalf("calculateDirectorySize failed: %v", err)
	}

	if size != 5 { // 3 + 2 bytes
		t.Errorf("expected 5, got %d", size)
	}
}

func TestDeployer_ValidateLocalTools_Go(t *testing.T) {
	log, _ := logger.NewLogger("", false, false)
	cfg := &config.Config{
		Project: "test",
		Environments: map[string]config.Environment{
			"prod": {
				RemotePath: "/var/www",
				Builds: config.BuildsConfig{
					Go: config.GoBuildConfig{Enabled: true, TargetOS: "linux", TargetArch: "amd64", BinaryName: "app"},
				},
			},
		},
	}

	d, _ := NewDeployer(cfg, "prod", ".", false, false, false, false, log)
	err := d.validateLocalTools()
	// Should at least check for 'go'
	t.Logf("validateLocalTools (Go) returned: %v", err)
}

func TestDeployer_ValidateLocalTools_Frontend(t *testing.T) {
	log, _ := logger.NewLogger("", false, false)
	cfg := &config.Config{
		Project: "test",
		Environments: map[string]config.Environment{
			"prod": {
				RemotePath: "/var/www",
				Builds: config.BuildsConfig{
					Frontend: config.FrontendBuildConfig{Enabled: true, CompileCommand: "npm run {file}"},
				},
			},
		},
	}

	d, _ := NewDeployer(cfg, "prod", ".", false, false, false, false, log)
	err := d.validateLocalTools()
	t.Logf("validateLocalTools (Frontend) returned: %v", err)
}
func TestDeployer_SkipDirtyCheck(t *testing.T) {
	log, _ := logger.NewLogger("", false, false)
	cfg := &config.Config{
		Project: "test",
		Environments: map[string]config.Environment{
			"prod": {
				RemotePath: "/var/www",
			},
		},
	}

	// Case 1: skipDirtyCheck = false (default)
	d1, _ := NewDeployer(cfg, "prod", ".", false, false, false, false, log)
	if d1.skipDirtyCheck {
		t.Error("expected skipDirtyCheck to be false by default")
	}

	// Case 2: skipDirtyCheck = true
	d2, _ := NewDeployer(cfg, "prod", ".", false, false, false, true, log)
	if !d2.skipDirtyCheck {
		t.Error("expected skipDirtyCheck to be true when requested")
	}
}

func TestDeployer_SendNotification_Success(t *testing.T) {
	var received map[string]interface{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("expected application/json, got %s", ct)
		}
		json.NewDecoder(r.Body).Decode(&received)
		w.WriteHeader(200)
	}))
	defer ts.Close()

	log, _ := logger.NewLogger("", false, false)
	cfg := &config.Config{
		Project: "test-project",
		Environments: map[string]config.Environment{
			"prod": {
				RemotePath: "/var/www",
				Notifications: config.NotificationConfig{
					WebhookURL: ts.URL,
					OnSuccess:  true,
					OnFailure:  true,
				},
			},
		},
	}

	d, _ := NewDeployer(cfg, "prod", ".", false, false, false, false, log)

	// Test success notification
	d.sendNotification("20260326-120000", "abc123", nil, 30*time.Second)

	if received == nil {
		t.Fatal("expected notification to be sent")
	}
	if received["status"] != "success" {
		t.Errorf("expected status=success, got %v", received["status"])
	}
	if received["project"] != "test-project" {
		t.Errorf("expected project=test-project, got %v", received["project"])
	}
	if received["release"] != "20260326-120000" {
		t.Errorf("expected release=20260326-120000, got %v", received["release"])
	}
}

func TestDeployer_SendNotification_Failure(t *testing.T) {
	var received map[string]interface{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&received)
		w.WriteHeader(200)
	}))
	defer ts.Close()

	log, _ := logger.NewLogger("", false, false)
	cfg := &config.Config{
		Project: "test-project",
		Environments: map[string]config.Environment{
			"prod": {
				RemotePath: "/var/www",
				Notifications: config.NotificationConfig{
					WebhookURL: ts.URL,
					OnSuccess:  true,
					OnFailure:  true,
				},
			},
		},
	}

	d, _ := NewDeployer(cfg, "prod", ".", false, false, false, false, log)
	d.sendNotification("20260326-120000", "abc123", fmt.Errorf("build failed"), 10*time.Second)

	if received == nil {
		t.Fatal("expected failure notification to be sent")
	}
	if received["status"] != "failure" {
		t.Errorf("expected status=failure, got %v", received["status"])
	}
	if received["error"] != "build failed" {
		t.Errorf("expected error='build failed', got %v", received["error"])
	}
}

func TestDeployer_SendNotification_NoWebhook(t *testing.T) {
	log, _ := logger.NewLogger("", false, false)
	cfg := &config.Config{
		Project: "test",
		Environments: map[string]config.Environment{
			"prod": {RemotePath: "/var/www"},
		},
	}

	d, _ := NewDeployer(cfg, "prod", ".", false, false, false, false, log)
	// Should not panic when no webhook is configured
	d.sendNotification("v1", "abc", nil, time.Second)
}

func TestDeployer_SendNotification_OnSuccessDisabled(t *testing.T) {
	called := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(200)
	}))
	defer ts.Close()

	log, _ := logger.NewLogger("", false, false)
	cfg := &config.Config{
		Project: "test",
		Environments: map[string]config.Environment{
			"prod": {
				RemotePath: "/var/www",
				Notifications: config.NotificationConfig{
					WebhookURL: ts.URL,
					OnSuccess:  false,
					OnFailure:  true,
				},
			},
		},
	}

	d, _ := NewDeployer(cfg, "prod", ".", false, false, false, false, log)
	d.sendNotification("v1", "abc", nil, time.Second)

	if called {
		t.Error("notification should NOT be sent when on_success=false and deploy succeeded")
	}
}

func TestDeployer_PerformHealthCheck_Success(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	defer ts.Close()

	log, _ := logger.NewLogger("", false, false)
	cfg := &config.Config{
		Project: "test",
		Environments: map[string]config.Environment{
			"prod": {
				RemotePath: "/var/www",
				HealthCheck: config.HealthCheckConfig{
					URL:            ts.URL,
					ExpectedStatus: 200,
					Timeout:        5,
					Retries:        2,
					RetryDelay:     1,
				},
			},
		},
	}

	d, _ := NewDeployer(cfg, "prod", ".", false, false, false, false, log)
	err := d.performHealthCheck(nil, nil, "")
	if err != nil {
		t.Fatalf("health check should pass: %v", err)
	}
}

func TestDeployer_PerformHealthCheck_WrongStatus(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
	}))
	defer ts.Close()

	log, _ := logger.NewLogger("", false, false)
	cfg := &config.Config{
		Project: "test",
		Environments: map[string]config.Environment{
			"prod": {
				RemotePath: "/var/www",
				HealthCheck: config.HealthCheckConfig{
					URL:            ts.URL,
					ExpectedStatus: 200,
					Timeout:        2,
					Retries:        2,
					RetryDelay:     1,
				},
			},
		},
	}

	d, _ := NewDeployer(cfg, "prod", ".", false, false, false, false, log)
	err := d.performHealthCheck(nil, nil, "")
	if err == nil {
		t.Fatal("health check should fail with wrong status code")
	}
}

func TestDeployer_PerformHealthCheck_NoURL(t *testing.T) {
	log, _ := logger.NewLogger("", false, false)
	cfg := &config.Config{
		Project: "test",
		Environments: map[string]config.Environment{
			"prod": {
				RemotePath:  "/var/www",
				HealthCheck: config.HealthCheckConfig{},
			},
		},
	}

	d, _ := NewDeployer(cfg, "prod", ".", false, false, false, false, log)
	err := d.performHealthCheck(nil, nil, "")
	if err != nil {
		t.Fatalf("health check with no URL should be a no-op: %v", err)
	}
}

func TestDeployer_ExecuteServicesReload_NoCommands(t *testing.T) {
	log, _ := logger.NewLogger("", false, false)
	cfg := &config.Config{
		Project: "test",
		Environments: map[string]config.Environment{
			"prod": {RemotePath: "/var/www"},
		},
	}

	d, _ := NewDeployer(cfg, "prod", ".", false, false, false, false, log)
	// Should not panic when no services or SSH client
	d.executeServicesReload(nil)
}

func TestDeployer_RunHooks_NoSSH(t *testing.T) {
	log, _ := logger.NewLogger("", false, false)
	cfg := &config.Config{
		Project: "test",
		Environments: map[string]config.Environment{
			"prod": {
				RemotePath: "/var/www",
				SSH: config.SSHConfig{
					Host:    "invalid-host-that-does-not-exist.local",
					User:    "testuser",
					KeyPath: "/nonexistent/key",
				},
			},
		},
	}

	d, _ := NewDeployer(cfg, "prod", ".", false, false, false, false, log)
	err := d.RunHooks(nil)
	if err == nil {
		t.Error("RunHooks should fail when SSH connection fails")
	}
}

func TestDeployer_RollbackTo_NoSSH(t *testing.T) {
	log, _ := logger.NewLogger("", false, false)
	cfg := &config.Config{
		Project: "test",
		Environments: map[string]config.Environment{
			"prod": {
				RemotePath: "/var/www",
				SSH: config.SSHConfig{
					Host:    "invalid-host-that-does-not-exist.local",
					User:    "testuser",
					KeyPath: "/nonexistent/key",
				},
			},
		},
	}

	d, _ := NewDeployer(cfg, "prod", ".", false, false, false, false, log)
	err := d.RollbackTo("20260326-120000")
	if err == nil {
		t.Error("RollbackTo should fail when SSH connection fails")
	}
}

func TestDeployer_ExecRemoteCommand_NoSSH(t *testing.T) {
	log, _ := logger.NewLogger("", false, false)
	cfg := &config.Config{
		Project: "test",
		Environments: map[string]config.Environment{
			"prod": {
				RemotePath: "/var/www",
				SSH: config.SSHConfig{
					Host:    "invalid-host-that-does-not-exist.local",
					User:    "testuser",
					KeyPath: "/nonexistent/key",
				},
			},
		},
	}

	d, _ := NewDeployer(cfg, "prod", ".", false, false, false, false, log)
	_, err := d.ExecRemoteCommand("ls -la")
	if err == nil {
		t.Error("ExecRemoteCommand should fail when SSH connection fails")
	}
}

func TestReleaseBefore(t *testing.T) {
	rs := []string{"20261107-041501", "20261107-041943", "20261107-041719", "20261107-041826"}
	for current, want := range map[string]string{
		"20261107-041943": "20261107-041826", // newest live: the one before it
		"20261107-041719": "20261107-041501", // after a rollback: further back, not forward
		"20261107-041501": "",                // oldest: nothing to go back to
	} {
		if got := ReleaseBefore(append([]string(nil), rs...), current); got != want {
			t.Errorf("ReleaseBefore(%s) = %q, want %q", current, got, want)
		}
	}
}

// on_failure alone: failures carry the log's tail; the next success says "recovered".
func TestDeployer_SendNotification_Recovered(t *testing.T) {
	var got []map[string]interface{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]interface{}
		json.NewDecoder(r.Body).Decode(&m)
		got = append(got, m)
	}))
	defer ts.Close()

	log, _ := logger.NewLogger("", false, false)
	cfg := &config.Config{Project: "p", Environments: map[string]config.Environment{
		"prod": {RemotePath: "/var/www", Notifications: config.NotificationConfig{WebhookURL: ts.URL, OnFailure: true, ChatID: "-100"}},
	}}
	d, _ := NewDeployer(cfg, "prod", ".", false, false, false, false, log)
	d.beginAttempt()
	d.log.Info("composer install")
	d.sendNotification("r1", "abc", fmt.Errorf("hook failed"), time.Second)
	d.sendNotification("r2", "abc", nil, time.Second) // previous attempt (history) was a success: silent
	d.prevStatus = "failure"
	d.sendNotification("r3", "abc", nil, time.Second)

	if len(got) != 2 || got[0]["status"] != "failure" || got[1]["status"] != "recovered" {
		t.Fatalf("got %v", got)
	}
	if tail, _ := got[0]["log_tail"].(string); !strings.Contains(tail, "INFO composer install") || got[0]["chat_id"] != "-100" {
		t.Errorf("failure payload: %v", got[0])
	}
}

// A parallel: block of pre_deploy_local runs its commands at the same time, and one
// failure aborts the deploy.
func TestPreDeployLocalParallel(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not in PATH")
	}
	log, _ := logger.NewLogger("", false, false)
	dir := t.TempDir()
	d := &Deployer{log: log, repoPath: dir, env: &config.Environment{PreDeployLocal: []config.HookConfig{
		{Parallel: []string{"sleep 1 && touch a", "sleep 1 && touch b", "sleep 1 && touch c"}},
	}}}
	start := time.Now()
	if err := d.executePreDeployLocal(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 2500*time.Millisecond {
		t.Errorf("3 commands of 1 s took %s: they ran one after another", took)
	}
	for _, f := range []string{"a", "b", "c"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s not run", f)
		}
	}
	d.env.PreDeployLocal = []config.HookConfig{{Parallel: []string{"true", "exit 3"}}, {Command: "touch after"}}
	if err := d.executePreDeployLocal(); err == nil {
		t.Error("a failed command did not abort")
	}
	if _, err := os.Stat(filepath.Join(dir, "after")); err == nil {
		t.Error("hooks after a failure ran")
	}
}
