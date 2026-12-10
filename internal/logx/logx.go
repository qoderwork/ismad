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
	"sync/atomic"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"gopkg.in/natefinch/lumberjack.v2"

	"ismad/internal/config"
)

// Logger is the process-wide logger holder.
type Logger struct {
	current atomic.Pointer[zap.Logger]
	level   zap.AtomicLevel
	file    *lumberjack.Logger
	toFile  bool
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
	l.level.SetLevel(level)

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

	// Reconfigure the existing lumberjack in place so open file handles and
	// rotation state survive reloads.
	if cfg.Log.File.Path != "" {
		if l.file == nil || l.file.Filename != cfg.Log.File.Path {
			// The path changed: release the previous writer before replacing
			// it, otherwise its file handle and mill goroutine leak on every
			// path change. (lumberjack's mill goroutine may linger until the
			// next write; it is bounded per-writer, not per-cycle.)
			if l.file != nil {
				_ = l.file.Close()
			}
			if err := os.MkdirAll(filepath.Dir(cfg.Log.File.Path), 0o750); err != nil {
				return fmt.Errorf("create log dir: %w", err)
			}
			l.file = &lumberjack.Logger{
				Filename:   cfg.Log.File.Path,
				MaxSize:    cfg.Log.File.MaxSizeMB,
				MaxAge:     cfg.Log.File.MaxAgeDays,
				MaxBackups: cfg.Log.File.MaxBackups,
				Compress:   cfg.Log.File.Compress,
				LocalTime:  true,
			}
		} else {
			l.file.MaxSize = cfg.Log.File.MaxSizeMB
			l.file.MaxAge = cfg.Log.File.MaxAgeDays
			l.file.MaxBackups = cfg.Log.File.MaxBackups
			l.file.Compress = cfg.Log.File.Compress
		}
		cores = append(cores, zapcore.NewCore(enc, zapcore.AddSync(l.file), l.level))
		l.toFile = true
	} else {
		l.toFile = false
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
	l.current.Store(next)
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
