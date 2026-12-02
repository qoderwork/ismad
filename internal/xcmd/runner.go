// Package xcmd executes the read-only VERITAS/system commands through sudo.
//
// Every call has a hard timeout. On timeout the whole process group is killed
// so a forked sudo child cannot be left behind across detection cycles.
package xcmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"ismad/internal/config"
)

// Result is the outcome of one command invocation.
type Result struct {
	Command  string
	Args     []string
	Stdout   string
	Stderr   string
	ExitCode int
	Err      error
	Duration time.Duration
}

// TimedOut reports whether the command was killed by the timeout.
func (r Result) TimedOut() bool { return errors.Is(r.Err, context.DeadlineExceeded) }

// Runner builds and runs commands according to config. It is safe for
// concurrent use; all state is local to Run.
type Runner struct {
	cfg *config.Config
}

func New(cfg *config.Config) *Runner { return &Runner{cfg: cfg} }

// Veritas runs a configured VERITAS command through passwordless sudo:
//
//	sudo -n /opt/VRTS/bin/hasys -state
func (r *Runner) Veritas(ctx context.Context, key string, args ...string) (Result, error) {
	bin, err := commandPath(r.cfg, key)
	if err != nil {
		return Result{}, err
	}
	return r.run(ctx, bin, args...)
}

// Systemctl runs a systemctl subcommand WITHOUT sudo. The legacy script
// queries unit state as the plain service user (systemctl list-units /
// is-active are world-readable); sudoers on production hosts grants only the
// VERITAS commands, so wrapping systemctl in sudo would fail.
func (r *Runner) Systemctl(ctx context.Context, args ...string) (Result, error) {
	bin, err := commandPath(r.cfg, "systemctl")
	if err != nil {
		return Result{}, err
	}
	return r.runDirect(ctx, bin, args...)
}

// Raw runs an arbitrary binary directly (used by self-check probes).
func (r *Runner) Raw(ctx context.Context, bin string, args ...string) (Result, error) {
	return r.run(ctx, bin, args...)
}

func (r *Runner) run(ctx context.Context, bin string, args ...string) (Result, error) {
	sudo := r.cfg.Collect.Commands.Sudo
	argv := append([]string{bin}, args...)
	full := append([]string{sudo, "-n"}, argv...)
	return r.exec(ctx, sudo, argv, full)
}

// runDirect executes bin directly with no sudo wrapper.
func (r *Runner) runDirect(ctx context.Context, bin string, args ...string) (Result, error) {
	return r.exec(ctx, bin, args, append([]string{bin}, args...))
}

func (r *Runner) exec(ctx context.Context, command string, argv, full []string) (Result, error) {

	timeout := time.Duration(r.cfg.Collect.CommandTimeout)
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	c, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(c, full[0], full[1:]...)
	setProcessGroup(cmd)
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut

	start := time.Now()
	err := cmd.Run()
	res := Result{
		Command:  command,
		Args:     argv,
		Stdout:   out.String(),
		Stderr:   errOut.String(),
		ExitCode: 0,
		Err:      err,
		Duration: time.Since(start),
	}
	if err != nil {
		// Check the timeout FIRST: exec.CommandContext kills the child on
		// deadline, so cmd.Run returns an *exec.ExitError ("signal: killed").
		// Testing for ExitError first would silently classify a timeout as an
		// ordinary command failure and lose TimedOut().
		switch {
		case c.Err() == context.DeadlineExceeded:
			res.Err = context.DeadlineExceeded
			res.ExitCode = -1
			killProcessGroup(cmd)
		case errors.Is(err, context.Canceled):
			res.Err = context.Canceled
			res.ExitCode = -1
			killProcessGroup(cmd)
		default:
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				res.ExitCode = ee.ExitCode()
			} else {
				res.ExitCode = -1
			}
		}
	}
	return res, nil // errors are in Result.Err; runner itself does not fail
}

// commandPath resolves a configured command path by logical key.
func commandPath(c *config.Config, key string) (string, error) {
	var v string
	cmds := c.Collect.Commands
	switch key {
	case "hasys":
		v = cmds.Hasys
	case "hagrp":
		v = cmds.Hagrp
	case "hastatus":
		v = cmds.Hastatus
	case "vxdg":
		v = cmds.Vxdg
	case "vxdisk":
		v = cmds.Vxdisk
	case "vradmin":
		v = cmds.Vradmin
	case "vxprint":
		v = cmds.Vxprint
	case "systemctl":
		v = cmds.Systemctl
	default:
		return "", fmt.Errorf("unknown command key %q", key)
	}
	if strings.TrimSpace(v) == "" {
		return "", fmt.Errorf("command %q not configured", key)
	}
	return v, nil
}
