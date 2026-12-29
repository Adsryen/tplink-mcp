package mcpserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Adsryen/tplink-mcp/internal/client"
)

// captureTask tracks the long-lived capture.start request. The router answers
// that request only when the capture ends or is stopped, so it runs in its own
// client session while the main client keeps serving queries.
type captureTask struct {
	done          chan struct{}
	started       time.Time
	timeSeconds   int
	segments      int
	downloadDir   string
	stopRequested atomic.Bool
	result        map[string]any
	downloads     []map[string]any
	err           error
}

// CaptureOptions are the validated user-facing capture settings.
type CaptureOptions struct {
	Interfaces  string
	Direction   string
	TimeSeconds int
	SrcCIDR     string
	DstCIDR     string
	SrcPort     int
	DstPort     int
	Protocol    string
	Segments    int
	DownloadDir string
}

// normalizeCaptureInterface maps the zone interface names shown in the web UI
// to the device names the SLP capture API expects. Device names (ethX) and ALL
// pass through unchanged.
func normalizeCaptureInterface(raw string) string {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "ALL"
	}
	if strings.EqualFold(name, "ALL") {
		return "ALL"
	}
	switch strings.ToUpper(name) {
	case "GE1":
		return "eth0"
	case "GE2":
		return "eth1"
	case "GE3":
		return "eth2"
	case "GE4":
		return "eth3"
	case "10GE1":
		return "eth5"
	case "10GE2":
		return "eth4"
	}
	if strings.HasPrefix(strings.ToLower(name), "eth") {
		return strings.ToLower(name)
	}
	return name
}

func captureCIDR(raw string) (mask, ip, prefix string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", "", nil
	}
	ipPart := raw
	prefixLen := -1
	if slash := strings.Index(raw, "/"); slash >= 0 {
		ipPart = strings.TrimSpace(raw[:slash])
		value, convErr := strconv.Atoi(strings.TrimSpace(raw[slash+1:]))
		if convErr != nil {
			return "", "", "", fmt.Errorf("invalid IP/CIDR %q: prefix length must be a number", raw)
		}
		prefixLen = value
	}
	parsed := net.ParseIP(ipPart)
	if parsed == nil {
		return "", "", "", fmt.Errorf("invalid IP/CIDR %q", raw)
	}
	bits := 128
	if parsed.To4() != nil {
		bits = 32
		ipPart = parsed.To4().String()
	} else {
		ipPart = parsed.String()
	}
	if prefixLen < 0 {
		prefixLen = bits
	}
	if prefixLen > bits {
		return "", "", "", fmt.Errorf("invalid IP/CIDR %q: prefix length must be at most %d", raw, bits)
	}
	if _, _, cidrErr := net.ParseCIDR(ipPart + "/" + strconv.Itoa(prefixLen)); cidrErr != nil {
		return "", "", "", fmt.Errorf("invalid IP/CIDR %q", raw)
	}
	prefix = strconv.Itoa(prefixLen)
	return ipPart + "/" + prefix, ipPart, prefix, nil
}

func buildCaptureStart(opts CaptureOptions) (map[string]any, error) {
	interfaces := normalizeCaptureInterface(opts.Interfaces)
	directionText := strings.ToUpper(strings.TrimSpace(opts.Direction))
	if directionText == "" || directionText == "BOTH" {
		directionText = "RX,TX"
	}
	var direction []string
	switch directionText {
	case "RX":
		direction = []string{"RX"}
	case "TX":
		direction = []string{"TX"}
	case "RX,TX", "TX,RX":
		direction = []string{"RX", "TX"}
	default:
		return nil, errors.New("direction must be BOTH, RX, TX, or RX,TX")
	}
	seconds := opts.TimeSeconds
	if seconds == 0 {
		seconds = 180
	}
	if seconds < 1 || seconds > 86400 {
		return nil, errors.New("time_seconds must be between 1 and 86400")
	}
	protocol := strings.ToUpper(strings.TrimSpace(opts.Protocol))
	if protocol == "" {
		protocol = "ALL"
	}
	switch protocol {
	case "ALL":
	case "TCP":
		protocol = "6"
	case "UDP":
		protocol = "17"
	case "ICMP":
		protocol = "1"
	default:
		return nil, errors.New("protocol must be ALL, TCP, UDP, or ICMP")
	}
	for name, port := range map[string]int{"src_port": opts.SrcPort, "dst_port": opts.DstPort} {
		if port < 0 || port > 65535 {
			return nil, fmt.Errorf("%s must be between 1 and 65535 (0 means no filter)", name)
		}
	}
	sport := ""
	if opts.SrcPort > 0 {
		sport = strconv.Itoa(opts.SrcPort)
	}
	dport := ""
	if opts.DstPort > 0 {
		dport = strconv.Itoa(opts.DstPort)
	}
	srcMask, srcIP, srcPrefix, err := captureCIDR(opts.SrcCIDR)
	if err != nil {
		return nil, fmt.Errorf("src_cidr: %w", err)
	}
	dstMask, dstIP, dstPrefix, err := captureCIDR(opts.DstCIDR)
	if err != nil {
		return nil, fmt.Errorf("dst_cidr: %w", err)
	}
	return map[string]any{
		"interfaces":  interfaces,
		"direction":   direction,
		"time":        strconv.Itoa(seconds),
		"src_ip_mask": srcMask,
		"src_ip":      srcIP,
		"src_mask":    srcPrefix,
		"dst_ip_mask": dstMask,
		"dst_ip":      dstIP,
		"dst_mask":    dstPrefix,
		"sport":       sport,
		"dport":       dport,
		"proto":       protocol,
	}, nil
}

func captureStatusValue(raw map[string]any) string {
	module, ok := raw["capture"].(map[string]any)
	if !ok {
		return ""
	}
	status, ok := module["status"].(map[string]any)
	if !ok {
		return ""
	}
	return wireString(status["capture_status"])
}

// CaptureStatus returns the router capture state plus the state of this
// server's most recent capture.start request.
func (b *Backend) CaptureStatus(ctx context.Context) (map[string]any, error) {
	raw, err := b.client.Query(ctx, map[string]any{"capture": map[string]any{"table": "status"}})
	if err != nil {
		return nil, err
	}
	status := captureStatusValue(raw)
	out := map[string]any{"capturing": status == "1", "capture_status": status}
	if module, ok := raw["capture"].(map[string]any); ok {
		if section, ok := module["status"].(map[string]any); ok {
			out["status"] = section
		}
	}
	b.captureMu.Lock()
	task := b.captureTask
	b.captureMu.Unlock()
	if task != nil {
		info := map[string]any{
			"started_at":       task.started.Format(time.RFC3339),
			"time_seconds":     task.timeSeconds,
			"segments":         task.segments,
			"request_finished": false,
		}
		select {
		case <-task.done:
			info["request_finished"] = true
			if task.err != nil {
				info["error"] = task.err.Error()
			} else if task.result != nil {
				info["result"] = task.result
			}
			if len(task.downloads) > 0 {
				info["downloads"] = task.downloads
			}
		default:
		}
		out["last_start_request"] = info
	}
	return out, nil
}

// CaptureStart sends capture.start on a dedicated client session and returns
// as soon as the router reports capture_status=1 (or after a short wait).
func (b *Backend) CaptureStart(ctx context.Context, opts CaptureOptions) (map[string]any, error) {
	if !b.allowWrite {
		return nil, errors.New("writes are disabled; start the server with TPLINK_MCP_ALLOW_WRITE=true to enable capture_start")
	}
	start, err := buildCaptureStart(opts)
	if err != nil {
		return nil, err
	}
	segments := opts.Segments
	if segments == 0 {
		segments = 1
	}
	if segments < 1 || segments > 60 {
		return nil, errors.New("segments must be between 1 and 60")
	}
	downloadDir := strings.TrimSpace(opts.DownloadDir)
	if segments > 1 && downloadDir == "" {
		return nil, errors.New("segments > 1 requires download_dir so each segment is saved")
	}
	if downloadDir != "" {
		abs, absErr := filepath.Abs(downloadDir)
		if absErr != nil {
			return nil, fmt.Errorf("invalid download_dir: %w", absErr)
		}
		if mkErr := os.MkdirAll(abs, 0o755); mkErr != nil {
			return nil, fmt.Errorf("cannot create download_dir: %w", mkErr)
		}
		downloadDir = abs
	}
	b.captureMu.Lock()
	if b.captureTask != nil {
		select {
		case <-b.captureTask.done:
		default:
			b.captureMu.Unlock()
			return nil, errors.New("a capture start request is already pending in this MCP server; wait or stop the capture first")
		}
	}
	b.captureMu.Unlock()

	raw, err := b.client.Query(ctx, map[string]any{"capture": map[string]any{"table": "status"}})
	if err != nil {
		return nil, err
	}
	if captureStatusValue(raw) == "1" {
		return nil, errors.New("router is already capturing; stop the current capture first")
	}

	seconds, _ := strconv.Atoi(wireString(start["time"]))
	wait := time.Duration(seconds)*time.Duration(segments)*time.Second + 5*time.Minute
	captureClient, err := b.client.CloneWithTimeout(wait)
	if err != nil {
		return nil, err
	}
	task := &captureTask{done: make(chan struct{}), started: time.Now(), timeSeconds: seconds, segments: segments, downloadDir: downloadDir}
	b.captureMu.Lock()
	b.captureTask = task
	b.captureMu.Unlock()

	payload := map[string]any{"method": "do", "capture": map[string]any{"start": start}}
	go func() {
		defer close(task.done)
		defer captureClient.Close()
		// Deliberately no Logout: the extra session must not invalidate the
		// session the main client keeps using for queries.
		requestCtx, cancel := context.WithTimeout(context.Background(), wait)
		defer cancel()
		for index := 1; index <= segments; index++ {
			response, err := captureClient.Mutate(requestCtx, payload)
			if err != nil {
				if index > 1 {
					task.err = fmt.Errorf("segment %d/%d: %w", index, segments, err)
				} else {
					task.err = err
				}
				return
			}
			task.result = response
			if downloadDir != "" {
				info, downloadErr := downloadCaptureFile(requestCtx, captureClient, downloadDir, task.started, index)
				if downloadErr != nil {
					task.err = fmt.Errorf("segment %d/%d finished but automatic download failed: %w", index, segments, downloadErr)
					return
				}
				task.downloads = append(task.downloads, info)
			}
			if task.stopRequested.Load() {
				return
			}
		}
	}()

	confirmed := false
	deadline := time.Now().Add(4 * time.Second)
	for {
		select {
		case <-task.done:
			if task.err != nil {
				return nil, fmt.Errorf("capture start failed: %w", task.err)
			}
		default:
		}
		if status, queryErr := b.client.Query(ctx, map[string]any{"capture": map[string]any{"table": "status"}}); queryErr == nil && captureStatusValue(status) == "1" {
			confirmed = true
			break
		}
		if time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	note := "capture is running; poll capture_status, stop with capture_stop, then download with capture_download"
	if downloadDir != "" {
		note = "capture is running; each finished segment is downloaded to download_dir automatically; poll capture_status for progress"
	}
	if !confirmed {
		note = "start request sent but capture_status has not reported capturing yet; check capture_status shortly"
	}
	out := map[string]any{
		"started":       true,
		"confirmed":     confirmed,
		"time_seconds":  seconds,
		"segments":      segments,
		"total_seconds": seconds * segments,
		"start":         start,
		"note":          note,
	}
	if downloadDir != "" {
		out["download_dir"] = downloadDir
	}
	return out, nil
}

// CaptureStop stops the router capture and waits briefly for capture_status=0.
func (b *Backend) CaptureStop(ctx context.Context) (map[string]any, error) {
	if !b.allowWrite {
		return nil, errors.New("writes are disabled; start the server with TPLINK_MCP_ALLOW_WRITE=true to enable capture_stop")
	}
	b.captureMu.Lock()
	task := b.captureTask
	b.captureMu.Unlock()
	if task != nil {
		task.stopRequested.Store(true)
	}
	raw, err := b.client.Mutate(ctx, map[string]any{"method": "do", "capture": map[string]any{"stop": map[string]any{}}})
	if err != nil {
		return nil, err
	}
	confirmed := false
	deadline := time.Now().Add(5 * time.Second)
	for {
		if status, queryErr := b.client.Query(ctx, map[string]any{"capture": map[string]any{"table": "status"}}); queryErr == nil && captureStatusValue(status) != "1" {
			confirmed = true
			break
		}
		if time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return map[string]any{"stopped": true, "confirmed": confirmed, "result": raw}, nil
}

func captureFormat(head []byte) string {
	if len(head) < 4 {
		return ""
	}
	switch {
	case bytes.Equal(head[:4], []byte{0x0a, 0x0d, 0x0d, 0x0a}):
		return "pcapng"
	case bytes.Equal(head[:4], []byte{0xd4, 0xc3, 0xb2, 0xa1}),
		bytes.Equal(head[:4], []byte{0xa1, 0xb2, 0xc3, 0xd4}),
		bytes.Equal(head[:4], []byte{0x4d, 0x3c, 0xb2, 0xa1}),
		bytes.Equal(head[:4], []byte{0xa1, 0xb2, 0x3c, 0x4d}):
		return "pcap"
	}
	return ""
}

// downloadCaptureFile downloads the capture file into dir using the given
// client (the dedicated capture session) and verifies the pcap header.
func downloadCaptureFile(ctx context.Context, c *client.Client, dir string, started time.Time, index int) (map[string]any, error) {
	abs := filepath.Join(dir, fmt.Sprintf("capture-%s-seg%02d.pcap", started.Format("20060102-150405"), index))
	if _, err := os.Stat(abs); err == nil {
		abs = filepath.Join(dir, fmt.Sprintf("capture-%s-seg%02d.pcap", started.Format("20060102-150405.000"), index))
	}
	tmp, err := os.CreateTemp(dir, ".tplink-capture-*.part")
	if err != nil {
		return nil, fmt.Errorf("cannot create temporary capture file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	n, downloadErr := c.DownloadCapture(ctx, tmp)
	closeErr := tmp.Close()
	if downloadErr != nil {
		return nil, downloadErr
	}
	if closeErr != nil {
		return nil, fmt.Errorf("cannot write capture file: %w", closeErr)
	}
	file, err := os.Open(tmpName)
	if err != nil {
		return nil, fmt.Errorf("cannot read capture file: %w", err)
	}
	head := make([]byte, 4)
	_, readErr := io.ReadFull(file, head)
	_ = file.Close()
	if readErr != nil {
		head = head[:0]
	}
	format := captureFormat(head)
	if format == "" {
		return nil, fmt.Errorf("router did not return a pcap/pcapng file (first bytes: % x)", head)
	}
	if err := os.Rename(tmpName, abs); err != nil {
		return nil, fmt.Errorf("cannot move capture file into place: %w", err)
	}
	cleanup = false
	return map[string]any{"file": abs, "bytes": n, "format": format}, nil
}

// CaptureDownload downloads the router's current capture file, verifies its
// pcap/pcapng magic, and stores it at outputPath (or a temp path by default).
func (b *Backend) CaptureDownload(ctx context.Context, outputPath string, overwrite bool) (map[string]any, error) {
	raw, err := b.client.Query(ctx, map[string]any{"capture": map[string]any{"table": "status"}})
	if err != nil {
		return nil, err
	}
	if captureStatusValue(raw) == "1" {
		return nil, errors.New("capture is still running; stop it or wait until it finishes before downloading")
	}
	if _, err := b.client.Query(ctx, map[string]any{"capture": map[string]any{"table": "check"}}); err != nil {
		return nil, fmt.Errorf("capture file is not ready: %w", err)
	}
	if strings.TrimSpace(outputPath) == "" {
		outputPath = filepath.Join(os.TempDir(), "tplink-capture-"+time.Now().Format("20060102-150405-000")+".pcap")
	}
	abs, err := filepath.Abs(outputPath)
	if err != nil {
		return nil, fmt.Errorf("invalid output path: %w", err)
	}
	if !overwrite {
		if _, statErr := os.Stat(abs); statErr == nil {
			return nil, fmt.Errorf("output file already exists: %s (set overwrite=true to replace it)", abs)
		}
	}
	dir := filepath.Dir(abs)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("cannot create output directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".tplink-capture-*.part")
	if err != nil {
		return nil, fmt.Errorf("cannot create temporary capture file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	n, downloadErr := b.client.DownloadCapture(ctx, tmp)
	closeErr := tmp.Close()
	if downloadErr != nil {
		return nil, downloadErr
	}
	if closeErr != nil {
		return nil, fmt.Errorf("cannot write capture file: %w", closeErr)
	}
	file, err := os.Open(tmpName)
	if err != nil {
		return nil, fmt.Errorf("cannot read capture file: %w", err)
	}
	head := make([]byte, 4)
	_, readErr := io.ReadFull(file, head)
	_ = file.Close()
	if readErr != nil {
		head = head[:0]
	}
	format := captureFormat(head)
	if format == "" {
		return nil, fmt.Errorf("router did not return a pcap/pcapng file (first bytes: % x)", head)
	}
	if overwrite {
		_ = os.Remove(abs)
	}
	if err := os.Rename(tmpName, abs); err != nil {
		return nil, fmt.Errorf("cannot move capture file into place: %w", err)
	}
	cleanup = false
	return map[string]any{"file": abs, "bytes": n, "format": format}, nil
}
