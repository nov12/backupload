# Configuration

**English** · [简体中文](configuration.zh-CN.md)

The configuration is TOML, read from `config.toml` in the current directory unless `-c` names another file. The [`config.toml`](../config.toml) shipped in every release documents every option in comments (in Chinese) and is a good starting point.

- [Layout](#layout)
- [Options](#options)
- [File name templates](#file-name-templates)
- [Passwords and keys](#passwords-and-keys)
- [Timeouts and retries](#timeouts-and-retries)
- [Remote paths](#remote-paths)
- [local / nfs / smb](#local--nfs--smb)
- [Pending archives and multiple targets](#pending-archives-and-multiple-targets)
- [Change detection](#change-detection)
- [Run lock, interrupts and local directories](#run-lock-interrupts-and-local-directories)
- [Encryption](#encryption)
- [Logging](#logging)

## Layout

```toml
[global]            # defaults; tasks can override them one by one
[storage.<name>]     # reusable upload endpoints
[[tasks]]           # one backup task
[[tasks.targets]]   # which storages the task uploads to
[webui]             # web UI, used by the webui flavour only; see web-ui.md
```

Misspelled keys (such as `stall_timout`) are not silently ignored: `validate` and `run` report them as `unknown config key`.

## Relative paths

Relative paths (`work_dir`, `state_file`, `log_file`, `output_dir`, `sources`, the root of local/nfs/smb storages, `*_file`, `age_recipient = "file:..."`, `webui.tls_*_file`) are relative to the directory of the config file, not to the directory backupload was started in, so cron, systemd and the web UI always share one state file and run lock. `plan` shows the resolved paths.

**Upgrading from 0.1**, which resolved them against the current directory: nothing changes until you switch. As long as files of earlier runs (the state file, the log file, output directories or sources) are only found relative to the directory backupload is started in, it keeps resolving relative paths there, exactly as before, and every command prints a "compatibility mode" warning with the absolute paths to set. To switch, set absolute paths in the config file, or move those files next to it; once the state file is next to the config file, compatibility mode ends. `service install` refuses to run while it is active, since a service starts in another directory. Compatibility mode will be removed in a later release. Archive paths that 0.1 recorded in the state file are made absolute on the first run.

## Options

| Option | Description |
|---|---|
| `global.log_file` | Also write the run log to this file (empty: console only) |
| `global.log_level` | `debug` / `info` / `warn` / `error`, default `info` |
| `global.work_dir` | Working directory, default `./data` next to the config file: state file, pending archives, temporary files, run lock |
| `global.state_file` | State file, default `{work_dir}/state.json` |
| `global.upload_timeout` | Wall-clock limit for one upload attempt of one file, default `"0"` (none) |
| `global.stall_timeout` | Abort and retry an upload that has sent nothing for this long, default `"10m"`, `"0"` disables |
| `global.connect_timeout` | Limit for connecting, logging in, creating directories and existence checks, default `"60s"`; never limits the transfer itself |
| `global.retry_delay` | Wait before the first retry, doubled per attempt up to 5 minutes, default `"5s"` |
| `global.progress_interval` | How often long uploads log progress, default `"1m"`, `"0"` disables |
| `global.keep_archive_mode` | What to keep locally after upload: `all` / `latest` / `latest:N` / `none` (default) |
| `global.output_dir` | Where kept archives go, default `./output` |
| `global.skip_upload_if_unchanged` | Skip archiving and uploading when nothing changed, default `false` |
| `global.quick_unchanged_check` | Decide "unchanged" from the file list (paths, sizes, mtimes) first, default `true` |
| `global.full_check_interval` | Force a full content comparison when the last one is older than this, default `"7d"`, `"0"` never |
| `global.compress` / `archive_format` | Compress (default `true`) and format: `tar.gz` (default) / `tar.zst` / `zip` |
| `global.compression_level` | `fast` / `default` (default) / `best` |
| `global.filename_template` | Archive name, default `{task}_{date}.{ext}`; see [file name templates](#file-name-templates) |
| `global.encrypt` / `encryption_method` | Encrypt (default `false`) and how: `age` (default) / `openssl` |
| `global.age_recipient` / `password` / `password_file` | Encryption key; see [encryption](#encryption) |
| `global.follow_symlinks` | Follow symbolic links, default `false` |
| `tasks[].name` | Task name, must be unique |
| `tasks[].enabled` | `false` skips the task |
| `tasks[].sources` | Files and directories to back up |
| `tasks[].exclude` | Exclude patterns (glob) |
| `tasks[].targets` | Upload targets; required when `keep_archive_mode = "none"`, otherwise archives can stay local only |
| `storage.<name>.type` | `webdav` / `ftp` / `s3` / `local` / `nfs` / `smb` |
| `storage.*.remote_path` | Default path inside the storage; see [remote paths](#remote-paths) |
| `storage.*.root` | Root directory of a local / nfs / smb storage (the mount point for nfs / smb) |
| `storage.*.retry` | Upload attempts per file, including the first, default 3 |
| `storage.*.check_remote_exists` | Check for a remote file of the same name first: skip if the size matches, upload again if it differs |
| `storage.*.upload_timeout` etc. | `upload_timeout` / `stall_timeout` / `connect_timeout` / `retry_delay` override the global values per storage |
| `storage.*.tls` / `tls_skip_verify` | FTP over TLS; certificates are verified unless `tls_skip_verify = true` (self-signed certificates only) |
| `storage.*.force_path_style` / `server_side_encryption` | S3 path-style addressing (MinIO etc.); server-side encryption `AES256` / `aws:kms` |

Every backup option in `global` except `log_*`, `work_dir`, `state_file` and the network timeouts can be overridden per task inside `[[tasks]]`.

Durations are written as `"90s"`, `"30m"`, `"2h30m"`, `"7d"` or as plain seconds (`1800`).

## File name templates

Variables: `{task}` `{date}` `{time}` `{hostname}` `{index}` `{rand}` `{ext}`

- `{ext}` follows compression and encryption, e.g. `tar.gz`, `tar.zst.age`, `zip.enc`; `raw` without compression. It is appended when the template lacks it.
- `{date}` / `{time}` use `date_format` (default `{y}{m}{d}`) and `time_format` (default `{h}{m}{s}`).
- `{index}` is the smallest number from 1 not yet used in the pending or output directory, so `{task}_{date}_{index}` gives `_1`, `_2`, `_3` for several runs a day. File names only.
- `{rand}` is 8 random characters per run, identical in the file name and the remote path of that run. `plan` shows it as `{rand}`.
- The default `{task}_{date}.{ext}` produces the same name for every run on the same day, and remote files with that name are overwritten. Add `{time}` or `{index}` to keep every run.

## Passwords and keys

Every `password` / `access_key` / `secret_key` (and `username`) can be kept out of the file:

```toml
password = "${NAS_PASSWORD}"                    # whole value ${NAME}: read from the environment, error if unset
password_file = "/run/secrets/nas"              # read from a file (trailing newline removed)
password_file = "${CREDENTIALS_DIRECTORY}/nas"  # ${NAME} also works in paths (e.g. systemd LoadCredential)
```

For S3 use `access_key_file` / `secret_key_file`. A value and its `_file` cannot both be set. Only a value that is exactly `${NAME}` is replaced, so a `$` inside an ordinary password is left alone. `plan -f json` prints `password_set`, never the password. A relative `_file` path is relative to the config file.

## Timeouts and retries

- File transfers have **no wall-clock limit** by default (`upload_timeout = "0"`), so a large file is never cut off for taking long.
- Stuck connections are caught by `stall_timeout`: an attempt is aborted only after 10 minutes (default) without sending any data. Waiting for the server's response after the last byte does not count as a stall.
- `connect_timeout` only bounds connecting, the TLS handshake, the FTP login and light operations such as creating directories and existence checks.
- Every retry opens a new connection (failures while connecting are retried too). The wait starts at `retry_delay` and doubles up to 5 minutes.
- Once a target has failed in a run, later archives of that run do not retry it again, so one dead target cannot stall the whole run.
- Long uploads log progress every `progress_interval`, and size, duration and average speed when done.

## Remote paths

`storage.remote_path`, a task's `remote_path` and `subdir` are all paths **inside the storage**: the task's `remote_path` replaces the storage default and `subdir` is appended, and the result always stays inside the storage. `..` is rejected by `validate`, and checked again before writing.

| Type | Storage root |
|---|---|
| `webdav` | `endpoint` |
| `ftp` | FTP root directory |
| `s3` | `bucket` |
| `local` / `nfs` / `smb` | `root` (the mount point for nfs / smb); `remote_path` when `root` is not set |

```toml
[storage.nas]
type = "nfs"
host = "nas.lan"
root = "/mnt/nas"                # mount point
remote_path = "/backup/default/"

# task without remote_path                              → /mnt/nas/backup/default/
# task remote_path = "/backup/documents/", subdir = "{task}/"
#                                                       → /mnt/nas/backup/documents/<task>/
```

Without `root`, `remote_path` itself is the storage root. `backupload plan` shows the local directory each target writes to as `remote=... -> ...`.

## local / nfs / smb

- `nfs` / `smb` expect the share to be mounted by the system. `host` is required (`port` defaults to 2049 / 445) and `host:port` is probed over TCP before every file operation; an unreachable host is an error.
- The root of an `nfs` / `smb` storage must already exist. It is never created, so nothing is written to the local disk when the share is not mounted; subdirectories are created as needed. A missing `local` root is created.
- Files are written to a temporary name in the target directory and renamed when complete, so half-written archives never appear there.

## Pending archives and multiple targets

- A new archive is written to `work_dir/tmp/` and only moved to `work_dir/pending/<task>/` once complete, so pending directories never contain partial files.
- Every task has its own pending directory; tasks whose names are prefixes of each other (`db`, `db_full`) never claim each other's archives.
- An archive is done once it has reached every target. When one target fails, the state file records which targets already have it, and the next run only uploads to the rest. `run --pending-only` re-uploads without building new archives.
- After the last target, the archive is moved to `output_dir` or deleted according to `keep_archive_mode`.
- Retention only deletes archives recorded in the state file as created by this task, so tasks can share an `output_dir`.

## Change detection

With `skip_upload_if_unchanged = true`:

1. With `quick_unchanged_check = true` (default) the file list (paths, sizes, modification times, permissions) is compared first; if it matches the last run, nothing is archived.
2. That quick check cannot see content that changed while size and modification time stayed the same. So once the last full comparison is older than `full_check_interval` (default 7 days), the full comparison runs anyway and the log says `periodic full check due`.
3. Full comparison: the new archive's SHA-256 (after compression, before encryption) is compared with the last one; the archive is discarded if it matches and uploaded if not.
4. If the previous archive has not reached every target yet, it is still uploaded in all of these cases; if it went missing (e.g. deleted by hand), a new one is built.

Each full comparison records `last_full_check_at` in the state file; `--dry-run` and `--pending-only` never change it.

## Run lock, interrupts and local directories

- `run` holds `work_dir/backupload.lock`. Starting another run while one is in progress (e.g. a long upload) fails within a moment, naming the PID that holds the lock. The operating system releases the lock if the process dies. `status` shows whether a run is in progress.
- First Ctrl-C / SIGTERM: the current archive or upload is aborted, temporary files are removed and the state is saved; archives not yet uploaded stay pending for the next run. Press Ctrl-C again to force quit if a system call cannot be interrupted.
- `run` creates `work_dir`, the state file's directory, every task's `output_dir` and pending directory, and an empty state file if none exists.
- With `log_file` set, its directory and the file are created first; if that fails, a `WARN` is printed and logging continues on the console only.

## Encryption

- With `encrypt = true` but no key, `validate` warns and `run` logs a warning and continues without encryption.
- Change detection hashes the content **after compression and before encryption**, so changing the key does not cause a new upload.
- **age** (recommended): set `age_recipient` to a public key from `age-keygen`, or only `password`.
- **openssl**: set `password` / `password_file`; the output is OpenSSL-compatible. This mode has no integrity check, so prefer age.
- Decrypt with `backupload decrypt x.tar.gz.enc` (asks for the password; `--task <name>` takes it from the config file, `-i key.txt` is the age identity file, `-o -` writes to stdout). The result only appears once decryption succeeded, and never inside a work directory, whose pending archives the next run would upload. Without backupload: `age -d -i key.txt -o x.tar.zst x.tar.zst.age`, or `openssl enc -d -aes-256-cbc -pbkdf2 -iter 200000 -md sha256 -in x.tar.gz.enc -out x.tar.gz`.
- Encryption also hides the file names and directory structure inside the archive; the file list of an unencrypted zip / tar is plain text that anyone can read.
- The archive's own name (e.g. `documents_20261216.tar.zst.age`) is not encrypted. To keep task names out of the remote storage, use a `filename_template` without `{task}` (e.g. `backup_{date}_{time}`) and give every task its own `remote_path` or `subdir`, so archives of different tasks never get the same name.

## Logging

- `debug`: everything (task settings, hashes, path setup, parameters of every upload attempt)
- `info`: the main steps (task start, uploads, progress, completion, skips)
- `warn`: warnings and errors only
- `error`: errors only

Every line starts with `[LEVEL]`. Useful keywords: `SKIP_FILE` (files skipped while collecting), `ARCHIVE_WARN` (files that changed or vanished while archiving), `upload attempt`, `uploading ... %`, `run finished`.
