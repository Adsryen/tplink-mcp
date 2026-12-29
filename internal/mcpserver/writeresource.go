package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Adsryen/tplink-mcp/internal/catalog"
)

func fieldLookup(spec catalog.Spec) map[string]*catalog.Field {
	lookup := map[string]*catalog.Field{}
	for i := range spec.Fields {
		field := &spec.Fields[i]
		lookup[field.Name] = field
		if wire := wireName(*field); wire != "" {
			lookup[wire] = field
		}
	}
	return lookup
}

func boolWireValue(field catalog.Field, value bool) string {
	if value {
		if field.TrueValue != "" {
			return field.TrueValue
		}
		return "1"
	}
	if field.FalseValue != "" {
		return field.FalseValue
	}
	return "0"
}

func normalizeFieldValue(field catalog.Field, raw any) (any, error) {
	if raw == nil {
		return nil, errors.New("value must not be null")
	}
	if field.Encode != nil {
		return nil, fmt.Errorf("field %s has firmware-specific encoding; use router_mutate with the wire value", field.Name)
	}
	switch field.Kind {
	case catalog.Bool:
		value, ok := raw.(bool)
		if !ok {
			switch text := strings.ToLower(strings.TrimSpace(wireString(raw))); text {
			case "true", "on", "1", "yes", "enable", "enabled", "bind":
				if field.TrueValue != "" && text == strings.ToLower(field.TrueValue) {
					return field.TrueValue, nil
				}
				return boolWireValue(field, true), nil
			case "false", "off", "0", "no", "disable", "disabled", "unbind":
				return boolWireValue(field, false), nil
			default:
				if field.TrueValue != "" && text == strings.ToLower(field.TrueValue) {
					return field.TrueValue, nil
				}
				if field.FalseValue != "" && text == strings.ToLower(field.FalseValue) {
					return field.FalseValue, nil
				}
				return nil, fmt.Errorf("expected a boolean for %s", field.Name)
			}
		}
		_ = value
		return boolWireValue(field, raw.(bool)), nil
	case catalog.Int:
		var (
			number int64
			err    error
		)
		switch typed := raw.(type) {
		case json.Number:
			number, err = typed.Int64()
		case float64:
			number = int64(typed)
		case int:
			number = int64(typed)
		case int64:
			number = typed
		case string:
			number, err = strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		default:
			err = errors.New("not a number")
		}
		if err != nil {
			return nil, fmt.Errorf("expected an integer for %s", field.Name)
		}
		if field.Max > field.Min && (number < field.Min || number > field.Max) {
			return nil, fmt.Errorf("%s must be between %d and %d", field.Name, field.Min, field.Max)
		}
		return strconv.FormatInt(number, 10), nil
	case catalog.StringList, catalog.StringSet:
		var values []any
		switch typed := raw.(type) {
		case []any:
			values = typed
		case []string:
			values = make([]any, len(typed))
			for i, item := range typed {
				values[i] = item
			}
		case string:
			if field.Separator != "" && typed != "" {
				for _, part := range strings.Split(typed, field.Separator) {
					values = append(values, part)
				}
			} else if typed != "" {
				values = []any{typed}
			}
		default:
			return nil, fmt.Errorf("expected a list or string for %s", field.Name)
		}
		if values == nil {
			values = []any{}
		}
		for i, item := range values {
			text, ok := item.(string)
			if !ok {
				if _, isNumber := item.(json.Number); isNumber {
					text = wireString(item)
				} else {
					return nil, fmt.Errorf("%s item %d must be a string", field.Name, i)
				}
			}
			if field.MaxLength > 0 && utf8.RuneCountInString(text) > field.MaxLength {
				return nil, fmt.Errorf("%s item %d exceeds maximum length %d", field.Name, i, field.MaxLength)
			}
			values[i] = text
		}
		return values, nil
	case catalog.Object, catalog.ObjectList, catalog.ObjectSet:
		return raw, nil
	default:
		text, ok := raw.(string)
		if !ok {
			if _, isNumber := raw.(json.Number); isNumber {
				text = wireString(raw)
			} else {
				return nil, fmt.Errorf("expected a string for %s", field.Name)
			}
		}
		if len(field.Enum) > 0 {
			allowed := false
			for _, option := range field.Enum {
				if text == option {
					allowed = true
					break
				}
			}
			if !allowed {
				return nil, fmt.Errorf("%s must be one of %s", field.Name, strings.Join(field.Enum, ", "))
			}
		}
		if field.MaxLength > 0 && utf8.RuneCountInString(text) > field.MaxLength {
			return nil, fmt.Errorf("%s exceeds maximum length %d", field.Name, field.MaxLength)
		}
		if field.Format != "" {
			if err := validateFieldFormat(field.Format, text); err != nil {
				return nil, fmt.Errorf("%s: %w", field.Name, err)
			}
		}
		return text, nil
	}
}

func validateFieldFormat(format, text string) error {
	switch format {
	case "ipv4":
		ip := net.ParseIP(text)
		if ip == nil || ip.To4() == nil {
			return errors.New("not a valid IPv4 address")
		}
	case "ipv6":
		ip := net.ParseIP(text)
		if ip == nil || ip.To4() != nil {
			return errors.New("not a valid IPv6 address")
		}
	case "ip":
		if net.ParseIP(text) == nil {
			return errors.New("not a valid IP address")
		}
	case "cidr":
		if _, _, err := net.ParseCIDR(text); err != nil {
			return errors.New("not a valid CIDR")
		}
	case "mac":
		if _, err := net.ParseMAC(text); err != nil {
			return errors.New("not a valid MAC address")
		}
	}
	return nil
}

func writerModule(spec catalog.Spec) string {
	if spec.WriteModule != "" {
		return spec.WriteModule
	}
	return spec.Module
}

func buildSettingsSetPayload(spec catalog.Spec, values map[string]any) (map[string]any, error) {
	if spec.Mode != catalog.Settings {
		return nil, fmt.Errorf("action set is only supported for settings resources; %s is mode %s (use router_mutate for row updates)", spec.Name, spec.Mode)
	}
	lookup := fieldLookup(spec)
	body := map[string]any{}
	for key, raw := range values {
		field, ok := lookup[key]
		if !ok {
			return nil, fmt.Errorf("unknown field %q for %s; use describe_resource to see fields", key, spec.Name)
		}
		if field.ReadOnly {
			return nil, fmt.Errorf("field %s is read-only", key)
		}
		value, err := normalizeFieldValue(*field, raw)
		if err != nil {
			return nil, fmt.Errorf("field %s: %w", key, err)
		}
		section := field.Section
		if section == "" {
			section = spec.Section
		}
		sec, _ := body[section].(map[string]any)
		if sec == nil {
			sec = map[string]any{}
			body[section] = sec
		}
		sec[wireName(*field)] = value
	}
	if len(body) == 0 {
		return nil, errors.New("values must contain at least one field")
	}
	return map[string]any{"method": "set", writerModule(spec): body}, nil
}

func setDefault(para map[string]any, key string, value any) {
	if _, exists := para[key]; !exists {
		para[key] = value
	}
}

// applyFirmwareDefaults fills hidden fields or type quirks that the catalog
// does not describe but the firmware expects (verified on TL-ER6220T 1.2.3).
func applyFirmwareDefaults(spec catalog.Spec, para map[string]any) {
	switch spec.Module + "." + spec.Table {
	case "ipgroup.rule_ipgroup":
		setDefault(para, "ip_proto", "IPv4")
		setDefault(para, "flag", "user")
		setDefault(para, "ref", "0")
	case "ipgroup.rule_ipscope":
		setDefault(para, "ip_proto", "IPv4")
		setDefault(para, "flag", "user")
	case "websort.websort_list":
		setDefault(para, "comment", "")
	case "webfilter.webfilter_list":
		setDefault(para, "time", "Any")
		if _, exists := para["insert_index"]; !exists {
			para["insert_index"] = ""
		}
		// The firmware expects the IP group as a single string here even though
		// the catalog models it as a string list.
		switch value := para["group"].(type) {
		case []any:
			if len(value) == 1 {
				para["group"] = wireString(value[0])
			}
		case []string:
			if len(value) == 1 {
				para["group"] = value[0]
			}
		}
	}
}

func buildRowAddPayload(spec catalog.Spec, values map[string]any) (map[string]any, error) {
	if spec.Mode == catalog.Settings {
		return nil, fmt.Errorf("%s is a settings resource; use action set", spec.Name)
	}
	if spec.Mode == catalog.Existing {
		return nil, fmt.Errorf("%s is an existing hardware row; adding rows is not supported", spec.Name)
	}
	lookup := fieldLookup(spec)
	para := map[string]any{}
	for key, raw := range values {
		field, ok := lookup[key]
		if !ok {
			return nil, fmt.Errorf("unknown field %q for %s; use describe_resource to see fields", key, spec.Name)
		}
		if field.ReadOnly {
			return nil, fmt.Errorf("field %s is read-only", key)
		}
		value, err := normalizeFieldValue(*field, raw)
		if err != nil {
			return nil, fmt.Errorf("field %s: %w", key, err)
		}
		para[wireName(*field)] = value
	}
	for i := range spec.Fields {
		field := spec.Fields[i]
		if field.ReadOnly || field.Default == nil {
			continue
		}
		if _, exists := para[wireName(field)]; exists {
			continue
		}
		if value, err := normalizeFieldValue(field, field.Default); err == nil {
			para[wireName(field)] = value
		}
	}
	for key, value := range spec.CreateDefaults {
		setDefault(para, key, value)
	}
	for key, value := range spec.WriteDefaults {
		setDefault(para, key, value)
	}
	applyFirmwareDefaults(spec, para)
	for _, key := range spec.OmitWriteFields {
		delete(para, key)
	}
	for i := range spec.Fields {
		field := spec.Fields[i]
		if !field.Required || field.ReadOnly {
			continue
		}
		value, exists := para[wireName(field)]
		if !exists || value == nil {
			return nil, fmt.Errorf("missing required field %q (%s)", field.Name, wireName(field))
		}
		if list, ok := value.([]any); ok && len(list) == 0 {
			return nil, fmt.Errorf("required field %q must not be empty", field.Name)
		}
		if text, ok := value.(string); ok && text == "" && field.Kind == catalog.String {
			return nil, fmt.Errorf("required field %q must not be empty", field.Name)
		}
	}
	return map[string]any{
		"method": "add",
		writerModule(spec): map[string]any{
			"table": spec.Table,
			"para":  para,
		},
	}, nil
}

// WriteResource builds a spec-aware payload and optionally sends it. It
// supports setting settings resources and adding entry/ruleset rows.
func (b *Backend) WriteResource(ctx context.Context, name, action string, values map[string]any, dryRun, save bool) (map[string]any, error) {
	spec, ok := FindSpec(name)
	if !ok {
		return nil, fmt.Errorf("unknown resource %q; use list_resources to see available names", name)
	}
	if err := b.checkCapability(ctx, spec); err != nil {
		return nil, err
	}
	if spec.Resolve != nil {
		resolved, err := spec.Resolve(ctx, b.client, spec)
		if err != nil {
			return nil, err
		}
		spec = resolved
	}
	action = strings.ToLower(strings.TrimSpace(action))
	var (
		payload map[string]any
		err     error
	)
	switch action {
	case "set":
		payload, err = buildSettingsSetPayload(spec, values)
	case "add":
		payload, err = buildRowAddPayload(spec, values)
	default:
		return nil, errors.New("action must be set or add")
	}
	if err != nil {
		return nil, err
	}
	result := map[string]any{
		"resource": spec.Name,
		"mode":     string(spec.Mode),
		"action":   action,
		"payload":  payload,
		"dry_run":  dryRun,
	}
	if dryRun {
		return result, nil
	}
	if !b.allowWrite {
		return nil, errors.New("writes are disabled; start the server with TPLINK_MCP_ALLOW_WRITE=true to enable write_resource")
	}
	response, err := b.RawMutate(ctx, payload, save)
	if err != nil {
		return nil, err
	}
	result["result"] = response
	result["saved"] = save
	return result, nil
}
