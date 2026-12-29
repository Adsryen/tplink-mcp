// Package mcpserver exposes a TP-LINK TL-ER6220T router as MCP tools on top
// of the upstream SLP client and catalog packages.
package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Adsryen/tplink-mcp/internal/client"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

const instructions = `Manage a TP-LINK TL-ER6220T (v1) router through its local SLP API.
Read tools are always available. Writing requires TPLINK_MCP_ALLOW_WRITE=true on the server
and confirm=true on the call. Use list_resources / describe_resource to learn resource names,
wire fields, modes, and enums; prefer read_resource over router_query. Mutations are not saved
until save_config (or router_mutate with save=true) is called.
Traffic capture tools are capture_start, capture_status, capture_stop and capture_download.
They capture on the router's WAN/VPN interfaces. capture_start and capture_stop require the write
gate and confirm=true; capture_start returns immediately and the capture keeps running until its
time elapses or capture_stop is called. Download only after the capture is no longer running.`

// Server is an MCP server bound to one router.
type Server struct {
	mcp     *server.MCPServer
	backend *Backend
}

// New builds the MCP server. allowWrite=false keeps the client itself in
// read-only mode as a second line of defence behind the tool gate.
func New(cfg Config, version string) (*Server, error) {
	c, err := client.New(client.Config{
		Endpoint:       cfg.Endpoint,
		Username:       cfg.Username,
		Password:       cfg.Password,
		Insecure:       cfg.Insecure,
		AllowLegacyTLS: cfg.AllowLegacyTLS,
		ReadOnly:       !cfg.AllowWrite,
		Timeout:        cfg.Timeout,
	})
	if err != nil {
		return nil, err
	}
	b := NewBackend(c, cfg.AllowWrite)
	b.autoBackupEnabled = cfg.AutoBackup
	b.backupDir = cfg.BackupDir
	b.allowRestore = cfg.AllowRestore
	s := server.NewMCPServer("tplink-mcp", version,
		server.WithToolCapabilities(false),
		server.WithResourceCapabilities(false, false),
		server.WithPromptCapabilities(false),
		server.WithRecovery(),
		server.WithInstructions(instructions),
	)
	srv := &Server{mcp: s, backend: b}
	srv.registerTools()
	srv.registerResources()
	srv.registerPrompts()
	return srv, nil
}

// ServeStdio runs the MCP server over stdin/stdout until the process ends.
func (s *Server) ServeStdio() error {
	defer s.backend.Close()
	return server.ServeStdio(s.mcp)
}

// ServeHTTP runs the Streamable HTTP transport at /mcp on addr.
func (s *Server) ServeHTTP(ctx context.Context, addr string) error {
	defer s.backend.Close()
	streamable := server.NewStreamableHTTPServer(s.mcp, server.WithEndpointPath("/mcp"))
	mux := http.NewServeMux()
	mux.Handle("/mcp", streamable)
	httpSrv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	errCh := make(chan error, 1)
	go func() { errCh <- httpSrv.ListenAndServe() }()
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
		return nil
	}
}

func toolJSON(value any) (*mcp.CallToolResult, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to encode tool result: %v", err)), nil
	}
	return mcp.NewToolResultText(string(data)), nil
}

func toolError(err error) (*mcp.CallToolResult, error) {
	return mcp.NewToolResultError(err.Error()), nil
}

func parseJSONObject(raw string) (map[string]any, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil {
		return nil, fmt.Errorf("argument must be a JSON object: %v", err)
	}
	if object == nil {
		return nil, errors.New("argument must be a JSON object, not null")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, errors.New("argument must contain exactly one JSON object")
	}
	return object, nil
}

func (s *Server) registerTools() {
	b := s.backend

	s.mcp.AddTool(mcp.NewTool("router_info",
		mcp.WithDescription("Read router model, hardware/firmware versions, advertised capability modules, and the pending configuration status (unsaved changes)."),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		info, err := b.DeviceInfo(ctx)
		if err != nil {
			return toolError(err)
		}
		return toolJSON(info)
	})

	s.mcp.AddTool(mcp.NewTool("list_resources",
		mcp.WithDescription("List catalog resources known for the TL-ER6220T (network, security, advanced, system). Filter by keyword/category; include_fields adds wire field definitions."),
		mcp.WithString("query", mcp.Description("Optional keyword matched against name, description, and category.")),
		mcp.WithString("category", mcp.Description("Optional exact category filter, e.g. NETWORK, SECURITY, ADVANCED, SYSTEM.")),
		mcp.WithBoolean("include_fields", mcp.DefaultBool(false), mcp.Description("Include field definitions (name, wire name, kind, enum) for each resource.")),
		mcp.WithNumber("limit", mcp.DefaultNumber(0), mcp.Min(0), mcp.Description("Maximum number of resources to return; 0 means all.")),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		all := ListSpecs(request.GetString("query", ""), request.GetString("category", ""), request.GetBool("include_fields", false))
		total := len(all)
		if limit := request.GetInt("limit", 0); limit > 0 && len(all) > limit {
			all = all[:limit]
		}
		return toolJSON(map[string]any{"total": total, "returned": len(all), "resources": all})
	})

	s.mcp.AddTool(mcp.NewTool("describe_resource",
		mcp.WithDescription("Describe one catalog resource: mode (settings/entry/existing/ruleset), module/table/section, selectors, and every field with its wire name, kind, enum, and read/write flags."),
		mcp.WithString("name", mcp.Required(), mcp.Description("Resource name from list_resources, e.g. dhcp_server, interface, vpn.")),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		name, err := request.RequireString("name")
		if err != nil {
			return toolError(err)
		}
		spec, ok := FindSpec(name)
		if !ok {
			return toolError(fmt.Errorf("unknown resource %q; use list_resources to see available names", name))
		}
		return toolJSON(summarizeSpec(spec, true))
	})

	s.mcp.AddTool(mcp.NewTool("read_resource",
		mcp.WithDescription("Read live router state for one catalog resource. Settings resources return a flat wire-name -> value map; table resources return rows with stable ids. Use router_query for arbitrary raw get payloads."),
		mcp.WithString("name", mcp.Required(), mcp.Description("Resource name from list_resources.")),
		mcp.WithString("id", mcp.Description("Optional row id (or section name) to return a single table row.")),
		mcp.WithBoolean("raw", mcp.DefaultBool(false), mcp.Description("For settings resources, return the full module response instead of the catalog field map.")),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		name, err := request.RequireString("name")
		if err != nil {
			return toolError(err)
		}
		result, err := b.ReadResource(ctx, name, request.GetString("id", ""), request.GetBool("raw", false))
		if err != nil {
			return toolError(err)
		}
		return toolJSON(result)
	})

	s.mcp.AddTool(mcp.NewTool("router_query",
		mcp.WithDescription(`Send a raw SLP get request (payload is the JSON object sent after method=get is added). Example: {"system":{"name":"cfg_status"}}.`),
		mcp.WithString("payload", mcp.Required(), mcp.Description(`JSON object of SLP modules/sections, e.g. {"device_info":{"name":"info"}}.`)),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		raw, err := request.RequireString("payload")
		if err != nil {
			return toolError(err)
		}
		payload, err := parseJSONObject(raw)
		if err != nil {
			return toolError(err)
		}
		result, err := b.RawQuery(ctx, payload)
		if err != nil {
			return toolError(err)
		}
		return toolJSON(result)
	})

	s.mcp.AddTool(mcp.NewTool("router_mutate",
		mcp.WithDescription("Send a raw SLP write request (method set/add/delete/do). Requires the server write gate TPLINK_MCP_ALLOW_WRITE=true and confirm=true. Changes are in the running config only unless save=true."),
		mcp.WithString("payload", mcp.Required(), mcp.Description(`JSON object including "method", e.g. {"method":"set","system":{"name":"hostname","hostname":"er6220"}}.`)),
		mcp.WithBoolean("save", mcp.DefaultBool(false), mcp.Description("Persist the whole pending configuration after a successful mutation (same as calling save_config).")),
		mcp.WithBoolean("confirm", mcp.DefaultBool(false), mcp.Description("Must be true to acknowledge the write.")),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(true),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if !request.GetBool("confirm", false) {
			return toolError(errors.New("confirm=true is required for write operations"))
		}
		raw, err := request.RequireString("payload")
		if err != nil {
			return toolError(err)
		}
		payload, err := parseJSONObject(raw)
		if err != nil {
			return toolError(err)
		}
		save := request.GetBool("save", false)
		result, err := b.RawMutate(ctx, payload, save)
		if err != nil {
			return toolError(err)
		}
		return toolJSON(map[string]any{"result": result, "saved": save})
	})

	s.mcp.AddTool(mcp.NewTool("save_config",
		mcp.WithDescription("Persist the router's entire pending configuration. Requires TPLINK_MCP_ALLOW_WRITE=true and confirm=true. This also saves changes made outside this server."),
		mcp.WithBoolean("confirm", mcp.DefaultBool(false), mcp.Description("Must be true to acknowledge saving the running configuration.")),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if !request.GetBool("confirm", false) {
			return toolError(errors.New("confirm=true is required for save_config"))
		}
		if err := b.SaveConfig(ctx); err != nil {
			return toolError(err)
		}
		return toolJSON(map[string]any{"saved": true})
	})

	s.mcp.AddTool(mcp.NewTool("capture_start",
		mcp.WithDescription("Start a traffic capture on the router's WAN/VPN interfaces via SLP capture.start and return immediately. Requires TPLINK_MCP_ALLOW_WRITE=true and confirm=true. Poll capture_status, stop with capture_stop, then download with capture_download. The router limits duration and file size by available capture memory, so prefer filters or segments for long, busy captures."),
		mcp.WithString("interfaces", mcp.DefaultString("ALL"), mcp.Description("Interfaces to capture: ALL (default) or one WAN/VPN interface name such as GE1.")),
		mcp.WithString("direction", mcp.DefaultString("BOTH"), mcp.Enum("BOTH", "RX", "TX", "RX,TX"), mcp.Description("Traffic direction: BOTH (RX and TX), RX (inbound), or TX (outbound).")),
		mcp.WithNumber("time_seconds", mcp.DefaultNumber(180), mcp.Min(1), mcp.Max(86400), mcp.Description("Capture duration in seconds (default 180, maximum 86400). The web UI caps this at 180, but the SLP interface accepts larger values; actual duration is bounded by router capture memory.")),
		mcp.WithString("src_cidr", mcp.Description("Optional source IP/CIDR filter, e.g. 192.168.0.36/32 or 192.168.0.0/24. Leave empty for no filter.")),
		mcp.WithString("dst_cidr", mcp.Description("Optional destination IP/CIDR filter, same format as src_cidr.")),
		mcp.WithNumber("src_port", mcp.Min(0), mcp.Max(65535), mcp.Description("Optional source port filter (1-65535); omit or 0 for no filter.")),
		mcp.WithNumber("dst_port", mcp.Min(0), mcp.Max(65535), mcp.Description("Optional destination port filter (1-65535); omit or 0 for no filter.")),
		mcp.WithString("protocol", mcp.DefaultString("ALL"), mcp.Enum("ALL", "TCP", "UDP", "ICMP"), mcp.Description("Optional protocol filter (default ALL).")),
		mcp.WithNumber("segments", mcp.DefaultNumber(1), mcp.Min(1), mcp.Max(60), mcp.Description("Number of capture segments (default 1, max 60). Each segment lasts time_seconds; segments > 1 requires download_dir.")),
		mcp.WithString("download_dir", mcp.Description("Optional local directory; each finished segment is downloaded there as capture-<timestamp>-segNN.pcap.")),
		mcp.WithBoolean("confirm", mcp.DefaultBool(false), mcp.Description("Must be true to acknowledge starting the capture.")),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(false),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if !request.GetBool("confirm", false) {
			return toolError(errors.New("confirm=true is required for capture_start"))
		}
		result, err := b.CaptureStart(ctx, CaptureOptions{
			Interfaces:  request.GetString("interfaces", "ALL"),
			Direction:   request.GetString("direction", "BOTH"),
			TimeSeconds: request.GetInt("time_seconds", 180),
			SrcCIDR:     request.GetString("src_cidr", ""),
			DstCIDR:     request.GetString("dst_cidr", ""),
			SrcPort:     request.GetInt("src_port", 0),
			DstPort:     request.GetInt("dst_port", 0),
			Protocol:    request.GetString("protocol", "ALL"),
			Segments:    request.GetInt("segments", 1),
			DownloadDir: request.GetString("download_dir", ""),
		})
		if err != nil {
			return toolError(err)
		}
		return toolJSON(result)
	})

	s.mcp.AddTool(mcp.NewTool("capture_status",
		mcp.WithDescription("Read the router capture state (capture_status 1 = capturing, 0 = idle) and the state of this server's most recent capture.start request. Read-only."),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		result, err := b.CaptureStatus(ctx)
		if err != nil {
			return toolError(err)
		}
		return toolJSON(result)
	})

	s.mcp.AddTool(mcp.NewTool("capture_stop",
		mcp.WithDescription("Stop the running router capture via SLP capture.stop and wait briefly until capture_status returns to 0. Requires TPLINK_MCP_ALLOW_WRITE=true and confirm=true."),
		mcp.WithBoolean("confirm", mcp.DefaultBool(false), mcp.Description("Must be true to acknowledge stopping the capture.")),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if !request.GetBool("confirm", false) {
			return toolError(errors.New("confirm=true is required for capture_stop"))
		}
		result, err := b.CaptureStop(ctx)
		if err != nil {
			return toolError(err)
		}
		return toolJSON(result)
	})

	s.mcp.AddTool(mcp.NewTool("capture_download",
		mcp.WithDescription("Download the current router capture file (router's /admin/system/download_capture) to a local path after the capture has stopped, and verify the pcap/pcapng file header. Refuses while capture_status is 1."),
		mcp.WithString("output_path", mcp.Description("Optional local destination path. Defaults to a timestamped .pcap file in the OS temp directory.")),
		mcp.WithBoolean("overwrite", mcp.DefaultBool(false), mcp.Description("Replace output_path when it already exists (default false).")),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(false),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		result, err := b.CaptureDownload(ctx, request.GetString("output_path", ""), request.GetBool("overwrite", false))
		if err != nil {
			return toolError(err)
		}
		return toolJSON(result)
	})

	s.mcp.AddTool(mcp.NewTool("config_backup",
		mcp.WithDescription("Download the router configuration archive (.bin) to a local file and return its path, size, and SHA-256. Works in read-only mode. With no output_path it saves under the backup directory (default ~/.tplink-mcp/backups, override with TPLINK_MCP_BACKUP_DIR)."),
		mcp.WithString("output_path", mcp.Description("Optional local destination file path.")),
		mcp.WithBoolean("overwrite", mcp.DefaultBool(false), mcp.Description("Replace output_path when it already exists (default false).")),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(false),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		result, err := b.ConfigBackup(ctx, request.GetString("output_path", ""), request.GetBool("overwrite", false))
		if err != nil {
			return toolError(err)
		}
		return toolJSON(result)
	})

	s.mcp.AddTool(mcp.NewTool("config_restore",
		mcp.WithDescription("Upload a saved configuration archive (.bin) to restore the router. The router reboots and the connection drops. Requires TPLINK_MCP_ALLOW_WRITE=true, TPLINK_MCP_ALLOW_RESTORE=true, confirm=true and confirmation exactly \"RESTORE-CONFIG\". A safety backup of the current configuration is saved first."),
		mcp.WithString("backup_path", mcp.Required(), mcp.Description("Local path to the .bin file to restore.")),
		mcp.WithBoolean("confirm", mcp.DefaultBool(false), mcp.Description("Must be true to acknowledge the restore.")),
		mcp.WithString("confirmation", mcp.Description("Must be exactly RESTORE-CONFIG to acknowledge that the router will reboot and overwrite its configuration.")),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(true),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if !request.GetBool("confirm", false) {
			return toolError(errors.New("confirm=true is required for config_restore"))
		}
		result, err := b.ConfigRestore(ctx, request.GetString("backup_path", ""), request.GetString("confirmation", ""))
		if err != nil {
			return toolError(err)
		}
		return toolJSON(result)
	})

	s.mcp.AddTool(mcp.NewTool("ip_traffic_stats",
		mcp.WithDescription("Return the busiest IPs by current throughput from the router's IP traffic statistics (ipstat_list). The 8000+ row table is sorted by rx+tx and trimmed. Rates are KB/s. Read-only."),
		mcp.WithNumber("limit", mcp.DefaultNumber(20), mcp.Min(1), mcp.Max(200), mcp.Description("Maximum rows to return (default 20, max 200).")),
		mcp.WithNumber("min_kBps", mcp.DefaultNumber(0), mcp.Min(0), mcp.Description("Only include IPs whose rx+tx is at least this many KB/s.")),
		mcp.WithString("ip_prefix", mcp.Description("Optional IP prefix filter, e.g. 192.168.0.")),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		result, err := b.IPTrafficStats(ctx, request.GetInt("limit", 20), request.GetFloat("min_kBps", 0), request.GetString("ip_prefix", ""))
		if err != nil {
			return toolError(err)
		}
		return toolJSON(result)
	})

	s.mcp.AddTool(mcp.NewTool("session_limit_monitor",
		mcp.WithDescription("Read session_limits.limit_stat: per-IP current/maximum connection counts from the router's 会话监控 page. Rows exist only for IP groups that have a session-limit rule. Read-only."),
		mcp.WithNumber("limit", mcp.DefaultNumber(100), mcp.Min(1), mcp.Max(500), mcp.Description("Maximum rows to return (default 100, max 500).")),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		result, err := b.SessionLimitMonitor(ctx, request.GetInt("limit", 100))
		if err != nil {
			return toolError(err)
		}
		return toolJSON(result)
	})

	s.mcp.AddTool(mcp.NewTool("write_resource",
		mcp.WithDescription("Build a spec-aware write payload and optionally send it. Supports action=set for settings resources and action=add for entry/ruleset rows. Values use catalog field names or wire names; required fields, enums and basic formats are validated and known firmware defaults (IP group ip_proto/flag/ref, webfilter group string and time=Any, etc.) are filled. dry_run defaults to true and only returns the payload; set dry_run=false with confirm=true to write. Writes use router_mutate's automatic backup."),
		mcp.WithString("name", mcp.Required(), mcp.Description("Resource name from list_resources.")),
		mcp.WithString("action", mcp.Required(), mcp.Enum("set", "add"), mcp.Description("set = settings resource; add = new entry/ruleset row.")),
		mcp.WithString("values", mcp.Required(), mcp.Description("JSON object of field values, e.g. {\"enabled\": true} for a settings resource or {\"name\": \"x\", \"members\": [...]} for a new row.")),
		mcp.WithBoolean("dry_run", mcp.DefaultBool(true), mcp.Description("When true (default) only build and return the payload without sending anything.")),
		mcp.WithBoolean("confirm", mcp.DefaultBool(false), mcp.Description("Must be true when dry_run=false.")),
		mcp.WithBoolean("save", mcp.DefaultBool(false), mcp.Description("Persist pending configuration after a real write.")),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(false),
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		name, err := request.RequireString("name")
		if err != nil {
			return toolError(err)
		}
		action, err := request.RequireString("action")
		if err != nil {
			return toolError(err)
		}
		rawValues, err := request.RequireString("values")
		if err != nil {
			return toolError(err)
		}
		values, err := parseJSONObject(rawValues)
		if err != nil {
			return toolError(err)
		}
		dryRun := request.GetBool("dry_run", true)
		if !dryRun && !request.GetBool("confirm", false) {
			return toolError(errors.New("confirm=true is required when dry_run=false"))
		}
		result, err := b.WriteResource(ctx, name, action, values, dryRun, request.GetBool("save", false))
		if err != nil {
			return toolError(err)
		}
		return toolJSON(result)
	})
}
