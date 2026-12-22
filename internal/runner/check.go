package runner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/nov12/backupload/internal/config"
)

// checkProbeName is the file CheckTargets looks up in every target directory.
// It does not need to exist: asking for it proves that the server answers
// and accepts the credentials.
const checkProbeName = ".backupload-check"

// TargetCheck is the result of checking one upload target.
type TargetCheck struct {
	Task       string
	Target     string
	Type       string
	RemotePath string
	// Note explains a result that is fine but worth knowing, e.g. a local
	// root that the first run creates.
	Note string
	Err  error
}

// CheckTargets connects to every target of the enabled tasks (only those in
// only, when it is not empty) and looks up a file in the target directory,
// with the connect timeout of the target. Network storages are only read
// from. In local/nfs/smb directories it creates and removes a temporary file
// to prove they are writable, but it never creates directories, not even the
// root of a local storage, which a run would create.
func CheckTargets(ctx context.Context, cfg config.Config, only map[string]struct{}) ([]TargetCheck, error) {
	tasks, err := config.ResolveTasks(cfg)
	if err != nil {
		return nil, err
	}
	type key struct{ storage, path string }
	done := map[key]TargetCheck{}
	var results []TargetCheck
	for _, task := range tasks {
		if _, ok := only[task.Name]; !task.Enabled || (len(only) > 0 && !ok) {
			continue
		}
		for _, target := range task.Targets {
			k := key{target.Name, target.ResolvedRemotePath}
			result, seen := done[k]
			if !seen {
				result = checkTarget(ctx, cfg, target)
				done[k] = result
			}
			result.Task = task.Name
			results = append(results, result)
			if ctx.Err() != nil {
				return results, context.Cause(ctx)
			}
		}
	}
	return results, nil
}

func checkTarget(ctx context.Context, cfg config.Config, target config.ResolvedTarget) TargetCheck {
	result := TargetCheck{Target: target.Name, Type: target.Type, RemotePath: target.ResolvedRemotePath}
	storage := cfg.Storage[target.Name]
	transfer := TransferOptionsForTarget(cfg.Global, storage, target)

	if config.IsFilesystemType(storage.Type) {
		result.Note, result.Err = checkFilesystemTarget(ctx, storage, target, transfer)
		return result
	}

	connectCtx, cancel := withOptionalTimeout(ctx, transfer.ConnectTimeout)
	uploader, err := newUploader(connectCtx, storage, transfer)
	cancel()
	if err != nil {
		result.Err = fmt.Errorf("connect: %w", err)
		return result
	}
	defer uploader.Close()

	statCtx, cancel := withOptionalTimeout(ctx, transfer.ConnectTimeout)
	defer cancel()
	_, err = uploader.Stat(statCtx, joinRemoteFile(target.ResolvedRemotePath, checkProbeName))
	var status *httpStatusError
	switch {
	case err == nil:
	case errors.As(err, &status) && status.code == http.StatusForbidden:
		// A wrong WebDAV password is 401; 403 means logged in, but not allowed to look.
		result.Note = "logged in, but the server does not allow looking up files there (403); fine for upload-only shares"
	default:
		if prober, ok := uploader.(accessProber); ok {
			result.Note, err = prober.probeAccess(statCtx, target.ResolvedRemotePath)
		}
		if err != nil {
			result.Err = fmt.Errorf("look up %s: %w", target.ResolvedRemotePath, err)
		}
	}
	return result
}

// accessProber is a storage that can tell, after a refused lookup, whether
// the credentials are wrong or only lack read permission.
type accessProber interface {
	probeAccess(ctx context.Context, remoteDir string) (note string, err error)
}

// checkFilesystemTarget checks a local/nfs/smb target like an upload would
// (share reachable, root present), without creating directories.
func checkFilesystemTarget(ctx context.Context, storage config.Storage, target config.ResolvedTarget, transfer TransferOptions) (string, error) {
	opened, err := newUploader(ctx, storage, transfer)
	if err != nil {
		return "", err
	}
	fsUploader := opened.(*filesystemUploader)
	probeCtx, cancel := withOptionalTimeout(ctx, transfer.ConnectTimeout)
	defer cancel()
	if err := fsUploader.probeEndpoint(probeCtx); err != nil {
		return "", err
	}

	info, err := os.Stat(fsUploader.root)
	switch {
	case errors.Is(err, os.ErrNotExist) && fsUploader.kind == "local":
		return fmt.Sprintf("root %s does not exist yet; the first run creates it", fsUploader.root), nil
	case err != nil:
		return "", fsUploader.checkRoot() // explains a missing share, or returns the stat error
	case !info.IsDir():
		return "", fmt.Errorf("%s root %s is not a directory", fsUploader.kind, fsUploader.root)
	}

	// The deepest existing directory on the way to the target must be writable.
	dir := target.LocalPath
	for {
		if info, err := os.Stat(dir); err == nil {
			if !info.IsDir() {
				return "", fmt.Errorf("%s is not a directory", dir)
			}
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if err := checkWritableDir(dir); err != nil {
		return "", err
	}
	return "", nil
}

// checkWritableDir creates and removes a temporary file in dir.
func checkWritableDir(dir string) error {
	probe, err := os.CreateTemp(dir, checkProbeName+"-*")
	if err != nil {
		return fmt.Errorf("%s is not writable: %w", dir, err)
	}
	name := probe.Name()
	_ = probe.Close()
	return os.Remove(name)
}
