// Package svc implements `ismad install` / `ismad uninstall`.
//
// Both commands require root (checked via os.Geteuid). They write a state file
// so uninstall does not need to guess the user/paths chosen at install time.
package svc

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"ismad/internal/config"
)

const stateFile = "/etc/ismad/installed.json"

// InstallState is written at install time and read at uninstall time.
type InstallState struct {
	User        string    `json:"user"`
	Group       string    `json:"group,omitempty"`
	BinaryPath  string    `json:"binary_path"`
	ConfigPath  string    `json:"config_path"`
	WorkDir     string    `json:"work_dir"`
	LogDir      string    `json:"log_dir"`
	UnitName    string    `json:"unit_name"`
	InstalledAt time.Time `json:"installed_at"`
}

// Options controls install behaviour.
type Options struct {
	User       string // overrides config.Service.User; empty = default
	Group      string
	ConfigPath string
	BaseDir    string // directory holding the compiled binary (source)
	NoStart    bool
	NoEnable   bool
	CreateUser bool
}

// CheckRoot returns an error if not running as root.
//
// The hint uses an absolute path on purpose: sudo resolves command names via
// its own secure_path (/sbin:/bin:/usr/sbin:/usr/bin), which does not include
// /usr/local/bin where this binary lives. "sudo ismad install" therefore fails
// with "command not found" on a stock RHEL host.
func CheckRoot() error {
	if os.Geteuid() != 0 {
		self, err := os.Executable()
		if err != nil || self == "" {
			self = "ismad"
		}
		return fmt.Errorf("install/uninstall must run as root; use: sudo %s install", self)
	}
	return nil
}

// Install performs the full installation with rollback on failure.
func Install(cfg *config.Config, opt Options, stdout io.Writer) error {
	if err := CheckRoot(); err != nil {
		return err
	}
	if opt.User != "" {
		cfg.Service.User = opt.User
	}
	if opt.Group != "" {
		cfg.Service.Group = opt.Group
	}
	// opt.ConfigPath is the SOURCE config only. Never overwrite
	// cfg.Service.ConfigPath with it: the unit must always point at the
	// stable installed path (/etc/ismad/ismad.yaml), not a staging file.
	if cfg.Service.User == "" {
		return errors.New("service.user must not be empty")
	}
	if err := validateSystemd(); err != nil {
		return err
	}
	if err := checkUser(cfg.Service.User, opt.CreateUser); err != nil {
		return err
	}

	srcBinary := filepath.Join(opt.BaseDir, "ismad")
	if opt.BaseDir == "" {
		srcBinary, _ = os.Executable()
	}
	if _, err := os.Stat(srcBinary); err != nil {
		return fmt.Errorf("source binary not found: %s (use --source-dir)", srcBinary)
	}
	// Guard against self-copy: if source and destination are the same file,
	// O_TRUNC in copyFile would zero the binary before reading it. This happens
	// when install runs from the already-installed path with --source-dir set
	// to the install dir. In that case skip the copy entirely.
	sameFile := func(a, b string) bool {
		ai, err1 := os.Stat(a)
		bi, err2 := os.Stat(b)
		return err1 == nil && err2 == nil && os.SameFile(ai, bi)
	}

	unitPath := filepath.Join("/etc/systemd/system", cfg.Service.UnitName)
	unitData, err := RenderUnit(cfg)
	if err != nil {
		return err
	}

	state := InstallState{
		User:        cfg.Service.User,
		Group:       cfg.Service.Group,
		BinaryPath:  cfg.Service.BinaryPath,
		ConfigPath:  cfg.Service.ConfigPath,
		WorkDir:     cfg.Service.WorkDir,
		LogDir:      cfg.Service.LogDir,
		UnitName:    cfg.Service.UnitName,
		InstalledAt: time.Now().UTC(),
	}

	rollback := &rollbackPlan{}
	defer func() {
		if rollback.failed {
			rollback.run(stdout)
		}
	}()

	// 1. binary (skip when source == destination)
	if sameFile(srcBinary, cfg.Service.BinaryPath) {
		_, _ = fmt.Fprintf(stdout, "[INFO] Binary already installed at %s; skipping copy.\n", cfg.Service.BinaryPath)
	} else {
		if err := copyFile(srcBinary, cfg.Service.BinaryPath, 0o755); err != nil {
			rollback.failed = true
			return fmt.Errorf("install binary: %w", err)
		}
		rollback.addRestore(cfg.Service.BinaryPath)
	}
	if err := os.Chmod(cfg.Service.BinaryPath, 0o755); err != nil {
		_, _ = fmt.Fprintf(stdout, "[WARN] chmod binary failed: %v\n", err)
	}

	// 2. config. The systemd unit always points at cfg.Service.ConfigPath, so
	// the config MUST be installed there regardless of where --config pointed.
	// Never overwrite an existing installed config.
	if _, err := os.Stat(cfg.Service.ConfigPath); err == nil {
		newPath := cfg.Service.ConfigPath + ".new"
		if err := copyFile(cfg.Service.ConfigPath, newPath, 0o644); err != nil {
			rollback.failed = true
			return fmt.Errorf("backup config: %w", err)
		}
		_, _ = fmt.Fprintf(stdout, "[WARN] Config already installed at %s; kept as-is (template: %s)\n",
			cfg.Service.ConfigPath, newPath)
	} else {
		if err := os.MkdirAll(filepath.Dir(cfg.Service.ConfigPath), 0o755); err != nil {
			rollback.failed = true
			return err
		}
		var cfgData []byte
		if opt.ConfigPath != "" && opt.ConfigPath != cfg.Service.ConfigPath {
			if _, err := os.Stat(opt.ConfigPath); err == nil {
				cfgData, err = os.ReadFile(opt.ConfigPath)
				if err != nil {
					rollback.failed = true
					return fmt.Errorf("read source config: %w", err)
				}
				_, _ = fmt.Fprintf(stdout, "[INFO] Installing config from %s -> %s\n", opt.ConfigPath, cfg.Service.ConfigPath)
			}
		}
		if cfgData == nil {
			var err error
			cfgData, err = renderConfigTemplate(cfg)
			if err != nil {
				rollback.failed = true
				return err
			}
		}
		if err := os.WriteFile(cfg.Service.ConfigPath, cfgData, 0o640); err != nil {
			rollback.failed = true
			return fmt.Errorf("write config: %w", err)
		}
		rollback.addRemove(cfg.Service.ConfigPath)
	}
	if err := chownTo(cfg.Service.ConfigPath, cfg.Service.User, cfg.Service.Group, 0o640); err != nil {
		_, _ = fmt.Fprintf(stdout, "[WARN] chown config failed: %v\n", err)
	}

	// 3. runtime dirs
	for _, dir := range []string{state.WorkDir, filepath.Join(state.WorkDir, "spool"), state.LogDir} {
		if dir == "" {
			continue
		}
		if err := os.MkdirAll(dir, 0o750); err != nil {
			rollback.failed = true
			return fmt.Errorf("create dir %s: %w", dir, err)
		}
		if err := chownTo(dir, state.User, state.Group, 0o750); err != nil {
			_, _ = fmt.Fprintf(stdout, "[WARN] chown %s failed: %v\n", dir, err)
		}
	}

	// 4. unit: back up existing
	if _, err := os.Stat(unitPath); err == nil {
		backup := fmt.Sprintf("%s.bak.%d", unitPath, time.Now().Unix())
		if err := copyFile(unitPath, backup, 0o644); err != nil {
			rollback.failed = true
			return err
		}
		rollback.addRestore(unitPath)
		rollback.addRemove(backup)
		_, _ = fmt.Fprintf(stdout, "[INFO] Existing unit backed up: %s\n", backup)
	} else {
		rollback.addRemove(unitPath)
	}
	if err := os.WriteFile(unitPath, unitData, 0o644); err != nil {
		rollback.failed = true
		return fmt.Errorf("write unit: %w", err)
	}

	// 5. state file
	if err := os.MkdirAll(filepath.Dir(stateFile), 0o755); err != nil {
		rollback.failed = true
		return err
	}
	stateData, _ := json.MarshalIndent(state, "", "  ")
	if err := os.WriteFile(stateFile, append(stateData, '\n'), 0o600); err != nil {
		rollback.failed = true
		return fmt.Errorf("write state file: %w", err)
	}
	rollback.addRemove(stateFile)

	// 6. systemctl daemon-reload
	if err := runSystemctl(stdout, "daemon-reload"); err != nil {
		rollback.failed = true
		return err
	}
	if !opt.NoEnable {
		if err := runSystemctl(stdout, "enable", state.UnitName); err != nil {
			rollback.failed = true
			return err
		}
	}
	if !opt.NoStart {
		if err := runSystemctl(stdout, "start", state.UnitName); err != nil {
			rollback.failed = true
			return err
		}
	}

	_, _ = fmt.Fprintln(stdout, "[INFO] Install completed.")
	_, _ = fmt.Fprintf(stdout, "[INFO] Binary: %s\n[INFO] Config: %s\n[INFO] Unit:   %s\n",
		state.BinaryPath, state.ConfigPath, unitPath)
	_, _ = fmt.Fprintf(stdout, "[INFO] Run as: %s\n", state.User)
	// Absolute path for the same secure_path reason as CheckRoot.
	_, _ = fmt.Fprintf(stdout, "[INFO] Next:   sudo -u %s %s check   (verify sudo permissions)\n",
		state.User, state.BinaryPath)
	return nil
}

// Uninstall stops/disables the service and removes installed files. Data
// (config, logs, spool) is kept unless Purge is true.
func Uninstall(opt Options, stdout io.Writer, purge bool) error {
	if err := CheckRoot(); err != nil {
		return err
	}
	state, err := readState()
	if err != nil {
		return err
	}
	if opt.User != "" && state.User != opt.User {
		return fmt.Errorf("installed user is %q, got -u %q; refusing to uninstall", state.User, opt.User)
	}
	unitPath := filepath.Join("/etc/systemd/system", state.UnitName)

	_ = runSystemctl(stdout, "stop", state.UnitName)
	_ = runSystemctl(stdout, "disable", state.UnitName)
	if err := os.Remove(unitPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove unit: %w", err)
	}
	if err := runSystemctl(stdout, "daemon-reload"); err != nil {
		return err
	}
	_ = os.Remove(stateFile)

	if purge {
		for _, p := range []string{state.BinaryPath, state.ConfigPath} {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				_, _ = fmt.Fprintf(stdout, "[WARN] remove %s: %v\n", p, err)
			}
		}
		for _, dir := range []string{state.LogDir, state.WorkDir} {
			if dir != "" {
				if err := os.RemoveAll(dir); err != nil {
					_, _ = fmt.Fprintf(stdout, "[WARN] remove dir %s: %v\n", dir, err)
				}
			}
		}
		_, _ = fmt.Fprintln(stdout, "[INFO] Purged config, logs and spool.")
	} else {
		_, _ = fmt.Fprintln(stdout, "[INFO] Config, logs and spool kept. Use --purge to remove them.")
	}
	_, _ = fmt.Fprintln(stdout, "[INFO] Uninstall completed.")
	return nil
}

func readState() (*InstallState, error) {
	data, err := os.ReadFile(stateFile)
	if err != nil {
		return nil, fmt.Errorf("read install state: %w (is ismad installed?)", err)
	}
	var s InstallState
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("parse install state: %w", err)
	}
	return &s, nil
}

func validateSystemd() error {
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		if _, err2 := exec.LookPath("systemctl"); err2 != nil {
			return errors.New("systemd is not available on this host")
		}
	}
	return nil
}

func checkUser(user string, create bool) error {
	cmd := exec.Command("id", user)
	if cmd.Run() == nil {
		return nil
	}
	if !create {
		return fmt.Errorf("user %q does not exist; create it first, e.g.:\n  sudo useradd --system --home-dir /var/lib/ismad --shell /sbin/nologin %s", user, user)
	}
	cmd = exec.Command("useradd", "--system", "--home-dir", "/var/lib/ismad", "--shell", "/sbin/nologin", user)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("create user %q: %w (%s)", user, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func chownTo(path, user, group string, mode os.FileMode) error {
	args := []string{user}
	if group != "" {
		args[0] = user + ":" + group
	}
	cmd := exec.Command("chown", append(args, path)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("chown %s: %w (%s)", path, err, strings.TrimSpace(string(out)))
	}
	return os.Chmod(path, mode)
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func runSystemctl(w io.Writer, args ...string) error {
	cmd := exec.Command("systemctl", args...)
	out, err := cmd.CombinedOutput()
	if len(out) > 0 {
		_, _ = fmt.Fprintf(w, "[systemctl] %s\n", strings.TrimSpace(string(out)))
	}
	if err != nil {
		return fmt.Errorf("systemctl %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

type rollbackPlan struct {
	failed  bool
	actions []func()
}

func (r *rollbackPlan) addRestore(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		r.addRemove(path) // did not exist before install
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		return
	}
	mode := info.Mode()
	r.actions = append(r.actions, func() {
		_ = os.WriteFile(path, data, mode)
	})
}

func (r *rollbackPlan) addRemove(path string) {
	r.actions = append(r.actions, func() { _ = os.Remove(path) })
}

func (r *rollbackPlan) run(w io.Writer) {
	_, _ = fmt.Fprintln(w, "[ERROR] Install failed; rolling back...")
	for i := len(r.actions) - 1; i >= 0; i-- {
		r.actions[i]()
	}
	_ = runSystemctl(w, "daemon-reload")
}
