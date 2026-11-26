package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/DevriesL/huddle/internal/ipc"
)

const (
	relayPollInterval = 200 * time.Millisecond
	relayStaleAge     = 5 * time.Minute
)

// serveRelay watches relayDir for <id>.req.json files written by sandboxed CLIs,
// runs each request through dispatchIPC with Via="relay", and writes <id>.resp.json
// atomically.
func serveRelay(ctx context.Context, relayDir string, st ipcState) {
	ticker := time.NewTicker(relayPollInterval)
	defer ticker.Stop()

	lastSweep := time.Now()
	for {
		scanRelayOnce(ctx, relayDir, st)
		if time.Since(lastSweep) > 30*time.Second {
			sweepStaleRelayFiles(relayDir, relayStaleAge)
			lastSweep = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func scanRelayOnce(ctx context.Context, relayDir string, st ipcState) {
	entries, err := os.ReadDir(relayDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".req.json") {
			continue
		}
		id := strings.TrimSuffix(name, ".req.json")
		if id == "" {
			continue
		}
		reqPath := filepath.Join(relayDir, name)
		runPath := filepath.Join(relayDir, id+".req.run")
		if err := os.Rename(reqPath, runPath); err != nil {
			continue
		}
		go handleRelayRequest(ctx, relayDir, id, runPath, st)
	}
}

func handleRelayRequest(ctx context.Context, relayDir, id, runPath string, st ipcState) {
	raw, err := os.ReadFile(runPath)
	_ = os.Remove(runPath)
	if err != nil {
		return
	}

	var req ipc.Request
	if err := json.Unmarshal(raw, &req); err != nil {
		writeRelayResponse(relayDir, id, errResponse("bad_request", err.Error()))
		return
	}
	req.Via = ipc.ViaRelay

	st.logf("relay op=%s from_term=%s pid=%d", req.Op, req.From.Env["HC_TERMINAL_ID"], req.From.PID)
	resp := dispatchIPC(ctx, req, st)
	writeRelayResponse(relayDir, id, resp)
}

func writeRelayResponse(relayDir, id string, resp ipc.Response) {
	data, err := json.Marshal(resp)
	if err != nil {
		return
	}
	data = append(data, '\n')
	tmpPath := filepath.Join(relayDir, "."+id+".resp.tmp")
	respPath := filepath.Join(relayDir, id+".resp.json")
	if err := os.WriteFile(tmpPath, data, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmpPath, respPath); err != nil {
		_ = os.Remove(tmpPath)
	}
}

func sweepStaleRelayFiles(relayDir string, maxAge time.Duration) {
	entries, err := os.ReadDir(relayDir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".resp.json") &&
			!strings.HasSuffix(name, ".req.run") &&
			!strings.HasSuffix(name, ".req.tmp") &&
			!strings.HasSuffix(name, ".resp.tmp") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(relayDir, name))
		}
	}
}
