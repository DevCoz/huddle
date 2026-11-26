package hub

import (
	"fmt"
	"strings"

	"github.com/DevriesL/huddle/internal/ipc"
)

func viaLabel(via string) string {
	if via == ipc.ViaRelay {
		return "huddle's relay"
	}
	return "huddle's command line"
}

// FormatTell formats a one-way message per Milestone 2 section 4.
func FormatTell(sender *ipc.AgentRecord, via, body string) string {
	entry := viaLabel(via)
	var head string
	if sender == nil {
		head = fmt.Sprintf("[huddle] message through %s, sent from a terminal with no agent in it.", entry)
	} else {
		head = fmt.Sprintf(
			"[huddle] message from %s (%s, %s) through %s.",
			sender.ID,
			DisplayName(sender.Kind),
			ShortenHome(sender.Project),
			entry,
		)
	}
	return head + "\n\n" + body
}

// FormatAsk formats a question message per Milestone 2 section 4.
func FormatAsk(qid string, sender *ipc.AgentRecord, via, body string) string {
	entry := viaLabel(via)
	var firstLine string
	if sender == nil {
		firstLine = fmt.Sprintf("[huddle] question %s through %s, sent from a terminal with no agent in it.", qid, entry)
	} else {
		firstLine = fmt.Sprintf(
			"[huddle] question %s from %s (%s, %s) through %s.",
			qid,
			sender.ID,
			DisplayName(sender.Kind),
			ShortenHome(sender.Project),
			entry,
		)
	}
	replyLine := fmt.Sprintf("Reply with: huddle reply %s <<'EOF' … EOF", qid)
	return firstLine + "\n" + replyLine + "\n\n" + body
}

// FormatReplyNotice formats a reply delivered asynchronously as a message when the
// asker is no longer waiting (or used --no-wait).
func FormatReplyNotice(qid, questionBody string, responder ipc.AgentRecord, via, replyBody string) string {
	excerpt := collapseExcerpt(questionBody, 160)
	head := fmt.Sprintf(
		"[huddle] reply to your question %s (%q) from %s (%s, %s)",
		qid,
		excerpt,
		responder.ID,
		DisplayName(responder.Kind),
		ShortenHome(responder.Project),
	)
	if via == ipc.ViaRelay {
		head += " through huddle's relay."
	} else {
		head += "."
	}
	return head + "\n\n" + replyBody
}

func collapseExcerpt(s string, maxRunes int) string {
	collapsed := strings.Join(strings.Fields(s), " ")
	runes := []rune(collapsed)
	if len(runes) <= maxRunes {
		return collapsed
	}
	return string(runes[:maxRunes-3]) + "..."
}

// NormalizeCallerLabel returns "unknown" when no caller chain was resolved.
func NormalizeCallerLabel(label string) string {
	s := strings.TrimSpace(label)
	if s == "" {
		return "unknown"
	}
	return s
}

// MCPMessageMarker returns the unique marker substring embedded in MCP message headers.
func MCPMessageMarker(id string) string {
	return fmt.Sprintf("message %s through huddle's MCP entry.", id)
}

// FormatMCPMessage formats a command-layer message sent through huddle's MCP entry.
func FormatMCPMessage(id, callerLabel, body string) string {
	return fmt.Sprintf(
		"[huddle] message %s through huddle's MCP entry.\nCaller: %s.\n\n%s",
		id,
		NormalizeCallerLabel(callerLabel),
		body,
	)
}

// FormatMCPAsk formats a command-layer question sent through huddle's MCP entry.
func FormatMCPAsk(qid, callerLabel, body string) string {
	return fmt.Sprintf(
		"[huddle] question %s through huddle's MCP entry.\nCaller: %s.\nReply with: huddle reply %s <<'EOF' … EOF\n\n%s",
		qid,
		NormalizeCallerLabel(callerLabel),
		qid,
		body,
	)
}
