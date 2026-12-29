package mcpserver

import (
	"context"

	"github.com/mark3labs/mcp-go/mcp"
)

func (s *Server) registerPrompts() {
	s.mcp.AddPrompt(mcp.NewPrompt("audit-exposed-ports",
		mcp.WithPromptDescription("只读审计路由器的端口映射、DMZ 和一对一 NAT，列出暴露面和高风险项。"),
	), func(_ context.Context, _ mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		text := `请对这台 TP-LINK TL-ER6220T 做一次只读的公网暴露面审计：
- 先调用 router_info，确认型号、固件和配置保存状态。
- 用 read_resource 读取 port_forward、dmz、one_to_one_nat；必要时读取 napt 和 interface，确认哪些接口是 WAN。
- 汇总所有启用的映射：规则名、外部端口、协议（ALL 表示 TCP+UDP）、入口接口、内网目标和备注。
- 标出高风险项：管理后台（80/443/8080 等）、SSH/RDP/Telnet、数据库（3306/5432/6379/27017 等）、文件共享/远程控制，以及 ALL 协议的大范围映射；用途不明的也列出来让管理员确认。
- 只读，不要修改任何配置。结果用表格展示。`
		return mcp.NewGetPromptResult("公网暴露面审计", []mcp.PromptMessage{
			mcp.NewPromptMessage(mcp.RoleUser, mcp.NewTextContent(text)),
		}), nil
	})

	s.mcp.AddPrompt(mcp.NewPrompt("troubleshoot-wan",
		mcp.WithPromptDescription("按只读流程排查 WAN/线路问题。"),
		mcp.WithArgument("issue", mcp.ArgumentDescription("故障现象，例如某条线路掉线、网速慢、丢包。")),
	), func(_ context.Context, request mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		issue := request.Params.Arguments["issue"]
		if issue == "" {
			issue = "（未填写具体现象，先做常规 WAN 健康检查）"
		}
		text := `用户描述的故障：` + issue + `
请按只读排障流程检查这台路由器：
- 用 router_info 确认固件与配置状态。
- 用 read_resource 查看 interface、static_route、load_balance、online_detection、line_backup 等与线路相关的资源。
- 如果问题涉及流量，用 ip_traffic_stats 看当前流量，或提出抓包建议（capture_start 需要写入门控和用户确认）。
- 给出可能原因、验证步骤和影响最小的处理建议；没有得到用户明确同意前不要改配置。`
		return mcp.NewGetPromptResult("WAN 排障", []mcp.PromptMessage{
			mcp.NewPromptMessage(mcp.RoleUser, mcp.NewTextContent(text)),
		}), nil
	})

	s.mcp.AddPrompt(mcp.NewPrompt("block-site-for-host",
		mcp.WithPromptDescription("为指定内网主机配置网址过滤，禁止访问一组域名。"),
		mcp.WithArgument("host_ip", mcp.RequiredArgument(), mcp.ArgumentDescription("要限制的内网 IP，例如 192.168.0.36。")),
		mcp.WithArgument("domains", mcp.RequiredArgument(), mcp.ArgumentDescription("要封禁的域名，逗号分隔，例如 douyin.com,*.douyin.com,douyincdn.com。")),
	), func(_ context.Context, request mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		host := request.Params.Arguments["host_ip"]
		domains := request.Params.Arguments["domains"]
		text := `为内网主机 ` + host + ` 配置网址过滤，禁止访问以下域名：` + domains + `
步骤：
1. 用 read_resource 查看 ip_address、ip_group、website_group、website_filter、website_filter_settings 的现状。
2. 如果该 IP 已有地址对象就直接复用；没有就创建（ipgroup.rule_ipscope）。新建只包含该地址对象的 IP 组（ipgroup.rule_ipgroup，para 里需要 name、ip_proto、rule_scope、comment、flag=user、ref=0），不要复用含多台主机的组。
3. 新建网站组（websort.websort_list：textname、members、comment）。域名同时写裸域和 *. 子域；要封住整个应用时把相关 CDN/API 域名一起加入，并说明可能的连带影响。
4. 用 router_mutate 添加网址过滤规则（webfilter.webfilter_list）：group 是 IP 组名字符串，website 是网站组内部 key 的数组，allow=off，enable=on，time=Any，insert_index 为空串。字段不确定时先 describe_resource 核对。
5. 用 set 打开 webfilter.settings.enable=on，然后读回规则确认；测试目标主机是否被拦截、其它网站是否正常。
6. 保存前确认配置状态；记录新建对象的 name/key 和规则 id，并告诉用户如何撤销。
如果写工具返回 writes disabled，告诉用户需要把 TPLINK_MCP_ALLOW_WRITE 设为 true 并重启 MCP 服务。`
		return mcp.NewGetPromptResult("按主机封禁网站", []mcp.PromptMessage{
			mcp.NewPromptMessage(mcp.RoleUser, mcp.NewTextContent(text)),
		}), nil
	})

	s.mcp.AddPrompt(mcp.NewPrompt("capture-and-diagnose",
		mcp.WithPromptDescription("在路由器上做一次有过滤条件的抓包并分析结果。"),
		mcp.WithArgument("target", mcp.ArgumentDescription("抓包目标或现象，例如 源 IP 192.168.10.20 的 DNS 查询。")),
		mcp.WithArgument("seconds", mcp.ArgumentDescription("每段抓包秒数，默认 30。")),
	), func(_ context.Context, request mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		target := request.Params.Arguments["target"]
		if target == "" {
			target = "（未指定，先和用户确认要抓什么）"
		}
		seconds := request.Params.Arguments["seconds"]
		if seconds == "" {
			seconds = "30"
		}
		text := `抓包排查，目标/现象：` + target + `，每段时长：` + seconds + ` 秒。
- 抓包在路由器接口上进行，接口名可用 GE1/GE2/GE3（WAN）、10GE1（LAN）等，工具会映射为 ethX。interfaces=ALL 只覆盖 WAN/VPN 接口列表。
- 先用 read_resource interface 确认接口和网段；尽量加源/目的 CIDR、端口、协议过滤，避免全量抓包占满路由器内存。
- capture_start（confirm=true，写入门控需开启）；用 capture_status 轮询；需要提前结束时 capture_stop（confirm=true）。需要自动保存时设置 download_dir，长抓包可设置 segments 分段。
- 抓完后用 capture_download 或 capture_status 里的 downloads 获取 pcap 路径；如果本机有 tshark 或 python，再解析 DNS/SNI/重传等。
- 抓包是诊断动作，不改路由器配置。`
		return mcp.NewGetPromptResult("抓包并诊断", []mcp.PromptMessage{
			mcp.NewPromptMessage(mcp.RoleUser, mcp.NewTextContent(text)),
		}), nil
	})

	s.mcp.AddPrompt(mcp.NewPrompt("rollback-config",
		mcp.WithPromptDescription("说明并执行配置回滚，优先精确撤销，最后才整机恢复。"),
		mcp.WithArgument("backup_path", mcp.ArgumentDescription("要恢复的备份 .bin 路径（可选）。")),
	), func(_ context.Context, request mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		backupPath := request.Params.Arguments["backup_path"]
		if backupPath == "" {
			backupPath = "（未指定，可先用 config_backup 生成一份备份）"
		}
		text := `回滚路由器配置，参考备份路径：` + backupPath + `
- 先用 router_info 查看 configuration_state。
- 小幅改动优先精确回退（删除或停用本次新增的规则、对象），不要整机恢复。
- 需要用备份恢复时：确认备份文件是本设备导出的 .bin；先用 config_backup 留一份当前配置；再执行 config_restore（需要 TPLINK_MCP_ALLOW_WRITE=true、TPLINK_MCP_ALLOW_RESTORE=true、confirm=true、confirmation="RESTORE-CONFIG"）。恢复会让路由器重启、所有会话断开，并覆盖备份之后的全部配置变更——执行前必须单独向用户确认。
- 恢复后检查 router_info 和关键配置（port_forward、website_filter 等）。`
		return mcp.NewGetPromptResult("配置回滚", []mcp.PromptMessage{
			mcp.NewPromptMessage(mcp.RoleUser, mcp.NewTextContent(text)),
		}), nil
	})
}
