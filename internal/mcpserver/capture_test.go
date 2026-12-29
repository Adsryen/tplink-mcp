package mcpserver

import (
	"testing"
)

func TestBuildCaptureStartDefaults(t *testing.T) {
	start, err := buildCaptureStart(CaptureOptions{})
	if err != nil {
		t.Fatalf("buildCaptureStart: %v", err)
	}
	if start["interfaces"] != "ALL" || start["time"] != "180" || start["proto"] != "ALL" {
		t.Fatalf("unexpected defaults: %+v", start)
	}
	direction, ok := start["direction"].([]string)
	if !ok || len(direction) != 2 || direction[0] != "RX" || direction[1] != "TX" {
		t.Fatalf("unexpected direction: %+v", start["direction"])
	}
	for _, key := range []string{"src_ip_mask", "src_ip", "src_mask", "dst_ip_mask", "dst_ip", "dst_mask", "sport", "dport"} {
		if value, ok := start[key]; !ok || value != "" {
			t.Fatalf("expected empty filter %s, got %#v", key, value)
		}
	}
}

func TestBuildCaptureStartFilters(t *testing.T) {
	start, err := buildCaptureStart(CaptureOptions{
		Interfaces:  "GE1",
		Direction:   "RX",
		TimeSeconds: 600,
		SrcCIDR:     "192.168.0.36/32",
		DstCIDR:     "10.0.0.0/8",
		SrcPort:     51820,
		DstPort:     443,
		Protocol:    "UDP",
	})
	if err != nil {
		t.Fatalf("buildCaptureStart: %v", err)
	}
	want := map[string]any{
		"interfaces":  "eth0",
		"time":        "600",
		"proto":       "17",
		"src_ip_mask": "192.168.0.36/32",
		"src_ip":      "192.168.0.36",
		"src_mask":    "32",
		"dst_ip_mask": "10.0.0.0/8",
		"dst_ip":      "10.0.0.0",
		"dst_mask":    "8",
		"sport":       "51820",
		"dport":       "443",
	}
	for key, wantValue := range want {
		if start[key] != wantValue {
			t.Fatalf("%s = %#v, want %#v", key, start[key], wantValue)
		}
	}
	direction := start["direction"].([]string)
	if len(direction) != 1 || direction[0] != "RX" {
		t.Fatalf("unexpected direction: %+v", direction)
	}
}

func TestNormalizeCaptureInterface(t *testing.T) {
	cases := map[string]string{
		"":      "ALL",
		"ALL":   "ALL",
		"all":   "ALL",
		"GE1":   "eth0",
		"GE2":   "eth1",
		"GE3":   "eth2",
		"GE4":   "eth3",
		"10GE1": "eth5",
		"10GE2": "eth4",
		"eth5":  "eth5",
		"ETH0":  "eth0",
		"weird": "weird",
	}
	for input, want := range cases {
		if got := normalizeCaptureInterface(input); got != want {
			t.Fatalf("normalizeCaptureInterface(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestBuildCaptureStartProtocolAndDirectionAliases(t *testing.T) {
	start, err := buildCaptureStart(CaptureOptions{Direction: "RX,TX", Protocol: "TCP"})
	if err != nil {
		t.Fatalf("buildCaptureStart: %v", err)
	}
	if start["proto"] != "6" {
		t.Fatalf("TCP should map to proto 6, got %v", start["proto"])
	}
	if d := start["direction"].([]string); len(d) != 2 {
		t.Fatalf("RX,TX should map to two directions: %+v", d)
	}
	for proto, want := range map[string]string{"ICMP": "1", "ALL": "ALL", "udp": "17"} {
		got, err := buildCaptureStart(CaptureOptions{Protocol: proto})
		if err != nil || got["proto"] != want {
			t.Fatalf("proto %s: got %v (%v), want %s", proto, got["proto"], err, want)
		}
	}
}

func TestBuildCaptureStartInvalid(t *testing.T) {
	cases := []CaptureOptions{
		{Direction: "UP"},
		{Protocol: "SCTP"},
		{TimeSeconds: 86401},
		{TimeSeconds: -1},
		{SrcPort: 70000},
		{DstPort: -1},
		{SrcCIDR: "not-an-ip"},
		{SrcCIDR: "192.168.0.1/33"},
		{DstCIDR: "192.168.0.1/abc"},
	}
	for _, opts := range cases {
		if _, err := buildCaptureStart(opts); err == nil {
			t.Fatalf("expected error for %+v", opts)
		}
	}
}

func TestCaptureCIDRNormalization(t *testing.T) {
	mask, ip, prefix, err := captureCIDR("192.168.0.36")
	if err != nil || mask != "192.168.0.36/32" || ip != "192.168.0.36" || prefix != "32" {
		t.Fatalf("bare IPv4: %q %q %q %v", mask, ip, prefix, err)
	}
	mask, ip, prefix, err = captureCIDR(" 10.1.2.3/24 ")
	if err != nil || mask != "10.1.2.3/24" || ip != "10.1.2.3" || prefix != "24" {
		t.Fatalf("IPv4 CIDR: %q %q %q %v", mask, ip, prefix, err)
	}
	if mask, ip, prefix, err := captureCIDR(""); err != nil || mask != "" || ip != "" || prefix != "" {
		t.Fatalf("empty filter: %q %q %q %v", mask, ip, prefix, err)
	}
}

func TestCaptureFormat(t *testing.T) {
	if got := captureFormat([]byte{0x0a, 0x0d, 0x0d, 0x0a}); got != "pcapng" {
		t.Fatalf("pcapng magic: %q", got)
	}
	for _, magic := range [][]byte{
		{0xd4, 0xc3, 0xb2, 0xa1}, {0xa1, 0xb2, 0xc3, 0xd4},
		{0x4d, 0x3c, 0xb2, 0xa1}, {0xa1, 0xb2, 0x3c, 0x4d},
	} {
		if got := captureFormat(magic); got != "pcap" {
			t.Fatalf("pcap magic % x: %q", magic, got)
		}
	}
	for _, bad := range [][]byte{[]byte("<html"), {0, 0, 0, 0}, {1, 2}} {
		if got := captureFormat(bad); got != "" {
			t.Fatalf("expected non-pcap magic % x to be rejected, got %q", bad, got)
		}
	}
}
