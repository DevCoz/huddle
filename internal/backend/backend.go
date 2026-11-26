package backend

import (
	"context"
	"errors"
)

// Sentinel errors mapped from backend CLI exit codes and error payloads.
var (
	ErrNotFound       = errors.New("terminal not found")
	ErrBlocked        = errors.New("terminal is blocked")
	ErrStatusMismatch = errors.New("terminal status mismatch")
	ErrFinished       = errors.New("terminal finished")
)

// Terminal represents the summary view of a live terminal/agent (used by agents/MCP).
type Terminal struct {
	Address string `json:"address"`
	Name    string `json:"name,omitempty"`
	Program string `json:"program,omitempty"`
	Folder  string `json:"folder,omitempty"`
	Status  string `json:"status,omitempty"`
	Doing   string `json:"doing,omitempty"`
	Title   string `json:"title,omitempty"`
	Parent  string `json:"parent,omitempty"`
	Turn    int    `json:"turn"`
}

// TermRecord is the full observed backend record of a terminal, including labels,
// OSC 7501 status reporting, and foreground process info.
type TermRecord struct {
	Address        string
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
	Turn           int
	Labels         map[string]string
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

// RunOptions configures starting a new terminal via Backend.Run.
type RunOptions struct {
	Name     string
	Parent   string
	Cwd      string
	Labels   map[string]string
	Env      map[string]string
	Argv     []string
	NoNotify bool
	Keep     bool
}

// EventKind categorizes events from the backend event stream.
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

// Event represents an update observed from `hc events --json`.
type Event struct {
	Kind        EventKind
	Terminal    string
	Snapshot    []TermRecord // set for EventSnapshot
	Record      *TermRecord  // set for EventCreated
	Labels      map[string]string
	Reported    bool
	HasStatus   bool
	StatusApp   string
	StatusState string
	StatusMsg   string
	FgCwd       string
	FgName      string
	FgArgv      []string
	Title       string
}

// Backend abstracts the terminal multiplexer/core driving agents.
type Backend interface {
	List(ctx context.Context) ([]Terminal, error)
	ListDetailed(ctx context.Context) ([]TermRecord, error)
	Get(ctx context.Context, addr string) (*TermRecord, error)
	SetLabels(ctx context.Context, addr string, labels map[string]string) error
	Send(ctx context.Context, addr string, text string, ifStatus string) error
	SendForce(ctx context.Context, addr string, text string) error
	Run(ctx context.Context, opts RunOptions) (*TermRecord, error)
	Read(ctx context.Context, addr string, lines int) (string, error)
	Keys(ctx context.Context, addr string, keys ...string) error
	Interrupt(ctx context.Context, addr string) error
	Kill(ctx context.Context, addr string) error
	Remove(ctx context.Context, addr string) error
	WatchEvents(ctx context.Context, onEvent func(Event)) error
}
