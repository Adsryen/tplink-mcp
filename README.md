# tplink-mcp

[![测试](https://github.com/Adsryen/tplink-mcp/actions/workflows/test.yml/badge.svg)](https://github.com/Adsryen/tplink-mcp/actions/workflows/test.yml)

面向 **TP-LINK TL-ER6220T**（v1.0）的本地[模型上下文协议](https://modelcontextprotocol.io)（MCP）服务器。
它直接调用路由器本地 SLP API，不依赖云账号，让 Claude Desktop、Claude Code、Cursor、Codex 等 MCP 客户端
读取并（显式开启后）修改路由器配置，也支持在 WAN/VPN 接口抓包并下载 pcap 文件。

本项目派生自 [chang196700/terraform-provider-tplinkrouter](https://github.com/chang196700/terraform-provider-tplinkrouter)，
复用了它经过实测的 SLP 协议客户端和 155 个资源规格（网络、安全、行为管控、系统等），并按 MPL-2.0 保留原版权与许可。

> 非 TP-LINK 官方项目。协议按 TL-ER6220T v1.0 固件 `1.2.2 Build 240829 Rel.70225n` 实测建立；其它硬件/固件版本请先只读验证。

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
| `capture_start` | 开始在 WAN/VPN 接口抓包：`interfaces`（默认 ALL）、`direction`（BOTH/RX/TX）、`time_seconds`（1–86400，默认 180）、源/目的 IP 或 CIDR、源/目的端口、协议过滤。需写入门控 + `confirm=true`，非阻塞返回 |
| `capture_status` | 查询抓包状态（`capturing` 为 true 表示抓包中）及本服务器最近一次开始请求的状态 |
| `capture_stop` | 停止抓包并等待状态回到空闲，需写入门控 + `confirm=true` |
| `capture_download` | 抓包停止后下载抓包文件到本地（默认系统临时目录下 `tplink-capture-*.pcap`），校验 pcap/pcapng 文件头后返回路径、字节数和格式 |

## 安全模型

- 默认**只读**：服务端启动时 `TPLINK_MCP_ALLOW_WRITE` 未设为 true，写工具一律拒绝；同时 SLP 客户端本身也处于只读模式（read-only，双重门控）。
- 写入需 `TPLINK_MCP_ALLOW_WRITE=true` 且每次调用带 `confirm=true`。
- 写操作只改运行配置，不会自动持久化；除非调用 `save_config` 或在 `router_mutate` 中传 `save=true`。
- `capture_start` / `capture_stop` 同样需要写入门控和 `confirm=true`（抓包是诊断动作，不改路由器配置）；`capture_download` 只读取抓包文件并写入本地，不需要写入门控。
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
| `TPLINK_MCP_ALLOW_WRITE` | `false` | 写入门控；`true` 才允许 `router_mutate` / `save_config` |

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
4. 确认要写时，以 `TPLINK_MCP_ALLOW_WRITE=true` 启动服务，按 `describe_resource` 给出的 module/table/字段构造载荷调用 `router_mutate`，例如：
   `{"method":"set","<module>":{"...":"..."}}`。表类资源的 `add`/`set`/`delete` 载荷结构可参考 `internal/catalog` 与上游 Terraform Provider 生成的 `docs/`（上游仓库）。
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

## 开发与测试

```bash
go test ./...
go vet ./...
gofmt -l .
```

测试使用 `httptest` 模拟 SLP 路由器，覆盖设备发现、设置类资源读取、表分页读取、按 id 过滤、资源列表、写入门控与保存流程。

目录结构：

```
main.go                       标准输入输出 / 可流式 HTTP 入口
internal/client/              SLP 协议客户端（登录、查询/修改、保存、密码编码）
internal/client/capture.go    抓包文件下载
internal/catalog/             155 个 TL-ER6220T 资源规格与读取适配器
internal/mcpserver/config.go  环境变量与写入门控
internal/mcpserver/backend.go 设备发现、规格化读取、原始读写、保存
internal/mcpserver/capture.go 抓包开始/状态/停止/下载
internal/mcpserver/tools.go   MCP 工具注册与传输
```

## 已知限制

- 仅面向 TL-ER6220T v1.0 的本地 SLP API；商云 / TUMS 云管接口不在范围内。
- 资源规格来自上游对特定固件的实测，固件升级后字段或接口可能变化，先用只读工具验证。
- 不包含上游 Terraform Provider 的写编排（自动 diff、自动保存策略等）；`router_mutate` 是原始载荷透传，写入前请先用 `describe_resource` / `read_resource` 核对字段。
- 不处理 AP 纳管、固件升级、重启、云模板等一次性/云端流程（上游同样未纳入本地规格）。

## 许可与致谢

[Mozilla 公共许可证 2.0（MPL-2.0）](LICENSE)，原版权归 chang196700 及上游贡献者所有；本仓库对 `internal/client`、`internal/catalog` 的修改同样按 MPL-2.0 发布。
上游项目：[terraform-provider-tplinkrouter](https://github.com/chang196700/terraform-provider-tplinkrouter)。
