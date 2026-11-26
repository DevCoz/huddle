package daemon

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/DevriesL/huddle/internal/backend"
	"github.com/DevriesL/huddle/internal/hub"
	"github.com/DevriesL/huddle/internal/ipc"
)

type relayTestBackend struct {
	mu        sync.Mutex
	terms     map[string]*backend.TermRecord
	delivered []string
}

func (f *relayTestBackend) List(context.Context) ([]backend.Terminal, error) { return nil, nil }

func (f *relayTestBackend) ListDetailed(context.Context) ([]backend.TermRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]backend.TermRecord, 0, len(f.terms))
	for _, r := range f.terms {
		cp := *r
		cp.Labels = make(map[string]string, len(r.Labels))
		for k, v := range r.Labels {
			cp.Labels[k] = v
		}
		out = append(out, cp)
	}
	return out, nil
}

func (f *relayTestBackend) Get(_ context.Context, addr string) (*backend.TermRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.terms[addr]
	if !ok {
		return nil, backend.ErrNotFound
	}
	cp := *r
	return &cp, nil
}

func (f *relayTestBackend) SetLabels(_ context.Context, addr string, labels map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.terms[addr]
	if !ok {
		return backend.ErrNotFound
	}
	if r.Labels == nil {
		r.Labels = make(map[string]string)
	}
	for k, v := range labels {
		if v == "" {
			delete(r.Labels, k)
		} else {
			r.Labels[k] = v
		}
	}
	return nil
}

func (f *relayTestBackend) Send(_ context.Context, _ string, text string, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.delivered = append(f.delivered, text)
	return nil
}

func (f *relayTestBackend) SendForce(ctx context.Context, addr string, text string) error {
	return f.Send(ctx, addr, text, "")
}

func (f *relayTestBackend) Run(context.Context, backend.RunOptions) (*backend.TermRecord, error) {
	return nil, nil
}
func (f *relayTestBackend) Read(context.Context, string, int) (string, error) { return "", nil }
func (f *relayTestBackend) ReadANSI(context.Context, string) (string, error)  { return "❯ \n", nil }
func (f *relayTestBackend) Keys(context.Context, string, ...string) error     { return nil }
func (f *relayTestBackend) Interrupt(context.Context, string) error           { return nil }
func (f *relayTestBackend) Kill(context.Context, string) error                { return nil }
func (f *relayTestBackend) Remove(context.Context, string) error              { return nil }
func (f *relayTestBackend) WatchEvents(ctx context.Context, _ func(backend.Event)) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestRelayedAskCancelsWhenCallerPIDExits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sleep subprocess test")
	}
	dir := t.TempDir()
	relayDir := filepath.Join(dir, "relay")
	if err := os.MkdirAll(relayDir, 0o700); err != nil {
		t.Fatal(err)
	}

	fb := &relayTestBackend{
		terms: map[string]*backend.TermRecord{
			"t1": {
				Address: "t1", State: "live", Reported: true, HasStatus: true,
				StatusApp: "codex", StatusState: "idle", Cwd: filepath.Join(dir, "api"),
			},
			"t2": {
				Address: "t2", State: "live", Reported: true, HasStatus: true,
				StatusApp: "claude-code", StatusState: "idle", Cwd: filepath.Join(dir, "db"),
			},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h := hub.New(hub.Config{
		Backend:        fb,
		MainsPath:      filepath.Join(dir, "mains.json"),
		DeliveriesPath: filepath.Join(dir, "deliveries.json"),
		QuestionsDir:   filepath.Join(dir, "questions"),
		TurnsDir:       filepath.Join(dir, "turns"),
		ResultsDir:     filepath.Join(dir, "results"),
		OpsDir:         filepath.Join(dir, "ops"),
	})
	h.Start(ctx)

	// Start a short-lived subprocess representing the relayed `huddle ask` CLI process.
	cmd := exec.Command("sleep", "0.3")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	askerPID := cmd.Process.Pid

	rawArgs, _ := json.Marshal(ipc.AskArgs{To: "db-claude", Text: "schema version?"})
	req := ipc.Request{
		Op:   ipc.OpAsk,
		Args: rawArgs,
		Via:  ipc.ViaRelay,
		From: ipc.FromInfo{
			PID: askerPID,
			Env: map[string]string{"HC_TERMINAL_ID": "t1"},
		},
	}
	reqBytes, _ := json.Marshal(req)
	runPath := filepath.Join(relayDir, "r1.req.run")
	if err := os.WriteFile(runPath, reqBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	st := ipcState{
		backend: fb,
		hub:     h,
		logf:    func(string, ...any) {},
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		handleRelayRequest(ctx, relayDir, "r1", runPath, st)
	}()

	// Wait for subprocess to exit and reap it so PID disappears.
	_ = cmd.Wait()

	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatalf("handleRelayRequest did not cancel after caller PID %d exited", askerPID)
	}

	// Find the persisted question ID and reply from t2 (db-claude).
	entries, err := os.ReadDir(filepath.Join(dir, "questions"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 question file, got %d (err=%v)", len(entries), err)
	}
	qid := entries[0].Name()[:len(entries[0].Name())-len(".json")]

	if _, err := h.Reply(ctx, ipc.FromInfo{Env: map[string]string{"HC_TERMINAL_ID": "t2"}}, ipc.ViaCLI, ipc.ReplyArgs{
		ID: qid, Text: "v42",
	}); err != nil {
		t.Fatalf("Reply failed: %v", err)
	}

	// Since the relayed waiter unregistered on PID exit, the reply must arrive as a message.
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		fb.mu.Lock()
		n := len(fb.delivered)
		fb.mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if len(fb.delivered) < 2 {
		t.Fatalf("expected async reply delivery after relayed ask PID exited, got %d deliveries: %v", len(fb.delivered), fb.delivered)
	}
}
