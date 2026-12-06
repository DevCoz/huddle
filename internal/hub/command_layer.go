package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/DevriesL/huddle/internal/adapters"
	"github.com/DevriesL/huddle/internal/backend"
	"github.com/DevriesL/huddle/internal/config"
	"github.com/DevriesL/huddle/internal/ipc"
)

// --- Public command-layer result types (used by MCP tools and CLI) ---

// MCPAgent describes a live main agent or subagent.
type MCPAgent struct {
	ID      string `json:"id"`
	Backend string `json:"backend,omitempty"`
	Session string `json:"session"` // "herdr-app" or "herdr:<session>"
	Tier    string `json:"tier"`
	Parent  string `json:"parent,omitempty"`
	CLI     string `json:"cli"`
	Profile string `json:"profile,omitempty"`
	Project string `json:"project"`
	Status  string `json:"status"`
	Charter string `json:"charter,omitempty"`
	Doing   string `json:"doing,omitempty"`
	Turn    int    `json:"turn"`
	Address string `json:"address"`
}

// MCPSession is one session agents run in: herdr-app, or one herdr session.
// Agents in a session see and reach only each other; desktop apps see them all.
type MCPSession struct {
	Name    string `json:"name"`              // "herdr-app" or "herdr:<session>"
	App     string `json:"app"`               // "herdr-app" or "herdr"
	Running bool   `json:"running"`           // herdr: its server is running
	Default bool   `json:"default,omitempty"` // herdr's default session
	Agents  int    `json:"agents"`            // live main agents and subagents in it
}

// MCPAgentList is returned by ListAllAgents.
type MCPAgentList struct {
	Sessions []MCPSession `json:"sessions"`
	Agents   []MCPAgent   `json:"agents"`
}

// MCPPeekResult is returned by PeekAgent.
type MCPPeekResult struct {
	Agent   string `json:"agent"`
	Address string `json:"address"`
	CLI     string `json:"cli"`
	Tier    string `json:"tier"`
	Status  string `json:"status"`
	Blocked bool   `json:"blocked"`
	Turn    int    `json:"turn"`
	Screen  string `json:"screen"`
}

// MCPMessageResult is returned by SendMCPMessage.
type MCPMessageResult struct {
	ID      string `json:"id"`
	Agent   string `json:"agent"`
	Address string `json:"address"`
}

// MCPAskResult is returned by AskMCP.
type MCPAskResult struct {
	ID      string `json:"id"`
	Agent   string `json:"agent"`
	Address string `json:"address"`
}

// MCPInterruptResult is returned by InterruptAgent.
type MCPInterruptResult struct {
	Agent       string `json:"agent"`
	Address     string `json:"address"`
	Interrupted bool   `json:"interrupted"`
}

// MCPAnswerResult is returned by AnswerDialog.
type MCPAnswerResult struct {
	Agent   string `json:"agent"`
	Address string `json:"address"`
	Status  string `json:"status"`
	Blocked bool   `json:"blocked"`
	Screen  string `json:"screen"`
}

// MCPCloseResult is returned by CloseAgent.
type MCPCloseResult struct {
	Agent   string `json:"agent"`
	Address string `json:"address"`
	Closed  bool   `json:"closed"`
}

// MCPGetResultOut is returned by GetResult for message, question, and start IDs.
type MCPGetResultOut struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"` // "message", "question", "start"
	Agent      string `json:"agent"`
	Address    string `json:"address,omitempty"`
	Status     string `json:"status"`
	AgentState string `json:"agent_state,omitempty"`
	Result     string `json:"result,omitempty"`
	Reply      string `json:"reply,omitempty"`
	Screen     string `json:"screen,omitempty"`
	Note       string `json:"note,omitempty"`
	Took       string `json:"took,omitempty"`
}

// StartMainOptions configures starting a new main agent via StartMain.
type StartMainOptions struct {
	CLI         string
	Profile     string
	Backend     string
	Session     string
	Dir         string
	Prompt      string
	Name        string
	FromMCP     bool
	CallerLabel string
}

// OpRecord is persisted at <runtime>/ops/<id>.json for MCP message and start operations.
type OpRecord struct {
	ID               string  `json:"id"`
	Kind             string  `json:"kind"` // "message" or "start"
	AgentID          string  `json:"agent_id"`
	AgentAddr        string  `json:"agent_addr"`
	CLI              string  `json:"cli"`
	HasPrompt        bool    `json:"has_prompt,omitempty"`
	Status           string  `json:"status"` // queued, delivered, starting, ready, running, blocked, done, interrupted, error, exited
	CreatedAt        float64 `json:"created_at"`
	DeliveredAt      float64 `json:"delivered_at,omitempty"`
	StartedAt        float64 `json:"started_at,omitempty"`
	EndedAt          float64 `json:"ended_at,omitempty"`
	BaseTurn         int     `json:"base_turn"`
	StartedFromError bool    `json:"started_from_error,omitempty"`
	StopRequested    float64 `json:"stop_requested,omitempty"`
	SessionID        string  `json:"session_id,omitempty"`
	Marker           string  `json:"marker,omitempty"`
	LaunchedAt       float64 `json:"launched_at,omitempty"`
	TranscriptPath   string  `json:"transcript_path,omitempty"`
	MarkOffset       int64   `json:"mark_offset,omitempty"`
	MarkText         string  `json:"mark_text,omitempty"`
	Result           string  `json:"result,omitempty"`
	Screen           string  `json:"screen,omitempty"`
	Note             string  `json:"note,omitempty"`
}

func (op *OpRecord) isTerminal() bool {
	if op == nil {
		return false
	}
	switch op.Status {
	case "ready", "done", "interrupted", "error", "exited":
		return true
	default:
		return false
	}
}

func (op *OpRecord) took() string {
	start := op.StartedAt
	if start == 0 {
		start = op.DeliveredAt
	}
	if start == 0 {
		start = op.CreatedAt
	}
	if start == 0 {
		return "0s"
	}
	end := op.EndedAt
	if end == 0 {
		end = nowUnix()
	}
	sec := int(end - start)
	if sec < 0 {
		sec = 0
	}
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	return fmt.Sprintf("%dm%02ds", sec/60, sec%60)
}

type activeOp struct {
	id      string
	agentID string
	addr    string
	wake    chan struct{}
}

func (h *Hub) wakeOpsByAddr(addr string) {
	h.opMu.Lock()
	defer h.opMu.Unlock()
	for _, ao := range h.activeOps {
		if ao.addr == addr {
			signalWake(ao.wake)
		}
	}
}

func (h *Hub) wakeAllOps() {
	h.opMu.Lock()
	defer h.opMu.Unlock()
	for _, ao := range h.activeOps {
		signalWake(ao.wake)
	}
}

func (h *Hub) clearActiveOp(ao *activeOp) {
	h.opMu.Lock()
	defer h.opMu.Unlock()
	if cur, ok := h.activeOps[ao.id]; ok && cur == ao {
		delete(h.activeOps, ao.id)
	}
}

// --- Shared Main-Agent Starter (used by `huddle <cli>` and MCP `start_agent`) ---

// StartMain starts a new main agent on hc (herdr-app tab) or herdr (workspace tab),
// adopts it immediately with its chosen ID, and asynchronously runs startup gates and any first prompt.
func (h *Hub) StartMain(ctx context.Context, from ipc.FromInfo, opts StartMainOptions) (*ipc.StartMainResult, error) {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}
	targetBackend, targetSession, err := h.resolveStartSession(ctx, from, opts)
	if err != nil {
		return nil, err
	}
	if targetBackend == backend.KindHerdr {
		h.EnsureHerdrSession(targetSession)
	}

	var caller *ipc.AgentRecord
	if !opts.FromMCP {
		caller = h.resolveCaller(from)
		if caller != nil && caller.Tier == "sub" {
			return nil, refused("subagents cannot start main agents")
		}
	}

	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}

	profile, err := resolveMainStartProfile(cfg, opts.CLI, opts.Profile)
	if err != nil {
		return nil, err
	}
	cliBin := config.FindCLI(profile.Kind)
	if cliBin == "" {
		return nil, refused("%s is not installed on this machine", profile.Kind)
	}

	cwd, err := resolveStartDir(opts.Dir, from.CWD)
	if err != nil {
		return nil, err
	}
	project := ProjectRoot(ctx, cwd)

	trusted := false
	if opts.FromMCP || caller == nil {
		trusted = true
	} else {
		trusted = isFolderOwnedByParent(cwd, caller.CWD, caller.Project)
	}

	agentID, hcName, err := h.allocateMainIdentity(project, profile.Kind, opts.Name)
	if err != nil {
		return nil, err
	}

	adapter := adapters.Get(profile.Kind)
	if adapter == nil {
		return nil, refused("unsupported CLI kind %q", profile.Kind)
	}
	identity := MainIdentity(agentID, cwd)

	var sessionID string
	if profile.Kind == "claude" {
		sessionID = newUUIDv4()
	}

	var logPath string
	wantedMode := adapter.WantedMode(profile.Args)
	if wantedMode != "" {
		logPath = adapter.StartupLogPath(agentID)
		if logPath != "" {
			_ = os.MkdirAll(filepath.Dir(logPath), 0o700)
		}
	}

	cliArgs := adapter.LaunchArgs(profile.Args, identity, sessionID, logPath)
	argv := append([]string{cliBin}, cliArgs...)

	charter := h.rememberedCharter(agentID)
	labels := map[string]string{
		LabelID:      agentID,
		LabelTier:    "main",
		LabelKind:    profile.Kind,
		LabelProject: project,
		LabelManaged: "1",
		LabelCharter: charter,
		LabelDoing:   "",
	}

	var (
		spaceID     string
		tabID       string
		workspaceID string
	)
	if targetBackend == backend.KindHC {
		spaceID = h.resolveMainSpaceID(ctx, from, opts.FromMCP, project, cwd)
		tabID = "tb" + randomHex(16)
		labels[LabelHerdrSpace] = spaceID
		labels[LabelHerdrTab] = tabID
	} else {
		workspaceID = h.resolveHerdrWorkspaceID(ctx, from, opts.FromMCP, targetSession, project, cwd)
		if hcName == "" {
			hcName = HCName(agentID, "main")
		}
		labels[LabelHerdrAgent] = hcName
	}

	env := buildManagedAgentEnv()
	if targetBackend == backend.KindHerdr {
		env["HUDDLE_ID"] = agentID
		env["HUDDLE_HERDR_SESSION"] = targetSession
	}

	runTimeout := 30 * time.Second
	if targetBackend == backend.KindHerdr {
		runTimeout = 120 * time.Second
	}
	runCtx, cancelRun := context.WithTimeout(ctx, runTimeout)
	rec, err := h.backend.Run(runCtx, backend.RunOptions{
		Backend:     targetBackend,
		Session:     targetSession,
		Kind:        profile.Kind,
		Name:        hcName,
		Parent:      "",
		WorkspaceID: workspaceID,
		TabLabel:    agentID,
		Keep:        true,
		Cwd:         cwd,
		Labels:      labels,
		Env:         env,
		Argv:        argv,
		CLIArgs:     cliArgs,
		Trusted:     trusted,
	})
	cancelRun()
	if err != nil {
		return nil, fmt.Errorf("start %s: %w", profile.Kind, err)
	}

	h.mu.Lock()
	h.terms[rec.Address] = *rec
	h.mu.Unlock()
	if targetBackend == backend.KindHerdr {
		h.logf("started main agent id=%s backend=herdr session=%s kind=%s addr=%s workspace=%s cwd=%s", agentID, targetSession, profile.Kind, rec.Address, rec.WorkspaceID, cwd)
	} else {
		h.logf("started main agent id=%s backend=hc kind=%s addr=%s space=%s tab=%s cwd=%s", agentID, profile.Kind, rec.Address, spaceID, tabID, cwd)
	}

	opID := h.newOpID("s")
	prompt := strings.TrimSpace(opts.Prompt)
	hasPrompt := prompt != ""

	var marker string
	if hasPrompt && opts.FromMCP {
		marker = MCPMessageMarker(opID)
	}

	now := nowUnix()
	op := OpRecord{
		ID:         opID,
		Kind:       "start",
		AgentID:    agentID,
		AgentAddr:  rec.Address,
		CLI:        profile.Kind,
		HasPrompt:  hasPrompt,
		Status:     "starting",
		CreatedAt:  now,
		LaunchedAt: now,
		SessionID:  sessionID,
		Marker:     marker,
	}
	if err := h.saveOp(op); err != nil {
		return nil, err
	}

	ao := &activeOp{
		id:      opID,
		agentID: agentID,
		addr:    rec.Address,
		wake:    make(chan struct{}, 1),
	}
	h.opMu.Lock()
	h.activeOps[opID] = ao
	h.opMu.Unlock()

	go h.runStartMainLifecycle(ao, op, startMainParams{
		adapter:     adapter,
		profile:     profile,
		identity:    identity,
		trusted:     trusted,
		wantedMode:  wantedMode,
		logPath:     logPath,
		prompt:      prompt,
		fromMCP:     opts.FromMCP,
		callerLabel: opts.CallerLabel,
	})

	return &ipc.StartMainResult{
		ID:      opID,
		Agent:   agentID,
		Address: rec.Address,
	}, nil
}

type startMainParams struct {
	adapter     adapters.Adapter
	profile     config.Profile
	identity    string
	trusted     bool
	wantedMode  string
	logPath     string
	prompt      string
	fromMCP     bool
	callerLabel string
}

func (h *Hub) runStartMainLifecycle(ao *activeOp, op OpRecord, sp startMainParams) {
	defer h.clearActiveOp(ao)

	if err := h.settleSubagent(op.AgentAddr, sp.adapter, sp.trusted, sp.wantedMode, sp.logPath, 180*time.Second); err != nil {
		if h.runCtx.Err() != nil {
			return
		}
		// Check whether the terminal exited or is blocked at a dialog.
		getCtx, cancelGet := context.WithTimeout(h.runCtx, 5*time.Second)
		rec, getErr := h.backend.Get(getCtx, op.AgentAddr)
		cancelGet()
		if getErr != nil || (rec != nil && rec.State != "" && rec.State != "live") {
			h.finishOp(op, "exited", "", fmt.Sprintf("could not start %s: %v", sp.profile.Kind, err))
			return
		}
		if rec != nil && rec.StatusState == "blocked" {
			readCtx, cancelRead := context.WithTimeout(h.runCtx, 5*time.Second)
			screen, _ := h.backend.Read(readCtx, op.AgentAddr, 0)
			cancelRead()
			op.Status = "blocked"
			op.Screen = adapters.Excerpt(screen, 14)
			op.Note = err.Error()
			_ = h.saveOp(op)
			return
		}
		h.finishOp(op, "error", "", fmt.Sprintf("could not start %s: %v", sp.profile.Kind, err))
		return
	}

	for _, cmd := range adapters.NonTaskAfterStart(sp.adapter, sp.profile.AfterStart) {
		sendCtx, cancelSend := context.WithTimeout(h.runCtx, 20*time.Second)
		_ = h.backend.Send(sendCtx, op.AgentAddr, cmd, "")
		cancelSend()
		if !sleepCtx(h.runCtx, 2*time.Second) {
			return
		}
	}

	if !op.HasPrompt {
		h.finishOp(op, "ready", "", "")
		return
	}

	body := sp.prompt
	if sp.fromMCP {
		body = FormatMCPMessage(op.ID, sp.callerLabel, sp.prompt)
	}
	msg := adapters.FirstMessage(sp.adapter, sp.identity, "", body, sp.profile.AfterStart)

	updated, err := h.deliverStartPrompt(op, msg)
	if err != nil {
		if h.runCtx.Err() != nil {
			return
		}
		if errors.Is(err, backend.ErrNotFound) || errors.Is(err, backend.ErrFinished) {
			h.finishOp(op, "exited", "", "The CLI exited before the prompt was delivered.")
			return
		}
		h.finishOp(op, "error", "", fmt.Sprintf("huddle could not deliver the prompt: %v", err))
		return
	}

	h.followOpTurnLoop(ao, updated)
}

func (h *Hub) deliverStartPrompt(op OpRecord, prompt string) (OpRecord, error) {
	waitDeadline := time.Now().Add(60 * time.Second)
	var rec *backend.TermRecord
	for {
		if h.runCtx.Err() != nil {
			return op, h.runCtx.Err()
		}
		getCtx, cancelGet := context.WithTimeout(h.runCtx, 10*time.Second)
		r, err := h.backend.Get(getCtx, op.AgentAddr)
		cancelGet()
		if err != nil {
			return op, err
		}
		if r.State != "" && r.State != "live" {
			return op, backend.ErrFinished
		}
		if r.HasStatus && (r.StatusState == "idle" || r.StatusState == "done" || r.StatusState == "error") {
			rec = r
			break
		}
		if time.Now().After(waitDeadline) {
			return op, errors.New("agent did not become idle before prompt delivery")
		}
		if !sleepCtx(h.runCtx, 500*time.Millisecond) {
			return op, h.runCtx.Err()
		}
	}

	wasError := rec.StatusState == "error"
	op.BaseTurn = rec.Turn
	op.StartedFromError = wasError
	op.DeliveredAt = nowUnix()
	op.Status = "delivered"
	_ = h.saveOp(op)

	ifStatus := ""
	if rec.StatusState == "idle" {
		ifStatus = "idle"
	}
	sendCtx, cancelSend := context.WithTimeout(h.runCtx, 75*time.Second)
	err := h.backend.Send(sendCtx, op.AgentAddr, prompt, ifStatus)
	cancelSend()
	if err != nil {
		return op, err
	}

	if err := h.confirmOpStarted(op.AgentAddr, op.BaseTurn, wasError); err != nil {
		return op, err
	}

	op.Status = "running"
	op.StartedAt = nowUnix()
	_ = h.saveOp(op)
	return op, nil
}

func (h *Hub) confirmOpStarted(addr string, baseTurn int, wasError bool) error {
	confirm := func(wait time.Duration) (bool, error) {
		deadline := time.Now().Add(wait)
		for time.Now().Before(deadline) {
			if h.runCtx.Err() != nil {
				return false, h.runCtx.Err()
			}
			getCtx, cancelGet := context.WithTimeout(h.runCtx, 10*time.Second)
			r, err := h.backend.Get(getCtx, addr)
			cancelGet()
			if err != nil {
				return false, err
			}
			if r.State != "" && r.State != "live" {
				return false, backend.ErrFinished
			}
			if r.Turn > baseTurn || r.StatusState == "working" || r.StatusState == "blocked" || (!wasError && r.StatusState == "error") {
				return true, nil
			}
			if !sleepCtx(h.runCtx, 300*time.Millisecond) {
				return false, h.runCtx.Err()
			}
		}
		return false, nil
	}

	started, err := confirm(15 * time.Second)
	if err != nil {
		return err
	}
	if !started {
		kCtx, cancelK := context.WithTimeout(h.runCtx, 10*time.Second)
		_ = h.backend.Keys(kCtx, addr, "enter")
		cancelK()
		started, err = confirm(10 * time.Second)
		if err != nil {
			return err
		}
		if !started {
			return errors.New("the CLI never started a turn for it")
		}
	}
	return nil
}

// resolveStartSession picks where a new main agent starts: the session the
// caller names (herdr-app, or a herdr session), else the caller's own session,
// else herdr-app (or herdr's default session without herdr-app). A command run
// inside a session starts main agents in that session only; desktop apps and
// terminals outside herdr-app and herdr can pick any session.
func (h *Hub) resolveStartSession(ctx context.Context, from ipc.FromInfo, opts StartMainOptions) (string, string, error) {
	kind := strings.ToLower(strings.TrimSpace(opts.Backend))
	if kind != "" && kind != backend.KindHC && kind != backend.KindHerdr {
		return "", "", refused("unknown backend %q (expected hc or herdr)", opts.Backend)
	}
	session := ""
	if s := strings.TrimSpace(opts.Session); s != "" {
		k, name, ok := backend.ParseScope(s)
		if !ok {
			return "", "", refused("unknown session %q; %s", s, h.sessionsHint(ctx))
		}
		if kind != "" && kind != k {
			return "", "", refused("session %q is not a %s session", s, kind)
		}
		kind, session = k, name
	}

	callerScope := ""
	if !opts.FromMCP {
		callerScope = h.callerScope(from)
	}
	if kind == "" {
		if callerScope != "" {
			kind, session, _ = backend.ParseScope(callerScope)
		} else {
			kind = h.DefaultBackend()
		}
	}
	if kind == backend.KindHerdr && session == "" {
		if !opts.FromMCP {
			session = h.LearnCallerSession(from)
		}
		if session == "" {
			session = strings.TrimSpace(os.Getenv("HUDDLE_HERDR_SESSION"))
		}
		if session == "" {
			session = "default"
		}
	}

	target := backend.ScopeHerdrApp
	if kind == backend.KindHerdr {
		target = backend.HerdrScope(session)
	}
	if callerScope != "" && target != callerScope {
		return "", "", refused("this terminal runs in %s, so main agents started from it start there too", callerScope)
	}

	sm, _ := h.backend.(backend.SessionManager)
	if kind == backend.KindHC {
		if sm != nil && !sm.HasHC() {
			return "", "", refused("herdr-app is not installed; %s", h.sessionsHint(ctx))
		}
		return kind, "", nil
	}
	if sm != nil {
		if !sm.HasHerdr() {
			return "", "", refused("herdr is not installed; %s", h.sessionsHint(ctx))
		}
		if infos := sm.HerdrSessionList(ctx); len(infos) > 0 {
			running := false
			for _, info := range infos {
				if info.Name == session && info.Running {
					running = true
				}
			}
			if !running {
				return "", "", refused("herdr session %q is not running; %s", session, h.sessionsHint(ctx))
			}
		}
	}
	return kind, session, nil
}

// sessionsHint lists the sessions agents can start in, for refusals.
func (h *Hub) sessionsHint(ctx context.Context) string {
	var names []string
	for _, s := range h.Sessions(ctx) {
		if s.Running {
			names = append(names, s.Name)
		}
	}
	if len(names) == 0 {
		return "no herdr-app or herdr session is running"
	}
	return "sessions: " + strings.Join(names, ", ")
}

func resolveMainStartProfile(cfg *config.Config, cli, profileName string) (config.Profile, error) {
	cli = strings.TrimSpace(cli)
	profileName = strings.TrimSpace(profileName)

	if profileName != "" {
		if p, ok := cfg.Profiles[profileName]; ok {
			return p, nil
		}
		if len(cfg.ProfileOrder) > 0 {
			return config.Profile{}, refused("unknown profile %q; profiles in agents.toml: %s; or use cli with one of %s",
				profileName, strings.Join(cfg.ProfileOrder, ", "), strings.Join(config.Kinds, ", "))
		}
		return config.Profile{}, refused("unknown profile %q; no profiles defined in agents.toml; use cli with one of %s",
			profileName, strings.Join(config.Kinds, ", "))
	}
	if cli != "" {
		if slices.Contains(config.Kinds, cli) {
			return cfg.Mains[cli], nil
		}
		if p, ok := cfg.Profiles[cli]; ok {
			return p, nil
		}
		if len(cfg.ProfileOrder) > 0 {
			return config.Profile{}, refused("unknown CLI or profile %q; use cli with one of %s, or a profile in agents.toml: %s",
				cli, strings.Join(config.Kinds, ", "), strings.Join(cfg.ProfileOrder, ", "))
		}
		return config.Profile{}, refused("unknown CLI or profile %q; use cli with one of %s",
			cli, strings.Join(config.Kinds, ", "))
	}
	return config.Profile{}, refused("provide cli (one of %s) or profile", strings.Join(config.Kinds, ", "))
}

func resolveStartDir(dir, baseCWD string) (string, error) {
	d := strings.TrimSpace(dir)
	if d == "" {
		d = strings.TrimSpace(baseCWD)
	}
	if d == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("resolve folder: %w", err)
		}
		d = wd
	}
	if d == "~" || strings.HasPrefix(d, "~/") || strings.HasPrefix(d, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if d == "~" {
				d = home
			} else {
				d = filepath.Join(home, d[2:])
			}
		}
	}
	if !filepath.IsAbs(d) && baseCWD != "" {
		d = filepath.Join(baseCWD, d)
	}
	abs, err := filepath.Abs(d)
	if err != nil {
		return "", refused("invalid folder %q: %v", dir, err)
	}
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return "", refused("no such directory %s", abs)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	return abs, nil
}

func (h *Hub) allocateMainIdentity(project, kind, requestedName string) (string, string, error) {
	h.mu.RLock()
	takenIDs := make(map[string]bool, len(h.terms))
	takenNames := make(map[string]bool, len(h.terms))
	for _, rec := range h.terms {
		if rec.State != "" && rec.State != "live" {
			continue
		}
		if rec.Name != "" {
			takenNames[rec.Name] = true
		}
		if a, ok := toAgentRecord(rec); ok && a.ID != "" {
			takenIDs[a.ID] = true
		}
	}
	h.mu.RUnlock()

	var base string
	if trimmed := strings.TrimSpace(requestedName); trimmed != "" {
		base = trimCap(Slug(trimmed), 40)
		if base == "" {
			return "", "", refused("invalid agent name %q", requestedName)
		}
	} else {
		base = MainID(project, kind)
	}

	agentID := UniqueMainID(base, takenIDs)
	hcName := HCName(agentID, "main")
	if takenNames[hcName] {
		hcName = ""
	}
	return agentID, hcName, nil
}

func stripMachinePrefix(id string) string {
	id = strings.TrimSpace(id)
	if _, after, ok := strings.Cut(id, "/"); ok && after != "" {
		return after
	}
	return id
}

func (h *Hub) resolveMainSpaceID(ctx context.Context, from ipc.FromInfo, fromMCP bool, project, cwd string) string {
	h.mu.RLock()
	termsCopy := make(map[string]backend.TermRecord, len(h.terms))
	for k, v := range h.terms {
		termsCopy[k] = v
	}
	h.mu.RUnlock()

	// 1. CLI `huddle <cli>` from a herdr-app terminal: open a new tab in that terminal's space.
	if !fromMCP {
		if termID := strings.TrimSpace(from.Env["HC_TERMINAL_ID"]); termID != "" {
			if sp := findSpaceForTerminal(termsCopy, termID); sp != "" {
				return sp
			}
		}
	}

	// 2. Reuse the space of an existing live terminal already in the same project.
	addrs := make([]string, 0, len(termsCopy))
	for addr := range termsCopy {
		addrs = append(addrs, addr)
	}
	sort.Strings(addrs)

	for _, addr := range addrs {
		rec := termsCopy[addr]
		if rec.State != "" && rec.State != "live" {
			continue
		}
		sp := stripMachinePrefix(rec.Labels[LabelHerdrSpace])
		if sp == "" {
			continue
		}
		recProj := rec.Labels[LabelProject]
		if recProj != "" && samePath(recProj, project) {
			return sp
		}
		if folder := rec.Folder(); folder != "" {
			if samePath(folder, cwd) || samePath(ProjectRoot(ctx, folder), project) {
				return sp
			}
		}
	}

	// 3. No matching space found: invent a new space ID (herdr-app creates it).
	return "sp" + randomHex(16)
}

func (h *Hub) resolveHerdrWorkspaceID(ctx context.Context, from ipc.FromInfo, fromMCP bool, session, project, cwd string) string {
	h.mu.RLock()
	termsCopy := make(map[string]backend.TermRecord, len(h.terms))
	for k, v := range h.terms {
		termsCopy[k] = v
	}
	h.mu.RUnlock()

	// 1. CLI `huddle <cli>` from a herdr pane: open a new tab in the caller's workspace.
	if !fromMCP {
		if paneID := strings.TrimSpace(from.Env["HERDR_PANE_ID"]); paneID != "" {
			qAddr := backend.FormatHerdrAddr(session, paneID)
			if rec, ok := termsCopy[qAddr]; ok && rec.WorkspaceID != "" {
				return rec.WorkspaceID
			}
		}
	}

	// 2. Reuse the workspace of an existing live pane in this session already in the same project.
	addrs := make([]string, 0, len(termsCopy))
	for addr := range termsCopy {
		addrs = append(addrs, addr)
	}
	sort.Strings(addrs)

	for _, addr := range addrs {
		rec := termsCopy[addr]
		if rec.BackendKind() != backend.KindHerdr || rec.Session != session || rec.WorkspaceID == "" {
			continue
		}
		if rec.State != "" && rec.State != "live" {
			continue
		}
		if recProj := rec.Labels[LabelProject]; recProj != "" && samePath(recProj, project) {
			return rec.WorkspaceID
		}
		if folder := rec.Folder(); folder != "" {
			if samePath(folder, cwd) || samePath(ProjectRoot(ctx, folder), project) {
				return rec.WorkspaceID
			}
		}
	}
	return ""
}

func findSpaceForTerminal(terms map[string]backend.TermRecord, startAddr string) string {
	visited := make(map[string]bool)
	addr := startAddr
	for i := 0; i < 16 && addr != "" && !visited[addr]; i++ {
		visited[addr] = true
		rec, ok := terms[addr]
		if !ok {
			return ""
		}
		if sp := stripMachinePrefix(rec.Labels[LabelHerdrSpace]); sp != "" {
			return sp
		}
		addr = rec.Parent
	}
	return ""
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if ca == cb {
		return true
	}
	if ra, err := filepath.EvalSymlinks(ca); err == nil {
		ca = ra
	}
	if rb, err := filepath.EvalSymlinks(cb); err == nil {
		cb = rb
	}
	return ca == cb
}

func buildManagedAgentEnv() map[string]string {
	env := make(map[string]string)
	for _, key := range []string{"HUDDLE_CONFIG", "HUDDLE_RUNTIME", "HUDDLE_RELAY", "HUDDLE_MCP_PORT", "HUDDLE_SKILL_DIR"} {
		if v := os.Getenv(key); v != "" {
			env[key] = v
		}
	}
	// Ensure agents started by huddle find this huddle binary on PATH.
	if exe, err := os.Executable(); err == nil && exe != "" {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		exeDir := filepath.Dir(exe)
		curPath := os.Getenv("PATH")
		parts := filepath.SplitList(curPath)
		if len(parts) == 0 || parts[0] != exeDir {
			if curPath != "" {
				env["PATH"] = exeDir + string(os.PathListSeparator) + curPath
			} else {
				env["PATH"] = exeDir
			}
		}
	}
	return env
}

// --- MCP Command-Layer Hub Operations ---

// Sessions lists the sessions agents run in: herdr-app when installed, then
// every herdr session (`herdr session list`), the default one first.
func (h *Hub) Sessions(ctx context.Context) []MCPSession {
	sm, ok := h.backend.(backend.SessionManager)
	if !ok {
		return []MCPSession{{Name: backend.ScopeHerdrApp, App: "herdr-app", Running: true}}
	}
	var out []MCPSession
	if sm.HasHC() {
		out = append(out, MCPSession{Name: backend.ScopeHerdrApp, App: "herdr-app", Running: true})
	}
	if sm.HasHerdr() {
		infos := sm.HerdrSessionList(ctx)
		if len(infos) == 0 {
			for _, name := range sm.HerdrSessions() {
				infos = append(infos, backend.HerdrSessionInfo{Name: name, Running: true, Default: name == "default"})
			}
		}
		for _, info := range infos {
			out = append(out, MCPSession{Name: backend.HerdrScope(info.Name), App: "herdr", Running: info.Running, Default: info.Default})
		}
	}
	return out
}

// ListAllAgents returns every session and every live main agent and subagent in them.
func (h *Hub) ListAllAgents(ctx context.Context) (*MCPAgentList, error) {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}

	mains := h.listMains()
	subs := h.listSubs("")
	agents := make([]MCPAgent, 0, len(mains)+len(subs))
	for _, m := range mains {
		agents = append(agents, MCPAgent{
			ID:      m.ID,
			Backend: m.Backend,
			Session: m.Scope,
			Tier:    m.Tier,
			CLI:     m.Kind,
			Project: m.Project,
			Status:  m.State,
			Charter: m.Charter,
			Doing:   m.Doing,
			Turn:    m.TurnCount,
			Address: m.Terminal,
		})
	}
	for _, s := range subs {
		turn := s.TurnCount
		if tr := h.loadTurn(s.ID); tr != nil && tr.N > 0 {
			turn = tr.N
		}
		agents = append(agents, MCPAgent{
			ID:      s.ID,
			Backend: s.Backend,
			Session: s.Scope,
			Tier:    s.Tier,
			Parent:  s.Parent,
			CLI:     s.Kind,
			Profile: s.Profile,
			Project: s.Project,
			Status:  s.State,
			Charter: s.Charter,
			Doing:   s.Doing,
			Turn:    turn,
			Address: s.Terminal,
		})
	}

	sessions := h.Sessions(ctx)
	index := make(map[string]int, len(sessions))
	for i, sess := range sessions {
		index[sess.Name] = i
	}
	for _, a := range agents {
		i, ok := index[a.Session]
		if !ok {
			app := "herdr"
			if a.Session == backend.ScopeHerdrApp {
				app = "herdr-app"
			}
			sessions = append(sessions, MCPSession{Name: a.Session, App: app, Running: true})
			i = len(sessions) - 1
			index[a.Session] = i
		}
		sessions[i].Agents++
	}
	// Agents grouped by session, in the order of the sessions; mains before their subagents.
	sort.SliceStable(agents, func(i, j int) bool {
		return index[agents[i].Session] < index[agents[j].Session]
	})
	if sessions == nil {
		sessions = []MCPSession{}
	}
	return &MCPAgentList{Sessions: sessions, Agents: agents}, nil
}

// PeekAgent reads the bottom of an agent's terminal screen along with its live status.
func (h *Hub) PeekAgent(ctx context.Context, agentRef string, lines int) (*MCPPeekResult, error) {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}
	target, err := h.resolveAgentByIDOrAddr(agentRef)
	if err != nil {
		return nil, err
	}
	if lines <= 0 {
		lines = 30
	}
	rec, err := h.backend.Get(ctx, target.Terminal)
	if err != nil {
		return nil, err
	}
	screen, err := h.backend.Read(ctx, target.Terminal, lines)
	if err != nil {
		return nil, err
	}
	status := rec.StatusState
	if status == "" {
		status = target.State
	}
	return &MCPPeekResult{
		Agent:   target.ID,
		Address: target.Terminal,
		CLI:     target.Kind,
		Tier:    target.Tier,
		Status:  status,
		Blocked: status == "blocked",
		Turn:    rec.Turn,
		Screen:  adapters.Excerpt(screen, lines),
	}, nil
}

// SendMCPMessage queues a command-layer message to any live agent (main or sub)
// and tracks the turn it starts via the message ID marker.
func (h *Hub) SendMCPMessage(ctx context.Context, agentRef, callerLabel, text string) (*MCPMessageResult, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, refused("message text is required")
	}
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}
	target, err := h.resolveAgentByIDOrAddr(agentRef)
	if err != nil {
		return nil, err
	}

	opID := h.newOpID("m")
	op := OpRecord{
		ID:        opID,
		Kind:      "message",
		AgentID:   target.ID,
		AgentAddr: target.Terminal,
		CLI:       target.Kind,
		HasPrompt: true,
		Status:    "queued",
		CreatedAt: nowUnix(),
		Marker:    MCPMessageMarker(opID),
	}
	if err := h.saveOp(op); err != nil {
		return nil, err
	}

	formatted := FormatMCPMessage(opID, callerLabel, text)
	if err := h.EnqueueWithOp(target.ID, target.Terminal, formatted, opID); err != nil {
		return nil, err
	}
	return &MCPMessageResult{
		ID:      opID,
		Agent:   target.ID,
		Address: target.Terminal,
	}, nil
}

// AskMCP queues a command-layer question to any live agent; the agent answers with `huddle reply`.
func (h *Hub) AskMCP(ctx context.Context, agentRef, callerLabel, question string) (*MCPAskResult, error) {
	question = strings.TrimSpace(question)
	if question == "" {
		return nil, refused("question text is required")
	}
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}
	target, err := h.resolveAgentByIDOrAddr(agentRef)
	if err != nil {
		return nil, err
	}

	h.qMu.Lock()
	qid := h.newQuestionIDLocked()
	q := QuestionRecord{
		ID:      qid,
		From:    "",
		Caller:  NormalizeCallerLabel(callerLabel),
		To:      target.ID,
		Body:    question,
		AskedAt: nowUnix(),
	}
	if err := h.saveQuestionLocked(q); err != nil {
		h.qMu.Unlock()
		return nil, err
	}
	h.qMu.Unlock()

	msg := FormatMCPAsk(qid, callerLabel, question)
	if err := h.Enqueue(target.ID, target.Terminal, msg); err != nil {
		return nil, err
	}
	return &MCPAskResult{
		ID:      qid,
		Agent:   target.ID,
		Address: target.Terminal,
	}, nil
}

// InterruptAgent stops an agent's current turn via `hc interrupt`.
func (h *Hub) InterruptAgent(ctx context.Context, agentRef string) (*MCPInterruptResult, error) {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}
	target, err := h.resolveAgentByIDOrAddr(agentRef)
	if err != nil {
		return nil, err
	}

	now := nowUnix()
	// Mark any active subagent turn as stop-requested.
	if target.Tier == "sub" {
		h.turnMu.Lock()
		if tr := h.loadTurn(target.ID); tr != nil && !tr.isTerminal() {
			tr.StopRequested = now
			_ = h.saveTurn(target.ID, *tr)
		}
		h.turnMu.Unlock()
	}

	// Mark any active MCP ops targeting this agent as stop-requested.
	h.opMu.Lock()
	for id, ao := range h.activeOps {
		if ao.agentID == target.ID || ao.addr == target.Terminal {
			if op := h.loadOp(id); op != nil && !op.isTerminal() {
				op.StopRequested = now
				_ = h.saveOp(*op)
			}
		}
	}
	h.opMu.Unlock()

	if err := h.backend.Interrupt(ctx, target.Terminal); err != nil {
		return nil, err
	}
	h.wakeSubTurnByAddr(target.Terminal)
	h.wakeOpsByAddr(target.Terminal)

	return &MCPInterruptResult{
		Agent:       target.ID,
		Address:     target.Terminal,
		Interrupted: true,
	}, nil
}

// AnswerDialog types optional text and presses keys on a blocked agent, returning the screen after.
func (h *Hub) AnswerDialog(ctx context.Context, agentRef string, keys []string, text string) (*MCPAnswerResult, error) {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}
	target, err := h.resolveAgentByIDOrAddr(agentRef)
	if err != nil {
		return nil, err
	}

	if text != "" {
		if len(keys) == 0 {
			if err := h.backend.SendForce(ctx, target.Terminal, text); err != nil {
				return nil, err
			}
		} else if len(keys) == 1 && strings.EqualFold(keys[0], "enter") {
			if err := h.backend.SendForce(ctx, target.Terminal, text); err != nil {
				return nil, err
			}
			keys = nil
		} else {
			if err := h.backend.Keys(ctx, target.Terminal, textToKeys(text)...); err != nil {
				return nil, err
			}
		}
	}
	if len(keys) > 0 {
		if err := h.backend.Keys(ctx, target.Terminal, keys...); err != nil {
			return nil, err
		}
	}

	_ = sleepCtx(ctx, 1*time.Second)
	h.wakeSubTurnByAddr(target.Terminal)
	h.wakeOpsByAddr(target.Terminal)

	screen, err := h.backend.Read(ctx, target.Terminal, 0)
	if err != nil {
		return nil, err
	}
	status := target.State
	if rec, getErr := h.backend.Get(ctx, target.Terminal); getErr == nil && rec.StatusState != "" {
		status = rec.StatusState
	}
	return &MCPAnswerResult{
		Agent:   target.ID,
		Address: target.Terminal,
		Status:  status,
		Blocked: status == "blocked",
		Screen:  adapters.Excerpt(screen, 14),
	}, nil
}

// CloseAgent kills and removes any agent (main or sub), along with any subagents it owns.
func (h *Hub) CloseAgent(ctx context.Context, agentRef string) (*MCPCloseResult, error) {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}
	target, err := h.resolveAgentByIDOrAddr(agentRef)
	if err != nil {
		return nil, err
	}

	// Collect any subagents belonging to target so their turns/terminals also clean up cleanly.
	var children []ipc.AgentRecord
	if target.Tier == "main" {
		children = h.listSubs(target.ID)
	}

	finalizeTarget := func(a ipc.AgentRecord, note string) {
		if a.Tier == "sub" {
			h.turnMu.Lock()
			at := h.activeTurns[a.ID]
			tr := h.loadTurn(a.ID)
			h.turnMu.Unlock()
			if tr != nil && !tr.isTerminal() {
				if at != nil {
					h.completeTurn(at, *tr, "exited", "", note)
				} else {
					tr.Status = "exited"
					tr.Ended = nowUnix()
					tr.Note = note
					_ = h.saveTurn(a.ID, *tr)
				}
			}
		}
		h.opMu.Lock()
		var opIDs []string
		for id, ao := range h.activeOps {
			if ao.agentID == a.ID || ao.addr == a.Terminal {
				opIDs = append(opIDs, id)
			}
		}
		h.opMu.Unlock()
		for _, id := range opIDs {
			if op := h.loadOp(id); op != nil && !op.isTerminal() {
				h.finishOp(*op, "exited", "", note)
			}
		}
	}

	for _, child := range children {
		finalizeTarget(child, "The parent agent was closed.")
	}
	finalizeTarget(*target, "The agent was closed.")

	if err := h.killAndRemove(target.Terminal); err != nil {
		return nil, err
	}
	for _, child := range children {
		_ = h.killAndRemove(child.Terminal)
	}

	h.mu.Lock()
	delete(h.terms, target.Terminal)
	for _, child := range children {
		delete(h.terms, child.Terminal)
	}
	h.mu.Unlock()

	h.wakeOpsByAddr(target.Terminal)
	return &MCPCloseResult{
		Agent:   target.ID,
		Address: target.Terminal,
		Closed:  true,
	}, nil
}

// GetResult returns the live status and result for an ID from send_message, ask_agent, or start_agent.
func (h *Hub) GetResult(ctx context.Context, id string) (*MCPGetResultOut, error) {
	id = strings.TrimSpace(id)
	if id == "" || strings.ContainsAny(id, `/\`) {
		return nil, refused("unknown id %q", id)
	}

	// Check questions first when prefixed with "q-" (or if a question file exists).
	if strings.HasPrefix(id, "q-") || h.questionExists(id) {
		h.qMu.Lock()
		q, err := h.loadQuestionLocked(id)
		h.qMu.Unlock()
		if err != nil {
			if os.IsNotExist(err) {
				return nil, refused("unknown id %q", id)
			}
			return nil, err
		}
		out := &MCPGetResultOut{
			ID:     q.ID,
			Kind:   "question",
			Agent:  q.To,
			Status: "waiting",
		}
		if q.Reply != nil {
			out.Status = "answered"
			out.Reply = *q.Reply
		}
		return out, nil
	}

	op := h.loadOp(id)
	if op == nil {
		return nil, refused("unknown id %q", id)
	}

	agentState := h.liveAgentState(ctx, op.AgentID, op.AgentAddr)

	out := &MCPGetResultOut{
		ID:         op.ID,
		Kind:       op.Kind,
		Agent:      op.AgentID,
		Address:    op.AgentAddr,
		Status:     op.Status,
		AgentState: agentState,
		Result:     op.Result,
		Screen:     op.Screen,
		Note:       op.Note,
		Took:       op.took(),
	}
	return out, nil
}

func (h *Hub) questionExists(qid string) bool {
	if h.questionsDir == "" {
		return false
	}
	_, err := os.Stat(h.questionPath(qid))
	return err == nil
}

func (h *Hub) liveAgentState(ctx context.Context, agentID, addr string) string {
	resolvedAddr := h.currentAddrForTarget(agentID, addr)
	if resolvedAddr == "" {
		return "exited"
	}
	getCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	rec, err := h.backend.Get(getCtx, resolvedAddr)
	cancel()
	if err != nil {
		if errors.Is(err, backend.ErrNotFound) || errors.Is(err, backend.ErrFinished) {
			return "exited"
		}
		return ""
	}
	if rec.State != "" && rec.State != "live" {
		return "exited"
	}
	if rec.StatusState != "" {
		return rec.StatusState
	}
	return "starting"
}

// --- Delivery -> Follow Handoff for MCP Messages ---

func (h *Hub) onOpMessageDelivered(opID, addr string, baseTurn int, wasError bool) {
	op := h.loadOp(opID)
	if op == nil || op.isTerminal() {
		return
	}
	op.Status = "delivered"
	op.AgentAddr = addr
	op.BaseTurn = baseTurn
	op.StartedFromError = wasError
	op.DeliveredAt = nowUnix()
	_ = h.saveOp(*op)

	h.opMu.Lock()
	if _, exists := h.activeOps[opID]; exists {
		h.opMu.Unlock()
		return
	}
	ao := &activeOp{
		id:      opID,
		agentID: op.AgentID,
		addr:    addr,
		wake:    make(chan struct{}, 1),
	}
	h.activeOps[opID] = ao
	h.opMu.Unlock()

	opCopy := *op
	go func() {
		defer h.clearActiveOp(ao)
		if err := h.confirmOpStarted(addr, opCopy.BaseTurn, wasError); err != nil {
			if h.runCtx.Err() != nil {
				return
			}
			if errors.Is(err, backend.ErrNotFound) || errors.Is(err, backend.ErrFinished) {
				h.finishOp(opCopy, "exited", "", "The CLI exited before starting a turn.")
				return
			}
			h.finishOp(opCopy, "error", "", fmt.Sprintf("huddle could not confirm turn start: %v", err))
			return
		}
		opCopy.Status = "running"
		opCopy.StartedAt = nowUnix()
		_ = h.saveOp(opCopy)
		h.followOpTurnLoop(ao, opCopy)
	}()
}

func (h *Hub) onOpMessageDropped(opID, note string) {
	op := h.loadOp(opID)
	if op == nil || op.isTerminal() {
		return
	}
	h.finishOp(*op, "exited", "", note)
}

func (h *Hub) followOpTurnLoop(ao *activeOp, op OpRecord) {
	if op.Status != "running" && op.Status != "blocked" {
		op.Status = "running"
		if op.StartedAt == 0 {
			op.StartedAt = nowUnix()
		}
		_ = h.saveOp(op)
	}

	var (
		sawWorking      bool
		idleSince       time.Time
		blockedSince    time.Time
		blockedReported = op.Status == "blocked"
	)

	sinceUnix := op.DeliveredAt
	if sinceUnix == 0 {
		sinceUnix = op.LaunchedAt
	}
	if sinceUnix == 0 {
		sinceUnix = op.CreatedAt
	}
	since := time.Unix(0, int64(sinceUnix*1e9))

	for {
		if h.runCtx.Err() != nil {
			return
		}

		// Reload persisted op to pick up StopRequested or external close.
		if saved := h.loadOp(op.ID); saved != nil {
			if saved.isTerminal() {
				return
			}
			op.StopRequested = saved.StopRequested
		}

		getCtx, cancelGet := context.WithTimeout(h.runCtx, 10*time.Second)
		rec, err := h.backend.Get(getCtx, op.AgentAddr)
		cancelGet()
		if err != nil {
			if h.runCtx.Err() != nil {
				return
			}
			if errors.Is(err, backend.ErrNotFound) || errors.Is(err, backend.ErrFinished) {
				h.finishOp(op, "exited", "", "The CLI exited.")
				return
			}
			waitOrWake(h.runCtx, ao.wake, 1*time.Second)
			continue
		}

		if rec.State != "" && rec.State != "live" {
			h.finishOp(op, "exited", "", "The CLI exited.")
			return
		}

		status := rec.StatusState
		if status == "working" {
			sawWorking = true
			idleSince = time.Time{}
			blockedSince = time.Time{}
			if blockedReported || op.Status != "running" {
				blockedReported = false
				op.Status = "running"
				op.Screen = ""
				_ = h.saveOp(op)
			}
			waitOrWake(h.runCtx, ao.wake, 1*time.Second)
			continue
		}

		if status == "error" {
			if op.StartedFromError && !sawWorking && rec.Turn <= op.BaseTurn {
				waitOrWake(h.runCtx, ao.wake, 1*time.Second)
				continue
			}
			readCtx, cancelRead := context.WithTimeout(h.runCtx, 5*time.Second)
			screen, _ := h.backend.Read(readCtx, op.AgentAddr, 0)
			cancelRead()
			note := "The CLI reported an error."
			if ex := adapters.Excerpt(screen, 8); ex != "" {
				note = ex
			}
			h.finishOp(op, "error", "", note)
			return
		}

		if status == "blocked" {
			idleSince = time.Time{}
			if blockedSince.IsZero() {
				blockedSince = time.Now()
			}
			if !blockedReported && time.Since(blockedSince) > 2*time.Second {
				blockedReported = true
				readCtx, cancelRead := context.WithTimeout(h.runCtx, 5*time.Second)
				screen, _ := h.backend.Read(readCtx, op.AgentAddr, 0)
				cancelRead()
				op.Status = "blocked"
				op.Screen = adapters.Excerpt(screen, 14)
				_ = h.saveOp(op)
			}
			waitOrWake(h.runCtx, ao.wake, 1*time.Second)
			continue
		}
		if blockedReported {
			blockedReported = false
			op.Status = "running"
			op.Screen = ""
			_ = h.saveOp(op)
		}
		blockedSince = time.Time{}

		turnMoved := rec.Turn > op.BaseTurn || sawWorking || op.StopRequested > 0
		if (status == "idle" || status == "done") && turnMoved {
			// On herdr, agy's status does not cover running /boost or /swarm delegates.
			if rec.BackendKind() == backend.KindHerdr {
				readCtx, cancelRead := context.WithTimeout(h.runCtx, 5*time.Second)
				screen, _ := h.backend.Read(readCtx, op.AgentAddr, 0)
				cancelRead()
				if adapter := adapters.Get(op.CLI); adapter != nil && adapter.Busy(screen) {
					idleSince = time.Time{}
					waitOrWake(h.runCtx, ao.wake, 2*time.Second)
					continue
				}
			}

			if idleSince.IsZero() {
				idleSince = time.Now()
			}

			if op.TranscriptPath == "" {
				op.TranscriptPath = adapters.FindTranscript(op.CLI, op.SessionID, op.Marker, since)
				if op.TranscriptPath != "" {
					_ = h.saveOp(op)
				}
			}

			var (
				text  string
				found bool
			)
			if op.TranscriptPath != "" {
				if op.Marker != "" {
					if markerOff, ok := adapters.FindMarkerOffset(op.CLI, op.TranscriptPath, op.Marker); ok {
						text, found, _ = adapters.AnswerAfter(op.CLI, op.TranscriptPath, markerOff, "")
					}
				} else {
					text, found, _ = adapters.AnswerAfter(op.CLI, op.TranscriptPath, op.MarkOffset, op.MarkText)
				}
			}

			if found || time.Since(idleSince) > 10*time.Second {
				if !found && op.TranscriptPath != "" && op.Marker == "" {
					if last := adapters.LastAnswer(op.CLI, op.TranscriptPath); last != "" && (op.MarkText == "" || last != op.MarkText) {
						text = last
					}
				}
				if op.StopRequested > 0 {
					h.finishOp(op, "interrupted", text, "Interrupted.")
					return
				}
				note := ""
				if text == "" {
					note = "It left no final message."
				}
				h.finishOp(op, "done", text, note)
				return
			}

			waitOrWake(h.runCtx, ao.wake, 1*time.Second)
			continue
		}

		waitOrWake(h.runCtx, ao.wake, 1*time.Second)
	}
}

func (h *Hub) finishOp(op OpRecord, status, result, note string) {
	if saved := h.loadOp(op.ID); saved != nil && saved.isTerminal() {
		return
	}
	op.Status = status
	op.EndedAt = nowUnix()
	op.Result = result
	op.Note = note
	if status != "blocked" {
		op.Screen = ""
	}
	_ = h.saveOp(op)
	h.logf("op ended id=%s kind=%s agent=%s status=%s took=%s", op.ID, op.Kind, op.AgentID, status, op.took())
}

// --- Daemon Restart Recovery ---

func (h *Hub) resumeActiveTurns() {
	h.resumeSubagentTurns()
	h.resumeOpTurns()
}

func (h *Hub) resumeOpTurns() {
	if h.opsDir == "" {
		return
	}
	entries, err := os.ReadDir(h.opsDir)
	if err != nil {
		return
	}
	resumed := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(h.opsDir, entry.Name()))
		if err != nil {
			continue
		}
		var op OpRecord
		if err := json.Unmarshal(raw, &op); err != nil {
			continue
		}
		if op.isTerminal() || op.Status == "queued" {
			// Queued messages are resumed by loadAndStartDeliveries().
			continue
		}

		addr := h.currentAddrForTarget(op.AgentID, op.AgentAddr)
		live := false
		if addr != "" {
			getCtx, cancel := context.WithTimeout(h.runCtx, 5*time.Second)
			rec, getErr := h.backend.Get(getCtx, addr)
			cancel()
			if getErr == nil && (rec.State == "" || rec.State == "live") {
				live = true
			}
		}
		if !live {
			h.finishOp(op, "exited", "", "The CLI exited.")
			continue
		}
		op.AgentAddr = addr

		if op.Kind == "start" && !op.HasPrompt && op.Status == "starting" {
			// Watch briefly until idle -> ready.
			h.opMu.Lock()
			if _, exists := h.activeOps[op.ID]; exists {
				h.opMu.Unlock()
				continue
			}
			ao := &activeOp{id: op.ID, agentID: op.AgentID, addr: addr, wake: make(chan struct{}, 1)}
			h.activeOps[op.ID] = ao
			h.opMu.Unlock()
			opCopy := op
			go func() {
				defer h.clearActiveOp(ao)
				adapter := adapters.Get(opCopy.CLI)
				if adapter == nil {
					h.finishOp(opCopy, "ready", "", "")
					return
				}
				if err := h.settleSubagent(opCopy.AgentAddr, adapter, false, "", "", 120*time.Second); err != nil {
					if h.runCtx.Err() == nil {
						h.finishOp(opCopy, "error", "", err.Error())
					}
					return
				}
				h.finishOp(opCopy, "ready", "", "")
			}()
			resumed++
			continue
		}

		if op.Status == "delivered" || op.Status == "running" || op.Status == "blocked" {
			h.opMu.Lock()
			if _, exists := h.activeOps[op.ID]; exists {
				h.opMu.Unlock()
				continue
			}
			ao := &activeOp{id: op.ID, agentID: op.AgentID, addr: addr, wake: make(chan struct{}, 1)}
			h.activeOps[op.ID] = ao
			h.opMu.Unlock()

			opCopy := op
			go func() {
				defer h.clearActiveOp(ao)
				h.followOpTurnLoop(ao, opCopy)
			}()
			resumed++
			h.logf("resumed op follower id=%s kind=%s agent=%s addr=%s", op.ID, op.Kind, op.AgentID, addr)
		}
	}
	if resumed > 0 {
		h.logf("resumed %d active op follower(s)", resumed)
	}
}

// --- Op Persistence ---

func (h *Hub) opPath(id string) string {
	return filepath.Join(h.opsDir, id+".json")
}

func (h *Hub) newOpID(prefix string) string {
	for i := 0; i < 64; i++ {
		cand := prefix + "-" + randomHex(2)
		if h.opsDir == "" {
			return cand
		}
		if _, err := os.Stat(h.opPath(cand)); os.IsNotExist(err) {
			return cand
		}
	}
	return prefix + "-" + randomHex(4)
}

func (h *Hub) saveOp(op OpRecord) error {
	if h.opsDir == "" {
		return nil
	}
	return AtomicWriteJSON(h.opPath(op.ID), op)
}

func (h *Hub) loadOp(id string) *OpRecord {
	if h.opsDir == "" {
		return nil
	}
	raw, err := os.ReadFile(h.opPath(id))
	if err != nil {
		return nil
	}
	var op OpRecord
	if err := json.Unmarshal(raw, &op); err != nil {
		return nil
	}
	return &op
}
