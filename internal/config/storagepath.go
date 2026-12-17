package config

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

// Remote path semantics are the same for every storage type:
//
//	storage.remote_path, tasks.targets.remote_path and subdir are paths INSIDE
//	the storage. A target's remote_path replaces the storage's default
//	remote_path, subdir is appended, and the result can never leave the storage.
//
// What "the storage" is depends on the type:
//
//	webdav: the endpoint URL     ftp: the FTP root     s3: the bucket
//	local / nfs / smb: the local directory given by `root` (for nfs/smb the
//	mount point of the share).
//
// For local/nfs/smb `root` may be omitted (the 0.6.x style). Then
// storage.remote_path itself is the root and the storage's default remote path
// is the root directory "/".

// IsFilesystemType reports whether a storage type writes to a local or mounted directory.
func IsFilesystemType(storageType string) bool {
	return storageType == "local" || storageType == "nfs" || storageType == "smb"
}

// StorageRoot returns the local root directory of a local/nfs/smb storage.
func StorageRoot(storage Storage) string {
	if root := strings.TrimSpace(storage.Root); root != "" {
		return root
	}
	return strings.TrimSpace(storage.RemotePath)
}

// StorageDefaultRemotePath returns the in-storage path used by targets that do
// not set their own remote_path.
func StorageDefaultRemotePath(storage Storage) string {
	if IsFilesystemType(storage.Type) && strings.TrimSpace(storage.Root) == "" {
		// remote_path is the root itself in the root-less (0.6.x) form.
		return "/"
	}
	return storage.RemotePath
}

// hasParentSegment reports whether p contains a ".." path segment.
func hasParentSegment(p string) bool {
	for _, segment := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if segment == ".." {
			return true
		}
	}
	return false
}

// ResolveLocalPath maps an in-storage path ("/backup/docs/file") to a path
// under root. It fails for anything that could end up outside root: ".."
// segments, and on Windows volume names or reserved device names.
func ResolveLocalPath(root, remotePath string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", fmt.Errorf("storage root is empty")
	}
	normalized := strings.ReplaceAll(remotePath, "\\", "/")
	if hasParentSegment(normalized) {
		return "", fmt.Errorf("path %q contains \"..\"; remote paths must stay inside the storage root %q", remotePath, root)
	}
	rel := strings.TrimPrefix(path.Clean("/"+normalized), "/")
	cleanRoot := filepath.Clean(root)
	if rel == "" {
		return cleanRoot, nil
	}
	local := filepath.FromSlash(rel)
	if !filepath.IsLocal(local) {
		return "", fmt.Errorf("path %q is not a plain relative path; remote paths must stay inside the storage root %q", remotePath, root)
	}
	return filepath.Join(cleanRoot, local), nil
}
