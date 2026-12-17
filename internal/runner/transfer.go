package runner

import (
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nov12/backupload/internal/config"
)

// TransferOptions controls network timeouts and retry pacing for uploads.
//
// Large files must never be cut off just because they take long, so the file
// transfer itself is only bounded by UploadTimeout (0 = unlimited) and by
// StallTimeout, which fires only when no data has moved for that long.
type TransferOptions struct {
	// ConnectTimeout bounds connection setup (TCP/TLS/FTP login) and each
	// lightweight control step (EnsureDir, Stat). 0 = no limit.
	ConnectTimeout time.Duration
	// UploadTimeout bounds one upload attempt of one file to one target. 0 = no limit.
	UploadTimeout time.Duration
	// StallTimeout aborts an upload attempt after this long without any
	// progress. 0 = disabled.
	StallTimeout time.Duration
	// RetryDelay is the wait before the first retry; it doubles per attempt,
	// capped at config.MaxRetryDelay.
	RetryDelay time.Duration
	// ProgressInterval controls how often a running upload logs progress. 0 = never.
	ProgressInterval time.Duration
	// TLSSkipVerify disables certificate verification (FTP over TLS only).
	TLSSkipVerify bool
}

// TransferOptionsForTarget returns the effective options for one resolved target.
func TransferOptionsForTarget(global config.GlobalConfig, storage config.Storage, target config.ResolvedTarget) TransferOptions {
	progress := config.DefaultProgressInterval
	if global.ProgressInterval != nil {
		progress = global.ProgressInterval.Duration
	}
	// Certificates are verified unless the storage explicitly opts out.
	skipVerify := false
	if storage.TLSSkipVerify != nil {
		skipVerify = *storage.TLSSkipVerify
	}
	return TransferOptions{
		ConnectTimeout:   target.ConnectTimeout.Duration,
		UploadTimeout:    target.UploadTimeout.Duration,
		StallTimeout:     target.StallTimeout.Duration,
		RetryDelay:       target.RetryDelay.Duration,
		ProgressInterval: progress,
		TLSSkipVerify:    skipVerify,
	}
}

// retryBackoff returns the wait after the given failed attempt (1-based).
func retryBackoff(base time.Duration, attempt int) time.Duration {
	if base <= 0 {
		return 0
	}
	delay := base
	for i := 1; i < attempt; i++ {
		delay *= 2
		if delay >= config.MaxRetryDelay {
			return config.MaxRetryDelay
		}
	}
	if delay > config.MaxRetryDelay {
		return config.MaxRetryDelay
	}
	return delay
}

// withOptionalTimeout returns ctx bounded by timeout, or ctx unchanged when timeout <= 0.
func withOptionalTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}

// ProgressFunc receives the number of bytes just transferred. It may be nil.
type ProgressFunc func(n int64)

// progressReader reports bytes read to a ProgressFunc and stops as soon as
// ctx is done, so copies whose libraries ignore ctx still abort at the next read.
type progressReader struct {
	ctx      context.Context
	reader   io.Reader
	progress ProgressFunc
}

func newProgressReader(ctx context.Context, reader io.Reader, progress ProgressFunc) io.Reader {
	return &progressReader{ctx: ctx, reader: reader, progress: progress}
}

func (r *progressReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, context.Cause(r.ctx)
	}
	n, err := r.reader.Read(p)
	if n > 0 && r.progress != nil {
		r.progress(int64(n))
	}
	return n, err
}

// progressHook adapts a ProgressFunc to the io.Reader hook used by minio's
// PutObjectOptions.Progress (it is "read" with the bytes just uploaded).
type progressHook struct {
	progress ProgressFunc
}

func (h progressHook) Read(p []byte) (int, error) {
	if h.progress != nil {
		h.progress(int64(len(p)))
	}
	return len(p), nil
}

// errUploadStalled is the cancellation cause used by the stall watchdog.
type errUploadStalled struct {
	idle time.Duration
	sent int64
}

func (e errUploadStalled) Error() string {
	return fmt.Sprintf("upload stalled: no data sent for %s (stall_timeout) after %s", e.idle, formatBytes(e.sent))
}

// monitorConfig configures a transferMonitor.
type monitorConfig struct {
	total            int64
	stallTimeout     time.Duration
	progressInterval time.Duration
	// onStall cancels the attempt with an errUploadStalled cause.
	onStall context.CancelCauseFunc
	// report is called every progressInterval while the transfer runs.
	report func(sent, total int64, elapsed time.Duration)
}

// transferMonitor tracks bytes sent during one upload attempt, logs periodic
// progress and cancels the attempt when it stalls. Once the whole file has
// been sent the stall watchdog is disarmed: servers may legitimately take a
// long time to acknowledge a big upload (e.g. WebDAV servers assembling the
// file), and that wait is bounded by upload_timeout instead.
type transferMonitor struct {
	cfg      monitorConfig
	started  time.Time
	sent     atomic.Int64
	lastSeen atomic.Int64 // unix nanos
	stopOnce sync.Once
	stop     chan struct{}
	done     chan struct{}
}

func startTransferMonitor(cfg monitorConfig) *transferMonitor {
	monitor := &transferMonitor{cfg: cfg, started: time.Now(), stop: make(chan struct{}), done: make(chan struct{})}
	monitor.lastSeen.Store(monitor.started.UnixNano())

	watchStall := cfg.stallTimeout > 0 && cfg.onStall != nil
	reportProgress := cfg.progressInterval > 0 && cfg.report != nil
	if !watchStall && !reportProgress {
		close(monitor.done)
		return monitor
	}

	interval := time.Second
	if watchStall && cfg.stallTimeout/4 < interval {
		interval = cfg.stallTimeout / 4
	}
	if reportProgress && cfg.progressInterval < interval {
		interval = cfg.progressInterval
	}
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}

	go func() {
		defer close(monitor.done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		nextReport := monitor.started.Add(cfg.progressInterval)
		for {
			select {
			case <-monitor.stop:
				return
			case now := <-ticker.C:
				sent := monitor.sent.Load()
				bodyDone := cfg.total > 0 && sent >= cfg.total
				if reportProgress && !bodyDone && !now.Before(nextReport) {
					cfg.report(sent, cfg.total, now.Sub(monitor.started))
					nextReport = now.Add(cfg.progressInterval)
				}
				if watchStall && !bodyDone {
					idle := now.Sub(time.Unix(0, monitor.lastSeen.Load()))
					if idle >= cfg.stallTimeout {
						cfg.onStall(errUploadStalled{idle: cfg.stallTimeout, sent: sent})
						return
					}
				}
			}
		}
	}()
	return monitor
}

// Progress records transferred bytes. Safe for concurrent use.
func (m *transferMonitor) Progress(n int64) {
	m.sent.Add(n)
	m.lastSeen.Store(time.Now().UnixNano())
}

// Sent returns bytes reported so far.
func (m *transferMonitor) Sent() int64 {
	return m.sent.Load()
}

// Stop disarms the monitor and waits for its goroutine to exit.
func (m *transferMonitor) Stop() {
	m.stopOnce.Do(func() { close(m.stop) })
	<-m.done
}

// formatProgress renders "1.2 GiB / 4.0 GiB (30%), 12.3 MiB/s, ETA 3m50s".
func formatProgress(sent, total int64, elapsed time.Duration) string {
	if sent > total && total > 0 {
		sent = total // S3 part retries may re-read bytes
	}
	text := fmt.Sprintf("%s / %s", formatBytes(sent), formatBytes(total))
	if total > 0 {
		text += fmt.Sprintf(" (%d%%)", sent*100/total)
	}
	text += ", " + formatRate(sent, elapsed)
	if sent > 0 && total > sent && elapsed > 0 {
		remaining := time.Duration(float64(elapsed) * float64(total-sent) / float64(sent))
		text += ", ETA " + remaining.Round(time.Second).String()
	}
	return text
}

// formatBytes renders a byte count with a binary unit.
func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for value := n / unit; value >= unit; value /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// formatRate renders a throughput for n bytes over elapsed.
func formatRate(n int64, elapsed time.Duration) string {
	if elapsed <= 0 {
		return "n/a"
	}
	return formatBytes(int64(float64(n)/elapsed.Seconds())) + "/s"
}

// formatTimeout renders 0 as "unlimited".
func formatTimeout(d time.Duration) string {
	if d <= 0 {
		return "unlimited"
	}
	return d.String()
}
