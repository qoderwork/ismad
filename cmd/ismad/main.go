// ismad - InfoScale Monitor And Alarm Daemon.
//
// A Go replacement for report_infoscale_status.sh: periodic read-only status
// collection from VERITAS cluster/storage tooling, pushed to NMS.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"runtime"

	"ismad/internal/config"
	"ismad/internal/daemon"
	"ismad/internal/logx"
	"ismad/internal/selfcheck"
	"ismad/internal/svc"
)

// Build metadata. Overridden at link time:
//
//	go build -ldflags "-X main.version=1.2.3 -X main.commit=abc1234 -X main.buildDate=2026-12-03T10:00:00Z"
//
// Defaults keep `go run` and untagged builds working. version 子命令输出全部
// 三项，运维据此确认"这个二进制是哪个提交、什么时候编的"。
var (
	version   = "dev"
	commit    = "none"
	buildDate = "unknown"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	args := os.Args[2:]
	var err error
	switch cmd {
	case "run":
		err = cmdRun(args)
	case "once":
		err = cmdOnce(args)
	case "check":
		err = cmdCheck(args)
	case "install":
		err = cmdInstall(args)
	case "uninstall":
		err = cmdUninstall(args)
	case "sudoers":
		err = cmdSudoers(args)
	case "validate-config":
		err = cmdValidate(args)
	case "version":
		// Keep the first line machine-parsable (make/CI greps it), with
		// build provenance on subsequent lines for humans.
		fmt.Printf("ismad %s (%s/%s)\n", version, runtime.GOOS, runtime.GOARCH)
		fmt.Printf("commit:     %s\n", commit)
		fmt.Printf("build date: %s\n", buildDate)
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", cmd)
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Print(`ismad - InfoScale Monitor And Alarm Daemon

Usage:
  ismad run       [--config PATH]              Run as daemon (systemd service)
  ismad once      [--config PATH] [--json]     Run one detection cycle and print
  ismad check     [--config PATH]              Verify sudo/network environment
  ismad sudoers   [--config PATH] [--user U]   Print sudoers snippet (do not write)
  ismad validate-config [--config PATH]        Validate config and exit
  ismad install   [--config PATH] [options]    Install systemd service (root)
  ismad uninstall [--purge] [--user U]         Uninstall systemd service (root)
  ismad version                                Print version
  ismad help                                   This help

Install options:
  --user USER        Run daemon as USER (default: ismad)
  --group GROUP      Run daemon with GROUP (default: user's primary group)
  --source-dir DIR   Source directory of the ismad binary (optional;
                     defaults to the running executable's directory)
  --no-start         Do not start the service after install
  --no-enable        Do not enable the service at boot
  --create-user      Create the service user if missing (default: error)

Notes:
  --config is the SOURCE config file; install copies it to service.config_path
  (default /etc/ismad/ismad.yaml). Do NOT pre-copy it to /etc/ismad/ yourself:
  an existing target is kept as-is and a .new template is written instead.
`)
}

func defaultConfigPath() string {
	if v := os.Getenv("ISMAD_CONFIG"); v != "" {
		return v
	}
	return "/etc/ismad/ismad.yaml"
}

// newFlags creates a FlagSet with --config.
func newFlags(name string) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	cfg := fs.String("config", defaultConfigPath(), "configuration file path")
	return fs, cfg
}

func loadConfig(path string) (*config.Config, error) {
	cfg, err := config.LoadFile(path)
	if err != nil {
		return nil, err
	}
	return cfg, nil
}

func newStoreAndLog(path string) (*config.Store, *logx.Logger, error) {
	cfg, err := loadConfig(path)
	if err != nil {
		return nil, nil, err
	}
	logger, err := logx.New(cfg)
	if err != nil {
		return nil, nil, err
	}
	return config.NewStore(path, cfg), logger, nil
}

func cmdRun(args []string) error {
	fs, path := newFlags("run")
	if err := fs.Parse(args); err != nil {
		return err
	}
	store, logger, err := newStoreAndLog(*path)
	if err != nil {
		return err
	}
	defer logger.Sync()
	return daemon.New(store, logger).Run(context.Background())
}

func cmdOnce(args []string) error {
	fs, path := newFlags("once")
	asJSON := fs.Bool("json", false, "output reports as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	store, logger, err := newStoreAndLog(*path)
	if err != nil {
		return err
	}
	defer logger.Sync()
	reports, err := daemon.New(store, logger).CycleOnce(context.Background())
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(reports)
	}
	for _, r := range reports {
		fmt.Printf("%s | %s | %s", r.Hostname, r.ComponentName, r.Status)
		if r.Detail != "" {
			fmt.Printf(" | %s", r.Detail)
		}
		fmt.Println()
	}
	return nil
}

func cmdCheck(args []string) error {
	fs, path := newFlags("check")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := loadConfig(*path)
	if err != nil {
		return err
	}
	if !selfcheck.Run(context.Background(), cfg, os.Stdout) {
		return fmt.Errorf("self-check failed")
	}
	return nil
}

func cmdInstall(args []string) error {
	fs, path := newFlags("install")
	user := fs.String("user", "", "service user")
	group := fs.String("group", "", "service group")
	sourceDir := fs.String("source-dir", "", "directory containing ismad binary")
	noStart := fs.Bool("no-start", false, "do not start service")
	noEnable := fs.Bool("no-enable", false, "do not enable service")
	createUser := fs.Bool("create-user", false, "create service user if missing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := loadConfig(*path)
	if err != nil {
		return err
	}
	// Source config must be readable before install; if missing, fall back to
	// defaults so a fresh host can still install. Note: --config is the SOURCE
	// file; the installed config always lives at cfg.Service.ConfigPath
	// (default /etc/ismad/ismad.yaml). Mixing the two would make the systemd
	// unit point at a staging path such as /tmp that later gets cleaned.
	if _, statErr := os.Stat(*path); statErr != nil {
		cfg = config.Default()
		if *user != "" {
			cfg.Service.User = *user
		}
	}
	return svc.Install(cfg, svc.Options{
		User:       *user,
		Group:      *group,
		ConfigPath: *path, // source only
		BaseDir:    *sourceDir,
		NoStart:    *noStart,
		NoEnable:   *noEnable,
		CreateUser: *createUser,
	}, os.Stdout)
}

func cmdUninstall(args []string) error {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	purge := fs.Bool("purge", false, "remove config, logs and spool")
	user := fs.String("user", "", "expected service user (safety check)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return svc.Uninstall(svc.Options{User: *user}, os.Stdout, *purge)
}

func cmdSudoers(args []string) error {
	fs, path := newFlags("sudoers")
	user := fs.String("user", "", "user to grant (default: config service.user)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := loadConfig(*path)
	if err != nil {
		return err
	}
	return svc.RenderSudoers(cfg, *user, os.Stdout)
}

func cmdValidate(args []string) error {
	fs, path := newFlags("validate-config")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := loadConfig(*path)
	if err != nil {
		return err
	}
	fmt.Printf("config OK: %s (interval=%s, user=%s, push=%t, spool=%t)\n",
		*path, cfg.General.Interval.String(), cfg.Service.User, cfg.Push.Enabled, cfg.Push.Spool.Enabled)
	return nil
}
