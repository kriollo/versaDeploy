package deployer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/user/versaDeploy/internal/artifact"
	"github.com/user/versaDeploy/internal/builder"
	"github.com/user/versaDeploy/internal/changeset"
	"github.com/user/versaDeploy/internal/config"
	verserrors "github.com/user/versaDeploy/internal/errors"
	"github.com/user/versaDeploy/internal/fsutil"
	"github.com/user/versaDeploy/internal/git"
	"github.com/user/versaDeploy/internal/logger"
	"github.com/user/versaDeploy/internal/provision"
	"github.com/user/versaDeploy/internal/ssh"
	"github.com/user/versaDeploy/internal/state"
	"golang.org/x/sync/errgroup"
)

// Deployer orchestrates the entire deployment process
type Deployer struct {
	cfg            *config.Config
	env            *config.Environment
	envName        string
	repoPath       string
	dryRun         bool
	initialDeploy  bool
	force          bool
	skipDirtyCheck bool
	log            *logger.Logger
	server         *ssh.ServerInfo // set by preflight; nil if the probe failed

	// this deploy attempt, for the server's history (history.go)
	started    time.Time
	logBuf     *bytes.Buffer
	prevStatus string   // status of the attempt before this one
	tags       []string // git tags at the deployed commit

	// PostDeployConfirm is called before post_deploy hooks on an initial deploy.
	// Return true to run hooks, false to skip them. If nil, hooks always run.
	PostDeployConfirm func() bool
}

// NewDeployer creates a new deployer
func NewDeployer(cfg *config.Config, envName, repoPath string, dryRun, initialDeploy, force, skipDirtyCheck bool, log *logger.Logger) (*Deployer, error) {
	env, err := cfg.GetEnvironment(envName)
	if err != nil {
		return nil, err
	}

	return &Deployer{
		cfg:            cfg,
		env:            env,
		envName:        envName,
		repoPath:       repoPath,
		dryRun:         dryRun,
		initialDeploy:  initialDeploy,
		force:          force,
		skipDirtyCheck: skipDirtyCheck,
		log:            log,
	}, nil
}

// remote joins path elements under the environment's remote_path.
func (d *Deployer) remote(parts ...string) string {
	return filepath.ToSlash(filepath.Join(append([]string{d.env.RemotePath}, parts...)...))
}

// chunkSize returns the archive chunk size in bytes.
func (d *Deployer) chunkSize() int64 {
	if d.env.ChunkSizeMB <= 0 {
		return 10 << 20
	}
	return int64(d.env.ChunkSizeMB) << 20
}

// deadline returns a func that errors once deploy_timeout has elapsed.
func (d *Deployer) deadline() func() error {
	secs := d.env.DeployTimeout
	if secs <= 0 {
		secs = 600 // default 10 minutes
	}
	end := time.Now().Add(time.Duration(secs) * time.Second)
	return func() error {
		if time.Now().After(end) {
			return fmt.Errorf("deployment aborted: timeout of %ds exceeded", secs)
		}
		return nil
	}
}

// Deploy executes the full deployment workflow
func (d *Deployer) Deploy() (returnErr error) {
	if d.env.Local {
		return d.deployLocal()
	}

	d.beginAttempt()
	d.log.Info("Starting deployment to %s", d.envName)
	checkTimeout := d.deadline()

	// Notification defer: send webhook on success or failure
	var releaseVer, commitRef string
	defer func() {
		if !d.dryRun {
			d.sendNotification(releaseVer, commitRef, returnErr, time.Since(d.started))
		}
	}()

	tmpRepo, commitHash, err := d.prepareRepo()
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpRepo)
	commitRef = commitHash
	if err := d.requireTag(); err != nil {
		return err
	}

	sshClient, unlock, err := d.connectAndLock()
	if err != nil {
		return err
	}
	defer unlock()
	attempted := false // a no-change run or a dry run isn't a deploy: not in the history
	defer func() {
		if attempted || returnErr != nil {
			d.endAttempt(sshClient, releaseVer, commitRef, returnErr)
		}
	}()

	previousLock, err := d.fetchPreviousLock(sshClient)
	if err != nil {
		return err
	}

	d.log.Info("Calculating changes...")
	cs, err := d.detectChanges(tmpRepo, previousLock)
	if err != nil {
		return err
	}
	cs.Force = d.force

	if !cs.HasChanges() && !d.force {
		d.log.Info("No changes detected - skipping deployment")
		return nil
	}
	if d.force {
		d.log.Info("Force redeploy requested - bypassing change detection")
	}

	d.log.Info("Changes detected: %d PHP, %d Twig, %d Go, %d Frontend, %d Python, %d other files",
		len(cs.PHPFiles), len(cs.TwigFiles), len(cs.GoFiles), len(cs.FrontendFiles), len(cs.PythonFiles), len(cs.OtherFiles))

	if d.dryRun {
		d.printChanges(cs)
		return nil
	}
	attempted = true

	if err := d.preflight(sshClient); err != nil {
		return err
	}
	if err := checkTimeout(); err != nil {
		return err
	}
	artifactDir, releaseVersion, err := d.buildFrom(tmpRepo, commitHash, cs)
	if err != nil {
		return err
	}
	releaseVer = releaseVersion

	a := &PrebuiltArtifact{ReleaseVersion: releaseVersion, CommitHash: commitHash, ChangeSet: cs, artifactDir: artifactDir}
	defer a.Cleanup()
	return d.ship(sshClient, a, previousLock, checkTimeout)
}

// printChanges lists the files a deploy would ship (dry run / `versa diff`).
func (d *Deployer) printChanges(cs *changeset.ChangeSet) {
	d.log.Info("DRY RUN - these changes would be deployed:")
	groups := []struct {
		name  string
		files []string
	}{
		{"PHP", cs.PHPFiles}, {"Twig", cs.TwigFiles}, {"Go", cs.GoFiles},
		{"Frontend", cs.FrontendFiles}, {"Python", cs.PythonFiles}, {"Other", cs.OtherFiles},
	}
	for _, g := range groups {
		if len(g.files) == 0 {
			continue
		}
		d.log.Info("%s (%d):", g.name, len(g.files))
		for _, f := range g.files {
			d.log.Info("  %s", f)
		}
	}
	deps := []struct {
		name    string
		changed bool
	}{
		{"composer", cs.ComposerChanged}, {"package.json", cs.PackageChanged},
		{"go.mod", cs.GoModChanged}, {"python requirements", cs.RequirementsChanged}, {"routes", cs.RoutesChanged},
	}
	for _, dep := range deps {
		if dep.changed {
			d.log.Info("Dependencies changed: %s (will be rebuilt)", dep.name)
		}
	}
}

// connectAndLock opens the SSH connection and takes the remote deploy lock.
// The returned func releases the lock and closes the connection.
func (d *Deployer) connectAndLock() (*ssh.Client, func(), error) {
	d.log.Info("Connecting to %s@%s...", d.env.SSH.User, d.env.SSH.Host)
	c, err := ssh.NewClient(&d.env.SSH, d.log)
	if err != nil {
		return nil, nil, verserrors.Wrap(err)
	}

	// On a first deploy remote_path may not exist yet; create it (needs write access to its parent)
	if d.initialDeploy && !d.dryRun {
		if err := c.MkdirAll(d.env.RemotePath); err != nil {
			c.Close()
			return nil, nil, verserrors.New(verserrors.CodeConfigInvalid, "Cannot create remote_path "+d.env.RemotePath,
				"Create it on the server and give the SSH user write access to it (e.g. sudo mkdir -p "+d.env.RemotePath+" && sudo chown "+d.env.SSH.User+" "+d.env.RemotePath+").", err)
		}
	}

	lockDir := d.remote(".versa.lock")
	d.log.Debug("Acquiring deployment lock...")
	if err := c.AcquireLock(lockDir); err != nil {
		c.Close()
		return nil, nil, err
	}
	// Ctrl+C (or a kill) frees the lock: otherwise the next deploy finds it held.
	// ponytail: in a multi-deploy the first server to exit may cut the others' release;
	// a shared shutdown that waits for every lock if that bites.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		select {
		case <-sig:
			d.log.Warn("Interrupted: releasing the deployment lock")
			if err := c.ReleaseLock(lockDir); err != nil {
				d.log.Warn("Failed to release deployment lock %s: %v", lockDir, err)
			}
			os.Exit(130)
		case <-done:
		}
	}()
	return c, func() {
		signal.Stop(sig)
		close(done)
		d.log.Debug("Releasing deployment lock...")
		if err := c.ReleaseLock(lockDir); err != nil {
			d.log.Warn("Failed to release deployment lock: %v", err)
		}
		c.Close()
	}, nil
}

// fetchPreviousLock reads deploy.lock from the server; nil on an initial deploy.
func (d *Deployer) fetchPreviousLock(c *ssh.Client) (*state.DeployLock, error) {
	lockPath := d.remote("deploy.lock")
	exists, err := c.FileExists(lockPath)
	if err != nil {
		return nil, fmt.Errorf("failed to check deploy.lock: %w", err)
	}
	if !exists {
		if !d.initialDeploy {
			return nil, verserrors.Wrap(fmt.Errorf("deploy.lock not found on remote server"))
		}
		d.log.Info("First deployment detected (--initial-deploy)")
		return nil, nil
	}

	d.log.Debug("Fetching deploy.lock from remote...")
	data, err := c.ReadRemoteBytes(lockPath, 256<<20)
	if err != nil {
		return nil, err
	}
	lock, err := state.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("failed to parse deploy.lock: %w", err)
	}
	return lock, nil
}

// liveRelease returns a lock naming the release current points to, or nil when there
// is none. It carries no file hashes: only the release dir is known.
func (d *Deployer) liveRelease(c *ssh.Client) *state.DeployLock {
	target, err := c.ReadSymlink(d.remote("current"))
	if err != nil {
		return nil
	}
	name := filepath.Base(target)
	if !state.ValidReleaseDir(name) {
		return nil
	}
	if ok, err := c.FileExists(d.remote("releases", name)); err != nil || !ok {
		return nil
	}
	d.log.Info("No deploy.lock, but %s is live: its preserved paths are kept and it is the rollback target", name)
	return &state.DeployLock{Version: state.LockFileVersion, LastDeploy: state.DeployInfo{ReleaseDir: name}}
}

// ship uploads a built release, activates it and records it in deploy.lock.
// Shared by Deploy and DeployWithArtifact.
func (d *Deployer) ship(c *ssh.Client, a *PrebuiltArtifact, previousLock *state.DeployLock, checkTimeout func() error) error {
	if err := checkTimeout(); err != nil {
		return err
	}
	if err := d.checkServicesInstalled(c); err != nil {
		return err
	}
	d.log.Info("Uploading artifact to remote server...")
	releasesDir := d.remote("releases")
	finalDir := d.remote("releases", a.ReleaseVersion)
	if err := c.MkdirAll(releasesDir); err != nil {
		return err
	}
	if err := d.uploadRelease(c, a, previousLock, finalDir); err != nil {
		return err
	}
	// No deploy.lock but a live release (an initial deploy whose post_deploy failed):
	// keep its preserved paths and roll back to it, instead of leaving the site broken.
	if previousLock == nil {
		previousLock = d.liveRelease(c)
	}

	// Shared paths, reused dependencies and preserved paths
	if err := d.handleSharedPaths(c, finalDir); err != nil {
		return err
	}
	if previousLock != nil {
		if err := d.reuseDependencies(c, previousLock.LastDeploy.ReleaseDir, finalDir, a.ChangeSet); err != nil {
			return err
		}
		if err := d.handlePreservedPaths(c, previousLock.LastDeploy.ReleaseDir, finalDir); err != nil {
			return err
		}
	}
	// the project's php/node before anything runs them (npm install, hooks)
	if err := d.linkProjectRuntimes(c); err != nil {
		return err
	}
	if err := d.ensurePythonVenv(c, finalDir); err != nil {
		return err
	}
	if err := d.ensureNodeDeps(c, finalDir); err != nil {
		return err
	}

	// Validate runtime artifacts before activating symlink
	if err := d.validateRuntimeArtifacts(c, finalDir, a.ChangeSet); err != nil {
		return err
	}

	// pre_deploy_server hooks (non-fatal, before symlink switch)
	if err := checkTimeout(); err != nil {
		return err
	}
	d.executePreDeployServer(c, finalDir)

	// Atomic symlink switch (absolute target is more robust)
	if err := checkTimeout(); err != nil {
		return err
	}
	d.log.Info("Activating release...")
	currentSymlink := d.remote("current")
	// A failed activation must go back to the release that is live now, which isn't the
	// last deployed one after a manual rollback (deploy.lock keeps the last deploy).
	if previousLock != nil {
		if target, err := c.ReadSymlink(currentSymlink); err == nil {
			if active := filepath.Base(target); active != previousLock.LastDeploy.ReleaseDir && state.ValidReleaseDir(active) {
				live := *previousLock
				live.LastDeploy.ReleaseDir = active
				previousLock = &live
			}
		}
	}
	d.log.Info("  Linking: %s -> %s", currentSymlink, finalDir)
	if err := c.CreateSymlink(finalDir, currentSymlink); err != nil {
		return err
	}

	// Reload services (PHP-FPM, Apache/Nginx, etc.) to clear caches
	d.executeServicesReload(c)

	// post_deploy hooks (after symlink switch)
	skipPostDeploy := false
	if d.initialDeploy && len(d.env.PostDeploy) > 0 && d.PostDeployConfirm != nil {
		if !d.PostDeployConfirm() {
			d.log.Info("Post-deploy hooks skipped by user (initial deploy)")
			skipPostDeploy = true
		}
	}
	if !skipPostDeploy {
		if err := d.executePostDeployHooks(c, finalDir, previousLock); err != nil {
			return err
		}
	}

	if err := d.activateServices(c); err != nil {
		if previousLock == nil {
			return fmt.Errorf("%w (first deploy: nothing to roll back to)", err)
		}
		d.log.Error("Services failed to start: rolling back to %s", previousLock.LastDeploy.ReleaseDir)
		if rbErr := d.rollback(c, previousLock); rbErr != nil {
			return fmt.Errorf("services failed and rollback also failed: %w (services: %v)", rbErr, err)
		}
		d.afterRollback(c)
		return fmt.Errorf("services failed to start (rolled back to %s): %w", previousLock.LastDeploy.ReleaseDir, err)
	}

	if err := d.performHealthCheck(previousLock, c, finalDir); err != nil {
		if previousLock != nil || !skipPostDeploy {
			return err
		}
		// first deploy with post_deploy skipped: the app isn't set up yet (versaWYS answers
		// 503 until installed), the release stays live and is recorded
		d.log.Warn("Health check failed on the initial deploy before the app is set up (%v): finish the setup and deploy again", err)
	}

	d.log.Info("Updating deploy.lock...")
	cs := a.ChangeSet
	lockData, err := state.New(a.CommitHash, a.ReleaseVersion, cs.AllFileHashes, cs.ComposerHash, cs.PackageHash, cs.GoModHash, cs.RequirementsHash).ToJSON()
	if err != nil {
		return err
	}
	if err := c.WriteRemoteBytes(d.remote("deploy.lock"), lockData); err != nil {
		// Non-fatal, but log it
		d.log.Error("Failed to upload deploy.lock: %v", err)
	}

	d.log.Info("Cleaning up old releases...")
	if err := c.CleanupOldReleases(releasesDir, d.env.ReleasesToKeep); err != nil {
		// Non-fatal
		d.log.Error("Failed to cleanup old releases: %v", err)
	}

	d.log.Success("Deployment to %s successful!", d.envName)
	return nil
}

// uploadRelease puts the artifact at finalDir: a delta over a hardlinked copy of the
// previous release when incremental_upload is on and possible, else the full archive.
// Content is staged in finalDir.staging and renamed into place.
func (d *Deployer) uploadRelease(c *ssh.Client, a *PrebuiltArtifact, previousLock *state.DeployLock, finalDir string) error {
	stagingDir := finalDir + ".staging"

	var hashes map[string]string
	uploaded := false
	if d.env.IncrementalUpload {
		var err error
		if hashes, err = artifact.HashTree(a.artifactDir); err != nil {
			return fmt.Errorf("failed to hash artifact: %w", err)
		}
		if previousLock != nil {
			if err := d.uploadDelta(c, a, previousLock.LastDeploy.ReleaseDir, hashes, stagingDir); err != nil {
				d.log.Warn("Incremental upload not possible, uploading full release: %v", err)
				d.cleanRemote(c, "rm -rf -- "+ssh.ShellQuote(stagingDir))
			} else {
				uploaded = true
			}
		}
	}

	if !uploaded {
		chunks, err := a.chunks(d.chunkSize(), d.log)
		if err != nil {
			return err
		}
		extracted, _ := fsutil.CalculateDirSize(a.artifactDir)
		if err := d.uploadArchive(c, chunks, extracted, stagingDir); err != nil {
			return err
		}
	}

	if hashes != nil {
		hashFile := stagingDir + "/" + artifact.HashFileName
		// may be a hardlink into the previous release: never write through it. Kept, it would
		// list the previous release's hashes and the next delta would skip changed files.
		if err := c.Remove(hashFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("failed to replace %s: %w", hashFile, err)
		}
		if err := c.WriteRemoteBytes(hashFile, artifact.EncodeHashes(hashes)); err != nil {
			d.log.Warn("Failed to write %s (next deploy will upload in full): %v", artifact.HashFileName, err)
		}
	}

	if err := c.Rename(stagingDir, finalDir); err != nil {
		d.cleanRemote(c, "rm -rf -- "+ssh.ShellQuote(stagingDir))
		return fmt.Errorf("failed to finalize release: %w", err)
	}
	return nil
}

// cleanRemote removes leftovers of an upload. A failure doesn't stop the deploy, but they
// take disk space (a whole release): say so.
func (d *Deployer) cleanRemote(c *ssh.Client, cmd string) {
	if _, err := c.ExecuteCommand(cmd); err != nil {
		d.log.Warn("Temporary files left on the server, remove them by hand (%s): %v", cmd, err)
	}
}

// uploadDelta builds stagingDir as a hardlinked copy (cp -al) of the previous release,
// removes stale/changed paths and extracts an archive holding only the changed files.
func (d *Deployer) uploadDelta(c *ssh.Client, a *PrebuiltArtifact, prevVersion string, hashes map[string]string, stagingDir string) error {
	prevDir := d.remote("releases", prevVersion)
	data, err := c.ReadRemoteBytes(prevDir+"/"+artifact.HashFileName, 256<<20)
	if err != nil {
		return fmt.Errorf("previous release has no %s: %w", artifact.HashFileName, err)
	}

	// Dependency dirs rebuilt in this artifact replace the previous copy entirely
	var replaced []string
	for _, p := range d.reusableDirs() {
		if _, err := os.Lstat(filepath.Join(a.artifactDir, filepath.FromSlash(p))); err == nil {
			replaced = append(replaced, p)
		}
	}
	upload, remove := artifact.Delta(artifact.DecodeHashes(data), hashes, replaced)
	d.log.Info("Incremental upload: %d of %d files changed, %d paths to remove", len(upload), len(hashes), len(remove))

	if _, err := c.ExecuteCommand("cp -al -- " + ssh.ShellQuote(prevDir) + " " + ssh.ShellQuote(stagingDir)); err != nil {
		return fmt.Errorf("hardlink copy of previous release failed: %w", err)
	}

	// One rm per ~64 KB of quoted paths: one fork instead of one per path, and well
	// under the 128 KB ARG_MAX of pre-2.6.23 kernels.
	for len(remove) > 0 {
		cmd := "cd " + ssh.ShellQuote(stagingDir) + " && rm -rf --"
		for len(remove) > 0 && len(cmd) < 64<<10 {
			// names come from the previous release's hash file on the server: only
			// clean paths inside the release are removed
			if p := remove[0]; path.Clean(p) == p && insideApp(p) {
				cmd += " " + ssh.ShellQuote(p)
			}
			remove = remove[1:]
		}
		if out, err := c.ExecuteCommand(cmd); err != nil {
			return fmt.Errorf("failed to remove stale files: %w (output: %s)", err, out)
		}
	}
	if len(upload) == 0 {
		return nil
	}

	keep := make(map[string]bool, len(upload))
	var extracted int64
	for _, p := range upload {
		keep[p] = true
		if fi, err := os.Lstat(filepath.Join(a.artifactDir, filepath.FromSlash(p))); err == nil {
			extracted += fi.Size()
		}
	}
	// next to the private artifact dir (random suffix): two deploys started in the same
	// second, of other projects too, never share a chunk name
	base := fmt.Sprintf("%s-%s.delta.tar.gz", a.artifactDir, d.envName)
	chunks, err := artifact.NewGenerator(a.artifactDir, a.ReleaseVersion, a.CommitHash).CompressChunkedFiltered(base, d.chunkSize(), keep)
	defer func() {
		for _, p := range chunks {
			os.Remove(p)
		}
	}()
	if err != nil {
		return fmt.Errorf("failed to compress delta: %w", err)
	}
	return d.uploadArchive(c, chunks, extracted, stagingDir)
}

// reusableDirs lists release-relative dependency paths (vendor, node_modules, venv, ...)
// that may be reused from the previous release instead of being shipped.
func (d *Deployer) reusableDirs() []string {
	var dirs []string
	add := func(root string, paths []string, always string) {
		if always != "" {
			paths = append(paths, always)
		}
		for _, p := range paths {
			dirs = append(dirs, filepath.ToSlash(filepath.Join("app", root, p)))
		}
	}
	b := d.env.Builds
	if b.PHP.Enabled {
		add(b.PHP.ProjectRoot, b.PHP.ReusablePaths, "vendor")
	}
	if b.Frontend.Enabled {
		add(b.Frontend.ProjectRoot, b.Frontend.ReusablePaths, "node_modules")
	}
	if b.Python.Enabled {
		add(b.Python.ProjectRoot, b.Python.ReusablePaths, b.Python.VenvPath)
	}
	return dirs
}

// uploadArchive uploads archive chunks to remote_path, reassembles them and extracts
// the archive into stagingDir.
func (d *Deployer) uploadArchive(c *ssh.Client, chunks []string, extractedSize int64, stagingDir string) error {
	if len(chunks) == 0 {
		return fmt.Errorf("no archive chunks to upload")
	}
	var compressed int64
	for _, p := range chunks {
		if fi, err := os.Stat(p); err == nil {
			compressed += fi.Size()
		}
	}
	if err := d.checkDiskSpace(c, compressed, extractedSize); err != nil {
		return err
	}

	// Chunks are named <archive>.001, .002, ...
	remoteArchive := d.remote(strings.TrimSuffix(filepath.Base(chunks[0]), filepath.Ext(chunks[0])))
	d.log.Info("Uploading %d chunk(s), %d MB, with %d workers...", len(chunks), compressed>>20, d.env.UploadWorkers)
	if err := c.UploadFilesParallel(chunks, d.env.RemotePath, d.env.UploadWorkers); err != nil {
		return fmt.Errorf("parallel upload failed: %w", err)
	}

	// Stream the chunks straight into tar: no reassembled copy on disk.
	d.log.Info("Extracting artifact on server...")
	chunkGlob := ssh.ShellQuote(remoteArchive) + ".*"
	defer d.cleanRemote(c, "rm -f -- "+chunkGlob)
	// umask 002 keeps the archive's group-write bits (the web server's group writes logs,
	// cache and the app's first-run config): Debian's pam_umask gives 002 to SSH sessions,
	// RHEL's non-interactive ones 022, which made the same release read-only there
	cmd := fmt.Sprintf("umask 002 && mkdir -p %[2]s && cat %[1]s | tar -xzf - -C %[2]s", chunkGlob, ssh.ShellQuote(stagingDir))
	if out, err := c.ExecuteCommand(cmd); err != nil {
		return fmt.Errorf("failed to extract artifact on server: %w (output: %s)", err, out)
	}
	return nil
}

// checkDiskSpace fails when the remote filesystem can't hold the deploy's peak usage:
// chunks + extracted tree (chunks are piped into tar); +20% margin.
func (d *Deployer) checkDiskSpace(c *ssh.Client, compressed, extracted int64) error {
	avail, err := c.AvailableDiskBytes(d.env.RemotePath)
	if err != nil {
		d.log.Warn("Could not check remote disk space (continuing): %v", err)
		return nil
	}
	need := (compressed + extracted) * 6 / 5
	if avail >= need {
		d.log.Info("Disk space check passed: %d MB available, %d MB required", avail>>20, need>>20)
		return nil
	}

	hint := "Free up space on the remote server, or lower releases_to_keep."
	if freed := d.reclaimableBytes(c); freed > 0 {
		hint = fmt.Sprintf("Deleting the releases that cleanup would remove (releases_to_keep: %d) frees ~%d MB. Remove them manually from %s, or lower releases_to_keep.",
			d.env.ReleasesToKeep, freed>>20, d.remote("releases"))
	}
	return verserrors.New(verserrors.CodeUploadFailed,
		fmt.Sprintf("Insufficient disk space: need %d MB, have %d MB available", need>>20, avail>>20),
		hint, nil)
}

// reclaimableBytes estimates the space freed by deleting the releases the post-deploy
// cleanup removes. Kept releases are passed to du first so data hardlinked with them
// is not counted as freed.
func (d *Deployer) reclaimableBytes(c *ssh.Client) int64 {
	releases, err := c.ListReleases(d.remote("releases"))
	if err != nil {
		return 0
	}
	state.SortReleases(releases)     // newest first
	keep := d.env.ReleasesToKeep - 1 // the new release takes one slot
	if keep < 0 || keep >= len(releases) {
		return 0
	}
	paths := make([]string, len(releases))
	for i, r := range releases {
		paths[i] = d.remote("releases", r)
	}
	sizes, err := c.DirSizesKB(paths)
	if err != nil {
		return 0
	}
	var kb int64
	for _, p := range paths[keep:] {
		kb += sizes[p]
	}
	return kb * 1024
}

// ─── Multi-deploy support ──────────────────────────────────────────────────

// PrebuiltArtifact holds the result of a local build that can be deployed to
// multiple servers without repeating the build step. Call Cleanup() when done.
type PrebuiltArtifact struct {
	ReleaseVersion string
	CommitHash     string
	Tags           []string             // git tags at CommitHash (deploy_tags is checked per server)
	ChunkPaths     []string             // local <artifactDir>.tar.gz.001, .002, … chunk files (created on first full upload)
	ChangeSet      *changeset.ChangeSet // used for dependency reuse and deploy.lock
	artifactDir    string               // owned by Cleanup
	tmpRepo        string               // owned by Cleanup
	mu             sync.Mutex           // guards ChunkPaths for concurrent DeployWithArtifact calls
}

// Cleanup removes all temporary directories and chunk files created during build.
func (a *PrebuiltArtifact) Cleanup() {
	if a.tmpRepo != "" {
		os.RemoveAll(a.tmpRepo)
	}
	os.RemoveAll(a.artifactDir)
	for _, p := range a.ChunkPaths {
		os.Remove(p)
	}
}

// chunks compresses the artifact on first use. Incremental deploys never need it.
func (a *PrebuiltArtifact) chunks(chunkSize int64, log *logger.Logger) ([]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ChunkPaths != nil {
		return a.ChunkPaths, nil
	}
	log.Info("Compressing release into chunks...")
	base := a.artifactDir + ".tar.gz" // unique: see the delta's base
	paths, err := artifact.NewGenerator(a.artifactDir, a.ReleaseVersion, a.CommitHash).CompressChunked(base, chunkSize)
	if err != nil {
		for _, p := range paths {
			os.Remove(p)
		}
		return nil, fmt.Errorf("failed to compress release: %w", err)
	}
	a.ChunkPaths = paths
	return paths, nil
}

// prepareRepo validates tools and repository, runs pre_deploy_local hooks, checks the
// working tree and clones it to a temp dir owned by the caller.
func (d *Deployer) prepareRepo() (tmpRepo, commitHash string, err error) {
	if err = d.validateLocalTools(); err != nil {
		return
	}
	if err = git.ValidateRepository(d.repoPath); err != nil {
		err = fmt.Errorf("repository validation failed: %w", err)
		return
	}

	// pre_deploy_local hooks abort on failure; skipped on dry runs (no side effects)
	if !d.dryRun {
		if err = d.executePreDeployLocal(); err != nil {
			return
		}
	}

	if !d.skipDirtyCheck {
		var clean bool
		if clean, err = git.IsClean(d.repoPath); err != nil {
			return
		}
		if !clean {
			err = verserrors.Wrap(fmt.Errorf("working directory has uncommitted changes (use --skip-dirty-check to bypass)"))
			return
		}
	} else {
		d.log.Warn("Skipping clean working directory check (--skip-dirty-check active)")
	}

	d.log.Info("Cloning repository to temporary directory...")
	if tmpRepo, err = git.Clone(d.repoPath, ""); err != nil {
		return
	}
	if commitHash, err = git.GetCurrentCommit(tmpRepo); err != nil {
		os.RemoveAll(tmpRepo)
		return "", "", err
	}
	d.log.Info("Commit: %s", commitHash[:8])
	if d.tags, err = git.TagsAt(tmpRepo, commitHash); err != nil {
		os.RemoveAll(tmpRepo)
		return "", "", err
	}
	return
}

// detectChanges hashes tmpRepo against previousLock (nil = everything changed).
func (d *Deployer) detectChanges(tmpRepo string, previousLock *state.DeployLock) (*changeset.ChangeSet, error) {
	return changeset.NewDetector(
		tmpRepo, d.env.Ignored, d.env.RouteFiles,
		d.env.Builds.PHP.ProjectRoot, d.env.Builds.Go.ProjectRoot,
		d.env.Builds.Frontend.ProjectRoot, d.env.Builds.Python.ProjectRoot,
		d.env.Builds.Python.RequirementsFile,
		previousLock,
	).Detect()
}

// buildFrom builds cs from tmpRepo into a new artifact dir (owned by the caller) and
// writes its manifest.
func (d *Deployer) buildFrom(tmpRepo, commitHash string, cs *changeset.ChangeSet) (artifactDir, releaseVersion string, err error) {
	releaseVersion = artifact.GenerateReleaseVersion()
	d.log.Info("Release version: %s", releaseVersion)

	d.log.Info("Building artifacts...")
	// Private (0700, random suffix): a predictable path in a shared /tmp could be
	// pre-created by another local user to tamper with the release.
	if artifactDir, err = os.MkdirTemp("", "versadeploy-artifact-"+releaseVersion+"-"); err != nil {
		return "", "", err
	}
	buildResult, err := builder.NewBuilder(tmpRepo, artifactDir, d.env, cs, d.log).Build()
	if err != nil {
		os.RemoveAll(artifactDir)
		return "", "", verserrors.Wrap(err)
	}

	d.log.Debug("Generating manifest...")
	gen := artifact.NewGenerator(artifactDir, releaseVersion, commitHash)
	if err = gen.GenerateManifest(buildResult); err != nil {
		os.RemoveAll(artifactDir)
		return "", "", err
	}
	return artifactDir, releaseVersion, nil
}

// buildRelease runs the build phase shared by BuildArtifact() and the local deploy
// flow as a full build (all files treated as changed). It never touches SSH. On error,
// any temp directories already created are cleaned up before returning.
func (d *Deployer) buildRelease() (artifactDir, tmpRepo, releaseVersion, commitHash string, cs *changeset.ChangeSet, err error) {
	if tmpRepo, commitHash, err = d.prepareRepo(); err != nil {
		return
	}
	if cs, err = d.detectChanges(tmpRepo, nil); err == nil {
		cs.Force = true
		artifactDir, releaseVersion, err = d.buildFrom(tmpRepo, commitHash, cs)
	}
	if err != nil {
		os.RemoveAll(tmpRepo)
	}
	return
}

// BuildArtifact performs the local build phase (validation, clone, build) without
// connecting to any remote server. The returned artifact can be passed to
// DeployWithArtifact for each target server. The caller must call artifact.Cleanup()
// when all DeployWithArtifact calls are complete.
func (d *Deployer) BuildArtifact() (*PrebuiltArtifact, error) {
	artifactDir, tmpRepo, releaseVersion, commitHash, cs, err := d.buildRelease()
	if err != nil {
		return nil, err
	}
	return &PrebuiltArtifact{
		ReleaseVersion: releaseVersion,
		CommitHash:     commitHash,
		Tags:           d.tags,
		ChangeSet:      cs,
		artifactDir:    artifactDir,
		tmpRepo:        tmpRepo,
	}, nil
}

// DeployWithArtifact deploys a pre-built artifact to this deployer's configured
// remote server, skipping the build phase. The artifact must have been produced by
// BuildArtifact(). Safe to call concurrently on different Deployer instances.
func (d *Deployer) DeployWithArtifact(a *PrebuiltArtifact) (returnErr error) {
	d.beginAttempt()
	d.log.Info("Deploying %s to %s...", a.ReleaseVersion, d.envName)
	checkTimeout := d.deadline()
	d.tags = a.Tags
	if err := d.requireTag(); err != nil {
		return err
	}

	if d.dryRun {
		d.log.Info("DRY RUN — would deploy release %s to %s", a.ReleaseVersion, d.envName)
		return nil
	}

	defer func() {
		d.sendNotification(a.ReleaseVersion, a.CommitHash, returnErr, time.Since(d.started))
	}()

	sshClient, unlock, err := d.connectAndLock()
	if err != nil {
		return err
	}
	defer unlock()
	skipped := false
	defer func() {
		if !skipped || returnErr != nil {
			d.endAttempt(sshClient, a.ReleaseVersion, a.CommitHash, returnErr)
		}
	}()

	previousLock, err := d.fetchPreviousLock(sshClient)
	if err != nil {
		return err
	}

	// Skip if server already has this exact commit (unless --force)
	if previousLock != nil && previousLock.LastDeploy.CommitHash == a.CommitHash && !d.force {
		d.log.Info("Server already at commit %s — skipping", a.CommitHash[:8])
		skipped = true
		return nil
	}
	if err := d.preflight(sshClient); err != nil {
		return err
	}

	return d.ship(sshClient, a, previousLock, checkTimeout)
}

// rollback attempts to rollback to previous release
func (d *Deployer) rollback(sshClient *ssh.Client, previousLock *state.DeployLock) error {
	if previousLock == nil {
		return fmt.Errorf("no previous deployment to rollback to")
	}

	currentSymlink := filepath.ToSlash(filepath.Join(d.env.RemotePath, "current"))
	relativeTarget := filepath.ToSlash(filepath.Join("releases", previousLock.LastDeploy.ReleaseDir))
	failed, _ := sshClient.ReadSymlink(currentSymlink)
	if err := sshClient.CreateSymlink(relativeTarget, currentSymlink); err != nil {
		return err
	}
	// The release we leave never finished activating: remove it, so a later rollback
	// (or the Releases view) can't land on it
	if f := path.Base(failed); failed != "" && f != previousLock.LastDeploy.ReleaseDir && state.ValidReleaseDir(f) {
		if out, err := sshClient.ExecuteCommand("rm -rf -- " + ssh.ShellQuote(d.remote("releases", f))); err != nil {
			d.log.Warn("Could not remove failed release %s: %v %s", f, err, out)
		} else {
			d.log.Info("  Removed failed release %s", f)
		}
	}
	return nil
}

// runHook runs a post_deploy hook and rolls back to previousLock when it fails.
func (d *Deployer) runHook(sshClient *ssh.Client, finalDir, hook string, previousLock *state.DeployLock) error {
	if err := d.execHook(sshClient, finalDir, hook); err != nil {
		return d.rollbackAfterHook(sshClient, err, previousLock)
	}
	return nil
}

// execHook runs one hook in finalDir/app and logs its output; no rollback.
func (d *Deployer) execHook(sshClient *ssh.Client, finalDir, hook string) error {
	hookTimeout := time.Duration(d.env.HookTimeout) * time.Second
	if hookTimeout <= 0 {
		hookTimeout = 300 * time.Second
	}

	appPath := filepath.ToSlash(filepath.Join(finalDir, "app"))
	wrappedHook := d.hookCmd(appPath, hook, hookTimeout)

	d.log.Info("Executing: %s (in %s)", hook, appPath)
	output, err := sshClient.ExecuteCommandWithTimeout(wrappedHook, hookTimeout)
	if err != nil {
		d.log.Error("Hook failed: %s\nOutput: %s", hook, output)
		return err
	}

	d.log.Info("Hook output [%s]: %s", hook, strings.TrimSpace(output))
	return nil
}

// rollbackAfterHook rolls back once after a failed post_deploy hook (or group).
func (d *Deployer) rollbackAfterHook(sshClient *ssh.Client, err error, previousLock *state.DeployLock) error {
	if previousLock == nil {
		return fmt.Errorf("post-deploy hook failed (no previous version for rollback): %w", err)
	}
	d.log.Info("Critical Error in Hook: Deployment will be rolled back to version %s", previousLock.LastDeploy.ReleaseDir)
	if rollbackErr := d.rollback(sshClient, previousLock); rollbackErr != nil {
		return fmt.Errorf("hook failed and rollback also failed: %w", rollbackErr)
	}
	d.afterRollback(sshClient)
	return fmt.Errorf("post-deploy hook failed (rolled back to %s): %w", previousLock.LastDeploy.ReleaseDir, err)
}

func (d *Deployer) executePostDeployHooks(sshClient *ssh.Client, finalDir string, rollbackLock *state.DeployLock) error {
	if len(d.env.PostDeploy) == 0 {
		return nil
	}

	d.log.Info("Running post-deploy hooks...")

	for _, hookConfig := range d.env.PostDeploy {
		if hookConfig.Command != "" {
			if err := d.runHook(sshClient, finalDir, hookConfig.Command, rollbackLock); err != nil {
				return err
			}
		} else if len(hookConfig.Parallel) > 0 {
			var g errgroup.Group
			d.log.Info("Executing parallel hook group (%d commands)...", len(hookConfig.Parallel))
			for _, h := range hookConfig.Parallel {
				cmd := h // closure capture
				// no rollback inside the group: concurrent rollbacks would race on
				// the current symlink; roll back once after every hook has finished
				g.Go(func() error {
					return d.execHook(sshClient, finalDir, cmd)
				})
			}
			if err := g.Wait(); err != nil {
				return d.rollbackAfterHook(sshClient, err, rollbackLock)
			}
		}
	}

	return nil
}

// executePreDeployLocal runs pre_deploy_local hooks locally; aborts deploy on failure.
// A parallel: block runs its commands at the same time (tests and linters of a
// repo), as in the other hooks; the deploy waits for all of them.
func (d *Deployer) executePreDeployLocal() error {
	if len(d.env.PreDeployLocal) == 0 {
		return nil
	}

	d.log.Info("Running pre_deploy_local hooks...")
	for _, hookConfig := range d.env.PreDeployLocal {
		if hookConfig.Command != "" {
			if err := d.runPreDeployLocal(hookConfig.Command); err != nil {
				return err
			}
			continue
		}
		var g errgroup.Group
		for _, cmd := range hookConfig.Parallel {
			g.Go(func() error { return d.runPreDeployLocal(cmd) })
		}
		if err := g.Wait(); err != nil {
			return err
		}
	}
	return nil
}

func (d *Deployer) runPreDeployLocal(cmd string) error {
	d.log.Info("  Local: %s", cmd)
	var outBuf bytes.Buffer
	c := exec.Command("sh", "-c", cmd)
	c.Dir = d.repoPath
	c.Stdout = &outBuf
	c.Stderr = &outBuf
	if err := c.Run(); err != nil {
		d.log.Error("pre_deploy_local hook failed: %s\nOutput: %s", cmd, outBuf.String())
		return fmt.Errorf("pre_deploy_local hook failed: %s: %w", cmd, err)
	}
	d.log.Info("  Output (%s): %s", cmd, strings.TrimSpace(outBuf.String()))
	return nil
}

// executePreDeployServer runs pre_deploy_server hooks on the remote; never aborts deploy.
func (d *Deployer) executePreDeployServer(sshClient *ssh.Client, finalDir string) {
	if len(d.env.PreDeployServer) == 0 {
		return
	}

	d.log.Info("Running pre_deploy_server hooks (non-fatal)...")
	for _, hookConfig := range d.env.PreDeployServer {
		if hookConfig.Command != "" {
			if err := d.runHook(sshClient, finalDir, hookConfig.Command, nil); err != nil {
				d.log.Warn("pre_deploy_server hook failed (continuing): %v", err)
			}
		} else if len(hookConfig.Parallel) > 0 {
			var g errgroup.Group
			for _, h := range hookConfig.Parallel {
				cmd := h
				g.Go(func() error {
					return d.runHook(sshClient, finalDir, cmd, nil)
				})
			}
			if err := g.Wait(); err != nil {
				d.log.Warn("pre_deploy_server parallel hook failed (continuing): %v", err)
			}
		}
	}
}

// ReleaseBefore returns the newest release older than current ("" if none): after a
// rollback, another one goes further back, not forward. Names sort by time.
func ReleaseBefore(releases []string, current string) string {
	state.SortReleases(releases)
	for _, r := range releases {
		if r < current {
			return r
		}
	}
	return ""
}

func (d *Deployer) Rollback() error {
	if d.env.Local {
		return errLocalUnsupported("rollback")
	}

	d.log.Info("Rolling back %s...", d.envName)

	// Connect to remote
	sshClient, err := ssh.NewClient(&d.env.SSH, d.log)
	if err != nil {
		return verserrors.Wrap(err)
	}
	defer sshClient.Close()

	// Read current symlink
	currentSymlink := filepath.ToSlash(filepath.Join(d.env.RemotePath, "current"))
	currentTarget, err := sshClient.ReadSymlink(currentSymlink)
	if err != nil {
		return fmt.Errorf("failed to read current symlink: %w", err)
	}

	d.log.Info("Current release: %s", filepath.Base(currentTarget))

	// List all releases
	releasesDir := filepath.ToSlash(filepath.Join(d.env.RemotePath, "releases"))
	releases, err := sshClient.ListReleases(releasesDir)
	if err != nil {
		return err
	}

	if len(releases) < 2 {
		return fmt.Errorf("no previous release to rollback to")
	}

	currentRelease := filepath.Base(currentTarget)
	previousRelease := ReleaseBefore(releases, currentRelease)
	if previousRelease == "" {
		return fmt.Errorf("no release older than %s to roll back to", currentRelease)
	}

	d.log.Info("Rolling back to: %s", previousRelease)

	// Switch symlink
	relativeTarget := filepath.ToSlash(filepath.Join("releases", previousRelease))
	err = sshClient.CreateSymlink(relativeTarget, currentSymlink)
	if hErr := RecordRollback(sshClient, d.env.RemotePath, previousRelease, err); hErr != nil {
		d.log.Warn("Could not update the deploy history: %v", hErr)
	}
	if err != nil {
		return err
	}

	// Reload services (clears PHP-FPM's cached realpath of current) and restart services
	d.afterRollback(sshClient)

	d.log.Success("Rollback successful!")
	return nil
}

// Status shows deployment status
func (d *Deployer) Status() error {
	if d.env.Local {
		return errLocalUnsupported("status")
	}

	d.log.Info("Status for %s:", d.envName)

	// Connect to remote
	sshClient, err := ssh.NewClient(&d.env.SSH, d.log)
	if err != nil {
		return verserrors.Wrap(err)
	}
	defer sshClient.Close()

	// Read current symlink
	currentSymlink := filepath.ToSlash(filepath.Join(d.env.RemotePath, "current"))
	currentTarget, err := sshClient.ReadSymlink(currentSymlink)
	if err != nil {
		d.log.Info("No active deployment")
		return nil
	}

	d.log.Info("Current release: %s", filepath.Base(currentTarget))

	// List all releases
	releasesDir := filepath.ToSlash(filepath.Join(d.env.RemotePath, "releases"))
	releases, err := sshClient.ListReleases(releasesDir)
	if err != nil {
		return err
	}

	d.log.Info("Available releases: %d", len(releases))
	for _, release := range releases {
		marker := " "
		if release == filepath.Base(currentTarget) {
			marker = "→"
		}
		d.log.Info("  %s %s", marker, release)
	}

	return nil
}

// calculateDirectorySize calculates the total size of a directory
func (d *Deployer) calculateDirectorySize(dirPath string) (int64, error) {
	return fsutil.CalculateDirSize(dirPath)
}

// validateLocalTools checks if necessary build tools are available on the system
func (d *Deployer) validateLocalTools() error {
	var g errgroup.Group

	// Check PHP tools
	if d.env.Builds.PHP.Enabled {
		g.Go(func() error {
			cmd := "composer"
			if d.env.Builds.PHP.ComposerCommand != "" {
				parts := strings.Fields(d.env.Builds.PHP.ComposerCommand)
				if len(parts) > 0 {
					cmd = parts[0]
				}
			}
			if _, err := exec.LookPath(cmd); err != nil {
				return verserrors.New(verserrors.CodeBuildFailed,
					fmt.Sprintf("PHP build tool '%s' not found", cmd),
					fmt.Sprintf("Install %s or ensure it is in your PATH.", cmd), nil)
			}
			return nil
		})
	}

	// Check Go tools
	if d.env.Builds.Go.Enabled {
		g.Go(func() error {
			if _, err := exec.LookPath("go"); err != nil {
				return verserrors.New(verserrors.CodeBuildFailed,
					"Go compiler not found",
					"Install Go (https://golang.org/dl/) and ensure it is in your PATH.", nil)
			}
			return nil
		})
	}

	// Check Frontend tools
	if d.env.Builds.Frontend.Enabled {
		g.Go(func() error {
			tools := []string{}
			if t := commandTool(d.env.Builds.Frontend.NPMCommand); t != "" {
				tools = append(tools, t)
			}
			if t := commandTool(d.env.Builds.Frontend.CompileCommand); t != "" && !strings.HasPrefix(t, "./") && !strings.HasPrefix(t, ".\\") {
				tools = append(tools, t)
			}

			for _, tool := range tools {
				if _, err := exec.LookPath(tool); err != nil {
					return verserrors.New(verserrors.CodeBuildFailed,
						fmt.Sprintf("Frontend build tool '%s' not found", tool),
						fmt.Sprintf("Install %s (npm, pnpm, yarn, etc.) and ensure it is in your PATH.", tool), nil)
				}
			}
			return nil
		})
	}

	return g.Wait()
}

var envAssignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// commandTool is the program a shell command runs: its first word after leading
// VAR=value assignments ("NODE_ENV=production npm run build" → npm).
func commandTool(cmd string) string {
	for _, w := range strings.Fields(cmd) {
		if !envAssignRe.MatchString(w) {
			return w
		}
	}
	return ""
}

// handleSharedPaths manages symbolic links for persistent directories
func (d *Deployer) handleSharedPaths(sshClient *ssh.Client, releaseDir string) error {
	if len(d.env.SharedPaths) == 0 {
		return nil
	}

	d.log.Info("Linking shared directories...")
	sharedBase := filepath.ToSlash(filepath.Join(d.env.RemotePath, "shared"))

	script := sharedLinkScript(releaseDir, sharedBase, d.env.SharedPaths)
	if script == "" {
		return nil
	}
	out, err := sshClient.ExecuteCommand(script)
	if err != nil {
		return fmt.Errorf("failed to link shared paths: %w (output: %s)", err, out)
	}
	for _, path := range d.env.SharedPaths {
		d.log.Info("  Linked: %s", path)
	}
	for _, line := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(strings.TrimSpace(line), "new shared file: "); ok {
			d.log.Warn("  Created shared/%s (from the release, %s.example or empty): review it — versa → Shared → Enter → e", p, p)
		}
	}
	return nil
}

// insideApp reports whether a cleaned slash path names something inside the app dir.
func insideApp(clean string) bool {
	return clean != "" && clean != "." && clean != ".." && !strings.HasPrefix(clean, "../") && !strings.HasPrefix(clean, "/")
}

// sharedLinkScript replaces each shared path in releaseDir/app with a symlink into
// sharedBase, in one script; any failing step aborts it. Existing shared targets
// (files like .env included) are left untouched. A missing one is seeded once: from the
// release (Laravel's storage/, a default config.json), else from <path>.example
// (.env.example), else an empty .env* file; anything else becomes an empty directory.
func sharedLinkScript(releaseDir, sharedBase string, paths []string) string {
	var script []string
	for _, path := range paths {
		// Clean the path to avoid directory traversal or trailing slashes
		cleanPath := filepath.ToSlash(filepath.Clean(path))
		if !insideApp(cleanPath) {
			continue // Security: don't allow escaping (or replacing) the app dir
		}
		sharedPath := filepath.ToSlash(filepath.Join(sharedBase, cleanPath))
		releasePath := filepath.ToSlash(filepath.Join(releaseDir, "app", cleanPath))
		// New shared dirs (uploads, logs, cache) are group-writable: the web server
		// writes there through the project's setgid group (www-data). Seeded secrets
		// files are 0640: the deploy user writes them, the web server only reads.
		fallback := fmt.Sprintf("mkdir %[1]s && chmod g+w %[1]s", ssh.ShellQuote(sharedPath))
		if strings.HasPrefix(filepath.Base(cleanPath), ".env") {
			fallback = fmt.Sprintf(": > %[1]s && chmod 640 %[1]s", ssh.ShellQuote(sharedPath))
		}
		seed := fmt.Sprintf(`mkdir -p %[3]s && if [ -e %[2]s ] && [ ! -L %[2]s ]; then cp -a %[2]s %[1]s && { [ -f %[1]s ] || chmod -R g+w %[1]s; }; elif [ -f %[2]s.example ]; then cp %[2]s.example %[1]s && chmod 640 %[1]s; else %[4]s; fi && { [ ! -f %[1]s ] || echo "new shared file: "%[5]s; }`,
			ssh.ShellQuote(sharedPath), ssh.ShellQuote(releasePath), ssh.ShellQuote(filepath.ToSlash(filepath.Dir(sharedPath))), fallback, ssh.ShellQuote(cleanPath))
		script = append(script, fmt.Sprintf("{ [ -e %[1]s ] || [ -L %[1]s ] || { %[4]s; }; } && rm -rf -- %[2]s && mkdir -p %[3]s && ln -sfn %[1]s %[2]s",
			ssh.ShellQuote(sharedPath), ssh.ShellQuote(releasePath), ssh.ShellQuote(filepath.ToSlash(filepath.Dir(releasePath))), seed))
	}
	return strings.Join(script, " &&\n")
}

// hookCmd runs hook from appPath in the user's login shell. When the server has a
// usable `timeout`, the limit is also enforced remotely: OpenSSH before 7.9 ignores the
// SIGKILL sent when the local timer fires, which would leave the hook running.
func (d *Deployer) hookCmd(appPath, hook string, limit time.Duration) string {
	if d.server != nil && d.server.Has("timeout") {
		// gnutimeout first: uutils' timeout (Ubuntu 25.10+) kills only the shell, leaving
		// the hook's children running; GNU timeout kills the whole process group
		hook = fmt.Sprintf(`"$(command -v gnutimeout || echo timeout)" -s KILL %d "$SHELL" -c %s`, int(limit.Seconds()), ssh.ShellQuote(hook))
	}
	return "cd " + ssh.ShellQuote(appPath) + " && " + provision.ProjectPATH(d.env.RemotePath) + hook
}

// reuseSnippet hardlinks the first existing source to dst unless dst already exists,
// printing dst when it does.
func reuseSnippet(dst string, sources ...string) string {
	q := make([]string, len(sources))
	for i, src := range sources {
		q[i] = ssh.ShellQuote(src)
	}
	d := ssh.ShellQuote(dst)
	return fmt.Sprintf(`if [ ! -e %[1]s ]; then for s in %[2]s; do if [ -e "$s" ]; then { mkdir -p %[3]s && cp -al -- "$s" %[1]s && echo %[1]s; } || exit 1; break; fi; done; fi`,
		d, strings.Join(q, " "), ssh.ShellQuote(filepath.ToSlash(filepath.Dir(dst))))
}

// reuseDependencies attempts to recover vendor/node_modules and other build assets from previous release using hardlinks
func (d *Deployer) reuseDependencies(sshClient *ssh.Client, previousVersion, finalDir string, cs *changeset.ChangeSet) error {
	if previousVersion == "" {
		return nil
	}

	// Every reuse is a shell snippet; all of them run in one round-trip at the end.
	var script []string
	releases := filepath.ToSlash(filepath.Join(d.env.RemotePath, "releases", previousVersion))

	// reusePath hardlinks app/<projectRoot>/<relPath> from the previous release
	// (or its legacy pre-app/ location) when the new release lacks it.
	reusePath := func(projectRoot, relPath string) error {
		newPath := filepath.ToSlash(filepath.Join(finalDir, "app", projectRoot, relPath))
		script = append(script, reuseSnippet(newPath,
			filepath.ToSlash(filepath.Join(releases, "app", projectRoot, relPath)),
			filepath.ToSlash(filepath.Join(releases, projectRoot, relPath))))
		return nil
	}

	// Reuse release-level path (outside app/), e.g. bin/app for Go
	reuseReleasePath := func(relPath string) error {
		newPath := filepath.ToSlash(filepath.Join(finalDir, relPath))
		script = append(script, reuseSnippet(newPath, filepath.ToSlash(filepath.Join(releases, relPath))))
		return nil
	}

	// PHP
	if d.env.Builds.PHP.Enabled && !cs.ComposerChanged {
		// Always include vendor (composer.json's vendor-dir) if not explicitly in ReusablePaths
		paths := d.env.Builds.PHP.ReusablePaths
		vendor := filepath.ToSlash(composerVendorDir(filepath.Join(d.repoPath, d.env.Builds.PHP.ProjectRoot)))
		if !slices.Contains(paths, vendor) {
			paths = append(slices.Clip(paths), vendor)
		}

		for _, p := range paths {
			if err := reusePath(d.env.Builds.PHP.ProjectRoot, p); err != nil {
				return err
			}
		}
	}

	// Frontend
	if d.env.Builds.Frontend.Enabled && !cs.PackageChanged {
		// Always include node_modules if not explicitly in ReusablePaths
		paths := d.env.Builds.Frontend.ReusablePaths
		hasNodeModules := false
		for _, p := range paths {
			if p == "node_modules" {
				hasNodeModules = true
				break
			}
		}
		if !hasNodeModules {
			paths = append(paths, "node_modules")
		}

		for _, p := range paths {
			if err := reusePath(d.env.Builds.Frontend.ProjectRoot, p); err != nil {
				return err
			}
		}
	}

	// Go
	if d.env.Builds.Go.Enabled && !cs.GoModChanged && len(cs.GoFiles) == 0 {
		goBinary := filepath.ToSlash(filepath.Join(d.env.Builds.Go.DeployPath, d.env.Builds.Go.BinaryName))
		if err := reuseReleasePath(goBinary); err != nil {
			return err
		}
	}

	// Python
	if d.env.Builds.Python.Enabled && !cs.RequirementsChanged {
		paths := d.env.Builds.Python.ReusablePaths
		hasVenv := false
		for _, p := range paths {
			if p == d.env.Builds.Python.VenvPath {
				hasVenv = true
				break
			}
		}
		if !hasVenv && d.env.Builds.Python.VenvPath != "" {
			paths = append(paths, d.env.Builds.Python.VenvPath)
		}

		if d.env.Builds.Python.BuildBinary && d.env.Builds.Python.BinaryName != "" {
			paths = append(paths, d.env.Builds.Python.BinaryName)
		}

		for _, p := range paths {
			if err := reusePath(d.env.Builds.Python.ProjectRoot, p); err != nil {
				return err
			}
		}
	}

	if len(script) == 0 {
		return nil
	}
	out, err := sshClient.ExecuteCommand(strings.Join(script, "\n"))
	if err != nil {
		return fmt.Errorf("failed to reuse paths from previous release: %w (output: %s)", err, out)
	}
	for _, line := range strings.Split(out, "\n") {
		if line != "" {
			d.log.Info("  Reused: %s", line)
		}
	}
	return nil
}

func (d *Deployer) validateRuntimeArtifacts(sshClient *ssh.Client, finalDir string, cs *changeset.ChangeSet) error {
	if d.env.Builds.Go.Enabled {
		binPath := filepath.ToSlash(filepath.Join(finalDir, d.env.Builds.Go.DeployPath, d.env.Builds.Go.BinaryName))
		exists, err := sshClient.FileExists(binPath)
		if err != nil {
			return fmt.Errorf("failed to verify Go binary on release: %w", err)
		}
		if !exists {
			return verserrors.New(
				verserrors.CodeBuildFailed,
				fmt.Sprintf("release is missing required Go binary: %s", binPath),
				"Ensure Go build is enabled and/or reuse from previous release succeeds.",
				nil,
			)
		}
	}

	if d.env.Builds.Python.Enabled {
		projectRoot := d.env.Builds.Python.ProjectRoot
		appDir := filepath.ToSlash(filepath.Join(finalDir, "app", projectRoot))

		if d.env.Builds.Python.BuildBinary {
			binPath := filepath.ToSlash(filepath.Join(appDir, d.env.Builds.Python.BinaryName))
			exists, err := sshClient.FileExists(binPath)
			if err != nil {
				return fmt.Errorf("failed to verify Python binary on release: %w", err)
			}
			if !exists {
				return verserrors.New(
					verserrors.CodeBuildFailed,
					fmt.Sprintf("release is missing required Python binary: %s", binPath),
					"Set python.build_binary correctly and ensure PyInstaller build succeeds.",
					nil,
				)
			}
		}

		if d.env.Builds.Python.WebServer {
			scriptPath := filepath.ToSlash(filepath.Join(appDir, "run_server.sh"))
			exists, err := sshClient.FileExists(scriptPath)
			if err != nil {
				return fmt.Errorf("failed to verify Python run script on release: %w", err)
			}
			if !exists {
				return verserrors.New(
					verserrors.CodeBuildFailed,
					fmt.Sprintf("release is missing required Python run script: %s", scriptPath),
					"Enable python.web_server with a valid entry_point or run_command.",
					nil,
				)
			}
		}

		// If Python files changed but requirements did not, verify configured reusable runtime paths when present.
		if cs != nil && len(cs.PythonFiles) > 0 && !cs.RequirementsChanged {
			for _, reusable := range d.env.Builds.Python.ReusablePaths {
				reusablePath := filepath.ToSlash(filepath.Join(appDir, reusable))
				exists, err := sshClient.FileExists(reusablePath)
				if err != nil {
					return fmt.Errorf("failed to verify Python reusable path %s: %w", reusablePath, err)
				}
				if !exists {
					d.log.Warn("Python reusable path not found in release: %s", reusablePath)
				}
			}
		}
	}

	if d.env.Builds.PHP.Enabled {
		phpRoot := d.env.Builds.PHP.ProjectRoot
		phpVendorPath := filepath.ToSlash(filepath.Join(finalDir, "app", phpRoot, composerVendorDir(filepath.Join(d.repoPath, phpRoot))))
		exists, err := sshClient.FileExists(phpVendorPath)
		if err != nil {
			return fmt.Errorf("failed to verify PHP vendor path on release: %w", err)
		}
		if !exists {
			return verserrors.New(
				verserrors.CodeBuildFailed,
				fmt.Sprintf("release is missing required PHP dependencies: %s", phpVendorPath),
				"Ensure composer install ran successfully or vendor was reused from previous release.",
				nil,
			)
		}
	}

	return nil
}

// handlePreservedPaths restores files/directories from the previous release that should NOT be updated
func (d *Deployer) handlePreservedPaths(sshClient *ssh.Client, previousVersion, finalDir string) error {
	if len(d.env.PreservedPaths) == 0 || previousVersion == "" {
		return nil
	}

	d.log.Info("Restoring preserved paths (locking to server version)...")
	releases := filepath.ToSlash(filepath.Join(d.env.RemotePath, "releases", previousVersion))
	script := preserveScript(releases, finalDir, d.env.PreservedPaths)
	out, err := sshClient.ExecuteCommand(script)
	if err != nil {
		return fmt.Errorf("failed to preserve paths: %w (output: %s)", err, out)
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if status, path, _ := strings.Cut(line, " "); status == "ok" {
			d.log.Info("  Preserved: %s (restored from previous release)", path)
		} else if status == "missing" {
			d.log.Warn("  Could not preserve %s: source not found in previous release", path)
		}
	}
	return nil
}

// preserveScript copies each path from prevRelease/app (or the legacy release root)
// over whatever came in the artifact; prints "ok <path>" or "missing <path>".
func preserveScript(prevRelease, finalDir string, paths []string) string {
	var script []string
	for _, path := range paths {
		cleanPath := filepath.ToSlash(filepath.Clean(path))
		if !insideApp(cleanPath) {
			continue // config validation refuses these; never rm -rf outside the app dir
		}
		script = append(script, fmt.Sprintf(`f=; for s in %s %s; do if [ -e "$s" ]; then f=$s; break; fi; done
if [ -n "$f" ]; then { rm -rf -- %[3]s && mkdir -p %[5]s && cp -rfp -- "$f" %[3]s; } || exit 1; echo ok %[4]s; else echo missing %[4]s; fi`,
			ssh.ShellQuote(prevRelease+"/app/"+cleanPath), ssh.ShellQuote(prevRelease+"/"+cleanPath),
			ssh.ShellQuote(filepath.ToSlash(filepath.Join(finalDir, "app", cleanPath))), ssh.ShellQuote(cleanPath),
			ssh.ShellQuote(filepath.ToSlash(filepath.Dir(filepath.Join(finalDir, "app", cleanPath))))))
	}
	return strings.Join(script, "\n")
}

// ReloadServices connects to the remote server and re-executes all services_reload commands.
func (d *Deployer) ReloadServices() error {
	if d.env.Local {
		return errLocalUnsupported("services-reload")
	}
	if len(d.env.ServicesReload) == 0 {
		d.log.Info("No services_reload commands configured")
		return nil
	}

	sshClient, err := ssh.NewClient(&d.env.SSH, d.log)
	if err != nil {
		return verserrors.Wrap(err)
	}
	defer sshClient.Close()

	d.executeServicesReload(sshClient)
	d.log.Success("Services reloaded!")
	return nil
}

// executeServicesReload runs configured service reload commands after symlink switch.
// This is critical for clearing PHP-FPM OPcache/realpath_cache, reloading Apache/Nginx, etc.
// Failures are logged as warnings but do NOT trigger rollback (the symlink is already switched).
func (d *Deployer) executeServicesReload(sshClient *ssh.Client) {
	if len(d.env.ServicesReload) == 0 {
		return
	}

	d.log.Info("Reloading services...")
	reloadTimeout := 30 * time.Second

	for _, cmd := range d.env.ServicesReload {
		d.log.Info("  Executing: %s", cmd)
		output, err := sshClient.ExecuteCommandWithTimeout(cmd, reloadTimeout)
		if err != nil {
			d.log.Warn("  Service reload command failed (non-fatal): %s — %v", cmd, err)
			if output != "" {
				d.log.Warn("  Output: %s", strings.TrimSpace(output))
			}
		} else {
			if output != "" {
				d.log.Info("  Output: %s", strings.TrimSpace(output))
			}
			d.log.Info("  ✓ %s", cmd)
		}
	}
}

// performHealthCheck verifies the application is working after deployment, via an HTTP
// URL and/or a remote command run in the new release's app dir (exit 0 = healthy).
// If the health check fails after all retries, it rolls back to the previous release.
func (d *Deployer) performHealthCheck(previousLock *state.DeployLock, sshClient *ssh.Client, finalDir string) error {
	hc := d.env.HealthCheck
	if hc.URL == "" && hc.Command == "" {
		return nil
	}

	expectedStatus := hc.ExpectedStatus
	if expectedStatus == 0 {
		expectedStatus = 200
	}
	timeout := hc.Timeout
	if timeout <= 0 {
		timeout = 10
	}
	retries := hc.Retries
	if retries <= 0 {
		retries = 3
	}
	retryDelay := hc.RetryDelay
	if retryDelay <= 0 {
		retryDelay = 2
	}

	d.log.Info("Running health check (%d retries)...", retries)
	client := &http.Client{Timeout: time.Duration(timeout) * time.Second}
	probe := func() error {
		if hc.Command != "" {
			cmd := fmt.Sprintf("cd %s && %s%s", ssh.ShellQuote(filepath.ToSlash(filepath.Join(finalDir, "app"))), provision.ProjectPATH(d.env.RemotePath), hc.Command)
			if out, err := sshClient.ExecuteCommandWithTimeout(cmd, time.Duration(timeout)*time.Second); err != nil {
				return fmt.Errorf("command %q failed: %w (output: %s)", hc.Command, err, strings.TrimSpace(out))
			}
		}
		if hc.URL != "" {
			resp, err := client.Get(hc.URL)
			if err != nil {
				return fmt.Errorf("request failed: %w", err)
			}
			resp.Body.Close()
			if resp.StatusCode != expectedStatus {
				return fmt.Errorf("expected status %d, got %d", expectedStatus, resp.StatusCode)
			}
		}
		return nil
	}

	var lastErr error
	for attempt := 1; attempt <= retries; attempt++ {
		if lastErr = probe(); lastErr == nil {
			d.log.Info("  ✓ Health check passed")
			return nil
		}
		lastErr = fmt.Errorf("attempt %d/%d: %w", attempt, retries, lastErr)
		d.log.Warn("  Health check %s", lastErr)
		if attempt < retries {
			time.Sleep(time.Duration(retryDelay) * time.Second)
		}
	}

	d.log.Error("Health check failed after %d attempts", retries)

	// Rollback on health check failure
	if previousLock != nil {
		d.log.Info("Rolling back due to health check failure...")
		if err := d.rollback(sshClient, previousLock); err != nil {
			return fmt.Errorf("health check failed and rollback also failed: %w (health: %v)", err, lastErr)
		}
		// Reload services and restart services after rollback
		d.afterRollback(sshClient)
		return fmt.Errorf("health check failed (rolled back to %s): %w", previousLock.LastDeploy.ReleaseDir, lastErr)
	}

	return fmt.Errorf("health check failed (no previous version for rollback): %w", lastErr)
}

// sendNotification sends a webhook notification about the deployment result.
func (d *Deployer) sendNotification(releaseVersion, commit string, deployErr error, duration time.Duration) {
	if d.env.Notifications.WebhookURL == "" {
		return
	}

	n := d.env.Notifications
	isSuccess := deployErr == nil
	// with on_failure, the first success after a failure is sent too ("recovered")
	recovered := isSuccess && d.prevStatus == "failure" && n.OnFailure
	if isSuccess && !n.OnSuccess && !recovered {
		return
	}
	if !isSuccess && !n.OnFailure {
		return
	}

	status := "success"
	errorMsg, logTail := "", ""
	if recovered {
		status = "recovered"
	}
	if !isSuccess {
		status = "failure"
		errorMsg = deployErr.Error()
		logTail = d.logTail(20)
	}

	// "text" is rendered by Slack and Teams webhooks, "content" by Discord, Telegram.
	text := fmt.Sprintf("[%s] %s → %s: %s (release %s, %.0fs)", strings.ToUpper(status), d.cfg.Project, d.envName, status, releaseVersion, duration.Seconds())
	if len(d.tags) > 0 {
		text += " " + strings.Join(d.tags, ", ")
	}
	if errorMsg != "" {
		text += "\n" + errorMsg
	}
	if logTail != "" {
		text += "\n```\n" + logTail + "\n```"
	}
	if r := []rune(text); len(r) > 3900 { // Telegram's limit is 4096, Discord's 2000 for content
		text = string(r[:3900]) + "…"
	}
	content := text
	if r := []rune(content); len(r) > 1900 {
		content = string(r[:1900]) + "…"
	}

	payload := map[string]interface{}{
		"text":        text,
		"content":     content,
		"project":     d.cfg.Project,
		"environment": d.envName,
		"release":     releaseVersion,
		"commit":      commit,
		"status":      status,
		"error":       errorMsg,
		"duration_s":  duration.Seconds(),
		"timestamp":   time.Now().UTC().Format(time.RFC3339),
		"tags":        d.tags,
		"log_tail":    logTail,
	}
	if n.ChatID != "" { // Telegram sendMessage; other fields are ignored there
		payload["chat_id"] = n.ChatID
	}

	body, err := json.Marshal(payload)
	if err != nil {
		d.log.Warn("Failed to marshal notification payload: %v", err)
		return
	}

	// No redirects: the payload (with remote error output) goes only to the URL configured.
	httpClient := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := httpClient.Post(d.env.Notifications.WebhookURL, "application/json", bytes.NewReader(body))
	if err != nil {
		d.log.Warn("Failed to send deployment notification: %v", err)
		return
	}
	resp.Body.Close()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		d.log.Info("Deployment notification sent (%s)", status)
	} else {
		d.log.Warn("Deployment notification returned status %d", resp.StatusCode)
	}
}

// RollbackTo rolls back to a specific release version
func (d *Deployer) RollbackTo(targetVersion string) error {
	if d.env.Local {
		return errLocalUnsupported("rollback")
	}

	d.log.Info("Rolling back %s to version %s...", d.envName, targetVersion)

	// Connect to remote
	sshClient, err := ssh.NewClient(&d.env.SSH, d.log)
	if err != nil {
		return verserrors.Wrap(err)
	}
	defer sshClient.Close()

	// Validate the target release exists
	releasesDir := filepath.ToSlash(filepath.Join(d.env.RemotePath, "releases"))
	releases, err := sshClient.ListReleases(releasesDir)
	if err != nil {
		return err
	}

	found := false
	for _, r := range releases {
		if r == targetVersion {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("release %s not found on server (available: %s)", targetVersion, strings.Join(releases, ", "))
	}

	// Switch symlink
	currentSymlink := filepath.ToSlash(filepath.Join(d.env.RemotePath, "current"))
	absoluteTarget := filepath.ToSlash(filepath.Join(d.env.RemotePath, "releases", targetVersion))
	err = sshClient.CreateSymlink(absoluteTarget, currentSymlink)
	if hErr := RecordRollback(sshClient, d.env.RemotePath, targetVersion, err); hErr != nil {
		d.log.Warn("Could not update the deploy history: %v", hErr)
	}
	if err != nil {
		return err
	}

	// Reload services and restart services after rollback
	d.afterRollback(sshClient)

	d.log.Success("Rollback to %s successful!", targetVersion)
	return nil
}

// RunHooks executes specific hooks against the currently active release.
// If indices is nil or empty, all post_deploy hooks are executed.
func (d *Deployer) RunHooks(indices []int) error {
	if d.env.Local {
		return errLocalUnsupported("hooks")
	}

	d.log.Info("Re-executing hooks on %s...", d.envName)

	sshClient, err := ssh.NewClient(&d.env.SSH, d.log)
	if err != nil {
		return verserrors.Wrap(err)
	}
	defer sshClient.Close()

	// Find the active release directory
	currentSymlink := filepath.ToSlash(filepath.Join(d.env.RemotePath, "current"))
	currentTarget, err := sshClient.ReadSymlink(currentSymlink)
	if err != nil {
		return fmt.Errorf("failed to read current symlink: %w", err)
	}

	d.log.Info("Active release: %s", filepath.Base(currentTarget))

	// Resolve absolute path — currentTarget may be relative (releases/xxx)
	var finalDir string
	if strings.HasPrefix(currentTarget, "/") {
		finalDir = currentTarget
	} else {
		finalDir = filepath.ToSlash(filepath.Join(d.env.RemotePath, currentTarget))
	}

	hooks := d.env.PostDeploy
	if len(hooks) == 0 {
		d.log.Info("No post_deploy hooks configured")
		return nil
	}

	// If specific indices are provided, filter hooks
	if len(indices) > 0 {
		var selected []config.HookConfig
		for _, idx := range indices {
			if idx < 0 || idx >= len(hooks) {
				return fmt.Errorf("hook index %d out of range (0-%d)", idx, len(hooks)-1)
			}
			selected = append(selected, hooks[idx])
		}
		hooks = selected
	}

	hookTimeout := time.Duration(d.env.HookTimeout) * time.Second
	if hookTimeout <= 0 {
		hookTimeout = 300 * time.Second
	}

	for _, hookConfig := range hooks {
		if hookConfig.Command != "" {
			appPath := filepath.ToSlash(filepath.Join(finalDir, "app"))
			wrappedHook := d.hookCmd(appPath, hookConfig.Command, hookTimeout)
			d.log.Info("Executing: %s", hookConfig.Command)
			output, err := sshClient.ExecuteCommandWithTimeout(wrappedHook, hookTimeout)
			if err != nil {
				d.log.Error("Hook failed: %s — %v", hookConfig.Command, err)
				if output != "" {
					d.log.Error("Output: %s", strings.TrimSpace(output))
				}
				return fmt.Errorf("hook failed: %w", err)
			}
			if output != "" {
				d.log.Info("Output: %s", strings.TrimSpace(output))
			}
		} else if len(hookConfig.Parallel) > 0 {
			var g errgroup.Group
			d.log.Info("Executing parallel hook group (%d commands)...", len(hookConfig.Parallel))
			for _, h := range hookConfig.Parallel {
				cmd := h
				appPath := filepath.ToSlash(filepath.Join(finalDir, "app"))
				g.Go(func() error {
					wrappedHook := d.hookCmd(appPath, cmd, hookTimeout)
					d.log.Info("Executing: %s", cmd)
					output, hookErr := sshClient.ExecuteCommandWithTimeout(wrappedHook, hookTimeout)
					if hookErr != nil {
						return fmt.Errorf("hook %q failed: %w", cmd, hookErr)
					}
					if output != "" {
						d.log.Info("Output [%s]: %s", cmd, strings.TrimSpace(output))
					}
					return nil
				})
			}
			if err := g.Wait(); err != nil {
				return err
			}
		}
	}

	d.log.Success("Hooks executed successfully!")
	return nil
}

// ExecRemoteCommand executes an arbitrary command on the remote server
func (d *Deployer) ExecRemoteCommand(command string) (string, error) {
	if d.env.Local {
		return "", errLocalUnsupported("exec")
	}

	sshClient, err := ssh.NewClient(&d.env.SSH, d.log)
	if err != nil {
		return "", verserrors.Wrap(err)
	}
	defer sshClient.Close()

	timeout := time.Duration(d.env.HookTimeout) * time.Second
	if timeout <= 0 {
		timeout = 300 * time.Second
	}

	output, err := sshClient.ExecuteCommandWithTimeout(provision.ProjectPATH(d.env.RemotePath)+command, timeout)
	if err != nil {
		return output, err
	}
	return output, nil
}

// composerVendorDir returns composer.json's config.vendor-dir relative to dir ("vendor"
// when unset or unreadable).
func composerVendorDir(dir string) string {
	var c struct {
		Config struct {
			VendorDir string `json:"vendor-dir"`
		} `json:"config"`
	}
	data, err := os.ReadFile(filepath.Join(dir, "composer.json"))
	if err != nil || json.Unmarshal(data, &c) != nil || c.Config.VendorDir == "" {
		return "vendor"
	}
	return filepath.Clean(c.Config.VendorDir)
}
