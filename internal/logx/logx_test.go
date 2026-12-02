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
