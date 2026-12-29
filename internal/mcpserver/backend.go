package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/Adsryen/tplink-mcp/internal/catalog"
	"github.com/Adsryen/tplink-mcp/internal/client"
)

// Backend wraps the SLP client with the spec-driven read helpers extracted
// from the upstream Terraform provider, plus capability discovery.
type Backend struct {
	client            *client.Client
	allowWrite        bool
	mu                sync.Mutex
	discovered        bool
	model             string
	hardware          string
	firmware          string
	capabilities      map[string]bool
	captureMu         sync.Mutex
	captureTask       *captureTask
	autoBackupEnabled bool
	backupDir         string
	allowRestore      bool
}

func NewBackend(c *client.Client, allowWrite bool) *Backend {
	return &Backend{client: c, allowWrite: allowWrite, capabilities: map[string]bool{}}
}

func (b *Backend) AllowWrite() bool { return b.allowWrite }

func (b *Backend) Close() { b.client.Close() }

func wireString(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	default:
		return fmt.Sprint(v)
	}
}

func wireInt(v any) int64 { n, _ := strconv.ParseInt(wireString(v), 10, 64); return n }

func wireName(f catalog.Field) string {
	if f.Wire != "" {
		return f.Wire
	}
	return f.Name
}

func mergeMaps(base, overlay map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range overlay {
		out[k] = v
	}
	return out
}

func (b *Backend) discover(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.discovered {
		return nil
	}
	info, err := b.client.Query(ctx, map[string]any{"device_info": map[string]any{"name": "info"}})
	if err != nil {
		return err
	}
	d, _ := info["device_info"].(map[string]any)
	v, _ := d["info"].(map[string]any)
	b.model = wireString(v["device_model"])
	b.hardware = wireString(v["hw_version"])
	b.firmware = wireString(v["sw_version"])

	features, err := b.client.Query(ctx, map[string]any{"function": map[string]any{"name": "new_module_spec"}})
	if err != nil {
		return err
	}
	d, _ = features["function"].(map[string]any)
	v, _ = d["new_module_spec"].(map[string]any)
	caps := map[string]bool{}
	if list, ok := v["new_module_list"].([]any); ok {
		for _, name := range list {
			caps[wireString(name)] = true
		}
	}
	b.capabilities = caps
	b.discovered = true
	return nil
}

func (b *Backend) checkCapability(ctx context.Context, s catalog.Spec) error {
	if err := b.discover(ctx); err != nil {
		return err
	}
	b.mu.Lock()
	supported := b.capabilities[s.Capability]
	b.mu.Unlock()
	if s.Capability != "" && !supported {
		return fmt.Errorf("%s requires device capability %s, which this firmware does not expose", s.Name, s.Capability)
	}
	return nil
}

func (b *Backend) resolveSpec(ctx context.Context, s catalog.Spec) (catalog.Spec, error) {
	if err := b.checkCapability(ctx, s); err != nil {
		return s, err
	}
	if s.Resolve != nil {
		return s.Resolve(ctx, b.client, s)
	}
	return s, nil
}

// DeviceInfo is the router identity plus the capabilities the firmware advertises.
type DeviceInfo struct {
	Model              string         `json:"model"`
	HardwareVersion    string         `json:"hardware_version"`
	FirmwareVersion    string         `json:"firmware_version"`
	SupportedModel     bool           `json:"supported_model"`
	Capabilities       []string       `json:"capabilities"`
	ConfigurationState map[string]any `json:"configuration_state"`
}

func (b *Backend) DeviceInfo(ctx context.Context) (*DeviceInfo, error) {
	var info *DeviceInfo
	err := b.client.WithLock(ctx, func() error {
		if err := b.discover(ctx); err != nil {
			return err
		}
		status, err := b.client.Query(ctx, map[string]any{"system": map[string]any{"name": "cfg_status"}})
		if err != nil {
			return err
		}
		b.mu.Lock()
		model, hardware, firmware := b.model, b.hardware, b.firmware
		caps := make([]string, 0, len(b.capabilities))
		for name := range b.capabilities {
			caps = append(caps, name)
		}
		b.mu.Unlock()
		sort.Strings(caps)
		state, _ := status["system"].(map[string]any)
		cfgStatus, _ := state["cfg_status"].(map[string]any)
		info = &DeviceInfo{
			Model:              model,
			HardwareVersion:    hardware,
			FirmwareVersion:    firmware,
			SupportedModel:     strings.EqualFold(model, "TL-ER6220T") && hardware == "1.0",
			Capabilities:       caps,
			ConfigurationState: cfgStatus,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return info, nil
}

// FieldSummary is a compact, model-readable description of a catalog field.
type FieldSummary struct {
	Name        string         `json:"name"`
	Wire        string         `json:"wire"`
	Kind        string         `json:"kind"`
	Description string         `json:"description,omitempty"`
	Required    bool           `json:"required,omitempty"`
	ReadOnly    bool           `json:"read_only,omitempty"`
	Sensitive   bool           `json:"sensitive,omitempty"`
	WriteOnly   bool           `json:"write_only,omitempty"`
	Default     any            `json:"default,omitempty"`
	Enum        []string       `json:"enum,omitempty"`
	Format      string         `json:"format,omitempty"`
	Separator   string         `json:"separator,omitempty"`
	Fields      []FieldSummary `json:"fields,omitempty"`
}

func summarizeFields(fields []catalog.Field) []FieldSummary {
	out := make([]FieldSummary, 0, len(fields))
	for _, f := range fields {
		s := FieldSummary{
			Name:        f.Name,
			Wire:        wireName(f),
			Kind:        string(f.Kind),
			Description: f.Description,
			Required:    f.Required,
			ReadOnly:    f.ReadOnly,
			Sensitive:   f.Sensitive,
			WriteOnly:   f.WriteOnly,
			Default:     f.Default,
			Enum:        f.Enum,
			Format:      f.Format,
			Separator:   f.Separator,
		}
		if len(f.Fields) > 0 {
			s.Fields = summarizeFields(f.Fields)
		}
		out = append(out, s)
	}
	return out
}

// SpecSummary describes one catalog resource.
type SpecSummary struct {
	Name           string         `json:"name"`
	Description    string         `json:"description"`
	Category       string         `json:"category,omitempty"`
	Mode           string         `json:"mode"`
	Module         string         `json:"module,omitempty"`
	Table          string         `json:"table,omitempty"`
	Section        string         `json:"section,omitempty"`
	Capability     string         `json:"capability,omitempty"`
	DataSourceOnly bool           `json:"data_source_only,omitempty"`
	FieldCount     int            `json:"field_count"`
	Fields         []FieldSummary `json:"fields,omitempty"`
}

func summarizeSpec(s catalog.Spec, includeFields bool) SpecSummary {
	out := SpecSummary{
		Name:           s.Name,
		Description:    s.Description,
		Category:       s.Category,
		Mode:           string(s.Mode),
		Module:         s.Module,
		Table:          s.Table,
		Section:        s.Section,
		Capability:     s.Capability,
		DataSourceOnly: s.DataSourceOnly,
		FieldCount:     len(s.Fields),
	}
	if includeFields {
		out.Fields = summarizeFields(s.Fields)
	}
	return out
}

// FindSpec returns the catalog resource with the given name (case-insensitive).
func FindSpec(name string) (catalog.Spec, bool) {
	normalized := strings.ToLower(strings.TrimSpace(name))
	for _, s := range catalog.All() {
		if strings.ToLower(s.Name) == normalized {
			return s, true
		}
	}
	return catalog.Spec{}, false
}

// ListSpecs returns catalog resources, optionally filtered by a keyword that
// matches name, description, or category.
func ListSpecs(keyword, category string, includeFields bool) []SpecSummary {
	keyword = strings.ToLower(strings.TrimSpace(keyword))
	category = strings.ToLower(strings.TrimSpace(category))
	out := make([]SpecSummary, 0, 64)
	for _, s := range catalog.All() {
		if category != "" && !strings.EqualFold(s.Category, category) {
			continue
		}
		if keyword != "" {
			haystack := strings.ToLower(s.Name + " " + s.Description + " " + s.Category)
			if !strings.Contains(haystack, keyword) {
				continue
			}
		}
		out = append(out, summarizeSpec(s, includeFields))
	}
	return out
}

// Row is one table row returned by the router.
type Row struct {
	ID      string         `json:"id"`
	Section string         `json:"section,omitempty"`
	Data    map[string]any `json:"data"`
}

// ReadResult is the output of read_resource.
type ReadResult struct {
	Name     string         `json:"name"`
	Mode     string         `json:"mode"`
	Data     map[string]any `json:"data,omitempty"`
	Rows     []Row          `json:"rows,omitempty"`
	RowCount *int           `json:"row_count,omitempty"`
}

func rowIdentity(s catalog.Spec, section string, data map[string]any) (string, error) {
	if len(s.IDFields) > 0 {
		parts := make([]string, len(s.IDFields))
		for i, key := range s.IDFields {
			v, ok := data[key]
			if list, yes := v.([]any); yes && len(list) == 1 {
				v = list[0]
			}
			if list, yes := v.([]string); yes && len(list) == 1 {
				v = list[0]
			}
			if !ok || wireString(v) == "" {
				return "", fmt.Errorf("missing composite identity field %s", key)
			}
			parts[i] = url.PathEscape(wireString(v))
		}
		return strings.Join(parts, "/"), nil
	}
	if s.IDField != "" {
		if v, ok := data[s.IDField]; ok && wireString(v) != "" {
			return wireString(v), nil
		}
		return "", fmt.Errorf("device omitted identity field %s", s.IDField)
	}
	if section != "" {
		return section, nil
	}
	if n := wireString(data[".name"]); n != "" {
		return n, nil
	}
	return "", fmt.Errorf("device omitted row section identity")
}

func (b *Backend) readSettings(ctx context.Context, s catalog.Spec, raw bool) (map[string]any, error) {
	sections := []string{s.Section}
	seen := map[string]bool{s.Section: true}
	for _, f := range s.Fields {
		if f.Section != "" && !seen[f.Section] {
			sections = append(sections, f.Section)
			seen[f.Section] = true
		}
	}
	var names any = s.Section
	if len(sections) > 1 {
		names = sections
	}
	query := mergeMaps(s.Query, map[string]any{"name": names})
	response, err := b.client.Query(ctx, map[string]any{s.Module: query})
	if err != nil {
		return nil, err
	}
	module, ok := response[s.Module].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("device response omitted module %s", s.Module)
	}
	if raw {
		return module, nil
	}
	base, ok := module[s.Section].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("device response omitted section %s.%s", s.Module, s.Section)
	}
	out := map[string]any{}
	for _, f := range s.Fields {
		if f.WriteOnly {
			continue
		}
		key := wireName(f)
		if f.Section != "" {
			sec, ok := module[f.Section].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("device response omitted section %s.%s", s.Module, f.Section)
			}
			if v, exists := sec[key]; exists {
				out[key] = v
			}
			continue
		}
		if v, exists := base[key]; exists {
			out[key] = v
		}
	}
	return out, nil
}

func (b *Backend) readRows(ctx context.Context, s catalog.Spec) ([]Row, error) {
	if s.ReadRows != nil {
		raw, err := s.ReadRows(ctx, b.client, s)
		if err != nil {
			return nil, err
		}
		rows := make([]Row, 0, len(raw))
		for _, data := range raw {
			section := wireString(data[".name"])
			id, err := rowIdentity(s, section, data)
			if err != nil {
				return nil, err
			}
			rows = append(rows, Row{ID: id, Section: section, Data: data})
		}
		return rows, nil
	}
	query := mergeMaps(s.Query, map[string]any{"table": s.Table})
	if len(s.Filter) > 0 {
		if _, ok := query["filter"]; !ok {
			query["filter"] = []any{s.Filter}
		}
	}
	rows := make([]Row, 0)
	seen := map[string]bool{}
	for page := 0; page < 10000; page++ {
		response, err := b.client.Query(ctx, map[string]any{s.Module: query})
		if err != nil {
			return nil, err
		}
		module, ok := response[s.Module].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("device response omitted module %s", s.Module)
		}
		raw, present := module[s.Table]
		if !present {
			return nil, fmt.Errorf("device response omitted table %s.%s", s.Module, s.Table)
		}
		items, ok := raw.([]any)
		if raw == nil {
			items = []any{}
			ok = true
		}
		if !ok {
			return nil, fmt.Errorf("device returned a non-list for %s.%s", s.Module, s.Table)
		}
		added := 0
		for _, item := range items {
			entry, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("device returned a malformed row in %s", s.Table)
			}
			section := ""
			data := entry
			if len(entry) == 1 {
				for key, value := range entry {
					if fields, yes := value.(map[string]any); yes {
						section = key
						data = fields
					}
				}
			}
			id, err := rowIdentity(s, section, data)
			if err != nil {
				if s.DataSourceOnly {
					id = fmt.Sprintf("row-%d", len(rows))
				} else {
					return nil, fmt.Errorf("%s: %w", s.Name, err)
				}
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			rows = append(rows, Row{ID: id, Section: section, Data: data})
			added++
		}
		count := int64(len(rows))
		if counts, ok := module["count"].(map[string]any); ok {
			if v, exists := counts[s.Table]; exists {
				count = wireInt(v)
			}
		}
		if int64(len(rows)) >= count {
			break
		}
		if added == 0 {
			return nil, fmt.Errorf("device pagination did not advance for %s; refusing to use an incomplete table", s.Table)
		}
		para, _ := query["para"].(map[string]any)
		query["para"] = mergeMaps(para, map[string]any{"start": len(rows), "end": len(rows) + 99})
		if page == 9999 {
			return nil, fmt.Errorf("device table exceeded pagination limit")
		}
	}
	if s.Mode == catalog.Ruleset {
		sort.SliceStable(rows, func(i, j int) bool {
			a, aok := rows[i].Data[".index"]
			b, bok := rows[j].Data[".index"]
			return aok && bok && wireInt(a) < wireInt(b)
		})
	}
	return rows, nil
}

// ReadResource reads a catalog resource. Rows can be narrowed with id; raw
// returns the full module response for settings resources.
func (b *Backend) ReadResource(ctx context.Context, name, id string, raw bool) (*ReadResult, error) {
	spec, ok := FindSpec(name)
	if !ok {
		return nil, fmt.Errorf("unknown resource %q; use list_resources to see available names", name)
	}
	var result *ReadResult
	err := b.client.WithLock(ctx, func() error {
		s, err := b.resolveSpec(ctx, spec)
		if err != nil {
			return err
		}
		if s.Mode == catalog.Settings {
			data, err := b.readSettings(ctx, s, raw)
			if err != nil {
				return err
			}
			result = &ReadResult{Name: s.Name, Mode: string(s.Mode), Data: data}
			return nil
		}
		rows, err := b.readRows(ctx, s)
		if err != nil {
			return err
		}
		if id != "" {
			filtered := make([]Row, 0, 1)
			for _, row := range rows {
				if row.ID == id || row.Section != "" && row.Section == id {
					filtered = append(filtered, row)
				}
			}
			rows = filtered
		}
		count := len(rows)
		result = &ReadResult{Name: s.Name, Mode: string(s.Mode), Rows: rows, RowCount: &count}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// RawQuery sends a get request to the router exactly as given.
func (b *Backend) RawQuery(ctx context.Context, payload map[string]any) (map[string]any, error) {
	return b.client.Query(ctx, payload)
}

// RawMutate sends a write request. save persists the whole pending
// configuration; both are refused unless the write gate is open.
func (b *Backend) RawMutate(ctx context.Context, payload map[string]any, save bool) (map[string]any, error) {
	if !b.allowWrite {
		return nil, fmt.Errorf("writes are disabled; start the server with TPLINK_MCP_ALLOW_WRITE=true to enable set/add/delete/do and save")
	}
	method, _ := payload["method"].(string)
	switch method {
	case "set", "add", "delete", "do":
	default:
		return nil, fmt.Errorf("payload.method must be one of set, add, delete, do")
	}
	if _, err := b.autoBackup(ctx); err != nil {
		return nil, fmt.Errorf("automatic backup before write failed, write aborted: %w", err)
	}
	var response map[string]any
	err := b.client.WithLock(ctx, func() error {
		result, err := b.client.Mutate(ctx, payload)
		if err != nil {
			return err
		}
		response = result
		if save {
			return b.client.Save(ctx)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return response, nil
}

// SaveConfig persists the router's pending configuration.
func (b *Backend) SaveConfig(ctx context.Context) error {
	if !b.allowWrite {
		return fmt.Errorf("writes are disabled; start the server with TPLINK_MCP_ALLOW_WRITE=true to enable save")
	}
	if _, err := b.autoBackup(ctx); err != nil {
		return fmt.Errorf("automatic backup before save failed, save aborted: %w", err)
	}
	return b.client.WithLock(ctx, func() error { return b.client.Save(ctx) })
}
