package hub

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/DevriesL/huddle/internal/adapters"
	"github.com/DevriesL/huddle/internal/backend"
	"github.com/DevriesL/huddle/internal/config"
	"github.com/DevriesL/huddle/internal/ipc"
	"github.com/DevriesL/huddle/internal/paths"
)

const (
	ExitDone        = 0
	ExitInterrupted = 3
	ExitError       = 4
	ExitBlocked     = 5
	ExitExited      = 6
	ExitTimeout     = 124
)

var subNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,23}$`)

// MainIdentity builds the system/developer instructions for a huddle main agent (2.0 wording).
func MainIdentity(agentID, cwd string) string {
	return fmt.Sprintf(
		"You are '%s', a huddle main agent working in %s. Other coding agents on this machine can find "+
			"you and message you through huddle, and you can reach them and start subagents; the huddle skill "+
			"explains how. A message that begins with [huddle] comes through huddle. Its first lines say how: "+
			"from another agent, from huddle itself, or through huddle's command layer (its MCP entry or command "+
			"line). Judge from those facts what authority it carries.",
		agentID, cwd,
	)
}

// SubIdentity builds the system/developer instructions for a huddle subagent (1.x wording).
func SubIdentity(subID, parent, cwd string) string {
	return fmt.Sprintf(
		"You are '%s', a huddle subagent working for '%s' in %s. Each turn, your final "+
			"message is handed back to it verbatim, so end every turn with the complete answer or report it needs. "+
			"You cannot ask your user anything and you cannot reach other agents; if something blocks you, explain it "+
			"in your final message.",
		ShortName(subID), parent, cwd,
	)
}

// ShortName extracts the local name from "<parent>/<name>".
func ShortName(agentID string) string {
	if _, after, ok := strings.Cut(agentID, "/"); ok {
		return after
	}
	return agentID
}

// HCName derives an hc-safe terminal name (1-32 of a-z 0-9 - _) as 1.x herdr_name did.
func HCName(agentID, tier string) string {
	prefix := "s"
	if tier == "main" {
		prefix = "m"
	}
	base := prefix + "-" + Slug(strings.ReplaceAll(agentID, "/", "-"))
	if len(base) <= 32 {
		return base
	}
	sum := sha1.Sum([]byte(agentID))
	return trimCap(base, 23) + "-" + hex.EncodeToString(sum[:])[:8]
}

// TurnRecord is persisted at <runtime>/turns/<key(subID)>.json.
type TurnRecord struct {
	SubID            string  `json:"sub_id,omitempty"`
	Addr             string  `json:"addr,omitempty"`
	Parent           string  `json:"parent,omitempty"`
	Profile          string  `json:"profile,omitempty"`
	Kind             string  `json:"kind,omitempty"`
	N                int     `json:"n"`
	Status           string  `json:"status"` // sending, running, done, interrupted, error, exited
	Started          float64 `json:"started"`
	Ended            float64 `json:"ended,omitempty"`
	Origin           string  `json:"origin,omitempty"`
	Note             string  `json:"note,omitempty"`
	ResultPath       string  `json:"result,omitempty"`
	StopRequested    float64 `json:"stop_requested,omitempty"`
	BaseTurn         int     `json:"base_turn"`
	StartedFromError bool    `json:"started_from_error,omitempty"`
	TranscriptPath   string  `json:"transcript_path,omitempty"`
	SessionID        string  `json:"session_id,omitempty"`
	Marker           string  `json:"marker,omitempty"`
	LaunchedAt       float64 `json:"launched_at,omitempty"`
	MarkOffset       int64   `json:"mark_offset,omitempty"`
	MarkText         string  `json:"mark_text,omitempty"`
}

func (tr *TurnRecord) isTerminal() bool {
	if tr == nil {
		return false
	}
	switch tr.Status {
	case "done", "interrupted", "error", "exited":
		return true
	default:
		return false
	}
}

func (tr *TurnRecord) took() string {
	if tr == nil || tr.Started == 0 {
		return "0s"
	}
	end := tr.Ended
	if end == 0 {
		end = nowUnix()
	}
	sec := int(end - tr.Started)
	if sec < 0 {
		sec = 0
	}
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	return fmt.Sprintf("%dm%02ds", sec/60, sec%60)
}

func (tr *TurnRecord) toTurnInfo() *ipc.TurnInfo {
	if tr == nil {
		return nil
	}
	return &ipc.TurnInfo{
		N:       tr.N,
		Status:  tr.Status,
		Started: tr.Started,
		Ended:   tr.Ended,
		Origin:  tr.Origin,
		Note:    tr.Note,
		Result:  tr.ResultPath,
		Took:    tr.took(),
	}
}

func exitCodeForStatus(status string) int {
	switch status {
	case "done":
		return ExitDone
	case "interrupted":
		return ExitInterrupted
	case "error":
		return ExitError
	case "blocked":
		return ExitBlocked
	case "exited":
		return ExitExited
	case "timeout":
		return ExitTimeout
	default:
		return 1
	}
}

// activeTurn coordinates one running subagent turn inside the daemon, allowing
// zero, one, or more synchronous waiters to attach/detach without losing or
// duplicating parent notifications.
type activeTurn struct {
	subID   string
	name    string
	parent  string
	profile string
	kind    string
	addr    string
	turnN   int

	wake chan struct{}

	mu           sync.Mutex
	waiters      map[chan ipc.TurnOutcome]struct{}
	finished     bool
	finalOutcome ipc.TurnOutcome
}

func (a *activeTurn) addWaiter() (chan ipc.TurnOutcome, *ipc.TurnOutcome) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.finished {
		cp := a.finalOutcome
		return nil, &cp
	}
	ch := make(chan ipc.TurnOutcome, 1)
	if a.waiters == nil {
		a.waiters = make(map[chan ipc.TurnOutcome]struct{})
	}
	a.waiters[ch] = struct{}{}
	return ch, nil
}

func (a *activeTurn) removeWaiter(ch chan ipc.TurnOutcome) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.waiters, ch)
}

func (a *activeTurn) notifyBlocked(screen string) bool {
	a.mu.Lock()
	if len(a.waiters) == 0 {
		a.mu.Unlock()
		return false
	}
	out := ipc.TurnOutcome{
		ID:       a.subID,
		Name:     a.name,
		Turn:     a.turnN,
		Status:   "blocked",
		Screen:   screen,
		ExitCode: ExitBlocked,
	}
	for ch := range a.waiters {
		select {
		case ch <- out:
		default:
		}
		delete(a.waiters, ch)
	}
	a.mu.Unlock()
	return true
}

func (a *activeTurn) finish(out ipc.TurnOutcome) (hadWaiters bool) {
	a.mu.Lock()
	a.finished = true
	a.finalOutcome = out
	hadWaiters = len(a.waiters) > 0
	for ch := range a.waiters {
		select {
		case ch <- out:
		default:
		}
		delete(a.waiters, ch)
	}
	a.mu.Unlock()
	return hadWaiters
}

func (h *Hub) wakeSubTurnByAddr(addr string) {
	h.turnMu.Lock()
	defer h.turnMu.Unlock()
	for _, at := range h.activeTurns {
		if at.addr == addr {
			signalWake(at.wake)
		}
	}
}

func (h *Hub) wakeAllSubTurns() {
	h.turnMu.Lock()
	defer h.turnMu.Unlock()
	for _, at := range h.activeTurns {
		signalWake(at.wake)
	}
}

// --- Profiles ---

// Profiles returns the configured subagent profiles whose CLI is installed on this machine.
func (h *Hub) Profiles(_ context.Context) (*ipc.ProfilesResult, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	out := make([]config.Profile, 0, len(cfg.ProfileOrder))
	for _, name := range cfg.ProfileOrder {
		p := cfg.Profiles[name]
		if config.FindCLI(p.Kind) != "" {
			out = append(out, p)
		}
	}
	return &ipc.ProfilesResult{Profiles: out}, nil
}

// --- Spawn ---

// Spawn starts a new subagent under the calling main agent and runs turn 1.
func (h *Hub) Spawn(ctx context.Context, from ipc.FromInfo, args ipc.SpawnArgs) (*ipc.TurnOutcome, error) {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}
	caller := h.resolveCaller(from)
	if caller == nil {
		return nil, refused("subagents belong to an agent; run huddle spawn from inside a huddle agent")
	}
	if caller.Tier != "main" {
		return nil, refused("subagents cannot start their own")
	}

	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	profile, ok := cfg.Profiles[args.Profile]
	if !ok {
		return nil, refused("unknown profile %q; huddle profiles lists them", args.Profile)
	}
	cliBin := config.FindCLI(profile.Kind)
	if cliBin == "" {
		return nil, refused("profile %q needs %s, which is not installed; huddle profiles lists the ones you can use", profile.Name, profile.Kind)
	}
	if !subNameRe.MatchString(args.Name) {
		return nil, refused("name %q must match %s", args.Name, subNameRe.String())
	}

	allSubs := h.listSubs("")
	ownCount := 0
	subID := caller.ID + "/" + args.Name
	for _, s := range allSubs {
		if s.Parent == caller.ID {
			ownCount++
		}
		if s.ID == subID {
			return nil, refused("subagent %q exists; continue it with huddle send %s", args.Name, args.Name)
		}
	}
	if ownCount >= cfg.Limits.MaxChildren {
		return nil, refused("you already have %d live subagents; close one first", cfg.Limits.MaxChildren)
	}
	if len(allSubs) >= cfg.Limits.MaxSubagents {
		return nil, refused("%d subagents are live across huddle; close one first", cfg.Limits.MaxSubagents)
	}

	cwd := caller.CWD
	if strings.TrimSpace(args.Dir) != "" {
		abs, err := filepath.Abs(args.Dir)
		if err != nil {
			return nil, refused("invalid directory %q: %v", args.Dir, err)
		}
		cwd = abs
	}
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		return nil, refused("no such directory %s", cwd)
	}
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = real
	}

	trusted := isFolderOwnedByParent(cwd, caller.CWD, caller.Project)
	desc := strings.TrimSpace(args.Description)
	adapter := adapters.Get(profile.Kind)
	identity := SubIdentity(subID, caller.ID, cwd)

	var sessionID, marker, markerLine string
	if profile.Kind == "claude" {
		sessionID = newUUIDv4()
	} else {
		marker = "m-" + randomHex(4)
		markerLine = fmt.Sprintf("[huddle] subagent %s of %s (%s)", args.Name, caller.ID, marker)
	}

	var logPath string
	wantedMode := adapter.WantedMode(profile.Args)
	if wantedMode != "" {
		logPath = adapter.StartupLogPath(subID)
		if logPath != "" {
			_ = os.MkdirAll(filepath.Dir(logPath), 0o700)
		}
	}

	cliArgs := adapter.LaunchArgs(profile.Args, identity, sessionID, logPath)
	argv := append([]string{cliBin}, cliArgs...)

	h.mu.RLock()
	parentRec := h.terms[caller.Terminal]
	h.mu.RUnlock()
	parentBackend := parentRec.BackendKind()
	parentSession := parentRec.Session
	parentWorkspace := parentRec.WorkspaceID
	parentRawPane := parentRec.LocalAddress()

	hcName := HCName(subID, "sub")
	labels := map[string]string{
		LabelID:          subID,
		LabelTier:        "sub",
		LabelParent:      caller.ID,
		LabelKind:        profile.Kind,
		LabelProfile:     profile.Name,
		LabelProject:     caller.Project,
		LabelDescription: desc,
		LabelDoing:       "",
	}
	if parentBackend == backend.KindHerdr {
		labels[LabelParentPane] = parentRawPane
		labels[LabelHerdrAgent] = hcName
		labels[LabelManaged] = "1"
	}

	subEnv := buildManagedAgentEnv()
	subEnv["HUDDLE_ID"] = subID
	if parentBackend == backend.KindHerdr && parentSession != "" {
		subEnv["HUDDLE_HERDR_SESSION"] = parentSession
	}

	launchedAt := time.Now()
	tr := TurnRecord{
		SubID:      subID,
		Parent:     caller.ID,
		Profile:    profile.Name,
		Kind:       profile.Kind,
		N:          1,
		Status:     "sending",
		Started:    nowUnix(),
		Origin:     "spawn",
		SessionID:  sessionID,
		Marker:     markerLine,
		LaunchedAt: float64(launchedAt.UnixNano()) / 1e9,
	}
	if err := h.saveTurn(subID, tr); err != nil {
		return nil, err
	}

	at := &activeTurn{
		subID:   subID,
		name:    args.Name,
		parent:  caller.ID,
		profile: profile.Name,
		kind:    profile.Kind,
		turnN:   1,
		wake:    make(chan struct{}, 1),
	}

	var waitCh chan ipc.TurnOutcome
	if !args.NoWait {
		waitCh, _ = at.addWaiter()
	}

	h.turnMu.Lock()
	h.activeTurns[subID] = at
	h.turnMu.Unlock()

	go h.runSpawnAndFollow(at, spawnParams{
		backendKind: parentBackend,
		session:     parentSession,
		workspaceID: parentWorkspace,
		tabLabel:    "↳ " + args.Name,
		callerTerm:  caller.Terminal,
		hcName:      hcName,
		cwd:         cwd,
		trusted:     trusted,
		labels:      labels,
		env:         subEnv,
		argv:        argv,
		cliArgs:     cliArgs,
		profile:     profile,
		adapter:     adapter,
		identity:    identity,
		markerLine:  markerLine,
		prompt:      args.Prompt,
		wantedMode:  wantedMode,
		logPath:     logPath,
		turn:        tr,
	})

	if args.NoWait {
		return &ipc.TurnOutcome{
			ID:       subID,
			Name:     args.Name,
			Turn:     1,
			Status:   "queued",
			ExitCode: ExitDone,
		}, nil
	}
	return h.waitOnActiveTurn(ctx, at, waitCh, args.TimeoutSeconds)
}

type spawnParams struct {
	backendKind string
	session     string
	workspaceID string
	tabLabel    string
	callerTerm  string
	hcName      string
	cwd         string
	trusted     bool
	labels      map[string]string
	env         map[string]string
	argv        []string
	cliArgs     []string
	profile     config.Profile
	adapter     adapters.Adapter
	identity    string
	markerLine  string
	prompt      string
	wantedMode  string
	logPath     string
	turn        TurnRecord
}

func (h *Hub) runSpawnAndFollow(at *activeTurn, sp spawnParams) {
	defer h.clearActiveTurn(at)

	runTimeout := 30 * time.Second
	if sp.backendKind == backend.KindHerdr {
		runTimeout = 120 * time.Second
	}
	runCtx, cancelRun := context.WithTimeout(h.runCtx, runTimeout)
	rec, err := h.backend.Run(runCtx, backend.RunOptions{
		Backend:     sp.backendKind,
		Session:     sp.session,
		Kind:        sp.profile.Kind,
		Name:        sp.hcName,
		Parent:      sp.callerTerm,
		WorkspaceID: sp.workspaceID,
		TabLabel:    sp.tabLabel,
		Cwd:         sp.cwd,
		Labels:      sp.labels,
		Env:         sp.env,
		Argv:        sp.argv,
		CLIArgs:     sp.cliArgs,
		NoNotify:    true,
		Trusted:     sp.trusted,
	})
	cancelRun()
	if err != nil {
		h.completeTurn(at, sp.turn, "error", "", fmt.Sprintf("could not start %s: %v", sp.profile.Kind, err))
		return
	}

	at.addr = rec.Address
	sp.turn.Addr = rec.Address
	_ = h.saveTurn(at.subID, sp.turn)
	h.mu.Lock()
	h.terms[rec.Address] = *rec
	h.mu.Unlock()
	h.logf("spawned subagent id=%s profile=%s addr=%s parent=%s", at.subID, at.profile, rec.Address, at.parent)

	if err := h.settleSubagent(at.addr, sp.adapter, sp.trusted, sp.wantedMode, sp.logPath, 180*time.Second); err != nil {
		_ = h.killAndRemove(at.addr)
		h.completeTurn(at, sp.turn, "error", "", fmt.Sprintf("could not start %s: %v", sp.profile.Kind, err))
		return
	}

	// Send non-task after_start commands (e.g., Kimi `/swarm on`).
	for _, cmd := range adapters.NonTaskAfterStart(sp.adapter, sp.profile.AfterStart) {
		sendCtx, cancelSend := context.WithTimeout(h.runCtx, 20*time.Second)
		_ = h.backend.Send(sendCtx, at.addr, cmd, "")
		cancelSend()
		if !sleepCtx(h.runCtx, 2*time.Second) {
			return
		}
	}

	msg := adapters.FirstMessage(sp.adapter, sp.identity, sp.markerLine, sp.prompt, sp.profile.AfterStart)
	tr, err := h.sendSubPrompt(at.subID, at.addr, sp.turn, msg)
	if err != nil {
		if errors.Is(err, backend.ErrNotFound) || errors.Is(err, backend.ErrFinished) {
			h.completeTurn(at, sp.turn, "exited", "", "The CLI exited before the prompt was delivered.")
			return
		}
		h.completeTurn(at, sp.turn, "error", "", fmt.Sprintf("huddle could not deliver the prompt: %v", err))
		return
	}

	h.followTurnLoop(at, tr)
}

func (h *Hub) settleSubagent(addr string, adapter adapters.Adapter, trusted bool, wantedMode, logPath string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var idleSince, blockedSince, modeSince time.Time
	answered := make(map[string]int)
	modePresses := 0

	for time.Now().Before(deadline) {
		if h.runCtx.Err() != nil {
			return h.runCtx.Err()
		}

		getCtx, cancelGet := context.WithTimeout(h.runCtx, 10*time.Second)
		rec, err := h.backend.Get(getCtx, addr)
		cancelGet()
		if err != nil {
			if errors.Is(err, backend.ErrNotFound) || errors.Is(err, backend.ErrFinished) {
				return errors.New("the CLI exited during startup")
			}
			if !sleepCtx(h.runCtx, 800*time.Millisecond) {
				return h.runCtx.Err()
			}
			continue
		}

		readCtx, cancelRead := context.WithTimeout(h.runCtx, 10*time.Second)
		screen, _ := h.backend.Read(readCtx, addr, 0)
		cancelRead()

		if rec.State != "" && rec.State != "live" {
			return fmt.Errorf("the CLI exited during startup:\n%s", adapters.Excerpt(screen, 10))
		}
		if stop := adapter.Blocker(screen); stop != "" {
			return fmt.Errorf("%s:\n%s", stop, adapters.Excerpt(screen, 12))
		}

		if gate, batches := adapter.StartupGate(screen, trusted); gate != "" {
			answered[gate]++
			if answered[gate] > 3 {
				return fmt.Errorf("the %s dialog did not clear:\n%s", gate, adapters.Excerpt(screen, 12))
			}
			for _, batch := range batches {
				kCtx, cancelK := context.WithTimeout(h.runCtx, 10*time.Second)
				_ = h.backend.Keys(kCtx, addr, batch...)
				cancelK()
				if !sleepCtx(h.runCtx, 600*time.Millisecond) {
					return h.runCtx.Err()
				}
			}
			idleSince = time.Time{}
			blockedSince = time.Time{}
			if !sleepCtx(h.runCtx, 2500*time.Millisecond) {
				return h.runCtx.Err()
			}
			continue
		}

		status := ""
		if rec.Reported && rec.HasStatus {
			status = rec.StatusState
		}

		if status == "blocked" {
			if blockedSince.IsZero() {
				blockedSince = time.Now()
			}
			if time.Since(blockedSince) > 10*time.Second {
				return fmt.Errorf("it waits at a dialog only your user can answer:\n%s", adapters.Excerpt(screen, 14))
			}
			idleSince = time.Time{}
			if !sleepCtx(h.runCtx, 800*time.Millisecond) {
				return h.runCtx.Err()
			}
			continue
		}
		blockedSince = time.Time{}

		if status != "idle" && status != "done" {
			idleSince = time.Time{}
			if !sleepCtx(h.runCtx, 800*time.Millisecond) {
				return h.runCtx.Err()
			}
			continue
		}

		if idleSince.IsZero() {
			idleSince = time.Now()
		}
		if time.Since(idleSince) < 2*time.Second {
			if !sleepCtx(h.runCtx, 800*time.Millisecond) {
				return h.runCtx.Err()
			}
			continue
		}

		if wantedMode != "" && modePresses <= 4 {
			if modeSince.IsZero() {
				modeSince = time.Now()
			}
			step, known := adapter.ModeStep(screen, wantedMode)
			if time.Since(modeSince) < 30*time.Second && (!known || !adapter.StartupDone(logPath)) {
				if !sleepCtx(h.runCtx, 800*time.Millisecond) {
					return h.runCtx.Err()
				}
				continue
			}
			if len(step) > 0 {
				modePresses++
				if modePresses <= 4 {
					kCtx, cancelK := context.WithTimeout(h.runCtx, 10*time.Second)
					_ = h.backend.Keys(kCtx, addr, step...)
					cancelK()
					idleSince = time.Time{}
					if !sleepCtx(h.runCtx, 1500*time.Millisecond) {
						return h.runCtx.Err()
					}
					continue
				}
			}
		}

		return nil
	}

	readCtx, cancelRead := context.WithTimeout(h.runCtx, 5*time.Second)
	screen, _ := h.backend.Read(readCtx, addr, 0)
	cancelRead()
	return fmt.Errorf("did not reach an idle prompt:\n%s", adapters.Excerpt(screen, 14))
}

func (h *Hub) sendSubPrompt(subID, addr string, tr TurnRecord, prompt string) (TurnRecord, error) {
	// Wait until target is free (idle, done, or error).
	waitDeadline := time.Now().Add(60 * time.Second)
	var rec *backend.TermRecord
	for {
		if h.runCtx.Err() != nil {
			return tr, h.runCtx.Err()
		}
		getCtx, cancelGet := context.WithTimeout(h.runCtx, 10*time.Second)
		r, err := h.backend.Get(getCtx, addr)
		cancelGet()
		if err != nil {
			return tr, err
		}
		if r.State != "" && r.State != "live" {
			return tr, backend.ErrFinished
		}
		if r.HasStatus && (r.StatusState == "idle" || r.StatusState == "done" || r.StatusState == "error") {
			rec = r
			break
		}
		if time.Now().After(waitDeadline) {
			return tr, errors.New("subagent did not become idle before prompt delivery")
		}
		if !sleepCtx(h.runCtx, 500*time.Millisecond) {
			return tr, h.runCtx.Err()
		}
	}

	wasError := rec.StatusState == "error"
	tr.BaseTurn = rec.Turn
	tr.StartedFromError = wasError
	tr.Addr = addr
	_ = h.saveTurn(subID, tr)

	ifStatus := ""
	if rec.StatusState == "idle" {
		ifStatus = "idle"
	}

	sendCtx, cancelSend := context.WithTimeout(h.runCtx, 75*time.Second)
	err := h.backend.Send(sendCtx, addr, prompt, ifStatus)
	cancelSend()
	if err != nil {
		return tr, err
	}

	// Confirm the CLI actually began working (or already finished a fast turn / hit a dialog).
	confirmStart := func(wait time.Duration) (bool, error) {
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
			if r.Turn > tr.BaseTurn || r.StatusState == "working" || r.StatusState == "blocked" || (!wasError && r.StatusState == "error") {
				return true, nil
			}
			if !sleepCtx(h.runCtx, 300*time.Millisecond) {
				return false, h.runCtx.Err()
			}
		}
		return false, nil
	}

	started, err := confirmStart(15 * time.Second)
	if err != nil {
		return tr, err
	}
	if !started {
		// Text may have landed in the input box without Enter submitting it.
		kCtx, cancelK := context.WithTimeout(h.runCtx, 10*time.Second)
		_ = h.backend.Keys(kCtx, addr, "enter")
		cancelK()
		started, err = confirmStart(10 * time.Second)
		if err != nil {
			return tr, err
		}
		if !started {
			return tr, errors.New("the CLI never started a turn for it")
		}
	}

	tr.Status = "running"
	_ = h.saveTurn(subID, tr)
	return tr, nil
}

func (h *Hub) followTurnLoop(at *activeTurn, tr TurnRecord) {
	// Ensure running state is saved under at.subID.
	tr.Status = "running"
	_ = h.saveTurn(at.subID, tr)

	var (
		sawWorking      bool
		idleSince       time.Time
		blockedSince    time.Time
		blockedReported bool
		launchedAt      = time.Unix(0, int64(tr.LaunchedAt*1e9))
	)

	for {
		if h.runCtx.Err() != nil {
			return
		}

		// Reload persisted turn state to pick up StopRequested or external close.
		if saved := h.loadTurn(at.subID); saved != nil {
			if saved.N != tr.N || saved.isTerminal() {
				out := h.outcomeFromTurn(at, *saved)
				at.finish(out)
				return
			}
			tr.StopRequested = saved.StopRequested
		}

		getCtx, cancelGet := context.WithTimeout(h.runCtx, 10*time.Second)
		rec, err := h.backend.Get(getCtx, at.addr)
		cancelGet()
		if err != nil {
			if h.runCtx.Err() != nil {
				return
			}
			if errors.Is(err, backend.ErrNotFound) || errors.Is(err, backend.ErrFinished) {
				h.completeTurn(at, tr, "exited", "", "The CLI exited.")
				return
			}
			waitOrWake(h.runCtx, at.wake, 1*time.Second)
			continue
		}

		if rec.State != "" && rec.State != "live" {
			h.completeTurn(at, tr, "exited", "", "The CLI exited.")
			return
		}

		status := rec.StatusState
		if status == "working" {
			sawWorking = true
			idleSince = time.Time{}
			blockedSince = time.Time{}
			blockedReported = false
			waitOrWake(h.runCtx, at.wake, 1*time.Second)
			continue
		}

		if status == "error" {
			if tr.StartedFromError && !sawWorking && rec.Turn <= tr.BaseTurn {
				waitOrWake(h.runCtx, at.wake, 1*time.Second)
				continue
			}
			readCtx, cancelRead := context.WithTimeout(h.runCtx, 5*time.Second)
			screen, _ := h.backend.Read(readCtx, at.addr, 0)
			cancelRead()
			note := "The CLI reported an error."
			if ex := adapters.Excerpt(screen, 8); ex != "" {
				note = ex
			}
			h.completeTurn(at, tr, "error", "", note)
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
				screen, _ := h.backend.Read(readCtx, at.addr, 0)
				cancelRead()
				excerpt := adapters.Excerpt(screen, 14)
				if !at.notifyBlocked(excerpt) {
					// Nobody is synchronously waiting; notify parent via M2 delivery queue.
					h.notifyParentBlocked(at, excerpt)
				}
			}
			waitOrWake(h.runCtx, at.wake, 1*time.Second)
			continue
		}
		blockedSince = time.Time{}
		blockedReported = false

		// Turn finished when backend reports idle/done AND turn counter/seq moved past prompt
		// (or we observed working -> idle/done, or stop was requested).
		turnMoved := rec.Turn > tr.BaseTurn || sawWorking || tr.StopRequested > 0
		if (status == "idle" || status == "done") && turnMoved {
			// On herdr, agy's status does not cover running /boost or /swarm delegates:
			// keep the turn open while the screen reports active subagents or an unfinished swarm.
			// On hc, hc status natively tracks delegates so Busy is not consulted.
			if rec.BackendKind() == backend.KindHerdr {
				readCtx, cancelRead := context.WithTimeout(h.runCtx, 5*time.Second)
				screen, _ := h.backend.Read(readCtx, at.addr, 0)
				cancelRead()
				if adapter := adapters.Get(at.kind); adapter != nil && adapter.Busy(screen) {
					idleSince = time.Time{}
					waitOrWake(h.runCtx, at.wake, 2*time.Second)
					continue
				}
			}

			if idleSince.IsZero() {
				idleSince = time.Now()
			}

			// Locate transcript file if not yet discovered.
			if tr.TranscriptPath == "" {
				tr.TranscriptPath = adapters.FindTranscript(at.kind, tr.SessionID, tr.Marker, launchedAt)
				if tr.TranscriptPath != "" {
					_ = h.saveTurn(at.subID, tr)
				}
			}

			text, found, nextOff := adapters.AnswerAfter(at.kind, tr.TranscriptPath, tr.MarkOffset, tr.MarkText)
			if found || time.Since(idleSince) > 10*time.Second {
				if !found && tr.TranscriptPath != "" {
					// Grace period expired: take last answer if available.
					if last := adapters.LastAnswer(at.kind, tr.TranscriptPath); last != "" && (tr.MarkText == "" || last != tr.MarkText) {
						text = last
					}
				}
				if nextOff > tr.MarkOffset {
					tr.MarkOffset = nextOff
				} else if tr.TranscriptPath != "" {
					tr.MarkOffset = adapters.FileSize(at.kind, tr.TranscriptPath)
				}
				if text != "" {
					tr.MarkText = text
				}

				if tr.StopRequested > 0 {
					h.completeTurn(at, tr, "interrupted", text, "Interrupted by huddle stop.")
					return
				}
				note := ""
				if text == "" {
					note = "It left no final message."
				}
				h.completeTurn(at, tr, "done", text, note)
				return
			}

			waitOrWake(h.runCtx, at.wake, 1*time.Second)
			continue
		}

		waitOrWake(h.runCtx, at.wake, 1*time.Second)
	}
}

func (h *Hub) completeTurn(at *activeTurn, tr TurnRecord, status, text, note string) {
	// Idempotent guard if close already terminated this turn.
	if saved := h.loadTurn(at.subID); saved != nil && saved.N == tr.N && saved.isTerminal() {
		at.finish(h.outcomeFromTurn(at, *saved))
		return
	}

	resPath := h.resultPath(at.subID, tr.N)
	_ = atomicWriteText(resPath, text)

	tr.Status = status
	tr.Ended = nowUnix()
	tr.Note = note
	tr.ResultPath = resPath
	_ = h.saveTurn(at.subID, tr)

	out := ipc.TurnOutcome{
		ID:       at.subID,
		Name:     at.name,
		Turn:     tr.N,
		Status:   status,
		Took:     tr.took(),
		Note:     note,
		Text:     text,
		ExitCode: exitCodeForStatus(status),
	}

	hadWaiters := at.finish(out)
	h.logf("subagent turn ended id=%s turn=%d status=%s took=%s waiters=%v", at.subID, tr.N, status, tr.took(), hadWaiters)
	if !hadWaiters {
		h.notifyParentTurnDone(at, tr, text)
	}
}

func (h *Hub) notifyParentTurnDone(at *activeTurn, tr TurnRecord, text string) {
	if at.parent == "" {
		return
	}
	parentAddr := h.currentAddrForTarget(at.parent, "")
	if parentAddr == "" {
		return
	}
	head := fmt.Sprintf("[huddle] subagent %s (%s) turn %d: %s after %s.", at.name, at.profile, tr.N, tr.Status, tr.took())
	if tr.Note != "" {
		head += " " + tr.Note
	}
	msg := head
	if text != "" {
		msg = head + " Its final message:\n\n" + text
	}
	if err := h.Enqueue(at.parent, parentAddr, msg); err != nil {
		h.logf("enqueue subagent notice to %s failed: %v", at.parent, err)
	}
}

func (h *Hub) notifyParentBlocked(at *activeTurn, screen string) {
	if at.parent == "" {
		return
	}
	parentAddr := h.currentAddrForTarget(at.parent, "")
	if parentAddr == "" {
		return
	}
	msg := fmt.Sprintf(
		"[huddle] subagent %s is blocked at a dialog:\n%s\n\nAnswer with huddle answer %s <keys>, or huddle stop / huddle close.",
		at.name, screen, at.name,
	)
	if err := h.Enqueue(at.parent, parentAddr, msg); err != nil {
		h.logf("enqueue subagent blocked notice to %s failed: %v", at.parent, err)
	}
}

func (h *Hub) waitOnActiveTurn(ctx context.Context, at *activeTurn, ch chan ipc.TurnOutcome, timeoutSec float64) (*ipc.TurnOutcome, error) {
	defer at.removeWaiter(ch)

	var timerC <-chan time.Time
	if timeoutSec > 0 {
		t := time.NewTimer(time.Duration(timeoutSec * float64(time.Second)))
		defer t.Stop()
		timerC = t.C
	}

	select {
	case out := <-ch:
		return &out, nil
	case <-timerC:
		return &ipc.TurnOutcome{
			ID:       at.subID,
			Name:     at.name,
			Turn:     at.turnN,
			Status:   "timeout",
			ExitCode: ExitTimeout,
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-h.runCtx.Done():
		return nil, h.runCtx.Err()
	}
}

func (h *Hub) clearActiveTurn(at *activeTurn) {
	h.turnMu.Lock()
	defer h.turnMu.Unlock()
	if cur, ok := h.activeTurns[at.subID]; ok && cur == at {
		delete(h.activeTurns, at.subID)
	}
}

// --- Send ---

// Send starts the next turn on an existing subagent belonging to the caller.
func (h *Hub) Send(ctx context.Context, from ipc.FromInfo, args ipc.SendArgs) (*ipc.TurnOutcome, error) {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}
	sub, err := h.resolveSubOfCaller(from, args.Name)
	if err != nil {
		return nil, err
	}

	h.turnMu.Lock()
	if active, ok := h.activeTurns[sub.ID]; ok && !active.finished {
		h.turnMu.Unlock()
		return nil, refused("%s is still on turn %d; add to it with huddle steer, wait with huddle wait, or interrupt with huddle stop", ShortName(sub.ID), active.turnN)
	}
	prev := h.loadTurn(sub.ID)
	if prev != nil && !prev.isTerminal() {
		h.turnMu.Unlock()
		return nil, refused("%s is still on turn %d (%s); add to it with huddle steer, wait with huddle wait, or interrupt with huddle stop", ShortName(sub.ID), prev.N, prev.Status)
	}

	nextN := 1
	var transcriptPath, sessionID, marker, markText string
	var launchedAt float64
	var markOffset int64
	if prev != nil {
		nextN = prev.N + 1
		transcriptPath = prev.TranscriptPath
		sessionID = prev.SessionID
		marker = prev.Marker
		launchedAt = prev.LaunchedAt
		if transcriptPath != "" {
			markOffset = adapters.FileSize(sub.Kind, transcriptPath)
			markText = adapters.LastAnswer(sub.Kind, transcriptPath)
		}
	}

	tr := TurnRecord{
		SubID:          sub.ID,
		Addr:           sub.Terminal,
		Parent:         sub.Parent,
		Profile:        sub.Profile,
		Kind:           sub.Kind,
		N:              nextN,
		Status:         "sending",
		Started:        nowUnix(),
		Origin:         "send",
		TranscriptPath: transcriptPath,
		SessionID:      sessionID,
		Marker:         marker,
		LaunchedAt:     launchedAt,
		MarkOffset:     markOffset,
		MarkText:       markText,
	}
	if err := h.saveTurn(sub.ID, tr); err != nil {
		h.turnMu.Unlock()
		return nil, err
	}

	at := &activeTurn{
		subID:   sub.ID,
		name:    ShortName(sub.ID),
		parent:  sub.Parent,
		profile: sub.Profile,
		kind:    sub.Kind,
		addr:    sub.Terminal,
		turnN:   nextN,
		wake:    make(chan struct{}, 1),
	}
	var waitCh chan ipc.TurnOutcome
	if !args.NoWait {
		waitCh, _ = at.addWaiter()
	}
	h.activeTurns[sub.ID] = at
	h.turnMu.Unlock()

	go func() {
		defer h.clearActiveTurn(at)
		updated, err := h.sendSubPrompt(at.subID, at.addr, tr, args.Prompt)
		if err != nil {
			if errors.Is(err, backend.ErrNotFound) || errors.Is(err, backend.ErrFinished) {
				h.completeTurn(at, tr, "exited", "", "The CLI exited before the prompt was delivered.")
				return
			}
			h.completeTurn(at, tr, "error", "", fmt.Sprintf("huddle could not deliver the prompt: %v", err))
			return
		}
		h.followTurnLoop(at, updated)
	}()

	if args.NoWait {
		return &ipc.TurnOutcome{
			ID:       sub.ID,
			Name:     ShortName(sub.ID),
			Turn:     nextN,
			Status:   "queued",
			ExitCode: ExitDone,
		}, nil
	}
	return h.waitOnActiveTurn(ctx, at, waitCh, args.TimeoutSeconds)
}

// --- Wait ---

// Wait blocks until the subagent's current turn finishes, hits blocked, or times out.
func (h *Hub) Wait(ctx context.Context, from ipc.FromInfo, args ipc.WaitArgs) (*ipc.TurnOutcome, error) {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}
	sub, err := h.resolveSubOfCaller(from, args.Name)
	if err != nil {
		return nil, err
	}

	h.turnMu.Lock()
	at := h.activeTurns[sub.ID]
	h.turnMu.Unlock()

	if at != nil {
		waitCh, done := at.addWaiter()
		if done != nil {
			return done, nil
		}
		// If currently blocked, surface blocked immediately to the waiter.
		if rec, err := h.backend.Get(ctx, sub.Terminal); err == nil && rec.StatusState == "blocked" {
			screen, _ := h.backend.Read(ctx, sub.Terminal, 0)
			at.removeWaiter(waitCh)
			return &ipc.TurnOutcome{
				ID:       sub.ID,
				Name:     ShortName(sub.ID),
				Turn:     at.turnN,
				Status:   "blocked",
				Screen:   adapters.Excerpt(screen, 14),
				ExitCode: ExitBlocked,
			}, nil
		}
		return h.waitOnActiveTurn(ctx, at, waitCh, args.TimeoutSeconds)
	}

	tr := h.loadTurn(sub.ID)
	if tr == nil {
		return nil, refused("%s has no turn", args.Name)
	}
	if tr.isTerminal() {
		out := h.outcomeFromTurn(&activeTurn{subID: sub.ID, name: ShortName(sub.ID)}, *tr)
		return &out, nil
	}

	// Daemon may have restarted mid-turn: start a follower for the in-progress turn.
	at = &activeTurn{
		subID:   sub.ID,
		name:    ShortName(sub.ID),
		parent:  sub.Parent,
		profile: sub.Profile,
		kind:    sub.Kind,
		addr:    sub.Terminal,
		turnN:   tr.N,
		wake:    make(chan struct{}, 1),
	}
	waitCh, _ := at.addWaiter()
	h.turnMu.Lock()
	h.activeTurns[sub.ID] = at
	h.turnMu.Unlock()
	go func() {
		defer h.clearActiveTurn(at)
		h.followTurnLoop(at, *tr)
	}()
	return h.waitOnActiveTurn(ctx, at, waitCh, args.TimeoutSeconds)
}

// --- Result ---

// Result returns the saved final message of a finished turn (works even after close).
func (h *Hub) Result(ctx context.Context, from ipc.FromInfo, args ipc.ResultArgs) (*ipc.ResultResponse, error) {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}
	var subID string
	if sub, err := h.resolveSubOfCaller(from, args.Name); err == nil {
		subID = sub.ID
	} else {
		caller := h.resolveCaller(from)
		if caller == nil {
			return nil, err
		}
		cand := caller.ID + "/" + args.Name
		if strings.Contains(args.Name, "/") {
			cand = args.Name
		}
		resDir := filepath.Join(h.resultsDir, paths.AgentKey(cand))
		if info, statErr := os.Stat(resDir); statErr != nil || !info.IsDir() {
			return nil, err
		}
		subID = cand
	}

	n := args.Turn
	if n <= 0 {
		if tr := h.loadTurn(subID); tr != nil {
			n = tr.N
		}
	}
	if n <= 0 {
		return nil, refused("%s has no finished turn", args.Name)
	}
	data, err := os.ReadFile(h.resultPath(subID, n))
	if err != nil {
		return nil, refused("%s has no finished turn %d", args.Name, n)
	}
	return &ipc.ResultResponse{
		ID:   subID,
		Turn: n,
		Text: string(data),
	}, nil
}

// --- Steer ---

// Steer sends a mid-turn note to a running subagent. For agy, presses alt+m
// once the queued note appears so agy folds it into the running turn.
func (h *Hub) Steer(ctx context.Context, from ipc.FromInfo, args ipc.SteerArgs) error {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return err
	}
	sub, err := h.resolveSubOfCaller(from, args.Name)
	if err != nil {
		return err
	}
	tr := h.loadTurn(sub.ID)
	if tr == nil || (tr.Status != "running" && tr.Status != "sending") {
		return refused("%s is not mid-turn; use huddle send", args.Name)
	}

	note := fmt.Sprintf("[huddle] note from %s (your parent agent) during this turn: %s", sub.Parent, args.Text)
	if err := h.backend.Send(ctx, sub.Terminal, note, ""); err != nil {
		return err
	}

	if sub.Kind == "agy" {
		// Wait briefly for agy to display the queued prompt, then press alt+m to fold it in.
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			screen, _ := h.backend.Read(ctx, sub.Terminal, 0)
			lower := strings.ToLower(screen)
			if strings.Contains(lower, "alt+m") || strings.Contains(lower, "queued") || strings.Contains(lower, "steer") {
				break
			}
			if !sleepCtx(ctx, 250*time.Millisecond) {
				return ctx.Err()
			}
		}
		_ = h.backend.Keys(ctx, sub.Terminal, "alt+m")
	}
	return nil
}

// --- Stop ---

// Stop interrupts a subagent's running turn via `hc interrupt`; it keeps its context.
func (h *Hub) Stop(ctx context.Context, from ipc.FromInfo, args ipc.NameArgs) error {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return err
	}
	sub, err := h.resolveSubOfCaller(from, args.Name)
	if err != nil {
		return err
	}

	h.turnMu.Lock()
	tr := h.loadTurn(sub.ID)
	if tr != nil && !tr.isTerminal() {
		tr.StopRequested = nowUnix()
		_ = h.saveTurn(sub.ID, *tr)
	}
	h.turnMu.Unlock()

	if err := h.backend.Interrupt(ctx, sub.Terminal); err != nil {
		return err
	}
	h.wakeSubTurnByAddr(sub.Terminal)
	return nil
}

// --- Close ---

// Close kills and removes a subagent's hc terminal; its saved turn results stay on disk.
func (h *Hub) Close(ctx context.Context, from ipc.FromInfo, args ipc.NameArgs) (*ipc.CloseResult, error) {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}
	caller := h.resolveCaller(from)
	var target *ipc.AgentRecord
	if caller == nil {
		target = h.resolveAnyInScope(args.Name, h.callerScope(from))
		if target == nil {
			return nil, refused("no live agent %q", args.Name)
		}
	} else {
		var err error
		target, err = h.resolveSubOfCaller(from, args.Name)
		if err != nil {
			return nil, err
		}
	}

	// Mark any running turn as exited before killing the terminal.
	h.turnMu.Lock()
	at := h.activeTurns[target.ID]
	tr := h.loadTurn(target.ID)
	h.turnMu.Unlock()
	if tr != nil && !tr.isTerminal() {
		if at != nil {
			h.completeTurn(at, *tr, "exited", "", "The subagent was closed.")
		} else {
			tr.Status = "exited"
			tr.Ended = nowUnix()
			tr.Note = "The subagent was closed."
			_ = h.saveTurn(target.ID, *tr)
		}
	}

	if err := h.killAndRemove(target.Terminal); err != nil {
		return nil, err
	}
	h.mu.Lock()
	delete(h.terms, target.Terminal)
	h.mu.Unlock()
	return &ipc.CloseResult{ID: target.ID}, nil
}

func (h *Hub) resumeSubagentTurns() {
	if h.turnsDir == "" {
		return
	}
	entries, err := os.ReadDir(h.turnsDir)
	if err != nil {
		return
	}
	subs := h.listSubs("")
	subByKey := make(map[string]ipc.AgentRecord, len(subs))
	subByID := make(map[string]ipc.AgentRecord, len(subs))
	for _, s := range subs {
		subByKey[paths.AgentKey(s.ID)] = s
		subByID[s.ID] = s
	}

	resumed := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(h.turnsDir, entry.Name()))
		if err != nil {
			continue
		}
		var tr TurnRecord
		if err := json.Unmarshal(raw, &tr); err != nil {
			continue
		}
		if tr.isTerminal() || (tr.Status != "running" && tr.Status != "sending") {
			continue
		}

		stem := strings.TrimSuffix(entry.Name(), ".json")
		sub, live := subByID[tr.SubID]
		if !live {
			sub, live = subByKey[stem]
		}

		subID := tr.SubID
		if subID == "" && live {
			subID = sub.ID
		}
		if subID == "" {
			subID = strings.ReplaceAll(stem, "~", "/")
		}

		if !live {
			// Terminal vanished while daemon was down; finalize and notify parent if known.
			at := &activeTurn{
				subID:   subID,
				name:    ShortName(subID),
				parent:  tr.Parent,
				profile: tr.Profile,
				kind:    tr.Kind,
				addr:    tr.Addr,
				turnN:   tr.N,
				wake:    make(chan struct{}, 1),
			}
			if at.parent == "" {
				if p, _, ok := strings.Cut(subID, "/"); ok {
					at.parent = p
				}
			}
			h.completeTurn(at, tr, "exited", "", "The CLI exited.")
			continue
		}

		h.turnMu.Lock()
		if _, exists := h.activeTurns[sub.ID]; exists {
			h.turnMu.Unlock()
			continue
		}
		at := &activeTurn{
			subID:   sub.ID,
			name:    ShortName(sub.ID),
			parent:  sub.Parent,
			profile: sub.Profile,
			kind:    sub.Kind,
			addr:    sub.Terminal,
			turnN:   tr.N,
			wake:    make(chan struct{}, 1),
		}
		h.activeTurns[sub.ID] = at
		h.turnMu.Unlock()

		trCopy := tr
		trCopy.SubID = sub.ID
		trCopy.Addr = sub.Terminal
		trCopy.Parent = sub.Parent
		trCopy.Profile = sub.Profile
		trCopy.Kind = sub.Kind
		go func() {
			defer h.clearActiveTurn(at)
			h.followTurnLoop(at, trCopy)
		}()
		resumed++
		h.logf("resumed subagent turn follower id=%s turn=%d addr=%s", sub.ID, tr.N, sub.Terminal)
	}
	if resumed > 0 {
		h.logf("resumed %d active subagent turn follower(s)", resumed)
	}
}

func (h *Hub) killAndRemove(addr string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := h.backend.Kill(ctx, addr); err != nil && !errors.Is(err, backend.ErrNotFound) && !errors.Is(err, backend.ErrFinished) {
		return err
	}
	// Give hc a brief moment for the killed process to transition to finished before rm.
	for i := 0; i < 15; i++ {
		if err := h.backend.Remove(ctx, addr); err == nil || errors.Is(err, backend.ErrNotFound) {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return nil
}

// --- Ls / Peek / Answer ---

// ListSubs returns the caller's live subagents (or all live subagents for an unregistered caller).
func (h *Hub) ListSubs(ctx context.Context, from ipc.FromInfo) (*ipc.LsResult, error) {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}
	caller := h.resolveCaller(from)
	parent := ""
	if caller != nil {
		parent = caller.ID
	}
	rows := h.listSubsIn(parent, h.callerScope(from))
	for i := range rows {
		if tr := h.loadTurn(rows[i].ID); tr != nil {
			rows[i].Turn = tr.toTurnInfo()
		}
	}
	return &ipc.LsResult{Subagents: rows}, nil
}

// Peek returns the subagent's summary record and bottom excerpt of its screen.
func (h *Hub) Peek(ctx context.Context, from ipc.FromInfo, args ipc.PeekArgs) (*ipc.PeekResult, error) {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}
	sub, err := h.resolveSubOfCaller(from, args.Name)
	if err != nil {
		return nil, err
	}
	lines := args.Lines
	if lines <= 0 {
		lines = 30
	}
	screen, err := h.backend.Read(ctx, sub.Terminal, lines)
	if err != nil {
		return nil, err
	}
	if tr := h.loadTurn(sub.ID); tr != nil {
		sub.Turn = tr.toTurnInfo()
	}
	return &ipc.PeekResult{
		Agent:  *sub,
		Screen: adapters.Excerpt(screen, lines),
	}, nil
}

// Answer types text and/or presses keys on a subagent's dialog, then returns a screen excerpt.
func (h *Hub) Answer(ctx context.Context, from ipc.FromInfo, args ipc.AnswerArgs) (*ipc.AnswerResult, error) {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}
	sub, err := h.resolveSubOfCaller(from, args.Name)
	if err != nil {
		return nil, err
	}
	if args.Text != "" {
		// If caller also passed keys (e.g., --text "foo" enter), type characters without extra Enter
		// if keys is just ["enter"] we can use SendForce once; otherwise send text with SendForce when no keys.
		if len(args.Keys) == 0 {
			if err := h.backend.SendForce(ctx, sub.Terminal, args.Text); err != nil {
				return nil, err
			}
		} else if len(args.Keys) == 1 && strings.EqualFold(args.Keys[0], "enter") {
			if err := h.backend.SendForce(ctx, sub.Terminal, args.Text); err != nil {
				return nil, err
			}
			args.Keys = nil
		} else {
			if err := h.backend.Keys(ctx, sub.Terminal, textToKeys(args.Text)...); err != nil {
				return nil, err
			}
		}
	}
	if len(args.Keys) > 0 {
		if err := h.backend.Keys(ctx, sub.Terminal, args.Keys...); err != nil {
			return nil, err
		}
	}
	_ = sleepCtx(ctx, 1*time.Second)
	h.wakeSubTurnByAddr(sub.Terminal)

	screen, err := h.backend.Read(ctx, sub.Terminal, 0)
	if err != nil {
		return nil, err
	}
	return &ipc.AnswerResult{
		Screen: adapters.Excerpt(screen, 12),
	}, nil
}

func textToKeys(s string) []string {
	var out []string
	for _, r := range s {
		switch r {
		case ' ':
			out = append(out, "space")
		case '\n':
			out = append(out, "enter")
		case '\t':
			out = append(out, "tab")
		default:
			out = append(out, string(r))
		}
	}
	return out
}

// --- Helpers ---

func (h *Hub) resolveSubOfCaller(from ipc.FromInfo, name string) (*ipc.AgentRecord, error) {
	caller := h.resolveCaller(from)
	if caller == nil {
		return nil, refused("no subagent %q of yours; huddle ls lists them", name)
	}
	for _, s := range h.listSubs(caller.ID) {
		if ShortName(s.ID) == name || s.ID == name {
			cp := s
			return &cp, nil
		}
	}
	return nil, refused("no subagent %q of yours; huddle ls lists them", name)
}

func (h *Hub) turnPath(subID string) string {
	return filepath.Join(h.turnsDir, paths.AgentKey(subID)+".json")
}

func (h *Hub) resultPath(subID string, turnN int) string {
	return filepath.Join(h.resultsDir, paths.AgentKey(subID), fmt.Sprintf("%d.md", turnN))
}

func (h *Hub) loadTurn(subID string) *TurnRecord {
	if h.turnsDir == "" {
		return nil
	}
	raw, err := os.ReadFile(h.turnPath(subID))
	if err != nil {
		return nil
	}
	var tr TurnRecord
	if err := json.Unmarshal(raw, &tr); err != nil {
		return nil
	}
	return &tr
}

func (h *Hub) saveTurn(subID string, tr TurnRecord) error {
	if h.turnsDir == "" {
		return nil
	}
	return AtomicWriteJSON(h.turnPath(subID), tr)
}

func (h *Hub) outcomeFromTurn(at *activeTurn, tr TurnRecord) ipc.TurnOutcome {
	text := ""
	if tr.ResultPath != "" {
		if raw, err := os.ReadFile(tr.ResultPath); err == nil {
			text = string(raw)
		}
	}
	return ipc.TurnOutcome{
		ID:       at.subID,
		Name:     at.name,
		Turn:     tr.N,
		Status:   tr.Status,
		Took:     tr.took(),
		Note:     tr.Note,
		Text:     text,
		ExitCode: exitCodeForStatus(tr.Status),
	}
}

func isFolderOwnedByParent(dir, parentCWD, parentProject string) bool {
	cleanDir := filepath.Clean(dir)
	for _, base := range []string{parentCWD, parentProject} {
		if base == "" {
			continue
		}
		if real, err := filepath.EvalSymlinks(base); err == nil {
			base = real
		}
		cleanBase := filepath.Clean(base)
		if cleanDir == cleanBase {
			return true
		}
		if strings.HasPrefix(cleanDir, cleanBase+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func atomicWriteText(path, text string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.%s.part", path, os.Getpid(), randomHex(4))
	if err := os.WriteFile(tmp, []byte(text), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func newUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func nowUnix() float64 {
	return float64(time.Now().UnixNano()) / 1e9
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
