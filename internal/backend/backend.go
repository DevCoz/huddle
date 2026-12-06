package backend

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
)

const (
	KindHC    = "hc"
	KindHerdr = "herdr"
)

// Sentinel errors mapped from backend CLI exit codes and error payloads.
var (
	ErrNotFound         = errors.New("terminal not found")
	ErrBlocked          = errors.New("terminal is blocked")
	ErrStatusMismatch   = errors.New("terminal status mismatch")
	ErrFinished         = errors.New("terminal finished")
	ErrServerNotRunning = errors.New("backend server is not running")
)

// FormatHerdrAddr qualifies a herdr pane ID with its session name so panes from
// multiple herdr sessions coexist cleanly alongside hc addresses.
func FormatHerdrAddr(session, paneID string) string {
	if session == "" {
		session = "default"
	}
	return "herdr:" + session + ":" + paneID
}

// ScopeHerdrApp is the session name of every herdr-app terminal: herdr-app is
// one session, while each herdr session is its own ("herdr:<name>").
const ScopeHerdrApp = "herdr-app"

// HerdrScope returns the session name of herdr session `session` ("herdr:<name>").
func HerdrScope(session string) string {
	if session == "" {
		session = "default"
	}
	return "herdr:" + session
}

// ParseScope reads a session name as given by a user or desktop app:
// "herdr-app", "herdr:<name>", or a bare herdr session name.
func ParseScope(s string) (kind, herdrSession string, ok bool) {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return "", "", false
	case s == ScopeHerdrApp:
		return KindHC, "", true
	case strings.HasPrefix(s, "herdr:"):
		name := strings.TrimPrefix(s, "herdr:")
		if name == "" || strings.Contains(name, ":") {
			return "", "", false
		}
		return KindHerdr, name, true
	case strings.Contains(s, ":"):
		return "", "", false
	default:
		return KindHerdr, s, true
	}
}

// HerdrSessionInfo is one herdr session from `herdr session list --json`.
type HerdrSessionInfo struct {
	Name    string `json:"name"`
	Running bool   `json:"running"`
	Default bool   `json:"default"`
}

// ParseHerdrAddr parses a qualified herdr address ("herdr:<session>:<pane_id>").
// Because herdr pane IDs themselves contain colons (e.g. "w1:t1:p1"), only the
// first two colons are delimiters.
func ParseHerdrAddr(addr string) (session, paneID string, ok bool) {
	if !strings.HasPrefix(addr, "herdr:") {
		return "", "", false
	}
	rest := strings.TrimPrefix(addr, "herdr:")
	sess, pane, found := strings.Cut(rest, ":")
	if !found || sess == "" || pane == "" {
		return "", "", false
	}
	return sess, pane, true
}

// ParseHerdrSessionFromSocket derives the herdr session name from HERDR_SOCKET_PATH,
// matching 1.x paths._herdr_session:
//   - .../.config/herdr/herdr.sock -> "default"
//   - .../.config/herdr/sessions/<name>/herdr.sock -> "<name>"
func ParseHerdrSessionFromSocket(socketPath string) string {
	s := strings.TrimSpace(socketPath)
	if s == "" {
		return ""
	}
	s = filepath.ToSlash(s)
	if strings.HasSuffix(s, "/.config/herdr/herdr.sock") {
		return "default"
	}
	parts := strings.Split(s, "/")
	if len(parts) >= 3 && parts[len(parts)-3] == "sessions" {
		return parts[len(parts)-2]
	}
	return ""
}

// Terminal represents the summary view of a live terminal/agent (used by agents/MCP).
type Terminal struct {
	Address string `json:"address"`
	Backend string `json:"backend,omitempty"`
	Session string `json:"session,omitempty"`
	Name    string `json:"name,omitempty"`
	Program string `json:"program,omitempty"`
	Folder  string `json:"folder,omitempty"`
	Status  string `json:"status,omitempty"`
	Doing   string `json:"doing,omitempty"`
	Title   string `json:"title,omitempty"`
	Parent  string `json:"parent,omitempty"`
	Turn    int    `json:"turn"`
}

// TermRecord is the full observed backend record of a terminal/pane, including
// labels/tokens, agent status reporting, and foreground process info.
type TermRecord struct {
	Backend        string // "hc" or "herdr" (empty treated as "hc")
	Session        string // herdr session name (empty for hc)
	Address        string // bare "t1" for hc, "herdr:<session>:<pane_id>" for herdr
	RawAddress     string // backend-local address ("t1" or "w1:t1:p1")
	WorkspaceID    string // herdr workspace id
	HerdrAgent     string // herdr agent target (herdr_name or pane_id)
	Name           string
	State          string // "live" or "finished"
	Cwd            string
	Argv           []string
	ForegroundCwd  string
	ForegroundName string
	ForegroundArgv []string
	Reported       bool
	HasStatus      bool
	StatusApp      string
	StatusState    string // "idle", "working", "done", "blocked", "error"
	StatusMsg      string
	AgentHint      string // from `hc ls --json` "agent" field when present
	Title          string
	Parent         string
	Turn           int // hc turn counter, or herdr state_change_seq
	Labels         map[string]string
}

// BackendKind returns the normalized backend name ("hc" or "herdr").
func (r TermRecord) BackendKind() string {
	if r.Backend == KindHerdr {
		return KindHerdr
	}
	return KindHC
}

// Scope returns the session the terminal belongs to: ScopeHerdrApp for hc,
// "herdr:<name>" for a herdr pane.
func (r TermRecord) Scope() string {
	if r.BackendKind() == KindHerdr {
		session := r.Session
		if session == "" {
			if s, _, ok := ParseHerdrAddr(r.Address); ok {
				session = s
			}
		}
		return HerdrScope(session)
	}
	return ScopeHerdrApp
}

// LocalAddress returns the backend-local address (pane_id for herdr, terminal address for hc).
func (r TermRecord) LocalAddress() string {
	if r.RawAddress != "" {
		return r.RawAddress
	}
	if _, pane, ok := ParseHerdrAddr(r.Address); ok {
		return pane
	}
	return r.Address
}

// Folder returns the best known working directory (foreground cwd, else launch cwd).
func (r TermRecord) Folder() string {
	if r.ForegroundCwd != "" {
		return r.ForegroundCwd
	}
	return r.Cwd
}

// ToTerminal projects a TermRecord to the concise Terminal summary.
func (r TermRecord) ToTerminal() Terminal {
	program := r.StatusApp
	if program == "" {
		program = r.AgentHint
	}
	return Terminal{
		Address: r.Address,
		Backend: r.BackendKind(),
		Session: r.Session,
		Name:    r.Name,
		Program: program,
		Folder:  r.Folder(),
		Status:  r.StatusState,
		Doing:   r.StatusMsg,
		Title:   r.Title,
		Parent:  r.Parent,
		Turn:    r.Turn,
	}
}

// RunOptions configures starting a new terminal or herdr pane via Backend.Run.
type RunOptions struct {
	Backend     string // ""/"hc" or "herdr"
	Session     string // herdr session name when Backend=="herdr"
	Kind        string // CLI kind ("claude", "codex", "kimi", "grok", "agy")
	Name        string
	Parent      string
	WorkspaceID string // herdr target workspace id
	TabLabel    string // herdr tab/workspace label
	Cwd         string
	Labels      map[string]string
	Env         map[string]string
	Argv        []string // full argv for hc
	CLIArgs     []string // agent args after `--` for `herdr agent start`
	NoNotify    bool
	Keep        bool
	Trusted     bool
	Focus       bool
}

// EventKind categorizes events from the backend event stream or poller.
type EventKind string

const (
	EventSnapshot   EventKind = "snapshot"
	EventCreated    EventKind = "created"
	EventForeground EventKind = "foreground"
	EventStatus     EventKind = "status"
	EventLabels     EventKind = "labels"
	EventTitle      EventKind = "title"
	EventFinished   EventKind = "finished"
	EventRemoved    EventKind = "removed"
)

// Event represents an update observed from `hc events --json` or a herdr poller.
type Event struct {
	Kind        EventKind
	Backend     string
	Session     string
	Terminal    string
	Snapshot    []TermRecord // set for EventSnapshot
	Record      *TermRecord  // set for EventCreated
	Labels      map[string]string
	Reported    bool
	HasStatus   bool
	StatusApp   string
	StatusState string
	StatusMsg   string
	Turn        int
	HasTurn     bool
	FgCwd       string
	FgName      string
	FgArgv      []string
	Title       string
}

// Backend abstracts the terminal multiplexer/core driving agents (hc and/or herdr).
type Backend interface {
	List(ctx context.Context) ([]Terminal, error)
	ListDetailed(ctx context.Context) ([]TermRecord, error)
	Get(ctx context.Context, addr string) (*TermRecord, error)
	SetLabels(ctx context.Context, addr string, labels map[string]string) error
	Send(ctx context.Context, addr string, text string, ifStatus string) error
	SendForce(ctx context.Context, addr string, text string) error
	Run(ctx context.Context, opts RunOptions) (*TermRecord, error)
	Read(ctx context.Context, addr string, lines int) (string, error)
	ReadANSI(ctx context.Context, addr string) (string, error)
	Keys(ctx context.Context, addr string, keys ...string) error
	Interrupt(ctx context.Context, addr string) error
	Kill(ctx context.Context, addr string) error
	Remove(ctx context.Context, addr string) error
	WatchEvents(ctx context.Context, onEvent func(Event)) error
}

// SessionManager is optionally implemented by multi-backend routers that dynamically
// learn herdr sessions and expose backend availability.
type SessionManager interface {
	EnsureHerdrSession(session string) bool
	HerdrSessions() []string
	// HerdrSessionList lists herdr's sessions (`herdr session list`) and
	// registers every running one, so agents in all of them are found.
	HerdrSessionList(ctx context.Context) []HerdrSessionInfo
	HasHC() bool
	HasHerdr() bool
	DefaultBackend() string
}
