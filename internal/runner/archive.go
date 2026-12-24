package runner

import (
	"archive/tar"
	"archive/zip"
	"compress/flate"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// FileEntry describes one source file to be packed.
type FileEntry struct {
	AbsPath string
	RelPath string
	Info    fs.FileInfo
}

// EntrySkip describes a skipped (or partially archived) source path and the reason.
type EntrySkip struct {
	Path string
	Err  error
}

func isSkippableEntryErr(err error) bool {
	// Skip permission and not-exist errors
	if errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrNotExist) {
		return true
	}
	// Skip path-related I/O errors (e.g., ENODEV "no such device or address", EIO, etc.)
	// These are all recoverable filesystem issues, not programming errors.
	var pathErr *os.PathError
	return errors.As(err, &pathErr)
}

// errNotRegular reports a source that is not a regular file (FIFO, socket, device...).
func errNotRegular(info fs.FileInfo) error {
	return fmt.Errorf("not a regular file (%s), skipped", info.Mode().Type())
}

// collectEntries expands source files and directories into a stable file list.
// Only regular files are collected: FIFOs would block forever when opened and
// device files could be read endlessly.
func collectEntries(sources []string, exclude []string, followSymlinks bool) ([]FileEntry, []EntrySkip, error) {
	return collectEntriesExcept(sources, exclude, followSymlinks, nil)
}

// collectEntriesExcept is collectEntries leaving out the directories below a
// source for which skipDir (may be nil) returns true.
func collectEntriesExcept(sources []string, exclude []string, followSymlinks bool, skipDir func(path string) bool) ([]FileEntry, []EntrySkip, error) {
	entries := make([]FileEntry, 0)
	skipped := make([]EntrySkip, 0)

	for _, source := range sources {
		cleanSource := filepath.Clean(source)
		info, err := os.Lstat(cleanSource)
		if err != nil {
			if isSkippableEntryErr(err) {
				skipped = append(skipped, EntrySkip{Path: cleanSource, Err: err})
				continue
			}
			return nil, skipped, err
		}

		baseName := filepath.Base(cleanSource)

		// Determine if source is a directory, following symlinks if enabled
		// If source is a symlink, resolve it for walking
		walkPath := cleanSource
		isDir := info.IsDir()
		if info.Mode()&os.ModeSymlink != 0 && followSymlinks {
			statInfo, err := os.Stat(cleanSource)
			if err == nil {
				isDir = statInfo.IsDir()
				// Resolve symlink to actual path for WalkDir
				realPath, err := filepath.EvalSymlinks(cleanSource)
				if err == nil {
					walkPath = realPath
				}
			}
		}

		if isDir {
			err = filepath.WalkDir(walkPath, func(path string, dirEntry fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					if isSkippableEntryErr(walkErr) {
						skipped = append(skipped, EntrySkip{Path: path, Err: walkErr})
						if dirEntry != nil && dirEntry.IsDir() {
							return filepath.SkipDir
						}
						return nil
					}
					return walkErr
				}

				relToSource, err := filepath.Rel(walkPath, path)
				if err != nil {
					return err
				}
				if relToSource == "." {
					return nil
				}
				if skipDir != nil && dirEntry.IsDir() && skipDir(path) {
					return filepath.SkipDir
				}

				relPath := filepath.ToSlash(filepath.Join(baseName, relToSource))
				if matchesExclude(relPath, exclude) {
					if dirEntry.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}

				if dirEntry.Type()&os.ModeSymlink != 0 && !followSymlinks {
					if dirEntry.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}

				statInfo, err := os.Stat(path)
				if err != nil {
					if isSkippableEntryErr(err) {
						skipped = append(skipped, EntrySkip{Path: path, Err: err})
						if dirEntry.IsDir() {
							return filepath.SkipDir
						}
						return nil
					}
					return err
				}
				if statInfo.IsDir() {
					return nil
				}
				if !statInfo.Mode().IsRegular() {
					skipped = append(skipped, EntrySkip{Path: path, Err: errNotRegular(statInfo)})
					return nil
				}

				sourceHandle, err := os.Open(path)
				if err != nil {
					if isSkippableEntryErr(err) {
						skipped = append(skipped, EntrySkip{Path: path, Err: err})
						return nil
					}
					return err
				}
				_ = sourceHandle.Close()

				entries = append(entries, FileEntry{
					AbsPath: path,
					RelPath: relPath,
					Info:    statInfo,
				})
				return nil
			})
			if err != nil {
				return nil, skipped, err
			}
			continue
		}

		relPath := filepath.ToSlash(baseName)
		if matchesExclude(relPath, exclude) {
			continue
		}

		if info.Mode()&os.ModeSymlink != 0 && !followSymlinks {
			continue
		}

		targetInfo, err := os.Stat(cleanSource)
		if err != nil {
			if isSkippableEntryErr(err) {
				skipped = append(skipped, EntrySkip{Path: cleanSource, Err: err})
				continue
			}
			return nil, skipped, err
		}
		if !targetInfo.Mode().IsRegular() {
			skipped = append(skipped, EntrySkip{Path: cleanSource, Err: errNotRegular(targetInfo)})
			continue
		}

		if sourceHandle, err := os.Open(cleanSource); err != nil {
			if isSkippableEntryErr(err) {
				skipped = append(skipped, EntrySkip{Path: cleanSource, Err: err})
				continue
			}
			return nil, skipped, err
		} else {
			_ = sourceHandle.Close()
		}
		entries = append(entries, FileEntry{AbsPath: cleanSource, RelPath: relPath, Info: targetInfo})
	}

	if len(entries) == 0 {
		return nil, skipped, errors.New("no readable files matched sources after exclude filtering")
	}

	return entries, skipped, nil
}

// createArchive writes entries into the requested archive format. Files that
// vanish or change while being archived produce warnings instead of failing
// the whole archive.
func createArchive(ctx context.Context, dstPath, archiveFormat, compressionLevel string, entries []FileEntry) ([]EntrySkip, error) {
	return writeFile(dstPath, func(out io.Writer) ([]EntrySkip, error) {
		switch archiveFormat {
		case "zip":
			return writeZip(ctx, out, compressionLevel, entries)
		case "tar.gz":
			return writeTarGz(ctx, out, compressionLevel, entries)
		case "tar.zst":
			return writeTarZst(ctx, out, compressionLevel, entries)
		default:
			return nil, fmt.Errorf("unsupported archive format %q", archiveFormat)
		}
	})
}

// createPlainArtifact creates an uncompressed artifact when compress=false.
func createPlainArtifact(ctx context.Context, dstPath string, entries []FileEntry) ([]EntrySkip, error) {
	if len(entries) == 1 {
		return nil, writeFileWith(dstPath, func(out io.Writer) error {
			return copyIntoWriter(ctx, entries[0].AbsPath, out)
		})
	}
	// Multiple files without compression are bundled as tar to preserve structure.
	return writeFile(dstPath, func(out io.Writer) ([]EntrySkip, error) {
		tw := tar.NewWriter(out)
		warnings, err := writeTarEntries(ctx, tw, entries)
		if err != nil {
			_ = tw.Close()
			return warnings, err
		}
		return warnings, tw.Close()
	})
}

// writeFile is writeFileWith for writers that also return warnings.
func writeFile(dstPath string, write func(io.Writer) ([]EntrySkip, error)) ([]EntrySkip, error) {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return nil, err
	}
	var warnings []EntrySkip
	err := writeFileWith(dstPath, func(out io.Writer) error {
		var err error
		warnings, err = write(out)
		return err
	})
	return warnings, err
}

// writeZip writes a zip archive using the selected compression level.
func writeZip(ctx context.Context, dst io.Writer, compressionLevel string, entries []FileEntry) ([]EntrySkip, error) {
	zipLevel := flate.DefaultCompression
	switch compressionLevel {
	case "fast":
		zipLevel = flate.BestSpeed
	case "best":
		zipLevel = flate.BestCompression
	}

	zw := zip.NewWriter(dst)
	zw.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(w, zipLevel)
	})

	var warnings []EntrySkip
	buf := make([]byte, 256*1024)
	for _, entry := range entries {
		file, info, err := openEntry(entry)
		if err != nil {
			if isSkippableEntryErr(err) || errors.Is(err, errSkipEntry) {
				warnings = append(warnings, EntrySkip{Path: entry.AbsPath, Err: err})
				continue
			}
			_ = zw.Close()
			return warnings, err
		}

		header, err := zip.FileInfoHeader(info)
		if err != nil {
			_ = file.Close()
			_ = zw.Close()
			return warnings, err
		}
		header.Name = entry.RelPath
		header.Method = zip.Deflate

		w, err := zw.CreateHeader(header)
		if err != nil {
			_ = file.Close()
			_ = zw.Close()
			return warnings, err
		}

		// Zip entries need no size up front: copy whatever can be read.
		warning, err := copyEntryData(ctx, w, file, info, -1, buf)
		_ = file.Close()
		if err != nil {
			_ = zw.Close()
			return warnings, err
		}
		if warning != "" {
			warnings = append(warnings, EntrySkip{Path: entry.AbsPath, Err: errors.New(warning)})
		}
	}

	return warnings, zw.Close()
}

// writeTarGz writes a tar.gz archive.
func writeTarGz(ctx context.Context, dst io.Writer, compressionLevel string, entries []FileEntry) ([]EntrySkip, error) {
	gzipLevel := gzip.DefaultCompression
	switch compressionLevel {
	case "fast":
		gzipLevel = gzip.BestSpeed
	case "best":
		gzipLevel = gzip.BestCompression
	}

	gw, err := gzip.NewWriterLevel(dst, gzipLevel)
	if err != nil {
		return nil, err
	}
	tw := tar.NewWriter(gw)

	warnings, err := writeTarEntries(ctx, tw, entries)
	if err != nil {
		_ = tw.Close()
		_ = gw.Close()
		return warnings, err
	}

	if err := tw.Close(); err != nil {
		_ = gw.Close()
		return warnings, err
	}
	return warnings, gw.Close()
}

// writeTarZst writes a tar.zst archive.
func writeTarZst(ctx context.Context, dst io.Writer, compressionLevel string, entries []FileEntry) ([]EntrySkip, error) {
	zstdLevel := zstd.SpeedDefault
	switch compressionLevel {
	case "fast":
		zstdLevel = zstd.SpeedFastest
	case "best":
		zstdLevel = zstd.SpeedBestCompression
	}

	zw, err := zstd.NewWriter(dst, zstd.WithEncoderLevel(zstdLevel))
	if err != nil {
		return nil, err
	}
	tw := tar.NewWriter(zw)

	warnings, err := writeTarEntries(ctx, tw, entries)
	if err != nil {
		_ = tw.Close()
		_ = zw.Close()
		return warnings, err
	}

	if err := tw.Close(); err != nil {
		_ = zw.Close()
		return warnings, err
	}
	return warnings, zw.Close()
}

// writeTarEntries serializes file entries into a tar writer.
//
// Each file is re-opened and re-stat'ed right before it is written, so the tar
// header matches the file as it is now. If the file then changes while being
// read, the entry is kept consistent the way GNU tar does it: data beyond the
// header size is dropped, missing data is zero-padded, and a warning is
// returned instead of an error that would fail the whole backup.
func writeTarEntries(ctx context.Context, tw *tar.Writer, entries []FileEntry) ([]EntrySkip, error) {
	var warnings []EntrySkip
	buf := make([]byte, 256*1024)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return warnings, context.Cause(ctx)
		}

		file, info, err := openEntry(entry)
		if err != nil {
			if isSkippableEntryErr(err) || errors.Is(err, errSkipEntry) {
				warnings = append(warnings, EntrySkip{Path: entry.AbsPath, Err: err})
				continue
			}
			return warnings, err
		}

		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			_ = file.Close()
			return warnings, err
		}
		header.Name = entry.RelPath
		if err := tw.WriteHeader(header); err != nil {
			_ = file.Close()
			return warnings, err
		}

		warning, err := copyEntryData(ctx, tw, file, info, info.Size(), buf)
		_ = file.Close()
		if err != nil {
			return warnings, err
		}
		if warning != "" {
			warnings = append(warnings, EntrySkip{Path: entry.AbsPath, Err: errors.New(warning)})
		}
	}
	return warnings, nil
}

// errSkipEntry marks an entry that is no longer archivable (e.g. replaced by a FIFO).
var errSkipEntry = errors.New("entry skipped")

// openEntry opens a collected file and returns fresh metadata for it.
func openEntry(entry FileEntry) (*os.File, fs.FileInfo, error) {
	// Check before opening: open() on a FIFO blocks until a writer appears.
	if info, err := os.Stat(entry.AbsPath); err != nil {
		return nil, nil, err
	} else if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%w: %v", errSkipEntry, errNotRegular(info))
	}
	file, err := os.Open(entry.AbsPath)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, nil, fmt.Errorf("%w: %v", errSkipEntry, errNotRegular(info))
	}
	return file, info, nil
}

// copyEntryData streams one file into an archive entry.
//
// With size >= 0 exactly size bytes are written (tar): a file that shrank or
// hit a read error is zero-padded, a file that grew is truncated. With
// size < 0 everything readable is written (zip). Errors are returned only for
// write failures and cancellation; data problems become a warning string.
func copyEntryData(ctx context.Context, dst io.Writer, file *os.File, before fs.FileInfo, size int64, buf []byte) (string, error) {
	var written int64
	var readErr error
	for size < 0 || written < size {
		if err := ctx.Err(); err != nil {
			return "", context.Cause(ctx)
		}
		chunk := buf
		if size >= 0 && int64(len(chunk)) > size-written {
			chunk = chunk[:size-written]
		}
		n, err := file.Read(chunk)
		if n > 0 {
			if _, werr := dst.Write(chunk[:n]); werr != nil {
				return "", werr
			}
			written += int64(n)
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				readErr = err
			}
			break
		}
	}

	var warning string
	switch {
	case size >= 0 && written < size:
		if err := writeZeros(dst, size-written, buf); err != nil {
			return "", err
		}
		if readErr != nil {
			warning = fmt.Sprintf("read error after %s, remaining %s padded with zeros: %v", formatBytes(written), formatBytes(size-written), readErr)
		} else {
			warning = fmt.Sprintf("file shrank while being archived (%s expected, %s read), padded with zeros", formatBytes(size), formatBytes(written))
		}
	case readErr != nil:
		warning = fmt.Sprintf("read error after %s, entry truncated: %v", formatBytes(written), readErr)
	case size >= 0:
		if n, _ := file.Read(buf[:1]); n > 0 {
			warning = fmt.Sprintf("file grew while being archived, only the first %s were archived", formatBytes(size))
		}
	}

	if warning == "" {
		if after, err := file.Stat(); err == nil && !after.ModTime().Equal(before.ModTime()) {
			warning = "file changed while being archived; archived content may be inconsistent"
		}
	}
	return warning, nil
}

// writeZeros writes n zero bytes.
func writeZeros(dst io.Writer, n int64, buf []byte) error {
	clear(buf)
	for n > 0 {
		chunk := buf
		if int64(len(chunk)) > n {
			chunk = chunk[:n]
		}
		if _, err := dst.Write(chunk); err != nil {
			return err
		}
		n -= int64(len(chunk))
	}
	return nil
}

// copyIntoWriter streams source file data into a destination writer.
func copyIntoWriter(ctx context.Context, srcPath string, dst io.Writer) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()
	_, err = io.Copy(dst, newProgressReader(ctx, src, nil))
	return err
}

// copyFile copies one file to another path.
func copyFile(srcPath, dstPath string) error {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}

	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()

	dst, err := os.Create(dstPath)
	if err != nil {
		return err
	}
	defer dst.Close()

	if _, err := io.Copy(dst, src); err != nil {
		return err
	}
	return dst.Close()
}

// matchesExclude reports whether relPath should be excluded.
//
// Pattern matching rules (applied in order, first match wins):
//  1. Trailing slash is stripped — "node_modules/" behaves like "node_modules".
//  2. Exact base name match — "*.tmp", ".DS_Store", "node_modules".
//  3. Full relative path match — "vendor/generated" matches that specific subpath.
//  4. Double-star glob — "**/node_modules", "**/*.log", "src/**/gen".
func matchesExclude(relPath string, patterns []string) bool {
	for _, raw := range patterns {
		pattern := strings.TrimSpace(raw)
		if pattern == "" {
			continue
		}
		// Strip trailing slash so "dir/" behaves the same as "dir".
		pattern = strings.TrimSuffix(pattern, "/")

		base := filepath.Base(relPath)
		normRel := filepath.ToSlash(relPath)

		// 1. Base name match (handles "*.tmp", ".DS_Store", "node_modules")
		if ok, _ := filepath.Match(pattern, base); ok {
			return true
		}

		// 2. Full relative path match (handles "vendor/generated")
		if ok, _ := filepath.Match(pattern, normRel); ok {
			return true
		}

		// 3. Double-star match (handles "**/node_modules", "**/*.log", "src/**/gen")
		if strings.Contains(pattern, "**") {
			if doubleStarMatch(filepath.ToSlash(pattern), normRel) {
				return true
			}
		}
	}
	return false
}

// doubleStarMatch matches path against pattern where "**" matches zero or more
// slash-separated path segments. All other segments use filepath.Match rules.
func doubleStarMatch(pattern, path string) bool {
	return matchSegments(strings.Split(pattern, "/"), strings.Split(path, "/"))
}

// matchSegments recursively matches a slice of pattern segments against path segments.
func matchSegments(patSegs, pathSegs []string) bool {
	for i, seg := range patSegs {
		if seg == "**" {
			remaining := patSegs[i+1:]
			// Try consuming 0 to len(pathSegs) path segments for "**".
			for j := 0; j <= len(pathSegs); j++ {
				if matchSegments(remaining, pathSegs[j:]) {
					return true
				}
			}
			return false
		}
		if len(pathSegs) == 0 {
			return false
		}
		ok, _ := filepath.Match(seg, pathSegs[0])
		if !ok {
			return false
		}
		pathSegs = pathSegs[1:]
	}
	return len(pathSegs) == 0
}
