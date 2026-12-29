---
name: tplink-router
description: "Use when working with a TP-LINK TL-ER6220T router through the local tplink MCP server: read state, write with dry-run, capture traffic, traffic stats, config backup/restore and rollback."
---

# tplink-router 使用指引

配合 DSH 里的 `tplink` MCP（stdio）使用，对象是 TP-LINK TL-ER6220T（v1.0，本地 SLP API）。当前实测固件为 1.2.3 Build 250318。

## 先读后写

- 先调 `router_info` 看型号、固件、能力列表和 `configuration_state`。
- 资源规格用 `list_resources` / `describe_resource`，或读 MCP 资源 `tplink://catalog` 和 `tplink://catalog/{name}`。
- 读取优先 `read_resource`；规格没覆盖的模块才用 `router_query` 拼原始 get。
- 查流量排行用 `ip_traffic_stats`，不要直接把 8000 多行的 `ipstat_list` 丢给模型。

## 写入规矩

- 服务端默认只读；写入需要 `TPLINK_MCP_ALLOW_WRITE=true`，并且调用带 `confirm=true`。
- 写前会自动备份到 `~/.tplink-mcp/backups/auto/`；备份失败会中止写入。
- 写操作只改运行配置，不会自动持久化；要持久化得调 `save_config` 或 `save=true`。保存会把别人未保存的改动一起保存，动手前先看 `cfg_status`。
- 简单写入优先用 `write_resource`：先 `dry_run=true` 看生成的 payload，核对后 `dry_run=false`、`confirm=true` 才执行；表类行更新/删除等规格外操作再用 `router_mutate`。
- 批量修改时记录新建对象的 `name`、内部 key 和规则 id，改完告诉用户怎么撤销。

## 容易踩的固件字段

- `ip_group`（`ipgroup.rule_ipgroup`）add 时要带 `ip_proto=IPv4`、`flag=user`、`ref=0`；`rule_scope` 是地址对象名数组（如 `["pengrl"]`）。
- `website_group`（`websort.websort_list`）用 `textname` 和 `members` 数组；新建后的内部 key 在返回的 `name` 或行 id 里（形如 `websort_list_xxx`）。
- `website_filter`（`webfilter.webfilter_list`）里 `group` 是 IP 组名字符串，`website` 是网站组内部 key 的数组；`allow=off` 表示禁止；`time=Any`；`insert_index` 为空串；`enable=on`。总开关是 `webfilter.settings.enable=on`。
- 抓包接口名用 `GE1`/`GE2`/`GE3`/`10GE1` 等即可，工具会自动映射为 `ethX`；`ALL` 只覆盖 WAN/VPN 接口列表。抓包尽量加过滤，长抓包用 `download_dir` + `segments`，每段保存为独立 pcap。
- 浏览器退出管理员登录后，MCP 可能收到 401；客户端会自动重登一次。

## 常见流程

- **给某台内网机封域名**：读 `ip_address`/`ip_group`/`website_group`/`website_filter` → 建只含该 IP 的 IP 组 → 建网站组（裸域 + `*.` 子域，必要时加 CDN/API 域名）→ `write_resource add website_filter` → 打开 `website_filter_settings` → 读回确认并测试。
- **抓包**：`capture_start`（过滤条件 + `download_dir`，需要时 `segments`）→ 轮询 `capture_status` → `capture_stop` 提前结束 → 看 `last_start_request.downloads` 或 `capture_download`。抓包不改配置。
- **备份/回滚**：改前 `config_backup`；小改动精确撤销（关开关、删规则/对象），不要整机恢复。`config_restore` 需要 `TPLINK_MCP_ALLOW_WRITE`、`TPLINK_MCP_ALLOW_RESTORE`、`confirm=true`、`confirmation=RESTORE-CONFIG`，会重启路由器并覆盖备份后的所有改动，执行前必须得到用户明确同意。

## 限制

- 只支持 TL-ER6220T v1.0 本地 SLP API。写工具是面向 1.2.3 固件实测的，升级固件后先只读验证。
- `write_resource` 只支持 settings 的 `set` 和 entry/ruleset 的 `add`；行更新/删除用 `router_mutate`。
- 抓包分段不会自动合并。`config_restore` 没在本机做过真机恢复演练。
- HTTP 传输模式无内置鉴权，只应绑定回环地址或可信内网。
