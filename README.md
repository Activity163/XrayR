# XrayR

基于 [Xray-core](https://github.com/XTLS/Xray-core) 的节点后端，**只对接 Xboard 面板**。
`Xboard` / `NewV2board` / `V2board` 三个名字等价，写别的面板名会在启动时直接报错并提示候选名。

当前版本：**v1.2.0** ｜ 系统要求：Debian 12+，amd64 / arm64 / armv7 等

## 一键安装

```bash
curl -fsSL https://raw.githubusercontent.com/Activity163/XrayR/master/release/install.sh -o /tmp/xrayr.sh && sudo bash /tmp/xrayr.sh
```

运行后出现管理菜单：1 装二进制 + systemd、2 装 Docker、3–6 启停与状态、7 日志、8 改配置、
9 校验、10 更新、11 开机自启、12 卸载。装完会生成 `/etc/XrayR/config.yml`（带注释的模板），
**不会自动启动服务**。

装完只需三条命令：

```bash
xrayr edit     # 改 4 个字段：ApiHost / ApiKey / NodeID / NodeType
xrayr check    # 校验配置（不通过就不启动）
xrayr start    # 启动，等核心跑起来才返回；失败时直接打印日志
```

之后用 `xrayr status` 看状态、`xrayr logs 200` 看日志、`xrayr menu` 回到菜单。
`xrayr` 与 `XrayR` 是同一个命令，大小写不敏感。

## 最小配置

四行就能跑，其余字段全部注释在模板里：

```yaml
ConfigVersion: 1
Nodes:
  - PanelType: "Xboard"
    ApiConfig:
      ApiHost: "https://你的面板域名"   # 不带结尾的 /
      ApiKey: "面板节点页里的密钥"
      NodeID: 1                        # 面板节点页里的 ID
      NodeType: Vmess                  # V2ray / Vmess / Vless / Trojan / Shadowsocks
    ControllerConfig:
      ListenIP: 0.0.0.0
      UpdatePeriodic: 60               # 同步间隔（秒），不建议低于 30
```

VLESS 节点建议加一行 `EnableVless: true`。一个进程可以配多个节点（复制 `- PanelType:` 整块）。
字段拼错不会被静默忽略：`config check` 会一次列出全部问题并给出修复建议。

## 常用命令

| 命令 | 作用 |
| --- | --- |
| `xrayr menu` | 管理菜单 |
| `xrayr status` | 运行状态 |
| `xrayr logs 200` | 最近 200 行日志，并持续跟随 |
| `xrayr restart` | 重启 |
| `xrayr update` | 更新到最新版本 |
| `xrayr enable` / `disable` | 开机自启 开 / 关 |
| `xrayr uninstall [--purge]` | 卸载（加 `--purge` 连配置一起删） |
| `XrayR doctor` | 只读体检：配置 / DNS / 面板 API / Redis / 端口占用 |
| `XrayR config show` | 显示最终配置（敏感字段已脱敏） |

不是管理子命令的参数会原样交给服务二进制，所以 `XrayR config check -c FILE`、`XrayR version`、
`XrayR config init`、`XrayR x25519` 都能用。服务本体在 `/usr/local/lib/xrayr/XrayR`，systemd 直接调它。

## 支持范围

- **面板**：仅 Xboard（别名 NewV2board / V2board）
- **协议**：V2ray、Vmess、Vless、Trojan、Shadowsocks
- **传输层**：tcp、websocket、grpc、httpupgrade、splithttp / xhttp（含面板下发的 mode / extra）
- **安全层**：none、tls、reality（REALITY 不支持 ws / httpupgrade 组合）
- **Shadowsocks**：aes-128-gcm、aes-256-gcm、chacha20-ietf-poly1305、2022-blake3-aes-128/256-gcm；
  插件仅 simple-obfs 的 http 模式
- **VLESS flow**：留空或 `xtls-rprx-vision`（仅 tcp，需 TLS / REALITY），以面板为准
- **不支持**：h2 / kcp / quic 传输、sing-box 多路复用、ECH

## 其他安装方式

```bash
# Docker（生成配置、挂载规则数据、启动容器）
sudo bash /tmp/xrayr.sh docker

# 源码编译（Go 1.25+）
git clone https://github.com/Activity163/XrayR.git && cd XrayR
go build -trimpath -ldflags "-s -w" -o XrayR .
```

`geoip.dat` / `geosite.dat` 不在仓库里，安装时自动从
[Loyalsoldier/v2ray-rules-dat](https://github.com/Loyalsoldier/v2ray-rules-dat) 下载并校验；
它们必须和 `config.yml` 放在同一目录。

## 主要特性

面板节点/用户同步（ETag 增量）、流量统计上报、在线 IP 与设备数限制、负载与在线状态回传面板、
跟随面板启停、节点级/用户级限速、审计规则、ACME 自动证书、REALITY 跟随面板、自定义 DNS/路由、
启动前完整校验、配置热重载（新配置失败自动回滚）、面板不可用时用本地快照启动、
核心心跳自愈、Prometheus 指标与 `/healthz` `/readyz` `/status` 端点。

## 文档

[docs/index.md](docs/index.md) 是索引，常用几篇：
[安装](docs/installation.md) ·
[配置](docs/configuration.md) ·
[命令行](docs/cli.md) ·
[诊断](docs/diagnostics.md) ·
[故障排查](docs/troubleshooting.md) ·
[面板与协议](docs/panels.md) ·
[Xboard 对接](docs/dui-jie-xboard/xboard.md) ·
[可观测性](docs/observability.md) ·
[迁移](docs/migration.md)

## 免责声明

个人学习开发并维护，不保证可用性，不对使用后果负责。遇到问题可联系 <ModusNyan@gmail.com>。

## Licence

[Mozilla Public License Version 2.0](LICENSE)
