package logx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"

	"ismad/internal/config"
)

func cfgWithFile(path, level string) *config.Config {
	c := config.Default()
	c.Log.Level = level
	c.Log.Format = "console"
	c.Log.File.Path = path
	c.Log.File.MaxSizeMB = 10
	return c
}

func TestNewCreatesLogFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "ismad.log")
	l, err := New(cfgWithFile(path, "info"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	l.L().Info("hello", zap.String("k", "v"))
	l.Sync()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("log file not created: %v", err)
	}
	if !strings.Contains(string(data), "hello") {
		t.Fatalf("log content missing message: %q", data)
	}
}

func TestReloadChangesLevel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ismad.log")

	l, err := New(cfgWithFile(path, "error"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	l.L().Info("should be filtered")
	l.Sync()

	if err := l.Reload(cfgWithFile(path, "debug")); err != nil {
		t.Fatal(err)
	}
	l.L().Debug("now visible")
	l.Sync()

	data, _ := os.ReadFile(path)
	s := string(data)
	if strings.Contains(s, "should be filtered") {
		t.Fatal("info message should have been filtered at error level")
	}
	if !strings.Contains(s, "now visible") {
		t.Fatalf("debug message missing after reload: %q", s)
	}
}

func TestReloadRejectsInvalidLevel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ismad.log")
	l, err := New(cfgWithFile(path, "info"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	if err := l.Reload(cfgWithFile(path, "nonsense")); err == nil {
		t.Fatal("expected error for invalid level")
	}
	// Logger must remain usable after a rejected reload.
	l.L().Info("still works")
}

func TestJSONFormat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ismad.log")
	c := cfgWithFile(path, "info")
	c.Log.Format = "json"
	l, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	l.L().Info("json test")
	l.Sync()

	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `"msg":"json test"`) {
		t.Fatalf("json format not applied: %q", data)
	}
}

// With console off the records must still reach the file — the point is to
// drop the duplicate copy that lands in /var/log/messages, not to lose logs.
func TestConsoleDisabledStillWritesFile(t *testing.T) {
	dir := t.TempDir()
	cfg := cfgWithFile(filepath.Join(dir, "ismad.log"), "info")
	cfg.Log.Console = false

	l, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	l.L().Info("file only")
	l.Sync()
	_ = l.Close()

	data, err := os.ReadFile(cfg.Log.File.Path)
	if err != nil {
		t.Fatalf("log file missing: %v", err)
	}
	if !strings.Contains(string(data), "file only") {
		t.Fatalf("record not written to file:/n%s", data)
	}
}

// console off with no file would discard every record; that is a config error
// and must surface at startup instead of turning the daemon mute.
func TestNoSinkIsRejected(t *testing.T) {
	cfg := config.Default()
	cfg.Log.Console = false
	cfg.Log.File.Path = ""

	if _, err := New(cfg); err == nil {
		t.Fatal("expected an error when no log sink is configured")
	}
}

// An existing config that predates the console field must keep writing to the
// journal, so the default has to be true.
func TestConsoleDefaultsToTrue(t *testing.T) {
	if !config.Default().Log.Console {
		t.Fatal("log.console must default to true for backwards compatibility")
	}
}
