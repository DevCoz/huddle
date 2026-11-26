package ipc

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/DevriesL/huddle/internal/backend"
)

const (
	OpStatus = "status"
	OpAgents = "agents"
)

var allowedFromEnv = []string{
	"HC_TERMINAL_ID",
	"HERDR_PANE_ID",
	"HUDDLE_ID",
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
