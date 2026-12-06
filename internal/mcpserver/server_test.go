package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DevriesL/huddle/internal/caller"
	"github.com/DevriesL/huddle/internal/hub"
	"github.com/DevriesL/huddle/internal/ipc"
)

type stubHub struct {
	agents      []hub.MCPAgent
	lastCaller  string
	lastMessage string
	lastAsk     string
	lastStart   hub.StartMainOptions
}

func (s *stubHub) ListAllAgents(context.Context) (*hub.MCPAgentList, error) {
	sessions := []hub.MCPSession{{Name: "herdr-app", App: "herdr-app", Running: true, Agents: len(s.agents)}}
	return &hub.MCPAgentList{Sessions: sessions, Agents: s.agents}, nil
}

func (s *stubHub) PeekAgent(_ context.Context, agentRef string, lines int) (*hub.MCPPeekResult, error) {
	return &hub.MCPPeekResult{
		Agent:   agentRef,
		Address: "t1",
		CLI:     "claude",
		Tier:    "main",
		Status:  "blocked",
		Blocked: true,
		Turn:    2,
		Screen:  "Allow command? 1. Yes",
	}, nil
}

func (s *stubHub) SendMCPMessage(_ context.Context, agentRef, callerLabel, text string) (*hub.MCPMessageResult, error) {
	s.lastCaller = callerLabel
	s.lastMessage = text
	return &hub.MCPMessageResult{ID: "m-1234", Agent: agentRef, Address: "t1"}, nil
}

func (s *stubHub) AskMCP(_ context.Context, agentRef, callerLabel, question string) (*hub.MCPAskResult, error) {
	s.lastCaller = callerLabel
	s.lastAsk = question
	return &hub.MCPAskResult{ID: "q-5678", Agent: agentRef, Address: "t1"}, nil
}

func (s *stubHub) StartMain(_ context.Context, _ ipc.FromInfo, opts hub.StartMainOptions) (*ipc.StartMainResult, error) {
	s.lastCaller = opts.CallerLabel
	s.lastStart = opts
	return &ipc.StartMainResult{ID: "s-9abc", Agent: "db-claude", Address: "t2"}, nil
}

func (s *stubHub) InterruptAgent(_ context.Context, agentRef string) (*hub.MCPInterruptResult, error) {
	return &hub.MCPInterruptResult{Agent: agentRef, Address: "t1", Interrupted: true}, nil
}

func (s *stubHub) AnswerDialog(_ context.Context, agentRef string, _ []string, _ string) (*hub.MCPAnswerResult, error) {
	return &hub.MCPAnswerResult{Agent: agentRef, Address: "t1", Status: "working", Blocked: false, Screen: "Running..."}, nil
}

func (s *stubHub) CloseAgent(_ context.Context, agentRef string) (*hub.MCPCloseResult, error) {
	return &hub.MCPCloseResult{Agent: agentRef, Address: "t1", Closed: true}, nil
}

func (s *stubHub) GetResult(_ context.Context, id string) (*hub.MCPGetResultOut, error) {
	return &hub.MCPGetResultOut{ID: id, Kind: "message", Agent: "api-claude", Status: "done", Result: "OK"}, nil
}

func TestCheckHost(t *testing.T) {
	cases := []struct {
		host string
		port int
		want bool
	}{
		{"127.0.0.1:47615", 47615, true},
		{"localhost:47615", 47615, true},
		{"LOCALHOST:47615", 47615, true},
		{"127.0.0.1:12345", 47615, false},
		{"localhost", 47615, false},
		{"evil.com:47615", 47615, false},
		{"127.0.0.1.evil.com:47615", 47615, false},
		{"[::1]:47615", 47615, false},
		{"", 47615, false},
	}
	for _, tc := range cases {
		if got := CheckHost(tc.host, tc.port); got != tc.want {
			t.Errorf("CheckHost(%q, %d) = %v, want %v", tc.host, tc.port, got, tc.want)
		}
	}
}

func TestCheckOrigin(t *testing.T) {
	cases := []struct {
		origin string
		want   bool
	}{
		{"", true},
		{"null", true},
		{"NULL", true},
		{"app://chatgpt", true},
		{"tauri://localhost", true},
		{"chrome-extension://abcdef", true},
		{"file://", true},
		{"http://localhost", true},
		{"http://localhost:3000", true},
		{"https://127.0.0.1:47615", true},
		{"https://evil.com", false},
		{"http://evil.com:47615", false},
		{"https://localhost.evil.com", false},
		{"http://user@localhost:47615", false},
		{"not a url", false},
	}
	for _, tc := range cases {
		if got := CheckOrigin(tc.origin); got != tc.want {
			t.Errorf("CheckOrigin(%q) = %v, want %v", tc.origin, got, tc.want)
		}
	}
}

func TestSecurityAndAuthMiddleware(t *testing.T) {
	const (
		port  = 47615
		token = "test-secret-token-value-1234567890"
	)

	var logs bytes.Buffer
	allowedCaller := caller.BuildInfo([]caller.Process{
		{PID: 100, Name: "ChatGPT", Exe: "/Applications/ChatGPT.app/Contents/MacOS/ChatGPT"},
		{PID: 101, Name: "Codex (Aperitif)", Exe: "/Applications/ChatGPT.app/Contents/Resources/Codex (Aperitif)"},
		{PID: 102, Name: "codex", Exe: "/usr/local/bin/codex"},
	})
	if allowedCaller.Label != "ChatGPT.app → Codex (Aperitif) → codex" || allowedCaller.Blocked {
		t.Fatalf("unexpected allowedCaller: %+v", allowedCaller)
	}

	blockedWinCaller := caller.BuildInfo([]caller.Process{
		{PID: 200, Name: "herdr-core.exe", Exe: `C:\Users\dev\.local\bin\herdr-core.exe`},
		{PID: 201, Name: "cmd.exe", Exe: `C:\Windows\System32\cmd.exe`},
	})
	if !blockedWinCaller.Blocked {
		t.Fatalf("expected Windows herdr-core.exe ancestor to be blocked")
	}

	sh := &stubHub{
		agents: []hub.MCPAgent{{ID: "api-claude", Tier: "main", CLI: "claude", Status: "idle", Address: "t1", Project: "/repo"}},
	}
	currentCaller := allowedCaller
	h := NewHandler(Config{
		Version:   "2.0.0-test",
		Port:      port,
		Token:     token,
		Hub:       sh,
		LogWriter: &logs,
		LookupCaller: func(context.Context, string, uint32) *caller.Info {
			return currentCaller
		},
	})

	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`

	cases := []struct {
		name       string
		path       string
		host       string
		origin     string
		authHeader string
		caller     *caller.Info
		wantCode   int
		wantWWW    string
	}{
		{"missing token on /mcp", "/mcp", "127.0.0.1:47615", "", "", allowedCaller, http.StatusUnauthorized, "Bearer"},
		{"wrong bearer token", "/mcp", "127.0.0.1:47615", "", "Bearer wrong", allowedCaller, http.StatusUnauthorized, "Bearer"},
		{"wrong path token", "/mcp/wrong-token", "127.0.0.1:47615", "", "", allowedCaller, http.StatusUnauthorized, "Bearer"},
		{"wrong host", "/mcp/" + token, "evil.example:47615", "", "", allowedCaller, http.StatusForbidden, ""},
		{"foreign origin", "/mcp/" + token, "127.0.0.1:47615", "https://evil.example", "", allowedCaller, http.StatusForbidden, ""},
		{"localhost origin ok", "/mcp", "localhost:47615", "http://localhost:3000", "Bearer " + token, allowedCaller, http.StatusOK, ""},
		{"non-http origin ok", "/mcp/" + token, "127.0.0.1:47615", "app://chatgpt", "", allowedCaller, http.StatusOK, ""},
		{"herdr ancestor refused", "/mcp/" + token, "127.0.0.1:47615", "", "", blockedWinCaller, http.StatusForbidden, ""},
		{"unknown caller allowed", "/mcp/" + token, "127.0.0.1:47615", "", "", caller.Unknown(), http.StatusOK, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			currentCaller = tc.caller
			req := httptest.NewRequest(http.MethodPost, "http://"+tc.host+tc.path, strings.NewReader(initBody))
			req.Host = tc.host
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.authHeader != "" {
				req.Header.Set("Authorization", tc.authHeader)
			}

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
			if tc.wantWWW != "" && rec.Header().Get("WWW-Authenticate") != tc.wantWWW {
				t.Fatalf("WWW-Authenticate = %q, want %q", rec.Header().Get("WWW-Authenticate"), tc.wantWWW)
			}
			if tc.name == "herdr ancestor refused" {
				var errResp struct {
					Error struct {
						Message string `json:"message"`
					} `json:"error"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
					t.Fatalf("expected JSON-RPC error body: %v", err)
				}
				if errResp.Error.Message != HerdrRefusalMessage {
					t.Fatalf("error message = %q, want %q", errResp.Error.Message, HerdrRefusalMessage)
				}
			}
		})
	}

	if strings.Contains(logs.String(), token) {
		t.Fatalf("MCP token leaked into logs:\n%s", logs.String())
	}
}

func TestToolsListAndCalls(t *testing.T) {
	const (
		port  = 47615
		token = "test-secret-token-value-1234567890"
	)

	allowedCaller := caller.BuildInfo([]caller.Process{
		{PID: 100, Name: "ChatGPT", Exe: "/Applications/ChatGPT.app/Contents/MacOS/ChatGPT"},
		{PID: 101, Name: "Codex (Aperitif)", Exe: "/Applications/ChatGPT.app/Contents/Resources/Codex (Aperitif)"},
		{PID: 102, Name: "codex", Exe: "/usr/local/bin/codex"},
	})
	sh := &stubHub{
		agents: []hub.MCPAgent{
			{ID: "api-claude", Tier: "main", CLI: "claude", Status: "idle", Address: "t1", Project: "/repo", Turn: 3},
		},
	}
	curCaller := allowedCaller
	h := NewHandler(Config{
		Version: "2.0.0-test",
		Port:    port,
		Token:   token,
		Hub:     sh,
		LookupCaller: func(context.Context, string, uint32) *caller.Info {
			return curCaller
		},
	})

	post := func(body string) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:47615/mcp/"+token, strings.NewReader(body))
		req.Host = "127.0.0.1:47615"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode JSON-RPC: %v (body=%s)", err, rec.Body.String())
		}
		return out
	}

	// Verify tools/list advertises all 9 tools with positive descriptions.
	listResp := post(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	result := listResp["result"].(map[string]any)
	rawTools := result["tools"].([]any)
	wantTools := map[string]bool{
		"list_agents":     false,
		"peek_agent":      false,
		"send_message":    false,
		"ask_agent":       false,
		"start_agent":     false,
		"interrupt_agent": false,
		"answer_dialog":   false,
		"close_agent":     false,
		"get_result":      false,
	}
	for _, rt := range rawTools {
		tm := rt.(map[string]any)
		name := tm["name"].(string)
		desc := strings.ToLower(tm["description"].(string))
		if _, ok := wantTools[name]; ok {
			wantTools[name] = true
		}
		for _, bad := range []string{"do not", "don't", "never", "must not"} {
			if strings.Contains(desc, bad) {
				t.Errorf("tool %q description contains prohibition %q: %s", name, bad, desc)
			}
		}
	}
	for name, seen := range wantTools {
		if !seen {
			t.Errorf("tool %q missing from tools/list", name)
		}
	}

	// Verify send_message propagates caller chain.
	post(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"send_message","arguments":{"agent":"api-claude","text":"hello"}}}`)
	if sh.lastCaller != "ChatGPT.app → Codex (Aperitif) → codex" || sh.lastMessage != "hello" {
		t.Fatalf("unexpected send_message capture: caller=%q msg=%q", sh.lastCaller, sh.lastMessage)
	}

	// Verify unknown caller propagates "unknown".
	curCaller = caller.Unknown()
	post(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"ask_agent","arguments":{"agent":"api-claude","question":"status?"}}}`)
	if sh.lastCaller != "unknown" || sh.lastAsk != "status?" {
		t.Fatalf("unexpected ask_agent capture: caller=%q q=%q", sh.lastCaller, sh.lastAsk)
	}

	// Verify remaining tools succeed cleanly.
	for i, call := range []string{
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"list_agents","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"peek_agent","arguments":{"agent":"api-claude","lines":10}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"start_agent","arguments":{"cli":"claude","folder":"/tmp","prompt":"hi"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"interrupt_agent","arguments":{"agent":"api-claude"}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"answer_dialog","arguments":{"agent":"api-claude","keys":["enter"]}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"close_agent","arguments":{"agent":"api-claude"}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"get_result","arguments":{"id":"m-1234"}}}`,
	} {
		resp := post(call)
		if resp["error"] != nil {
			t.Fatalf("call #%d returned JSON-RPC error: %v", i+4, resp["error"])
		}
	}
}
