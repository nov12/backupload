package runner

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"sync"

	"github.com/nov12/backupload/internal/config"

	"github.com/jlaffaye/ftp"
)

// ftpUploader uploads artifacts to FTP/FTPS endpoints.
type ftpUploader struct {
	conn      *ftp.ServerConn
	closeOnce sync.Once
	closeErr  error
}

// newFTPUploader dials and authenticates an FTP connection. ctx bounds the
// dial and login.
func newFTPUploader(ctx context.Context, storage config.Storage, opts TransferOptions) (Uploader, error) {
	port := storage.Port
	if port == 0 {
		port = 21
	}

	host := strings.TrimSpace(storage.Host)
	if host == "" {
		return nil, errors.New("ftp host is required")
	}

	dialOptions := []ftp.DialOption{ftp.DialWithContext(ctx)}
	if opts.ConnectTimeout > 0 {
		dialOptions = append(dialOptions, ftp.DialWithTimeout(opts.ConnectTimeout))
	}
	if storage.TLS != nil && *storage.TLS {
		dialOptions = append(dialOptions, ftp.DialWithExplicitTLS(&tls.Config{
			MinVersion:         tls.VersionTLS12,
			ServerName:         host,
			InsecureSkipVerify: opts.TLSSkipVerify,
		}))
	}

	conn, err := ftp.Dial(fmt.Sprintf("%s:%d", host, port), dialOptions...)
	if err != nil {
		return nil, err
	}

	uploader := &ftpUploader{conn: conn}
	if err := uploader.guard(ctx, func() error { return conn.Login(storage.Username, storage.Password) }); err != nil {
		_ = uploader.Close()
		return nil, err
	}

	return uploader, nil
}

// guard runs fn and, if ctx ends before fn returns, closes the connection so
// that a blocked FTP command or data transfer is interrupted (the FTP library
// itself does not support contexts). Servers abort the data transfer once the
// control connection is gone. The uploader is unusable afterwards, which is
// fine because every upload attempt opens a fresh connection.
func (u *ftpUploader) guard(ctx context.Context, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return context.Cause(ctx)
	}

	done := make(chan struct{})
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case <-ctx.Done():
			_ = u.Close()
		case <-done:
		}
	}()

	err := fn()
	close(done)
	<-watcherDone

	if err != nil && ctx.Err() != nil {
		return fmt.Errorf("%w: %v", context.Cause(ctx), err)
	}
	return err
}

// EnsureDir creates remote directories one level at a time.
func (u *ftpUploader) EnsureDir(ctx context.Context, remoteDir string) error {
	remoteDir = cleanRemotePath(remoteDir)
	if remoteDir == "/" {
		return nil
	}

	return u.guard(ctx, func() error {
		parts := strings.Split(strings.Trim(remoteDir, "/"), "/")
		current := ""
		for _, part := range parts {
			current = path.Join(current, part)
			target := "/" + current
			if err := u.conn.MakeDir(target); err != nil {
				if !isFTPIgnorableExists(err) {
					return err
				}
			}
		}
		return nil
	})
}

// Stat checks if a remote file exists and its size via SIZE.
func (u *ftpUploader) Stat(ctx context.Context, remoteFile string) (RemoteInfo, error) {
	info := RemoteInfo{Size: -1}
	err := u.guard(ctx, func() error {
		size, err := u.conn.FileSize(cleanRemotePath(remoteFile))
		if err == nil {
			info = RemoteInfo{Exists: true, Size: size}
			return nil
		}
		if isFTPNotFound(err) {
			return nil
		}
		return err
	})
	return info, err
}

// Upload stores a local file in the remote FTP path.
func (u *ftpUploader) Upload(ctx context.Context, localFile, remoteFile string, progress ProgressFunc) error {
	file, err := os.Open(localFile)
	if err != nil {
		return err
	}
	defer file.Close()

	return u.guard(ctx, func() error {
		return u.conn.Stor(cleanRemotePath(remoteFile), newProgressReader(ctx, file, progress))
	})
}

// Close logs out and closes the FTP connection. Safe to call more than once.
func (u *ftpUploader) Close() error {
	if u.conn == nil {
		return nil
	}
	u.closeOnce.Do(func() {
		u.closeErr = u.conn.Quit()
	})
	return u.closeErr
}

// isFTPIgnorableExists detects FTP errors caused by existing directories.
func isFTPIgnorableExists(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "file exists") || strings.Contains(text, "exists")
}

// isFTPNotFound detects not-found responses from FTP servers.
func isFTPNotFound(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "550") || strings.Contains(text, "not found")
}
