package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
)

func (s *Server) registerResources() {
	s.mcp.AddResource(mcp.NewResource("tplink://device/info", "设备信息",
		mcp.WithMIMEType("application/json"),
		mcp.WithResourceDescription("当前路由器型号、硬件/固件版本、能力模块和配置保存状态（只读，实时读取）。"),
	), s.handleDeviceInfoResource)

	s.mcp.AddResource(mcp.NewResource("tplink://catalog", "资源规格目录",
		mcp.WithMIMEType("application/json"),
		mcp.WithResourceDescription("TL-ER6220T 的全部资源规格摘要（名称、说明、分类、模式、模块/表、字段数）。"),
	), s.handleCatalogResource)

	s.mcp.AddResourceTemplate(mcp.NewResourceTemplate("tplink://catalog/{name}", "资源规格详情",
		mcp.WithTemplateMIMEType("application/json"),
		mcp.WithTemplateDescription("按资源名读取完整规格（字段、wire 名、枚举、读写属性）。"),
	), s.handleCatalogDetailResource)
}

func textResource(uri, text string) []mcp.ResourceContents {
	return []mcp.ResourceContents{&mcp.TextResourceContents{URI: uri, MIMEType: "application/json", Text: text}}
}

func (s *Server) handleDeviceInfoResource(ctx context.Context, request mcp.ReadResourceRequest) ([]mcp.ResourceContents, error) {
	info, err := s.backend.DeviceInfo(ctx)
	if err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return nil, err
	}
	return textResource(request.Params.URI, string(data)), nil
}

func (s *Server) handleCatalogResource(_ context.Context, request mcp.ReadResourceRequest) ([]mcp.ResourceContents, error) {
	specs := ListSpecs("", "", false)
	data, err := json.MarshalIndent(specs, "", "  ")
	if err != nil {
		return nil, err
	}
	return textResource(request.Params.URI, string(data)), nil
}

func (s *Server) handleCatalogDetailResource(_ context.Context, request mcp.ReadResourceRequest) ([]mcp.ResourceContents, error) {
	name := ""
	if request.Params.Arguments != nil {
		if value, ok := request.Params.Arguments["name"].(string); ok {
			name = value
		}
	}
	if name == "" {
		uri := request.Params.URI
		name = strings.TrimPrefix(strings.TrimPrefix(uri, "tplink://catalog/"), "/")
		if decoded, err := url.PathUnescape(name); err == nil {
			name = decoded
		}
	}
	spec, ok := FindSpec(name)
	if !ok {
		return nil, fmt.Errorf("unknown resource %q; read tplink://catalog for available names", name)
	}
	data, err := json.MarshalIndent(summarizeSpec(spec, true), "", "  ")
	if err != nil {
		return nil, err
	}
	return textResource(request.Params.URI, string(data)), nil
}
