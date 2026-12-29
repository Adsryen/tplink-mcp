package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Adsryen/tplink-mcp/internal/client"
)

// fakeRouter implements just enough of the TL-ER6220T SLP protocol to exercise
// the MCP backend: login, discovery, a settings section, a table, and save.
type fakeRouter struct {
	mu       sync.Mutex
	mutated  []map[string]any
	saveCnt  int
	saveCall int
}

func (f *fakeRouter) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(body, &payload)

		if r.URL.Path == "/" {
			_, _ = io.WriteString(w, `{"error_code":0,"stok":"testtok","role":"admin"}`)
			return
		}
		write := func(v any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(v)
		}
		if method, _ := payload["method"].(string); method == "do" {
			if system, _ := payload["system"].(map[string]any); system != nil {
				if _, ok := system["save_cfg"]; ok {
					f.mu.Lock()
					f.saveCall++
					f.mu.Unlock()
					write(map[string]any{"error_code": 0, "status": "Saved"})
					return
				}
			}
			f.mu.Lock()
			f.mutated = append(f.mutated, payload)
			f.mu.Unlock()
			write(map[string]any{"error_code": 0, "system": map[string]any{}})
			return
		}
		if method, _ := payload["method"].(string); method == "set" {
			f.mu.Lock()
			f.mutated = append(f.mutated, payload)
			f.mu.Unlock()
			write(map[string]any{"error_code": 0, "system": map[string]any{}})
			return
		}

		switch {
		case payload["device_info"] != nil:
			write(map[string]any{"error_code": 0, "device_info": map[string]any{"info": map[string]any{
				"device_model": "TL-ER6220T", "hw_version": "1.0", "sw_version": "1.2.2 Build test",
			}}})
		case payload["function"] != nil:
			write(map[string]any{"error_code": 0, "function": map[string]any{"new_module_spec": map[string]any{
				"new_module_list": []any{"system", "network", "dhcpd"},
			}}})
		case payload["system"] != nil:
			section := payload["system"].(map[string]any)
			switch section["name"] {
			case "cfg_status":
				write(map[string]any{"error_code": 0, "system": map[string]any{"cfg_status": map[string]any{"status": "1"}}})
			case "save_cfg_status":
				write(map[string]any{"error_code": 0, "system": map[string]any{"save_cfg_status": map[string]any{"status": 1}}})
			}
		case payload["network"] != nil:
			write(map[string]any{"error_code": 0, "network": map[string]any{"bridge_v6": map[string]any{
				"enable": "on", "ipv6_WAN": "wan1", "ipv6_LAN": "lan",
			}}})
		case payload["dhcpd"] != nil:
			write(map[string]any{"error_code": 0, "dhcpd": map[string]any{
				"dhcpd_list": []any{map[string]any{"lan": map[string]any{
					"interface": "lan", "enable": "on", "pool_start": "192.168.1.100", "pool_end": "192.168.1.200",
					"lease_time": "3600", "gateway": "192.168.1.1", "netmask": "255.255.255.0",
				}}},
				"count": map[string]any{"dhcpd_list": 1},
			}})
		default:
			write(map[string]any{"error_code": 0})
		}
	})
}

func newTestBackend(t *testing.T, allowWrite bool) (*Backend, *fakeRouter) {
	t.Helper()
	fake := &fakeRouter{}
	ts := httptest.NewServer(fake.handler())
	t.Cleanup(ts.Close)
	c, err := client.New(client.Config{
		Endpoint: ts.URL, Username: "admin", Password: "secret", Timeout: 5 * time.Second,
		Insecure: true, AllowLegacyTLS: false, ReadOnly: !allowWrite,
	})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	t.Cleanup(c.Close)
	return NewBackend(c, allowWrite), fake
}

func TestDeviceInfo(t *testing.T) {
	b, _ := newTestBackend(t, false)
	info, err := b.DeviceInfo(context.Background())
	if err != nil {
		t.Fatalf("DeviceInfo: %v", err)
	}
	if info.Model != "TL-ER6220T" || info.HardwareVersion != "1.0" || info.FirmwareVersion != "1.2.2 Build test" {
		t.Fatalf("unexpected identity: %+v", info)
	}
	if !info.SupportedModel {
		t.Fatalf("expected supported_model=true")
	}
	if got := strings.Join(info.Capabilities, ","); got != "dhcpd,network,system" {
		t.Fatalf("unexpected capabilities: %q", got)
	}
	if wireString(info.ConfigurationState["status"]) != "1" {
		t.Fatalf("unexpected cfg_status: %+v", info.ConfigurationState)
	}
}

func TestReadSettingsResource(t *testing.T) {
	b, _ := newTestBackend(t, false)
	result, err := b.ReadResource(context.Background(), "ipv6_bridge", "", false)
	if err != nil {
		t.Fatalf("ReadResource: %v", err)
	}
	if result.Data["enable"] != "on" || result.Data["ipv6_WAN"] != "wan1" || result.Data["ipv6_LAN"] != "lan" {
		t.Fatalf("unexpected settings data: %+v", result.Data)
	}
	if len(result.Data) != 3 {
		t.Fatalf("expected only catalog fields, got %d: %+v", len(result.Data), result.Data)
	}

	raw, err := b.ReadResource(context.Background(), "ipv6_bridge", "", true)
	if err != nil {
		t.Fatalf("ReadResource raw: %v", err)
	}
	section, ok := raw.Data["bridge_v6"].(map[string]any)
	if !ok || section["enable"] != "on" {
		t.Fatalf("raw mode should return module sections: %+v", raw.Data)
	}
}

func TestReadTableResource(t *testing.T) {
	b, _ := newTestBackend(t, false)
	result, err := b.ReadResource(context.Background(), "dhcp_server", "", false)
	if err != nil {
		t.Fatalf("ReadResource: %v", err)
	}
	if result.RowCount == nil || *result.RowCount != 1 || len(result.Rows) != 1 {
		t.Fatalf("expected one row, got %+v", result)
	}
	row := result.Rows[0]
	if row.ID != "lan" || row.Section != "lan" || row.Data["pool_start"] != "192.168.1.100" {
		t.Fatalf("unexpected row: %+v", row)
	}

	filtered, err := b.ReadResource(context.Background(), "dhcp_server", "lan", false)
	if err != nil {
		t.Fatalf("ReadResource(id=lan): %v", err)
	}
	if filtered.RowCount == nil || *filtered.RowCount != 1 {
		t.Fatalf("expected id filter to keep the row: %+v", filtered)
	}
	missing, err := b.ReadResource(context.Background(), "dhcp_server", "does-not-exist", false)
	if err != nil {
		t.Fatalf("ReadResource(id=missing): %v", err)
	}
	if missing.RowCount == nil || *missing.RowCount != 0 || len(missing.Rows) != 0 {
		t.Fatalf("expected empty result for unknown id: %+v", missing)
	}
}

func TestUnknownResource(t *testing.T) {
	b, _ := newTestBackend(t, false)
	if _, err := b.ReadResource(context.Background(), "no_such_resource", "", false); err == nil {
		t.Fatal("expected an error for an unknown resource")
	}
}

func TestWriteGate(t *testing.T) {
	ro, _ := newTestBackend(t, false)
	payload := map[string]any{"method": "set", "system": map[string]any{"name": "hostname", "hostname": "er6220"}}
	if _, err := ro.RawMutate(context.Background(), payload, false); err == nil || !strings.Contains(err.Error(), "writes are disabled") {
		t.Fatalf("expected write gate error, got %v", err)
	}
	if err := ro.SaveConfig(context.Background()); err == nil || !strings.Contains(err.Error(), "writes are disabled") {
		t.Fatalf("expected save gate error, got %v", err)
	}

	rw, fake := newTestBackend(t, true)
	if _, err := rw.RawMutate(context.Background(), payload, false); err != nil {
		t.Fatalf("RawMutate: %v", err)
	}
	fake.mu.Lock()
	mutated := len(fake.mutated)
	fake.mu.Unlock()
	if mutated != 1 {
		t.Fatalf("expected one forwarded mutation, got %d", mutated)
	}

	if _, err := rw.RawMutate(context.Background(), payload, true); err != nil {
		t.Fatalf("RawMutate(save=true): %v", err)
	}
	fake.mu.Lock()
	saveCall := fake.saveCall
	fake.mu.Unlock()
	if saveCall != 1 {
		t.Fatalf("expected one save call, got %d", saveCall)
	}

	if err := rw.SaveConfig(context.Background()); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	fake.mu.Lock()
	saveCall = fake.saveCall
	fake.mu.Unlock()
	if saveCall != 2 {
		t.Fatalf("expected two save calls, got %d", saveCall)
	}
}

func TestListAndFindSpecs(t *testing.T) {
	all := ListSpecs("", "", false)
	if len(all) < 40 {
		t.Fatalf("expected the full catalog, got %d resources", len(all))
	}
	dhcp := ListSpecs("dhcp", "", false)
	if len(dhcp) == 0 {
		t.Fatal("expected dhcp resources")
	}
	for _, s := range dhcp {
		haystack := strings.ToLower(s.Name + " " + s.Description + " " + s.Category)
		if !strings.Contains(haystack, "dhcp") {
			t.Fatalf("keyword filter leaked unrelated resource %q", s.Name)
		}
	}
	byCategory := ListSpecs("", "NAT", false)
	if len(byCategory) == 0 {
		t.Fatal("expected NAT category resources")
	}
	for _, s := range byCategory {
		if !strings.EqualFold(s.Category, "NAT") {
			t.Fatalf("category filter leaked %q (%s)", s.Name, s.Category)
		}
	}
	spec, ok := FindSpec("DHCP_SERVER")
	if !ok || len(spec.Fields) == 0 {
		t.Fatalf("expected case-insensitive lookup with fields, got %+v", spec)
	}
	if s, ok := FindSpec("ipv6_bridge"); !ok || s.Mode != "settings" {
		t.Fatalf("unexpected spec: %+v", s)
	}
}

func TestParseJSONObject(t *testing.T) {
	obj, err := parseJSONObject(`{"system":{"name":"cfg_status"}}`)
	if err != nil {
		t.Fatalf("parseJSONObject: %v", err)
	}
	if obj["system"] == nil {
		t.Fatalf("unexpected object: %+v", obj)
	}
	for _, bad := range []string{`[]`, `null`, `{"a":1} {"b":2}`, `not-json`} {
		if _, err := parseJSONObject(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}
