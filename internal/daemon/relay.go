package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/DevriesL/huddle/internal/ipc"
	gopsproc "github.com/shirou/gopsutil/v4/process"
)

const (
	relayPollInterval    = 200 * time.Millisecond
	relayStaleAge        = 5 * time.Minute
	relayPIDPollInterval = 500 * time.Millisecond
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

	fromTerm := req.From.Env["HERDR_PANE_ID"]
	if fromTerm == "" {
		fromTerm = req.From.Env["HC_TERMINAL_ID"]
	}
	st.logf("relay op=%s from_term=%s pid=%d", req.Op, fromTerm, req.From.PID)

	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Cancel long-wait relayed requests (such as waiting `ask`) if the caller PID exits
	// so waiters unregister and replies are delivered asynchronously as messages.
	if isLongWaitOp(req.Op) && req.From.PID > 0 {
		go watchCallerPID(reqCtx, cancel, req.From.PID, func() {
			st.logf("relay caller pid=%d exited during op=%s; cancelling wait", req.From.PID, req.Op)
		})
	}

	resp := dispatchIPC(reqCtx, req, st)
	if reqCtx.Err() != nil {
		return
	}
	writeRelayResponse(relayDir, id, resp)
}

func watchCallerPID(ctx context.Context, cancel context.CancelFunc, pid int, onGone func()) {
	ticker := time.NewTicker(relayPIDPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			exists, err := gopsproc.PidExistsWithContext(ctx, int32(pid))
			if err == nil && !exists {
				if onGone != nil {
					onGone()
				}
				cancel()
				return
			}
		}
	}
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
