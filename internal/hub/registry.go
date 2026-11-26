package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/DevriesL/huddle/internal/backend"
	"github.com/DevriesL/huddle/internal/ipc"
)

const (
	LabelID          = "huddle.id"
	LabelTier        = "huddle.tier"
	LabelKind        = "huddle.kind"
	LabelProject     = "huddle.project"
	LabelCharter     = "huddle.charter"
	LabelDoing       = "huddle.doing"
	LabelParent      = "huddle.parent"
	LabelProfile     = "huddle.profile"
	LabelDescription = "huddle.description"
	LabelManaged     = "huddle.managed"
	LabelHerdrSpace  = "herdr.space"
	LabelHerdrTab    = "herdr.tab"
)

// RefusedError signals a user/agent-facing refusal (maps to IPC code "refused", CLI exit 1).
type RefusedError struct {
	Message string
}

func (e *RefusedError) Error() string { return e.Message }

func refused(format string, args ...any) error {
	return &RefusedError{Message: fmt.Sprintf(format, args...)}
}

// Config configures the daemon Hub.
type Config struct {
	Backend        backend.Backend
	MainsPath      string
	DeliveriesPath string
	QuestionsDir   string
	TurnsDir       string
	ResultsDir     string
	OpsDir         string
	Logf           func(format string, args ...any)
}

// Hub owns the main-agent and subagent registry, event watcher, persistent
// delivery queues, question/reply coordination, subagent turn followers, and
// MCP command-layer operations.
type Hub struct {
	backend        backend.Backend
	mainsPath      string
	deliveriesPath string
	questionsDir   string
	turnsDir       string
	resultsDir     string
	opsDir         string
	logf           func(format string, args ...any)

	adoptMu sync.Mutex
	mu      sync.RWMutex
	terms   map[string]backend.TermRecord

	mainsMu sync.Mutex

	qMu     sync.Mutex
	queues  map[string]*targetQueue
	waiters map[string]*questionWaiter

	turnMu      sync.Mutex
	activeTurns map[string]*activeTurn // keyed by subagent ID

	opMu      sync.Mutex
	activeOps map[string]*activeOp // keyed by op ID (m-... / s-...)

	runCtx context.Context
}

// New constructs a Hub. Call Start(ctx) once the daemon is ready to run background loops.
func New(cfg Config) *Hub {
	logf := cfg.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Hub{
		backend:        cfg.Backend,
		mainsPath:      cfg.MainsPath,
		deliveriesPath: cfg.DeliveriesPath,
		questionsDir:   cfg.QuestionsDir,
		turnsDir:       cfg.TurnsDir,
		resultsDir:     cfg.ResultsDir,
		opsDir:         cfg.OpsDir,
		logf:           logf,
		terms:          make(map[string]backend.TermRecord),
		queues:         make(map[string]*targetQueue),
		waiters:        make(map[string]*questionWaiter),
		activeTurns:    make(map[string]*activeTurn),
		activeOps:      make(map[string]*activeOp),
		runCtx:         context.Background(),
	}
}

// Start runs initial adoption, resumes persisted pending deliveries and in-progress
// turn followers, and launches the `hc events --json` watcher loop in the background.
func (h *Hub) Start(ctx context.Context) {
	h.runCtx = ctx

	syncCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	if err := h.SyncAndAdopt(syncCtx); err != nil {
		h.logf("initial adopt failed: %v", err)
	}
	cancel()

	h.loadAndStartDeliveries()
	h.resumeActiveTurns()
	go h.watchEventsLoop(ctx)
}

func (h *Hub) watchEventsLoop(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		err := h.backend.WatchEvents(ctx, h.handleEvent)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			h.logf("hc events disconnected (%v); reconnecting", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(1 * time.Second):
		}
	}
}

func (h *Hub) handleEvent(ev backend.Event) {
	var adoptAddr string
	var wakeAddr string
	var wakeSubAddr string

	h.mu.Lock()
	switch ev.Kind {
	case backend.EventSnapshot:
		next := make(map[string]backend.TermRecord, len(ev.Snapshot))
		for _, r := range ev.Snapshot {
			if r.State == "" || r.State == "live" {
				next[r.Address] = r
			}
		}
		h.terms = next
	case backend.EventCreated:
		if ev.Record != nil {
			h.terms[ev.Terminal] = *ev.Record
		}
	case backend.EventForeground:
		if rec, ok := h.terms[ev.Terminal]; ok {
			rec.ForegroundCwd = ev.FgCwd
			rec.ForegroundName = ev.FgName
			rec.ForegroundArgv = ev.FgArgv
			h.terms[ev.Terminal] = rec
		}
	case backend.EventStatus:
		if rec, ok := h.terms[ev.Terminal]; ok {
			rec.Reported = ev.Reported
			rec.HasStatus = ev.HasStatus
			rec.StatusApp = ev.StatusApp
			rec.StatusState = ev.StatusState
			rec.StatusMsg = ev.StatusMsg
			h.terms[ev.Terminal] = rec
			if needsAdoption(rec) {
				adoptAddr = ev.Terminal
			}
		} else if ev.Reported && ev.HasStatus {
			adoptAddr = ev.Terminal
		}
		if ev.StatusState == "idle" || ev.StatusState == "done" || ev.StatusState == "error" {
			wakeAddr = ev.Terminal
		}
		wakeSubAddr = ev.Terminal
	case backend.EventLabels:
		if rec, ok := h.terms[ev.Terminal]; ok {
			rec.Labels = maps.Clone(ev.Labels)
			if rec.Labels == nil {
				rec.Labels = make(map[string]string)
			}
			h.terms[ev.Terminal] = rec
		}
	case backend.EventTitle:
		if rec, ok := h.terms[ev.Terminal]; ok {
			rec.Title = ev.Title
			h.terms[ev.Terminal] = rec
		}
	case backend.EventFinished, backend.EventRemoved:
		delete(h.terms, ev.Terminal)
		wakeAddr = ev.Terminal
		wakeSubAddr = ev.Terminal
	}
	h.mu.Unlock()

	if ev.Kind == backend.EventSnapshot {
		go func() {
			ctx, cancel := context.WithTimeout(h.runCtx, 15*time.Second)
			defer cancel()
			if err := h.SyncAndAdopt(ctx); err != nil && h.runCtx.Err() == nil {
				h.logf("snapshot adopt error: %v", err)
			}
			h.wakeAllDeliveries()
			h.wakeAllSubTurns()
			h.wakeAllOps()
		}()
		return
	}

	if adoptAddr != "" {
		go func(addr string) {
			ctx, cancel := context.WithTimeout(h.runCtx, 10*time.Second)
			defer cancel()
			if err := h.adoptAddress(ctx, addr); err != nil && h.runCtx.Err() == nil {
				h.logf("adopt %s error: %v", addr, err)
			}
		}(adoptAddr)
	}
	if wakeAddr != "" {
		h.wakeTerminal(wakeAddr)
	}
	if wakeSubAddr != "" {
		h.wakeSubTurnByAddr(wakeSubAddr)
		h.wakeOpsByAddr(wakeSubAddr)
	}
}

func needsAdoption(rec backend.TermRecord) bool {
	kind := DetectKind(rec)
	if kind == "" {
		return false
	}
	tier := rec.Labels[LabelTier]
	if tier != "" && tier != "main" {
		return false // subagent: never re-adopt as main
	}
	if rec.Labels[LabelID] != "" && tier == "main" && rec.Labels[LabelKind] == kind {
		return false
	}
	return true
}

// SyncAndAdopt refreshes the live terminal list from the backend and adopts any
// unnamed main agents.
func (h *Hub) SyncAndAdopt(ctx context.Context) error {
	h.adoptMu.Lock()
	defer h.adoptMu.Unlock()

	recs, err := h.backend.ListDetailed(ctx)
	if err != nil {
		return err
	}

	termMap := make(map[string]backend.TermRecord, len(recs))
	for _, r := range recs {
		termMap[r.Address] = r
	}

	addrs := make([]string, 0, len(termMap))
	for addr := range termMap {
		addrs = append(addrs, addr)
	}
	sort.Strings(addrs)

	for _, addr := range addrs {
		rec := termMap[addr]
		if !needsAdoption(rec) {
			continue
		}
		updated, err := h.adoptOneLocked(ctx, rec, termMap)
		if err != nil {
			if errors.Is(err, backend.ErrNotFound) {
				delete(termMap, addr)
				continue
			}
			return err
		}
		termMap[addr] = updated
	}

	h.mu.Lock()
	h.terms = termMap
	h.mu.Unlock()
	return nil
}

func (h *Hub) adoptAddress(ctx context.Context, addr string) error {
	h.adoptMu.Lock()
	defer h.adoptMu.Unlock()

	fresh, err := h.backend.Get(ctx, addr)
	if err != nil {
		if errors.Is(err, backend.ErrNotFound) {
			return nil
		}
		return err
	}
	if !needsAdoption(*fresh) {
		h.mu.Lock()
		h.terms[addr] = *fresh
		h.mu.Unlock()
		return nil
	}

	h.mu.RLock()
	snapshot := make(map[string]backend.TermRecord, len(h.terms)+1)
	for k, v := range h.terms {
		snapshot[k] = v
	}
	h.mu.RUnlock()
	snapshot[addr] = *fresh

	updated, err := h.adoptOneLocked(ctx, *fresh, snapshot)
	if err != nil {
		if errors.Is(err, backend.ErrNotFound) {
			return nil
		}
		return err
	}

	h.mu.Lock()
	h.terms[addr] = updated
	h.mu.Unlock()
	return nil
}

func (h *Hub) adoptOneLocked(ctx context.Context, rec backend.TermRecord, all map[string]backend.TermRecord) (backend.TermRecord, error) {
	kind := DetectKind(rec)
	if kind == "" {
		return rec, nil
	}

	cwd := rec.Folder()
	project := ProjectRoot(ctx, cwd)

	taken := make(map[string]bool)
	for addr, other := range all {
		if addr == rec.Address {
			continue
		}
		if other.State != "" && other.State != "live" {
			continue
		}
		if a, ok := toAgentRecord(other); ok && a.ID != "" {
			taken[a.ID] = true
		}
	}

	base := MainID(project, kind)
	agentID := UniqueMainID(base, taken)
	charter := h.rememberedCharter(agentID)

	labels := map[string]string{
		LabelID:      agentID,
		LabelTier:    "main",
		LabelKind:    kind,
		LabelProject: project,
		LabelCharter: charter,
		LabelDoing:   "",
	}
	if err := h.backend.SetLabels(ctx, rec.Address, labels); err != nil {
		return rec, err
	}

	if rec.Labels == nil {
		rec.Labels = make(map[string]string)
	}
	for k, v := range labels {
		if v == "" {
			delete(rec.Labels, k)
		} else {
			rec.Labels[k] = v
		}
	}
	h.logf("adopted terminal=%s id=%s kind=%s project=%s", rec.Address, agentID, kind, project)
	return rec, nil
}

// --- remembered charters (<config>/mains.json) ---

type mainMemoryEntry struct {
	Charter string  `json:"charter"`
	Updated float64 `json:"updated"`
}

func (h *Hub) rememberedCharter(agentID string) string {
	if h.mainsPath == "" {
		return ""
	}
	h.mainsMu.Lock()
	defer h.mainsMu.Unlock()
	data := readMainsMap(h.mainsPath)
	return data[agentID].Charter
}

func (h *Hub) rememberCharter(agentID, charter string) error {
	if h.mainsPath == "" {
		return nil
	}
	h.mainsMu.Lock()
	defer h.mainsMu.Unlock()
	data := readMainsMap(h.mainsPath)
	if cur, ok := data[agentID]; ok && cur.Charter == charter {
		return nil
	}
	data[agentID] = mainMemoryEntry{
		Charter: charter,
		Updated: float64(time.Now().UnixNano()) / 1e9,
	}
	return AtomicWriteJSON(h.mainsPath, data)
}

func readMainsMap(path string) map[string]mainMemoryEntry {
	out := make(map[string]mainMemoryEntry)
	raw, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	return out
}

// --- queries and `me` ---

func toAgentRecord(rec backend.TermRecord) (ipc.AgentRecord, bool) {
	if rec.State != "" && rec.State != "live" {
		return ipc.AgentRecord{}, false
	}
	id := rec.Labels[LabelID]
	tier := rec.Labels[LabelTier]
	if id == "" || (tier != "main" && tier != "sub") {
		return ipc.AgentRecord{}, false
	}

	kind := rec.Labels[LabelKind]
	if tier == "main" {
		detected := DetectKind(rec)
		if detected == "" {
			if rec.Labels[LabelManaged] != "1" || kind == "" || rec.Reported {
				return ipc.AgentRecord{}, false
			}
		} else if kind == "" {
			kind = detected
		}
	}

	project := rec.Labels[LabelProject]
	if project == "" {
		project = rec.Folder()
	}
	state := rec.StatusState
	if state == "" {
		state = "starting"
	}
	return ipc.AgentRecord{
		ID:          id,
		Tier:        tier,
		Kind:        kind,
		Profile:     rec.Labels[LabelProfile],
		Parent:      rec.Labels[LabelParent],
		Terminal:    rec.Address,
		Project:     project,
		CWD:         rec.Folder(),
		State:       state,
		Charter:     rec.Labels[LabelCharter],
		Doing:       rec.Labels[LabelDoing],
		Description: rec.Labels[LabelDescription],
		TurnCount:   rec.Turn,
	}, true
}

func (h *Hub) listMains() []ipc.AgentRecord {
	h.mu.RLock()
	defer h.mu.RUnlock()

	rows := make([]ipc.AgentRecord, 0, len(h.terms))
	for _, rec := range h.terms {
		if a, ok := toAgentRecord(rec); ok && a.Tier == "main" {
			rows = append(rows, a)
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		return rows[i].ID < rows[j].ID
	})
	return rows
}

func (h *Hub) listSubs(parent string) []ipc.AgentRecord {
	h.mu.RLock()
	defer h.mu.RUnlock()

	rows := make([]ipc.AgentRecord, 0)
	for _, rec := range h.terms {
		if a, ok := toAgentRecord(rec); ok && a.Tier == "sub" {
			if parent == "" || a.Parent == parent {
				rows = append(rows, a)
			}
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		return rows[i].ID < rows[j].ID
	})
	return rows
}

func (h *Hub) resolveCaller(from ipc.FromInfo) *ipc.AgentRecord {
	termID := from.Env["HC_TERMINAL_ID"]
	huddleID := from.Env["HUDDLE_ID"]

	h.mu.RLock()
	defer h.mu.RUnlock()

	if termID != "" {
		if rec, ok := h.terms[termID]; ok {
			if a, ok := toAgentRecord(rec); ok {
				return &a
			}
		}
	}
	if huddleID != "" {
		for _, rec := range h.terms {
			if a, ok := toAgentRecord(rec); ok && a.ID == huddleID {
				return &a
			}
		}
	}
	return nil
}

func (h *Hub) resolveMainByID(id string) (*ipc.AgentRecord, error) {
	for _, a := range h.listMains() {
		if a.ID == id {
			cp := a
			return &cp, nil
		}
	}
	return nil, refused("no running main agent %q; huddle peers lists them", id)
}

func (h *Hub) resolveAnyByID(id string) *ipc.AgentRecord {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, rec := range h.terms {
		if a, ok := toAgentRecord(rec); ok && a.ID == id {
			return &a
		}
	}
	return nil
}

func (h *Hub) resolveAgentByIDOrAddr(ref string) (*ipc.AgentRecord, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, refused("agent name is required")
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, rec := range h.terms {
		if a, ok := toAgentRecord(rec); ok && a.ID == ref {
			return &a, nil
		}
	}
	if rec, ok := h.terms[ref]; ok {
		if a, ok := toAgentRecord(rec); ok {
			return &a, nil
		}
	}
	return nil, refused("no live agent %q", ref)
}

// Peers adopts any unnamed agents and returns live main agents matching all query words.
func (h *Hub) Peers(ctx context.Context, from ipc.FromInfo, args ipc.PeersArgs) (*ipc.PeersResult, error) {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}
	caller := h.resolveCaller(from)
	you := ""
	if caller != nil {
		you = caller.ID
	}

	mains := h.listMains()
	words := make([]string, 0, len(args.Query))
	for _, w := range args.Query {
		if t := strings.ToLower(strings.TrimSpace(w)); t != "" {
			words = append(words, t)
		}
	}

	filtered := make([]ipc.AgentRecord, 0, len(mains))
	for _, m := range mains {
		if len(words) > 0 {
			haystack := strings.ToLower(strings.Join([]string{m.ID, m.Charter, m.Doing, m.Project}, " "))
			matched := true
			for _, w := range words {
				if !strings.Contains(haystack, w) {
					matched = false
					break
				}
			}
			if !matched {
				continue
			}
		}
		filtered = append(filtered, m)
	}
	return &ipc.PeersResult{
		You:    you,
		Agents: filtered,
	}, nil
}

// Me returns or updates the calling agent's charter/doing record (works for main and subagents).
func (h *Hub) Me(ctx context.Context, from ipc.FromInfo, args ipc.MeArgs) (*ipc.AgentRecord, error) {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}
	caller := h.resolveCaller(from)
	if caller == nil {
		return nil, refused("you are not a huddle agent (HC_TERMINAL_ID is unset or this terminal has no agent)")
	}

	updates := make(map[string]string)
	if args.Charter != nil {
		c := strings.TrimSpace(*args.Charter)
		updates[LabelCharter] = c
		caller.Charter = c
	}
	if args.Doing != nil {
		d := strings.TrimSpace(*args.Doing)
		updates[LabelDoing] = d
		caller.Doing = d
	}

	if len(updates) > 0 {
		if err := h.backend.SetLabels(ctx, caller.Terminal, updates); err != nil {
			return nil, err
		}
		if args.Charter != nil && caller.Tier == "main" {
			if err := h.rememberCharter(caller.ID, caller.Charter); err != nil {
				h.logf("remember charter failed for %s: %v", caller.ID, err)
			}
		}
		h.mu.Lock()
		if rec, ok := h.terms[caller.Terminal]; ok {
			if rec.Labels == nil {
				rec.Labels = make(map[string]string)
			}
			for k, v := range updates {
				if v == "" {
					delete(rec.Labels, k)
				} else {
					rec.Labels[k] = v
				}
			}
			h.terms[caller.Terminal] = rec
		}
		h.mu.Unlock()
	}

	if caller.Tier == "sub" {
		if tr := h.loadTurn(caller.ID); tr != nil {
			caller.Turn = tr.toTurnInfo()
		}
	}
	return caller, nil
}
