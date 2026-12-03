package svc

import (
	"fmt"
	"io"
	"strings"

	"ismad/internal/config"
)

// RenderSudoers prints a sudoers snippet for the given user. The program never
// writes /etc/sudoers.d itself: the operator reviews and installs it.
func RenderSudoers(cfg *config.Config, user string, w io.Writer) error {
	if user == "" {
		user = cfg.Service.User
	}
	if user == "" {
		return fmt.Errorf("user must be specified")
	}
	cmds := cfg.Collect.Commands
	lines := []string{
		"# ismad: read-only VERITAS/system status commands",
		"# Install with: sudo visudo -cf /etc/sudoers.d/ismad",
		fmt.Sprintf("%s ALL=(root) NOPASSWD: \\", user),
	}
	// Systemctl is deliberately absent: the runner invokes it directly
	// (list-units / is-active are world-readable), so granting it via sudo
	// would only widen the blast radius — `sudo systemctl stop <anything>` is
	// far more than this daemon needs.
	paths := []string{
		cmds.Hasys,
		cmds.Hagrp,
		cmds.Hastatus,
		cmds.Vxdg,
		cmds.Vradmin,
		cmds.Vxprint,
		cmds.Vxdisk,
		// Operator troubleshooting only, not used by any collector.
		cmds.Vxstat,
		cmds.Iotop,
	}
	clean := make([]string, 0, len(paths))
	seen := map[string]bool{}
	for _, p := range paths {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		clean = append(clean, p)
	}
	// Commands MUST be comma-separated. A bare backslash only continues the
	// line, so "cmd1 \ cmd2" parses as one command whose argument is "cmd2" —
	// sudo then matches neither, every NOPASSWD grant silently fails, and the
	// daemon reports UNKNOWN for everything (observed in production).
	for i, p := range clean {
		suffix := ", \\"
		if i == len(clean)-1 {
			suffix = ""
		}
		lines = append(lines, "    "+p+suffix)
	}
	_, err := io.WriteString(w, strings.Join(lines, "\n")+"\n")
	return err
}
