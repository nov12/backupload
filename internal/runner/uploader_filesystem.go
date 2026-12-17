package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nov12/backupload/internal/config"
)

// filesystemUploader uploads artifacts into a local or mounted directory.
// local/nfs/smb all share this implementation.
//
// Remote paths are paths INSIDE the storage, exactly like for webdav/ftp/s3:
// "/backup/docs/x.tar.gz" is written to <root>/backup/docs/x.tar.gz, and a path
// that would leave root is rejected (config.ResolveLocalPath).
//
// For nfs/smb the root must already exist: it is the mount point (or a
// directory on the share) and is never created, so an unmounted share cannot
// silently turn into a directory on the local disk.
type filesystemUploader struct {
	root string
	kind string
	host string
	port int
}

// newLocalUploader creates a local filesystem uploader.
func newLocalUploader(storage config.Storage) (Uploader, error) {
	return newFilesystemUploader(storage, "local")
}

// newNFSUploader creates an NFS uploader backed by a mounted path.
func newNFSUploader(storage config.Storage) (Uploader, error) {
	return newFilesystemUploader(storage, "nfs")
}

// newSMBUploader creates an SMB uploader backed by a mounted path.
func newSMBUploader(storage config.Storage) (Uploader, error) {
	return newFilesystemUploader(storage, "smb")
}

func newFilesystemUploader(storage config.Storage, kind string) (Uploader, error) {
	root := config.StorageRoot(storage)
	if root == "" {
		return nil, fmt.Errorf("%s root (or remote_path) is required", kind)
	}

	uploader := &filesystemUploader{root: filepath.Clean(root), kind: kind}
	if kind == "nfs" || kind == "smb" {
		host := strings.TrimSpace(storage.Host)
		if host == "" {
			return nil, fmt.Errorf("%s host is required", kind)
		}
		port := storage.Port
		if port == 0 {
			if kind == "nfs" {
				port = 2049
			} else {
				port = 445
			}
		}
		uploader.host = host
		uploader.port = port
	}

	return uploader, nil
}

// EnsureDir creates destination directories recursively.
func (u *filesystemUploader) EnsureDir(ctx context.Context, remoteDir string) error {
	dir, err := u.prepare(ctx, remoteDir)
	if err != nil {
		return err
	}
	return os.MkdirAll(dir, 0o755)
}

// Stat reports whether a destination file exists and its size.
func (u *filesystemUploader) Stat(ctx context.Context, remoteFile string) (RemoteInfo, error) {
	localPath, err := u.prepare(ctx, remoteFile)
	if err != nil {
		return RemoteInfo{}, err
	}
	info, err := os.Stat(localPath)
	if err == nil {
		return RemoteInfo{Exists: true, Size: info.Size()}, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return RemoteInfo{Size: -1}, nil
	}
	return RemoteInfo{}, err
}

// Upload copies local artifact data into destination path atomically
// (temporary file in the destination directory, then rename).
func (u *filesystemUploader) Upload(ctx context.Context, localFile, remoteFile string, progress ProgressFunc) error {
	dstPath, err := u.prepare(ctx, remoteFile)
	if err != nil {
		return err
	}

	src, err := os.Open(localFile)
	if err != nil {
		return err
	}
	defer src.Close()

	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(filepath.Dir(dstPath), ".upload-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()

	if _, err := io.Copy(tmp, newProgressReader(ctx, src, progress)); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	return nil
}

// Close is a no-op for filesystem uploader.
func (u *filesystemUploader) Close() error {
	return nil
}

// prepare checks the endpoint and the root, then maps remotePath into root.
func (u *filesystemUploader) prepare(ctx context.Context, remotePath string) (string, error) {
	if err := u.probeEndpoint(ctx); err != nil {
		return "", err
	}
	if err := u.checkRoot(); err != nil {
		return "", err
	}
	return config.ResolveLocalPath(u.root, remotePath)
}

// checkRoot makes sure the storage root exists. local roots are created on
// demand; nfs/smb roots must already exist (see filesystemUploader).
func (u *filesystemUploader) checkRoot() error {
	info, err := os.Stat(u.root)
	switch {
	case err == nil && info.IsDir():
		return nil
	case err == nil:
		return fmt.Errorf("%s root %s is not a directory", u.kind, u.root)
	case errors.Is(err, os.ErrNotExist) && u.kind == "local":
		return os.MkdirAll(u.root, 0o755)
	case errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("%s root %s does not exist (is the share mounted?); it is never created automatically", u.kind, u.root)
	default:
		return err
	}
}

func (u *filesystemUploader) probeEndpoint(ctx context.Context) error {
	if u.kind != "nfs" && u.kind != "smb" {
		return nil
	}
	dialer := net.Dialer{Timeout: 3 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", fmt.Sprintf("%s:%d", u.host, u.port))
	if err != nil {
		return fmt.Errorf("%s endpoint %s:%d unreachable: %w", u.kind, u.host, u.port, err)
	}
	_ = conn.Close()
	return nil
}
