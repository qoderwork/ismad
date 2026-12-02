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
