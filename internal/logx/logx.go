// Package logx wraps zap with hot-reloadable level and rotation settings.
//
// The *zap.Logger pointer is published atomically; callers capture it once per
// operation (e.g. per detection cycle) so a reload never mutates a logger that
// is currently writing.
package logx

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/qoderwork/go-infra/logrotate"

	"ismad/internal/config"
)

// Logger is the process-wide logger holder.
type Logger struct {
	current atomic.Pointer[zap.Logger]
	level   zap.AtomicLevel
	file    *logrotate.Logger
	fileCfg fileSettings
}

// fileSettings is the rotation configuration a Logrotate writer was built
// from. logrotate.Config is immutable after New, so a reload that changes any
// of these fields replaces the writer instead of mutating it.
type fileSettings struct {
	path       string
	maxSizeMB  int
	maxBackups int
	maxAgeDays int
	compress   bool
}

// backupTemplate derives the archive name template from the current log path:
// /var/log/ismad/ismad.log -> /var/log/ismad/ismad-%Y%m%d-%H%M%S.log
// (ismad-20261222-095455.log on disk).
func backupTemplate(path string) string {
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	return filepath.Join(dir, stem+"-%Y%m%d-%H%M%S"+ext)
}

func newFileWriter(s fileSettings) (*logrotate.Logger, error) {
	return logrotate.New(logrotate.Config{
		Path:       s.path,
		Backup:     backupTemplate(s.path),
		MaxBytes:   int64(s.maxSizeMB) << 20,
		MaxBackups: s.maxBackups,
		MaxAge:     time.Duration(s.maxAgeDays) * 24 * time.Hour,
		Compress:   s.compress,
	})
}

// New builds a logger from cfg. It creates the log directory if needed.
func New(cfg *config.Config) (*Logger, error) {
	l := &Logger{level: zap.NewAtomicLevel()}
	if err := l.apply(cfg, true); err != nil {
		return nil, err
	}
	return l, nil
}

// L returns the current logger snapshot.
func (l *Logger) L() *zap.Logger { return l.current.Load() }

// Reload rebuilds the logger from a new config snapshot.
func (l *Logger) Reload(cfg *config.Config) error {
	return l.apply(cfg, false)
}

func (l *Logger) apply(cfg *config.Config, initial bool) error {
	level, err := parseLevel(cfg.Log.Level)
	if err != nil {
		return err
	}
	// l.level is shared by the currently published zap.Logger's cores, so
	// SetLevel must wait until every fallible step below has succeeded. A
	// rejected reload must not change the level of a live logger.

	encCfg := zapcore.EncoderConfig{
		TimeKey:        "ts",
		LevelKey:       "level",
		NameKey:        "logger",
		CallerKey:      "caller",
		MessageKey:     "msg",
		StacktraceKey:  "stacktrace",
		LineEnding:     zapcore.DefaultLineEnding,
		EncodeTime:     zapcore.ISO8601TimeEncoder,
		EncodeLevel:    zapcore.CapitalLevelEncoder,
		EncodeDuration: zapcore.SecondsDurationEncoder,
		EncodeCaller:   zapcore.ShortCallerEncoder,
	}
	var enc zapcore.Encoder
	if cfg.Log.Format == "json" {
		enc = zapcore.NewJSONEncoder(encCfg)
	} else {
		enc = zapcore.NewConsoleEncoder(encCfg)
	}

	// stderr is what systemd captures into the journal, and rsyslog copies that
	// into /var/log/messages. When the file sink is enabled and the operator
	// reads the file instead, the stderr copy is pure duplication in a shared
	// log — so it is made optional rather than unconditional.
	var cores []zapcore.Core
	if cfg.Log.Console {
		cores = append(cores, zapcore.NewCore(enc, zapcore.AddSync(os.Stderr), l.level))
	}

	// Rebuild the file writer when its settings change: logrotate.Config is
	// immutable after New, so rotation parameters cannot be mutated in place.
	// Construct the replacement and validate the sink before mutating l at all,
	// so a rejected reload leaves the old logger, level and file handle intact.
	var retired *logrotate.Logger
	var active *logrotate.Logger
	var want fileSettings
	if cfg.Log.File.Path != "" {
		want = fileSettings{
			path:       cfg.Log.File.Path,
			maxSizeMB:  cfg.Log.File.MaxSizeMB,
			maxBackups: cfg.Log.File.MaxBackups,
			maxAgeDays: cfg.Log.File.MaxAgeDays,
			compress:   cfg.Log.File.Compress,
		}
		if l.file == nil || l.fileCfg != want {
			if err := os.MkdirAll(filepath.Dir(want.path), 0o750); err != nil {
				return fmt.Errorf("create log dir: %w", err)
			}
			next, err := newFileWriter(want)
			if err != nil {
				return fmt.Errorf("create log writer: %w", err)
			}
			retired = l.file
			active = next
		} else {
			active = l.file
		}
		cores = append(cores, zapcore.NewCore(enc, zapcore.AddSync(active), l.level))
	} else {
		// File output disabled: release the previous writer instead of
		// keeping its file handle (and compression worker) alive until exit.
		retired = l.file
	}

	// Refuse to build a logger that discards everything: console off with no
	// file is almost certainly a mistake, and failing loudly at startup beats a
	// daemon that silently logs nothing.
	if len(cores) == 0 {
		return fmt.Errorf("no log sink: log.console is false and log.file.path is empty")
	}

	core := zapcore.NewTee(cores...)
	opts := []zap.Option{zap.AddCaller()}
	if !initial {
		opts = append(opts, zap.ErrorOutput(zapcore.AddSync(os.Stderr)))
	}
	next := zap.New(core, opts...)

	// Commit point: nothing above can fail. Publish the new state together,
	// then close the retired writer only after the new logger is visible. An
	// operation that captured the old logger before the swap can still hit
	// ErrClosed, which matches the previous path-change behaviour.
	l.level.SetLevel(level)
	l.file = active
	if active != nil {
		l.fileCfg = want
	} else {
		l.fileCfg = fileSettings{}
	}
	l.current.Store(next)
	if retired != nil {
		_ = retired.Close()
	}
	return nil
}

// Sync flushes buffered entries from the current logger.
func (l *Logger) Sync() {
	if cur := l.current.Load(); cur != nil {
		_ = cur.Sync()
	}
}

// Close flushes and releases the log file handle. Safe to call once at
// shutdown; subsequent writes go nowhere because the writer is closed.
func (l *Logger) Close() error {
	l.Sync()
	if l.file != nil {
		return l.file.Close()
	}
	return nil
}

func parseLevel(s string) (zapcore.Level, error) {
	switch s {
	case "debug":
		return zapcore.DebugLevel, nil
	case "info":
		return zapcore.InfoLevel, nil
	case "warn":
		return zapcore.WarnLevel, nil
	case "error":
		return zapcore.ErrorLevel, nil
	default:
		return zapcore.InfoLevel, fmt.Errorf("invalid log level %q", s)
	}
}
