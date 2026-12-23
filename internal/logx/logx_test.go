package logx

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/qoderwork/go-infra/logrotate"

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

func TestBackupTemplate(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{filepath.Join("/var/log/ismad", "ismad.log"), filepath.Join("/var/log/ismad", "ismad-%Y%m%d-%H%M%S.log")},
		{filepath.Join("/tmp", "app.log"), filepath.Join("/tmp", "app-%Y%m%d-%H%M%S.log")},
		{filepath.Join("/var/log/ismad", "ismad"), filepath.Join("/var/log/ismad", "ismad-%Y%m%d-%H%M%S")},
	}
	for _, tc := range tests {
		if got := backupTemplate(tc.path); got != tc.want {
			t.Errorf("backupTemplate(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

// A reload that changes a rotation setting must rebuild the logrotate writer
// (its Config is immutable after New) while keeping the same file and not
// losing the records written before the reload.
func TestReloadRebuildsWriterAndKeepsLogging(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ismad.log")

	l, err := New(cfgWithFile(path, "info"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	l.L().Info("before reload")
	l.Sync()

	cfg := cfgWithFile(path, "info")
	cfg.Log.File.MaxSizeMB = 20
	cfg.Log.File.MaxBackups = 7
	cfg.Log.File.MaxAgeDays = 60
	cfg.Log.File.Compress = true
	if err := l.Reload(cfg); err != nil {
		t.Fatal(err)
	}
	l.L().Info("after reload")
	l.Sync()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log after reload: %v", err)
	}
	s := string(data)
	if !strings.Contains(s, "before reload") || !strings.Contains(s, "after reload") {
		t.Fatalf("log lost records across a rotation-setting reload: %q", s)
	}
}

// A rejected reload must not change the level of the already-published logger,
// which shares l.level through its cores. Checked via both the atomic level
// and Core().Enabled so a future refactor of the level plumbing is caught.
func TestRejectedReloadKeepsLevel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ismad.log")

	l, err := New(cfgWithFile(path, "info"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()

	// Both failure paths happen after parseLevel: no sink, and a bad log dir.
	badSink := cfgWithFile(path, "debug")
	badSink.Log.Console = false
	badSink.Log.File.Path = ""
	if err := l.Reload(badSink); err == nil {
		t.Fatal("expected error for no log sink")
	}

	blocker := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	badDir := cfgWithFile(filepath.Join(blocker, "ismad.log"), "debug")
	if err := l.Reload(badDir); err == nil {
		t.Fatal("expected error for invalid log dir")
	}

	if got := l.level.Level(); got != zapcore.InfoLevel {
		t.Fatalf("level changed on rejected reload: got %v, want info", got)
	}
	if l.L().Core().Enabled(zapcore.DebugLevel) {
		t.Fatal("published logger accepted debug after a rejected reload")
	}
	l.L().Info("still logging")
	l.Sync()
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "still logging") {
		t.Fatalf("old file sink stopped working after rejected reload: %q", data)
	}
}

// Disabling the file sink (console=true, path="") must release the old writer
// rather than leaking its file handle and compression worker. Re-enabling the
// same path must create a fresh writer, not resurrect the retired one.
func TestReloadDisablesFileSinkReleasesWriter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ismad.log")

	l, err := New(cfgWithFile(path, "info"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	l.L().Info("while file enabled")
	l.Sync()

	old := l.file
	if old == nil {
		t.Fatal("expected a file writer")
	}

	noFile := cfgWithFile(path, "info")
	noFile.Log.Console = true
	noFile.Log.File.Path = ""
	if err := l.Reload(noFile); err != nil {
		t.Fatal(err)
	}
	if l.file != nil {
		t.Fatal("file writer was not cleared when file output was disabled")
	}
	if _, err := old.Write([]byte("after disable\n")); !errors.Is(err, logrotate.ErrClosed) {
		t.Fatalf("retired writer still open: Write returned %v, want ErrClosed", err)
	}

	l.L().Info("console only")
	l.Sync()
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "console only") {
		t.Fatal("disabled file sink still received records")
	}

	back := cfgWithFile(path, "info")
	if err := l.Reload(back); err != nil {
		t.Fatal(err)
	}
	if l.file == nil || l.file == old {
		t.Fatal("re-enabling the file path did not create a fresh writer")
	}
	l.L().Info("back on file")
	l.Sync()
	data, _ = os.ReadFile(path)
	if !strings.Contains(string(data), "back on file") {
		t.Fatalf("re-enabled file sink did not receive records: %q", data)
	}
}
