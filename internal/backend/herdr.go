package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/DevriesL/huddle/internal/adapters"
)

const herdrPollInterval = 3 * time.Second

var herdrShells = map[string]bool{
	"zsh":   true,
	"bash":  true,
	"fish":  true,
	"sh":    true,
	"dash":  true,
	"ksh":   true,
	"-zsh":  true,
	"-bash": true,
}

// herdrTokenFields are the huddle_<field> pane tokens persisted on herdr panes.
var herdrTokenFields = []string{
	"id",
	"agent",
	"tier",
	"parent",
	"parent_pane",
	"kind",
	"profile",
	"project",
	"charter",
	"doing",
	"description",
	"managed",
}

// Herdr implements Backend for a single herdr (0.9.5) session via `herdr --session <s> ...`.
// Compiles on Windows for cross-compilation, but herdr is macOS/Linux only.
type Herdr struct {
	Bin     string
	Session string
}

// NewHerdr returns a Herdr backend for session (defaulting to "default").
func NewHerdr(session string) *Herdr {
	if strings.TrimSpace(session) == "" {
		session = "default"
	}
	return &Herdr{Session: session}
}

// FindHerdr locates the herdr CLI executable on macOS/Linux.
func FindHerdr() (string, error) {
	if runtime.GOOS == "windows" {
		return "", errors.New("herdr backend is not supported on Windows")
	}
	if p, err := exec.LookPath("herdr"); err == nil {
		return p, nil
	}
	home, _ := os.UserHomeDir()
	var candidates []string
	if home != "" {
		candidates = append(candidates, filepath.Join(home, ".local", "bin", "herdr"))
	}
	if runtime.GOOS == "darwin" {
		candidates = append(candidates, "/opt/homebrew/bin/herdr")
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c, nil
		}
	}
	return "", errors.New("herdr executable not found on PATH or ~/.local/bin/herdr")
}

func (h *Herdr) resolveBin() (string, error) {
	if h.Bin != "" {
		return h.Bin, nil
	}
	return FindHerdr()
}

func (h *Herdr) sessionName() string {
	if strings.TrimSpace(h.Session) == "" {
		return "default"
	}
	return h.Session
}

func (h *Herdr) localPane(addr string) string {
	if _, pane, ok := ParseHerdrAddr(addr); ok {
		return pane
	}
	return addr
}

func (h *Herdr) qualify(paneID string) string {
	return FormatHerdrAddr(h.sessionName(), paneID)
}

type herdrError struct {
	Code    string
	Message string
}

func (e *herdrError) Error() string { return e.Message }

func (h *Herdr) call(ctx context.Context, args ...string) (json.RawMessage, error) {
	bin, err := h.resolveBin()
	if err != nil {
		return nil, err
	}
	fullArgs := append([]string{"--session", h.sessionName()}, args...)
	cmd := exec.CommandContext(ctx, bin, fullArgs...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	for _, stream := range [][]byte{bytes.TrimSpace(stdout.Bytes()), bytes.TrimSpace(stderr.Bytes())} {
		if len(stream) == 0 || stream[0] != '{' {
			continue
		}
		firstLine := stream
		if idx := bytes.IndexByte(stream, '\n'); idx >= 0 {
			firstLine = stream[:idx]
		}
		var env struct {
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(firstLine, &env) != nil {
			continue
		}
		if env.Error != nil {
			return nil, mapHerdrError(args, env.Error.Code, env.Error.Message)
		}
		if len(env.Result) > 0 {
			return env.Result, nil
		}
	}
	if runErr != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg == "" {
			msg = runErr.Error()
		}
		if strings.Contains(strings.ToLower(msg), "not running") {
			return nil, fmt.Errorf("%w: %s", ErrServerNotRunning, msg)
		}
		return nil, fmt.Errorf("herdr %s failed: %s", strings.Join(args[:min(2, len(args))], " "), msg)
	}
	return json.RawMessage("{}"), nil
}

func (h *Herdr) text(ctx context.Context, args ...string) (string, error) {
	bin, err := h.resolveBin()
	if err != nil {
		return "", err
	}
	fullArgs := append([]string{"--session", h.sessionName()}, args...)
	cmd := exec.CommandContext(ctx, bin, fullArgs...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		trimmed := bytes.TrimSpace(stderr.Bytes())
		if len(trimmed) > 0 && trimmed[0] == '{' {
			var env struct {
				Error *struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(trimmed, &env) == nil && env.Error != nil {
				return "", mapHerdrError(args, env.Error.Code, env.Error.Message)
			}
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		if strings.Contains(strings.ToLower(msg), "not running") {
			return "", fmt.Errorf("%w: %s", ErrServerNotRunning, msg)
		}
		return "", fmt.Errorf("herdr %s failed: %s", strings.Join(args[:min(2, len(args))], " "), msg)
	}
	return strings.ReplaceAll(stdout.String(), "\r\n", "\n"), nil
}

func mapHerdrError(args []string, code, msg string) error {
	prefix := "herdr " + strings.Join(args[:min(2, len(args))], " ")
	fullMsg := fmt.Sprintf("%s: %s", prefix, msg)
	switch code {
	case "agent_not_found", "pane_not_found", "not_found":
		return fmt.Errorf("%w: %s", ErrNotFound, fullMsg)
	case "server_not_running":
		return fmt.Errorf("%w: %s", ErrServerNotRunning, fullMsg)
	default:
		if strings.Contains(strings.ToLower(msg), "not running") {
			return fmt.Errorf("%w: %s", ErrServerNotRunning, fullMsg)
		}
		return &herdrError{Code: code, Message: fullMsg}
	}
}

// --- JSON payloads from herdr 0.9.5 ---

type herdrAgent struct {
	PaneID         string `json:"pane_id"`
	Name           string `json:"name"`
	Agent          string `json:"agent"`
	AgentStatus    string `json:"agent_status"`
	StateChangeSeq int    `json:"state_change_seq"`
}

type herdrPane struct {
	PaneID        string            `json:"pane_id"`
	WorkspaceID   string            `json:"workspace_id"`
	TabID         string            `json:"tab_id"`
	Cwd           string            `json:"cwd"`
	ForegroundCwd string            `json:"foreground_cwd"`
	Title         string            `json:"title"`
	Tokens        map[string]string `json:"tokens"`
}

func (h *Herdr) listAgents(ctx context.Context) ([]herdrAgent, error) {
	raw, err := h.call(ctx, "agent", "list")
	if err != nil {
		return nil, err
	}
	var res struct {
		Agents []herdrAgent `json:"agents"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("parse herdr agent list: %w", err)
	}
	return res.Agents, nil
}

func (h *Herdr) listPanes(ctx context.Context) ([]herdrPane, error) {
	raw, err := h.call(ctx, "pane", "list")
	if err != nil {
		return nil, err
	}
	var res struct {
		Panes []herdrPane `json:"panes"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("parse herdr pane list: %w", err)
	}
	return res.Panes, nil
}

func (h *Herdr) getPane(ctx context.Context, paneID string) (*herdrPane, error) {
	raw, err := h.call(ctx, "pane", "get", paneID)
	if err != nil {
		return nil, err
	}
	var res struct {
		Pane *herdrPane `json:"pane"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("parse herdr pane get %s: %w", paneID, err)
	}
	if res.Pane == nil {
		return nil, ErrNotFound
	}
	return res.Pane, nil
}

func (h *Herdr) getAgent(ctx context.Context, target string) (*herdrAgent, error) {
	if target == "" {
		return nil, ErrNotFound
	}
	raw, err := h.call(ctx, "agent", "get", target)
	if err != nil {
		return nil, err
	}
	var res struct {
		Agent *herdrAgent `json:"agent"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("parse herdr agent get %s: %w", target, err)
	}
	if res.Agent == nil {
		return nil, ErrNotFound
	}
	return res.Agent, nil
}

func (h *Herdr) foregroundProcs(ctx context.Context, paneID string) ([]string, error) {
	raw, err := h.call(ctx, "pane", "process-info", "--pane", paneID)
	if err != nil {
		return nil, err
	}
	var res struct {
		ProcessInfo struct {
			ForegroundProcesses []struct {
				Name string `json:"name"`
			} `json:"foreground_processes"`
		} `json:"process_info"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(res.ProcessInfo.ForegroundProcesses))
	for _, p := range res.ProcessInfo.ForegroundProcesses {
		out = append(out, p.Name)
	}
	return out, nil
}

func (h *Herdr) shellInFront(ctx context.Context, paneID string) bool {
	fg, err := h.foregroundProcs(ctx, paneID)
	if err != nil || len(fg) == 0 {
		return true
	}
	return herdrShells[fg[0]]
}

func (h *Herdr) mapPaneRecord(p herdrPane, ag *herdrAgent) TermRecord {
	labels := make(map[string]string)
	for _, field := range herdrTokenFields {
		if v := p.Tokens["huddle_"+field]; v != "" {
			labels["huddle."+field] = v
		}
	}
	herdrTarget := p.Tokens["huddle_agent"]
	if herdrTarget == "" && ag != nil && ag.Name != "" {
		herdrTarget = ag.Name
	}
	if herdrTarget == "" {
		herdrTarget = p.PaneID
	}

	rec := TermRecord{
		Backend:       KindHerdr,
		Session:       h.sessionName(),
		Address:       h.qualify(p.PaneID),
		RawAddress:    p.PaneID,
		WorkspaceID:   p.WorkspaceID,
		HerdrAgent:    herdrTarget,
		Name:          herdrTarget,
		State:         "live",
		Cwd:           p.Cwd,
		ForegroundCwd: p.ForegroundCwd,
		Title:         p.Title,
		Labels:        labels,
	}
	if ag != nil {
		rec.Reported = true
		rec.HasStatus = ag.AgentStatus != ""
		rec.StatusApp = ag.Agent
		rec.StatusState = ag.AgentStatus
		rec.Turn = ag.StateChangeSeq
		if ag.Name != "" {
			rec.Name = ag.Name
		}
	}
	return rec
}

// --- Backend interface methods ---

// List returns concise summaries of all live panes in this herdr session.
func (h *Herdr) List(ctx context.Context) ([]Terminal, error) {
	recs, err := h.ListDetailed(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Terminal, 0, len(recs))
	for _, r := range recs {
		out = append(out, r.ToTerminal())
	}
	return out, nil
}

// ListDetailed returns full TermRecords for all live panes in this herdr session.
// If the herdr server for this session is not running, returns an empty slice and nil error.
func (h *Herdr) ListDetailed(ctx context.Context) ([]TermRecord, error) {
	panes, err := h.listPanes(ctx)
	if err != nil {
		if errors.Is(err, ErrServerNotRunning) {
			return []TermRecord{}, nil
		}
		return nil, err
	}
	agents, err := h.listAgents(ctx)
	if err != nil {
		if errors.Is(err, ErrServerNotRunning) {
			return []TermRecord{}, nil
		}
		return nil, err
	}
	byPane := make(map[string]*herdrAgent, len(agents))
	for i := range agents {
		if agents[i].PaneID != "" {
			byPane[agents[i].PaneID] = &agents[i]
		}
	}

	out := make([]TermRecord, 0, len(panes))
	for _, p := range panes {
		out = append(out, h.mapPaneRecord(p, byPane[p.PaneID]))
	}
	return out, nil
}

// Get fetches one herdr pane and its live agent status.
func (h *Herdr) Get(ctx context.Context, addr string) (*TermRecord, error) {
	paneID := h.localPane(addr)
	pane, err := h.getPane(ctx, paneID)
	if err != nil {
		return nil, err
	}
	var ag *herdrAgent
	if target := pane.Tokens["huddle_agent"]; target != "" {
		if a, aErr := h.getAgent(ctx, target); aErr == nil {
			ag = a
		}
	}
	if ag == nil {
		if a, aErr := h.getAgent(ctx, paneID); aErr == nil {
			ag = a
		}
	}
	rec := h.mapPaneRecord(*pane, ag)
	return &rec, nil
}

// SetLabels updates huddle_* tokens and publishes sidebar metadata via
// `herdr pane report-metadata`, preserving all existing huddle_* tokens.
func (h *Herdr) SetLabels(ctx context.Context, addr string, labels map[string]string) error {
	if len(labels) == 0 {
		return nil
	}
	paneID := h.localPane(addr)
	pane, err := h.getPane(ctx, paneID)
	if err != nil {
		return err
	}

	merged := make(map[string]string)
	for _, field := range herdrTokenFields {
		if v := pane.Tokens["huddle_"+field]; v != "" {
			merged[field] = v
		}
	}
	for k, v := range labels {
		if !strings.HasPrefix(k, "huddle.") {
			continue
		}
		field := strings.TrimPrefix(k, "huddle.")
		if v == "" {
			delete(merged, field)
		} else {
			merged[field] = v
		}
	}

	if merged["agent"] == "" {
		merged["agent"] = paneID
	}

	id := merged["id"]
	tier := merged["tier"]
	parent := merged["parent"]
	charter := merged["charter"]
	desc := merged["description"]
	doing := merged["doing"]

	display := id
	title := charter
	if tier == "sub" {
		short := id
		if _, after, ok := strings.Cut(id, "/"); ok {
			short = after
		}
		display = fmt.Sprintf("%s ← %s", short, parent)
		title = desc
	}
	if display == "" {
		display = paneID
	}

	args := []string{"pane", "report-metadata", paneID, "--source", "huddle", "--display-agent", display}
	if title != "" {
		args = append(args, "--title", title)
	} else {
		args = append(args, "--clear-title")
	}
	args = append(args, "--token", "huddle=1")
	for _, field := range herdrTokenFields {
		tokName := "huddle_" + field
		if v := merged[field]; v != "" {
			args = append(args, "--token", tokName+"="+v)
		} else {
			args = append(args, "--clear-token", tokName)
		}
	}
	if doing != "" {
		args = append(args, "--state-label", "working="+doing)
	} else {
		args = append(args, "--clear-state-labels")
	}

	_, err = h.call(ctx, args...)
	return err
}

func (h *Herdr) resolveAgentTarget(ctx context.Context, addr string) string {
	paneID := h.localPane(addr)
	if pane, err := h.getPane(ctx, paneID); err == nil {
		if target := pane.Tokens["huddle_agent"]; target != "" {
			return target
		}
	}
	return paneID
}

// Send submits a prompt to the herdr agent via `herdr agent prompt <target> <text>`.
func (h *Herdr) Send(ctx context.Context, addr string, text string, _ string) error {
	target := h.resolveAgentTarget(ctx, addr)
	if _, err := h.call(ctx, "agent", "prompt", target, text); err != nil {
		if errors.Is(err, ErrNotFound) && target != h.localPane(addr) {
			_, err2 := h.call(ctx, "agent", "prompt", h.localPane(addr), text)
			return err2
		}
		return err
	}
	return nil
}

// SendForce types literal text into a pane and presses Enter (used for answering dialogs).
func (h *Herdr) SendForce(ctx context.Context, addr string, text string) error {
	paneID := h.localPane(addr)
	if _, err := h.call(ctx, "pane", "send-text", paneID, text); err != nil {
		return err
	}
	_, err := h.call(ctx, "pane", "send-keys", paneID, "enter")
	return err
}

// Read returns the visible screen (lines <= 0) or recent unwrapped history (lines > 0).
func (h *Herdr) Read(ctx context.Context, addr string, lines int) (string, error) {
	paneID := h.localPane(addr)
	if lines <= 0 {
		return h.text(ctx, "pane", "read", paneID, "--source", "visible")
	}
	if lines < 40 {
		// Read visible screen when a small peek excerpt is requested, matching 1.x cmd_peek.
		return h.text(ctx, "pane", "read", paneID, "--source", "visible")
	}
	return h.text(ctx, "pane", "read", paneID, "--source", "recent-unwrapped", "--lines", strconv.Itoa(lines))
}

// ReadANSI returns the visible screen with ANSI SGR escapes for input_empty detection.
func (h *Herdr) ReadANSI(ctx context.Context, addr string) (string, error) {
	paneID := h.localPane(addr)
	return h.text(ctx, "pane", "read", paneID, "--source", "visible", "--format", "ansi")
}

// Keys presses named keys in a herdr pane via `herdr pane send-keys`.
func (h *Herdr) Keys(ctx context.Context, addr string, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	paneID := h.localPane(addr)
	args := append([]string{"pane", "send-keys", paneID}, keys...)
	_, err := h.call(ctx, args...)
	return err
}

// Interrupt sends the CLI's interrupt key (`ctrl+c` for grok, `esc` for others).
func (h *Herdr) Interrupt(ctx context.Context, addr string) error {
	paneID := h.localPane(addr)
	target := h.resolveAgentTarget(ctx, addr)
	kind := ""
	if pane, err := h.getPane(ctx, paneID); err == nil {
		kind = pane.Tokens["huddle_kind"]
	}
	if kind == "" {
		if ag, err := h.getAgent(ctx, target); err == nil {
			kind = ag.Agent
		}
	}
	keys := []string{"esc"}
	if kind == "grok" {
		keys = []string{"ctrl+c"}
	}
	args := append([]string{"agent", "send-keys", target}, keys...)
	if _, err := h.call(ctx, args...); err != nil {
		if errors.Is(err, ErrNotFound) {
			return h.Keys(ctx, paneID, keys...)
		}
		return err
	}
	return nil
}

// Kill closes the herdr pane via `herdr pane close`.
func (h *Herdr) Kill(ctx context.Context, addr string) error {
	paneID := h.localPane(addr)
	if _, err := h.call(ctx, "pane", "close", paneID); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	return nil
}

// Remove is a no-op on herdr because `pane close` removes the pane immediately.
func (h *Herdr) Remove(_ context.Context, _ string) error {
	return nil
}

// Run creates a tab (or workspace) in this herdr session, publishes initial metadata,
// and starts the CLI with `herdr agent start` (porting 1.x agents.launch).
func (h *Herdr) Run(ctx context.Context, opts RunOptions) (*TermRecord, error) {
	herdrName := opts.Name
	if herdrName == "" {
		herdrName = "huddle-agent"
	}
	kind := opts.Kind
	if kind == "" && opts.Labels != nil {
		kind = opts.Labels["huddle.kind"]
	}
	if kind == "" {
		return nil, errors.New("herdr Run requires CLI kind")
	}

	envArgs := formatHerdrEnvArgs(opts.Env)
	tabLabel := opts.TabLabel
	if tabLabel == "" {
		tabLabel = herdrName
	}
	wsLabel := filepath.Base(strings.TrimRight(opts.Cwd, `/\`))
	if wsLabel == "" || wsLabel == "." || wsLabel == "/" {
		wsLabel = tabLabel
	}

	openPane := func() (string, string, error) {
		focusFlag := "--no-focus"
		if opts.Focus {
			focusFlag = "--focus"
		}
		if opts.WorkspaceID != "" {
			args := append([]string{"tab", "create", "--workspace", opts.WorkspaceID, "--cwd", opts.Cwd, "--label", tabLabel, focusFlag}, envArgs...)
			raw, err := h.call(ctx, args...)
			if err == nil {
				var res struct {
					RootPane struct {
						PaneID string `json:"pane_id"`
					} `json:"root_pane"`
				}
				if json.Unmarshal(raw, &res) == nil && res.RootPane.PaneID != "" {
					return opts.WorkspaceID, res.RootPane.PaneID, nil
				}
			}
		}
		args := append([]string{"workspace", "create", "--cwd", opts.Cwd, "--label", wsLabel, focusFlag}, envArgs...)
		raw, err := h.call(ctx, args...)
		if err != nil {
			return "", "", err
		}
		var res struct {
			Workspace struct {
				WorkspaceID string `json:"workspace_id"`
			} `json:"workspace"`
			RootPane struct {
				PaneID string `json:"pane_id"`
			} `json:"root_pane"`
		}
		if err := json.Unmarshal(raw, &res); err != nil || res.RootPane.PaneID == "" {
			return "", "", fmt.Errorf("parse herdr workspace create: %s", string(raw))
		}
		return res.Workspace.WorkspaceID, res.RootPane.PaneID, nil
	}

	adapter := adapters.Get(kind)
	for attempt := 0; attempt < 2; attempt++ {
		wsID, paneID, err := openPane()
		if err != nil {
			return nil, err
		}

		// Publish initial tokens & display metadata immediately so sidebar and registry see it.
		initLabels := maps.Clone(opts.Labels)
		if initLabels == nil {
			initLabels = make(map[string]string)
		}
		initLabels["huddle.agent"] = herdrName
		_ = h.SetLabels(ctx, paneID, initLabels)

		if err := h.startOrExit(ctx, herdrName, kind, paneID, opts.CLIArgs); err != nil {
			_ = h.Kill(ctx, paneID)
			return nil, err
		}

		if ag, getErr := h.getAgent(ctx, herdrName); getErr == nil && ag != nil {
			if opts.Focus {
				_, _ = h.call(ctx, "agent", "focus", herdrName)
			}
			pane, _ := h.getPane(ctx, paneID)
			if pane != nil {
				rec := h.mapPaneRecord(*pane, ag)
				return &rec, nil
			}
			return &TermRecord{
				Backend:     KindHerdr,
				Session:     h.sessionName(),
				Address:     h.qualify(paneID),
				RawAddress:  paneID,
				WorkspaceID: wsID,
				HerdrAgent:  herdrName,
				Name:        herdrName,
				State:       "live",
				Cwd:         opts.Cwd,
				Reported:    true,
				HasStatus:   ag.AgentStatus != "",
				StatusApp:   ag.Agent,
				StatusState: ag.AgentStatus,
				Turn:        ag.StateChangeSeq,
				Labels:      initLabels,
			}, nil
		}

		screen, _ := h.Read(ctx, paneID, 0)
		if h.shellInFront(ctx, paneID) {
			_ = h.Kill(ctx, paneID)
			return nil, fmt.Errorf("%s exited at startup:\n%s", kind, adapters.Excerpt(screen, 8))
		}
		if attempt == 1 {
			_ = h.Kill(ctx, paneID)
			return nil, fmt.Errorf("herdr did not register %s:\n%s", kind, adapters.Excerpt(screen, 14))
		}
		// CLI may be behind a pre-registration startup dialog (e.g., Kimi trust prompt).
		if opts.Trusted && adapter != nil {
			h.answerStartupGates(ctx, paneID, adapter, 3*time.Second, 30*time.Second)
		}
		_ = h.Kill(ctx, paneID)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(1 * time.Second):
		}
	}
	return nil, fmt.Errorf("herdr did not register %s", kind)
}

func (h *Herdr) startOrExit(ctx context.Context, name, kind, paneID string, cliArgs []string) error {
	startArgs := []string{"agent", "start", name, "--kind", kind, "--pane", paneID, "--timeout", "45000"}
	if len(cliArgs) > 0 {
		startArgs = append(startArgs, "--")
		startArgs = append(startArgs, cliArgs...)
	}

	startCtx, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, err := h.call(startCtx, startArgs...)
		done <- err
	}()

	begun := time.Now()
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case err := <-done:
			if err == nil {
				return nil
			}
			var he *herdrError
			if errors.As(err, &he) && (he.Code == "agent_not_ready" || strings.Contains(strings.ToLower(he.Message), "timed out")) {
				return nil
			}
			if strings.Contains(strings.ToLower(err.Error()), "timed out") {
				return nil
			}
			return err
		case <-ticker.C:
			if time.Since(begun) > 5*time.Second && h.shellInFront(ctx, paneID) {
				cancel()
				return nil
			}
		case <-ctx.Done():
			cancel()
			return ctx.Err()
		}
	}
}

func (h *Herdr) answerStartupGates(ctx context.Context, paneID string, adapter adapters.Adapter, quiet, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	calm := time.Now()
	for time.Now().Before(deadline) && time.Since(calm) < quiet {
		if ctx.Err() != nil {
			return
		}
		screen, _ := h.Read(ctx, paneID, 0)
		if gate, batches := adapter.StartupGate(screen, true); gate != "" {
			for _, batch := range batches {
				_ = h.Keys(ctx, paneID, batch...)
				select {
				case <-ctx.Done():
					return
				case <-time.After(600 * time.Millisecond):
				}
			}
			calm = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(1 * time.Second):
		}
	}
}

func formatHerdrEnvArgs(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys)*2)
	for _, k := range keys {
		out = append(out, "--env", k+"="+env[k])
	}
	return out
}

// WatchEvents polls this herdr session every few seconds and emits delta events
// (created, status, labels, removed) for live panes and agents.
func (h *Herdr) WatchEvents(ctx context.Context, onEvent func(Event)) error {
	prev := make(map[string]TermRecord)
	pollOnce := func() {
		pollCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		recs, err := h.ListDetailed(pollCtx)
		cancel()
		if err != nil {
			return
		}

		cur := make(map[string]TermRecord, len(recs))
		for _, r := range recs {
			cur[r.Address] = r
		}

		for addr, r := range cur {
			old, existed := prev[addr]
			if !existed {
				rCopy := r
				onEvent(Event{
					Kind:     EventCreated,
					Backend:  KindHerdr,
					Session:  h.sessionName(),
					Terminal: addr,
					Record:   &rCopy,
				})
				if r.Reported && r.HasStatus {
					onEvent(Event{
						Kind:        EventStatus,
						Backend:     KindHerdr,
						Session:     h.sessionName(),
						Terminal:    addr,
						Reported:    r.Reported,
						HasStatus:   r.HasStatus,
						StatusApp:   r.StatusApp,
						StatusState: r.StatusState,
						Turn:        r.Turn,
						HasTurn:     true,
					})
				}
				continue
			}

			if !maps.Equal(old.Labels, r.Labels) {
				onEvent(Event{
					Kind:     EventLabels,
					Backend:  KindHerdr,
					Session:  h.sessionName(),
					Terminal: addr,
					Labels:   maps.Clone(r.Labels),
				})
			}
			if old.Reported != r.Reported ||
				old.HasStatus != r.HasStatus ||
				old.StatusApp != r.StatusApp ||
				old.StatusState != r.StatusState ||
				old.Turn != r.Turn {
				onEvent(Event{
					Kind:        EventStatus,
					Backend:     KindHerdr,
					Session:     h.sessionName(),
					Terminal:    addr,
					Reported:    r.Reported,
					HasStatus:   r.HasStatus,
					StatusApp:   r.StatusApp,
					StatusState: r.StatusState,
					Turn:        r.Turn,
					HasTurn:     true,
				})
			}
		}

		for addr := range prev {
			if _, ok := cur[addr]; !ok {
				onEvent(Event{
					Kind:     EventRemoved,
					Backend:  KindHerdr,
					Session:  h.sessionName(),
					Terminal: addr,
				})
			}
		}

		prev = cur
	}

	pollOnce()
	ticker := time.NewTicker(herdrPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			pollOnce()
		}
	}
}
