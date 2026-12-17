package runner

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// LogLevel indicates minimum severity printed by runtime logger.
type LogLevel int

const (
	LogLevelTrace LogLevel = iota
	LogLevelDebug
	LogLevelInfo
	LogLevelWarn
	LogLevelError
	LogLevelFatal
)

// parseLogLevel converts text to LogLevel. Unknown values fall back to info.
func parseLogLevel(value string) LogLevel {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "trace":
		return LogLevelTrace
	case "debug":
		return LogLevelDebug
	case "info", "":
		return LogLevelInfo
	case "warn", "warning":
		return LogLevelWarn
	case "error":
		return LogLevelError
	case "fatal":
		return LogLevelFatal
	default:
		return LogLevelInfo
	}
}

// leveledLogger prints messages with [LEVEL] prefix and filtering.
type leveledLogger struct {
	writer   io.Writer
	minLevel LogLevel
	exitFunc func(int) // injectable for testing; defaults to os.Exit
	loc      *time.Location
}

func newLeveledLogger(writer io.Writer, level string) *leveledLogger {
	return &leveledLogger{
		writer:   writer,
		minLevel: parseLogLevel(level),
		exitFunc: os.Exit,
		loc:      time.Local,
	}
}

func (l *leveledLogger) Tracef(format string, args ...any) {
	l.logf(LogLevelTrace, "TRACE", format, args...)
}

func (l *leveledLogger) Debugf(format string, args ...any) {
	l.logf(LogLevelDebug, "DEBUG", format, args...)
}

func (l *leveledLogger) Infof(format string, args ...any) {
	l.logf(LogLevelInfo, "INFO", format, args...)
}

func (l *leveledLogger) Warnf(format string, args ...any) {
	l.logf(LogLevelWarn, "WARN", format, args...)
}

func (l *leveledLogger) Errorf(format string, args ...any) {
	l.logf(LogLevelError, "ERROR", format, args...)
}

// Fatalf logs at FATAL level and then terminates the process via exitFunc (default os.Exit(1)).
func (l *leveledLogger) Fatalf(format string, args ...any) {
	l.logf(LogLevelFatal, "FATAL", format, args...)
	l.exitFunc(1)
}

func (l *leveledLogger) logf(level LogLevel, tag, format string, args ...any) {
	if level < l.minLevel {
		return
	}
	now := time.Now().In(l.loc)
	timestamp := now.Format("2006/01/02 15:04:05")
	message := fmt.Sprintf("%s [%s] %s\n", timestamp, tag, fmt.Sprintf(format, args...))
	fmt.Fprint(l.writer, message)
}
