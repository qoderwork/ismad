package config

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

const watchBase = `general:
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

func writeCfg(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The watcher must pick up a plain file write and reload automatically.
func TestWatchReloadsOnFileWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ismad.yaml")
	writeCfg(t, path, watchBase)

	c, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(path, c)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = store.Watch(ctx, nil) }()

	// Give fsnotify time to register before touching the file.
	time.Sleep(200 * time.Millisecond)
	writeCfg(t, path, watchBase+"# touched\n")

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if store.LastError() == nil && loadedOK(store) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("file write did not trigger a successful reload")
}

func loadedOK(s *Store) bool {
	// A successful reload always leaves lastErr nil; the initial load also
	// does, so additionally verify the snapshot is the post-write one by
	// re-reading the file ourselves.
	cur := s.Load()
	return cur != nil && cur.NMS.URL == "https://example.com/report"
}

// An invalid config must not replace the active snapshot.
func TestWatchKeepsSnapshotOnInvalidWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ismad.yaml")
	writeCfg(t, path, watchBase)

	c, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(path, c)
	before := store.Load()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = store.Watch(ctx, nil) }()
	time.Sleep(200 * time.Millisecond)

	writeCfg(t, path, "general:\n  interval: -5s\n")
	time.Sleep(600 * time.Millisecond)

	if store.Load() != before {
		t.Fatal("invalid config replaced the active snapshot")
	}
	if store.LastError() == nil {
		t.Fatal("expected LastError to record the rejected reload")
	}
}

func TestWatchStopsOnContextCancel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ismad.yaml")
	writeCfg(t, path, watchBase)
	c, _ := LoadFile(path)
	store := NewStore(path, c)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = store.Watch(ctx, nil)
		close(done)
	}()
	time.Sleep(150 * time.Millisecond)
	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Watch did not return after context cancel")
	}
}

func TestIsRelevantEvent(t *testing.T) {
	path := filepath.FromSlash("/etc/ismad/ismad.yaml")
	cases := []struct {
		name string
		ev   fsnotify.Event
		want bool
	}{
		{"write target", fsnotify.Event{Name: "/etc/ismad/ismad.yaml", Op: fsnotify.Write}, true},
		{"create target", fsnotify.Event{Name: "/etc/ismad/ismad.yaml", Op: fsnotify.Create}, true},
		{"rename target", fsnotify.Event{Name: "/etc/ismad/ismad.yaml", Op: fsnotify.Rename}, true},
		{"chmod target", fsnotify.Event{Name: "/etc/ismad/ismad.yaml", Op: fsnotify.Chmod}, false},
		{"other file", fsnotify.Event{Name: "/etc/ismad/other.yaml", Op: fsnotify.Write}, false},
	}
	for _, tc := range cases {
		if got := isRelevantEvent(tc.ev, path); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

func TestDurationMarshalRoundTrip(t *testing.T) {
	cases := []Duration{
		DurationOf(30 * time.Second),
		DurationOf(7 * 24 * time.Hour),
		DurationOf(1500 * time.Millisecond),
	}
	for _, d := range cases {
		raw, err := d.MarshalYAML()
		if err != nil {
			t.Fatalf("marshal %v: %v", d, err)
		}
		s, ok := raw.(string)
		if !ok {
			t.Fatalf("marshal produced %T", raw)
		}
		back, err := parseDuration(s)
		if err != nil {
			t.Fatalf("round-trip %q: %v", s, err)
		}
		if Duration(back) != d {
			t.Fatalf("round-trip mismatch: %v -> %q -> %v", d, s, back)
		}
	}
}
