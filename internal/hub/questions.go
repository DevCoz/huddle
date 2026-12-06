package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/DevriesL/huddle/internal/ipc"
)

// QuestionRecord is persisted at <runtime>/questions/<id>.json.
type QuestionRecord struct {
	ID        string  `json:"id"`
	From      string  `json:"from"`
	Caller    string  `json:"caller,omitempty"`
	To        string  `json:"to"`
	Body      string  `json:"body"`
	AskedAt   float64 `json:"asked"`
	Reply     *string `json:"reply"`
	RepliedAt float64 `json:"replied,omitempty"`
}

type questionWaiter struct {
	ch chan string
}

// Tell queues a one-way message to args.To. Registered and unregistered callers are allowed.
func (h *Hub) Tell(ctx context.Context, from ipc.FromInfo, via string, args ipc.TellArgs) (*ipc.TellResult, error) {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}
	target, err := h.resolveMainInScope(args.To, h.callerScope(from))
	if err != nil {
		return nil, err
	}
	caller := h.resolveCaller(from)
	if caller != nil && caller.Tier == "sub" {
		return nil, refused("subagents cannot message other agents")
	}
	if caller != nil && caller.ID == target.ID {
		return nil, refused("that is you")
	}

	msg := FormatTell(caller, via, args.Text)
	if err := h.Enqueue(target.ID, target.Terminal, msg); err != nil {
		return nil, err
	}
	return &ipc.TellResult{To: target.ID}, nil
}

// Ask queues a question to args.To and, unless NoWait is set, waits until the reply
// arrives, TimeoutSeconds elapses, or ctx is cancelled (caller disconnects).
func (h *Hub) Ask(ctx context.Context, from ipc.FromInfo, via string, args ipc.AskArgs) (*ipc.AskResult, error) {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}
	target, err := h.resolveMainInScope(args.To, h.callerScope(from))
	if err != nil {
		return nil, err
	}
	caller := h.resolveCaller(from)
	if caller != nil && caller.Tier == "sub" {
		return nil, refused("subagents cannot message other agents")
	}
	if caller != nil && caller.ID == target.ID {
		return nil, refused("that is you")
	}

	fromID := ""
	if caller != nil {
		fromID = caller.ID
	}

	var qid string
	var waiter *questionWaiter

	h.qMu.Lock()
	qid = h.newQuestionIDLocked()
	q := QuestionRecord{
		ID:      qid,
		From:    fromID,
		To:      target.ID,
		Body:    args.Text,
		AskedAt: float64(time.Now().UnixNano()) / 1e9,
	}
	if err := h.saveQuestionLocked(q); err != nil {
		h.qMu.Unlock()
		return nil, err
	}
	if !args.NoWait {
		waiter = &questionWaiter{ch: make(chan string, 1)}
		h.waiters[qid] = waiter
	}
	h.qMu.Unlock()

	if waiter != nil {
		defer h.removeWaiter(qid, waiter)
	}

	msg := FormatAsk(qid, caller, via, args.Text)
	if err := h.Enqueue(target.ID, target.Terminal, msg); err != nil {
		return nil, err
	}

	if args.NoWait {
		return &ipc.AskResult{
			ID:     qid,
			To:     target.ID,
			Queued: true,
		}, nil
	}

	var timerC <-chan time.Time
	if args.TimeoutSeconds > 0 {
		t := time.NewTimer(time.Duration(args.TimeoutSeconds * float64(time.Second)))
		defer t.Stop()
		timerC = t.C
	}

	select {
	case reply := <-waiter.ch:
		return &ipc.AskResult{
			ID:    qid,
			To:    target.ID,
			Reply: reply,
		}, nil
	case <-timerC:
		return &ipc.AskResult{
			ID:       qid,
			To:       target.ID,
			TimedOut: true,
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-h.runCtx.Done():
		return nil, h.runCtx.Err()
	}
}

// Reply answers a pending question. Only the asked registered agent may reply, and only once.
func (h *Hub) Reply(ctx context.Context, from ipc.FromInfo, via string, args ipc.ReplyArgs) (*ipc.ReplyResult, error) {
	if err := h.SyncAndAdopt(ctx); err != nil {
		return nil, err
	}
	caller := h.resolveCaller(from)
	if caller == nil {
		return nil, refused("you are not a huddle agent (HC_TERMINAL_ID/HERDR_PANE_ID is unset or this terminal has no agent)")
	}

	qid := strings.TrimSpace(args.ID)
	if qid == "" || strings.ContainsAny(qid, `/\`) {
		return nil, refused("no question %q", args.ID)
	}

	var q QuestionRecord
	var deliveredToWaiter bool

	h.qMu.Lock()
	loaded, err := h.loadQuestionLocked(qid)
	if err != nil {
		h.qMu.Unlock()
		if os.IsNotExist(err) {
			return nil, refused("no question %q", qid)
		}
		return nil, err
	}
	q = loaded
	if q.To != caller.ID {
		h.qMu.Unlock()
		return nil, refused("that question was not addressed to you")
	}
	if q.Reply != nil {
		h.qMu.Unlock()
		return nil, refused("that question already has a reply")
	}
	replyCopy := args.Text
	q.Reply = &replyCopy
	q.RepliedAt = float64(time.Now().UnixNano()) / 1e9
	if err := h.saveQuestionLocked(q); err != nil {
		h.qMu.Unlock()
		return nil, err
	}

	if w, ok := h.waiters[qid]; ok {
		delete(h.waiters, qid)
		w.ch <- args.Text
		deliveredToWaiter = true
	}
	h.qMu.Unlock()

	if !deliveredToWaiter && q.From != "" {
		notice := FormatReplyNotice(q.ID, q.Body, *caller, via, args.Text)
		askerAddr := h.currentAddrForTarget(q.From, "")
		if err := h.Enqueue(q.From, askerAddr, notice); err != nil {
			return nil, err
		}
	}

	return &ipc.ReplyResult{
		ID:   q.ID,
		From: q.From,
	}, nil
}

func (h *Hub) removeWaiter(qid string, w *questionWaiter) {
	h.qMu.Lock()
	defer h.qMu.Unlock()
	if cur, ok := h.waiters[qid]; ok && cur == w {
		delete(h.waiters, qid)
	}
}

func (h *Hub) questionPath(qid string) string {
	return filepath.Join(h.questionsDir, qid+".json")
}

func (h *Hub) newQuestionIDLocked() string {
	for i := 0; i < 64; i++ {
		cand := "q-" + randomHex(2)
		if _, err := os.Stat(h.questionPath(cand)); os.IsNotExist(err) {
			return cand
		}
	}
	return fmt.Sprintf("q-%s", randomHex(4))
}

func (h *Hub) saveQuestionLocked(q QuestionRecord) error {
	if h.questionsDir == "" {
		return nil
	}
	return AtomicWriteJSON(h.questionPath(q.ID), q)
}

func (h *Hub) loadQuestionLocked(qid string) (QuestionRecord, error) {
	raw, err := os.ReadFile(h.questionPath(qid))
	if err != nil {
		return QuestionRecord{}, err
	}
	var q QuestionRecord
	if err := json.Unmarshal(raw, &q); err != nil {
		return QuestionRecord{}, err
	}
	return q, nil
}
