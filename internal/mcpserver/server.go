package mcpserver

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DevriesL/huddle/internal/backend"
	"github.com/DevriesL/huddle/internal/caller"
	"github.com/DevriesL/huddle/internal/hub"
	"github.com/DevriesL/huddle/internal/ipc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// ServerInstructions is advertised in the MCP initialize response.
	ServerInstructions = "huddle's command layer for desktop apps: see and direct the coding agents the user runs in herdr-app and herdr on this machine. herdr-app is one session and each herdr session is another; agents work with the agents in their own session, and this entry sees every session."

	// HerdrRefusalMessage is returned when a caller running under herdr or herdr-core hits MCP.
	HerdrRefusalMessage = "huddle's MCP entry is the command layer for desktop apps; you are running inside a herdr or herdr-app terminal, so use the huddle command there."
)

// HubService defines the hub operations exposed through the MCP command layer.
type HubService interface {
	ListAllAgents(ctx context.Context) (*hub.MCPAgentList, error)
	PeekAgent(ctx context.Context, agentRef string, lines int) (*hub.MCPPeekResult, error)
	SendMCPMessage(ctx context.Context, agentRef, callerLabel, text string) (*hub.MCPMessageResult, error)
	AskMCP(ctx context.Context, agentRef, callerLabel, question string) (*hub.MCPAskResult, error)
	StartMain(ctx context.Context, from ipc.FromInfo, opts hub.StartMainOptions) (*ipc.StartMainResult, error)
	InterruptAgent(ctx context.Context, agentRef string) (*hub.MCPInterruptResult, error)
	AnswerDialog(ctx context.Context, agentRef string, keys []string, text string) (*hub.MCPAnswerResult, error)
	CloseAgent(ctx context.Context, agentRef string) (*hub.MCPCloseResult, error)
	GetResult(ctx context.Context, id string) (*hub.MCPGetResultOut, error)
}

// Config configures the MCP Streamable HTTP handler.
type Config struct {
	Version      string
	Port         int
	Token        string
	Hub          HubService
	LogWriter    io.Writer
	LookupCaller func(ctx context.Context, remoteAddr string, localPort uint32) *caller.Info
}

// --- Tool Input & Output Types ---

type listAgentsInput struct{}

// ListAgentsOutput is the structuredContent payload for list_agents.
type ListAgentsOutput struct {
	Sessions []hub.MCPSession `json:"sessions"`
	Agents   []hub.MCPAgent   `json:"agents"`
}

type peekAgentInput struct {
	Agent string `json:"agent" jsonschema:"The agent id (or terminal address) to inspect."`
	Lines int    `json:"lines,omitempty" jsonschema:"Number of bottom lines to return (default 30)."`
}

type sendMessageInput struct {
	Agent string `json:"agent" jsonschema:"The target agent id (main agent or subagent)."`
	Text  string `json:"text" jsonschema:"The message text to send to the agent."`
}

type askAgentInput struct {
	Agent    string `json:"agent" jsonschema:"The target agent id to ask."`
	Question string `json:"question" jsonschema:"The question text for the agent to answer with huddle reply."`
}

type startAgentInput struct {
	CLI     string `json:"cli,omitempty" jsonschema:"CLI kind to launch (claude, codex, kimi, grok, or agy), using [main.<cli>] from agents.toml."`
	Profile string `json:"profile,omitempty" jsonschema:"Named profile from agents.toml (such as claude, codex, or agy-boost) whose arguments are used."`
	Session string `json:"session,omitempty" jsonschema:"The session to start it in, as list_agents names it: herdr-app, or herdr:<name> for a herdr session. Default: herdr-app when installed, else herdr's default session."`
	Folder  string `json:"folder" jsonschema:"Working directory where the main agent starts."`
	Prompt  string `json:"prompt,omitempty" jsonschema:"Optional first prompt sent once the agent reaches its prompt."`
	Name    string `json:"name,omitempty" jsonschema:"Optional preferred huddle id for the new main agent."`
}

type interruptAgentInput struct {
	Agent string `json:"agent" jsonschema:"The agent id whose current turn should be interrupted."`
}

type answerDialogInput struct {
	Agent string   `json:"agent" jsonschema:"The blocked agent id showing a dialog."`
	Keys  []string `json:"keys" jsonschema:"Key names to press in order (for example enter, down, up, 1, 2, y, n, esc)."`
	Text  string   `json:"text,omitempty" jsonschema:"Optional text to type before pressing keys."`
}

type closeAgentInput struct {
	Agent string `json:"agent" jsonschema:"The agent id to end and remove."`
}

type getResultInput struct {
	ID string `json:"id" jsonschema:"The id returned by send_message, ask_agent, or start_agent."`
}

func callerLabelFromContext(ctx context.Context) string {
	info := caller.FromContext(ctx)
	if info == nil || info.Unknown || strings.TrimSpace(info.Label) == "" {
		return "unknown"
	}
	return info.Label
}

// NewHandler constructs the protected MCP Streamable HTTP handler.
func NewHandler(cfg Config) http.Handler {
	lookup := cfg.LookupCaller
	if lookup == nil {
		lookup = caller.LookupCached
	}

	srv := mcp.NewServer(
		&mcp.Implementation{
			Name:    "huddle",
			Version: cfg.Version,
		},
		&mcp.ServerOptions{
			Instructions: ServerInstructions,
		},
	)

	notDestructive := false
	isDestructive := true
	notOpenWorld := false

	// 1. list_agents
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_agents",
		Title:       "List Agents",
		Description: "List the sessions agents run in (herdr-app, and each herdr session as herdr:<name>, with whether it is running) and every live main agent and subagent in them, grouped by session: id, session, tier, parent, CLI, project, status, charter, doing, turn and terminal address. Agents work with the agents in their own session; this list covers every session.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "List Agents",
			ReadOnlyHint:    true,
			IdempotentHint:  true,
			DestructiveHint: &notDestructive,
			OpenWorldHint:   &notOpenWorld,
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ listAgentsInput) (*mcp.CallToolResult, ListAgentsOutput, error) {
		list, err := cfg.Hub.ListAllAgents(ctx)
		if err != nil {
			return nil, ListAgentsOutput{}, err
		}
		out := ListAgentsOutput{Sessions: []hub.MCPSession{}, Agents: []hub.MCPAgent{}}
		if list != nil {
			if list.Sessions != nil {
				out.Sessions = list.Sessions
			}
			if list.Agents != nil {
				out.Agents = list.Agents
			}
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: formatMCPAgentsText(out.Sessions, out.Agents)},
			},
		}, out, nil
	})

	// 2. peek_agent
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "peek_agent",
		Title:       "Peek Agent",
		Description: "Read the bottom lines of an agent's terminal screen along with its current status and whether it is blocked at a dialog.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Peek Agent",
			ReadOnlyHint:    true,
			IdempotentHint:  true,
			DestructiveHint: &notDestructive,
			OpenWorldHint:   &notOpenWorld,
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in peekAgentInput) (*mcp.CallToolResult, hub.MCPPeekResult, error) {
		res, err := cfg.Hub.PeekAgent(ctx, in.Agent, in.Lines)
		if err != nil {
			return nil, hub.MCPPeekResult{}, err
		}
		summary := fmt.Sprintf("%s (%s, %s, %s) status=%s blocked=%v turn=%d\n\n%s",
			res.Agent, res.Address, res.CLI, res.Tier, res.Status, res.Blocked, res.Turn, res.Screen)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: summary}},
		}, *res, nil
	})

	// 3. send_message
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "send_message",
		Title:       "Send Message",
		Description: "Queue a message to a main agent or subagent and follow the turn it starts; returns an operation id to check with get_result.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Send Message",
			ReadOnlyHint:    false,
			IdempotentHint:  false,
			DestructiveHint: &notDestructive,
			OpenWorldHint:   &notOpenWorld,
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in sendMessageInput) (*mcp.CallToolResult, hub.MCPMessageResult, error) {
		res, err := cfg.Hub.SendMCPMessage(ctx, in.Agent, callerLabelFromContext(ctx), in.Text)
		if err != nil {
			return nil, hub.MCPMessageResult{}, err
		}
		text := fmt.Sprintf("Queued message %s for %s (%s). Check progress with get_result.", res.ID, res.Agent, res.Address)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: text}},
		}, *res, nil
	})

	// 4. ask_agent
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "ask_agent",
		Title:       "Ask Agent",
		Description: "Queue a question to an agent that it answers with huddle reply; returns a question id to check with get_result.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Ask Agent",
			ReadOnlyHint:    false,
			IdempotentHint:  false,
			DestructiveHint: &notDestructive,
			OpenWorldHint:   &notOpenWorld,
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in askAgentInput) (*mcp.CallToolResult, hub.MCPAskResult, error) {
		res, err := cfg.Hub.AskMCP(ctx, in.Agent, callerLabelFromContext(ctx), in.Question)
		if err != nil {
			return nil, hub.MCPAskResult{}, err
		}
		text := fmt.Sprintf("Queued question %s for %s (%s). Check for the reply with get_result.", res.ID, res.Agent, res.Address)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: text}},
		}, *res, nil
	})

	// 5. start_agent
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "start_agent",
		Title:       "Start Agent",
		Description: "Start a new main agent in a folder using a CLI kind (claude, codex, kimi, grok, agy) or a named profile from agents.toml, in the session you choose (herdr-app or a herdr session from list_agents), shown there as a tab; returns an operation id and the agent's id.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Start Agent",
			ReadOnlyHint:    false,
			IdempotentHint:  false,
			DestructiveHint: &notDestructive,
			OpenWorldHint:   &notOpenWorld,
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in startAgentInput) (*mcp.CallToolResult, ipc.StartMainResult, error) {
		res, err := cfg.Hub.StartMain(ctx, ipc.FromInfo{}, hub.StartMainOptions{
			CLI:         in.CLI,
			Profile:     in.Profile,
			Session:     in.Session,
			Dir:         in.Folder,
			Prompt:      in.Prompt,
			Name:        in.Name,
			FromMCP:     true,
			CallerLabel: callerLabelFromContext(ctx),
		})
		if err != nil {
			return nil, ipc.StartMainResult{}, err
		}
		text := fmt.Sprintf("Started main agent %s (%s, in %s) with id %s. Check status with get_result.", res.Agent, res.Address, sessionOfAddress(res.Address), res.ID)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: text}},
		}, *res, nil
	})

	// 6. interrupt_agent
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "interrupt_agent",
		Title:       "Interrupt Agent",
		Description: "Interrupt an agent's currently running turn while keeping its session open.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Interrupt Agent",
			ReadOnlyHint:    false,
			IdempotentHint:  true,
			DestructiveHint: &notDestructive,
			OpenWorldHint:   &notOpenWorld,
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in interruptAgentInput) (*mcp.CallToolResult, hub.MCPInterruptResult, error) {
		res, err := cfg.Hub.InterruptAgent(ctx, in.Agent)
		if err != nil {
			return nil, hub.MCPInterruptResult{}, err
		}
		text := fmt.Sprintf("Interrupted %s (%s).", res.Agent, res.Address)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: text}},
		}, *res, nil
	})

	// 7. answer_dialog
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "answer_dialog",
		Title:       "Answer Dialog",
		Description: "Press keys and optionally type text to answer a dialog on a blocked agent, returning its updated screen.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Answer Dialog",
			ReadOnlyHint:    false,
			IdempotentHint:  false,
			DestructiveHint: &notDestructive,
			OpenWorldHint:   &notOpenWorld,
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in answerDialogInput) (*mcp.CallToolResult, hub.MCPAnswerResult, error) {
		res, err := cfg.Hub.AnswerDialog(ctx, in.Agent, in.Keys, in.Text)
		if err != nil {
			return nil, hub.MCPAnswerResult{}, err
		}
		text := fmt.Sprintf("%s (%s) status=%s blocked=%v\n\n%s", res.Agent, res.Address, res.Status, res.Blocked, res.Screen)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: text}},
		}, *res, nil
	})

	// 8. close_agent
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "close_agent",
		Title:       "Close Agent",
		Description: "End and remove an agent terminal along with any subagents it owns.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Close Agent",
			ReadOnlyHint:    false,
			IdempotentHint:  false,
			DestructiveHint: &isDestructive,
			OpenWorldHint:   &notOpenWorld,
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in closeAgentInput) (*mcp.CallToolResult, hub.MCPCloseResult, error) {
		res, err := cfg.Hub.CloseAgent(ctx, in.Agent)
		if err != nil {
			return nil, hub.MCPCloseResult{}, err
		}
		text := fmt.Sprintf("Closed %s (%s).", res.Agent, res.Address)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: text}},
		}, *res, nil
	})

	// 9. get_result
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_result",
		Title:       "Get Result",
		Description: "Check the status and result of an id returned by send_message, ask_agent, or start_agent.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Get Result",
			ReadOnlyHint:    true,
			IdempotentHint:  true,
			DestructiveHint: &notDestructive,
			OpenWorldHint:   &notOpenWorld,
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in getResultInput) (*mcp.CallToolResult, hub.MCPGetResultOut, error) {
		res, err := cfg.Hub.GetResult(ctx, in.ID)
		if err != nil {
			return nil, hub.MCPGetResultOut{}, err
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: formatGetResultText(*res)}},
		}, *res, nil
	})

	streamable := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{
			Stateless:                  true,
			JSONResponse:               true,
			DisableLocalhostProtection: true, // enforced strictly by CheckHost below
		},
	)

	var logMu sync.Mutex
	logRequest := func(httpMethod, mcpMethod string, status int, callerLabel, userAgent string) {
		if cfg.LogWriter == nil {
			return
		}
		if mcpMethod == "" {
			mcpMethod = "-"
		}
		if callerLabel == "" {
			callerLabel = "unknown"
		}
		line := fmt.Sprintf(
			"%s mcp method=%s mcp_method=%s status=%d caller=%s ua=%s\n",
			time.Now().Format(time.RFC3339),
			httpMethod,
			mcpMethod,
			status,
			strconv.Quote(callerLabel),
			strconv.Quote(userAgent),
		)
		logMu.Lock()
		_, _ = io.WriteString(cfg.LogWriter, line)
		logMu.Unlock()
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		mcpMethod := "-"
		var rpcID json.RawMessage
		callerLabel := "unknown"

		if r.Method == http.MethodPost && r.Body != nil {
			body, err := io.ReadAll(io.LimitReader(r.Body, mcp.DefaultMaxRequestBodyBytes+1))
			_ = r.Body.Close()
			if err == nil {
				r.Body = io.NopCloser(bytes.NewReader(body))
				mcpMethod, rpcID = peekJSONRPC(body)
			}
		}

		defer func() {
			logRequest(r.Method, mcpMethod, rec.status, callerLabel, r.UserAgent())
		}()

		// 1. Host check (DNS rebinding protection).
		if !CheckHost(r.Host, cfg.Port) {
			http.Error(rec, "Forbidden: invalid Host header", http.StatusForbidden)
			return
		}

		// 2. Origin check.
		if !CheckOrigin(r.Header.Get("Origin")) {
			http.Error(rec, "Forbidden: invalid Origin header", http.StatusForbidden)
			return
		}

		// 3. Route & token authentication (/mcp with Bearer header, or /mcp/<token>).
		authed, matchedRoute := CheckToken(r, cfg.Token)
		if !matchedRoute {
			http.NotFound(rec, r)
			return
		}
		if !authed {
			rec.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(rec, "Unauthorized", http.StatusUnauthorized)
			return
		}

		// Redact any path token before passing downstream.
		r = r.Clone(r.Context())
		r.URL.Path = "/mcp"
		r.URL.RawPath = ""

		// 4. Caller process ancestry check.
		info := lookup(r.Context(), r.RemoteAddr, uint32(cfg.Port))
		if info == nil {
			info = caller.Unknown()
		}
		callerLabel = info.Label
		r = r.WithContext(caller.WithContext(r.Context(), info))

		if info.Blocked {
			writeJSONRPCRefusal(rec, rpcID, HerdrRefusalMessage)
			return
		}

		streamable.ServeHTTP(rec, r)
	})
}

// CheckHost validates that Host is exactly 127.0.0.1:<port> or localhost:<port>.
func CheckHost(host string, port int) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	p := strconv.Itoa(port)
	return h == "127.0.0.1:"+p || h == "localhost:"+p
}

// CheckOrigin allows absent Origin, "null", non-http(s) schemes, and http(s)
// origins whose host is localhost or 127.0.0.1.
func CheckOrigin(origin string) bool {
	o := strings.TrimSpace(origin)
	if o == "" || strings.EqualFold(o, "null") {
		return true
	}
	u, err := url.Parse(o)
	if err != nil || u.Scheme == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return true
	}
	if u.User != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "localhost" || host == "127.0.0.1"
}

// CheckToken checks whether r targets /mcp or /mcp/<token> and carries the valid
// token either via Authorization: Bearer <token> on /mcp or as the /mcp/<token> suffix.
// It returns (authenticated, matchedRoute).
func CheckToken(r *http.Request, expected string) (bool, bool) {
	if expected == "" {
		return false, r.URL.Path == "/mcp" || strings.HasPrefix(r.URL.Path, "/mcp/")
	}
	switch {
	case r.URL.Path == "/mcp":
		authz := strings.TrimSpace(r.Header.Get("Authorization"))
		if len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
			cand := strings.TrimSpace(authz[7:])
			return constantTimeEqual(cand, expected), true
		}
		return false, true

	case strings.HasPrefix(r.URL.Path, "/mcp/"):
		rest := strings.TrimPrefix(r.URL.Path, "/mcp/")
		if rest == "" || strings.Contains(rest, "/") {
			return false, false
		}
		return constantTimeEqual(rest, expected), true

	default:
		return false, false
	}
}

func constantTimeEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

type jsonrpcPeek struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
}

func peekJSONRPC(body []byte) (string, json.RawMessage) {
	var p jsonrpcPeek
	if err := json.Unmarshal(body, &p); err != nil {
		return "-", nil
	}
	method := strings.TrimSpace(p.Method)
	if method == "" {
		method = "-"
	}
	return method, p.ID
}

func writeJSONRPCRefusal(w http.ResponseWriter, id json.RawMessage, message string) {
	if len(bytes.TrimSpace(id)) == 0 {
		id = json.RawMessage("null")
	}
	payload := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{
		JSONRPC: "2.0",
		ID:      id,
	}
	payload.Error.Code = -32000
	payload.Error.Message = message

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(payload)
}

// sessionOfAddress names the session of a terminal address ("herdr:<s>:<pane>" or an hc address).
func sessionOfAddress(addr string) string {
	if sess, _, ok := backend.ParseHerdrAddr(addr); ok {
		return backend.HerdrScope(sess)
	}
	return backend.ScopeHerdrApp
}

func formatMCPAgentsText(sessions []hub.MCPSession, agents []hub.MCPAgent) string {
	var b strings.Builder
	if len(sessions) == 0 {
		b.WriteString("No herdr-app or herdr session found.")
	} else {
		b.WriteString("Sessions:")
		for _, sess := range sessions {
			var notes []string
			if sess.Default {
				notes = append(notes, "herdr's default session")
			}
			switch {
			case !sess.Running:
				notes = append(notes, "not running")
			case sess.Agents == 1:
				notes = append(notes, "1 agent")
			default:
				notes = append(notes, fmt.Sprintf("%d agents", sess.Agents))
			}
			fmt.Fprintf(&b, "\n- %s (%s)", sess.Name, strings.Join(notes, ", "))
		}
	}
	if len(agents) == 0 {
		b.WriteString("\n\nNo live agents.")
		return b.String()
	}
	current := "\x00"
	for _, a := range agents {
		if a.Session != current {
			current = a.Session
			fmt.Fprintf(&b, "\n\n%s:", a.Session)
		}
		fmt.Fprintf(&b, "\n%s [%s, %s, %s] addr=%s turn=%d project=%s",
			a.ID, a.Tier, a.CLI, a.Status, a.Address, a.Turn, a.Project)
		if a.Parent != "" {
			fmt.Fprintf(&b, " parent=%s", a.Parent)
		}
		if a.Charter != "" {
			fmt.Fprintf(&b, " charter=%q", a.Charter)
		}
		if a.Doing != "" {
			fmt.Fprintf(&b, " doing=%q", a.Doing)
		}
	}
	return b.String()
}

func formatGetResultText(r hub.MCPGetResultOut) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s (%s) agent=%s status=%s", r.ID, r.Kind, r.Agent, r.Status)
	if r.AgentState != "" {
		fmt.Fprintf(&b, " agent_state=%s", r.AgentState)
	}
	if r.Took != "" && r.Kind != "question" {
		fmt.Fprintf(&b, " took=%s", r.Took)
	}
	if r.Note != "" {
		fmt.Fprintf(&b, "\n%s", r.Note)
	}
	if r.Reply != "" {
		fmt.Fprintf(&b, "\n\n%s", r.Reply)
	}
	if r.Result != "" {
		fmt.Fprintf(&b, "\n\n%s", r.Result)
	}
	if r.Screen != "" {
		fmt.Fprintf(&b, "\n\n%s", r.Screen)
	}
	return b.String()
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (r *statusRecorder) WriteHeader(code int) {
	if !r.wroteHeader {
		r.status = code
		r.wroteHeader = true
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(p []byte) (int, error) {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	return r.ResponseWriter.Write(p)
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
