# ismad — InfoScale Monitor And Alarm Daemon

[English](README.en.md) | 简体中文

Go 重写版 InfoScale 状态采集上报程序，替代 `report_infoscale_status.sh`（cron + sudo + curl）。
运行在 RHEL，以非 root 服务账号通过受限 sudo 调用 Veritas 只读命令，周期性把状态 POST 到 NMS。

## 设计决策（已与需求方确认）

| 项 | 决定 |
|---|---|
| 运行身份 | 非 root。默认 `ismad`，`install --user` 可覆盖任意用户 |
| 提权 | 显式 `sudo /usr/local/bin/ismad install/uninstall`；程序检测 `geteuid()!=0` 直接拒绝 |
| sudoers | 程序**不写**；`ismad sudoers --user <u>` 只打印片段，运维自行审核安装 |
| 配置热重载 | fsnotify + SIGHUP 双通道，`atomic.Pointer` 不可变快照，校验失败保留旧配置 |
| 历史保留 | `push.spool.enabled` 默认 false（只推最新）；开启后按天 JSONL，支持 retention/max_bytes/replay_rate。**推送恢复时会自动补发**最新状态，无需重启 |
| 日志 | zap + go-infra/logrotate，`internal/logx` 包一层；级别与轮转参数热重载。轮转归档命名为 `ismad-YYYYMMDD-HHMMSS.log`（如 `ismad-20261222-095455.log`，压缩后加 `.gz`）。`log.console` 控制是否同时写 stderr（进 journald → `/var/log/messages`），默认 true，设为 false 只留文件 |
| 推送重试 | 指数退避 + **对称**抖动 `base*(1±jitter)`，clamp 到 [0, max]，避免上限惊群 |
| 并发 | 固定 worker pool；每个 collector 独立 recover，单路 panic 不影响全局 |
| 崩溃兜底 | 单实例 flock、命令超时杀进程组、ticker 串行 cycle 防重叠、SIGTERM 优雅退出、可选 systemd watchdog |

## 兼容契约（不可随意改动）

1. **Payload 字段**：`{"hostname","componentName","status","detail"}` —— 与旧脚本逐字一致（camelCase）。
2. **status 值原样透传**：`active`/`failed`/`not_found`/`RUNNING`/`consistent, up-to-date` 等字符串不做规范化，NMS 侧告警规则依赖它们。
3. **VVR 是唯一本地判定项**：KB 阈值 + SRL% 双阈值，输出 `consistent, behind (SRL: ...)` 格式与旧脚本一致。
4. **命令绝对路径**：sudoers 白名单必须与配置中 `collect.commands.*` 对齐。生成的白名单除 collector 实际调用的命令外，还包含 `vxstat`/`iotop` 两个**运维排障用**命令（daemon 不调用，也不参与 `ismad check` 的必需路径校验，缺少不影响运行）。

## 构建与质量门禁

```bash
make ci             # 一键全过：fmt → vet → lint → docs → deps → vuln → licenses → test-race → cover-check → build
make linux          # build/ismad-linux-amd64（静态，CGO_ENABLED=0）
make linux-arm64    # build/ismad-linux-arm64
make vuln           # govulncheck 调用链级漏洞扫描
make licenses       # 依赖许可证合规（拦截 GPL/AGPL）+ 第三方组件清单
make sbom           # 生成 CycloneDX SBOM（交付物）
make cover          # 覆盖率报告 + HTML 入口
make package        # GoReleaser 快照：dist/*.tar.gz + *.rpm + checksums.txt（不发布）
make release        # GoReleaser 正式发布（创建 GitHub Release，需 GITHUB_TOKEN）
make deploy HOST=root@192.168.1.110 [CONFIG=...] [CHECKSUM=dist/checksums.txt]
make help           # 列出所有目标
```

**发布与部署**：tag `v*` 触发 `.github/workflows/release.yml`：`goreleaser check` → `make ci` → snapshot 预检（`verify-build.sh` 校验静态、去符号、版本注入）→ GoReleaser 发布。Release 资产为 linux/amd64、linux/arm64 两个 `tar.gz`（含二进制 + 中英 README + 样例配置）、两个 `rpm`（分发载体：仅携带二进制，unit/config 等安装状态仍归 `ismad install`）和 `checksums.txt`，挂在 GitHub Release 上（`release.disable: false`）；重复发布会自动替换同名资产，幂等。tag 更新（force push）不触发 push 事件，用 `workflow_dispatch` 指定 tag 重跑。

部署用 `make deploy`（底层 `scripts/deploy.py`，需本机 python3 + paramiko）：

```bash
make deploy HOST=root@192.168.1.110
make deploy HOSTS_FILE=scripts/hosts.txt     # 见 scripts/hosts.txt.example
make deploy HOST=root@192.168.1.110 CONFIG=configs/ismad.yaml ALLOW_PUSH_FAILURE=1
```

它是幂等的：上传前算 sha256、目标机二次校验、用**新二进制**预检配置、备份后原子替换、等一轮 cycle 断言 `failed: 0`、写 `/etc/ismad/deployed.version`；版本+校验和都相同则跳过。异常自动回滚（`-o nms -g nms` 保留配置属主）。`ALLOW_PUSH_FAILURE=1` 用于 NMS 暂时不可达、只验证采集本身的场景。

各门禁说明：

| 目标 | 内容 |
|---|---|
| `fmt` | `gofmt -l` 必须为空 |
| `vet` | `go vet ./...` |
| `lint` | golangci-lint **v2.15.0**（v2.12.x 在 Go 1.27 上 buildir panic），启用 depguard 守住包分层 |
| `docs` | 中英 README 结构对齐（标题层级、代码块、表格数）+ 相对链接有效性 |
| `deps` | `go mod tidy` 必须是幂等的（跑一遍不改变 go.mod/go.sum） |
| `vuln` | govulncheck v1.10.0；**要求 Go ≥ 1.27.5**，低于该版本会跳过并告警（漏洞在标准库里，改代码解决不了） |
| `licenses` | go-licenses 检查所有依赖，拦截 GPL/AGPL/SSPL 等传染性协议，输出 CSV 清单 |
| `test-race` | `go test -race`；Windows 开发机需 `CGO_CFLAGS="-O2 -g" CGO_LDFLAGS="-lsynchronization"`（Makefile 已内置） |
| `cover-check` | 总覆盖率不得低于 **45%**（`scripts/coverage-gate.sh`，当前 51.4%） |
| `build` | 静态二进制，`-trimpath -s -w` 并注入 version/commit/buildDate |

CI 见 `.github/workflows/ci.yml`，共十个 job：**fmt / vet**（独立成 job，格式或类型错误在检查列表里一眼可见，不必翻测试日志）/ test（race+deps）/ vuln / fuzz / coverage / lint / docs / licenses+sbom / build（amd64+arm64，含 `verify-build.sh` 校验静态链接、符号剥离与版本注入）。

### 工具链要求

**Go 1.27.5 或更高**。2026-12-08 的 Go 安全公告在 1.27.4 及更早版本的标准库里留下了 4 项 CVE——`encoding/json` 的解码 DoS（GO-2026-7038）与 `net/http` 的三项（GO-2026-7049/7051/7052），govulncheck 会全部报出来，而且只能靠升级工具链消除，不是改代码能解决的。

这个约束写进了 `go.mod` 的 `go 1.27.5`（不是 `go 1.27`）：前者会让旧工具链直接拒绝构建，后者会放过 1.27.0~1.27.4 这些仍带漏洞的版本。CI 固定 `GO_VERSION: 1.27.5`。

**Windows 开发机上无法复现的问题**（信号实现、goroutine 退出时序、文件句柄语义都与 Linux 不同）：`make verify-linux` 会在 `golang:1.27.5` 容器里跑完整测试套件。容器**以 uid 1000 非 root 运行**，因此也能发现「测试写了 `/var/log`、`/var/lib` 之类系统路径」的权限问题——这类问题在 Windows 上会变成 `C://var//log`（管理员可建），在 root 容器里也能通过，只在 CI 的普通用户下才暴露。需要本机有 docker。

测试体系包含：单元测试、`-race` 数据竞争检测、**goleak goroutine 泄漏检测**（daemon/config/push/collector 四个包用 `TestMain` 兜底）、**模糊测试**（`FuzzVVRJudge` / `FuzzCollectorsPipe`，针对 Veritas 文本输出解析）、**端到端契约测试**（假 NMS + 真 Pusher，断言 payload 字段与兼容契约逐字一致）和**生命周期测试**（启动即首轮、SIGTERM 优雅退出、锁释放、panic 隔离）。

`.golangci.yml` 显式固定启用的 linter 集合，避免新版本默认规则变动导致"昨天绿今天红"。gosec 的 G204/G304/G301/G302/G306/G404/G702 被定向排除——这个 daemon 的职责就是执行运维配置的绝对路径和拷贝文件，这类规则在此语境下是噪声而非发现，理由写在配置注释里。

## 安装（RHEL，实测流程）

**前置**：staging 目录只需两个文件——`ismad` 二进制 + 改好的 `ismad.yaml`（URL / user 按环境填）。
**不需要**手工建目录或拷文件，`ismad install` 全部代劳。

```bash
cd /path/to/staging        # 例如 /tmp/ismad-stage，里面是 ismad + ismad.yaml

# 1）sudoers —— 唯一需要人工确认的步骤（程序不写 sudoers）
#     先用 ismad sudoers 打印片段，逐条核对命令路径是否与本机一致
ismad sudoers --user nms > /tmp/ismad-sudoers
sudo visudo -cf /tmp/ismad-sudoers && sudo install -m 440 /tmp/ismad-sudoers /etc/sudoers.d/ismad

# 2）一把梭安装：二进制 + 配置 + 目录 + unit + daemon-reload + enable + start
sudo ./ismad install --config ./ismad.yaml --user nms

# 3）验证
sudo systemctl status ismad
sudo -u nms /usr/local/bin/ismad check --config /etc/ismad/ismad.yaml
```

要点：

- `--config` 是**源文件**（staging 里的 yaml），不是安装目标。install 会把它拷到
  `service.config_path`（默认 `/etc/ismad/ismad.yaml`）后再让 unit 指向目标路径。
  **切勿先手工 cp 到 `/etc/ismad/`**——目标已存在时 install 会保留旧文件、只写 `.new`，
  你改的配置就不会生效。
- `--source-dir` 可省略：不传时二进制源取 `os.Executable()`，即当前执行的 staging 二进制。
  只有在想从别处取二进制时才显式指定。
- 若 sudo 找不到 `ismad`（`secure_path` 不含 `/usr/local/bin`），用绝对路径或 `./ismad`。

`install` 完整动作：root 校验 → 用户存在性校验 → 拷贝二进制（源=目标时跳过）→
安装配置（目标已存在则保留并写 `.new`）→ 建运行目录 → 写 unit（已存在备份 `.bak.<ts>`）→
写 `/etc/ismad/installed.json` → `daemon-reload` → `enable` → `start`。任一步失败自动回滚。

### 卸载与升级

```bash
sudo /usr/local/bin/ismad uninstall            # 停服务、删 unit/state；保留配置/日志/spool
sudo /usr/local/bin/ismad uninstall --purge    # 连配置/日志/spool 一起删（含 /etc/ismad 配置与日志目录）
```

升级二进制**不能**直接 `cp` 覆盖正在运行的文件（RHEL 报 `Text file busy`）。两种方式：

```bash
# A. 停 → 换 → 起
sudo systemctl stop ismad
sudo cp new-ismad /usr/local/bin/ismad && sudo chmod 755 /usr/local/bin/ismad
sudo systemctl start ismad

# B. 从新 staging 目录重跑 install（--source-dir 指向新版）
sudo /path/to/new/ismad install --config /path/to/new/ismad.yaml --user nms --source-dir /path/to/new
```

改配置**不需要**重装或重启——直接编辑 `/etc/ismad/ismad.yaml` 即触发热重载。

## 日常运维

```bash
sudo systemctl status ismad
sudo tail -f /var/log/ismad/ismad.log        # 同时进 journald
ismad once --config /etc/ismad/ismad.yaml --json          # 以 daemon 用户跑一轮，不推送，排查用
ismad validate-config --config /etc/ismad/ismad.yaml
sudo systemctl kill -s HUP ismad             # 主动触发热重载（unit 无 ExecReload，不能用 systemctl reload）
```

热重载**不需要任何主动命令**：保存配置文件后 fsnotify 自动检测（150ms 防抖）并重载。
上面的 SIGHUP 只是手动兜底手段。

### systemd watchdog

`watchdog.enabled: true` 时接入 systemd 的 sd_notify 心跳，用于捕获**进程还活着但采集循环卡死**这一类 `Restart=always` 看不到的故障。

心跳由**每轮 cycle 完成后**驱动，不是独立定时器——这样采集卡在 `sudo` 上不返回时就不发心跳，systemd 才会重启。`WatchdogSec` 在 install 生成 unit 时取 `general.interval × 3`，即容忍连续两轮慢/失败周期。

**开关都必须重装 unit，不能只改配置**：`WatchdogSec` 写在 unit 文件里，`ismad install` 才会生成。

| 变更 | 只重启服务 | 正确做法 |
|---|---|---|
| `false → true` | 不生效（unit 无 `WatchdogSec`，日志告警后禁用） | `ismad install` + `daemon-reload` + `restart` |
| `true → false` | **危险**：unit 仍有 `WatchdogSec` 但守护进程不再 ping，systemd 会按 `Watchdog timeout` 杀掉并 `Restart=always` 拉起，形成重启循环 | 同样要 `ismad install` 去掉 `WatchdogSec` |

针对上表第二行，守护进程内置**保命机制**：若检测到 unit 要求心跳而配置写着关闭，会继续发送 lifeline ping（服务保持可用）并打 Warn 提示重装 unit——避免"配置没同步就整机反复重启"。实测 RHEL 9.8 上 `WatchdogSec=5` 的 `Type=simple` 单元在无人 ping 时数秒内即被判定 `watchdog timeout`。

另注：`general.interval` 热重载调大后，若 `2 × interval > WatchdogSec`，日志会告警提示重装 unit，否则服务会被反复重启。

### 环境适配要点（实测踩坑）

| 项 | 说明 |
|---|---|
| systemctl | **不走 sudo**。legacy 脚本用普通用户直接 `systemctl list-units/is-active`；生产 sudoers 通常只授权 Veritas 命令，`sudo -n systemctl` 会失败 |
| sudoers 审计日志 | `sudo[pid]: nms : USER=root : COMMAND=...` 中 `nms` 是发起者、`USER=root` 是提权目标，属正常 |
| sudo 找不到 ismad | `sudo ismad ...` 会报 `command not found`：sudo 用 `secure_path`（`/sbin:/bin:/usr/sbin:/usr/bin`）解析命令，**不含 `/usr/local/bin`**，且 `-u` 只改身份不改查找路径。一律用绝对路径 `sudo /usr/local/bin/ismad ...` |
| 命令路径 | `vradmin printrvg` 输出是 `RvgName: xxx`（带冒号），解析必须兼容；`hasys`/`hagrp` 等是 symlink，sudoers 写 `/opt/VRTS/bin/*` 即可 |
| NMS 地址 | 样例是 `nms.harman.global.mgmt`；实测环境是 `nms.harman.com`，部署前务必核对 |
| cron 共存 | 若保留 legacy cron，会与 ismad 双重推送；需确认 NMS 侧可接受 |

## 日志内容

默认 `push.log_payload: true`，与旧 shell 脚本一致，每轮打印每条上报的 payload 和结果：

```
========== Infoscale status report start ==========
VVR replication status {"basis":"Logging behind 44KB (≤ 1073741824KB threshold) and SRL usage 0% (≤ 1% threshold)","data_status":"consistent, behind","result":"consistent, up-to-date"}
Sending payload: {"hostname":"nms1","componentName":"xprtld","status":"active"}
Send success    {"basis":"http_code=200","component":"xprtld"}
...
cycle completed {"collected":19,"sent":19,"failed":0,"elapsed":0.69}
========== Infoscale status report end ==========
```

只保留两类 shell 日志的语义——**轮次起止标记**（grep 之间即单轮）和**VVR 判定依据**
（唯一本地判定项，阈值/原始值/Data status 排障必需）。采集过程行（如 `Service xprtld status`）
不补：payload 里的 status 已经表达，重复无意义。

日志量约为每轮 19×2+4 行；若嫌多可设 `push.log_payload: false`，只保留汇总、VVR 判定和失败记录。

热重载覆盖范围（均已实测）：
- `general.interval` —— 下一 tick 自动 `ticker.Reset()`
- `log.level` / `log.console` / `log.file.*` —— 日志级别、是否镜像到 stderr、轮转参数即时生效
- `nms.url` / `push.retry.*` —— Pusher 每次发送都读取当前快照，无需重建
- `push.spool.*` —— spool 参数即时更新；运行期从 false 改为 true 会自动建目录

未覆盖：TLS 证书文件变更会在下次发送时重建 client（连接池会丢弃一次）；`watchdog` 和
`service.*` 属于 unit 定义，需 `sudo /usr/local/bin/ismad install` 重新生成 unit 后 `systemctl daemon-reload`。

## 采集项对照

| collector | 命令 | 说明 |
|---|---|---|
| services | `systemctl list-units` + `is-active` | xprtld / vras-vradmind / vxrsyncd |
| node_state | `hasys -state` | 本机节点状态 |
| service_groups | `hagrp -state` | nms-sg / rvg-sg / vvrnetwork-sg |
| vvr | `vxdg list` → `vradmin printrvg` → `repstatus` | 唯一本地阈值判定 |
| disks | `vxdisk -o alldgs list` | 按 pattern 匹配 + 本机归属过滤 |
| volumes | `vxprint -g nmsdg -vtf -u h` | KSTATE_STATE |
| ha_summary | `hastatus -sum` | 默认仅 N 段（远端集群）；可配 A/B/M/O/P |

## 目录结构

```
cmd/ismad/           CLI 入口
internal/config/     配置结构、校验、热重载 Store（fsnotify + SIGHUP）
internal/logx/       zap 封装 + 轮转
internal/xcmd/       sudo 命令执行、超时、进程组 kill
internal/collector/  7 类采集器 + worker pool 安全的注册表
internal/push/       HTTP POST、重试、对称抖动、TLS
internal/spool/      磁盘历史（按天 JSONL、retention、限速重放）
internal/daemon/     调度、单实例锁、优雅退出、watchdog
internal/svc/        install/uninstall/unit/sudoers
internal/selfcheck/  check 子命令
configs/ismad.yaml   带注释的样例配置
```
