package config

import (
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nov12/backupload/internal/container"

	"github.com/BurntSushi/toml"
)

// Config is the root TOML document.
type Config struct {
	Global  GlobalConfig       `toml:"global" json:"global"`
	Storage map[string]Storage `toml:"storage" json:"storage"`
	Tasks   []Task             `toml:"tasks" json:"tasks"`
	WebUI   WebUIConfig        `toml:"webui" json:"webui"`
	Meta    toml.MetaData      `toml:"-" json:"-"`
	// Path is the absolute path of the loaded file and Dir its directory.
	Path string `toml:"-" json:"-"`
	Dir  string `toml:"-" json:"-"`
	// PathBase is the directory relative paths in the file were resolved
	// against: Dir, or the working directory when LegacyPaths is set
	// (compatibility mode for installations of earlier versions, see paths.go).
	PathBase    string `toml:"-" json:"-"`
	LegacyPaths bool   `toml:"-" json:"-"`
	// Warnings is a list of non-fatal configuration issues collected during Load.
	Warnings []string `toml:"-" json:"-"`
}

// BackupOptions collects overridable backup settings shared by global and task scopes.
type BackupOptions struct {
	KeepArchiveMode       *string `toml:"keep_archive_mode" json:"keep_archive_mode,omitempty"`
	SkipUploadIfUnchanged *bool   `toml:"skip_upload_if_unchanged" json:"skip_upload_if_unchanged,omitempty"`
	QuickUnchangedCheck   *bool   `toml:"quick_unchanged_check" json:"quick_unchanged_check,omitempty"`
	// FullCheckInterval forces a full archive + content hash comparison when the
	// last one is older than this, even if the quick check says "unchanged". 0 = never.
	FullCheckInterval *Duration `toml:"full_check_interval" json:"full_check_interval,omitempty"`
	Compress          *bool     `toml:"compress" json:"compress,omitempty"`
	ArchiveFormat     *string   `toml:"archive_format" json:"archive_format,omitempty"`
	CompressionLevel  *string   `toml:"compression_level" json:"compression_level,omitempty"`
	OutputDir         *string   `toml:"output_dir" json:"output_dir,omitempty"`
	FileNameTemplate  *string   `toml:"filename_template" json:"filename_template,omitempty"`
	DateFormat        *string   `toml:"date_format" json:"date_format,omitempty"`
	TimeFormat        *string   `toml:"time_format" json:"time_format,omitempty"`
	FollowSymlinks    *bool     `toml:"follow_symlinks" json:"follow_symlinks,omitempty"`
	Encrypt           *bool     `toml:"encrypt" json:"encrypt,omitempty"`
	EncryptionMethod  *string   `toml:"encryption_method" json:"encryption_method,omitempty"`
	AgeRecipient      *string   `toml:"age_recipient" json:"age_recipient,omitempty"`
	Password          *string   `toml:"password" json:"-"`
	PasswordFile      *string   `toml:"password_file" json:"password_file,omitempty"`
}

// Built-in network defaults.
const (
	// DefaultConnectTimeout bounds connection setup and lightweight control requests.
	DefaultConnectTimeout = 60 * time.Second
	// DefaultUploadTimeout of zero means a single file transfer is never cut off by wall time.
	DefaultUploadTimeout = time.Duration(0)
	// DefaultStallTimeout aborts a transfer that has not sent a single byte for this long.
	DefaultStallTimeout = 10 * time.Minute
	// DefaultRetryDelay is the wait before the first retry; it doubles per attempt.
	DefaultRetryDelay = 5 * time.Second
	// MaxRetryDelay caps the exponential retry backoff.
	MaxRetryDelay = 5 * time.Minute
	// DefaultProgressInterval controls how often long uploads log their progress.
	DefaultProgressInterval = time.Minute
	// DefaultRetry is the default number of upload attempts per file and target.
	DefaultRetry = 3
	// DefaultFullCheckInterval bounds how long the quick unchanged check may be trusted.
	DefaultFullCheckInterval = 7 * 24 * time.Hour
)

// GlobalConfig defines top-level defaults inherited by each task.
type GlobalConfig struct {
	LogLevel  string `toml:"log_level" json:"log_level,omitempty"`
	LogFile   string `toml:"log_file" json:"log_file,omitempty"`
	WorkDir   string `toml:"work_dir" json:"work_dir,omitempty"`
	StateFile string `toml:"state_file" json:"state_file,omitempty"`

	// Network defaults; every value can be overridden per [storage.<name>].

	// ConnectTimeout bounds TCP/TLS connection setup, FTP login and lightweight
	// control requests (mkdir, exists checks). It never limits the file transfer itself.
	ConnectTimeout *Duration `toml:"connect_timeout" json:"connect_timeout,omitempty"`
	// UploadTimeout bounds one upload attempt of one file to one target. 0 = unlimited.
	UploadTimeout *Duration `toml:"upload_timeout" json:"upload_timeout,omitempty"`
	// StallTimeout aborts an upload attempt when no data has been sent for this long. 0 = disabled.
	StallTimeout *Duration `toml:"stall_timeout" json:"stall_timeout,omitempty"`
	// RetryDelay is the wait before the first retry; doubled per attempt up to MaxRetryDelay.
	RetryDelay *Duration `toml:"retry_delay" json:"retry_delay,omitempty"`
	// ProgressInterval controls how often long uploads log progress. 0 = never.
	ProgressInterval *Duration `toml:"progress_interval" json:"progress_interval,omitempty"`

	BackupOptions
}

// Storage contains a reusable remote destination definition.
type Storage struct {
	Type string `toml:"type" json:"type"`
	// Root is the local directory a local/nfs/smb storage writes into (for
	// nfs/smb: where the share is mounted). See storagepath.go.
	Root string `toml:"root" json:"root,omitempty"`
	// RemotePath is the default path inside the storage for targets without their own.
	RemotePath string `toml:"remote_path" json:"remote_path,omitempty"`
	// Retry is the maximum number of upload attempts (including the first one).
	Retry             int       `toml:"retry" json:"retry,omitempty"`
	RetryDelay        *Duration `toml:"retry_delay" json:"retry_delay,omitempty"`
	ConnectTimeout    *Duration `toml:"connect_timeout" json:"connect_timeout,omitempty"`
	UploadTimeout     *Duration `toml:"upload_timeout" json:"upload_timeout,omitempty"`
	StallTimeout      *Duration `toml:"stall_timeout" json:"stall_timeout,omitempty"`
	CheckRemoteExists *bool     `toml:"check_remote_exists" json:"check_remote_exists,omitempty"`

	Endpoint      string `toml:"endpoint" json:"endpoint,omitempty"`
	Username      string `toml:"username" json:"username,omitempty"`
	Password      string `toml:"password" json:"-"`
	PasswordFile  string `toml:"password_file" json:"password_file,omitempty"`
	Host          string `toml:"host" json:"host,omitempty"`
	Port          int    `toml:"port" json:"port,omitempty"`
	TLS           *bool  `toml:"tls" json:"tls,omitempty"`
	TLSSkipVerify *bool  `toml:"tls_skip_verify" json:"tls_skip_verify,omitempty"`
	Passive       *bool  `toml:"passive" json:"passive,omitempty"`

	Region               string `toml:"region" json:"region,omitempty"`
	Bucket               string `toml:"bucket" json:"bucket,omitempty"`
	AccessKey            string `toml:"access_key" json:"-"`
	AccessKeyFile        string `toml:"access_key_file" json:"access_key_file,omitempty"`
	SecretKey            string `toml:"secret_key" json:"-"`
	SecretKeyFile        string `toml:"secret_key_file" json:"secret_key_file,omitempty"`
	ForcePathStyle       *bool  `toml:"force_path_style" json:"force_path_style,omitempty"`
	ServerSideEncryption string `toml:"server_side_encryption" json:"server_side_encryption,omitempty"`
}

// Web UI defaults.
const (
	DefaultWebUIListen = "127.0.0.1:8080"
	// ContainerWebUIListen is the default in the container image: loopback
	// inside a container cannot be published, so the host decides who
	// reaches the port.
	ContainerWebUIListen   = "0.0.0.0:8080"
	DefaultWebUISessionTTL = 12 * time.Hour
)

// WebUIConfig configures `backupload serve` (only in builds with the webui tag).
// It is parsed by every build so that a shared config file never produces
// unknown-key warnings in the CLI-only build.
type WebUIConfig struct {
	// Listen is the host:port to serve on. Defaults to loopback only.
	Listen   string `toml:"listen" json:"listen,omitempty"`
	Username string `toml:"username" json:"username,omitempty"`
	// PasswordHash is a bcrypt hash produced by `backupload hash-password`.
	PasswordHash     string    `toml:"password_hash" json:"-"`
	PasswordHashFile string    `toml:"password_hash_file" json:"password_hash_file,omitempty"`
	SessionTTL       *Duration `toml:"session_ttl" json:"session_ttl,omitempty"`
	// TLSCertFile / TLSKeyFile enable HTTPS when both are set.
	TLSCertFile string `toml:"tls_cert_file" json:"tls_cert_file,omitempty"`
	TLSKeyFile  string `toml:"tls_key_file" json:"tls_key_file,omitempty"`
	// CheckUpdate lets serve look for new releases on GitHub and offer an
	// in-place upgrade. Defaults to true.
	CheckUpdate *bool `toml:"check_update" json:"check_update,omitempty"`

	// Problems lists issues found while loading. They are only warnings for
	// CLI commands (a broken [webui] section must never stop backups) but
	// make `serve` refuse to start; see ServeError.
	Problems []string `toml:"-" json:"-"`
}

// ServeError reports why `backupload serve` cannot start with this config.
func (w WebUIConfig) ServeError() error {
	problems := append([]string(nil), w.Problems...)
	if strings.TrimSpace(w.Username) == "" {
		problems = append(problems, "webui.username is required")
	}
	if strings.TrimSpace(w.PasswordHash) == "" {
		problems = append(problems, "webui.password_hash is required (generate it with: backupload hash-password)")
	}
	if len(problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(problems, "; "))
}

// UpdateCheckEnabled reports whether serve may check GitHub for new releases.
func (w WebUIConfig) UpdateCheckEnabled() bool {
	return w.CheckUpdate == nil || *w.CheckUpdate
}

// TLSEnabled reports whether serve should use HTTPS.
func (w WebUIConfig) TLSEnabled() bool {
	return strings.TrimSpace(w.TLSCertFile) != "" && strings.TrimSpace(w.TLSKeyFile) != ""
}

// Task describes a single backup job.
type Task struct {
	Name string `toml:"name" json:"name"`
	// Mode is ModeArchive (default) or ModeSync.
	Mode    string       `toml:"mode" json:"mode,omitempty"`
	Enabled *bool        `toml:"enabled" json:"enabled,omitempty"`
	Sources []string     `toml:"sources" json:"sources"`
	Exclude []string     `toml:"exclude" json:"exclude,omitempty"`
	Targets []TaskTarget `toml:"targets" json:"targets"`
	BackupOptions
}

// TaskTarget references a named storage and optionally overrides its path.
type TaskTarget struct {
	Storage    string `toml:"storage" json:"storage"`
	RemotePath string `toml:"remote_path" json:"remote_path,omitempty"`
	Subdir     string `toml:"subdir" json:"subdir,omitempty"`
}

// ResolvedTarget is the effective target after resolving a named storage.
type ResolvedTarget struct {
	// ID identifies the target stably across runs (storage + unrendered path),
	// used to remember which targets an archive was already uploaded to.
	ID                 string `json:"-"`
	Name               string `json:"name"`
	Type               string `json:"type"`
	ResolvedRemotePath string `json:"resolved_remote_path"`
	// LocalPath is the directory ResolvedRemotePath maps to for local/nfs/smb storages.
	LocalPath         string   `json:"local_path,omitempty"`
	Retry             int      `json:"retry"`
	RetryDelay        Duration `json:"retry_delay"`
	ConnectTimeout    Duration `json:"connect_timeout"`
	UploadTimeout     Duration `json:"upload_timeout"`
	StallTimeout      Duration `json:"stall_timeout"`
	CheckRemoteExists bool     `json:"check_remote_exists"`
}

// ResolvedTask is the effective task with defaults applied.
type ResolvedTask struct {
	Name                  string           `json:"name"`
	Mode                  string           `json:"mode"`
	Enabled               bool             `json:"enabled"`
	Sources               []string         `json:"sources"`
	Exclude               []string         `json:"exclude,omitempty"`
	KeepArchiveMode       string           `json:"keep_archive_mode"`
	SkipUploadIfUnchanged bool             `json:"skip_upload_if_unchanged"`
	QuickUnchangedCheck   bool             `json:"quick_unchanged_check"`
	FullCheckInterval     Duration         `json:"full_check_interval"`
	Compress              bool             `json:"compress"`
	ArchiveFormat         string           `json:"archive_format"`
	CompressionLevel      string           `json:"compression_level"`
	OutputDir             string           `json:"output_dir"`
	PendingDir            string           `json:"pending_dir"`
	FileNameTemplate      string           `json:"filename_template"`
	FileNameExample       string           `json:"filename_example"`
	DateFormat            string           `json:"date_format"`
	TimeFormat            string           `json:"time_format"`
	FollowSymlinks        bool             `json:"follow_symlinks"`
	Encrypt               bool             `json:"encrypt"`
	EncryptionMethod      string           `json:"encryption_method"`
	AgeRecipient          string           `json:"age_recipient,omitempty"`
	Password              string           `json:"-"`
	PasswordSet           bool             `json:"password_set,omitempty"`
	Targets               []ResolvedTarget `json:"targets"`
	// RunToken is this run's value for {rand}, shared by file name and remote paths.
	RunToken string `json:"-"`
	// SyncDir holds the state, lock and temporary files of a sync task (see
	// SyncDirFor); "" for archive tasks.
	SyncDir string `json:"sync_dir,omitempty"`
}

// Load reads and validates a configuration file. Relative paths in it are
// resolved against the file's directory, or against the working directory
// for installations of earlier versions (see paths.go).
func Load(path string) (Config, error) {
	var cfg Config

	absolute, err := filepath.Abs(path)
	if err != nil {
		return Config{}, fmt.Errorf("config path %q: %w", path, err)
	}
	metadata, err := toml.DecodeFile(absolute, &cfg)
	if err != nil {
		return Config{}, fmt.Errorf("decode config: %w", err)
	}
	cfg.Meta = metadata
	cfg.Path, cfg.Dir = absolute, filepath.Dir(absolute)

	applyDefaults(&cfg)
	cfg.PathBase, cfg.LegacyPaths = chooseBase(&cfg)
	if cfg.LegacyPaths {
		cfg.Warnings = append(cfg.Warnings, legacyWarning(&cfg, cfg.PathBase))
	}
	resolveRelativePaths(&cfg, cfg.PathBase)
	if err := resolveSecrets(&cfg); err != nil {
		return Config{}, err
	}
	if err := validate(&cfg); err != nil {
		return Config{}, err
	}
	for _, key := range metadata.Undecoded() {
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("unknown config key %q is ignored (typo?)", key.String()))
	}

	return cfg, nil
}

// ResolveTasks builds the effective task list for an actual run. {rand} gets
// a fresh random token per task.
func ResolveTasks(cfg Config) ([]ResolvedTask, error) {
	return resolveAll(cfg, func() string { return RandomToken(8) })
}

// PreviewTasks is like ResolveTasks but keeps {rand} visible, for display.
func PreviewTasks(cfg Config) ([]ResolvedTask, error) {
	return resolveAll(cfg, func() string { return "{rand}" })
}

func resolveAll(cfg Config, token func() string) ([]ResolvedTask, error) {
	resolved := make([]ResolvedTask, 0, len(cfg.Tasks))
	for _, task := range cfg.Tasks {
		resolvedTask, err := resolveTask(cfg.Global, cfg.Storage, task, token())
		if err != nil {
			return nil, err
		}
		resolved = append(resolved, resolvedTask)
	}

	sort.Slice(resolved, func(left, right int) bool {
		return resolved[left].Name < resolved[right].Name
	})
	return resolved, nil
}

// applyDefaults injects built-in defaults for omitted global and storage fields.
func applyDefaults(cfg *Config) {
	if cfg.Storage == nil {
		cfg.Storage = make(map[string]Storage)
	}

	if cfg.Global.LogLevel == "" {
		cfg.Global.LogLevel = "info"
	}
	if cfg.Global.WorkDir == "" {
		cfg.Global.WorkDir = "./data"
	}
	if cfg.Global.StateFile == "" {
		cfg.Global.StateFile = filepath.ToSlash(filepath.Join(cfg.Global.WorkDir, "state.json"))
	}

	// Expand {work_dir} placeholder in path fields so users can write
	// state_file = "{work_dir}/state.json" and have it resolved correctly.
	workDir := cfg.Global.WorkDir
	expandWorkDir := func(value *string) *string {
		if value == nil {
			return nil
		}
		expanded := strings.ReplaceAll(*value, "{work_dir}", workDir)
		return &expanded
	}
	cfg.Global.StateFile = strings.ReplaceAll(cfg.Global.StateFile, "{work_dir}", workDir)
	cfg.Global.LogFile = strings.ReplaceAll(cfg.Global.LogFile, "{work_dir}", workDir)
	cfg.Global.OutputDir = expandWorkDir(cfg.Global.OutputDir)
	for index := range cfg.Tasks {
		cfg.Tasks[index].OutputDir = expandWorkDir(cfg.Tasks[index].OutputDir)
	}

	setDuration := func(target **Duration, value time.Duration) {
		if *target == nil {
			*target = durationPtr(value)
		}
	}
	setDuration(&cfg.Global.ConnectTimeout, DefaultConnectTimeout)
	setDuration(&cfg.Global.UploadTimeout, DefaultUploadTimeout)
	setDuration(&cfg.Global.StallTimeout, DefaultStallTimeout)
	setDuration(&cfg.Global.RetryDelay, DefaultRetryDelay)
	setDuration(&cfg.Global.ProgressInterval, DefaultProgressInterval)

	options := &cfg.Global.BackupOptions
	if options.KeepArchiveMode == nil {
		options.KeepArchiveMode = stringPtr("none")
	}
	if options.SkipUploadIfUnchanged == nil {
		options.SkipUploadIfUnchanged = boolPtr(false)
	}
	if options.QuickUnchangedCheck == nil {
		options.QuickUnchangedCheck = boolPtr(true)
	}
	if options.FullCheckInterval == nil {
		options.FullCheckInterval = durationPtr(DefaultFullCheckInterval)
	}
	if options.Compress == nil {
		options.Compress = boolPtr(true)
	}
	if options.ArchiveFormat == nil {
		options.ArchiveFormat = stringPtr("tar.gz")
	}
	if options.CompressionLevel == nil {
		options.CompressionLevel = stringPtr("default")
	}
	if options.OutputDir == nil {
		options.OutputDir = stringPtr("./output")
	}
	if options.FileNameTemplate == nil {
		options.FileNameTemplate = stringPtr("{task}_{date}.{ext}")
	}
	if options.DateFormat == nil {
		options.DateFormat = stringPtr("{y}{m}{d}")
	}
	if options.TimeFormat == nil {
		options.TimeFormat = stringPtr("{h}{m}{s}")
	}
	if options.FollowSymlinks == nil {
		options.FollowSymlinks = boolPtr(false)
	}
	if options.Encrypt == nil {
		options.Encrypt = boolPtr(false)
	}
	if options.EncryptionMethod == nil {
		options.EncryptionMethod = stringPtr("age")
	}

	if strings.TrimSpace(cfg.WebUI.Listen) == "" {
		cfg.WebUI.Listen = DefaultWebUIListen
		if container.Image() {
			cfg.WebUI.Listen = ContainerWebUIListen
		}
	}
	setDuration(&cfg.WebUI.SessionTTL, DefaultWebUISessionTTL)

	for name, storage := range cfg.Storage {
		if storage.Retry == 0 {
			storage.Retry = DefaultRetry
		}
		if storage.Type == "nfs" && storage.Port == 0 {
			storage.Port = 2049
		}
		if storage.Type == "smb" && storage.Port == 0 {
			storage.Port = 445
		}
		cfg.Storage[name] = storage
	}
}

// validate checks schema constraints and value compatibility.
// Non-fatal issues (e.g. encryption enabled but no key provided) are appended to cfg.Warnings.
func validate(cfg *Config) error {
	if len(cfg.Tasks) == 0 {
		return errors.New("config must define at least one task")
	}

	if err := validateDurations("global", cfg.Global.ConnectTimeout, cfg.Global.UploadTimeout, cfg.Global.StallTimeout, cfg.Global.RetryDelay); err != nil {
		return err
	}
	if cfg.Global.FullCheckInterval != nil && cfg.Global.FullCheckInterval.Duration < 0 {
		return errors.New("global.full_check_interval must not be negative")
	}
	if cfg.Global.ProgressInterval != nil && cfg.Global.ProgressInterval.Duration < 0 {
		return errors.New("global.progress_interval must not be negative")
	}
	checkWebUI(cfg)

	var resolvedTasks []ResolvedTask
	seen := make(map[string]struct{}, len(cfg.Tasks))
	sanitized := make(map[string]string, len(cfg.Tasks))
	for index, task := range cfg.Tasks {
		if task.Name == "" {
			return fmt.Errorf("tasks[%d].name is required", index)
		}
		if _, exists := seen[task.Name]; exists {
			return fmt.Errorf("duplicate task name %q", task.Name)
		}
		seen[task.Name] = struct{}{}
		// Task names become directory names (pending_dir/<task>), so they must
		// stay distinct after sanitization.
		token := SanitizeToken(task.Name)
		if other, exists := sanitized[token]; exists {
			return fmt.Errorf("task names %q and %q collide after sanitization (%q)", other, task.Name, token)
		}
		sanitized[token] = task.Name
		if task.Mode != "" && !contains(Modes, task.Mode) {
			return fmt.Errorf("task %q uses unsupported mode %q (one of: %s)", task.Name, task.Mode, strings.Join(Modes, ", "))
		}

		if len(task.Sources) == 0 {
			return fmt.Errorf("task %q must define at least one source", task.Name)
		}

		resolvedTask, err := resolveTask(cfg.Global, cfg.Storage, task, "{rand}")
		if err != nil {
			return err
		}

		resolvedTasks = append(resolvedTasks, resolvedTask)

		if resolvedTask.Compress && !contains([]string{"zip", "tar.gz", "tar.zst"}, resolvedTask.ArchiveFormat) {
			return fmt.Errorf("task %q uses unsupported archive_format %q", task.Name, resolvedTask.ArchiveFormat)
		}
		if !contains([]string{"fast", "default", "best"}, resolvedTask.CompressionLevel) {
			return fmt.Errorf("task %q uses unsupported compression_level %q", task.Name, resolvedTask.CompressionLevel)
		}
		if !validKeepArchiveMode(resolvedTask.KeepArchiveMode) {
			return fmt.Errorf("task %q uses unsupported keep_archive_mode %q", task.Name, resolvedTask.KeepArchiveMode)
		}
		// Targets are optional when keep_archive_mode is "all" or "latest" (local-only mode),
		// but required when keep_archive_mode is "none" because nothing would be saved.
		if len(resolvedTask.Targets) == 0 && resolvedTask.KeepArchiveMode == "none" {
			return fmt.Errorf("task %q has no output destination: keep_archive_mode is \"none\" and no targets defined", task.Name)
		}
		if task.FullCheckInterval != nil && task.FullCheckInterval.Duration < 0 {
			return fmt.Errorf("task %q: full_check_interval must not be negative", task.Name)
		}
		for _, target := range task.Targets {
			storagePath := cfg.Storage[target.Storage].RemotePath
			if strings.Contains(target.RemotePath+target.Subdir+storagePath, "{index}") {
				return fmt.Errorf("task %q target %q: {index} is only supported in filename_template", task.Name, target.Storage)
			}
			if hasParentSegment(target.RemotePath) || hasParentSegment(target.Subdir) {
				return fmt.Errorf("task %q target %q: remote_path/subdir must not contain \"..\" (paths always stay inside the storage)", task.Name, target.Storage)
			}
		}

		if resolvedTask.Encrypt {
			if !contains([]string{"age", "openssl"}, resolvedTask.EncryptionMethod) {
				return fmt.Errorf("task %q uses unsupported encryption_method %q", task.Name, resolvedTask.EncryptionMethod)
			}
		}
		if resolvedTask.IsSync() {
			warnings, err := validateSyncTask(task, resolvedTask, cfg.Storage)
			if err != nil {
				return fmt.Errorf("task %q: %w", task.Name, err)
			}
			for _, warning := range warnings {
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("task %q: %s", task.Name, warning))
			}
		} else if resolvedTask.Encrypt {
			// Missing encryption key is a warning, not a hard error.
			// At runtime the engine will log the warning and proceed without encryption.
			switch resolvedTask.EncryptionMethod {
			case "age":
				if strings.TrimSpace(resolvedTask.AgeRecipient) == "" && strings.TrimSpace(resolvedTask.Password) == "" {
					cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("task %q: encrypt=true but age_recipient and password are both empty; encryption will be skipped at runtime", task.Name))
				}
			case "openssl":
				if strings.TrimSpace(resolvedTask.Password) == "" {
					cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("task %q: encrypt=true but password is empty; encryption will be skipped at runtime", task.Name))
				}
			}
		}
	}

	if err := checkSyncOverlap(resolvedTasks); err != nil {
		return err
	}

	storageNames := make([]string, 0, len(cfg.Storage))
	for name := range cfg.Storage {
		storageNames = append(storageNames, name)
	}
	sort.Strings(storageNames)
	for _, name := range storageNames {
		storage := cfg.Storage[name]
		if err := validateStorage(name, storage); err != nil {
			return err
		}
		if err := validateDurations(fmt.Sprintf("storage %q", name), storage.ConnectTimeout, storage.UploadTimeout, storage.StallTimeout, storage.RetryDelay); err != nil {
			return err
		}
		if storage.Retry < 0 {
			return fmt.Errorf("storage %q: retry must not be negative", name)
		}
		if strings.TrimSpace(storage.Root) != "" && !IsFilesystemType(storage.Type) {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("storage %q: root is only used by local/nfs/smb storages and is ignored for type %q", name, storage.Type))
		}
	}

	upload := durationValue(cfg.Global.UploadTimeout, DefaultUploadTimeout)
	stall := durationValue(cfg.Global.StallTimeout, DefaultStallTimeout)
	if upload == 0 && stall == 0 {
		cfg.Warnings = append(cfg.Warnings, "global.upload_timeout and global.stall_timeout are both 0; a stuck transfer will never be aborted")
	}
	if durationValue(cfg.Global.ConnectTimeout, DefaultConnectTimeout) == 0 {
		cfg.Warnings = append(cfg.Warnings, "global.connect_timeout = 0 disables connection timeouts; an unreachable server may hang the run")
	}

	return nil
}

// checkWebUI records [webui] problems as warnings (see WebUIConfig.Problems).
func checkWebUI(cfg *Config) {
	w := &cfg.WebUI
	if _, _, err := net.SplitHostPort(w.Listen); err != nil {
		w.Problems = append(w.Problems, fmt.Sprintf("webui.listen %q must be host:port (e.g. 127.0.0.1:8080)", w.Listen))
	}
	if w.SessionTTL != nil && w.SessionTTL.Duration <= 0 {
		w.Problems = append(w.Problems, "webui.session_ttl must be positive")
	}
	if (strings.TrimSpace(w.TLSCertFile) == "") != (strings.TrimSpace(w.TLSKeyFile) == "") {
		w.Problems = append(w.Problems, "webui.tls_cert_file and webui.tls_key_file must be set together")
	}
	if hash := strings.TrimSpace(w.PasswordHash); hash != "" && !IsBcryptHash(hash) {
		w.Problems = append(w.Problems, "webui.password_hash is not a bcrypt hash; generate it with: backupload hash-password (never put the plain password here)")
	}
	cfg.Warnings = append(cfg.Warnings, w.Problems...)
}

// IsBcryptHash reports whether value looks like a bcrypt hash ($2a$/$2b$/$2y$).
func IsBcryptHash(value string) bool {
	return len(value) == 60 && (strings.HasPrefix(value, "$2a$") || strings.HasPrefix(value, "$2b$") || strings.HasPrefix(value, "$2y$"))
}

// validateDurations rejects negative durations.
func validateDurations(scope string, values ...*Duration) error {
	keys := []string{"connect_timeout", "upload_timeout", "stall_timeout", "retry_delay"}
	for index, value := range values {
		if value != nil && value.Duration < 0 {
			return fmt.Errorf("%s: %s must not be negative", scope, keys[index])
		}
	}
	return nil
}

// validateStorage validates protocol-specific required fields.
func validateStorage(name string, storage Storage) error {
	switch storage.Type {
	case "webdav":
		if strings.TrimSpace(storage.Endpoint) == "" {
			return fmt.Errorf("storage %q requires endpoint", name)
		}
		if strings.TrimSpace(storage.Username) == "" || strings.TrimSpace(storage.Password) == "" {
			return fmt.Errorf("storage %q requires username and password", name)
		}
	case "ftp":
		if strings.TrimSpace(storage.Host) == "" {
			return fmt.Errorf("storage %q requires host", name)
		}
		if strings.TrimSpace(storage.Username) == "" || strings.TrimSpace(storage.Password) == "" {
			return fmt.Errorf("storage %q requires username and password", name)
		}
	case "s3":
		if strings.TrimSpace(storage.Endpoint) == "" || strings.TrimSpace(storage.Region) == "" || strings.TrimSpace(storage.Bucket) == "" {
			return fmt.Errorf("storage %q requires endpoint, region and bucket", name)
		}
		if strings.TrimSpace(storage.AccessKey) == "" || strings.TrimSpace(storage.SecretKey) == "" {
			return fmt.Errorf("storage %q requires access_key and secret_key", name)
		}
		if sse := strings.TrimSpace(storage.ServerSideEncryption); sse != "" && sse != "AES256" && sse != "aws:kms" {
			return fmt.Errorf("storage %q: server_side_encryption must be \"\", \"AES256\" or \"aws:kms\", got %q", name, sse)
		}
	case "local", "nfs", "smb":
		if (storage.Type == "nfs" || storage.Type == "smb") && strings.TrimSpace(storage.Host) == "" {
			return fmt.Errorf("storage %q requires host", name)
		}
		if StorageRoot(storage) == "" {
			return fmt.Errorf("storage %q requires root (or remote_path, which is then used as the root)", name)
		}
	default:
		return fmt.Errorf("storage %q uses unsupported type %q", name, storage.Type)
	}

	// remote_path is a path inside the storage, except for a root-less
	// local/nfs/smb storage, where it is the local root directory itself.
	insideStorage := !IsFilesystemType(storage.Type) || strings.TrimSpace(storage.Root) != ""
	if insideStorage && hasParentSegment(storage.RemotePath) {
		return fmt.Errorf("storage %q: remote_path must not contain \"..\" (paths always stay inside the storage)", name)
	}

	return nil
}

// resolveTask merges task overrides with global defaults and resolves storage targets.
func resolveTask(global GlobalConfig, storagePool map[string]Storage, task Task, runToken string) (ResolvedTask, error) {
	now := time.Now().Local()

	resolved := ResolvedTask{
		Name:                  task.Name,
		Enabled:               boolValue(task.Enabled, true),
		Sources:               append([]string(nil), task.Sources...),
		Exclude:               append([]string(nil), task.Exclude...),
		KeepArchiveMode:       stringValue(task.KeepArchiveMode, global.KeepArchiveMode),
		SkipUploadIfUnchanged: boolValue(task.SkipUploadIfUnchanged, boolValue(global.SkipUploadIfUnchanged, false)),
		QuickUnchangedCheck:   boolValue(task.QuickUnchangedCheck, boolValue(global.QuickUnchangedCheck, true)),
		FullCheckInterval:     Duration{firstDuration(DefaultFullCheckInterval, task.FullCheckInterval, global.FullCheckInterval)},
		Compress:              boolValue(task.Compress, boolValue(global.Compress, true)),
		ArchiveFormat:         stringValue(task.ArchiveFormat, global.ArchiveFormat),
		CompressionLevel:      stringValue(task.CompressionLevel, global.CompressionLevel),
		OutputDir:             stringValue(task.OutputDir, global.OutputDir),
		PendingDir:            PendingDirFor(global.WorkDir, task.Name),
		FileNameTemplate:      stringValue(task.FileNameTemplate, global.FileNameTemplate),
		DateFormat:            stringValue(task.DateFormat, global.DateFormat),
		TimeFormat:            stringValue(task.TimeFormat, global.TimeFormat),
		FollowSymlinks:        boolValue(task.FollowSymlinks, boolValue(global.FollowSymlinks, false)),
		Encrypt:               boolValue(task.Encrypt, boolValue(global.Encrypt, false)),
		EncryptionMethod:      stringValue(task.EncryptionMethod, global.EncryptionMethod),
		AgeRecipient:          strings.TrimSpace(firstNonEmpty(valueOrEmpty(task.AgeRecipient), valueOrEmpty(global.AgeRecipient))),
		Password:              strings.TrimSpace(firstNonEmpty(valueOrEmpty(task.Password), valueOrEmpty(global.Password))),
		RunToken:              runToken,
	}
	resolved.PasswordSet = resolved.Password != ""
	if resolved.Mode = task.Mode; resolved.Mode == "" {
		resolved.Mode = ModeArchive
	}
	if resolved.IsSync() {
		resolved.SyncDir = SyncDirFor(global.WorkDir, task.Name)
	}

	vars := TemplateVars{
		Task:       resolved.Name,
		Now:        now,
		DateFormat: resolved.DateFormat,
		TimeFormat: resolved.TimeFormat,
		Rand:       runToken,
		Index:      1,
	}
	exampleVars := vars
	exampleVars.Ext = ArtifactExtension(resolved)
	resolved.FileNameExample = RenderFileName(resolved.FileNameTemplate, exampleVars)

	for _, target := range task.Targets {
		storage, exists := storagePool[target.Storage]
		if !exists {
			return ResolvedTask{}, fmt.Errorf("task %q references undefined storage %q", task.Name, target.Storage)
		}

		remotePath := strings.TrimSpace(target.RemotePath)
		if remotePath == "" {
			remotePath = StorageDefaultRemotePath(storage)
		}
		remotePath = joinRemotePath(remotePath, target.Subdir)
		renderedPath := RenderTemplate(remotePath, vars)

		localPath := ""
		if IsFilesystemType(storage.Type) {
			var err error
			if localPath, err = ResolveLocalPath(StorageRoot(storage), renderedPath); err != nil {
				return ResolvedTask{}, fmt.Errorf("task %q target %q: %w", task.Name, target.Storage, err)
			}
		}

		retry := storage.Retry
		if retry == 0 {
			retry = DefaultRetry
		}

		resolved.Targets = append(resolved.Targets, ResolvedTarget{
			ID:                 target.Storage + "|" + remotePath,
			Name:               target.Storage,
			Type:               storage.Type,
			ResolvedRemotePath: renderedPath,
			LocalPath:          localPath,
			Retry:              retry,
			RetryDelay:         Duration{firstDuration(DefaultRetryDelay, storage.RetryDelay, global.RetryDelay)},
			ConnectTimeout:     Duration{firstDuration(DefaultConnectTimeout, storage.ConnectTimeout, global.ConnectTimeout)},
			UploadTimeout:      Duration{firstDuration(DefaultUploadTimeout, storage.UploadTimeout, global.UploadTimeout)},
			StallTimeout:       Duration{firstDuration(DefaultStallTimeout, storage.StallTimeout, global.StallTimeout)},
			CheckRemoteExists:  boolValue(storage.CheckRemoteExists, false),
		})
	}

	return resolved, nil
}

// PendingDirFor returns the per-task pending directory under work_dir.
func PendingDirFor(workDir, taskName string) string {
	return filepath.Join(workDir, "pending", SanitizeToken(taskName))
}

// joinRemotePath joins remote base path and subdir while preserving trailing slash.
func joinRemotePath(basePath, subdir string) string {
	if strings.TrimSpace(subdir) == "" {
		return basePath
	}
	if strings.TrimSpace(basePath) == "" {
		return subdir
	}

	cleanBase := strings.TrimRight(basePath, "/")
	cleanSubdir := strings.TrimLeft(subdir, "/")
	joined := filepath.ToSlash(filepath.Join(cleanBase, cleanSubdir))
	if strings.HasSuffix(subdir, "/") && !strings.HasSuffix(joined, "/") {
		joined += "/"
	}
	return joined
}

// contains reports whether candidate exists in items.
func contains(items []string, candidate string) bool {
	for _, item := range items {
		if item == candidate {
			return true
		}
	}
	return false
}

// firstNonEmpty returns the first non-empty value.
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// firstDuration returns the first non-nil duration, or fallback.
func firstDuration(fallback time.Duration, values ...*Duration) time.Duration {
	for _, value := range values {
		if value != nil {
			return value.Duration
		}
	}
	return fallback
}

// durationValue dereferences a duration pointer with fallback.
func durationValue(value *Duration, fallback time.Duration) time.Duration {
	return firstDuration(fallback, value)
}

// valueOrEmpty dereferences a string pointer with empty fallback.
func valueOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// stringValue resolves task-over-global string inheritance.
func stringValue(primary, fallback *string) string {
	if primary != nil {
		return *primary
	}
	if fallback != nil {
		return *fallback
	}
	return ""
}

// boolValue resolves task-over-global bool inheritance.
func boolValue(value *bool, fallback bool) bool {
	if value != nil {
		return *value
	}
	return fallback
}

func validKeepArchiveMode(mode string) bool {
	trimmed := strings.TrimSpace(mode)
	if contains([]string{"all", "latest", "none"}, trimmed) {
		return true
	}
	if strings.HasPrefix(trimmed, "latest:") {
		var count int
		_, err := fmt.Sscanf(trimmed, "latest:%d", &count)
		return err == nil && count > 0
	}
	return false
}

// stringPtr allocates a string pointer helper.
func stringPtr(value string) *string {
	return &value
}

// boolPtr allocates a bool pointer helper.
func boolPtr(value bool) *bool {
	return &value
}
