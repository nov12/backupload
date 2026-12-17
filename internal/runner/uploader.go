package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"time"

	"github.com/nov12/backupload/internal/config"
)

// RemoteInfo describes a remote file.
type RemoteInfo struct {
	Exists bool
	// Size is the remote size in bytes, or -1 when the server does not report it.
	Size int64
}

// Uploader defines storage operations shared by all remote backends.
//
// Upload must report transferred bytes through progress (which may be nil) and
// should honor ctx cancellation; it must not impose its own wall-clock limit on
// the transfer, since files can be arbitrarily large.
type Uploader interface {
	EnsureDir(ctx context.Context, remoteDir string) error
	Stat(ctx context.Context, remoteFile string) (RemoteInfo, error)
	Upload(ctx context.Context, localFile, remoteFile string, progress ProgressFunc) error
	Close() error
}

// uploaderFactory opens a fresh uploader (connection) for one upload attempt.
type uploaderFactory func(ctx context.Context) (Uploader, error)

// newUploader creates a concrete uploader by storage type.
// ctx bounds connection setup only (dial, TLS, login).
func newUploader(ctx context.Context, storage config.Storage, opts TransferOptions) (Uploader, error) {
	switch storage.Type {
	case "webdav":
		return newWebDAVUploader(storage, opts)
	case "ftp":
		return newFTPUploader(ctx, storage, opts)
	case "s3":
		return newS3Uploader(storage, opts)
	case "local":
		return newLocalUploader(storage)
	case "nfs":
		return newNFSUploader(storage)
	case "smb":
		return newSMBUploader(storage)
	default:
		return nil, fmt.Errorf("unsupported storage type %q", storage.Type)
	}
}

// uploadWithRetry uploads one file to one target, retrying failures.
//
// retry is the maximum number of attempts. Every attempt opens a new
// connection through factory, so a connection that broke (or was aborted by a
// timeout) mid-transfer is never reused, and connection failures are retried
// too. Waits between attempts grow exponentially from opts.RetryDelay.
func uploadWithRetry(ctx context.Context, logger *leveledLogger, factory uploaderFactory, localFile, remoteFile string, retry int, checkExists bool, opts TransferOptions) error {
	if retry < 1 {
		retry = 1
	}

	info, err := os.Stat(localFile)
	if err != nil {
		return err
	}
	size := info.Size()

	var lastErr error
	attempts := 0
	for attempt := 1; attempt <= retry; attempt++ {
		if err := ctx.Err(); err != nil {
			if lastErr == nil {
				lastErr = context.Cause(ctx)
			}
			break
		}
		attempts = attempt
		logger.Debugf("upload attempt %d/%d: %s -> %s (%s, upload_timeout=%s stall_timeout=%s connect_timeout=%s)",
			attempt, retry, localFile, remoteFile, formatBytes(size),
			formatTimeout(opts.UploadTimeout), formatTimeout(opts.StallTimeout), formatTimeout(opts.ConnectTimeout))

		err := uploadAttempt(ctx, logger, factory, localFile, remoteFile, size, checkExists, opts)
		if err == nil {
			return nil
		}
		lastErr = err
		logger.Warnf("upload attempt %d/%d failed: %s -> %s: %v", attempt, retry, localFile, remoteFile, err)

		if ctx.Err() != nil {
			break
		}
		if attempt < retry {
			delay := retryBackoff(opts.RetryDelay, attempt)
			logger.Infof("retrying upload of %s in %s (attempt %d/%d)", remoteFile, delay, attempt+1, retry)
			select {
			case <-ctx.Done():
			case <-time.After(delay):
			}
		}
	}

	if ctx.Err() != nil {
		return fmt.Errorf("upload interrupted after %d of %d attempt(s): %w", attempts, retry, lastErr)
	}
	return fmt.Errorf("upload failed after %d attempt(s): %w", attempts, lastErr)
}

// uploadAttempt performs one connect → ensure dir → (exists check) → transfer cycle.
func uploadAttempt(ctx context.Context, logger *leveledLogger, factory uploaderFactory, localFile, remoteFile string, size int64, checkExists bool, opts TransferOptions) error {
	connectCtx, cancel := withOptionalTimeout(ctx, opts.ConnectTimeout)
	uploader, err := factory(connectCtx)
	cancel()
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer uploader.Close()

	stepCtx, cancel := withOptionalTimeout(ctx, opts.ConnectTimeout)
	err = uploader.EnsureDir(stepCtx, path.Dir(remoteFile))
	cancel()
	if err != nil {
		return fmt.Errorf("ensure remote dir: %w", err)
	}

	if checkExists {
		stepCtx, cancel := withOptionalTimeout(ctx, opts.ConnectTimeout)
		remote, err := uploader.Stat(stepCtx, remoteFile)
		cancel()
		switch {
		case err != nil:
			logger.Debugf("remote exists check failed, uploading anyway: %v", err)
		case !remote.Exists:
		case remote.Size == size:
			logger.Infof("remote file already exists with the same size (%s), skip upload: %s", formatBytes(size), remoteFile)
			return nil
		case remote.Size < 0:
			logger.Infof("remote file exists but the server does not report its size; uploading again to be safe: %s", remoteFile)
		default:
			logger.Warnf("remote file exists but its size differs (remote %s, local %s), probably an interrupted upload; uploading again: %s",
				formatBytes(remote.Size), formatBytes(size), remoteFile)
		}
	}

	attemptCtx, cancelAttempt := context.WithCancelCause(ctx)
	defer cancelAttempt(nil)
	if opts.UploadTimeout > 0 {
		var cancelTimeout context.CancelFunc
		attemptCtx, cancelTimeout = context.WithTimeoutCause(attemptCtx, opts.UploadTimeout,
			fmt.Errorf("upload_timeout %s exceeded", opts.UploadTimeout))
		defer cancelTimeout()
	}

	monitor := startTransferMonitor(monitorConfig{
		total:            size,
		stallTimeout:     opts.StallTimeout,
		progressInterval: opts.ProgressInterval,
		onStall:          cancelAttempt,
		report: func(sent, total int64, elapsed time.Duration) {
			logger.Infof("uploading %s: %s", remoteFile, formatProgress(sent, total, elapsed))
		},
	})
	started := time.Now()
	err = uploader.Upload(attemptCtx, localFile, remoteFile, monitor.Progress)
	monitor.Stop()
	elapsed := time.Since(started)

	if err != nil {
		// Surface the real reason (stall / upload_timeout / interrupt) instead of a bare "context canceled".
		if attemptCtx.Err() != nil {
			if cause := context.Cause(attemptCtx); cause != nil && !errors.Is(err, cause) {
				err = fmt.Errorf("%w (after %s, %s sent): %v", cause, elapsed.Round(time.Second), formatBytes(monitor.Sent()), err)
			}
		}
		return err
	}

	logger.Infof("uploaded %s in %s (%s): %s", formatBytes(size), elapsed.Round(time.Millisecond), formatRate(size, elapsed), remoteFile)
	return nil
}

// cleanRemotePath normalizes remote paths while preserving absolute style.
func cleanRemotePath(remote string) string {
	if remote == "" {
		return "/"
	}
	clean := path.Clean(strings.ReplaceAll(remote, "\\", "/"))
	if strings.HasPrefix(remote, "/") && !strings.HasPrefix(clean, "/") {
		clean = "/" + clean
	}
	if clean == "." {
		return "/"
	}
	return clean
}

// joinRemoteFile appends fileName to a normalized remote directory of a
// network storage (webdav/ftp/s3), where an empty or "." directory is the root.
func joinRemoteFile(remoteDir, fileName string) string {
	cleanDir := strings.TrimSuffix(cleanRemotePath(remoteDir), "/")
	if cleanDir == "" || cleanDir == "/" {
		return "/" + fileName
	}
	return cleanDir + "/" + fileName
}
