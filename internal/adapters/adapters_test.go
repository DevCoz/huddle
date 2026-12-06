package adapters

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLaunchArgsAndFirstMessage(t *testing.T) {
	cArgs := Get("claude").LaunchArgs([]string{"--permission-mode", "auto"}, "id-text", "1111-2222", "")
	joined := strings.Join(cArgs, " ")
	if !strings.Contains(joined, "--session-id 1111-2222") || !strings.Contains(joined, "--append-system-prompt id-text") {
		t.Fatalf("unexpected claude args: %v", cArgs)
	}

	xArgs := Get("codex").LaunchArgs([]string{"--approve-for-me"}, "id-text", "", "")
	if xArgs[0] != "--no-daemon" || !strings.Contains(strings.Join(xArgs, " "), `developer_instructions="id-text"`) {
		t.Fatalf("unexpected codex args: %v", xArgs)
	}

	// Codex update dialog must always choose "2. Skip".
	gate, keys := Get("codex").StartupGate("Update available\n1. Update now\n2. Skip", true)
	if gate != "upgrade" || len(keys) != 2 || keys[0][0] != "2" || keys[1][0] != "enter" {
		t.Fatalf("codex upgrade gate = %q %v", gate, keys)
	}

	// Agy /boost leads the first prompt and embeds marker + identity.
	msg := FirstMessage(Get("agy"), "You are 'w'", "[huddle] subagent w of p (m-abcd)", "count files", []string{"/boost"})
	if !strings.HasPrefix(msg, "/boost [huddle] subagent w of p (m-abcd)\n\nYou are 'w'\n\n---\n\ncount files") {
		t.Fatalf("unexpected agy-boost first message:\n%s", msg)
	}

	// Agy mode step detection.
	step, ok := Get("agy").ModeStep("foo\n? for shortcuts   plan · Gemini 4", "auto")
	if !ok || len(step) != 1 || step[0] != "shift+tab" {
		t.Fatalf("ModeStep(plan->auto) = %v, %v", step, ok)
	}
	step, ok = Get("agy").ModeStep("foo\n? for shortcuts   auto · Gemini 4", "auto")
	if !ok || len(step) != 0 {
		t.Fatalf("ModeStep(auto->auto) = %v, %v", step, ok)
	}
}

func TestAgyBusyAndInputEmpty(t *testing.T) {
	agy := Get("agy")
	running := "  ● Swarm(Count README.md lines and words)  Waiting for posts... · 0 posts · alt+s board\n? for shortcuts                                    auto · Gemini 4 Neon · xhigh"
	workers := "  ● Swarm(Count README.md lines)  coordinator: @words You are respon… · 2 posts · alt+s board\n? for shortcuts                       auto · Gemini 4 Neon · xhigh · 2 subagent(s)"
	done := "  ● Swarm(Count README.md lines and words)  Done · 6 posts · alt+s board · alt+x dismiss\n? for shortcuts                                    auto · Gemini 4 Neon · xhigh"
	idle := "? for shortcuts      auto · Gemini 4 Neon · xhigh"

	if !agy.Busy(running) {
		t.Errorf("expected Busy(running swarm) = true")
	}
	if !agy.Busy(workers) {
		t.Errorf("expected Busy(active subagents) = true")
	}
	if agy.Busy(done) {
		t.Errorf("expected Busy(done swarm) = false")
	}
	if agy.Busy(idle) {
		t.Errorf("expected Busy(idle) = false")
	}
	if Get("claude").Busy(workers) {
		t.Errorf("expected non-agy Busy = false")
	}

	// InputEmpty cases.
	if !InputEmpty("output\n❯ \x1b[2mTry asking something\x1b[0m\n") {
		t.Errorf("expected dim placeholder to count as empty")
	}
	if !InputEmpty("output\n› \x1b[90mAsk Codex to do anything\x1b[0m\n") {
		t.Errorf("expected grey placeholder to count as empty")
	}
	// Codex draws its prompt as » in some modes (seen with Codex 0.172 on GPT-6.2-Astra ultra):
	// a bold truecolor », then the dim placeholder, with its status lines below.
	codexAlt := "output\n" +
		"\x1b[0m\x1b[1m\x1b[38;2;195;147;255m\x1b[48;2;65;69;76m»\x1b[0m\x1b[48;2;65;69;76m \x1b[0m\x1b[2m\x1b[48;2;65;69;76mAsk Codex to do anything\x1b[0m\x1b[48;2;65;69;76m          \x1b[0m\n" +
		"\n  GPT-6.2-Astra ultra · ~/project · Main [default]\n" +
		"  ← for agents · ? for shortcuts                ⚠ 6 warnings · f2 to view\n"
	if !InputEmpty(codexAlt) {
		t.Errorf("expected Codex's » prompt with its placeholder to count as empty")
	}
	if InputEmpty("output\n» a draft in Codex\n") {
		t.Errorf("expected typed text after » to count as non-empty")
	}
	if InputEmpty("output\n❯ draft text user is typing\n") {
		t.Errorf("expected typed text to count as non-empty")
	}
	if InputEmpty("Question?\n❯ 1. Option A\n  2. Option B\nEnter to select · Esc to cancel\n") {
		t.Errorf("expected dialog with footer to count as non-empty")
	}
	if InputEmpty("long screen with no prompt symbol\njust output lines\n") {
		t.Errorf("expected missing prompt symbol to count as non-empty")
	}
}

func TestTranscriptDiscoveryAndParsers(t *testing.T) {
	home := t.TempDir()
	now := time.Now()
	marker := "[huddle] subagent test of api-claude (m-deadbeef)"

	// 1. Claude (by session UUID).
	claudeFile := filepath.Join(home, ".claude", "projects", "proj", "uuid-1.jsonl")
	mustWrite(t, claudeFile, `{"type":"assistant","message":{"content":[{"type":"text","text":"CLAUDE-ANS"}]}}`+"\n")
	if got := FindTranscriptInHome(home, "claude", "uuid-1", "", now); got != claudeFile {
		t.Fatalf("claude find = %q, want %q", got, claudeFile)
	}
	if ans, ok, _ := AnswerAfter("claude", claudeFile, 0, ""); !ok || ans != "CLAUDE-ANS" {
		t.Fatalf("claude answer = %q %v", ans, ok)
	}

	// 2. Codex (by marker + task_complete).
	codexFile := filepath.Join(home, ".codex", "sessions", "2026", "11", "26", "rollout-1.jsonl")
	mustWrite(t, codexFile,
		`{"type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":"`+marker+`\n\nhi"}]}}`+"\n"+
			`{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"CODEX-ANS"}}`+"\n")
	if got := FindTranscriptInHome(home, "codex", "", marker, now); got != codexFile {
		t.Fatalf("codex find = %q, want %q", got, codexFile)
	}
	if ans, ok, _ := AnswerAfter("codex", codexFile, 0, ""); !ok || ans != "CODEX-ANS" {
		t.Fatalf("codex answer = %q %v", ans, ok)
	}

	// 3. Kimi (by marker + wire step.end finishReason=end_turn).
	kimiFile := filepath.Join(home, ".kimi-code", "sessions", "wd_1", "session_1", "agents", "main", "wire.jsonl")
	mustWrite(t, kimiFile,
		`{"type":"turn.prompt","input":"`+marker+` hi"}`+"\n"+
			`{"type":"context.append_loop_event","event":{"type":"content.part","turnId":"1","step":1,"part":{"type":"text","text":"KIMI-"}}}`+"\n"+
			`{"type":"context.append_loop_event","event":{"type":"content.part","turnId":"1","step":1,"part":{"type":"text","text":"ANS"}}}`+"\n"+
			`{"type":"context.append_loop_event","event":{"type":"step.end","turnId":"1","step":1,"finishReason":"end_turn"}}`+"\n")
	if got := FindTranscriptInHome(home, "kimi", "", marker, now); got != kimiFile {
		t.Fatalf("kimi find = %q, want %q", got, kimiFile)
	}
	if ans, ok, _ := AnswerAfter("kimi", kimiFile, 0, ""); !ok || ans != "KIMI-ANS" {
		t.Fatalf("kimi answer = %q %v", ans, ok)
	}

	// 4. Grok (by marker + assistant content).
	grokFile := filepath.Join(home, ".grok", "sessions", "wd", "s1", "chat_history.jsonl")
	mustWrite(t, grokFile,
		`{"type":"user","content":"`+marker+` hi"}`+"\n"+
			`{"type":"assistant","content":"GROK-ANS"}`+"\n")
	if got := FindTranscriptInHome(home, "grok", "", marker, now); got != grokFile {
		t.Fatalf("grok find = %q, want %q", got, grokFile)
	}
	if ans, ok, _ := AnswerAfter("grok", grokFile, 0, ""); !ok || ans != "GROK-ANS" {
		t.Fatalf("grok answer = %q %v", ans, ok)
	}

	// 5. Agy: delegate conversation (SYSTEM_MESSAGE only, even containing marker) MUST NOT match;
	// main conversation (USER_INPUT + PLANNER_RESPONSE) MUST match.
	delegateFile := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "del-1", ".system_generated", "logs", "transcript_full.jsonl")
	mustWrite(t, delegateFile,
		`{"type":"SYSTEM_MESSAGE","content":"delegated `+marker+`"}`+"\n"+
			`{"type":"PLANNER_RESPONSE","content":"DELEGATE-WRONG"}`+"\n")
	mainFile := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "main-1", ".system_generated", "logs", "transcript_full.jsonl")
	mustWrite(t, mainFile,
		`{"type":"USER_INPUT","content":"/boost `+marker+`"}`+"\n"+
			`{"type":"PLANNER_RESPONSE","content":"intermediate"}`+"\n"+
			`{"type":"PLANNER_RESPONSE","content":"AGY-FINAL"}`+"\n")
	if got := FindTranscriptInHome(home, "agy", "", marker, now); got != mainFile {
		t.Fatalf("agy find = %q, want main %q (must ignore delegate)", got, mainFile)
	}
	if ans, ok, _ := AnswerAfter("agy", mainFile, 0, ""); !ok || ans != "AGY-FINAL" {
		t.Fatalf("agy answer = %q %v", ans, ok)
	}

	// 6. Claude marker discovery (for main agents without known --session-id) and FindMarkerOffset
	// skipping earlier turns' answers.
	m2 := "message m-9a9b through huddle's MCP entry."
	claudeMain := filepath.Join(home, ".claude", "projects", "proj", "main-session.jsonl")
	mustWrite(t, claudeMain,
		`{"type":"user","message":{"role":"user","content":"earlier question"}}`+"\n"+
			`{"type":"assistant","message":{"content":[{"type":"text","text":"OLD-ANSWER"}]}}`+"\n"+
			`{"type":"user","message":{"role":"user","content":"[huddle] `+m2+`\nCaller: TestApp.\n\nnew question"}}`+"\n")
	if got := FindTranscriptInHome(home, "claude", "", m2, now); got != claudeMain {
		t.Fatalf("claude marker find = %q, want %q", got, claudeMain)
	}
	off, ok := FindMarkerOffset("claude", claudeMain, m2)
	if !ok || off <= 0 {
		t.Fatalf("FindMarkerOffset(claude) = (%d, %v), want found", off, ok)
	}
	// Before the new answer is flushed, AnswerAfter starting at marker offset must NOT return OLD-ANSWER.
	if ans, found, _ := AnswerAfter("claude", claudeMain, off, ""); found || ans != "" {
		t.Fatalf("expected no answer before flush after marker, got (%q, %v)", ans, found)
	}
	// Append new answer and verify AnswerAfter picks it up cleanly.
	f, err := os.OpenFile(claudeMain, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"assistant","message":{"content":[{"type":"text","text":"NEW-ANSWER"}]}}` + "\n")
	_ = f.Close()
	if ans, found, _ := AnswerAfter("claude", claudeMain, off, ""); !found || ans != "NEW-ANSWER" {
		t.Fatalf("AnswerAfter(claude, markerOff) = (%q, %v), want NEW-ANSWER", ans, found)
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
