package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nov12/backupload/internal/config"
)

const plainHashAlgorithm = "sha256"

// Engine coordinates archive creation, encryption and uploads.
type Engine struct {
	logger *leveledLogger
	loc    *time.Location

	// Per-run fields, set by Run.
	store     *StateStore
	state     *State
	tmpDir    string
	dryRunDir string
}

// RunOptions controls runtime behavior for CLI run commands.
type RunOptions struct {
	OnlyTasks       map[string]struct{}
	DryRun          bool
	ContinueOnError bool
	// PendingOnly skips collecting/archiving entirely and only (re)uploads
	// archives already waiting in pending_dir. Tasks without pending archives
	// are skipped. Combined with DryRun it only lists what would be uploaded.
	// Sync tasks only upload the files the last run could not upload.
	PendingOnly bool
	// Mode limits the run to tasks of this mode (config.ModeArchive or
	// config.ModeSync); "" runs both.
	Mode string
}

// selects reports whether the options run the task.
func (o RunOptions) selects(task config.ResolvedTask) bool {
	if !task.Enabled || (o.Mode != "" && task.Mode != o.Mode) {
		return false
	}
	_, named := o.OnlyTasks[task.Name]
	return named || len(o.OnlyTasks) == 0
}

// NewEngine creates a new execution engine writing logs to the supplied writer.
func NewEngine(writer io.Writer, level string) *Engine {
	return &Engine{logger: newLeveledLogger(writer, level), loc: time.Local}
}

// SetTimezone sets the timezone used for log timestamps and filename {date}/{time} templates.
// loc must not be nil. Call before Run.
func (e *Engine) SetTimezone(loc *time.Location) {
	if loc == nil {
		return
	}
	e.loc = loc
	e.logger.loc = loc
}

// Run executes the selected tasks: first the archive tasks with the full
// backup pipeline, under the run lock of work_dir, then the sync tasks, each
// under its own lock. So a sync never keeps archives from being made, or the
// other way round, when they are started at the same time.
//
// Execution is intentionally sequential to avoid sudden CPU/bandwidth spikes
// during compression and uploads. Cancelling ctx (Ctrl-C / SIGTERM) stops at
// the next safe point; state is saved and unfinished uploads stay pending.
func (engine *Engine) Run(ctx context.Context, cfg config.Config, options RunOptions) error {
	resolvedTasks, err := config.ResolveTasks(cfg)
	if err != nil {
		return err
	}
	engine.logger.Debugf("engine run: resolved %d task(s), work_dir=%s state_file=%s pending_only=%t dry_run=%t",
		len(resolvedTasks), cfg.Global.WorkDir, cfg.Global.StateFile, options.PendingOnly, options.DryRun)

	var archives, syncs []config.ResolvedTask
	for _, task := range resolvedTasks {
		switch {
		case !options.selects(task):
		case task.IsSync():
			syncs = append(syncs, task)
		default:
			archives = append(archives, task)
		}
	}
	if options.Mode != "" && len(archives)+len(syncs) == 0 {
		engine.logger.Warnf("no enabled task has mode = %q, nothing to run", options.Mode)
		return nil
	}

	var taskErrors []error
	succeeded, busy := 0, 0
	if len(archives) > 0 || len(syncs) == 0 {
		var err error
		succeeded, taskErrors, err = engine.runArchiveTasks(ctx, cfg, resolvedTasks, archives, options)
		if err != nil {
			if len(syncs) == 0 || !options.ContinueOnError {
				return err
			}
			taskErrors = append(taskErrors, err)
			engine.logger.Errorf("%s", err.Error())
		}
	}
	for _, task := range syncs {
		if ctx.Err() != nil || (len(taskErrors) > 0 && !options.ContinueOnError) {
			break
		}
		err := engine.runSyncTask(ctx, cfg, task, options)
		if errors.Is(err, errLocked) {
			// Expected with frequent syncs: the one in progress does the work.
			engine.logger.Infof("task %s: skipped, a sync of this task is still in progress", task.Name)
			busy++
			continue
		}
		if err != nil {
			taskErr := fmt.Errorf("task %s failed: %w", task.Name, err)
			taskErrors = append(taskErrors, taskErr)
			engine.logger.Errorf("%s", taskErr.Error())
			continue
		}
		succeeded++
	}

	if ctx.Err() != nil {
		unfinished := "unfinished uploads stay in pending_dir"
		if len(archives) == 0 && len(syncs) > 0 {
			unfinished = "the next run uploads the remaining files"
		}
		taskErrors = append(taskErrors, fmt.Errorf("run interrupted (%v): state saved, %s", context.Cause(ctx), unfinished))
	}
	summary := fmt.Sprintf("run finished: %d task(s) succeeded", succeeded)
	if busy > 0 {
		summary += fmt.Sprintf(", %d skipped (already in progress)", busy)
	}
	if len(taskErrors) > 0 {
		engine.logger.Infof("%s, %d error(s)", summary, len(taskErrors))
		return errors.Join(taskErrors...)
	}
	engine.logger.Infof("%s", summary)
	return nil
}

// runArchiveTasks runs the given archive tasks under the run lock. allTasks
// are the tasks of the config, for migrating files of earlier versions. err
// means that no task could run, e.g. because another run is in progress.
func (engine *Engine) runArchiveTasks(ctx context.Context, cfg config.Config, allTasks, tasks []config.ResolvedTask, options RunOptions) (succeeded int, taskErrors []error, err error) {
	workDir := cfg.Global.WorkDir
	if strings.TrimSpace(workDir) == "" {
		workDir = "."
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return 0, nil, fmt.Errorf("create work_dir %q: %w", workDir, err)
	}
	lock, err := acquireRunLock(workDir)
	if err != nil {
		return 0, nil, err
	}
	defer lock.Release()

	// Anything left in tmp is from a crashed run (we hold the lock).
	engine.tmpDir = filepath.Join(workDir, "tmp")
	engine.dryRunDir = filepath.Join(workDir, "dry-run")
	_ = os.RemoveAll(engine.tmpDir)
	if err := os.MkdirAll(engine.tmpDir, 0o755); err != nil {
		return 0, nil, fmt.Errorf("create temp dir: %w", err)
	}
	defer os.RemoveAll(engine.tmpDir)

	if err := engine.prepareLocalPaths(cfg, tasks); err != nil {
		return 0, nil, err
	}

	stateStore := NewStateStore(cfg.Global.StateFile)
	state, err := stateStore.Load()
	if err != nil {
		return 0, nil, fmt.Errorf("load state: %w", err)
	}
	engine.store, engine.state = stateStore, &state

	if state.Version < currentStateVersion {
		base := cfg.PathBase
		if base == "" {
			base = cfg.Dir
		}
		engine.absolutizeStatePaths(base, &state)
		if state.Version < 2 {
			engine.migrateLegacyLayout(cfg, allTasks, &state)
		}
		state.Version = currentStateVersion
		if err := stateStore.Save(state); err != nil {
			return 0, nil, fmt.Errorf("save migrated state: %w", err)
		}
	}

	if options.DryRun && !options.PendingOnly {
		_ = os.RemoveAll(engine.dryRunDir)
	}

	for _, task := range tasks {
		if ctx.Err() != nil {
			break
		}

		started := time.Now()
		err := engine.runTask(ctx, cfg, task, options)
		if !options.DryRun {
			engine.recordResult(ctx, task.Name, started, err)
		}
		if err != nil {
			taskErr := fmt.Errorf("task %s failed: %w", task.Name, err)
			taskErrors = append(taskErrors, taskErr)
			engine.logger.Errorf("%s", taskErr.Error())
			if !options.ContinueOnError {
				break
			}
			continue
		}
		succeeded++
	}

	engine.logger.Debugf("saving state to %s", cfg.Global.StateFile)
	if err := stateStore.Save(state); err != nil {
		taskErrors = append(taskErrors, fmt.Errorf("save state: %w", err))
	}
	return succeeded, taskErrors, nil
}

// recordResult stores the outcome of one task run in the state (saved at the end of Run).
func (engine *Engine) recordResult(ctx context.Context, taskName string, started time.Time, err error) {
	ts := engine.state.Tasks[taskName]
	ts.LastAttemptAt = started
	ts.LastResult, ts.LastError = resultOf(ctx, err)
	engine.state.Tasks[taskName] = ts
}

// resultOf turns the outcome of a task into LastResult and LastError.
func resultOf(ctx context.Context, err error) (result, message string) {
	switch {
	case err == nil:
		return ResultSuccess, ""
	case ctx.Err() != nil:
		return ResultInterrupted, truncateError(err.Error())
	default:
		return ResultFailed, truncateError(err.Error())
	}
}

func truncateError(message string) string {
	if len(message) <= maxStoredError {
		return message
	}
	cut := maxStoredError
	for cut > 0 && !utf8.RuneStart(message[cut]) {
		cut--
	}
	return message[:cut] + "..."
}

// OpenLogFile opens the append-only run log, creating its directory if needed.
func OpenLogFile(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create log directory: %w", err)
	}
	return os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
}

// checkpoint stores ts into the run state and writes the state file, so that
// progress (e.g. one target done) survives a crash or kill.
func (engine *Engine) checkpoint(taskName string, ts *TaskState) {
	if engine.state == nil || engine.store == nil {
		return
	}
	engine.state.Tasks[taskName] = *ts
	if err := engine.store.Save(*engine.state); err != nil {
		engine.logger.Warnf("task %s: checkpoint state save failed: %v", taskName, err)
	}
}

// runTask performs one task: collect files, package, encrypt, upload, then retention.
func (engine *Engine) runTask(ctx context.Context, cfg config.Config, task config.ResolvedTask, options RunOptions) error {
	engine.logger.Infof("task %s: start", task.Name)
	engine.logger.Debugf("task %s: settings compress=%t format=%s encrypt=%t method=%s output_dir=%s pending_dir=%s",
		task.Name, task.Compress, task.ArchiveFormat, task.Encrypt, task.EncryptionMethod, task.OutputDir, task.PendingDir)

	ts := engine.state.Tasks[task.Name]
	defer func() { engine.state.Tasks[task.Name] = ts }()

	if err := engine.scanPending(task, &ts); err != nil {
		return fmt.Errorf("scan pending archives: %w", err)
	}
	engine.logger.Debugf("task %s: %d pending archive(s) in %s", task.Name, len(ts.PendingArchives), task.PendingDir)

	if options.PendingOnly {
		return engine.runPendingOnly(ctx, cfg, task, &ts, options)
	}

	// If encryption is requested but no key is configured, warn and disable encryption for this run.
	if task.Encrypt && !hasEncryptionKey(task) {
		engine.logger.Warnf("task %s: encrypt=true but no encryption key configured, proceeding without encryption", task.Name)
		task.Encrypt = false
	}

	now := time.Now().In(engine.loc)
	fileName := engine.archiveName(task, now, &ts)

	if options.DryRun {
		engine.logger.Infof("task %s: dry-run: building archive without upload or state changes", task.Name)
	} else if containsBaseName(ts.PendingArchives, fileName) {
		engine.logger.Infof("task %s: archive %q is already pending, skip generation and retry upload", task.Name, fileName)
		return engine.flushPending(ctx, cfg, task, &ts)
	}

	engine.logger.Debugf("task %s: collecting files from sources: %v (exclude: %v follow_symlinks=%t)", task.Name, task.Sources, task.Exclude, task.FollowSymlinks)
	entries, skipped, err := collectEntries(task.Sources, task.Exclude, task.FollowSymlinks)
	for _, skippedEntry := range skipped {
		engine.logger.Warnf("SKIP_FILE task=%s path=%s reason=%v", task.Name, skippedEntry.Path, skippedEntry.Err)
	}
	if err != nil {
		return fmt.Errorf("collect entries: %w", err)
	}
	if len(skipped) > 0 {
		engine.logger.Warnf("SKIP_FILE_SUMMARY task=%s skipped=%d", task.Name, len(skipped))
	}
	engine.logger.Debugf("task %s: collected %d file entries", task.Name, len(entries))

	manifest := manifestHash(task, entries)
	unchangedAllowed := !options.DryRun && task.SkipUploadIfUnchanged && ts.LastPlainHash != "" && engine.lastBuildStillAvailable(task, &ts)

	if unchangedAllowed && task.QuickUnchangedCheck && manifest == ts.LastManifestHash {
		due, reason := fullCheckDue(task.FullCheckInterval.Duration, ts.LastFullCheckAt, now)
		if !due {
			engine.logger.Infof("task %s: unchanged (file list, sizes and mtimes match the last archive), skip archiving", task.Name)
			return engine.flushPending(ctx, cfg, task, &ts)
		}
		// The quick check cannot see content changes that keep size and mtime.
		engine.logger.Infof("task %s: file list unchanged, but periodic full check due (%s); archiving to compare content", task.Name, reason)
	}

	plainPath, cleanupPlain, err := engine.buildPlainArtifact(ctx, task, entries)
	if err != nil {
		return fmt.Errorf("build plain artifact: %w", err)
	}
	defer cleanupPlain()

	if plainInfo, statErr := os.Stat(plainPath); statErr == nil {
		engine.logger.Debugf("task %s: plain artifact size=%s path=%s", task.Name, formatBytes(plainInfo.Size()), plainPath)
	}

	plainHash, err := fileSHA256(ctx, plainPath)
	if err != nil {
		return fmt.Errorf("hash plain artifact: %w", err)
	}
	engine.logger.Debugf("task %s: plain artifact %s hash=%s", task.Name, plainHashAlgorithm, plainHash)

	if unchangedAllowed && plainHash == ts.LastPlainHash {
		ts.LastManifestHash = manifest // next run can use the quick check
		ts.LastFullCheckAt = now
		engine.logger.Infof("task %s: unchanged artifact (plain %s), skip upload", task.Name, plainHashAlgorithm)
		return engine.flushPending(ctx, cfg, task, &ts)
	}

	if options.DryRun {
		dryPath, err := engine.materializeFinalArtifact(ctx, task, plainPath, engine.dryRunDir, fileName)
		if err != nil {
			return fmt.Errorf("materialize final artifact: %w", err)
		}
		engine.logger.Infof("task %s: dry-run artifact written to %s (not uploaded, not tracked)", task.Name, dryPath)
		return nil
	}

	engine.logger.Debugf("task %s: materializing final artifact %s (encrypt=%t)", task.Name, fileName, task.Encrypt)
	finalPath, err := engine.materializeFinalArtifact(ctx, task, plainPath, task.PendingDir, fileName)
	if err != nil {
		return fmt.Errorf("materialize final artifact: %w", err)
	}
	if finalInfo, statErr := os.Stat(finalPath); statErr == nil {
		engine.logger.Infof("task %s: archive ready: %s (%s)", task.Name, finalPath, formatBytes(finalInfo.Size()))
	}

	ts.LastHashAlgorithm = plainHashAlgorithm
	ts.LastPlainHash = plainHash
	ts.LastManifestHash = manifest
	ts.LastFullCheckAt = now
	ts.LastBuiltArchive = filepath.Base(finalPath)
	ts.LastBuiltPending = true
	ts.PendingArchives = dedupeArchivePaths(append(ts.PendingArchives, finalPath))
	engine.checkpoint(task.Name, &ts)

	return engine.flushPending(ctx, cfg, task, &ts)
}

// runPendingOnly uploads only the archives already waiting in pending_dir.
func (engine *Engine) runPendingOnly(ctx context.Context, cfg config.Config, task config.ResolvedTask, ts *TaskState, options RunOptions) error {
	if len(ts.PendingArchives) == 0 {
		engine.logger.Infof("task %s: pending-only: no pending archives, nothing to do", task.Name)
		return nil
	}

	for _, archivePath := range ts.PendingArchives {
		size := "?"
		if info, err := os.Stat(archivePath); err == nil {
			size = formatBytes(info.Size())
		}
		done := ""
		if targets := ts.UploadedTargets[filepath.Base(archivePath)]; len(targets) > 0 {
			done = fmt.Sprintf(", already on %d target(s)", len(targets))
		}
		engine.logger.Infof("task %s: pending-only: queued %s (%s%s)", task.Name, archivePath, size, done)
	}

	if options.DryRun {
		engine.logger.Infof("task %s: pending-only + dry-run: %d pending archive(s) would be uploaded, skip upload", task.Name, len(ts.PendingArchives))
		return nil
	}

	return engine.flushPending(ctx, cfg, task, ts)
}

// flushPending uploads every pending archive to every target it has not
// reached yet, moves/deletes fully uploaded archives per keep_archive_mode and
// applies retention. Archives with a failed target stay pending.
func (engine *Engine) flushPending(ctx context.Context, cfg config.Config, task config.ResolvedTask, ts *TaskState) error {
	pending := append([]string(nil), ts.PendingArchives...)
	var uploadErr error
	if len(pending) > 0 {
		var uploaded []string
		uploaded, uploadErr = engine.uploadArchivesForTask(ctx, cfg, task, ts, pending)

		stillPending := engine.handleUploadedArchives(task, ts, uploaded)
		remaining := make([]string, 0, len(pending))
		for _, p := range pending {
			if !containsPath(uploaded, p) || containsPath(stillPending, p) {
				remaining = append(remaining, p)
			}
		}
		ts.PendingArchives = remaining
		pruneUploadedTargets(ts)
		if ts.LastBuiltPending && !containsBaseName(remaining, ts.LastBuiltArchive) && containsBaseName(uploaded, ts.LastBuiltArchive) {
			ts.LastBuiltPending = false
		}
	}

	if err := engine.applyRetention(task, ts); err != nil {
		engine.checkpoint(task.Name, ts)
		return errors.Join(uploadErr, err)
	}
	if uploadErr == nil {
		ts.LastRunAt = time.Now()
	}
	engine.checkpoint(task.Name, ts)

	if uploadErr != nil {
		if n := len(ts.PendingArchives); n > 0 {
			engine.logger.Warnf("task %s: %d archive(s) remain in %s; they will be retried next run (or with --pending-only)", task.Name, n, task.PendingDir)
		}
		return uploadErr
	}
	engine.logger.Infof("task %s: completed", task.Name)
	return nil
}

// lastBuildStillAvailable reports whether the last built archive is either
// uploaded or still queued. If it was lost before reaching every target (e.g.
// deleted from pending_dir by hand), "unchanged" must not skip the rebuild.
func (engine *Engine) lastBuildStillAvailable(task config.ResolvedTask, ts *TaskState) bool {
	if !ts.LastBuiltPending {
		return true
	}
	if containsBaseName(ts.PendingArchives, ts.LastBuiltArchive) {
		return true
	}
	engine.logger.Warnf("task %s: last archive %s was never fully uploaded and is no longer pending; rebuilding", task.Name, ts.LastBuiltArchive)
	return false
}

// scanPending refreshes ts.PendingArchives: listed paths that still exist plus
// every archive found in the task's own pending directory.
func (engine *Engine) scanPending(task config.ResolvedTask, ts *TaskState) error {
	existing, err := filterExistingArchives(ts.PendingArchives)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(task.PendingDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		existing = append(existing, filepath.Join(task.PendingDir, entry.Name()))
	}
	ts.PendingArchives = dedupeArchivePaths(existing)
	pruneUploadedTargets(ts)
	return nil
}

// archiveName renders the artifact file name. With {index} in the template,
// the smallest index not used by a pending or retained archive is chosen.
func (engine *Engine) archiveName(task config.ResolvedTask, now time.Time, ts *TaskState) string {
	vars := config.TemplateVars{
		Task:       task.Name,
		Now:        now,
		DateFormat: task.DateFormat,
		TimeFormat: task.TimeFormat,
		Ext:        config.ArtifactExtension(task),
		Rand:       task.RunToken,
		Index:      1,
	}
	if !strings.Contains(task.FileNameTemplate, "{index}") {
		return config.RenderFileName(task.FileNameTemplate, vars)
	}

	taken := make(map[string]struct{})
	for _, p := range append(append([]string(nil), ts.PendingArchives...), ts.RetainedArchives...) {
		taken[filepath.Base(p)] = struct{}{}
	}
	if entries, err := os.ReadDir(task.OutputDir); err == nil {
		for _, entry := range entries {
			taken[entry.Name()] = struct{}{}
		}
	}
	for index := 1; ; index++ {
		vars.Index = index
		name := config.RenderFileName(task.FileNameTemplate, vars)
		if _, used := taken[name]; !used || index >= 1_000_000 {
			return name
		}
	}
}

// fullCheckDue reports whether the quick unchanged check must be backed by a
// full archive + content hash comparison. A missing timestamp (first run, or a
// state file written before full_check_interval existed) counts as due, as
// does a timestamp in the future (clock was set back).
func fullCheckDue(interval time.Duration, last, now time.Time) (bool, string) {
	if interval <= 0 {
		return false, ""
	}
	if last.IsZero() {
		return true, "no full check recorded yet"
	}
	elapsed := now.Sub(last)
	if elapsed < -time.Minute {
		return true, fmt.Sprintf("last full check %s is in the future", last.Format(time.RFC3339))
	}
	if elapsed >= interval {
		return true, fmt.Sprintf("last full check %s ago, full_check_interval=%s", elapsed.Round(time.Minute), config.FormatDuration(interval))
	}
	return false, ""
}

// manifestHash fingerprints what an archive would contain (paths, sizes,
// mtimes, modes) plus the settings that change the archive bytes.
func manifestHash(task config.ResolvedTask, entries []FileEntry) string {
	h := sha256.New()
	fmt.Fprintf(h, "v1\x00%t\x00%s\x00%s\n", task.Compress, task.ArchiveFormat, task.CompressionLevel)
	for _, entry := range entries {
		fmt.Fprintf(h, "%s\x00%s\x00%d\x00%d\x00%o\n", entry.AbsPath, entry.RelPath, entry.Info.Size(), entry.Info.ModTime().UnixNano(), uint32(entry.Info.Mode()))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// prepareLocalPaths creates local runtime directories/files before task execution.
//
// Destination directories of local/nfs/smb targets are NOT created here: for
// nfs/smb that would silently create them on the local disk when the share is
// not mounted. They are created at upload time after the endpoint check.
func (engine *Engine) prepareLocalPaths(cfg config.Config, tasks []config.ResolvedTask) error {
	engine.logger.Debugf("preparing local paths: work_dir=%s state_file=%s", cfg.Global.WorkDir, cfg.Global.StateFile)

	if strings.TrimSpace(cfg.Global.StateFile) != "" {
		if err := os.MkdirAll(filepath.Dir(cfg.Global.StateFile), 0o755); err != nil {
			return fmt.Errorf("create state_file directory: %w", err)
		}
		if _, err := os.Stat(cfg.Global.StateFile); errors.Is(err, os.ErrNotExist) {
			if err := os.WriteFile(cfg.Global.StateFile, []byte("{\n  \"tasks\": {}\n}\n"), 0o600); err != nil {
				return fmt.Errorf("initialize state_file %q: %w", cfg.Global.StateFile, err)
			}
			engine.logger.Debugf("initialized state file %s", cfg.Global.StateFile)
		} else if err != nil {
			return fmt.Errorf("stat state_file %q: %w", cfg.Global.StateFile, err)
		}
	}

	for _, task := range tasks {
		if err := os.MkdirAll(task.OutputDir, 0o755); err != nil {
			return fmt.Errorf("create output_dir for task %q: %w", task.Name, err)
		}
		if err := os.MkdirAll(task.PendingDir, 0o755); err != nil {
			return fmt.Errorf("create pending_dir for task %q: %w", task.Name, err)
		}
	}

	return nil
}

// buildPlainArtifact writes the (compressed, unencrypted) archive to a temp
// file inside work_dir/tmp — not /tmp, which is often a small RAM-backed tmpfs.
func (engine *Engine) buildPlainArtifact(ctx context.Context, task config.ResolvedTask, entries []FileEntry) (string, func(), error) {
	file, err := os.CreateTemp(engine.tmpDir, "plain-*."+config.ArtifactBaseExtension(task))
	if err != nil {
		return "", nil, err
	}
	plainPath := file.Name()
	_ = file.Close()
	cleanup := func() {
		_ = os.Remove(plainPath)
	}

	var warnings []EntrySkip
	if task.Compress {
		warnings, err = createArchive(ctx, plainPath, task.ArchiveFormat, task.CompressionLevel, entries)
	} else {
		warnings, err = createPlainArtifact(ctx, plainPath, entries)
	}
	for _, warning := range warnings {
		engine.logger.Warnf("ARCHIVE_WARN task=%s path=%s reason=%v", task.Name, warning.Path, warning.Err)
	}
	if err != nil {
		cleanup()
		return "", nil, err
	}

	return plainPath, cleanup, nil
}

// materializeFinalArtifact encrypts (if enabled) the plain artifact and moves
// the result into destDir/fileName. The file only appears in destDir once it
// is complete, so pending_dir never contains half-written archives.
func (engine *Engine) materializeFinalArtifact(ctx context.Context, task config.ResolvedTask, plainPath, destDir, fileName string) (string, error) {
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", err
	}
	finalPath := filepath.Join(destDir, fileName)
	engine.logger.Debugf("task %s: filename_template=%q -> %s", task.Name, task.FileNameTemplate, finalPath)

	source := plainPath
	if task.Encrypt {
		encrypted := filepath.Join(engine.tmpDir, "final-"+config.RandomToken(8)+"-"+fileName)
		if err := encryptFile(ctx, plainPath, encrypted, task.EncryptionMethod, task.AgeRecipient, task.Password); err != nil {
			_ = os.Remove(encrypted)
			return "", err
		}
		source = encrypted
	}

	if err := moveFile(source, finalPath); err != nil {
		_ = os.Remove(source)
		return "", err
	}
	return finalPath, nil
}

// applyRetention enforces keep_archive_mode on the archives this task has
// retained in output_dir. Only files recorded in ts.RetainedArchives are ever
// deleted, so tasks sharing an output_dir cannot delete each other's files.
func (engine *Engine) applyRetention(task config.ResolvedTask, ts *TaskState) error {
	mode, keepCount, err := parseKeepArchiveMode(task.KeepArchiveMode)
	if err != nil {
		return err
	}

	alive := make([]string, 0, len(ts.RetainedArchives))
	modTimes := make(map[string]time.Time, len(ts.RetainedArchives))
	for _, p := range ts.RetainedArchives {
		info, err := os.Stat(p)
		if err != nil {
			continue // removed by hand
		}
		alive = append(alive, p)
		modTimes[p] = info.ModTime()
	}
	// Newest first.
	sort.SliceStable(alive, func(i, j int) bool {
		if modTimes[alive[i]].Equal(modTimes[alive[j]]) {
			return alive[i] > alive[j]
		}
		return modTimes[alive[i]].After(modTimes[alive[j]])
	})

	var keep, remove []string
	switch mode {
	case "none":
		remove = alive
	case "all":
		keep = alive
	case "latest":
		if keepCount < len(alive) {
			keep, remove = alive[:keepCount], alive[keepCount:]
		} else {
			keep = alive
		}
	default:
		return fmt.Errorf("unknown keep_archive_mode %q", task.KeepArchiveMode)
	}
	engine.logger.Debugf("task %s: retention mode=%s retained=%d removing=%d", task.Name, task.KeepArchiveMode, len(keep), len(remove))

	for _, archivePath := range remove {
		if err := os.Remove(archivePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			engine.logger.Warnf("task %s: retention could not remove %s: %v", task.Name, archivePath, err)
			keep = append(keep, archivePath)
			continue
		}
		engine.logger.Debugf("task %s: retention removed %s", task.Name, archivePath)
	}

	ts.RetainedArchives = keep
	ts.LastArchivePath = ""
	if len(keep) > 0 {
		ts.LastArchivePath = keep[0]
	}
	return nil
}

// handleUploadedArchives moves fully uploaded archives to output_dir (if kept)
// or deletes them (keep_archive_mode = none). It returns the archives that
// could not be moved/deleted; they stay pending but will not be re-uploaded.
func (engine *Engine) handleUploadedArchives(task config.ResolvedTask, ts *TaskState, uploaded []string) []string {
	mode, _, err := parseKeepArchiveMode(task.KeepArchiveMode)
	if err != nil {
		return uploaded
	}

	var stillPending []string
	for _, archivePath := range uploaded {
		if mode == "none" {
			if err := os.Remove(archivePath); err != nil && !errors.Is(err, os.ErrNotExist) {
				engine.logger.Warnf("task %s: cannot delete uploaded archive %s: %v", task.Name, archivePath, err)
				stillPending = append(stillPending, archivePath)
				continue
			}
			engine.logger.Debugf("task %s: keep_archive_mode=none, deleted uploaded archive %s", task.Name, archivePath)
			continue
		}

		outputPath := filepath.Join(task.OutputDir, filepath.Base(archivePath))
		if err := moveFile(archivePath, outputPath); err != nil {
			engine.logger.Warnf("task %s: cannot move %s to output_dir: %v (kept in pending_dir, will not be re-uploaded)", task.Name, archivePath, err)
			stillPending = append(stillPending, archivePath)
			continue
		}
		ts.RetainedArchives = appendUniquePath(ts.RetainedArchives, outputPath)
		engine.logger.Debugf("task %s: moved archive to output_dir: %s", task.Name, outputPath)
	}
	return stillPending
}

// uploadArchivesForTask uploads each archive to each target it has not reached
// yet. Successes are recorded (and checkpointed) per target, failures do not
// stop the other targets, and a target that failed once is not retried again
// for the remaining archives of this run. Returns the archives that are now on
// every target.
func (engine *Engine) uploadArchivesForTask(ctx context.Context, cfg config.Config, task config.ResolvedTask, ts *TaskState, archives []string) ([]string, error) {
	if ts.UploadedTargets == nil {
		ts.UploadedTargets = make(map[string][]string)
	}

	var fullyUploaded []string
	var errs []error
	failedTargets := make(map[string]struct{})

	for _, archivePath := range archives {
		baseName := filepath.Base(archivePath)
		complete := true

		for _, target := range task.Targets {
			if containsString(ts.UploadedTargets[baseName], target.ID) {
				engine.logger.Infof("task %s: %s already uploaded to %s in an earlier attempt, skip", task.Name, baseName, target.Name)
				continue
			}
			if err := ctx.Err(); err != nil {
				if len(errs) == 0 {
					errs = append(errs, context.Cause(ctx))
				}
				return fullyUploaded, errors.Join(errs...)
			}
			if _, failed := failedTargets[target.ID]; failed {
				engine.logger.Warnf("task %s: skip %s for %s: target already failed in this run", task.Name, baseName, target.Name)
				complete = false
				continue
			}

			storage, ok := cfg.Storage[target.Name]
			if !ok {
				errs = append(errs, fmt.Errorf("target %s not found in storage map", target.Name))
				complete = false
				continue
			}
			transfer := TransferOptionsForTarget(cfg.Global, storage, target)
			factory := func(connectCtx context.Context) (Uploader, error) {
				return newUploader(connectCtx, storage, transfer)
			}

			remoteFile := joinRemoteFile(target.ResolvedRemotePath, baseName)

			engine.logger.Infof("task %s: upload to %s (%s): %s -> %s", task.Name, target.Name, target.Type, archivePath, remoteFile)
			if err := uploadWithRetry(ctx, engine.logger, factory, archivePath, remoteFile, target.Retry, target.CheckRemoteExists, transfer); err != nil {
				errs = append(errs, fmt.Errorf("upload %s to %s failed: %w", archivePath, target.Name, err))
				failedTargets[target.ID] = struct{}{}
				complete = false
				continue
			}

			ts.UploadedTargets[baseName] = append(ts.UploadedTargets[baseName], target.ID)
			engine.checkpoint(task.Name, ts)
		}

		if complete {
			fullyUploaded = append(fullyUploaded, archivePath)
		}
	}
	return fullyUploaded, errors.Join(errs...)
}

// pruneUploadedTargets drops per-target records of archives no longer pending.
func pruneUploadedTargets(ts *TaskState) {
	if len(ts.UploadedTargets) == 0 {
		ts.UploadedTargets = nil
		return
	}
	for name := range ts.UploadedTargets {
		if !containsBaseName(ts.PendingArchives, name) {
			delete(ts.UploadedTargets, name)
		}
	}
	if len(ts.UploadedTargets) == 0 {
		ts.UploadedTargets = nil
	}
}

func filterExistingArchives(paths []string) ([]string, error) {
	filtered := make([]string, 0, len(paths))
	for _, archivePath := range dedupeArchivePaths(paths) {
		info, err := os.Stat(archivePath)
		if err == nil {
			if info.Mode().IsRegular() {
				filtered = append(filtered, archivePath)
			}
			continue
		}
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		return nil, err
	}
	return filtered, nil
}

func dedupeArchivePaths(paths []string) []string {
	seen := make(map[string]struct{}, len(paths))
	result := make([]string, 0, len(paths))
	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		key := filepath.Clean(p)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, p)
	}
	return result
}

func containsPath(paths []string, target string) bool {
	clean := filepath.Clean(target)
	for _, p := range paths {
		if filepath.Clean(p) == clean {
			return true
		}
	}
	return false
}

func containsBaseName(paths []string, name string) bool {
	if name == "" {
		return false
	}
	for _, p := range paths {
		if filepath.Base(p) == name {
			return true
		}
	}
	return false
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func parseKeepArchiveMode(mode string) (string, int, error) {
	trimmed := strings.TrimSpace(mode)
	if trimmed == "all" {
		return "all", 0, nil
	}
	if trimmed == "none" {
		return "none", 0, nil
	}
	if trimmed == "latest" {
		return "latest", 1, nil
	}
	if strings.HasPrefix(trimmed, "latest:") {
		var count int
		if _, err := fmt.Sscanf(trimmed, "latest:%d", &count); err != nil || count < 1 {
			return "", 0, fmt.Errorf("unknown keep_archive_mode %q", mode)
		}
		return "latest", count, nil
	}
	return "", 0, fmt.Errorf("unknown keep_archive_mode %q", mode)
}

// hasEncryptionKey reports whether the task has a usable encryption key configured.
func hasEncryptionKey(task config.ResolvedTask) bool {
	switch strings.TrimSpace(task.EncryptionMethod) {
	case "age":
		return strings.TrimSpace(task.AgeRecipient) != "" || strings.TrimSpace(task.Password) != ""
	case "openssl":
		return strings.TrimSpace(task.Password) != ""
	default:
		return false
	}
}

// moveFile moves src to dst. Across filesystems it copies to a temporary file
// next to dst and renames it, so dst never exists half-written.
func moveFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err == nil {
		return nil
	}

	tmp := filepath.Join(filepath.Dir(dst), ".partial-"+filepath.Base(dst))
	if err := copyFile(src, tmp); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Remove(src)
	return nil
}
