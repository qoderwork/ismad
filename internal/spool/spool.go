// Package spool persists failed reports as append-only JSONL files, one per
// day. Newest state wins on replay: when the same component is retried, only
// the latest queued report is sent, matching the "no stale state" rule.
package spool

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"ismad/internal/collector"
	"ismad/internal/config"
)

// Entry is one line in a spool file.
type Entry struct {
	Time   time.Time        `json:"time"`
	Report collector.Report `json:"report"`
}

// Spool manages the on-disk queue. All methods are safe for concurrent use.
type Spool struct {
	mu  sync.Mutex
	cfg config.Spool
	log *zap.Logger
}

func New(cfg config.Spool, log *zap.Logger) (*Spool, error) {
	s := &Spool{cfg: cfg, log: log}
	if cfg.Enabled {
		if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
			return nil, fmt.Errorf("create spool dir %s: %w", cfg.Dir, err)
		}
	}
	return s, nil
}

// Update applies a hot-reloaded spool configuration. Enabling spool at runtime
// creates the directory; disabling it stops new writes but keeps old files.
func (s *Spool) Update(cfg config.Spool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg
	if cfg.Enabled {
		if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
			return fmt.Errorf("create spool dir %s: %w", cfg.Dir, err)
		}
	}
	return nil
}

// Append persists a report. It never fails the caller's push path: errors are
// logged and the report is dropped from the durable queue (next cycle will
// re-report current state).
func (s *Spool) Append(r collector.Report) {
	if !s.cfg.Enabled {
		return
	}
	e := Entry{Time: time.Now().UTC(), Report: r}
	line, err := json.Marshal(e)
	if err != nil {
		s.log.Error("spool marshal failed", zap.Error(err))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path := s.todayPath()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		s.log.Error("spool open failed", zap.String("path", path), zap.Error(err))
		return
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Write(append(line, '\n')); err != nil {
		s.log.Error("spool write failed", zap.String("path", path), zap.Error(err))
		return
	}
	if err := f.Sync(); err != nil {
		s.log.Warn("spool fsync failed", zap.String("path", path), zap.Error(err))
	}
	s.enforceLocked()
}

func (s *Spool) todayPath() string {
	return filepath.Join(s.cfg.Dir, time.Now().UTC().Format("2006-01-02")+".jsonl")
}

// enforceLocked removes expired and overflowing files. Caller holds s.mu.
func (s *Spool) enforceLocked() {
	files, err := filepath.Glob(filepath.Join(s.cfg.Dir, "*.jsonl"))
	if err != nil {
		return
	}
	type item struct {
		path string
		info os.FileInfo
		size int64
	}
	items := make([]item, 0, len(files))
	var total int64
	for _, p := range files {
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		// Empty husks: earlier versions rewrote a fully superseded file to zero
		// bytes instead of deleting it. There is nothing to replay, and leaving
		// them makes Stats count phantom files, so clear them out here.
		if info.Size() == 0 {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				s.log.Warn("spool remove empty file failed", zap.String("path", p), zap.Error(err))
			} else {
				s.log.Info("spool empty file removed", zap.String("path", p))
			}
			continue
		}
		items = append(items, item{path: p, info: info, size: info.Size()})
		total += info.Size()
	}
	sort.Slice(items, func(i, j int) bool { return items[i].path < items[j].path })

	cutoff := time.Now().UTC().Add(-time.Duration(s.cfg.Retention))
	for _, it := range items {
		if it.info.ModTime().UTC().Before(cutoff) {
			if err := os.Remove(it.path); err != nil {
				s.log.Warn("spool remove expired failed", zap.String("path", it.path), zap.Error(err))
			} else {
				s.log.Info("spool expired file removed", zap.String("path", it.path))
				total -= it.size
			}
		}
	}
	limit := int64(s.cfg.MaxBytes)
	for _, it := range items {
		if total <= limit {
			break
		}
		if _, err := os.Stat(it.path); err != nil {
			continue
		}
		if err := os.Remove(it.path); err != nil {
			s.log.Warn("spool remove overflow failed", zap.String("path", it.path), zap.Error(err))
			continue
		}
		s.log.Warn("spool overflow: dropped oldest file", zap.String("path", it.path), zap.Int64("bytes", it.size))
		total -= it.size
	}
}

// Replay reads all pending entries, keeps only the newest per component, and
// invokes send for each. Entries whose send succeeds are removed from disk by
// rewriting the affected files. Replay is rate-limited per second.
func (s *Spool) Replay(ctx context.Context, send func(context.Context, collector.Report) error) error {
	if !s.cfg.Enabled {
		return nil
	}
	s.mu.Lock()
	files, err := filepath.Glob(filepath.Join(s.cfg.Dir, "*.jsonl"))
	s.mu.Unlock()
	if err != nil {
		return err
	}
	sort.Strings(files)

	type pending struct {
		entry Entry
		path  string
		line  int
	}
	latest := map[string]pending{}
	consumed := map[string]map[int]bool{}
	for _, path := range files {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(f)
		lineNo := 0
		for scanner.Scan() {
			lineNo++
			raw := strings.TrimSpace(scanner.Text())
			if raw == "" {
				continue
			}
			var e Entry
			if err := json.Unmarshal([]byte(raw), &e); err != nil {
				s.log.Warn("spool malformed line", zap.String("path", path), zap.Int("line", lineNo))
				continue
			}
			key := e.Report.Hostname + "|" + e.Report.ComponentName
			if old, ok := latest[key]; ok {
				if consumed[old.path] == nil {
					consumed[old.path] = map[int]bool{}
				}
				consumed[old.path][old.line] = true
			}
			latest[key] = pending{entry: e, path: path, line: lineNo}
		}
		_ = f.Close()
	}
	if len(latest) == 0 {
		return nil
	}

	keys := make([]string, 0, len(latest))
	for k := range latest {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var throttle <-chan time.Time
	if s.cfg.ReplayRate > 0 {
		ticker := time.NewTicker(time.Second / time.Duration(s.cfg.ReplayRate))
		defer ticker.Stop()
		throttle = ticker.C
	}

	succeeded := map[string]map[int]bool{}
	// Superseded entries are dropped regardless of send outcome: they carry
	// stale state and must never be replayed after a newer entry was queued.
	for path, lines := range consumed {
		if succeeded[path] == nil {
			succeeded[path] = map[int]bool{}
		}
		for line := range lines {
			succeeded[path][line] = true
		}
	}

	for _, k := range keys {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if throttle != nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-throttle:
			}
		}
		p := latest[k]
		if err := send(ctx, p.entry.Report); err != nil {
			s.log.Warn("spool replay send failed, keeping entry",
				zap.String("component", p.entry.Report.ComponentName), zap.Error(err))
			continue
		}
		if succeeded[p.path] == nil {
			succeeded[p.path] = map[int]bool{}
		}
		succeeded[p.path][p.line] = true
	}
	s.dropLines(succeeded)
	return nil
}

// dropLines rewrites files removing lines that were successfully replayed or
// superseded by a newer entry.
func (s *Spool) dropLines(drop map[string]map[int]bool) {
	if len(drop) == 0 {
		return
	}
	// No special casing for the file appended to today: Append and dropLines
	// both hold s.mu, so a rewrite can never race an in-flight append.
	s.mu.Lock()
	defer s.mu.Unlock()
	for path, lines := range drop {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		var keep []string
		scanner := bufio.NewScanner(f)
		i := 0
		for scanner.Scan() {
			i++
			if !lines[i] {
				keep = append(keep, scanner.Text())
			}
		}
		_ = f.Close()

		// Every line was superseded by a newer one. Remove the file instead of
		// leaving a 0-byte husk: the husk makes Stats report phantom files and
		// leads operators to think data was corrupted when it was only stale.
		if len(keep) == 0 {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				s.log.Warn("spool remove emptied file failed", zap.String("path", path), zap.Error(err))
			} else {
				s.log.Info("spool emptied file removed", zap.String("path", path))
			}
			continue
		}

		tmp := path + ".tmp"
		out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			continue
		}
		for _, line := range keep {
			_, _ = out.WriteString(line + "\n")
		}
		_ = out.Sync()
		_ = out.Close()
		if err := os.Rename(tmp, path); err != nil {
			s.log.Warn("spool rewrite failed", zap.String("path", path), zap.Error(err))
		}
	}
}

// Stats returns simple queue stats for the status subcommand.
func (s *Spool) Stats() (files int, bytes int64, err error) {
	if !s.cfg.Enabled {
		return 0, 0, nil
	}
	matches, err := filepath.Glob(filepath.Join(s.cfg.Dir, "*.jsonl"))
	if err != nil {
		return 0, 0, err
	}
	for _, p := range matches {
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		// A 0-byte file holds nothing to replay and is scheduled for removal;
		// counting it would make `stats` report files that carry no data.
		if info.Size() == 0 {
			continue
		}
		files++
		bytes += info.Size()
	}
	return files, bytes, nil
}

// ErrDisabled is returned by operations that require spool to be enabled.
var ErrDisabled = errors.New("spool is disabled")
