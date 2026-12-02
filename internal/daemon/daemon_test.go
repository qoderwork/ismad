package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"ismad/internal/config"
)

func TestHostnamePrefersConfigured(t *testing.T) {
	c := config.Default()
	c.General.Hostname = "nms1"
	if got := hostname(c); got != "nms1" {
		t.Fatalf("got %q", got)
	}
}

// Legacy used `hostname -s`; a FQDN must be truncated at the first dot.
func TestHostnameTruncatesAtDot(t *testing.T) {
	c := config.Default()
	c.General.Hostname = "nms1.example.com"
	if got := hostname(c); got != "nms1" {
		t.Fatalf("FQDN not shortened: %q", got)
	}
}

func TestHostnameFallsBackToOS(t *testing.T) {
	c := config.Default()
	c.General.Hostname = ""
	got := hostname(c)
	if got == "" {
		t.Fatal("hostname should never be empty")
	}
	if want, err := os.Hostname(); err == nil {
		// Short form must be a prefix of the real hostname.
		if len(got) > len(want) {
			t.Fatalf("hostname %q longer than OS %q", got, want)
		}
	}
}

func TestEnsureDirsCreatesBaseAndLogDir(t *testing.T) {
	dir := t.TempDir()
	c := config.Default()
	c.General.BaseDir = filepath.Join(dir, "base")
	c.Log.File.Path = filepath.Join(dir, "logs", "ismad.log")

	if err := ensureDirs(c); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{c.General.BaseDir, filepath.Dir(c.Log.File.Path)} {
		info, err := os.Stat(d)
		if err != nil {
			t.Fatalf("dir %s not created: %v", d, err)
		}
		if !info.IsDir() {
			t.Fatalf("%s is not a directory", d)
		}
	}
}

func TestEnsureDirsIdempotent(t *testing.T) {
	dir := t.TempDir()
	c := config.Default()
	c.General.BaseDir = filepath.Join(dir, "base")
	c.Log.File.Path = filepath.Join(dir, "logs", "ismad.log")

	if err := ensureDirs(c); err != nil {
		t.Fatal(err)
	}
	if err := ensureDirs(c); err != nil {
		t.Fatalf("second call failed: %v", err)
	}
}

// Two daemons must not run against the same base dir.
func TestLockIsExclusive(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "ismad.lock")

	first, err := acquireLock(lockPath)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	defer first.release()

	if _, err := acquireLock(lockPath); err == nil {
		t.Fatal("second acquire should have failed while first is held")
	}

	first.release()
	third, err := acquireLock(lockPath)
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	third.release()
}
