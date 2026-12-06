package ipc

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/DevriesL/huddle/internal/backend"
	"github.com/DevriesL/huddle/internal/config"
)

const (
	OpStatus     = "status"
	OpAgents     = "agents"
	OpMe         = "me"
	OpPeers      = "peers"
	OpTell       = "tell"
	OpAsk        = "ask"
	OpReply      = "reply"
	OpProfiles   = "profiles"
	OpSpawn      = "spawn"
	OpSend       = "send"
	OpWait       = "wait"
	OpResult     = "result"
	OpSteer      = "steer"
	OpStop       = "stop"
	OpClose      = "close"
	OpLs         = "ls"
	OpPeek       = "peek"
	OpAnswer     = "answer"
	OpStartMain  = "start_main"
	OpHerdrEvent = "herdr_event"
)

const (
	ViaCLI   = "cli"
	ViaRelay = "relay"
	ViaMCP   = "mcp"
)

var allowedFromEnv = []string{
	"HC_TERMINAL_ID",
	"HERDR_PANE_ID",
	"HERDR_SOCKET_PATH",
	"HUDDLE_ID",
	"HUDDLE_HERDR_SESSION",
}

// FromInfo identifies the CLI process issuing an IPC request.
type FromInfo struct {
	PID int               `json:"pid"`
	CWD string            `json:"cwd,omitempty"`
	Env map[string]string `json:"env,omitempty"`
}

// CurrentFrom builds FromInfo for the current process, keeping only the
// allowlisted non-empty environment variables.
func CurrentFrom() FromInfo {
	cwd, _ := os.Getwd()
	var env map[string]string
	for _, key := range allowedFromEnv {
		if val := os.Getenv(key); val != "" {
			if env == nil {
				env = make(map[string]string)
			}
			env[key] = val
		}
	}
	return FromInfo{
		PID: os.Getpid(),
		CWD: cwd,
		Env: env,
	}
}

// Request is a single newline-delimited JSON request from CLI to daemon.
type Request struct {
	Op   string          `json:"op"`
	Args json.RawMessage `json:"args,omitempty"`
	From FromInfo        `json:"from"`
	Via  string          `json:"via,omitempty"`
}

// Error is the structured error payload inside an IPC Response.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Code != "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return e.Message
}

// Response is a single newline-delimited JSON response from daemon to CLI.
type Response struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
}

// StatusResult is the payload returned by OpStatus.
type StatusResult struct {
	PID           int       `json:"pid"`
	Version       string    `json:"version"`
	StartedAt     time.Time `json:"started_at"`
	UptimeSeconds int64     `json:"uptime_seconds"`
	SocketPath    string    `json:"socket_path"`
	MCPURL        string    `json:"mcp_url"`
}

// AgentsResult is the payload returned by OpAgents.
type AgentsResult struct {
	Agents []backend.Terminal `json:"agents"`
}

// AgentRecord is a main or subagent's registry entry.
type AgentRecord struct {
	ID          string    `json:"id"`
	Backend     string    `json:"backend,omitempty"`
	Session     string    `json:"session,omitempty"`
	Scope       string    `json:"scope,omitempty"` // "herdr-app" or "herdr:<session>"
	Tier        string    `json:"tier"`
	Kind        string    `json:"kind"`
	Profile     string    `json:"profile,omitempty"`
	Parent      string    `json:"parent,omitempty"`
	Terminal    string    `json:"terminal"`
	Project     string    `json:"project"`
	CWD         string    `json:"cwd"`
	State       string    `json:"state"`
	Charter     string    `json:"charter"`
	Doing       string    `json:"doing"`
	Description string    `json:"description,omitempty"`
	TurnCount   int       `json:"turn_count,omitempty"`
	Turn        *TurnInfo `json:"turn,omitempty"`
}

// TurnInfo summarizes a subagent's current or latest turn.
type TurnInfo struct {
	N       int     `json:"n"`
	Status  string  `json:"status"`
	Started float64 `json:"started"`
	Ended   float64 `json:"ended,omitempty"`
	Origin  string  `json:"origin,omitempty"`
	Note    string  `json:"note,omitempty"`
	Result  string  `json:"result,omitempty"`
	Took    string  `json:"took,omitempty"`
}

// MeArgs configures OpMe; pointer fields distinguish omitted flags from empty strings.
type MeArgs struct {
	Charter *string `json:"charter,omitempty"`
	Doing   *string `json:"doing,omitempty"`
}

// PeersArgs configures OpPeers (and `huddle find`).
type PeersArgs struct {
	Query []string `json:"query,omitempty"`
}

// PeersResult is returned by OpPeers.
type PeersResult struct {
	You    string        `json:"you,omitempty"`
	Scope  string        `json:"scope,omitempty"` // the caller's session; "" when run outside herdr-app and herdr (every session)
	Agents []AgentRecord `json:"agents"`
}

// TellArgs configures OpTell.
type TellArgs struct {
	To   string `json:"to"`
	Text string `json:"text"`
}

// TellResult is returned by OpTell.
type TellResult struct {
	To string `json:"to"`
}

// AskArgs configures OpAsk.
type AskArgs struct {
	To             string  `json:"to"`
	Text           string  `json:"text"`
	NoWait         bool    `json:"no_wait,omitempty"`
	TimeoutSeconds float64 `json:"timeout_seconds,omitempty"`
}

// AskResult is returned by OpAsk.
type AskResult struct {
	ID       string `json:"id"`
	To       string `json:"to"`
	Reply    string `json:"reply,omitempty"`
	TimedOut bool   `json:"timed_out,omitempty"`
	Queued   bool   `json:"queued,omitempty"`
}

// ReplyArgs configures OpReply.
type ReplyArgs struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// ReplyResult is returned by OpReply.
type ReplyResult struct {
	ID   string `json:"id"`
	From string `json:"from,omitempty"`
}

// --- M3 subagent IPC messages ---

type ProfilesResult struct {
	Profiles []config.Profile `json:"profiles"`
}

type SpawnArgs struct {
	Profile        string  `json:"profile"`
	Name           string  `json:"name"`
	Description    string  `json:"description,omitempty"`
	Dir            string  `json:"dir,omitempty"`
	Prompt         string  `json:"prompt"`
	NoWait         bool    `json:"no_wait,omitempty"`
	TimeoutSeconds float64 `json:"timeout_seconds,omitempty"`
}

type SendArgs struct {
	Name           string  `json:"name"`
	Prompt         string  `json:"prompt"`
	NoWait         bool    `json:"no_wait,omitempty"`
	TimeoutSeconds float64 `json:"timeout_seconds,omitempty"`
}

type WaitArgs struct {
	Name           string  `json:"name"`
	TimeoutSeconds float64 `json:"timeout_seconds,omitempty"`
}

// TurnOutcome is returned by OpSpawn, OpSend, and OpWait.
type TurnOutcome struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Turn     int    `json:"turn"`
	Status   string `json:"status"` // "queued", "done", "interrupted", "error", "blocked", "exited", "timeout"
	Took     string `json:"took,omitempty"`
	Note     string `json:"note,omitempty"`
	Text     string `json:"text,omitempty"`
	Screen   string `json:"screen,omitempty"`
	ExitCode int    `json:"exit_code"`
}

type ResultArgs struct {
	Name string `json:"name"`
	Turn int    `json:"turn,omitempty"`
}

type ResultResponse struct {
	ID   string `json:"id"`
	Turn int    `json:"turn"`
	Text string `json:"text"`
}

type SteerArgs struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

type NameArgs struct {
	Name string `json:"name"`
}

type CloseResult struct {
	ID string `json:"id"`
}

type LsResult struct {
	Subagents []AgentRecord `json:"subagents"`
}

type PeekArgs struct {
	Name  string `json:"name"`
	Lines int    `json:"lines,omitempty"`
}

type PeekResult struct {
	Agent  AgentRecord `json:"agent"`
	Screen string      `json:"screen"`
}

type AnswerArgs struct {
	Name string   `json:"name"`
	Text string   `json:"text,omitempty"`
	Keys []string `json:"keys,omitempty"`
}

type AnswerResult struct {
	Screen string `json:"screen"`
}

// --- M4 start main agent IPC messages ---

type StartMainArgs struct {
	CLI     string `json:"cli,omitempty"`
	Profile string `json:"profile,omitempty"`
	Backend string `json:"backend,omitempty"`
	Session string `json:"session,omitempty"`
	Dir     string `json:"dir,omitempty"`
	Prompt  string `json:"prompt,omitempty"`
	Name    string `json:"name,omitempty"`
}

type StartMainResult struct {
	ID      string `json:"id"`
	Agent   string `json:"agent"`
	Address string `json:"address"`
}

// HerdrEventArgs carries hidden herdr plugin hook notifications (_startup, _detected, _closed).
type HerdrEventArgs struct {
	Event  string `json:"event"` // "startup", "detected", "closed"
	PaneID string `json:"pane_id,omitempty"`
}

// WriteMessage writes msg as a single JSON line.
func WriteMessage(w io.Writer, msg any) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = w.Write(data)
	return err
}

// ReadMessage reads a single JSON line from r (bounded to 16 MiB) and decodes it into dst.
func ReadMessage(r io.Reader, dst any) error {
	br := bufio.NewReader(io.LimitReader(r, 16<<20))
	line, err := br.ReadBytes('\n')
	if err != nil && !(err == io.EOF && len(line) > 0) {
		return err
	}
	return json.Unmarshal(line, dst)
}
