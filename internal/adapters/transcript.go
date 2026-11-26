package adapters

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// FindTranscript locates the transcript file for a subagent:
//   - Claude: ~/.claude/projects/*/<sessionID>.jsonl
//   - Codex/Kimi/Grok/Agy: files modified since launchedAt whose user input contains marker.
//     For Agy, delegate conversations (starting with SYSTEM_MESSAGE, no USER_INPUT) never match.
func FindTranscript(kind, sessionID, marker string, launchedAt time.Time) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return FindTranscriptInHome(home, kind, sessionID, marker, launchedAt)
}

// FindTranscriptInHome is the testable home-parameterized variant of FindTranscript.
func FindTranscriptInHome(home, kind, sessionID, marker string, launchedAt time.Time) string {
	switch kind {
	case "claude":
		if sessionID != "" {
			hits, _ := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", sessionID+".jsonl"))
			if len(hits) > 0 {
				return hits[0]
			}
		}
		if marker != "" {
			hits, _ := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", "*.jsonl"))
			return findRecentMatching(hits, launchedAt, func(p string) bool {
				return claudeHasUserMarker(p, marker)
			})
		}
		return ""

	case "codex":
		if marker == "" {
			return ""
		}
		hits, _ := filepath.Glob(filepath.Join(home, ".codex", "sessions", "*", "*", "*", "rollout-*.jsonl"))
		return findRecentMatching(hits, launchedAt, func(p string) bool {
			return codexHasUserMarker(p, marker)
		})

	case "kimi":
		if marker == "" {
			return ""
		}
		hits, _ := filepath.Glob(filepath.Join(home, ".kimi-code", "sessions", "*", "*", "agents", "main", "wire.jsonl"))
		return findRecentMatching(hits, launchedAt, func(p string) bool {
			return kimiHasUserMarker(p, marker)
		})

	case "grok":
		if marker == "" {
			return ""
		}
		hits, _ := filepath.Glob(filepath.Join(home, ".grok", "sessions", "*", "*", "chat_history.jsonl"))
		return findRecentMatching(hits, launchedAt, func(p string) bool {
			return grokHasUserMarker(p, marker)
		})

	case "agy":
		if marker == "" {
			return ""
		}
		// Match only conversations whose logs have USER_INPUT containing marker.
		// Prefer transcript_full.jsonl over transcript.jsonl.
		fullHits, _ := filepath.Glob(filepath.Join(home, ".gemini", "antigravity-cli", "brain", "*", ".system_generated", "logs", "transcript_full.jsonl"))
		shortHits, _ := filepath.Glob(filepath.Join(home, ".gemini", "antigravity-cli", "brain", "*", ".system_generated", "logs", "transcript.jsonl"))
		seenDir := make(map[string]bool)
		candidates := make([]string, 0, len(fullHits)+len(shortHits))
		for _, p := range fullHits {
			seenDir[filepath.Dir(p)] = true
			candidates = append(candidates, p)
		}
		for _, p := range shortHits {
			if !seenDir[filepath.Dir(p)] {
				candidates = append(candidates, p)
			}
		}
		return findRecentMatching(candidates, launchedAt, func(p string) bool {
			return agyHasUserMarker(p, marker)
		})

	default:
		return ""
	}
}

func findRecentMatching(paths []string, launchedAt time.Time, match func(string) bool) string {
	cutoff := launchedAt.Add(-3 * time.Second)
	type cand struct {
		path    string
		modTime time.Time
	}
	var recent []cand
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			continue
		}
		if !launchedAt.IsZero() && info.ModTime().Before(cutoff) {
			continue
		}
		recent = append(recent, cand{path: p, modTime: info.ModTime()})
	}
	sort.Slice(recent, func(i, j int) bool {
		return recent[i].modTime.After(recent[j].modTime)
	})
	for _, c := range recent {
		if match(c.path) {
			return c.path
		}
	}
	return ""
}

// EffectiveTranscriptPath resolves agy's transcript_full.jsonl when available.
func EffectiveTranscriptPath(kind, path string) string {
	if path == "" {
		return ""
	}
	if kind == "agy" {
		full := filepath.Join(filepath.Dir(path), "transcript_full.jsonl")
		if _, err := os.Stat(full); err == nil {
			return full
		}
	}
	return path
}

// FileSize returns the current byte size of the effective transcript file, or 0 if absent.
func FileSize(kind, path string) int64 {
	eff := EffectiveTranscriptPath(kind, path)
	if eff == "" {
		return 0
	}
	info, err := os.Stat(eff)
	if err != nil {
		return 0
	}
	return info.Size()
}

// LastAnswer reads the most recent final assistant answer in the transcript file.
func LastAnswer(kind, path string) string {
	if path == "" {
		return ""
	}
	switch kind {
	case "claude":
		return claudeTail(path, 0)
	case "codex":
		return codexTail(path, 0)
	case "kimi":
		text, _, _ := kimiTurnEnd(path, 0)
		return text
	case "grok":
		return grokTail(path, 0)
	case "agy":
		return agyTail(path, 0)
	default:
		return ""
	}
}

// AnswerAfter extracts the final answer written after `offset` (or differing from
// prevText when offset is 0). Returns (answer, found, newOffset).
func AnswerAfter(kind, path string, offset int64, prevText string) (string, bool, int64) {
	if path == "" {
		return "", false, offset
	}
	switch kind {
	case "kimi":
		text, ended, nextOff := kimiTurnEnd(path, offset)
		return text, ended, nextOff

	case "claude":
		if text := claudeTail(path, offset); text != "" {
			if offset > 0 || text != prevText {
				return text, true, FileSize(kind, path)
			}
		}
		return "", false, offset

	case "codex":
		if text := codexTail(path, offset); text != "" {
			if offset > 0 || text != prevText {
				return text, true, FileSize(kind, path)
			}
		}
		return "", false, offset

	case "grok":
		if text := grokTail(path, offset); text != "" {
			if offset > 0 || text != prevText {
				return text, true, FileSize(kind, path)
			}
		}
		return "", false, offset

	case "agy":
		eff := EffectiveTranscriptPath(kind, path)
		if text := agyTail(eff, offset); text != "" {
			if offset > 0 || text != prevText {
				return text, true, FileSize(kind, eff)
			}
		}
		return "", false, offset

	default:
		return "", false, offset
	}
}

// --- JSONL line reader (arbitrary line length, no 64KB Scanner cap) ---

func forEachJSONLLine(path string, offset int64, fn func(line []byte) bool) {
	forEachJSONLLineWithOffset(path, offset, func(line []byte, _ int64) bool {
		return fn(line)
	})
}

func forEachJSONLLineWithOffset(path string, offset int64, fn func(line []byte, endOffset int64) bool) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()

	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return
		}
	}
	pos := offset
	r := bufio.NewReaderSize(f, 64*1024)
	for {
		line, err := r.ReadBytes('\n')
		pos += int64(len(line))
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			if !fn(trimmed, pos) {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// FindMarkerOffset returns the byte offset immediately after the last user-input
// JSONL record containing marker in path. Reading answers starting from this offset
// guarantees only replies produced after the marked prompt are returned.
func FindMarkerOffset(kind, path, marker string) (int64, bool) {
	if path == "" || marker == "" {
		return 0, false
	}
	eff := EffectiveTranscriptPath(kind, path)
	markerBytes := []byte(marker)
	var lastEnd int64
	found := false

	forEachJSONLLineWithOffset(eff, 0, func(line []byte, endOffset int64) bool {
		if !bytes.Contains(line, markerBytes) {
			return true
		}
		if lineHasUserMarker(kind, line, marker) {
			lastEnd = endOffset
			found = true
		}
		return true
	})
	return lastEnd, found
}

func lineHasUserMarker(kind string, line []byte, marker string) bool {
	switch kind {
	case "claude":
		return claudeLineHasUserMarker(line, marker)
	case "codex":
		return codexLineHasUserMarker(line, marker)
	case "kimi":
		return kimiLineHasUserMarker(line, marker)
	case "grok":
		return grokLineHasUserMarker(line, marker)
	case "agy":
		return agyLineHasUserMarker(line, marker)
	default:
		return false
	}
}

// --- Marker matchers ---

func claudeLineHasUserMarker(line []byte, marker string) bool {
	var row struct {
		Type    string `json:"type"`
		Message struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &row) != nil || row.Type != "user" {
		return false
	}
	if row.Message.Role != "" && row.Message.Role != "user" {
		return false
	}
	return strings.Contains(extractTextContent(row.Message.Content), marker)
}

func claudeHasUserMarker(path, marker string) bool {
	markerBytes := []byte(marker)
	matched := false
	forEachJSONLLine(path, 0, func(line []byte) bool {
		if !bytes.Contains(line, markerBytes) {
			return true
		}
		if claudeLineHasUserMarker(line, marker) {
			matched = true
			return false
		}
		return true
	})
	return matched
}

func codexLineHasUserMarker(line []byte, marker string) bool {
	var row struct {
		Type    string `json:"type"`
		Payload struct {
			Type    string          `json:"type"`
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
			Message string          `json:"message"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &row) != nil {
		return false
	}
	if row.Type == "response_item" && row.Payload.Role == "user" {
		return strings.Contains(extractTextContent(row.Payload.Content), marker)
	}
	if row.Type == "event_msg" && row.Payload.Type == "user_message" {
		return strings.Contains(row.Payload.Message, marker)
	}
	return false
}

func codexHasUserMarker(path, marker string) bool {
	markerBytes := []byte(marker)
	matched := false
	forEachJSONLLine(path, 0, func(line []byte) bool {
		if !bytes.Contains(line, markerBytes) {
			return true
		}
		if codexLineHasUserMarker(line, marker) {
			matched = true
			return false
		}
		return true
	})
	return matched
}

func kimiLineHasUserMarker(line []byte, marker string) bool {
	var row struct {
		Type    string          `json:"type"`
		Input   json.RawMessage `json:"input"`
		Message struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &row) != nil {
		return false
	}
	if row.Type == "turn.prompt" && strings.Contains(extractTextContent(row.Input), marker) {
		return true
	}
	if row.Type == "context.append_message" && row.Message.Role == "user" {
		return strings.Contains(extractTextContent(row.Message.Content), marker)
	}
	return false
}

func kimiHasUserMarker(path, marker string) bool {
	markerBytes := []byte(marker)
	matched := false
	forEachJSONLLine(path, 0, func(line []byte) bool {
		if !bytes.Contains(line, markerBytes) {
			return true
		}
		if kimiLineHasUserMarker(line, marker) {
			matched = true
			return false
		}
		return true
	})
	return matched
}

func grokLineHasUserMarker(line []byte, marker string) bool {
	var row struct {
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(line, &row) != nil {
		return false
	}
	return row.Type == "user" && strings.Contains(extractTextContent(row.Content), marker)
}

func grokHasUserMarker(path, marker string) bool {
	markerBytes := []byte(marker)
	matched := false
	forEachJSONLLine(path, 0, func(line []byte) bool {
		if !bytes.Contains(line, markerBytes) {
			return true
		}
		if grokLineHasUserMarker(line, marker) {
			matched = true
			return false
		}
		return true
	})
	return matched
}

func agyLineHasUserMarker(line []byte, marker string) bool {
	var row struct {
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(line, &row) != nil {
		return false
	}
	// Only USER_INPUT matches; delegate conversations begin with SYSTEM_MESSAGE and have no USER_INPUT.
	return row.Type == "USER_INPUT" && strings.Contains(extractTextContent(row.Content), marker)
}

func agyHasUserMarker(path, marker string) bool {
	markerBytes := []byte(marker)
	matched := false
	forEachJSONLLine(path, 0, func(line []byte) bool {
		if !bytes.Contains(line, markerBytes) {
			return true
		}
		if agyLineHasUserMarker(line, marker) {
			matched = true
			return false
		}
		return true
	})
	return matched
}

// --- Answer parsers (exact ports of 1.x adapters.py) ---

func claudeTail(path string, offset int64) string {
	var last string
	forEachJSONLLine(path, offset, func(line []byte) bool {
		var row struct {
			Type    string `json:"type"`
			Message struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &row) != nil || row.Type != "assistant" {
			return true
		}
		var parts []string
		for _, p := range row.Message.Content {
			if p.Type == "text" && p.Text != "" {
				parts = append(parts, p.Text)
			}
		}
		if len(parts) > 0 {
			last = strings.Join(parts, "")
		}
		return true
	})
	return last
}

func codexTail(path string, offset int64) string {
	var last string
	needle := []byte(`"task_complete"`)
	forEachJSONLLine(path, offset, func(line []byte) bool {
		if !bytes.Contains(line, needle) {
			return true
		}
		var row struct {
			Payload struct {
				Type             string `json:"type"`
				LastAgentMessage string `json:"last_agent_message"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &row) != nil {
			return true
		}
		if row.Payload.Type == "task_complete" && row.Payload.LastAgentMessage != "" {
			last = row.Payload.LastAgentMessage
		}
		return true
	})
	return last
}

func kimiTurnEnd(path string, offset int64) (final string, ended bool, newOffset int64) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, offset
	}
	defer func() { _ = f.Close() }()

	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return "", false, offset
		}
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return "", false, offset
	}
	end := bytes.LastIndexByte(data, '\n')
	if end < 0 {
		return "", false, offset
	}

	type stepKey struct {
		turnID string
		step   string
	}
	texts := make(map[stepKey][]string)

	for _, raw := range bytes.Split(data[:end+1], []byte{'\n'}) {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 {
			continue
		}
		var row struct {
			Type  string `json:"type"`
			Event struct {
				Type         string          `json:"type"`
				TurnID       json.RawMessage `json:"turnId"`
				Step         json.RawMessage `json:"step"`
				FinishReason string          `json:"finishReason"`
				Part         struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"part"`
			} `json:"event"`
		}
		if json.Unmarshal(raw, &row) != nil || row.Type != "context.append_loop_event" {
			continue
		}
		key := stepKey{turnID: string(row.Event.TurnID), step: string(row.Event.Step)}
		switch row.Event.Type {
		case "content.part":
			if row.Event.Part.Type == "text" {
				texts[key] = append(texts[key], row.Event.Part.Text)
			}
		case "step.end":
			if row.Event.FinishReason == "end_turn" {
				final = strings.Join(texts[key], "")
				ended = true
			}
		}
	}
	return final, ended, offset + int64(end+1)
}

func grokTail(path string, offset int64) string {
	var last string
	forEachJSONLLine(path, offset, func(line []byte) bool {
		var row struct {
			Type    string          `json:"type"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(line, &row) != nil || row.Type != "assistant" {
			return true
		}
		if text := extractTextContent(row.Content); strings.TrimSpace(text) != "" {
			last = text
		}
		return true
	})
	return last
}

func agyTail(path string, offset int64) string {
	eff := EffectiveTranscriptPath("agy", path)
	var last string
	forEachJSONLLine(eff, offset, func(line []byte) bool {
		var row struct {
			Type    string          `json:"type"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(line, &row) != nil {
			return true
		}
		switch row.Type {
		case "USER_INPUT":
			last = ""
		case "PLANNER_RESPONSE":
			var s string
			if json.Unmarshal(row.Content, &s) == nil && strings.TrimSpace(s) != "" {
				last = s
			}
		}
		return true
	})
	return last
}

// extractTextContent decodes either a JSON string or an array of {type:"text"|"input_text", text:"..."} objects.
func extractTextContent(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var out []string
		for _, p := range parts {
			if p.Text != "" {
				out = append(out, p.Text)
			}
		}
		return strings.Join(out, "")
	}
	return string(raw)
}
