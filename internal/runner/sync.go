package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nov12/backupload/internal/config"
)

const (
	// maxTargetFailures is after how many files in a row that could not be
	// uploaded a target is left alone for the rest of the run. One file may
	// fail for its own sake (a name the server refuses), several in a row
	// mean the target is down.
	maxTargetFailures = 3
	// maxDryRunFiles limits how many files a dry run lists at log level info.
	maxDryRunFiles = 100
	// maxSessionIdle is how long an idle connection is trusted to be alive.
	maxSessionIdle = 30 * time.Second
)

// syncDest is one target of a sync task during a run.
type syncDest struct {
	// id identifies where files end up: the storage, the path in it and the
	// suffix encryption adds. The index records it per file, so pointing a
	// storage at another server uploads everything there. plainID is the id
	// the same place has without encryption.
	id, plainID string
	target      config.ResolvedTarget
	transfer    TransferOptions
	session     *uploadSession

	row    int  // files in a row that failed
	down   bool // given up for this run
	failed int
	err    error // the first failure
	// exposed counts files encrypted in this run whose plain copy, uploaded
	// before encryption was turned on, is still there.
	exposed int
}

// destinationID identifies the place target uploads to. It is a hash because
// user names, which may come from the environment, are part of it.
func destinationID(storage config.Storage, target config.ResolvedTarget) string {
	parts := []string{storage.Type}
	if config.IsFilesystemType(storage.Type) {
		parts = append(parts, target.LocalPath)
	} else {
		endpoint := strings.TrimPrefix(strings.TrimPrefix(storage.Endpoint, "https://"), "http://")
		port := storage.Port
		if storage.Type == "ftp" && port == 0 {
			port = 21
		}
		parts = append(parts, strings.TrimRight(endpoint, "/"), storage.Host, fmt.Sprint(port), storage.Bucket, storage.Username, cleanRemotePath(target.ResolvedRemotePath))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:6])
}

// syncRun is one run of a sync task.
type syncRun struct {
	engine *Engine
	task   config.ResolvedTask
	suffix string // added to every file name by encryption
	index  *syncIndex
	dests  []*syncDest
	tmpDir string
	now    time.Time

	uploaded      int // files
	uploadedBytes int64
	compared      int // unchanged files whose content was read again
	unreadable    int
	readErr       error // the first one
}

// runSyncTask uploads every file of the task that is new or changed since it
// was last uploaded. It returns an error matching errLocked when another
// process is syncing this task.
func (engine *Engine) runSyncTask(ctx context.Context, cfg config.Config, task config.ResolvedTask, options RunOptions) error {
	engine.logger.Debugf("task %s: start sync, encrypt=%t method=%s sync_dir=%s", task.Name, task.Encrypt, task.EncryptionMethod, task.SyncDir)
	if err := os.MkdirAll(task.SyncDir, 0o755); err != nil {
		return fmt.Errorf("create sync directory: %w", err)
	}
	lock, err := acquireRunLock(task.SyncDir)
	if err != nil {
		return err
	}
	defer lock.Release()

	// Anything left in tmp is from a crashed run (we hold the lock).
	tmpDir := filepath.Join(task.SyncDir, "tmp")
	_ = os.RemoveAll(tmpDir)
	defer os.RemoveAll(tmpDir)

	state, err := LoadSyncState(task.SyncDir)
	if err != nil {
		// Only results and counts: this run writes them anew.
		engine.logger.Warnf("task %s: cannot read the sync state, starting a new one: %v", task.Name, err)
	}
	started := time.Now()
	err = engine.syncFiles(ctx, cfg, task, options, &state, tmpDir, started)
	if options.DryRun {
		return err
	}
	state.LastAttemptAt = started
	state.LastResult, state.LastError = resultOf(ctx, err)
	if saveErr := saveSyncState(task.SyncDir, state); saveErr != nil {
		err = errors.Join(err, fmt.Errorf("save sync state: %w", saveErr))
	}
	return err
}

func (engine *Engine) syncFiles(ctx context.Context, cfg config.Config, task config.ResolvedTask, options RunOptions, state *SyncState, tmpDir string, now time.Time) error {
	// Load refuses such configs; never upload plain files by accident.
	if task.Encrypt && !hasEncryptionKey(task) {
		return errors.New("encrypt = true but no encryption key is configured")
	}
	if left := listPendingArchives(task.PendingDir); left > 0 {
		engine.logger.Warnf("task %s: %d archive(s) from before mode = \"sync\" still wait in %s and are not uploaded; delete them, or upload them with mode = \"archive\"", task.Name, left, task.PendingDir)
	}

	index, err := openSyncIndex(task.SyncDir)
	if err != nil {
		return fmt.Errorf("load sync index: %w", err)
	}
	run := &syncRun{engine: engine, task: task, suffix: config.EncryptedSuffix(task), index: index, tmpDir: tmpDir, now: now}
	entries, err := run.collect(cfg.Global.WorkDir)
	if err != nil {
		return fmt.Errorf("collect files: %w", err)
	}
	if options.PendingOnly {
		all := entries
		entries = nil
		for _, entry := range all {
			if record := index.files[entry.RelPath]; record != nil && record.Pending {
				entries = append(entries, entry)
			}
		}
		if len(entries) == 0 {
			state.PendingFiles = 0
			engine.logger.Infof("task %s: pending-only: no files waiting for upload, nothing to do", task.Name)
			return nil
		}
	}
	for _, target := range task.Targets {
		storage, ok := cfg.Storage[target.Name]
		if !ok {
			return fmt.Errorf("target %s not found in storage map", target.Name)
		}
		transfer := TransferOptionsForTarget(cfg.Global, storage, target)
		id := destinationID(storage, target)
		run.dests = append(run.dests, &syncDest{id: id + run.suffix, plainID: id, target: target, transfer: transfer,
			session: &uploadSession{open: func(connectCtx context.Context) (Uploader, error) {
				return newUploader(connectCtx, storage, transfer)
			}}})
	}

	if options.DryRun {
		run.list(entries)
		return nil
	}

	// Files that failed last time go last. Otherwise a few in a row that the
	// server refuses would make every run give up at the same place, and the
	// files after them would never be uploaded.
	sort.SliceStable(entries, func(i, j int) bool {
		return !run.failedBefore(entries[i]) && run.failedBefore(entries[j])
	})
	pending := 0
	var bytes int64
	for _, entry := range entries {
		if !run.sync(ctx, entry) {
			pending++
		}
		bytes += entry.Info.Size()
	}
	for _, dest := range run.dests {
		dest.session.reset()
	}
	if !options.PendingOnly {
		run.noteGone(entries)
		state.Files, state.Bytes = len(entries), bytes
	}
	state.PendingFiles = pending
	if run.uploaded > 0 {
		state.LastUploadAt = time.Now()
	}
	indexErr := index.close()
	if indexErr != nil {
		indexErr = fmt.Errorf("save sync index: %w", indexErr)
	}

	err = errors.Join(run.result(ctx, pending), indexErr)
	run.logSummary(len(entries), pending)
	if err == nil && pending == 0 && !options.PendingOnly {
		state.LastRunAt = time.Now()
	}
	return err
}

// listPendingArchives counts the archives an archive task left waiting.
func listPendingArchives(dir string) int {
	entries, _ := os.ReadDir(dir)
	count := 0
	for _, entry := range entries {
		if entry.Type().IsRegular() && !strings.HasPrefix(entry.Name(), ".") {
			count++
		}
	}
	return count
}

// collect lists the files of the task, without what a run itself writes: a
// target directory or work_dir inside a source would grow with every run.
func (r *syncRun) collect(workDir string) ([]FileEntry, error) {
	own := map[string]string{}
	add := func(dir, what string) {
		if dir == "" {
			return
		}
		own[filepath.Clean(dir)] = what
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			own[real] = what
		}
	}
	for _, target := range r.task.Targets {
		if target.LocalPath != "" {
			add(target.LocalPath, "target "+target.Name)
			for _, source := range r.task.Sources {
				add(filepath.Join(target.LocalPath, filepath.Base(filepath.Clean(source))), "target "+target.Name)
			}
		}
	}
	add(workDir, "work_dir")

	entries, skipped, err := collectEntriesExcept(r.task.Sources, r.task.Exclude, r.task.FollowSymlinks, func(dir string) bool {
		what, skip := own[filepath.Clean(dir)]
		if skip {
			r.engine.logger.Debugf("task %s: not syncing %s: it is the %s", r.task.Name, dir, what)
		}
		return skip
	})
	kept := entries[:0]
	for _, entry := range entries {
		if err := checkSyncName(entry.RelPath); err != nil {
			skipped = append(skipped, EntrySkip{Path: entry.AbsPath, Err: err})
			continue
		}
		kept = append(kept, entry)
	}
	for _, skip := range skipped {
		r.engine.logger.Warnf("SKIP_FILE task=%s path=%q reason=%v", r.task.Name, skip.Path, skip.Err)
	}
	if len(skipped) > 0 {
		r.engine.logger.Warnf("SKIP_FILE_SUMMARY task=%s skipped=%d", r.task.Name, len(skipped))
	}
	return kept, err
}

// checkSyncName refuses names that would not arrive as they are. In an
// archive they are only data, but here they become remote paths: a backslash
// counts as a separator there, so "..\..\x" could leave the target directory,
// and a line break would end an FTP command.
func checkSyncName(relPath string) error {
	if strings.Contains(relPath, `\`) {
		return errors.New("a name with a backslash cannot be used as a remote path")
	}
	for i := 0; i < len(relPath); i++ {
		if relPath[i] < 0x20 || relPath[i] == 0x7f {
			return errors.New("a name with control characters cannot be used as a remote path")
		}
	}
	return nil
}

func (r *syncRun) failedBefore(entry FileEntry) bool {
	record := r.index.files[entry.RelPath]
	return record != nil && record.Failed
}

// looksUnchanged reports whether the file still has the content of record,
// judging by size and modification time. compare tells that it does, but
// that its content is due to be compared.
func (r *syncRun) looksUnchanged(record *syncRecord, entry FileEntry) (unchanged, compare bool) {
	if record.Hash == "" || record.Size != entry.Info.Size() || record.ModTime != entry.Info.ModTime().UnixNano() {
		return false, false
	}
	if !r.task.QuickUnchangedCheck {
		return false, true
	}
	due, _ := fullCheckDue(r.task.FullCheckInterval.Duration, time.Unix(record.Checked, 0), r.now)
	return !due, due
}

// missing lists the targets without the content of record.
func (r *syncRun) missing(record *syncRecord) []*syncDest {
	var missing []*syncDest
	for _, dest := range r.dests {
		if !slices.Contains(record.Done, dest.id) {
			missing = append(missing, dest)
		}
	}
	return missing
}

// store puts record into the index if it says anything new.
func (r *syncRun) store(entry FileEntry, record syncRecord) {
	if old := r.index.files[entry.RelPath]; old == nil || !old.equal(&record) {
		r.index.put(entry.RelPath, &record)
	}
}

// sync brings one file to every target that does not have it. It reports
// whether they all have its current content now.
func (r *syncRun) sync(ctx context.Context, entry FileEntry) bool {
	var record syncRecord
	var previous []string // where some version of the file is
	if known := r.index.files[entry.RelPath]; known != nil {
		record = *known
		record.Done, previous = slices.Clone(known.Done), known.Done
	}
	record.Gone = 0
	unchanged, compare := r.looksUnchanged(&record, entry)

	allDown := !slices.ContainsFunc(r.dests, func(d *syncDest) bool { return !d.down })
	if ctx.Err() != nil || allDown {
		// Nothing can be uploaded any more: only note what is left to do.
		record.Pending = !(unchanged || compare) || len(r.missing(&record)) > 0
		r.store(entry, record)
		return !record.Pending
	}

	before := entry.Info
	if !unchanged {
		hash, info, err := r.read(ctx, entry)
		if errors.Is(err, fs.ErrNotExist) {
			r.engine.logger.Debugf("task %s: %s vanished, nothing to upload", r.task.Name, entry.AbsPath)
			return true
		}
		if err != nil {
			record.Pending = true
			r.store(entry, record)
			return false
		}
		before = info
		if compare && hash == record.Hash {
			r.compared++
		}
		if hash != record.Hash {
			record.Hash, record.Done = hash, nil
		}
		record.Size, record.ModTime, record.Checked = info.Size(), info.ModTime().UnixNano(), r.now.Unix()
	}

	if len(r.missing(&record)) > 0 {
		record.Pending = true
		if len(previous) > 0 && len(record.Done) == 0 {
			// An upload that is cut off damages the old version on some
			// servers, so it must not count as uploaded from here on.
			r.store(entry, record)
		}
		r.upload(ctx, entry, before, &record, previous)
	}
	record.Pending = len(r.missing(&record)) > 0
	record.Failed = record.Failed && record.Pending
	r.store(entry, record)
	return !record.Pending
}

// read hashes the file. The hash and the metadata returned belong together:
// a file that changes meanwhile is left for the next run.
func (r *syncRun) read(ctx context.Context, entry FileEntry) (string, fs.FileInfo, error) {
	info, err := os.Stat(entry.AbsPath)
	if err == nil && !info.Mode().IsRegular() {
		err = errNotRegular(info)
	}
	var hash string
	if err == nil {
		hash, err = fileSHA256(ctx, entry.AbsPath)
	}
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, fs.ErrNotExist) {
			r.engine.logger.Warnf("task %s: cannot read %s: %v", r.task.Name, entry.AbsPath, err)
			r.unreadable++
			if r.readErr == nil {
				r.readErr = err
			}
		}
		return "", nil, err
	}
	if r.changed(entry, info) {
		return "", nil, errChanging
	}
	return hash[:32], info, nil // 128 bits are plenty to tell versions apart
}

var errChanging = errors.New("file changed while it was read")

// changed reports (and logs) whether the file is no longer what info says.
func (r *syncRun) changed(entry FileEntry, info fs.FileInfo) bool {
	now, err := os.Stat(entry.AbsPath)
	if err == nil && now.Size() == info.Size() && now.ModTime().Equal(info.ModTime()) {
		return false
	}
	r.engine.logger.Warnf("task %s: %s changed while it was read; the next run uploads it", r.task.Name, entry.AbsPath)
	return true
}

// upload uploads the file, whose metadata was info when it was read, to the
// targets that miss it and adds them to record. previous lists where a
// version of the file was before.
func (r *syncRun) upload(ctx context.Context, entry FileEntry, info fs.FileInfo, record *syncRecord, previous []string) {
	local := entry.AbsPath
	if r.task.Encrypt {
		encrypted, err := r.encrypt(ctx, entry)
		if err != nil {
			if ctx.Err() == nil {
				r.engine.logger.Warnf("task %s: cannot encrypt %s: %v", r.task.Name, entry.AbsPath, err)
				r.unreadable++
				if r.readErr == nil {
					r.readErr = fmt.Errorf("encrypt %s: %w", entry.AbsPath, err)
				}
			}
			return
		}
		defer os.Remove(encrypted)
		if r.changed(entry, info) {
			return
		}
		local = encrypted
	}

	done := false
	record.Failed = false
	for _, dest := range r.missing(record) {
		if dest.down || ctx.Err() != nil {
			continue
		}
		remoteFile := joinRemoteFile(dest.target.ResolvedRemotePath, entry.RelPath+r.suffix)
		r.engine.logger.Debugf("task %s: upload to %s (%s): %s -> %s", r.task.Name, dest.target.Name, dest.target.Type, entry.AbsPath, remoteFile)
		attempts := dest.target.Retry
		switch {
		case dest.row > 0:
			attempts = 1 // it just failed after all retries
		case attempts <= 1 && dest.session.alive():
			attempts = 2 // the server may have closed the idle connection
		}
		// Never check_remote_exists: the remote path is the same for every
		// version of the file, and a change may keep the size.
		err := uploadWithRetry(ctx, r.engine.logger, dest.session.uploader, local, remoteFile, attempts, false, dest.transfer)
		if !r.task.Encrypt && ctx.Err() == nil && r.changed(entry, info) {
			return // what arrived, if anything, may mix two versions
		}
		if err != nil {
			if ctx.Err() != nil {
				continue
			}
			record.Failed = true
			dest.failed++
			dest.row++
			if dest.err == nil {
				dest.err = fmt.Errorf("%s: %w", remoteFile, err)
			}
			if dest.row >= maxTargetFailures {
				dest.down = true
				r.engine.logger.Warnf("task %s: %d files in a row failed on %s, not trying it again in this run", r.task.Name, dest.row, dest.target.Name)
			}
			continue
		}
		dest.row = 0
		record.Done = append(record.Done, dest.id)
		record.Pending = len(r.missing(record)) > 0
		r.store(entry, *record) // survives a crash
		if dest.id != dest.plainID && slices.Contains(previous, dest.plainID) {
			dest.exposed++
		}
		if !done {
			done = true
			r.uploaded++
			r.uploadedBytes += info.Size()
		}
	}
}

func (r *syncRun) encrypt(ctx context.Context, entry FileEntry) (string, error) {
	if err := os.MkdirAll(r.tmpDir, 0o700); err != nil {
		return "", err
	}
	encrypted := filepath.Join(r.tmpDir, "encrypted"+r.suffix)
	return encrypted, encryptFile(ctx, entry.AbsPath, encrypted, r.task.EncryptionMethod, r.task.AgeRecipient, r.task.Password)
}

// noteGone records which files are no longer in the source and forgets those
// gone for long. Remote copies are never touched.
func (r *syncRun) noteGone(entries []FileEntry) {
	present := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		present[entry.RelPath] = struct{}{}
	}
	for name, known := range r.index.files {
		if _, ok := present[name]; ok {
			continue
		}
		switch {
		case known.Gone == 0:
			record := *known
			record.Gone, record.Pending = r.now.Unix(), false
			r.index.put(name, &record)
		case r.now.Sub(time.Unix(known.Gone, 0)) > goneAfter:
			r.index.drop(name)
		}
	}
}

// result turns what went wrong into the error of the run. Files that kept
// changing are not an error: they are uploaded as soon as they rest.
func (r *syncRun) result(ctx context.Context, pending int) error {
	if ctx.Err() != nil {
		return fmt.Errorf("sync interrupted (%w), %d file(s) left for the next run", context.Cause(ctx), pending)
	}
	var errs []error
	for _, dest := range r.dests {
		if dest.failed == 0 {
			continue
		}
		more := ""
		if dest.down {
			more = fmt.Sprintf(" (gave up on %s after %d failures in a row)", dest.target.Name, dest.row)
		} else if dest.failed > 1 {
			more = fmt.Sprintf(" (and %d more)", dest.failed-1)
		}
		errs = append(errs, fmt.Errorf("upload to %s: %w%s", dest.target.Name, dest.err, more))
	}
	if r.unreadable > 0 {
		errs = append(errs, fmt.Errorf("%d file(s) could not be read: %w", r.unreadable, r.readErr))
	}
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("%d file(s) are not on every target yet, the next run tries again: %w", pending, errors.Join(errs...))
}

func (r *syncRun) logSummary(files, pending int) {
	log := r.engine.logger
	for _, dest := range r.dests {
		if dest.exposed > 0 {
			log.Warnf("task %s: %d file(s) are now encrypted on %s, but the unencrypted copies uploaded before are still in %s; delete them there yourself",
				r.task.Name, dest.exposed, dest.target.Name, dest.target.ResolvedRemotePath)
		}
	}
	compared := ""
	if r.compared > 0 {
		compared = fmt.Sprintf(", compared the content of %d unchanged file(s)", r.compared)
	}
	if r.uploaded == 0 && pending == 0 {
		log.Infof("task %s: up to date, %d file(s)%s", r.task.Name, files, compared)
		return
	}
	log.Infof("task %s: uploaded %d file(s) (%s), %d waiting, %d in total%s", r.task.Name, r.uploaded, formatBytes(r.uploadedBytes), pending, files, compared)
}

// list logs what a run would upload. It does not read the files, so one that
// was only touched is listed too.
func (r *syncRun) list(entries []FileEntry) {
	count := 0
	var size int64
	for _, entry := range entries {
		record := r.index.files[entry.RelPath]
		why := "new"
		var targets []*syncDest
		if record != nil && record.Hash != "" {
			unchanged, compare := r.looksUnchanged(record, entry)
			if why = "changed"; unchanged || compare {
				if targets = r.missing(record); len(targets) == 0 {
					continue
				}
				why = "not on every target"
			}
		}
		if targets == nil {
			targets = r.dests
		}
		var names []string
		for _, dest := range targets {
			names = append(names, dest.target.Name+":"+joinRemoteFile(dest.target.ResolvedRemotePath, entry.RelPath+r.suffix))
		}
		count++
		size += entry.Info.Size()
		log := r.engine.logger.Infof
		if count > maxDryRunFiles {
			log = r.engine.logger.Debugf
		}
		log("task %s: dry-run: would upload %s (%s, %s) -> %s", r.task.Name, entry.AbsPath, formatBytes(entry.Info.Size()), why, strings.Join(names, ", "))
	}
	if more := count - maxDryRunFiles; more > 0 {
		r.engine.logger.Infof("task %s: dry-run: ... and %d more file(s); -v lists all", r.task.Name, more)
	}
	r.engine.logger.Infof("task %s: dry-run: %d of %d file(s) (%s) would be uploaded", r.task.Name, count, len(entries), formatBytes(size))
}

// uploadSession keeps the connection of a target open between files, and
// remembers the directories already made: connecting and checking every
// parent directory again would take longer than uploading a small file. After
// any failure the next attempt starts with a fresh connection.
type uploadSession struct {
	open     uploaderFactory
	current  Uploader
	dirs     map[string]struct{}
	lastUsed time.Time
}

func (s *uploadSession) alive() bool {
	return s.current != nil && time.Since(s.lastUsed) < maxSessionIdle
}

// uploader is an uploaderFactory returning the open connection if there is one.
func (s *uploadSession) uploader(ctx context.Context) (Uploader, error) {
	if !s.alive() {
		s.reset()
		opened, err := s.open(ctx)
		if err != nil {
			return nil, err
		}
		s.current, s.dirs = opened, map[string]struct{}{}
	}
	return &sessionUploader{session: s, Uploader: s.current}, nil
}

func (s *uploadSession) reset() {
	if s.current != nil {
		_ = s.current.Close()
		s.current = nil
	}
}

// sessionUploader is one use of the connection of a session.
type sessionUploader struct {
	Uploader
	session *uploadSession
	broken  bool
}

func (u *sessionUploader) EnsureDir(ctx context.Context, remoteDir string) error {
	if _, ok := u.session.dirs[remoteDir]; ok {
		return nil
	}
	if err := u.Uploader.EnsureDir(ctx, remoteDir); err != nil {
		u.broken = true
		return err
	}
	for dir := remoteDir; ; dir = path.Dir(dir) {
		u.session.dirs[dir] = struct{}{}
		if dir == path.Dir(dir) {
			return nil
		}
	}
}

func (u *sessionUploader) Upload(ctx context.Context, localFile, remoteFile string, progress ProgressFunc) error {
	err := u.Uploader.Upload(ctx, localFile, remoteFile, progress)
	u.broken = u.broken || err != nil
	return err
}

func (u *sessionUploader) Close() error {
	if u.broken {
		u.session.reset()
	}
	u.session.lastUsed = time.Now()
	return nil
}
