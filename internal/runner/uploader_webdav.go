package runner

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"github.com/nov12/backupload/internal/config"
)

// webDAVUploader uploads artifacts to WebDAV endpoints.
type webDAVUploader struct {
	baseURL    *url.URL
	httpClient *http.Client
	username   string
	password   string
}

// newWebDAVHTTPClient builds an HTTP client without an overall request timeout.
//
// http.Client.Timeout would also cover the request body, capping how long a
// file upload may take regardless of its size. Instead only connection setup
// is bounded here; control requests get a per-call deadline from ctx, and the
// PUT body is bounded by upload_timeout / stall_timeout (see uploadAttempt).
func newWebDAVHTTPClient(connectTimeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   connectTimeout,
		MaxIdleConns:          10,
		IdleConnTimeout:       90 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	return &http.Client{Transport: transport}
}

// newWebDAVUploader builds a WebDAV uploader from storage config.
func newWebDAVUploader(storage config.Storage, opts TransferOptions) (Uploader, error) {
	parsed, err := url.Parse(storage.Endpoint)
	if err != nil {
		return nil, err
	}
	return &webDAVUploader{
		baseURL:    parsed,
		httpClient: newWebDAVHTTPClient(opts.ConnectTimeout),
		username:   storage.Username,
		password:   storage.Password,
	}, nil
}

// EnsureDir creates remote directories segment by segment using MKCOL.
func (u *webDAVUploader) EnsureDir(ctx context.Context, remoteDir string) error {
	remoteDir = cleanRemotePath(remoteDir)
	if remoteDir == "/" {
		return nil
	}

	parts := strings.Split(strings.Trim(remoteDir, "/"), "/")
	current := ""
	for _, part := range parts {
		current = path.Join(current, part)
		if err := u.ensureCollection(ctx, "/"+current); err != nil {
			return err
		}
	}
	return nil
}

// Stat checks whether a remote file exists and reports its size (HEAD).
func (u *webDAVUploader) Stat(ctx context.Context, remoteFile string) (RemoteInfo, error) {
	fullURL := u.resolveURL(remoteFile)
	request, err := http.NewRequestWithContext(ctx, http.MethodHead, fullURL, nil)
	if err != nil {
		return RemoteInfo{}, err
	}
	request.SetBasicAuth(u.username, u.password)

	resp, err := u.httpClient.Do(request)
	if err != nil {
		return RemoteInfo{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		// ContentLength is -1 when the server does not send it.
		return RemoteInfo{Exists: true, Size: resp.ContentLength}, nil
	}
	if resp.StatusCode == http.StatusNotFound {
		return RemoteInfo{Size: -1}, nil
	}
	return RemoteInfo{}, &httpStatusError{op: "webdav HEAD", code: resp.StatusCode, status: resp.Status}
}

// httpStatusError is an unexpected HTTP status from a WebDAV server.
type httpStatusError struct {
	op     string
	code   int
	status string
}

func (e *httpStatusError) Error() string { return e.op + " failed: " + e.status }

// Upload sends local file bytes to remote path via PUT.
func (u *webDAVUploader) Upload(ctx context.Context, localFile, remoteFile string, progress ProgressFunc) error {
	file, err := os.Open(localFile)
	if err != nil {
		return err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return err
	}

	fullURL := u.resolveURL(remoteFile)
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, fullURL, newProgressReader(ctx, file, progress))
	if err != nil {
		return err
	}
	// Send a real Content-Length instead of chunked encoding: several WebDAV
	// servers/proxies reject or mishandle chunked PUTs of large files.
	request.ContentLength = info.Size()
	if info.Size() == 0 {
		request.Body = http.NoBody
	}
	request.SetBasicAuth(u.username, u.password)
	request.Header.Set("Content-Type", "application/octet-stream")

	resp, err := u.httpClient.Do(request)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	return fmt.Errorf("webdav PUT failed: %s, %s", resp.Status, string(body))
}

// Close closes uploader resources.
func (u *webDAVUploader) Close() error {
	return nil
}

func (u *webDAVUploader) mkcol(ctx context.Context, remoteDir string) (int, error) {
	fullURL := u.resolveURL(remoteDir)
	request, err := http.NewRequestWithContext(ctx, "MKCOL", fullURL, nil)
	if err != nil {
		return 0, err
	}
	request.SetBasicAuth(u.username, u.password)

	resp, err := u.httpClient.Do(request)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusConflict {
		// 405 indicates directory already exists. 409 may happen under concurrent creation.
		return resp.StatusCode, nil
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp.StatusCode, nil
	}
	return resp.StatusCode, fmt.Errorf("webdav MKCOL failed: %s", resp.Status)
}

func (u *webDAVUploader) resolveURL(remotePath string) string {
	base := *u.baseURL
	base.Path = path.Join(base.Path, strings.TrimPrefix(cleanRemotePath(remotePath), "/"))
	return base.String()
}

func (u *webDAVUploader) ensureCollection(ctx context.Context, remoteDir string) error {
	exists, err := u.collectionExists(ctx, remoteDir)
	if err == nil && exists {
		return nil
	}

	status, err := u.mkcol(ctx, remoteDir)
	if err == nil {
		return nil
	}

	if status == http.StatusNotFound {
		parent := path.Dir(cleanRemotePath(remoteDir))
		if parent == "." {
			parent = "/"
		}
		_, _ = u.collectionExists(ctx, parent)
		_, _ = u.propfind(ctx, parent, "1")

		if _, retryErr := u.mkcol(ctx, remoteDir); retryErr == nil {
			return nil
		}
		if ok, probeErr := u.collectionExists(ctx, remoteDir); probeErr == nil && ok {
			return nil
		}
	}

	return err
}

func (u *webDAVUploader) collectionExists(ctx context.Context, remoteDir string) (bool, error) {
	status, err := u.propfind(ctx, remoteDir, "0")
	if err != nil {
		return false, err
	}
	if status == http.StatusMultiStatus || status == http.StatusOK || status == http.StatusNoContent {
		return true, nil
	}
	if status == http.StatusNotFound {
		return false, nil
	}
	return false, nil
}

func (u *webDAVUploader) propfind(ctx context.Context, remotePath, depth string) (int, error) {
	fullURL := u.resolveURL(remotePath)
	request, err := http.NewRequestWithContext(ctx, "PROPFIND", fullURL, strings.NewReader(`<?xml version="1.0"?><propfind xmlns="DAV:"><propname/></propfind>`))
	if err != nil {
		return 0, err
	}
	request.SetBasicAuth(u.username, u.password)
	request.Header.Set("Depth", depth)
	request.Header.Set("Content-Type", "application/xml")

	resp, err := u.httpClient.Do(request)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 2048))
	return resp.StatusCode, nil
}
