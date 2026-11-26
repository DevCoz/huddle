package hub

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/DevriesL/huddle/internal/adapters"
	"github.com/DevriesL/huddle/internal/backend"
)

// DeliveryItem is a single persisted outbound message waiting for its target to be free.
type DeliveryItem struct {
	ID         string    `json:"id"`
	TargetID   string    `json:"target_id"`
	TargetAddr string    `json:"target_addr"`
	Text       string    `json:"text"`
	OpID       string    `json:"op_id,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

type targetQueue struct {
	items   []DeliveryItem
	wake    chan struct{}
	running bool
}

func (h *Hub) loadAndStartDeliveries() {
	if h.deliveriesPath == "" {
		return
	}
	raw, err := os.ReadFile(h.deliveriesPath)
	if err != nil {
		return
	}
	var items []DeliveryItem
	if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 {
		return
	}

	h.qMu.Lock()
	for _, it := range items {
		tq := h.ensureQueueLocked(it.TargetID)
		tq.items = append(tq.items, it)
	}
	for targetID, tq := range h.queues {
		if len(tq.items) > 0 && !tq.running {
			tq.running = true
			go h.runTargetWorker(targetID, tq)
		}
	}
	h.qMu.Unlock()
	h.logf("resumed %d persisted pending delivery item(s)", len(items))
}

func (h *Hub) ensureQueueLocked(targetID string) *targetQueue {
	tq, ok := h.queues[targetID]
	if !ok {
		tq = &targetQueue{
			wake: make(chan struct{}, 1),
		}
		h.queues[targetID] = tq
	}
	return tq
}

func (h *Hub) persistDeliveriesLocked() error {
	if h.deliveriesPath == "" {
		return nil
	}
	all := make([]DeliveryItem, 0)
	for _, tq := range h.queues {
		all = append(all, tq.items...)
	}
	return AtomicWriteJSON(h.deliveriesPath, all)
}

// Enqueue appends a message to targetID's persistent FIFO delivery queue.
func (h *Hub) Enqueue(targetID, targetAddr, text string) error {
	return h.EnqueueWithOp(targetID, targetAddr, text, "")
}

// EnqueueWithOp appends a message to targetID's persistent FIFO delivery queue
// and links it to an MCP OpRecord so delivery triggers turn following.
func (h *Hub) EnqueueWithOp(targetID, targetAddr, text, opID string) error {
	item := DeliveryItem{
		ID:         "d-" + randomHex(6),
		TargetID:   targetID,
		TargetAddr: targetAddr,
		Text:       text,
		OpID:       opID,
		CreatedAt:  time.Now(),
	}

	h.qMu.Lock()
	tq := h.ensureQueueLocked(targetID)
	tq.items = append(tq.items, item)
	err := h.persistDeliveriesLocked()
	if err != nil {
		// Roll back on persistence failure.
		tq.items = tq.items[:len(tq.items)-1]
		h.qMu.Unlock()
		return err
	}
	if !tq.running {
		tq.running = true
		go h.runTargetWorker(targetID, tq)
	} else {
		signalWake(tq.wake)
	}
	h.qMu.Unlock()
	return nil
}

func (h *Hub) wakeTerminal(addr string) {
	// Resolve any agent ID mapped to addr.
	var matchedID string
	h.mu.RLock()
	if rec, ok := h.terms[addr]; ok {
		matchedID = rec.Labels[LabelID]
	}
	h.mu.RUnlock()

	h.qMu.Lock()
	defer h.qMu.Unlock()
	for targetID, tq := range h.queues {
		if targetID == matchedID {
			signalWake(tq.wake)
			continue
		}
		if len(tq.items) > 0 && tq.items[0].TargetAddr == addr {
			signalWake(tq.wake)
		}
	}
}

func (h *Hub) wakeAllDeliveries() {
	h.qMu.Lock()
	defer h.qMu.Unlock()
	for _, tq := range h.queues {
		signalWake(tq.wake)
	}
}

func signalWake(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (h *Hub) runTargetWorker(targetID string, tq *targetQueue) {
	for {
		h.qMu.Lock()
		if len(tq.items) == 0 {
			tq.running = false
			h.qMu.Unlock()
			return
		}
		item := tq.items[0]
		h.qMu.Unlock()

		if h.runCtx.Err() != nil {
			h.qMu.Lock()
			tq.running = false
			h.qMu.Unlock()
			return
		}

		outcome := h.deliverOne(item, tq.wake)
		if outcome == deliveryInterrupted {
			// Daemon shutting down; keep item persisted for next restart.
			h.qMu.Lock()
			tq.running = false
			h.qMu.Unlock()
			return
		}

		h.qMu.Lock()
		if len(tq.items) > 0 && tq.items[0].ID == item.ID {
			tq.items = tq.items[1:]
			if err := h.persistDeliveriesLocked(); err != nil {
				h.logf("persist deliveries after %s failed: %v", item.ID, err)
			}
		}
		more := len(tq.items) > 0
		h.qMu.Unlock()

		if outcome == deliverySent && more {
			// Give the CLI a brief moment to enter working state before checking the next queued item.
			select {
			case <-h.runCtx.Done():
				h.qMu.Lock()
				tq.running = false
				h.qMu.Unlock()
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
	}
}

type deliveryOutcome int

const (
	deliverySent deliveryOutcome = iota
	deliveryDropped
	deliveryInterrupted
)

func (h *Hub) deliverOne(item DeliveryItem, wake <-chan struct{}) deliveryOutcome {
	for {
		if h.runCtx.Err() != nil {
			return deliveryInterrupted
		}

		addr := h.currentAddrForTarget(item.TargetID, item.TargetAddr)
		if addr == "" {
			h.logf("delivery dropped id=%s to=%s: target terminal unknown", item.ID, item.TargetID)
			if item.OpID != "" {
				h.onOpMessageDropped(item.OpID, "The CLI exited before the message was delivered.")
			}
			return deliveryDropped
		}

		getCtx, cancelGet := context.WithTimeout(h.runCtx, 10*time.Second)
		rec, err := h.backend.Get(getCtx, addr)
		cancelGet()
		if err != nil {
			if h.runCtx.Err() != nil {
				return deliveryInterrupted
			}
			if errors.Is(err, backend.ErrNotFound) || errors.Is(err, backend.ErrFinished) {
				h.logf("delivery dropped id=%s to=%s addr=%s: target is gone", item.ID, item.TargetID, addr)
				if item.OpID != "" {
					h.onOpMessageDropped(item.OpID, "The CLI exited before the message was delivered.")
				}
				return deliveryDropped
			}
			h.logf("delivery check failed id=%s to=%s addr=%s: %v", item.ID, item.TargetID, addr, err)
			if !waitOrWake(h.runCtx, wake, 1500*time.Millisecond) {
				return deliveryInterrupted
			}
			continue
		}

		if rec.State != "" && rec.State != "live" {
			h.logf("delivery dropped id=%s to=%s addr=%s: target finished", item.ID, item.TargetID, addr)
			if item.OpID != "" {
				h.onOpMessageDropped(item.OpID, "The CLI exited before the message was delivered.")
			}
			return deliveryDropped
		}

		// Never type into a blocked or busy agent; wait until status is idle, done, or error.
		if !rec.HasStatus || (rec.StatusState != "idle" && rec.StatusState != "done" && rec.StatusState != "error") {
			if !waitOrWake(h.runCtx, wake, 1*time.Second) {
				return deliveryInterrupted
			}
			continue
		}

		// On herdr, port 1.x wait_ready: for main agents, verify the input box is
		// visibly empty and not under an interactive dialog before typing.
		if rec.BackendKind() == backend.KindHerdr && rec.Labels[LabelTier] == "main" {
			readCtx, cancelRead := context.WithTimeout(h.runCtx, 5*time.Second)
			ansiScreen, readErr := h.backend.ReadANSI(readCtx, addr)
			cancelRead()
			if readErr == nil && !adapters.InputEmpty(ansiScreen) {
				if !waitOrWake(h.runCtx, wake, 2*time.Second) {
					return deliveryInterrupted
				}
				continue
			}
		}

		baseTurn := rec.Turn
		wasError := rec.StatusState == "error"

		// Use `hc send --if idle` when status is idle. When status is `done` or `error`,
		// `hc send --if idle` rejects with status_mismatch and hc has no `--if done`;
		// calling `hc send` without `--force` still waits for any unfinished draft and
		// refuses `blocked`.
		ifStatus := ""
		if rec.StatusState == "idle" {
			ifStatus = "idle"
		}
		sendCtx, cancelSend := context.WithTimeout(h.runCtx, 75*time.Second)
		err = h.backend.Send(sendCtx, addr, item.Text, ifStatus)
		cancelSend()
		if err == nil {
			h.logf("delivered id=%s to=%s addr=%s chars=%d", item.ID, item.TargetID, addr, len(item.Text))
			if item.OpID != "" {
				h.onOpMessageDelivered(item.OpID, addr, baseTurn, wasError)
			} else if rec.BackendKind() == backend.KindHerdr {
				// Port 1.x turns.type_in: confirm state_change_seq moved, else press Enter once.
				h.confirmHerdrPromptSubmitted(addr, baseTurn)
			}
			return deliverySent
		}
		if h.runCtx.Err() != nil {
			return deliveryInterrupted
		}
		if errors.Is(err, backend.ErrStatusMismatch) || errors.Is(err, backend.ErrBlocked) {
			if !waitOrWake(h.runCtx, wake, 1*time.Second) {
				return deliveryInterrupted
			}
			continue
		}
		if errors.Is(err, backend.ErrNotFound) || errors.Is(err, backend.ErrFinished) {
			h.logf("delivery dropped id=%s to=%s addr=%s: target exited during send", item.ID, item.TargetID, addr)
			if item.OpID != "" {
				h.onOpMessageDropped(item.OpID, "The CLI exited before the message was delivered.")
			}
			return deliveryDropped
		}

		h.logf("delivery send error id=%s to=%s addr=%s: %v (retrying)", item.ID, item.TargetID, addr, err)
		if !waitOrWake(h.runCtx, wake, 1500*time.Millisecond) {
			return deliveryInterrupted
		}
	}
}

func (h *Hub) currentAddrForTarget(targetID, fallbackAddr string) string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, rec := range h.terms {
		if rec.Labels[LabelID] == targetID {
			return rec.Address
		}
	}
	return fallbackAddr
}

func (h *Hub) confirmHerdrPromptSubmitted(addr string, baseSeq int) {
	check := func(wait time.Duration) bool {
		deadline := time.Now().Add(wait)
		for time.Now().Before(deadline) {
			if h.runCtx.Err() != nil {
				return true
			}
			getCtx, cancel := context.WithTimeout(h.runCtx, 5*time.Second)
			r, err := h.backend.Get(getCtx, addr)
			cancel()
			if err != nil {
				return true
			}
			if r.Turn > baseSeq || r.StatusState == "working" || r.StatusState == "blocked" {
				return true
			}
			if !sleepCtx(h.runCtx, 300*time.Millisecond) {
				return true
			}
		}
		return false
	}
	if check(15 * time.Second) {
		return
	}
	kCtx, cancelK := context.WithTimeout(h.runCtx, 5*time.Second)
	_ = h.backend.Keys(kCtx, addr, "enter")
	cancelK()
	_ = check(10 * time.Second)
}

func waitOrWake(ctx context.Context, wake <-chan struct{}, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-wake:
		return true
	case <-t.C:
		return true
	}
}
