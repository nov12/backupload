package runner

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/nov12/backupload/internal/config"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/encrypt"
)

// s3Uploader uploads artifacts to S3-compatible object storage.
type s3Uploader struct {
	client *minio.Client
	bucket string
	sse    encrypt.ServerSide
}

// newS3Uploader creates an S3 uploader for AWS S3 or compatible endpoints.
func newS3Uploader(storage config.Storage, opts TransferOptions) (Uploader, error) {
	endpoint := strings.TrimPrefix(strings.TrimPrefix(storage.Endpoint, "https://"), "http://")
	endpoint = strings.TrimSuffix(endpoint, "/")
	useSSL := strings.HasPrefix(strings.ToLower(storage.Endpoint), "https://")

	// minio's transport has no overall request timeout (large objects are fine);
	// only align connection setup with connect_timeout.
	transport, err := minio.DefaultTransport(useSSL)
	if err != nil {
		return nil, err
	}
	transport.DialContext = (&net.Dialer{Timeout: opts.ConnectTimeout, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = opts.ConnectTimeout

	lookup := minio.BucketLookupAuto
	if storage.ForcePathStyle != nil && *storage.ForcePathStyle {
		lookup = minio.BucketLookupPath
	}

	sse, err := s3ServerSideEncryption(storage.ServerSideEncryption)
	if err != nil {
		return nil, err
	}

	client, err := minio.New(endpoint, &minio.Options{
		Creds:        credentials.NewStaticV4(storage.AccessKey, storage.SecretKey, ""),
		Secure:       useSSL,
		Region:       storage.Region,
		Transport:    transport,
		BucketLookup: lookup,
	})
	if err != nil {
		return nil, err
	}

	return &s3Uploader{client: client, bucket: storage.Bucket, sse: sse}, nil
}

// s3ServerSideEncryption maps the server_side_encryption setting.
func s3ServerSideEncryption(value string) (encrypt.ServerSide, error) {
	switch strings.TrimSpace(value) {
	case "":
		return nil, nil
	case "AES256":
		return encrypt.NewSSE(), nil
	case "aws:kms":
		return encrypt.NewSSEKMS("", nil)
	default:
		return nil, fmt.Errorf("unsupported server_side_encryption %q (expected \"\", \"AES256\" or \"aws:kms\")", value)
	}
}

// probeAccess is called when looking up an object was refused. A HEAD
// response has no body, so a wrong secret and a key without read permission
// both look like 403 there; a one-key listing (GET) tells them apart.
func (u *s3Uploader) probeAccess(ctx context.Context, remoteDir string) (string, error) {
	prefix := strings.TrimPrefix(cleanRemotePath(remoteDir), "/")
	ctx, cancel := context.WithCancel(ctx) // stops the listing after the first result
	defer cancel()
	object, ok := <-u.client.ListObjects(ctx, u.bucket, minio.ListObjectsOptions{Prefix: prefix, MaxKeys: 1})
	if ok && object.Err != nil {
		return s3AccessResult(minio.ToErrorResponse(object.Err).Code, object.Err)
	}
	return "", nil
}

// s3AccessResult classifies the error of a listing after a refused lookup.
func s3AccessResult(code string, err error) (string, error) {
	if code == "AccessDenied" {
		return "the key may not read or list the bucket; that is fine for a write-only backup key, which only needs to upload", nil
	}
	return "", err
}

// EnsureDir is a no-op: S3 has no directories, keys with a common prefix are
// enough. (Directory marker objects cost requests and extra permissions.)
func (u *s3Uploader) EnsureDir(ctx context.Context, remoteDir string) error {
	return nil
}

// Stat reports whether a key is present and its size.
func (u *s3Uploader) Stat(ctx context.Context, remoteFile string) (RemoteInfo, error) {
	remoteFile = strings.TrimPrefix(cleanRemotePath(remoteFile), "/")
	info, err := u.client.StatObject(ctx, u.bucket, remoteFile, minio.StatObjectOptions{})
	if err == nil {
		return RemoteInfo{Exists: true, Size: info.Size}, nil
	}

	response := minio.ToErrorResponse(err)
	if response.Code == "NoSuchKey" || response.Code == "NotFound" {
		return RemoteInfo{Size: -1}, nil
	}
	return RemoteInfo{}, err
}

// Upload puts a local file into object storage.
func (u *s3Uploader) Upload(ctx context.Context, localFile, remoteFile string, progress ProgressFunc) error {
	remoteFile = strings.TrimPrefix(cleanRemotePath(remoteFile), "/")
	_, err := u.client.FPutObject(ctx, u.bucket, remoteFile, localFile, minio.PutObjectOptions{
		ContentType:          "application/octet-stream",
		Progress:             progressHook{progress: progress},
		ServerSideEncryption: u.sse,
	})
	if err != nil {
		return fmt.Errorf("s3 upload failed: %w", err)
	}
	return nil
}

// Close is a no-op for stateless S3 clients.
func (u *s3Uploader) Close() error {
	return nil
}
