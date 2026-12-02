package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseDurationAndByteSize(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
	}{
		{"30s", 30 * time.Second},
		{"5m", 5 * time.Minute},
		{"7d", 7 * 24 * time.Hour},
		{"500ms", 500 * time.Millisecond},
		{"60", 60 * time.Second},
	}
	for _, tc := range cases {
		got, err := parseDuration(tc.in)
		if err != nil {
			t.Fatalf("parseDuration(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("parseDuration(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
	b, err := parseByteSize("1GB")
	if err != nil || b != 1<<30 {
		t.Fatalf("parseByteSize(1GB) = %d, %v", b, err)
	}
}

func TestReloadKeepsOldSnapshotOnInvalidConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ismad.yaml")
	good := `general:
  interval: 30s
  base_dir: /tmp/ismad
nms:
  url: https://example.com/report
  timeout: 5s
log:
  level: info
  format: console
  file:
    path: /tmp/ismad/ismad.log
    max_size_mb: 10
`
	if err := os.WriteFile(path, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadFile(path)
	if err != nil {
		t.Fatalf("initial load: %v", err)
	}
	store := NewStore(path, c)
	before := store.Load()
	notified := 0
	store.Subscribe(func(*Config) { notified++ })

	bad := `general:
  interval: -1s
`
	if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Reload(); err == nil {
		t.Fatal("expected reload error")
	}
	if store.Load() != before {
		t.Fatal("snapshot changed after failed reload")
	}
	if notified != 0 {
		t.Fatalf("subscriber called on failed reload: %d", notified)
	}

	changed := `general:
  interval: 45s
  base_dir: /tmp/ismad
nms:
  url: https://example.com/report
  timeout: 5s
log:
  level: debug
  format: console
  file:
    path: /tmp/ismad/ismad.log
    max_size_mb: 10
`
	if err := os.WriteFile(path, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Reload(); err != nil {
		t.Fatalf("second reload: %v", err)
	}
	if store.Load() == before {
		t.Fatal("snapshot did not change after successful reload")
	}
	if store.Load().General.Interval != DurationOf(45*time.Second) {
		t.Fatalf("interval not applied: %v", store.Load().General.Interval)
	}
	if notified != 1 {
		t.Fatalf("subscriber called %d times, want 1", notified)
	}
}

func TestValidateRejectsZeroInterval(t *testing.T) {
	c := Default()
	c.General.Interval = 0
	if err := Validate(c); err == nil {
		t.Fatal("expected validation error")
	}
}
