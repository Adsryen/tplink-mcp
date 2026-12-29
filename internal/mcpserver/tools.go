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
until save_config (or router_mutate with save=true) is called.`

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
	s := server.NewMCPServer("tplink-mcp", version,
		server.WithToolCapabilities(false),
		server.WithRecovery(),
		server.WithInstructions(instructions),
	)
	srv := &Server{mcp: s, backend: b}
	srv.registerTools()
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
}
