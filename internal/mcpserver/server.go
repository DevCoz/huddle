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
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// ServerInstructions is advertised in the MCP initialize response.
	ServerInstructions = "huddle's command layer for desktop apps: see and direct the coding agents the user runs in herdr and herdr-app on this machine."

	// HerdrRefusalMessage is returned when a caller running under herdr or herdr-core hits MCP.
	HerdrRefusalMessage = "huddle's MCP entry is the command layer for desktop apps; you are running inside a herdr or herdr-app terminal, so use the huddle command there."
)

// Config configures the MCP Streamable HTTP handler.
type Config struct {
	Version      string
	Port         int
	Token        string
	Backend      backend.Backend
	LogWriter    io.Writer
	LookupCaller func(ctx context.Context, remoteAddr string, localPort uint32) *caller.Info
}

type listAgentsInput struct{}

// ListAgentsOutput is the structuredContent payload for the list_agents tool.
type ListAgentsOutput struct {
	Agents []backend.Terminal `json:"agents"`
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
	notOpenWorld := false
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_agents",
		Title:       "List Agents",
		Description: "List the live coding agents and terminals running in herdr-app/herdr-core on this machine.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "List Agents",
			ReadOnlyHint:    true,
			IdempotentHint:  true,
			DestructiveHint: &notDestructive,
			OpenWorldHint:   &notOpenWorld,
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ listAgentsInput) (*mcp.CallToolResult, ListAgentsOutput, error) {
		terminals, err := cfg.Backend.List(ctx)
		if err != nil {
			return nil, ListAgentsOutput{}, err
		}
		if terminals == nil {
			terminals = []backend.Terminal{}
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: formatAgentsText(terminals)},
			},
		}, ListAgentsOutput{Agents: terminals}, nil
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

func formatAgentsText(terminals []backend.Terminal) string {
	if len(terminals) == 0 {
		return "No live agents."
	}
	var b strings.Builder
	for i, t := range terminals {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%s", t.Address)
		if t.Name != "" {
			fmt.Fprintf(&b, " (%s)", t.Name)
		}
		if t.Program != "" {
			fmt.Fprintf(&b, " [%s]", t.Program)
		}
		if t.Status != "" {
			fmt.Fprintf(&b, " status=%s", t.Status)
		}
		if t.Folder != "" {
			fmt.Fprintf(&b, " folder=%s", t.Folder)
		}
		if t.Parent != "" {
			fmt.Fprintf(&b, " parent=%s", t.Parent)
		}
		if t.Doing != "" {
			fmt.Fprintf(&b, " doing=%q", t.Doing)
		}
		if t.Title != "" {
			fmt.Fprintf(&b, " title=%q", t.Title)
		}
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
