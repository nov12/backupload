package config

import (
	"crypto/rand"
	"os"
	"strconv"
	"strings"
	"time"
)

// TemplateVars holds the values for {placeholders} in filename and path templates.
//
// Supported placeholders: {task} {date} {time} {hostname} {index} {rand} {ext}.
// This is the single implementation used both for display (plan/show) and for
// real artifact names / remote paths, so what `plan` prints is what `run` does.
type TemplateVars struct {
	Task       string
	Now        time.Time
	DateFormat string
	TimeFormat string
	Ext        string
	// Rand is the per-run random token substituted for {rand}.
	Rand string
	// Index is substituted for {index}; values < 1 render as 1.
	Index int
}

// RenderTemplate expands all placeholders in template.
func RenderTemplate(template string, vars TemplateVars) string {
	index := vars.Index
	if index < 1 {
		index = 1
	}
	replacer := strings.NewReplacer(
		"{task}", SanitizeToken(vars.Task),
		"{date}", renderDateTemplate(vars.DateFormat, vars.Now),
		"{time}", renderTimeTemplate(vars.TimeFormat, vars.Now),
		"{hostname}", HostToken(),
		"{index}", strconv.Itoa(index),
		"{rand}", vars.Rand,
		"{ext}", vars.Ext,
	)
	return replacer.Replace(template)
}

// RenderFileName expands a filename template. If the template has no {ext}
// placeholder, "."+Ext is appended.
func RenderFileName(template string, vars TemplateVars) string {
	name := RenderTemplate(template, vars)
	if !strings.Contains(template, "{ext}") && vars.Ext != "" {
		name = strings.TrimSuffix(name, ".") + "." + vars.Ext
	}
	return name
}

// ArtifactBaseExtension returns the artifact extension before encryption.
func ArtifactBaseExtension(task ResolvedTask) string {
	if !task.Compress {
		return "raw"
	}
	return task.ArchiveFormat
}

// ArtifactExtension returns the final artifact extension from compression and
// encryption settings, e.g. "tar.gz", "tar.gz.age", "raw.enc".
func ArtifactExtension(task ResolvedTask) string {
	base := ArtifactBaseExtension(task)
	if !task.Encrypt {
		return base
	}
	if task.EncryptionMethod == "openssl" {
		return base + ".enc"
	}
	return base + ".age"
}

// renderDateTemplate renders date placeholders like {y}{m}{d}.
func renderDateTemplate(template string, now time.Time) string {
	replacer := strings.NewReplacer(
		"{y}", now.Format("2006"),
		"{m}", now.Format("01"),
		"{d}", now.Format("02"),
	)
	return replacer.Replace(template)
}

// renderTimeTemplate renders time placeholders like {h}{m}{s}.
func renderTimeTemplate(template string, now time.Time) string {
	replacer := strings.NewReplacer(
		"{h}", now.Format("15"),
		"{m}", now.Format("04"),
		"{s}", now.Format("05"),
	)
	return replacer.Replace(template)
}

// HostToken returns the sanitized host name used for {hostname}.
func HostToken() string {
	value, err := os.Hostname()
	if err != nil || strings.TrimSpace(value) == "" {
		return "localhost"
	}
	return SanitizeToken(value)
}

// SanitizeToken makes a value safe to embed in a single file or directory name.
func SanitizeToken(value string) string {
	value = strings.TrimSpace(value)
	value = strings.NewReplacer(" ", "_", "/", "_", "\\", "_").Replace(value)
	if value == "" || value == "." || value == ".." {
		return "unknown"
	}
	return value
}

// RandomToken returns a cryptographically random lowercase alphanumeric string.
func RandomToken(n int) string {
	const letters = "abcdefghijklmnopqrstuvwxyz0123456789"
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		// crypto/rand never fails on supported platforms; fall back to time.
		seed := time.Now().UnixNano()
		for i := range buf {
			buf[i] = byte(seed >> (i % 8 * 8))
		}
	}
	for i, b := range buf {
		buf[i] = letters[int(b)%len(letters)]
	}
	return string(buf)
}
