//go:build webui

package webui

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// HandoffEnv names the environment variable through which a web UI that
// restarts itself after an upgrade passes its handoff file to the new process.
const HandoffEnv = "BACKUPLOAD_WEBUI_HANDOFF"

const handoffPrefix = "backupload-handoff-"

// Handoff carries state across the self-restart after an upgrade, so the
// browser stays logged in and can show that the upgrade succeeded.
type Handoff struct {
	// From is the version that installed the upgrade.
	From     string           `json:"from"`
	Sessions []handoffSession `json:"sessions"`
}

// handoffSession is a session keyed by the SHA-256 of its cookie token; the
// token itself is never written down.
type handoffSession struct {
	Key     string    `json:"key"`
	User    string    `json:"user"`
	CSRF    string    `json:"csrf"`
	Expires time.Time `json:"expires"`
}

// writeHandoff stores h in a new 0600 file in the system temp directory.
func writeHandoff(h Handoff) (string, error) {
	data, err := json.Marshal(h)
	if err != nil {
		return "", err
	}
	file, err := os.CreateTemp("", handoffPrefix+"*.json") // CreateTemp uses mode 0600
	if err != nil {
		return "", err
	}
	_, err = file.Write(data)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}

// ReadHandoff loads and deletes a handoff file written by writeHandoff.
// Only files that look like ours are read: in the temp directory, with our
// name prefix, a regular file that only its owner can access.
func ReadHandoff(path string) (*Handoff, error) {
	path = filepath.Clean(path)
	if filepath.Dir(path) != filepath.Clean(os.TempDir()) || !strings.HasPrefix(filepath.Base(path), handoffPrefix) {
		return nil, fmt.Errorf("ignoring handoff file %s: unexpected location", path)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	defer os.Remove(path)
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > 1<<20 {
		return nil, fmt.Errorf("ignoring handoff file %s: not a private regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var h Handoff
	if err := json.Unmarshal(data, &h); err != nil {
		return nil, fmt.Errorf("decode handoff file: %w", err)
	}
	if h.From == "" {
		return nil, errors.New("handoff file has no version")
	}
	return &h, nil
}
