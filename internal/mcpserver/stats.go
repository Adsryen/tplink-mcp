package mcpserver

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"
)

// TrafficRow is one row of the router's IP traffic statistics. The firmware
// reports rates in KB/s (rx_bps/tx_bps wire names) and packets per second.
type TrafficRow struct {
	IP     string  `json:"ip"`
	RxKBps float64 `json:"rx_kBps"`
	TxKBps float64 `json:"tx_kBps"`
	RxPPS  float64 `json:"rx_pps"`
	TxPPS  float64 `json:"tx_pps"`
}

func numberValue(v any) float64 {
	value, _ := strconv.ParseFloat(wireString(v), 64)
	return value
}

func unwrapRow(item any) map[string]any {
	entry, ok := item.(map[string]any)
	if !ok {
		return nil
	}
	if len(entry) == 1 {
		for _, value := range entry {
			if inner, ok := value.(map[string]any); ok {
				return inner
			}
		}
	}
	return entry
}

// IPTrafficStats returns the busiest IPs by current throughput, sorted by
// rx + tx KB/s. The raw ipstat_list table has 8000+ entries and is pruned here.
func (b *Backend) IPTrafficStats(ctx context.Context, limit int, minKBps float64, ipPrefix string) (map[string]any, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	raw, err := b.client.Query(ctx, map[string]any{"system": map[string]any{"table": "ipstat_list"}})
	if err != nil {
		return nil, err
	}
	module, _ := raw["system"].(map[string]any)
	list, _ := module["ipstat_list"].([]any)
	rows := make([]TrafficRow, 0, len(list))
	for _, item := range list {
		data := unwrapRow(item)
		if data == nil {
			continue
		}
		ip := wireString(data["ip"])
		if ip == "" {
			continue
		}
		if ipPrefix != "" && !strings.HasPrefix(ip, ipPrefix) {
			continue
		}
		row := TrafficRow{
			IP:     ip,
			RxKBps: numberValue(data["rx_bps"]),
			TxKBps: numberValue(data["tx_bps"]),
			RxPPS:  numberValue(data["rx_pps"]),
			TxPPS:  numberValue(data["tx_pps"]),
		}
		if row.RxKBps+row.TxKBps < minKBps {
			continue
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		return rows[i].RxKBps+rows[i].TxKBps > rows[j].RxKBps+rows[j].TxKBps
	})
	matched := len(rows)
	if len(rows) > limit {
		rows = rows[:limit]
	}
	return map[string]any{
		"sampled_at": time.Now().Format(time.RFC3339),
		"table_rows": len(list),
		"matched":    matched,
		"returned":   len(rows),
		"unit":       "rx_kBps/tx_kBps are KB/s (router IP traffic page); pps = packets/s",
		"rows":       rows,
	}, nil
}

// SessionLimitMonitor reads session_limits.limit_stat (per-IP current and
// maximum connection counts shown on the 会话监控 page).
func (b *Backend) SessionLimitMonitor(ctx context.Context, limit int) (map[string]any, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	raw, err := b.client.Query(ctx, map[string]any{"session_limits": map[string]any{"table": "limit_stat"}})
	if err != nil {
		return nil, err
	}
	module, _ := raw["session_limits"].(map[string]any)
	list, _ := module["limit_stat"].([]any)
	rows := make([]map[string]any, 0, len(list))
	for _, item := range list {
		row := unwrapRow(item)
		if row != nil {
			rows = append(rows, row)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		return numberValue(rows[i]["cur_conn"]) > numberValue(rows[j]["cur_conn"])
	})
	matched := len(rows)
	if len(rows) > limit {
		rows = rows[:limit]
	}
	result := map[string]any{
		"sampled_at": time.Now().Format(time.RFC3339),
		"table_rows": len(list),
		"matched":    matched,
		"returned":   len(rows),
		"rows":       rows,
	}
	if matched == 0 {
		result["note"] = "session_limits.limit_stat returned no rows; the page lists IP groups that have a session-limit rule configured"
	}
	return result, nil
}
