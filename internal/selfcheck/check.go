// Package selfcheck implements `ismad check`: verify the runtime environment
// without modifying anything. It is intended to be run as the daemon user:
//
//	sudo -u ismad /usr/local/bin/ismad check --config /etc/ismad/ismad.yaml
package selfcheck

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"ismad/internal/config"
	"ismad/internal/xcmd"
)

type item struct {
	name   string
	ok     bool
	detail string
}

// Run performs all checks and returns true only when every item passes.
func Run(ctx context.Context, cfg *config.Config, w io.Writer) bool {
	items := []item{checkUser(), checkBinaryPaths(cfg), checkSudo(cfg, ctx), checkNetwork(ctx, cfg)}
	allOK := true
	_, _ = fmt.Fprintf(w, "ismad self-check (run as daemon user: %s)\n", currentUser())
	for _, it := range items {
		mark := "OK  "
		if !it.ok {
			mark = "FAIL"
			allOK = false
		}
		_, _ = fmt.Fprintf(w, "  [%s] %-24s %s\n", mark, it.name, it.detail)
	}
	if allOK {
		_, _ = fmt.Fprintln(w, "All checks passed.")
	} else {
		_, _ = fmt.Fprintln(w, "Some checks failed. Fix the FAIL items before starting ismad.")
	}
	return allOK
}

func currentUser() string {
	if u := os.Getenv("SUDO_USER"); u != "" {
		return u
	}
	return os.Getenv("USER")
}

func checkUser() item {
	uid := os.Geteuid()
	if uid == 0 {
		return item{name: "run_as_non_root", ok: false, detail: "running as root; daemon should run as service user"}
	}
	return item{name: "run_as_non_root", ok: true, detail: fmt.Sprintf("uid=%d", uid)}
}

func checkBinaryPaths(cfg *config.Config) item {
	paths := []string{
		cfg.Collect.Commands.Sudo,
		cfg.Collect.Commands.Hasys,
		cfg.Collect.Commands.Hagrp,
		cfg.Collect.Commands.Hastatus,
		cfg.Collect.Commands.Vxdg,
		cfg.Collect.Commands.Vxdisk,
		cfg.Collect.Commands.Vradmin,
		cfg.Collect.Commands.Vxprint,
		cfg.Collect.Commands.Systemctl,
	}
	var missing []string
	for _, p := range paths {
		if p == "" {
			continue
		}
		if _, err := os.Stat(p); err != nil {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		return item{name: "binary_paths", ok: false, detail: "missing: " + strings.Join(missing, ", ")}
	}
	return item{name: "binary_paths", ok: true, detail: "all configured paths exist"}
}

func checkSudo(cfg *config.Config, ctx context.Context) item {
	runner := xcmd.New(cfg)
	bin := cfg.Collect.Commands.Hasys
	res, err := runner.Raw(ctx, bin, "-state")
	if err != nil {
		return item{name: "sudo_nopasswd", ok: false, detail: "probe error: " + err.Error()}
	}
	combined := res.Stderr + " " + res.Stdout
	lower := strings.ToLower(combined)
	blocked := []string{
		"a password is required",
		"not in the sudoers file",
		"sorry, user",
		"sudo: ",
	}
	for _, needle := range blocked {
		if strings.Contains(lower, needle) {
			return item{name: "sudo_nopasswd", ok: false,
				detail: fmt.Sprintf("hasys probe refused: %s", strings.TrimSpace(combined))}
		}
	}
	return item{name: "sudo_nopasswd", ok: true, detail: "hasys probe accepted"}
}

func checkNetwork(ctx context.Context, cfg *config.Config) item {
	if !cfg.Push.Enabled {
		return item{name: "nms_reachable", ok: true, detail: "push disabled"}
	}
	client := &http.Client{
		Timeout: time.Duration(cfg.NMS.Timeout),
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: cfg.NMS.TLS.InsecureSkipVerify, //nolint:gosec
			},
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, cfg.NMS.URL, nil)
	if err != nil {
		return item{name: "nms_reachable", ok: false, detail: err.Error()}
	}
	resp, err := client.Do(req)
	if err != nil {
		return item{name: "nms_reachable", ok: false, detail: "transport: " + err.Error()}
	}
	defer func() { _ = resp.Body.Close() }()
	return item{name: "nms_reachable", ok: true, detail: fmt.Sprintf("http_code=%d", resp.StatusCode)}
}
