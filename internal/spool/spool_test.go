package spool

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.uber.org/zap"

	"ismad/internal/collector"
	"ismad/internal/config"
)

func testCfg(dir string) config.Spool {
	return config.Spool{
		Enabled:    true,
		Dir:        dir,
		Retention:  config.DurationOf(7 * 24 * time.Hour),
		MaxBytes:   config.ByteSize(1 << 20),
		ReplayRate: 0,
	}
}

func report(name, status string) collector.Report {
	return collector.Report{Hostname: "nms1", ComponentName: name, Status: status}
}

func TestAppendCreatesDailyFile(t *testing.T) {
	dir := t.TempDir()
	s, err := New(testCfg(dir), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	s.Append(report("node", "RUNNING"))

	path := filepath.Join(dir, time.Now().UTC().Format("2006-01-02")+".jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("daily file not created: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("daily file is empty")
	}
}

func TestDisabledSpoolWritesNothing(t *testing.T) {
	dir := t.TempDir()
	cfg := testCfg(dir)
	cfg.Enabled = false
	s, err := New(cfg, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	s.Append(report("node", "RUNNING"))
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("disabled spool wrote %d files", len(entries))
	}
}

func TestReplaySendsOnlyNewestPerComponent(t *testing.T) {
	dir := t.TempDir()
	s, err := New(testCfg(dir), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	// Three states of the same component + one of another.
	s.Append(report("node", "RUNNING"))
	s.Append(report("node", "OFFLINE"))
	s.Append(report("node", "RUNNING"))
	s.Append(report("vvr", "consistent, up-to-date"))

	var got []string
	err = s.Replay(context.Background(), func(_ context.Context, r collector.Report) error {
		got = append(got, r.ComponentName+"="+r.Status)
		return nil
	})
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 replayed entries (one per component), got %d: %v", len(got), got)
	}
	if got[0] != "node=RUNNING" || got[1] != "vvr=consistent, up-to-date" {
		t.Fatalf("unexpected replay: %v", got)
	}
}

func TestReplayKeepsFailedEntries(t *testing.T) {
	dir := t.TempDir()
	s, err := New(testCfg(dir), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	s.Append(report("node", "RUNNING"))

	sendErr := errors.New("nms down")
	if err := s.Replay(context.Background(), func(context.Context, collector.Report) error {
		return sendErr
	}); err != nil {
		t.Fatalf("replay returned error: %v", err)
	}

	// Entry must still be on disk for the next attempt.
	var count int
	if err := s.Replay(context.Background(), func(_ context.Context, r collector.Report) error {
		count++
		return nil
	}); err != nil {
		t.Fatalf("second replay: %v", err)
	}
	if count != 1 {
		t.Fatalf("failed entry was dropped; second replay saw %d", count)
	}
}

func TestReplayDropsSuccessfulEntries(t *testing.T) {
	dir := t.TempDir()
	s, err := New(testCfg(dir), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	s.Append(report("node", "RUNNING"))

	if err := s.Replay(context.Background(), func(context.Context, collector.Report) error {
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var count int
	if err := s.Replay(context.Background(), func(context.Context, collector.Report) error {
		count++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("successful entry replayed again: %d", count)
	}
}

func TestExpiredFilesRemoved(t *testing.T) {
	dir := t.TempDir()
	cfg := testCfg(dir)
	cfg.Retention = config.DurationOf(time.Hour)
	s, err := New(cfg, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	// Old file well past retention.
	old := filepath.Join(dir, "2020-01-01.jsonl")
	if err := os.WriteFile(old, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}

	s.Append(report("node", "RUNNING")) // triggers enforce
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("expired file was not removed")
	}
}

func TestMaxBytesDropsOldest(t *testing.T) {
	dir := t.TempDir()
	cfg := testCfg(dir)
	cfg.MaxBytes = config.ByteSize(200) // tiny cap
	s, err := New(cfg, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	for _, day := range []string{"2020-01-01", "2020-01-02", "2020-01-03"} {
		p := filepath.Join(dir, day+".jsonl")
		if err := os.WriteFile(p, make([]byte, 150), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s.Append(report("node", "RUNNING"))

	entries, _ := os.ReadDir(dir)
	var total int64
	for _, e := range entries {
		info, _ := e.Info()
		total += info.Size()
	}
	if total > int64(cfg.MaxBytes)+200 {
		t.Fatalf("spool exceeded cap: %d > %d", total, cfg.MaxBytes)
	}
	if _, err := os.Stat(filepath.Join(dir, "2020-01-01.jsonl")); !os.IsNotExist(err) {
		t.Fatal("oldest file should have been dropped")
	}
}

func TestUpdateEnablesSpoolAtRuntime(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "spool")
	cfg := testCfg(dir)
	cfg.Enabled = false
	s, err := New(cfg, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	enabled := testCfg(dir)
	enabled.Enabled = true
	if err := s.Update(enabled); err != nil {
		t.Fatalf("update: %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("dir not created on enable: %v", err)
	}
	s.Append(report("node", "RUNNING"))
	entries, _ := os.ReadDir(dir)
	if len(entries) == 0 {
		t.Fatal("spool did not write after runtime enable")
	}
}

func TestStats(t *testing.T) {
	dir := t.TempDir()
	s, err := New(testCfg(dir), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	s.Append(report("node", "RUNNING"))
	files, bytes, err := s.Stats()
	if err != nil {
		t.Fatal(err)
	}
	if files != 1 || bytes <= 0 {
		t.Fatalf("unexpected stats: files=%d bytes=%d", files, bytes)
	}
}

// Regression: a file whose every line was superseded must be removed, not
// rewritten to 0 bytes. The husk made Stats report phantom files and led an
// operator to believe the spool had been corrupted when the entries were only
// stale (observed on a production host after lowering retention 7d -> 3d).
func TestReplayRemovesEmptiedFile(t *testing.T) {
	dir := t.TempDir()
	s, err := New(testCfg(dir), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	// Two files, both inside the retention window: the older one holds only
	// superseded lines, the newer one holds the entry that survives.
	now := time.Now().UTC()
	oldDay := now.AddDate(0, 0, -2).Format("2006-01-02")
	newDay := now.AddDate(0, 0, -1).Format("2006-01-02")
	old := filepath.Join(dir, oldDay+".jsonl")
	newer := filepath.Join(dir, newDay+".jsonl")
	if err := os.WriteFile(old, []byte(
		`{"time":"`+oldDay+`T00:00:00Z","report":{"hostname":"nms1","componentName":"node","status":"RUNNING"}}`+"\n"+
			`{"time":"`+oldDay+`T00:01:00Z","report":{"hostname":"nms1","componentName":"node","status":"FAILED"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newer, []byte(
		`{"time":"`+newDay+`T00:00:00Z","report":{"hostname":"nms1","componentName":"node","status":"RUNNING"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Delivery fails, as it does during an outage: the newest entry must be
	// kept, while the file that only holds superseded lines is removed rather
	// than left as a 0-byte husk.
	sendErr := errors.New("nms unreachable")
	if err := s.Replay(context.Background(), func(context.Context, collector.Report) error {
		return sendErr
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("fully superseded file must be removed, stat err = %v", err)
	}
	if info, err := os.Stat(newer); err != nil || info.Size() == 0 {
		t.Fatalf("file holding the newest entry must survive with content: err=%v", err)
	}
}

// Stats must not count 0-byte files: they carry no replayable data and are on
// their way out, so counting them misreports queue depth.
func TestStatsSkipsEmptyFiles(t *testing.T) {
	dir := t.TempDir()
	s, err := New(testCfg(dir), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "2000-01-01.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "2000-01-02.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	files, bytes, err := s.Stats()
	if err != nil {
		t.Fatal(err)
	}
	if files != 1 {
		t.Fatalf("empty file must not be counted: files = %d, want 1", files)
	}
	if bytes != 3 {
		t.Fatalf("bytes = %d, want 3", bytes)
	}
}

// Leftover 0-byte files from older versions must be swept up: they carry
// nothing, but make Stats report phantom queue depth and look like corruption.
func TestEnforceRemovesLeftoverEmptyFiles(t *testing.T) {
	dir := t.TempDir()
	s, err := New(testCfg(dir), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, time.Now().UTC().Format("2006-01-02")+"-old.jsonl")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	s.Append(report("node", "RUNNING")) // any append triggers enforce

	if _, err := os.Stat(empty); !os.IsNotExist(err) {
		t.Fatalf("leftover 0-byte file must be removed, stat err = %v", err)
	}
	files, _, err := s.Stats()
	if err != nil {
		t.Fatal(err)
	}
	if files != 1 {
		t.Fatalf("only today's file should remain, got %d", files)
	}
}
