package mcpserver

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Adsryen/tplink-mcp/internal/client"
)

func newStatsBackend(t *testing.T) *Backend {
	t.Helper()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/" {
			_, _ = io.WriteString(w, `{"error_code":0,"stok":"statstok"}`)
			return
		}
		text := string(body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(text, "ipstat_list"):
			_, _ = io.WriteString(w, `{"error_code":0,"system":{"count":{"ipstat_list":3},"ipstat_list":[
				{"list_0":{"ip":"192.168.0.10","rx_bps":100,"tx_bps":20,"rx_pps":5,"tx_pps":2}},
				{"list_1":{"ip":"192.168.0.11","rx_bps":10,"tx_bps":5,"rx_pps":1,"tx_pps":1}},
				{"list_2":{"ip":"192.168.10.20","rx_bps":500,"tx_bps":100,"rx_pps":40,"tx_pps":10}}
			]}}`)
		case strings.Contains(text, "limit_stat"):
			_, _ = io.WriteString(w, `{"error_code":0,"session_limits":{"count":{"limit_stat":2},"limit_stat":[
				{"stat_0":{"ipgroup":"DevTeam","ip":"192.168.10.20","max_conn":"500","cur_conn":"123"}},
				{"stat_1":{"ipgroup":"DevTeam","ip":"192.168.10.21","max_conn":"500","cur_conn":"456"}}
			]}}`)
		default:
			_, _ = io.WriteString(w, `{"error_code":0}`)
		}
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	c, err := client.New(client.Config{Endpoint: server.URL, Username: "admin", Password: "secret", Timeout: 5 * time.Second, Insecure: true})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	t.Cleanup(c.Close)
	return NewBackend(c, false)
}

func TestIPTrafficStatsSortsAndLimits(t *testing.T) {
	b := newStatsBackend(t)
	result, err := b.IPTrafficStats(context.Background(), 2, 0, "")
	if err != nil {
		t.Fatalf("IPTrafficStats: %v", err)
	}
	rows, ok := result["rows"].([]TrafficRow)
	if !ok || len(rows) != 2 {
		t.Fatalf("expected 2 rows, got %#v", result["rows"])
	}
	if rows[0].IP != "192.168.10.20" || rows[0].RxKBps != 500 || rows[0].TxKBps != 100 {
		t.Fatalf("unexpected first row: %+v", rows[0])
	}
	if rows[1].IP != "192.168.0.10" {
		t.Fatalf("unexpected second row: %+v", rows[1])
	}
	if result["matched"] != 3 {
		t.Fatalf("matched = %v, want 3", result["matched"])
	}

	filtered, err := b.IPTrafficStats(context.Background(), 20, 0, "192.168.0.")
	if err != nil {
		t.Fatalf("IPTrafficStats prefix: %v", err)
	}
	if filtered["matched"] != 2 {
		t.Fatalf("prefix matched = %v, want 2", filtered["matched"])
	}
	minRows, err := b.IPTrafficStats(context.Background(), 20, 20, "192.168.0.")
	if err != nil {
		t.Fatalf("IPTrafficStats min: %v", err)
	}
	if minRows["matched"] != 1 {
		t.Fatalf("min matched = %v, want 1", minRows["matched"])
	}
}

func TestSessionLimitMonitorSortsByCurrentConnections(t *testing.T) {
	b := newStatsBackend(t)
	result, err := b.SessionLimitMonitor(context.Background(), 1)
	if err != nil {
		t.Fatalf("SessionLimitMonitor: %v", err)
	}
	rows, ok := result["rows"].([]map[string]any)
	if !ok || len(rows) != 1 {
		t.Fatalf("expected 1 row, got %#v", result["rows"])
	}
	if wireString(rows[0]["cur_conn"]) != "456" {
		t.Fatalf("unexpected first row: %+v", rows[0])
	}
	if result["matched"] != 2 {
		t.Fatalf("matched = %v, want 2", result["matched"])
	}
}
