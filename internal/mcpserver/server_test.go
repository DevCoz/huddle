package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DevriesL/huddle/internal/backend"
	"github.com/DevriesL/huddle/internal/caller"
)

type stubBackend struct {
	terminals []backend.Terminal
}

func (s stubBackend) List(context.Context) ([]backend.Terminal, error) {
	return s.terminals, nil
}

func (s stubBackend) ListDetailed(context.Context) ([]backend.TermRecord, error) {
	return nil, nil
}

func (s stubBackend) Get(context.Context, string) (*backend.TermRecord, error) {
	return nil, backend.ErrNotFound
}

func (s stubBackend) SetLabels(context.Context, string, map[string]string) error {
	return nil
}

func (s stubBackend) Send(context.Context, string, string, string) error {
	return nil
}

func (s stubBackend) SendForce(context.Context, string, string) error {
	return nil
}

func (s stubBackend) Run(context.Context, backend.RunOptions) (*backend.TermRecord, error) {
	return nil, nil
}

func (s stubBackend) Read(context.Context, string, int) (string, error) {
	return "", nil
}

func (s stubBackend) Keys(context.Context, string, ...string) error {
	return nil
}

func (s stubBackend) Interrupt(context.Context, string) error {
	return nil
}

func (s stubBackend) Kill(context.Context, string) error {
	return nil
}

func (s stubBackend) Remove(context.Context, string) error {
	return nil
}

func (s stubBackend) WatchEvents(ctx context.Context, _ func(backend.Event)) error {
	<-ctx.Done()
	return ctx.Err()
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

	currentCaller := allowedCaller
	h := NewHandler(Config{
		Version:   "2.0.0-test",
		Port:      port,
		Token:     token,
		Backend:   stubBackend{terminals: []backend.Terminal{{Address: "t1", Program: "claude-code", Status: "idle"}}},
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
