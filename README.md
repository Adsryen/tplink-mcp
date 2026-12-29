# tplink-mcp

[![测试](https://github.com/Adsryen/tplink-mcp/actions/workflows/test.yml/badge.svg)](https://github.com/Adsryen/tplink-mcp/actions/workflows/test.yml)

面向 **TP-LINK TL-ER6220T**（v1.0）的本地[模型上下文协议](https://modelcontextprotocol.io)（MCP）服务器。
它直接调用路由器本地 SLP API，不依赖云账号，让 Claude Desktop、Claude Code、Cursor、Codex 等 MCP 客户端
读取并（显式开启后）修改路由器配置，支持抓包并自动保存 pcap、配置备份/恢复、IP 流量统计，并通过 MCP Resources 和 Prompts 提供规格文档与常用工作流提示。

本项目派生自 [chang196700/terraform-provider-tplinkrouter](https://github.com/chang196700/terraform-provider-tplinkrouter)，
复用了它经过实测的 SLP 协议客户端和 155 个资源规格（网络、安全、行为管控、系统等），并按 MPL-2.0 保留原版权与许可。

> 非 TP-LINK 官方项目。上游协议按 TL-ER6220T v1.0 固件 `1.2.2 Build 240829 Rel.70225n` 建立；本仓库在当前设备固件 `1.2.3 Build 250318 Rel.56586n` 上验证了读取、写入、抓包、流量统计和配置备份。其它硬件/固件版本请先只读验证。

相关项目：[tplink-switch-mcp](https://github.com/Adsryen/tplink-switch-mcp) —— 面向 TP-LINK TL-SH5428 三层网管交换机的 SSH CLI MCP 服务器。

## 功能

| 工具 | 说明 |
|---|---|
| `router_info` | 设备型号、硬件/固件版本、固件开放的模块（能力列表）、未保存配置状态 |
| `list_resources` | 列出资源规格，支持 `query` 关键字、`category` 分类、`include_fields`、`limit` |
| `describe_resource` | 查看单个资源的模式（设置类 settings、条目类 entry、已有对象类 existing、规则集类 ruleset）、所在模块/表/分区、字段的协议原名、枚举值、读写属性 |
| `read_resource` | 按规格读取实时状态：设置类资源返回“协议字段 -> 值”的映射；表类资源返回带稳定 `id` 的行，可用 `id` 过滤；`raw=true` 返回完整模块响应 |
| `router_query` | 发送任意 SLP `get` 请求（只读），适合规格未覆盖的模块 |
| `router_mutate` | 发送 `set` / `add` / `delete` / `do` 写请求，需写入门控 + `confirm=true`，可选 `save=true` |
| `save_config` | 保存整份运行配置（同样影响本服务器之外产生的未保存修改），需写入门控 + `confirm=true` |
| `capture_start` | 开始抓包：`interfaces`（默认 ALL，支持 `GE1`/`GE2`/`GE3`/`10GE1` 等名称并自动映射为 `ethX`）、`direction`（BOTH/RX/TX）、`time_seconds`（1–86400，默认 180）、源/目的 IP 或 CIDR、源/目的端口、协议过滤。`download_dir` 让每段结束后自动下载，`segments` 可分段重复抓包（>1 时需要 `download_dir`）。需写入门控 + `confirm=true`，非阻塞返回 |
| `capture_status` | 查询抓包状态（`capturing` 为 true 表示抓包中）及本服务器最近一次开始请求的状态 |
| `capture_stop` | 停止抓包并等待状态回到空闲，需写入门控 + `confirm=true` |
| `capture_download` | 抓包停止后下载抓包文件到本地（默认系统临时目录下 `tplink-capture-*.pcap`），校验 pcap/pcapng 文件头后返回路径、字节数和格式 |
| `write_resource` | 按规格构造写请求：`set` 用于 settings 资源，`add` 用于 entry/ruleset 资源；校验必填、枚举、格式等并补固件隐藏字段（IP 组的 `ip_proto`/`flag`/`ref`、webfilter 的 `group` 字符串、`time=Any` 等）。默认 `dry_run=true` 只返回 payload，`dry_run=false` 且 `confirm=true` 才真正写入 |
| `config_backup` | 调用固件 `download_conf` 接口下载配置 `.bin` 到本地，返回路径、字节数、SHA-256；只读模式下也可用 |
| `config_restore` | 上传备份文件并让路由器恢复配置（会重启、断连）。需要写入门控、`TPLINK_MCP_ALLOW_RESTORE=true`、`confirm=true`、`confirmation="RESTORE-CONFIG"`，恢复前会强制保存一份当前配置快照 |
| `ip_traffic_stats` | 读取 `ipstat_list`（8000+ 行）并按当前 rx+tx 排序返回前 N 个 IP，支持 `min_kBps` 和 `ip_prefix` 过滤；速率单位 KB/s |
| `session_limit_monitor` | 读取 `session_limits.limit_stat`（会话监控），只有配置了会话限制的 IP 组才有数据 |

## 安全模型

- 默认**只读**：服务端启动时 `TPLINK_MCP_ALLOW_WRITE` 未设为 true，写工具一律拒绝；同时 SLP 客户端本身也处于只读模式（read-only，双重门控）。
- 写入需 `TPLINK_MCP_ALLOW_WRITE=true` 且每次调用带 `confirm=true`。
- 写操作只改运行配置，不会自动持久化；除非调用 `save_config` 或在 `router_mutate` 中传 `save=true`。
- `capture_start` / `capture_stop` 同样需要写入门控和 `confirm=true`（抓包是诊断动作，不改路由器配置）；`capture_download` 只读取抓包文件并写入本地，不需要写入门控。
- `router_mutate`、`write_resource`（真实写入时）和 `save_config` 在写之前会自动做一次配置备份，默认保存到 `~/.tplink-mcp/backups/auto/`（只保留最近 30 份）；备份失败则中止写入。可用 `TPLINK_MCP_AUTO_BACKUP=false` 关闭、用 `TPLINK_MCP_BACKUP_DIR` 指定目录。
- 配置恢复除了写入门控，还需要单独设置 `TPLINK_MCP_ALLOW_RESTORE=true`，并传入 `confirm=true` 和 `confirmation="RESTORE-CONFIG"`；恢复前会先保存当前配置到 `pre-restore/`。
- 凭据只从环境变量或显式 dotenv 文件读取，不写入日志、不落盘。
- `--http` 模式没有内置鉴权，请只绑定 `127.0.0.1` 或可信内网，不要直接暴露到公网。

## 构建

要求 Go 1.25+。

```bash
go build -o tplink-mcp.exe .
# 或（Linux/macOS）
go build -o tplink-mcp .
```

交叉编译示例：`GOOS=linux GOARCH=amd64 go build -o tplink-mcp-linux-amd64 .`

Docker：

```bash
docker build -t tplink-mcp --build-arg VERSION=dev .
docker run --rm -p 127.0.0.1:8765:8765 \
  -e TPLINK_ROUTER_ENDPOINT=http://192.168.1.1 \
  -e TPLINK_ROUTER_USERNAME=admin \
  -e TPLINK_ROUTER_PASSWORD=change-me \
  -e TPLINK_ROUTER_INSECURE_SKIP_VERIFY=true \
  -e TPLINK_ROUTER_ALLOW_LEGACY_TLS=true \
  -v "$HOME/.tplink-mcp:/home/nonroot/.tplink-mcp" \
  tplink-mcp
```

镜像默认以 `--http 0.0.0.0:8765` 启动（容器内）；发布端口请只绑定 `127.0.0.1`，HTTP 模式没有内置鉴权。tag 发布时 CI 会把镜像推到 `ghcr.io/adsryen/tplink-mcp`。

## 配置

| 环境变量 | 默认值 | 说明 |
|---|---|---|
| `TPLINK_ROUTER_ENDPOINT` | `https://192.168.1.1` | 路由器地址，仅 HTTP(S) 根地址；HTTPS 不会自动回退到 HTTP |
| `TPLINK_ROUTER_USERNAME` | — | 管理员用户名 |
| `TPLINK_ROUTER_PASSWORD` | — | 管理员密码（明文即可，服务器负责固件要求的混淆编码） |
| `TPLINK_ROUTER_ENV_FILE` | — | 可选 dotenv 路径，读取其中的 `USERNAME` / `PASSWORD`；环境变量优先 |
| `TPLINK_ROUTER_INSECURE_SKIP_VERIFY` | `false` | 跳过自签证书校验（固件默认自签证书，通常需要 `true`） |
| `TPLINK_ROUTER_ALLOW_LEGACY_TLS` | `false` | 启用固件要求的 TLS 1.2 RSA AES-GCM 套件，通常需要 `true` |
| `TPLINK_ROUTER_TIMEOUT` | `30s` | 单次请求超时，Go 时长格式（如 30s） |
| `TPLINK_MCP_ALLOW_WRITE` | `false` | 写入门控；`true` 才允许 `router_mutate` / `write_resource` / `save_config` / `config_restore` / `capture_start` / `capture_stop` |
| `TPLINK_MCP_AUTO_BACKUP` | `true` | 写操作前自动备份配置到备份目录；设为 `false` 关闭 |
| `TPLINK_MCP_BACKUP_DIR` | `~/.tplink-mcp/backups` | 本地备份目录（config_backup 默认输出和自动备份都放这里） |
| `TPLINK_MCP_ALLOW_RESTORE` | `false` | 额外允许 `config_restore` 的开关，默认关闭 |

如果 HTTPS 握手仍失败，可把路由器地址改成 `http://192.168.1.1`（上游已验证固件支持本地 HTTP）。

`.env` 文件示例（仅通过 `TPLINK_ROUTER_ENV_FILE` 指定时才读取）：

```dotenv
USERNAME=admin
PASSWORD=change-me
```

## 运行

```bash
# 默认：标准输入输出模式（stdio，供 Claude Desktop / Cursor / Codex 等本地 MCP 客户端使用）
tplink-mcp.exe

# 可选：可流式 HTTP（Streamable HTTP），MCP 端点为 http://127.0.0.1:8765/mcp
tplink-mcp.exe --http 127.0.0.1:8765
```

查看版本：`tplink-mcp.exe --version`。

### MCP 客户端配置示例（标准输入输出模式）

```json
{
  "mcpServers": {
    "tplink": {
      "command": "C:\\path\\to\\tplink-mcp.exe",
      "env": {
        "TPLINK_ROUTER_ENDPOINT": "https://192.168.1.1",
        "TPLINK_ROUTER_USERNAME": "admin",
        "TPLINK_ROUTER_PASSWORD": "change-me",
        "TPLINK_ROUTER_INSECURE_SKIP_VERIFY": "true",
        "TPLINK_ROUTER_ALLOW_LEGACY_TLS": "true",
        "TPLINK_MCP_ALLOW_WRITE": "false"
      }
    }
  }
}
```

若使用 dotenv，把 `TPLINK_ROUTER_USERNAME` / `TPLINK_ROUTER_PASSWORD` 换成 `"TPLINK_ROUTER_ENV_FILE": "C:\\path\\to\\.env"`。
更多示例见 [examples/mcp.json](examples/mcp.json)。

使用 HTTP 传输方式的客户端直接连接 `http://127.0.0.1:8765/mcp`（可流式 HTTP，Streamable HTTP）。

## 使用流程

1. `router_info` 确认型号/固件与固件能力。
2. `list_resources` + `describe_resource` 找到资源与 wire 字段（例如 `dhcp_server`、`interface`、`port_forward`、`vpn`）。
3. `read_resource` 读取当前值；未覆盖的模块用 `router_query` 发原始 `get` 载荷。
4. 确认要写时，以 `TPLINK_MCP_ALLOW_WRITE=true` 启动服务。简单写入优先用 `write_resource`：先 `dry_run=true` 看它按规格生成的 payload，再 `dry_run=false` + `confirm=true` 真正执行；复杂或规格未覆盖的写请求再用 `router_mutate` 透传原始载荷。
5. 调用 `save_config`（或写入时 `save=true`）持久化；不保存则重启后丢失。

## 抓包

抓包工具使用路由器自带的 SLP 抓包接口：

| 动作 | 底层调用 |
|---|---|
| 开始 | `method=do`，`{"capture":{"start":{...}}}` |
| 状态 | `method=get`，`{"capture":{"table":"status"}}`（`capture_status`：1 抓包中 / 0 空闲） |
| 停止 | `method=do`，`{"capture":{"stop":{}}}` |
| 可用性检查 | `method=get`，`{"capture":{"table":"check"}}` |
| 下载 | `GET /stok=<会话>/admin/system/download_capture` |

使用要点：

- **时长**：Web 页面输入框限制 1–180 秒只是前端校验；固件接口接受更大的 `time_seconds`（已实测 `181` 秒被接受并开始抓包）。实际抓包能持续多久、文件能有多大，受路由器抓包内存限制（页面有“内存不足，抓包中止”提示）；长时间高流量抓包建议加过滤条件或分段下载。
- **全流量**：`interfaces=ALL`、`direction=BOTH`、不填任何 IP/端口/协议过滤即抓取所有 WAN/VPN 接口的收发流量。Web 的接口选项来自 WAN/VPN 区域，因此这是路由器 WAN/VPN 层面，不是交换机端口镜像；内网东西向流量请在交换机做端口镜像或在主机上抓包。
- **非阻塞**：`capture_start` 使用独立会话发起长请求并立即返回；之后用 `capture_status` 轮询，`capture_stop` 提前结束，`capture_download` 下载。抓包期间不要重复开始。
- **示例流程**：`capture_start(confirm=true, time_seconds=600, dst_cidr="192.168.0.0/24", protocol="TCP")` → 轮询 `capture_status` → 自动结束或 `capture_stop(confirm=true)` → `capture_download(output_path="D:\\captures\\wan.pcap")`。
- **会话提示**：在浏览器退出管理员登录后，MCP 的旧会话可能返回 HTTP 401。客户端现在会对 HTTP 401 自动重登并重试一次；必要时重启 MCP 子进程即可恢复。

## 配置备份与回滚

- `config_backup` 调用固件 `download_conf` 接口下载完整配置 `.bin`，默认保存到 `~/.tplink-mcp/backups/config-<时间>.bin`，也可指定 `output_path`。返回路径、字节数和 SHA-256；只读模式下可用。
- `router_mutate`、`write_resource`（真实写入）和 `save_config` 在写之前会自动备份配置到 `backups/auto/pre-write-*.bin`，只保留最近 30 份；自动备份失败会中止写入。用 `TPLINK_MCP_AUTO_BACKUP=false` 可关闭。
- `config_restore` 按固件 `upload_conf` 流程上传备份，会重启路由器、断开当前会话，并覆盖备份之后的全部配置变更。它需要 `TPLINK_MCP_ALLOW_WRITE=true`、`TPLINK_MCP_ALLOW_RESTORE=true`、`confirm=true` 和 `confirmation="RESTORE-CONFIG"`；恢复前会强制把当前配置保存到 `backups/pre-restore/`，保存失败则拒绝恢复。
- 小幅改动用精确撤销（删规则、关开关、删对象）即可，别动整机恢复。
- 恢复功能按固件页面流程实现，未在本机实际执行过恢复（会重启路由器），首次使用请确认备份文件是本设备、同型号导出的 `.bin`。
- 备份文件包含管理员密码、VPN 密钥等敏感信息，不要提交到 git 或外传。

## 流量统计

- `ip_traffic_stats` 读取 `system.ipstat_list`（约 8000 行）并按当前 `rx+tx` 排序返回前 `limit` 个 IP；`rx_kBps`/`tx_kBps` 单位是 KB/s（与固件“IP流量统计”页一致），`rx_pps`/`tx_pps` 是包/秒；支持 `min_kBps` 和 `ip_prefix`。
- `session_limit_monitor` 读取 `session_limits.limit_stat`，返回每个 IP 的 `max_conn`/`cur_conn`；没有配置会话限制的 IP 组时返回空列表。
- 已知问题：这台路由器上 IP 统计里出现过 8192 条历史 IP 记录，部分地址是旧网段；看当前流量时以非零速率和 `limit` 结果为准。

## MCP Resources 与 Prompts

除工具外，服务器还提供 MCP Resources 和 Prompts：

- **Resources**：
  - `tplink://device/info`：型号、硬件/固件版本、能力模块、配置保存状态（实时读取）。
  - `tplink://catalog`：155 个资源规格摘要。
  - 资源模板 `tplink://catalog/{name}`：按名称读取完整字段规格（等价于 `describe_resource`）。
- **Prompts**：
  - `audit-exposed-ports`：只读审计端口映射、DMZ、一对一 NAT 的高风险暴露。
  - `troubleshoot-wan`：WAN/线路只读排障（可带 `issue` 参数）。
  - `block-site-for-host`：为指定主机配置网址过滤（参数 `host_ip`、`domains`）。
  - `capture-and-diagnose`：带过滤条件的抓包与诊断流程（参数 `target`、`seconds`）。
  - `rollback-config`：配置回滚流程说明（参数 `backup_path`）。
- **Skill**：仓库里的 `skills/tplink-router/SKILL.md` 是给 DSH/agent 用的使用说明，包含工具清单、写入规矩和常见流程。

## 开发与测试

```bash
go test ./...
go vet ./...
gofmt -l .
```

测试使用 `httptest` 模拟 SLP 路由器，覆盖设备发现、设置类资源读取、表分页读取、按 id 过滤、资源列表、写入门控与保存流程、抓包参数构造与接口映射、流量统计排序、`write_resource` 的 payload 构造。

目录结构：

```
main.go                       标准输入输出 / 可流式 HTTP 入口
internal/client/              SLP 协议客户端（登录、查询/修改、保存、密码编码）
internal/client/capture.go    抓包文件下载
internal/client/configbackup.go 配置备份下载与恢复上传
internal/catalog/             155 个 TL-ER6220T 资源规格与读取适配器
internal/mcpserver/config.go  环境变量与写入门控
internal/mcpserver/backend.go 设备发现、规格化读取、原始读写、保存
internal/mcpserver/capture.go 抓包开始/状态/停止/下载
internal/mcpserver/configbackup.go 配置备份、自动备份、恢复
internal/mcpserver/stats.go   IP 流量统计与会话监控
internal/mcpserver/resources.go MCP Resources
internal/mcpserver/prompts.go  MCP Prompts
internal/mcpserver/writeresource.go write_resource 构造器
internal/mcpserver/tools.go   MCP 工具注册与传输
Dockerfile / .github/workflows/docker.yml 容器镜像与 GHCR 发布
skills/tplink-router/SKILL.md DSH/agent 技能说明
```

## 已知限制

- 仅面向 TL-ER6220T v1.0 的本地 SLP API；商云 / TUMS 云管接口不在范围内。
- 资源规格来自上游对特定固件的实测，固件升级后字段或接口可能变化，先用只读工具验证。
- `write_resource` 目前只支持 settings 资源的 `set` 和 entry/ruleset 资源的 `add`，不支持按 id 更新/删除已有行；这类操作仍用 `router_mutate` 透传。复杂字段带 `Encode` 钩子的会用 `router_mutate` 处理。
- 抓包分段后每个 segment 保存为独立 pcap，不会自动合并；长抓包仍受路由器抓包内存限制。
- HTTP 传输模式没有内置鉴权，只适合绑定回环地址或在可信网络使用；stdio 模式靠宿主进程隔离。
- `config_restore` 未做真机恢复演练（恢复会重启整机）。
- 只支持 TL-ER6220T v1.0 本地 SLP API；不处理 AP 纳管、固件升级、重启、云模板等流程。

## 许可与致谢

[Mozilla 公共许可证 2.0（MPL-2.0）](LICENSE)，原版权归 chang196700 及上游贡献者所有；本仓库对 `internal/client`、`internal/catalog` 的修改同样按 MPL-2.0 发布。
上游项目：[terraform-provider-tplinkrouter](https://github.com/chang196700/terraform-provider-tplinkrouter)。
