// Package config defines the immutable configuration snapshot and its loader.
//
// Design rule: every daemon cycle takes a snapshot via Store.Load() at its
// start and uses that single pointer for the whole cycle. Reload never mutates
// an in-flight snapshot; it swaps the atomic pointer after validation.
package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
	"gopkg.in/yaml.v3"
)

// Config is the full configuration. It is treated as immutable after Load.
type Config struct {
	General  General  `yaml:"general"`
	NMS      NMS      `yaml:"nms"`
	Push     Push     `yaml:"push"`
	Collect  Collect  `yaml:"collect"`
	Log      Log      `yaml:"log"`
	Service  Service  `yaml:"service"`
	Watchdog Watchdog `yaml:"watchdog"`
}

type General struct {
	// Interval is how often a full detection cycle starts.
	Interval Duration `yaml:"interval"`
	// Hostname overrides the hostname reported to NMS. Empty = os.Hostname() short form.
	Hostname string `yaml:"hostname"`
	// BaseDir holds lock file, runtime state and spool by default.
	BaseDir string `yaml:"base_dir"`
}

type NMS struct {
	URL     string   `yaml:"url"`
	Timeout Duration `yaml:"timeout"`
	TLS     TLS      `yaml:"tls"`
}

type TLS struct {
	InsecureSkipVerify bool   `yaml:"insecure_skip_verify"`
	CAFile             string `yaml:"ca_file"`
	CertFile           string `yaml:"cert_file"`
	KeyFile            string `yaml:"key_file"`
}

type Push struct {
	Enabled bool `yaml:"enabled"`
	// LogPayload logs every payload sent to NMS (INFO level). Matches the
	// legacy shell script's "Sending payload" / "Send success" lines.
	LogPayload bool  `yaml:"log_payload"`
	Retry      Retry `yaml:"retry"`
	Spool      Spool `yaml:"spool"`
}

type Retry struct {
	MaxAttempts    int      `yaml:"max_attempts"`
	InitialBackoff Duration `yaml:"initial_backoff"`
	MaxBackoff     Duration `yaml:"max_backoff"`
	// Jitter is symmetric: actual = base * (1 +- jitter), clamped to >= 0.
	Jitter float64 `yaml:"jitter"`
}

type Spool struct {
	// Enabled persists failed reports to disk and replays them after restart.
	Enabled bool   `yaml:"enabled"`
	Dir     string `yaml:"dir"`
	// Retention discards spool files older than this duration.
	Retention Duration `yaml:"retention"`
	// MaxBytes caps total spool size; oldest files are dropped first.
	MaxBytes ByteSize `yaml:"max_bytes"`
	// ReplayRate limits replays per second; 0 means unlimited.
	ReplayRate int `yaml:"replay_rate"`
}

type Collect struct {
	CommandTimeout Duration       `yaml:"command_timeout"`
	WorkerPool     int            `yaml:"worker_pool"`
	QueueSize      int            `yaml:"queue_size"`
	Commands       Commands       `yaml:"commands"`
	Services       []ServiceCheck `yaml:"services"`
	ServiceGroups  []string       `yaml:"service_groups"`
	Volumes        []string       `yaml:"volumes"`
	Disk           DiskCheck      `yaml:"disk"`
	VVR            VVRCheck       `yaml:"vvr"`
	HAsections     []string       `yaml:"ha_sections"`
}

type Commands struct {
	Sudo      string `yaml:"sudo"`
	Hasys     string `yaml:"hasys"`
	Hagrp     string `yaml:"hagrp"`
	Hastatus  string `yaml:"hastatus"`
	Vxdg      string `yaml:"vxdg"`
	Vxdisk    string `yaml:"vxdisk"`
	Vradmin   string `yaml:"vradmin"`
	Vxprint   string `yaml:"vxprint"`
	Systemctl string `yaml:"systemctl"`

	// Vxstat and Iotop are not called by any collector. They are listed in the
	// generated sudoers snippet so operators can run the usual read-only
	// troubleshooting commands without hunting for the password, matching what
	// existing InfoScale hosts already grant. They are deliberately excluded
	// from the self-check's required-path list: iotop is not part of a default
	// RHEL install, and a missing optional tool must not fail the check.
	Vxstat string `yaml:"vxstat"`
	Iotop  string `yaml:"iotop"`
}

type ServiceCheck struct {
	Unit  string `yaml:"unit"`
	Label string `yaml:"label"`
}

type DiskCheck struct {
	DiskGroup string `yaml:"disk_group"`
	// Pattern is a regexp matched against the VERITAS disk device name.
	Pattern           string `yaml:"pattern"`
	SkipLocalMismatch bool   `yaml:"skip_local_mismatch"`
}

type VVRCheck struct {
	LogThreshold        ByteSize `yaml:"log_threshold"`
	SRLPercentThreshold int      `yaml:"srl_percent_threshold"`
}

type Log struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"` // console | json
	// Console mirrors every record to stderr, which systemd captures into the
	// journal and rsyslog then copies into /var/log/messages. The file sink
	// already holds the same records with rotation, so a deployment that reads
	// the file can turn this off to keep /var/log/messages free of daemon noise.
	// Defaults to true so an existing config that predates the field keeps
	// writing to the journal.
	Console bool    `yaml:"console"`
	File    LogFile `yaml:"file"`
}

type LogFile struct {
	Path       string `yaml:"path"`
	MaxSizeMB  int    `yaml:"max_size_mb"`
	MaxBackups int    `yaml:"max_backups"`
	MaxAgeDays int    `yaml:"max_age_days"`
	Compress   bool   `yaml:"compress"`
}

type Service struct {
	User       string `yaml:"user"`
	Group      string `yaml:"group"`
	BinaryPath string `yaml:"binary_path"`
	ConfigPath string `yaml:"config_path"`
	WorkDir    string `yaml:"work_dir"`
	LogDir     string `yaml:"log_dir"`
	UnitName   string `yaml:"unit_name"`
}

// Watchdog controls the systemd sd_notify heartbeat.
//
// The daemon pings after each completed cycle, so the heartbeat period IS
// general.interval. A separate interval invites a fatal misconfiguration
// (e.g. general.interval=60s with watchdog.interval=20s gives WatchdogSec=40s,
// guaranteeing a kill every cycle).
type Watchdog struct {
	Enabled bool `yaml:"enabled"`
	// Deprecated: ignored. Retained only so configurations written for older
	// versions still parse — the loader uses KnownFields(true), so removing
	// the field would break every existing deployment on upgrade. Will be
	// removed in the next major version.
	Interval Duration `yaml:"interval,omitempty"`
}

// Default returns a configuration with production-safe defaults.
func Default() *Config {
	return &Config{
		General: General{
			Interval: DurationOf(30 * time.Second),
			BaseDir:  "/var/lib/ismad",
		},
		NMS: NMS{
			URL:     "https://nms.harman.global.mgmt:1443/api/reportHAStatus",
			Timeout: DurationOf(5 * time.Second),
			TLS:     TLS{InsecureSkipVerify: true},
		},
		Push: Push{
			Enabled:    true,
			LogPayload: true,
			Retry: Retry{
				MaxAttempts:    3,
				InitialBackoff: DurationOf(500 * time.Millisecond),
				MaxBackoff:     DurationOf(10 * time.Second),
				Jitter:         0.2,
			},
			Spool: Spool{
				Enabled:    false,
				Dir:        "/var/lib/ismad/spool",
				Retention:  DurationOf(7 * 24 * time.Hour),
				MaxBytes:   ByteSize(100 << 20),
				ReplayRate: 50,
			},
		},
		Collect: Collect{
			CommandTimeout: DurationOf(5 * time.Second),
			WorkerPool:     4,
			QueueSize:      64,
			Commands: Commands{
				Sudo:      "/usr/bin/sudo",
				Hasys:     "/opt/VRTS/bin/hasys",
				Hagrp:     "/opt/VRTS/bin/hagrp",
				Hastatus:  "/opt/VRTS/bin/hastatus",
				Vxdg:      "/usr/sbin/vxdg",
				Vxdisk:    "/usr/sbin/vxdisk",
				Vradmin:   "/usr/sbin/vradmin",
				Vxprint:   "/usr/sbin/vxprint",
				Systemctl: "/usr/bin/systemctl",
				Vxstat:    "/usr/sbin/vxstat",
				Iotop:     "/usr/bin/iotop",
			},
			Services: []ServiceCheck{
				{Unit: "xprtld", Label: "xprtld"},
				{Unit: "vras-vradmind", Label: "vradmind"},
				{Unit: "vxrsyncd", Label: "vxrsyncd"},
			},
			ServiceGroups: []string{"nms-sg", "rvg-sg", "vvrnetwork-sg"},
			Volumes:       []string{"nmsvol", "logvol", "srl", "mrvol", "pmcmvol"},
			Disk: DiskCheck{
				DiskGroup:         "nmsdg",
				Pattern:           "virtio0_[0-9]+",
				SkipLocalMismatch: true,
			},
			VVR: VVRCheck{
				LogThreshold:        ByteSize(1 << 30),
				SRLPercentThreshold: 1,
			},
			HAsections: []string{"N"},
		},
		Log: Log{
			Level:   "info",
			Format:  "console",
			Console: true,
			File: LogFile{
				Path:       "/var/log/ismad/ismad.log",
				MaxSizeMB:  10,
				MaxBackups: 5,
				MaxAgeDays: 30,
				Compress:   false,
			},
		},
		Service: Service{
			User:       "ismad",
			BinaryPath: "/usr/local/bin/ismad",
			ConfigPath: "/etc/ismad/ismad.yaml",
			WorkDir:    "/var/lib/ismad",
			LogDir:     "/var/log/ismad",
			UnitName:   "ismad.service",
		},
		Watchdog: Watchdog{
			Enabled: false,
		},
	}
}

// Validate checks cross-field invariants. It never mutates c.
func Validate(c *Config) error {
	var errs []string
	add := func(format string, args ...interface{}) {
		errs = append(errs, fmt.Sprintf(format, args...))
	}

	if c.General.Interval <= 0 {
		add("general.interval must be > 0")
	}
	if c.General.BaseDir == "" {
		add("general.base_dir must not be empty")
	}
	if c.Collect.CommandTimeout <= 0 {
		add("collect.command_timeout must be > 0")
	}
	if c.Collect.WorkerPool < 1 || c.Collect.WorkerPool > 64 {
		add("collect.worker_pool must be in [1,64]")
	}
	if c.Collect.QueueSize < 1 || c.Collect.QueueSize > 10000 {
		add("collect.queue_size must be in [1,10000]")
	}
	if c.Push.Enabled {
		if c.NMS.URL == "" {
			add("nms.url must not be empty when push is enabled")
		} else if !strings.HasPrefix(c.NMS.URL, "http://") && !strings.HasPrefix(c.NMS.URL, "https://") {
			add("nms.url must start with http:// or https://")
		}
		if c.NMS.Timeout <= 0 {
			add("nms.timeout must be > 0")
		}
		r := c.Push.Retry
		if r.MaxAttempts < 1 || r.MaxAttempts > 10 {
			add("push.retry.max_attempts must be in [1,10]")
		}
		if r.InitialBackoff < 0 || r.MaxBackoff < r.InitialBackoff {
			add("push.retry.max_backoff must be >= initial_backoff")
		}
		if r.Jitter < 0 || r.Jitter >= 1 {
			add("push.retry.jitter must be in [0,1)")
		}
	}
	if c.Push.Spool.Enabled {
		if c.Push.Spool.Dir == "" {
			add("push.spool.dir must not be empty when spool is enabled")
		}
		if c.Push.Spool.Retention <= 0 {
			add("push.spool.retention must be > 0")
		}
		if c.Push.Spool.MaxBytes <= 0 {
			add("push.spool.max_bytes must be > 0")
		}
		if c.Push.Spool.ReplayRate < 0 {
			add("push.spool.replay_rate must be >= 0")
		}
	}
	switch c.Log.Level {
	case "debug", "info", "warn", "error":
	default:
		add("log.level must be one of debug/info/warn/error")
	}
	switch c.Log.Format {
	case "console", "json":
	default:
		add("log.format must be console or json")
	}
	if c.Log.File.Path == "" {
		add("log.file.path must not be empty")
	}
	if c.Log.File.MaxSizeMB < 1 {
		add("log.file.max_size_mb must be >= 1")
	}
	if c.Log.File.MaxBackups < 0 {
		add("log.file.max_backups must be >= 0")
	}
	if c.Service.User == "" {
		add("service.user must not be empty")
	}
	seen := map[string]bool{}
	for _, s := range c.Collect.Services {
		if s.Unit == "" {
			add("collect.services[].unit must not be empty")
		}
		if seen[s.Unit] {
			add("duplicate service unit %q", s.Unit)
		}
		seen[s.Unit] = true
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// LoadFile parses path into a new snapshot. Missing fields inherit Default.
func LoadFile(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	c := Default()
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true) // typo in config must not silently pass
	if err := dec.Decode(c); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if err := Validate(c); err != nil {
		return nil, fmt.Errorf("validate config %s: %w", path, err)
	}
	return c, nil
}

// Store holds the current immutable snapshot and notifies subscribers on reload.
type Store struct {
	path    string
	current atomic.Pointer[Config]
	mu      sync.Mutex
	subs    []func(*Config)
	lastErr error
}

func NewStore(path string, initial *Config) *Store {
	s := &Store{path: path}
	s.current.Store(initial)
	return s
}

func (s *Store) Load() *Config { return s.current.Load() }
func (s *Store) Path() string  { return s.path }
func (s *Store) LastError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastErr
}

// Subscribe registers a callback invoked (synchronously) after a successful reload.
func (s *Store) Subscribe(fn func(*Config)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.subs = append(s.subs, fn)
}

// Reload re-parses the file. On any error the old snapshot stays active.
func (s *Store) Reload() error {
	c, err := LoadFile(s.path)
	s.mu.Lock()
	s.lastErr = err
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.current.Store(c)

	s.mu.Lock()
	subs := make([]func(*Config), len(s.subs))
	copy(subs, s.subs)
	s.mu.Unlock()
	for _, fn := range subs {
		fn(c)
	}
	return nil
}

// Watch listens for file changes (including atomic renames) and SIGHUP until
// ctx is cancelled. Events are debounced so a single editor write produces one
// reload. Watch never applies a config that fails validation.
func (s *Store) Watch(ctx context.Context, onError func(error)) error {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("create fsnotify watcher: %w", err)
	}
	defer func() { _ = w.Close() }()

	dir := filepath.Dir(s.path)
	if err := w.Add(dir); err != nil {
		return fmt.Errorf("watch config dir %s: %w", dir, err)
	}

	hup := make(chan struct{}, 1)
	startHUP(ctx, hup)

	var debounce *time.Timer
	var debounceC <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			if debounce != nil {
				debounce.Stop()
			}
			return nil
		case <-hup:
			if err := s.Reload(); err != nil && onError != nil {
				onError(fmt.Errorf("SIGHUP reload: %w", err))
			}
		case ev, ok := <-w.Events:
			if !ok {
				return nil
			}
			if !isRelevantEvent(ev, s.path) {
				continue
			}
			if debounce != nil {
				debounce.Stop()
			}
			debounce = time.NewTimer(150 * time.Millisecond)
			debounceC = debounce.C
		case <-debounceC:
			debounceC = nil
			if err := s.Reload(); err != nil && onError != nil {
				onError(fmt.Errorf("file reload: %w", err))
			}
		case err, ok := <-w.Errors:
			if !ok {
				return nil
			}
			if onError != nil {
				onError(fmt.Errorf("config watch: %w", err))
			}
		}
	}
}

func isRelevantEvent(ev fsnotify.Event, path string) bool {
	if filepath.Clean(ev.Name) != filepath.Clean(path) {
		return false
	}
	return ev.Has(fsnotify.Write) || ev.Has(fsnotify.Create) || ev.Has(fsnotify.Rename)
}
