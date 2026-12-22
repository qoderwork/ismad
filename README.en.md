# ismad — InfoScale Monitor And Alarm Daemon

English | [简体中文](README.md)

Go rewrite of the InfoScale status reporter, replacing `report_infoscale_status.sh`
(cron + sudo + curl). Runs on RHEL as a non-root service account, invoking a
restricted set of read-only VERITAS commands through sudo and POSTing status to
NMS on a fixed interval.

## Design decisions (agreed with the requester)

| Item | Decision |
|---|---|
| Run identity | Non-root. Defaults to `ismad`; `install --user` overrides any user |
| Privilege | Explicit `sudo /usr/local/bin/ismad install/uninstall`; the program refuses when `geteuid()!=0` |
| sudoers | Program **never writes** it; `ismad sudoers --user <u>` only prints a snippet for review |
| Hot reload | fsnotify + SIGHUP, `atomic.Pointer` immutable snapshot, invalid config keeps the old snapshot |
| History | `push.spool.enabled` defaults to false (latest only); when on, daily JSONL with retention/max_bytes/replay_rate. **Queued state is replayed as soon as the NMS is reachable again**, no restart needed |
| Logging | zap + go-infra/logrotate behind `internal/logx`; level and rotation reload live. Rotated archives are named `ismad-YYYYMMDD-HHMMSS.log` (e.g. `ismad-20261222-095455.log`, plus `.gz` when compressed). `log.console` mirrors records to stderr (journald → `/var/log/messages`), defaults to true — set false to keep the file sink only |
| Retry | Exponential backoff with **symmetric** jitter `base*(1±jitter)`, clamped to [0, max] |
| Concurrency | Fixed worker pool; each collector recovers independently, one panic cannot sink the rest |
| Crash safety | Single-instance flock, timeout kills the process group, serial ticker prevents overlap, graceful SIGTERM, optional systemd watchdog |

## Compatibility contract (do not change casually)

1. **Payload fields**: `{"hostname","componentName","status","detail"}` — byte-for-byte compatible with the old script (camelCase).
2. **Status values pass through verbatim**: `active`/`failed`/`not_found`/`RUNNING`/`consistent, up-to-date` are never normalized; NMS alert rules depend on them.
3. **VVR is the only local decision**: KB threshold plus SRL% threshold, emitting `consistent, behind (SRL: ...)` exactly as the old script did.
4. **Absolute command paths**: the sudoers whitelist must line up with `collect.commands.*`. Besides the commands collectors actually invoke, the generated snippet also grants `vxstat` and `iotop` for **operator troubleshooting** — the daemon never calls them and they are not part of `ismad check`'s required paths, so a missing tool does not affect operation.

## Build and quality gates

```bash
make ci             # one shot: fmt → vet → lint → docs → deps → vuln → licenses → test-race → cover-check → build
make linux          # build/ismad-linux-amd64 (static, CGO_ENABLED=0)
make linux-arm64    # build/ismad-linux-arm64
make vuln           # govulncheck call-chain vulnerability scan
make licenses       # dependency license compliance (blocks GPL/AGPL) + inventory
make sbom           # CycloneDX SBOM (delivery artifact)
make cover          # coverage report + HTML entry point
make package        # GoReleaser snapshot: dist/*.tar.gz + *.rpm + checksums.txt (no publish)
make release        # GoReleaser publish (creates the GitHub Release; needs GITHUB_TOKEN)
make deploy HOST=root@192.168.1.110 [CONFIG=...] [CHECKSUM=dist/checksums.txt]
make help           # list all targets
```

**Release and deploy**: a `v*` tag triggers `.github/workflows/release.yml`: `goreleaser check` → `make ci` → snapshot pre-flight (`verify-build.sh` asserts static/stripped/version injection) → GoReleaser publish. The GitHub Release carries linux/amd64 and linux/arm64 `tar.gz` archives (binary + both READMEs + sample config), two `rpm` packages (distribution carrier: binary only; `ismad install` still owns unit/config state), plus `checksums.txt` (`release.disable: false`); re-runs replace same-named assets, so publishing is idempotent. Tag updates (force push) emit no push event — re-run via `workflow_dispatch` with the tag.

Deploy with `make deploy` (backed by `scripts/deploy.py`, needs python3 + paramiko locally):

```bash
make deploy HOST=root@192.168.1.110
make deploy HOSTS_FILE=scripts/hosts.txt     # see scripts/hosts.txt.example
make deploy HOST=root@192.168.1.110 CONFIG=configs/ismad.yaml ALLOW_PUSH_FAILURE=1
```

It is idempotent: computes sha256 before upload, re-verifies on the host, pre-flights the config with the **staged** binary, atomically replaces after backup, waits for a cycle asserting `failed: 0`, and writes `/etc/ismad/deployed.version`. Identical version + checksum means skip. Failures roll back automatically (`-o nms -g nms` preserves config ownership). `ALLOW_PUSH_FAILURE=1` is for a temporarily unreachable NMS when only collection needs verifying.

Gate details:

| Target | Content |
|---|---|
| `fmt` | `gofmt -l` must be empty |
| `vet` | `go vet ./...` |
| `lint` | golangci-lint **v2.15.0** (v2.12.x panics on Go 1.27 buildir) with depguard enforcing package layering |
| `docs` | zh/en README structure parity (heading levels, code blocks, tables) plus relative-link validity |
| `deps` | `go mod tidy` must be idempotent (running it changes nothing) |
| `vuln` | govulncheck v1.10.0; **requires Go ≥ 1.27.5** — below that the scan is skipped with a warning (the CVEs are in the standard library, not fixable in code) |
| `licenses` | go-licenses validates every dependency and blocks GPL/AGPL/SSPL-style copyleft; emits a CSV inventory |
| `test-race` | `go test -race`; Windows dev boxes need `CGO_CFLAGS="-O2 -g" CGO_LDFLAGS="-lsynchronization"` (baked into the Makefile) |
| `cover-check` | Total coverage must stay at or above **45%** (`scripts/coverage-gate.sh`, currently 51.4%) |
| `build` | Static binary with `-trimpath -s -w` and injected version/commit/buildDate |

CI lives in `.github/workflows/ci.yml` with ten jobs: **fmt / vet** (each its own job so a formatting or type error is visible in the checks list rather than buried in test output) / test (race+deps) / vuln / fuzz / coverage / lint / docs / licenses+sbom / build (amd64+arm64, including `verify-build.sh` to assert static linking, stripped symbols and injected metadata).

### Toolchain requirement

**Go 1.27.5 or newer.** The 2026-12-08 Go security advisory left four CVEs in
the 1.27.4 and earlier standard library — a `encoding/json` decode DoS
(GO-2026-7038) and three in `net/http` (GO-2026-7049/7051/7052). govulncheck
reports all four, and they can only be cleared by upgrading the toolchain, not
by changing code.

The requirement is encoded as `go 1.27.5` in go.mod (not `go 1.27`): the former
makes an older toolchain refuse to build, while the latter would still admit
1.27.0–1.27.4, which carry the unfixed CVEs. CI pins `GO_VERSION: 1.27.5`.

**Problems that never reproduce on Windows** (signal implementation, goroutine
teardown timing and file-handle semantics all differ from Linux):
`make verify-linux` runs the full suite inside a `golang:1.27.5` container.
The container runs as **uid 1000, not root**, so it also catches tests that
write to system paths like `/var/log` or `/var/lib` — on Windows those become
`C://var//log` (creatable by an administrator) and as root they succeed, so the
permission error only shows up under a normal CI user. Requires docker.

The test suite covers: unit tests, `-race` data-race detection, **goleak
goroutine-leak detection** (`TestMain` in daemon/config/push/collector),
**fuzzing** (`FuzzVVRJudge` / `FuzzCollectorsPipe` against the VERITAS text
output parsers), **end-to-end contract tests** (fake NMS + real Pusher,
asserting the payload keys match the compatibility contract byte for byte) and
**lifecycle tests** (immediate first cycle, clean SIGTERM shutdown, lock
release, panic isolation).

`.golangci.yml` pins the enabled linter set explicitly so a new release's
default rules cannot turn yesterday's green build red. Seven gosec rules
(G204/G304/G301/G302/G306/G404/G702) are excluded by design: this daemon's
whole job is executing operator-configured absolute paths and copying files to
fixed destinations, so those findings are noise rather than signal. The
rationale is recorded in the config comments.

## Install (RHEL, verified flow)

**Prerequisite**: the staging directory needs only two files — the `ismad`
binary and an edited `ismad.yaml` (URL / user adjusted per environment).
**No** manual directory creation or file copying: `ismad install` does it all.

```bash
cd /path/to/staging        # e.g. /tmp/ismad-stage containing ismad + ismad.yaml

# 1) sudoers — the only step needing human review (the program never writes it)
#     Print the snippet with ismad sudoers and check every path against this host
ismad sudoers --user nms > /tmp/ismad-sudoers
sudo visudo -cf /tmp/ismad-sudoers && sudo install -m 440 /tmp/ismad-sudoers /etc/sudoers.d/ismad

# 2) One-shot install: binary + config + dirs + unit + daemon-reload + enable + start
sudo ./ismad install --config ./ismad.yaml --user nms

# 3) Verify
sudo systemctl status ismad
sudo -u nms ./ismad check --config /etc/ismad/ismad.yaml
```

Notes:

- `--config` is the **source** file (the yaml in staging), not the install
  target. install copies it to `service.config_path` (default
  `/etc/ismad/ismad.yaml`) and then points the unit at the target path.
  **Never `cp` it to `/etc/ismad/` yourself** — when the target already exists
  install keeps the old file and only writes `.new`, so your edits would be
  silently ignored.
- `--source-dir` may be omitted: without it the binary source is
  `os.Executable()`, i.e. the staging binary you are running. Specify it only
  when the binary comes from somewhere else.
- If sudo cannot find `ismad` (`secure_path` lacks `/usr/local/bin`), use an
  absolute path or `./ismad`.

What `install` does end to end: root check → user existence check → copy
binary (skipped when source equals target) → install config (existing target
kept, `.new` written) → create runtime dirs → write unit (existing backed up as
`.bak.<ts>`) → write `/etc/ismad/installed.json` → `daemon-reload` → `enable`
→ `start`. Any failure triggers an automatic rollback.

### Uninstall and upgrade

```bash
sudo /usr/local/bin/ismad uninstall            # stop, remove unit/state; keep config/log/spool
sudo /usr/local/bin/ismad uninstall --purge    # also remove config/log/spool
```

Upgrading the binary **cannot** `cp` over a running file (RHEL returns
`Text file busy`). Two options:

```bash
# A. stop -> replace -> start
sudo systemctl stop ismad
sudo cp new-ismad /usr/local/bin/ismad && sudo chmod 755 /usr/local/bin/ismad
sudo systemctl start ismad

# B. re-run install from a new staging directory (--source-dir points at the new build)
sudo /path/to/new/ismad install --config /path/to/new/ismad.yaml --user nms --source-dir /path/to/new
```

Changing configuration needs **no** reinstall or restart — editing
`/etc/ismad/ismad.yaml` triggers a hot reload.

## Day-to-day operations

```bash
sudo systemctl status ismad
sudo tail -f /var/log/ismad/ismad.log        # also forwarded to journald
ismad once --config /etc/ismad/ismad.yaml --json          # one cycle as the daemon user, no push
ismad validate-config --config /etc/ismad/ismad.yaml
sudo systemctl kill -s HUP ismad             # force a reload (no ExecReload in the unit, so systemctl reload is not available)
```

Hot reload needs **no command at all**: saving the config file is enough —
fsnotify detects it (150 ms debounce) and reloads. The SIGHUP shown above is
only a manual fallback.

### systemd watchdog

With `watchdog.enabled: true` the daemon reports liveness to systemd via
sd_notify. It catches the class of failure `Restart=always` cannot see: the
process is alive but the collection loop is wedged.

The heartbeat is driven by **each completed cycle**, not an independent timer —
so a collection stuck in `sudo` never pings and systemd restarts the unit.
`WatchdogSec` is generated as `general.interval × 3` at install time, tolerating
two consecutive slow or failed cycles.

**Both directions need a unit regeneration, not just a config edit** —
`WatchdogSec` lives in the unit file and only `ismad install` writes it.

| Change | Restart only | Correct procedure |
|---|---|---|
| `false → true` | No effect (unit has no `WatchdogSec`; logged and disabled) | `ismad install` + `daemon-reload` + `restart` |
| `true → false` | **Dangerous**: the unit still has `WatchdogSec` but the daemon stops pinging, so systemd kills it with `Watchdog timeout` and `Restart=always` turns that into a restart loop | Also needs `ismad install` to drop `WatchdogSec` |

For the second row the daemon has a **lifeline**: if the unit demands a heartbeat
while the config says disabled, it keeps pinging (service stays up) and logs a
warning telling the operator to reinstall the unit — so a config that is out of
sync cannot take the host into a restart loop. Measured on RHEL 9.8: a
`Type=simple` unit with `WatchdogSec=5` and no pings is killed within seconds.

Separately, if a hot-reloaded `general.interval` grows so that
`2 × interval > WatchdogSec`, the log warns and the service will be restarted
repeatedly until the unit is reinstalled.

### Environment notes (measured pitfalls)

| Item | Note |
|---|---|
| systemctl | **Never through sudo**. The legacy script queried `systemctl list-units/is-active` as a plain user; production sudoers usually grants only the VERITAS commands, so `sudo -n systemctl` fails |
| sudoers audit log | In `sudo[pid]: nms : USER=root : COMMAND=...`, `nms` is the requester and `USER=root` the privilege target — this is normal |
| `sudo ismad` not found | `sudo ismad ...` fails with `command not found`: sudo resolves the command through `secure_path` (`/sbin:/bin:/usr/sbin:/usr/bin`), which **excludes `/usr/local/bin`**, and `-u` changes only the identity, not the lookup path. Always use the absolute path: `sudo /usr/local/bin/ismad ...` |
| Command paths | `vradmin printrvg` prints `RvgName: xxx` (with a colon), so parsing must accept it; `hasys`/`hagrp` are symlinks, so `/opt/VRTS/bin/*` is fine in sudoers |
| NMS address | The sample uses `nms.harman.global.mgmt`; the measured environment uses `nms.harman.com` — verify before deploying |
| Coexisting with cron | Keeping the legacy cron means double pushes; confirm NMS tolerates that |

## Log content

`push.log_payload: true` by default, matching the old shell script, printing
each payload and its outcome every cycle:

```
========== Infoscale status report start ==========
VVR replication status {"basis":"Logging behind 44KB (≤ 1073741824KB threshold) and SRL usage 0% (≤ 1% threshold)","data_status":"consistent, behind","result":"consistent, up-to-date"}
Sending payload: {"hostname":"nms1","componentName":"xprtld","status":"active"}
Send success    {"basis":"http_code=200","component":"xprtld"}
...
cycle completed {"collected":19,"sent":19,"failed":0,"elapsed":0.69}
========== Infoscale status report end ==========
```

Only two semantics from the shell log are preserved — **cycle start/end
markers** (everything between them is one cycle) and the **VVR judgement
basis** (the only locally decided item; thresholds, raw values and Data status
are needed for triage). Per-collector progress lines such as
`Service xprtld status` are deliberately not reproduced: the payload already
carries the status, so repeating it adds noise.

Volume is roughly 19×2+4 lines per cycle; set `push.log_payload: false` to keep
only the summary, the VVR judgement and failures.

Hot-reload coverage (all verified):

- `general.interval` — the next tick calls `ticker.Reset()`
- `log.level` / `log.console` / `log.file.*` — level and rotation apply immediately
- `nms.url` / `push.retry.*` — the Pusher reads the current snapshot on every send, no rebuild
- `push.spool.*` — spool settings update live; flipping false to true at runtime creates the directory

Not covered: TLS certificate file changes rebuild the client on the next send
(the connection pool is dropped once); `watchdog` and `service.*` are part of
the unit definition, so they need `sudo /usr/local/bin/ismad install` to regenerate the unit
followed by `systemctl daemon-reload`.

## Collector reference

| collector | Command | Note |
|---|---|---|
| services | `systemctl list-units` + `is-active` | xprtld / vras-vradmind / vxrsyncd |
| node_state | `hasys -state` | local node state |
| service_groups | `hagrp -state` | nms-sg / rvg-sg / vvrnetwork-sg |
| vvr | `vxdg list` → `vradmin printrvg` → `repstatus` | the only local threshold decision |
| disks | `vxdisk -o alldgs list` | pattern match plus local-ownership filter |
| volumes | `vxprint -g nmsdg -vtf -u h` | KSTATE_STATE |
| ha_summary | `hastatus -sum` | section N only by default (remote cluster); A/B/M/O/P configurable |

## Directory layout

```
cmd/ismad/           CLI entry point
internal/config/     config schema, validation, hot-reload Store (fsnotify + SIGHUP)
internal/logx/       zap wrapper + rotation
internal/xcmd/       sudo command execution, timeout, process-group kill
internal/collector/  7 collectors + concurrency-safe registry
internal/push/       HTTP POST, retry, symmetric jitter, TLS
internal/spool/      on-disk history (daily JSONL, retention, rate-limited replay)
internal/daemon/     scheduling, single-instance lock, graceful shutdown, watchdog
internal/svc/        install/uninstall/unit/sudoers
internal/selfcheck/  check subcommand
configs/ismad.yaml   annotated sample config
```
