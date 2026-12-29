package mcpserver

import (
	"testing"
)

func TestBuildSettingsSetPayload(t *testing.T) {
	spec, ok := FindSpec("website_filter_settings")
	if !ok {
		t.Fatal("website_filter_settings not found")
	}
	payload, err := buildSettingsSetPayload(spec, map[string]any{"enabled": true})
	if err != nil {
		t.Fatalf("buildSettingsSetPayload: %v", err)
	}
	if payload["method"] != "set" {
		t.Fatalf("unexpected method: %v", payload["method"])
	}
	module, ok := payload["webfilter"].(map[string]any)
	if !ok {
		t.Fatalf("missing webfilter module: %#v", payload)
	}
	settings, ok := module["settings"].(map[string]any)
	if !ok || settings["enable"] != "on" {
		t.Fatalf("unexpected settings: %#v", module)
	}

	if _, err := buildSettingsSetPayload(spec, map[string]any{"bogus": true}); err == nil {
		t.Fatal("expected unknown field error")
	}
	if _, err := buildSettingsSetPayload(spec, map[string]any{}); err == nil {
		t.Fatal("expected empty values error")
	}
}

func TestBuildRowAddPayloadIPGroupDefaults(t *testing.T) {
	spec, ok := FindSpec("ip_group")
	if !ok {
		t.Fatal("ip_group not found")
	}
	payload, err := buildRowAddPayload(spec, map[string]any{
		"name":      "TestPengRL",
		"addresses": []any{"pengrl"},
		"comment":   "test",
	})
	if err != nil {
		t.Fatalf("buildRowAddPayload: %v", err)
	}
	module, ok := payload["ipgroup"].(map[string]any)
	if !ok {
		t.Fatalf("missing ipgroup module: %#v", payload)
	}
	if module["table"] != "rule_ipgroup" {
		t.Fatalf("unexpected table: %#v", module["table"])
	}
	para, ok := module["para"].(map[string]any)
	if !ok {
		t.Fatalf("missing para: %#v", module)
	}
	if para["name"] != "TestPengRL" || para["ip_proto"] != "IPv4" || para["flag"] != "user" || para["ref"] != "0" {
		t.Fatalf("unexpected group fields: %#v", para)
	}
	scope, ok := para["rule_scope"].([]any)
	if !ok || len(scope) != 1 || scope[0] != "pengrl" {
		t.Fatalf("unexpected rule_scope: %#v", para["rule_scope"])
	}
	if _, err := buildRowAddPayload(spec, map[string]any{"name": "x"}); err == nil {
		t.Fatal("expected missing required addresses error")
	}
}

func TestBuildRowAddPayloadWebfilterRule(t *testing.T) {
	spec, ok := FindSpec("website_filter")
	if !ok {
		t.Fatal("website_filter not found")
	}
	payload, err := buildRowAddPayload(spec, map[string]any{
		"ip_groups":      "TestPengRL",
		"allow":          false,
		"website_groups": []any{"websort_list_9852628572"},
		"enabled":        true,
	})
	if err != nil {
		t.Fatalf("buildRowAddPayload: %v", err)
	}
	module, ok := payload["webfilter"].(map[string]any)
	if !ok || module["table"] != "webfilter_list" {
		t.Fatalf("unexpected module: %#v", payload)
	}
	para, ok := module["para"].(map[string]any)
	if !ok {
		t.Fatalf("missing para: %#v", module)
	}
	if para["group"] != "TestPengRL" {
		t.Fatalf("group should be a plain string, got %#v", para["group"])
	}
	if para["allow"] != "off" || para["enable"] != "on" || para["time"] != "Any" {
		t.Fatalf("unexpected flags: %#v", para)
	}
	if v, ok := para["insert_index"]; !ok || v != "" {
		t.Fatalf("insert_index should default to empty string, got %#v", para["insert_index"])
	}
	website, ok := para["website"].([]any)
	if !ok || len(website) != 1 || website[0] != "websort_list_9852628572" {
		t.Fatalf("unexpected website: %#v", para["website"])
	}
}

func TestBuildRowAddRejectsSettingsAndExisting(t *testing.T) {
	if spec, ok := FindSpec("website_filter_settings"); ok {
		if _, err := buildRowAddPayload(spec, map[string]any{"enabled": true}); err == nil {
			t.Fatal("expected settings resource to reject add")
		}
	}
	if spec, ok := FindSpec("port"); ok {
		if _, err := buildRowAddPayload(spec, map[string]any{"speed": "auto"}); err == nil {
			t.Fatal("expected existing resource to reject add")
		}
	}
	if spec, ok := FindSpec("port_forward"); ok {
		if _, err := buildSettingsSetPayload(spec, map[string]any{"name": "x"}); err == nil {
			t.Fatal("expected non-settings resource to reject set")
		}
	}
}
