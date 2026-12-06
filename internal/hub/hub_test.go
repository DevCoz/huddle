package hub

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DevriesL/huddle/internal/backend"
	"github.com/DevriesL/huddle/internal/config"
	"github.com/DevriesL/huddle/internal/ipc"
)

func TestDetectKindAndNaming(t *testing.T) {
	cases := []struct {
		name string
		rec  backend.TermRecord
		want string
	}{
		{"claude via app", backend.TermRecord{State: "live", Reported: true, HasStatus: true, StatusApp: "claude-code"}, "claude"},
		{"codex via app", backend.TermRecord{State: "live", Reported: true, HasStatus: true, StatusApp: "codex"}, "codex"},
		{"grok via app", backend.TermRecord{State: "live", Reported: true, HasStatus: true, StatusApp: "grok"}, "grok"},
		{"agy via app", backend.TermRecord{State: "live", Reported: true, HasStatus: true, StatusApp: "antigravity"}, "agy"},
		{"kimi via app", backend.TermRecord{State: "live", Reported: true, HasStatus: true, StatusApp: "kimi-code"}, "kimi"},
		{"fallback argv0", backend.TermRecord{State: "live", Reported: true, HasStatus: true, ForegroundArgv: []string{"/usr/local/bin/kimi"}}, "kimi"},
		{"not reported ignored", backend.TermRecord{State: "live", Reported: false, ForegroundArgv: []string{"claude"}}, ""},
		{"plain shell ignored", backend.TermRecord{State: "live", Reported: true, HasStatus: true, StatusApp: "vim", ForegroundArgv: []string{"vim"}}, ""},
		{"finished ignored", backend.TermRecord{State: "finished", Reported: true, HasStatus: true, StatusApp: "claude-code"}, ""},
	}
	for _, tc := range cases {
		if got := DetectKind(tc.rec); got != tc.want {
			t.Errorf("%s: DetectKind = %q, want %q", tc.name, got, tc.want)
		}
	}

	if got := MainID("/Users/dev/Workspace/api", "claude"); got != "api-claude" {
		t.Errorf("MainID = %q, want api-claude", got)
	}
	if got := MainID("/Users/dev/Workspace/123-num", "codex"); got != "w-123-num-codex" {
		t.Errorf("MainID numeric = %q, want w-123-num-codex", got)
	}
	longID := MainID("/Users/dev/Workspace/a-very-long-repository-name-exceeding-forty-characters", "claude")
	if len(longID) > 40 || !strings.HasSuffix(longID, "-claude") {
		t.Errorf("long MainID = %q (len %d)", longID, len(longID))
	}
	taken := map[string]bool{"api-claude": true, "api-claude-2": true}
	if got := UniqueMainID("api-claude", taken); got != "api-claude-3" {
		t.Errorf("UniqueMainID = %q, want api-claude-3", got)
	}
}

func TestMessageFormats(t *testing.T) {
	home, _ := os.UserHomeDir()
	sender := &ipc.AgentRecord{
		ID:      "api-claude",
		Kind:    "claude",
		Project: filepath.Join(home, "Workspace", "api"),
	}

	gotTell := FormatTell(sender, ipc.ViaCLI, "hello")
	wantTell := "[huddle] message from api-claude (Claude Code, ~/Workspace/api) through huddle's command line.\n\nhello"
	if gotTell != wantTell {
		t.Errorf("FormatTell:\ngot:  %q\nwant: %q", gotTell, wantTell)
	}

	gotTellNoAgent := FormatTell(nil, ipc.ViaCLI, "ping")
	wantTellNoAgent := "[huddle] message through huddle's command line, sent from a terminal with no agent in it.\n\nping"
	if gotTellNoAgent != wantTellNoAgent {
		t.Errorf("FormatTell(nil):\ngot:  %q\nwant: %q", gotTellNoAgent, wantTellNoAgent)
	}

	gotAskRelay := FormatAsk("q-7f3a", sender, ipc.ViaRelay, "what port?")
	wantAskRelay := "[huddle] question q-7f3a from api-claude (Claude Code, ~/Workspace/api) through huddle's relay.\nReply with: huddle reply q-7f3a <<'EOF' … EOF\n\nwhat port?"
	if gotAskRelay != wantAskRelay {
		t.Errorf("FormatAsk(relay):\ngot:  %q\nwant: %q", gotAskRelay, wantAskRelay)
	}

	longQ := strings.Repeat("word ", 50) // >160 chars
	responder := ipc.AgentRecord{
		ID:      "infra-db",
		Kind:    "claude",
		Project: filepath.Join(home, "Workspace", "infra"),
	}
	gotReply := FormatReplyNotice("q-7f3a", longQ, responder, ipc.ViaCLI, "port 5432")
	if !strings.HasPrefix(gotReply, `[huddle] reply to your question q-7f3a ("`) ||
		!strings.Contains(gotReply, `...") from infra-db (Claude Code, ~/Workspace/infra).`) ||
		!strings.HasSuffix(gotReply, "\n\nport 5432") {
		t.Errorf("unexpected FormatReplyNotice:\n%s", gotReply)
	}
}

type fakeBackend struct {
	mu           sync.Mutex
	terms        map[string]*backend.TermRecord
	sendAttempts int
	failMismatch int
	delivered    []string
	killed       []string
}

func (f *fakeBackend) List(context.Context) ([]backend.Terminal, error) { return nil, nil }

func (f *fakeBackend) ListDetailed(context.Context) ([]backend.TermRecord, error) {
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

func (f *fakeBackend) Get(_ context.Context, addr string) (*backend.TermRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.terms[addr]
	if !ok {
		return nil, backend.ErrNotFound
	}
	cp := *r
	return &cp, nil
}

func (f *fakeBackend) SetLabels(_ context.Context, addr string, labels map[string]string) error {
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

func (f *fakeBackend) Send(_ context.Context, addr string, text string, ifStatus string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.terms[addr]
	if r.StatusState == "blocked" {
		return backend.ErrBlocked
	}
	f.sendAttempts++
	if f.failMismatch > 0 {
		f.failMismatch--
		return backend.ErrStatusMismatch
	}
	r.Turn++
	f.delivered = append(f.delivered, text)
	return nil
}

func (f *fakeBackend) SendForce(_ context.Context, addr string, text string) error {
	return f.Send(context.Background(), addr, text, "")
}

func (f *fakeBackend) Run(context.Context, backend.RunOptions) (*backend.TermRecord, error) {
	return nil, errors.New("not implemented")
}

func (f *fakeBackend) Read(context.Context, string, int) (string, error) {
	return "", nil
}

func (f *fakeBackend) ReadANSI(context.Context, string) (string, error) {
	return "❯ \n", nil
}

func (f *fakeBackend) Keys(context.Context, string, ...string) error {
	return nil
}

func (f *fakeBackend) Interrupt(context.Context, string) error {
	return nil
}

func (f *fakeBackend) Kill(_ context.Context, addr string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.killed = append(f.killed, addr)
	delete(f.terms, addr)
	return nil
}

func (f *fakeBackend) Remove(context.Context, string) error {
	return nil
}

func (f *fakeBackend) WatchEvents(ctx context.Context, _ func(backend.Event)) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestDeliveryBlockedAndRetryAndReplyGuards(t *testing.T) {
	dir := t.TempDir()
	fb := &fakeBackend{
		terms: map[string]*backend.TermRecord{
			"t1": {
				Address: "t1", State: "live", Reported: true, HasStatus: true,
				StatusApp: "claude-code", StatusState: "idle", Cwd: filepath.Join(dir, "api"),
			},
			"t2": {
				Address: "t2", State: "live", Reported: true, HasStatus: true,
				StatusApp: "claude-code", StatusState: "blocked", Cwd: filepath.Join(dir, "db"),
			},
		},
		failMismatch: 1,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h := New(Config{
		Backend:        fb,
		MainsPath:      filepath.Join(dir, "mains.json"),
		DeliveriesPath: filepath.Join(dir, "deliveries.json"),
		QuestionsDir:   filepath.Join(dir, "questions"),
	})
	h.Start(ctx)

	// Queue a question from t1 (api-claude) to t2 (db-claude) while t2 is blocked.
	askRes, err := h.Ask(ctx, ipc.FromInfo{Env: map[string]string{"HC_TERMINAL_ID": "t1"}}, ipc.ViaCLI, ipc.AskArgs{
		To: "db-claude", Text: "check schema", NoWait: true,
	})
	if err != nil {
		t.Fatalf("Ask failed: %v", err)
	}

	// While blocked, Send must never be called.
	time.Sleep(150 * time.Millisecond)
	fb.mu.Lock()
	attemptsWhileBlocked := fb.sendAttempts
	fb.mu.Unlock()
	if attemptsWhileBlocked != 0 {
		t.Fatalf("expected 0 send attempts while target blocked, got %d", attemptsWhileBlocked)
	}

	// Unblock t2 -> first Send returns status_mismatch, retry succeeds.
	fb.mu.Lock()
	fb.terms["t2"].StatusState = "done"
	fb.mu.Unlock()
	h.wakeTerminal("t2")

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		fb.mu.Lock()
		n := len(fb.delivered)
		fb.mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	fb.mu.Lock()
	if len(fb.delivered) != 1 || fb.sendAttempts < 2 {
		t.Fatalf("expected 1 delivery after status_mismatch retry, got delivered=%d attempts=%d", len(fb.delivered), fb.sendAttempts)
	}
	fb.mu.Unlock()

	// Wrong agent cannot reply.
	_, err = h.Reply(ctx, ipc.FromInfo{Env: map[string]string{"HC_TERMINAL_ID": "t1"}}, ipc.ViaCLI, ipc.ReplyArgs{
		ID: askRes.ID, Text: "impostor",
	})
	var ref *RefusedError
	if !errors.As(err, &ref) {
		t.Fatalf("expected RefusedError for wrong responder, got %v", err)
	}

	// Unregistered caller cannot reply.
	_, err = h.Reply(ctx, ipc.FromInfo{}, ipc.ViaCLI, ipc.ReplyArgs{ID: askRes.ID, Text: "anon"})
	if !errors.As(err, &ref) {
		t.Fatalf("expected RefusedError for unregistered responder, got %v", err)
	}

	// Correct agent replies once; second reply is refused.
	if _, err := h.Reply(ctx, ipc.FromInfo{Env: map[string]string{"HC_TERMINAL_ID": "t2"}}, ipc.ViaCLI, ipc.ReplyArgs{
		ID: askRes.ID, Text: "looks good",
	}); err != nil {
		t.Fatalf("valid Reply failed: %v", err)
	}
	if _, err := h.Reply(ctx, ipc.FromInfo{Env: map[string]string{"HC_TERMINAL_ID": "t2"}}, ipc.ViaCLI, ipc.ReplyArgs{
		ID: askRes.ID, Text: "second try",
	}); !errors.As(err, &ref) {
		t.Fatalf("expected RefusedError on duplicate reply, got %v", err)
	}
}

func TestMCPFormatsAndDeliveryInErrorStateAndRestartResume(t *testing.T) {
	gotMsg := FormatMCPMessage("m-7f3a", "ChatGPT.app → Codex (Aperitif) → codex", "check tests")
	wantMsg := "[huddle] message m-7f3a through huddle's MCP entry.\nCaller: ChatGPT.app → Codex (Aperitif) → codex.\n\ncheck tests"
	if gotMsg != wantMsg {
		t.Errorf("FormatMCPMessage:\ngot:  %q\nwant: %q", gotMsg, wantMsg)
	}
	gotUnknown := FormatMCPAsk("q-1a2b", "", "which port?")
	wantUnknown := "[huddle] question q-1a2b through huddle's MCP entry.\nCaller: unknown.\nReply with: huddle reply q-1a2b <<'EOF' … EOF\n\nwhich port?"
	if gotUnknown != wantUnknown {
		t.Errorf("FormatMCPAsk(unknown):\ngot:  %q\nwant: %q", gotUnknown, wantUnknown)
	}

	// Verify delivery succeeds to an agent currently sitting in "error" status.
	dir := t.TempDir()
	fb := &fakeBackend{
		terms: map[string]*backend.TermRecord{
			"t1": {
				Address: "t1", State: "live", Reported: true, HasStatus: true,
				StatusApp: "claude-code", StatusState: "error", Cwd: filepath.Join(dir, "api"),
				Labels: map[string]string{
					LabelHerdrSpace: "sp1234",
					LabelHerdrTab:   "tb1234",
				},
			},
			"t2": {
				Address: "t2", State: "live", Reported: true, HasStatus: true,
				Parent:    "t1",
				StatusApp: "antigravity", StatusState: "idle", Cwd: filepath.Join(dir, "other"),
			},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h := New(Config{
		Backend:        fb,
		MainsPath:      filepath.Join(dir, "mains.json"),
		DeliveriesPath: filepath.Join(dir, "deliveries.json"),
		QuestionsDir:   filepath.Join(dir, "questions"),
		TurnsDir:       filepath.Join(dir, "turns"),
		ResultsDir:     filepath.Join(dir, "results"),
		OpsDir:         filepath.Join(dir, "ops"),
	})
	h.Start(ctx)

	// Space lookup walks parent chain from t2 -> t1.
	gotSpace := h.resolveMainSpaceID(ctx, ipc.FromInfo{Env: map[string]string{"HC_TERMINAL_ID": "t2"}}, false, filepath.Join(dir, "unrelated"), filepath.Join(dir, "unrelated"))
	if gotSpace != "sp1234" {
		t.Fatalf("resolveMainSpaceID via parent = %q, want sp1234", gotSpace)
	}
	// Project match reuses t1's space for MCP start_agent in the same project.
	gotProjSpace := h.resolveMainSpaceID(ctx, ipc.FromInfo{}, true, filepath.Join(dir, "api"), filepath.Join(dir, "api"))
	if gotProjSpace != "sp1234" {
		t.Fatalf("resolveMainSpaceID via project = %q, want sp1234", gotProjSpace)
	}

	// Send MCP message to t1 while t1 sits in status=error.
	msgRes, err := h.SendMCPMessage(ctx, "api-claude", "TestApp", "recover please")
	if err != nil {
		t.Fatalf("SendMCPMessage failed: %v", err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		fb.mu.Lock()
		n := len(fb.delivered)
		fb.mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	fb.mu.Lock()
	if len(fb.delivered) != 1 || !strings.Contains(fb.delivered[0], msgRes.ID) {
		t.Fatalf("expected delivery while target in error state, got %v", fb.delivered)
	}
	fb.mu.Unlock()
}

func TestResumeSubagentTurnAfterDaemonRestart(t *testing.T) {
	dir := t.TempDir()
	turnsDir := filepath.Join(dir, "turns")
	resultsDir := filepath.Join(dir, "results")

	// Write a fake Claude transcript with the turn answer already flushed.
	txPath := filepath.Join(dir, "session.jsonl")
	txLine := `{"type":"assistant","message":{"content":[{"type":"text","text":"RESUMED-ANSWER"}]}}` + "\n"
	if err := os.WriteFile(txPath, []byte(txLine), 0o600); err != nil {
		t.Fatal(err)
	}

	// Persist an in-progress turn record as if the daemon stopped mid-turn.
	fb := &fakeBackend{
		terms: map[string]*backend.TermRecord{
			"t1": {
				Address: "t1", State: "live", Reported: true, HasStatus: true,
				StatusApp: "claude-code", StatusState: "idle", Cwd: filepath.Join(dir, "api"),
				Labels: map[string]string{
					LabelID:      "api-claude",
					LabelTier:    "main",
					LabelKind:    "claude",
					LabelProject: filepath.Join(dir, "api"),
				},
			},
			"t2": {
				Address: "t2", State: "live", Reported: true, HasStatus: true,
				StatusApp: "claude-code", StatusState: "done", Turn: 1, Cwd: filepath.Join(dir, "api"),
				Labels: map[string]string{
					LabelID:      "api-claude/w1",
					LabelTier:    "sub",
					LabelParent:  "api-claude",
					LabelKind:    "claude",
					LabelProfile: "claude",
					LabelProject: filepath.Join(dir, "api"),
				},
			},
		},
	}

	preTurn := TurnRecord{
		SubID:          "api-claude/w1",
		Addr:           "t2",
		Parent:         "api-claude",
		Profile:        "claude",
		Kind:           "claude",
		N:              1,
		Status:         "running",
		Started:        nowUnix() - 5,
		Origin:         "spawn",
		BaseTurn:       0,
		TranscriptPath: txPath,
		LaunchedAt:     nowUnix() - 5,
	}
	if err := AtomicWriteJSON(filepath.Join(turnsDir, "api-claude~w1.json"), preTurn); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Start a fresh Hub (simulating daemon restart); it must re-attach the follower,
	// complete the turn, save the result, and deliver the --no-wait notice to t1.
	h := New(Config{
		Backend:        fb,
		MainsPath:      filepath.Join(dir, "mains.json"),
		DeliveriesPath: filepath.Join(dir, "deliveries.json"),
		QuestionsDir:   filepath.Join(dir, "questions"),
		TurnsDir:       turnsDir,
		ResultsDir:     resultsDir,
		OpsDir:         filepath.Join(dir, "ops"),
	})
	h.Start(ctx)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		fb.mu.Lock()
		n := len(fb.delivered)
		fb.mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	fb.mu.Lock()
	if len(fb.delivered) != 1 || !strings.Contains(fb.delivered[0], "RESUMED-ANSWER") {
		t.Fatalf("expected resumed notice with RESUMED-ANSWER, got %v", fb.delivered)
	}
	fb.mu.Unlock()

	res, err := h.Result(ctx, ipc.FromInfo{Env: map[string]string{"HC_TERMINAL_ID": "t1"}}, ipc.ResultArgs{Name: "w1"})
	if err != nil || res.Text != "RESUMED-ANSWER" {
		t.Fatalf("Result after restart = (%+v, %v), want RESUMED-ANSWER", res, err)
	}
}

func TestSessionScopedMessagingAndHerdrOrphans(t *testing.T) {
	dir := t.TempDir()
	herdrMainAddr := backend.FormatHerdrAddr("test-sess", "w1:t1:p1")
	herdrSubAddr := backend.FormatHerdrAddr("test-sess", "w1:t2:p2")
	herdrOtherAddr := backend.FormatHerdrAddr("test-sess", "w2:t1:p1")

	fb := &fakeBackend{
		terms: map[string]*backend.TermRecord{
			"t1": {
				Backend: backend.KindHC, Address: "t1", RawAddress: "t1",
				State: "live", Reported: true, HasStatus: true,
				StatusApp: "claude-code", StatusState: "idle", Cwd: filepath.Join(dir, "hc-proj"),
			},
			herdrMainAddr: {
				Backend: backend.KindHerdr, Session: "test-sess",
				Address: herdrMainAddr, RawAddress: "w1:t1:p1", WorkspaceID: "w1",
				State: "live", Reported: true, HasStatus: true,
				StatusApp: "claude", StatusState: "idle", Cwd: filepath.Join(dir, "herdr-proj"),
			},
			herdrOtherAddr: {
				Backend: backend.KindHerdr, Session: "test-sess",
				Address: herdrOtherAddr, RawAddress: "w2:t1:p1", WorkspaceID: "w2",
				State: "live", Reported: true, HasStatus: true,
				StatusApp: "codex", StatusState: "idle", Cwd: filepath.Join(dir, "herdr-other"),
			},
			herdrSubAddr: {
				Backend: backend.KindHerdr, Session: "test-sess",
				Address: herdrSubAddr, RawAddress: "w1:t2:p2", WorkspaceID: "w1",
				State: "live", Reported: true, HasStatus: true,
				StatusApp: "claude", StatusState: "idle", Cwd: filepath.Join(dir, "herdr-proj"),
				Labels: map[string]string{
					LabelID:         "herdr-proj-claude/s1",
					LabelTier:       "sub",
					LabelParent:     "herdr-proj-claude",
					LabelParentPane: "w1:t1:p1",
					LabelKind:       "claude",
					LabelProfile:    "claude",
					LabelProject:    filepath.Join(dir, "herdr-proj"),
				},
			},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h := New(Config{
		Backend:        fb,
		MainsPath:      filepath.Join(dir, "mains.json"),
		DeliveriesPath: filepath.Join(dir, "deliveries.json"),
		QuestionsDir:   filepath.Join(dir, "questions"),
		TurnsDir:       filepath.Join(dir, "turns"),
		ResultsDir:     filepath.Join(dir, "results"),
		OpsDir:         filepath.Join(dir, "ops"),
	})
	h.Start(ctx)

	herdrMain := ipc.FromInfo{Env: map[string]string{
		"HC_TERMINAL_ID":    "t1", // stale, inherited: the herdr pane wins
		"HERDR_PANE_ID":     "w1:t1:p1",
		"HERDR_SOCKET_PATH": "/Users/dev/.config/herdr/sessions/test-sess/herdr.sock",
	}}

	// Agents see and reach only their own session: herdr-app is one, each herdr session another.
	peers, err := h.Peers(ctx, herdrMain, ipc.PeersArgs{})
	if err != nil {
		t.Fatalf("Peers: %v", err)
	}
	if peers.Scope != "herdr:test-sess" || len(peers.Agents) != 2 {
		t.Fatalf("herdr agent peers = scope %q %+v, want its two session mates", peers.Scope, peers.Agents)
	}
	hcShell, err := h.Peers(ctx, ipc.FromInfo{Env: map[string]string{"HC_TERMINAL_ID": "t9"}}, ipc.PeersArgs{})
	if err != nil || hcShell.Scope != backend.ScopeHerdrApp || len(hcShell.Agents) != 1 || hcShell.Agents[0].ID != "hc-proj-claude" {
		t.Fatalf("herdr-app shell peers = %+v, %v; want only hc-proj-claude", hcShell, err)
	}
	// A shell in another herdr session whose pane id repeats an agent's (w2:t1:p1) is not that agent.
	otherShell, err := h.Peers(ctx, ipc.FromInfo{Env: map[string]string{
		"HERDR_PANE_ID":     "w2:t1:p1",
		"HERDR_SOCKET_PATH": "/Users/dev/.config/herdr/sessions/other-sess/herdr.sock",
	}}, ipc.PeersArgs{})
	if err != nil || otherShell.You != "" || otherShell.Scope != "herdr:other-sess" || len(otherShell.Agents) != 0 {
		t.Fatalf("shell in other-sess = %+v, %v; want no identity, scope herdr:other-sess, no agents", otherShell, err)
	}
	outside, err := h.Peers(ctx, ipc.FromInfo{}, ipc.PeersArgs{})
	if err != nil || outside.Scope != "" || len(outside.Agents) != 3 {
		t.Fatalf("peers outside any session = %+v, %v; want all three", outside, err)
	}

	if _, err := h.Tell(ctx, herdrMain, ipc.ViaCLI, ipc.TellArgs{To: "hc-proj-claude", Text: "across sessions"}); err == nil ||
		!strings.Contains(err.Error(), "in this session") {
		t.Fatalf("herdr->hc Tell = %v, want refused as outside this session", err)
	}
	if _, err := h.Tell(ctx, herdrMain, ipc.ViaCLI, ipc.TellArgs{To: "herdr-other-codex", Text: "hello from herdr"}); err != nil {
		t.Fatalf("same-session Tell failed: %v", err)
	}

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		fb.mu.Lock()
		n := len(fb.delivered)
		fb.mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	fb.mu.Lock()
	if len(fb.delivered) != 1 || !strings.Contains(fb.delivered[0], "from herdr-proj-claude") {
		t.Fatalf("unexpected same-session Tell delivery: %v", fb.delivered)
	}
	fb.mu.Unlock()

	// Desktop apps see every session, grouped, and reach agents in any of them.
	list, err := h.ListAllAgents(ctx)
	if err != nil {
		t.Fatalf("ListAllAgents: %v", err)
	}
	if len(list.Agents) != 4 || list.Agents[0].Session != backend.ScopeHerdrApp || list.Agents[len(list.Agents)-1].Session != "herdr:test-sess" {
		t.Fatalf("ListAllAgents agents = %+v, want herdr-app first, then herdr:test-sess", list.Agents)
	}
	counts := map[string]int{}
	for _, sess := range list.Sessions {
		counts[sess.Name] = sess.Agents
	}
	if counts[backend.ScopeHerdrApp] != 1 || counts["herdr:test-sess"] != 3 {
		t.Fatalf("ListAllAgents sessions = %+v", list.Sessions)
	}
	if got, err := h.resolveAgentByIDOrAddr("hc-proj-claude"); err != nil || got.Terminal != "t1" {
		t.Fatalf("desktop lookup = %+v, %v", got, err)
	}

	// Clearing labels on a live herdr pane triggers polling EventLabels re-adoption.
	fb.mu.Lock()
	r := fb.terms[herdrMainAddr]
	r.Labels = nil
	fb.terms[herdrMainAddr] = r
	fb.mu.Unlock()
	h.handleEvent(backend.Event{
		Kind:     backend.EventLabels,
		Backend:  backend.KindHerdr,
		Session:  "test-sess",
		Terminal: herdrMainAddr,
		Labels:   map[string]string{},
	})
	adoptDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(adoptDeadline) {
		fb.mu.Lock()
		gotID := fb.terms[herdrMainAddr].Labels[LabelID]
		fb.mu.Unlock()
		if gotID == "herdr-proj-claude" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	fb.mu.Lock()
	if got := fb.terms[herdrMainAddr].Labels[LabelID]; got != "herdr-proj-claude" {
		fb.mu.Unlock()
		t.Fatalf("expected EventLabels re-adoption to restore herdr-proj-claude, got %q", got)
	}
	fb.mu.Unlock()

	// Closing herdr parent pane triggers closeOrphans for its herdr subagent.
	fb.mu.Lock()
	delete(fb.terms, herdrMainAddr)
	fb.mu.Unlock()
	if err := h.SyncAndAdopt(ctx); err != nil {
		t.Fatalf("SyncAndAdopt after parent closed failed: %v", err)
	}
	fb.mu.Lock()
	killed := append([]string(nil), fb.killed...)
	fb.mu.Unlock()
	if len(killed) != 1 || killed[0] != herdrSubAddr {
		t.Fatalf("expected orphan subagent %s to be killed, got %v", herdrSubAddr, killed)
	}
}

func TestResolveMainStartProfileWithoutDefaultProfiles(t *testing.T) {
	dir := t.TempDir()
	userTOML := `
[main.claude]
args = ["--model", "sonnet"]

[profile.claude]
kind = "claude"
args = ["--permission-mode", "auto"]

[profile.codex-xhigh]
kind = "codex"
args = ["--no-alt-screen", "--approve-for-me"]
`
	p := filepath.Join(dir, "agents.toml")
	if err := os.WriteFile(p, []byte(userTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(p)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}

	// Starting by CLI kind works even when [main.kimi] and [profile.kimi] are absent.
	got, err := resolveMainStartProfile(cfg, "kimi", "")
	if err != nil {
		t.Fatalf("resolveMainStartProfile(cli=kimi) failed: %v", err)
	}
	if got.Kind != "kimi" || len(got.Args) != 0 {
		t.Fatalf("unexpected built-in fallback for kimi: %+v", got)
	}

	// Starting by custom profile name succeeds.
	got, err = resolveMainStartProfile(cfg, "", "codex-xhigh")
	if err != nil {
		t.Fatalf("resolveMainStartProfile(profile=codex-xhigh) failed: %v", err)
	}
	if got.Name != "codex-xhigh" || got.Kind != "codex" {
		t.Fatalf("unexpected codex-xhigh profile: %+v", got)
	}

	// Removed default profile names ("codex", "kimi") must be refused when passed as profile,
	// listing the configured profiles and valid cli kinds directly for MCP callers.
	for _, missing := range []string{"codex", "kimi", "grok"} {
		_, err := resolveMainStartProfile(cfg, "", missing)
		if err == nil {
			t.Fatalf("expected profile=%q to be refused when absent from agents.toml", missing)
		}
		msg := err.Error()
		if !strings.Contains(msg, "profiles in agents.toml: claude, codex-xhigh") ||
			!strings.Contains(msg, "or use cli with one of claude, codex, kimi, grok, agy") {
			t.Fatalf("refusal for profile=%q missing profile/cli list: %q", missing, msg)
		}
		if strings.Contains(msg, "huddle profiles") {
			t.Fatalf("refusal for profile=%q should not tell MCP callers to run huddle profiles: %q", missing, msg)
		}
	}

	// Empty profiles config gives a clear no-profiles message with cli kinds.
	emptyPath := filepath.Join(dir, "empty.toml")
	if err := os.WriteFile(emptyPath, []byte("# empty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	emptyCfg, err := config.LoadFile(emptyPath)
	if err != nil {
		t.Fatalf("LoadFile(empty): %v", err)
	}
	if _, err := resolveMainStartProfile(emptyCfg, "", "claude"); err == nil {
		t.Fatalf("expected error on empty config")
	} else if !strings.Contains(err.Error(), "no profiles defined in agents.toml") ||
		!strings.Contains(err.Error(), "use cli with one of claude, codex, kimi, grok, agy") {
		t.Fatalf("unexpected empty-config refusal: %q", err.Error())
	}
}
