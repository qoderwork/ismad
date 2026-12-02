# ismad — InfoScale Monitor And Alarm Daemon

Go 重写版 InfoScale 状态采集上报程序，替代 `report_infoscale_status.sh`（cron + sudo + curl）。
运行在 RHEL，以非 root 服务账号通过受限 sudo 调用 Veritas 只读命令，周期性把状态 POST 到 NMS。

## 设计决策（已与需求方确认）

| 项 | 决定 |
|---|---|
| 运行身份 | 非 root。默认 `ismad`，`install --user` 可覆盖任意用户 |
| 提权 | 显式 `sudo ismad install/uninstall`；程序检测 `geteuid()!=0` 直接拒绝 |
| sudoers | 程序**不写**；`ismad sudoers --user <u>` 只打印片段，运维自行审核安装 |
| 配置热重载 | fsnotify + SIGHUP 双通道，`atomic.Pointer` 不可变快照，校验失败保留旧配置 |
| 历史保留 | `push.spool.enabled` 默认 false（只推最新）；开启后按天 JSONL，支持 retention/max_bytes/replay_rate |
| 日志 | zap + lumberjack，`internal/logx` 包一层；级别与轮转参数热重载 |
| 推送重试 | 指数退避 + **对称**抖动 `base*(1±jitter)`，clamp 到 [0, max]，避免上限惊群 |
| 并发 | 固定 worker pool；每个 collector 独立 recover，单路 panic 不影响全局 |
| 崩溃兜底 | 单实例 flock、命令超时杀进程组、ticker 串行 cycle 防重叠、SIGTERM 优雅退出、可选 systemd watchdog |

## 兼容契约（不可随意改动）

1. **Payload 字段**：`{"hostname","componentName","status","detail"}` —— 与旧脚本逐字一致（camelCase）。
2. **status 值原样透传**：`active`/`failed`/`not_found`/`RUNNING`/`consistent, up-to-date` 等字符串不做规范化，NMS 侧告警规则依赖它们。
3. **VVR 是唯一本地判定项**：KB 阈值 + SRL% 双阈值，输出 `consistent, behind (SRL: ...)` 格式与旧脚本一致。
4. **命令绝对路径**：sudoers 白名单必须与配置中 `collect.commands.*` 完全一致。

## 构建

```bash
make linux          # 产出 build/ismad-linux-amd64（静态，CGO_ENABLED=0）
make test           # go test -race
```

## 安装（RHEL）

```bash
# 1）拷贝二进制与配置
sudo install -d /etc/ismad
sudo cp ismad-linux-amd64 /usr/local/bin/ismad
sudo cp configs/ismad.yaml /etc/ismad/ismad.yaml

# 2）生成 sudoers 片段并安装（按你的环境检查命令路径！）
ismad sudoers --user nms > /tmp/ismad-sudoers
sudo visudo -cf /tmp/ismad-sudoers && sudo install -m 440 /tmp/ismad-sudoers /etc/sudoers.d/ismad

# 3）校验环境（以服务用户身份）
sudo -u nms ismad check --config /etc/ismad/ismad.yaml

# 4）安装 systemd 服务（默认用户 ismad；你的环境用 nms）
sudo ismad install --config /etc/ismad/ismad.yaml --user nms --source-dir /usr/local/bin

# 卸载：默认保留配置/日志/spool；--purge 才删
sudo ismad uninstall
```

`install` 做：root 校验 → 用户存在性校验 → 拷贝二进制 → 配置不覆盖（已存在不动）→ 建运行目录 →
写 unit（已存在则备份 `.bak.<ts>`）→ 写 `/etc/ismad/installed.json` → `daemon-reload` → `enable`/`start`。
任一步失败自动回滚已写文件和 systemctl 状态。

## 日常运维

```bash
sudo systemctl status ismad
sudo tail -f /var/log/ismad/ismad.log        # 同时进 journald
sudo ismad once --config /etc/ismad/ismad.yaml --json   # 跑一轮，不推送，排查用
sudo ismad validate-config --config /etc/ismad/ismad.yaml
sudo systemctl reload ismad                  # SIGHUP 触发热重载
```

热重载覆盖范围（均已实测）：
- `general.interval` —— 下一 tick 自动 `ticker.Reset()`
- `log.level` / `log.file.*` —— 日志级别与轮转参数即时生效
- `nms.url` / `push.retry.*` —— Pusher 每次发送都读取当前快照，无需重建
- `push.spool.*` —— spool 参数即时更新；运行期从 false 改为 true 会自动建目录

未覆盖：TLS 证书文件变更会在下次发送时重建 client（连接池会丢弃一次）；`watchdog` 和
`service.*` 属于 unit 定义，需 `sudo ismad install` 重新生成 unit 后 `systemctl daemon-reload`。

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
