package backend

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Multi routes Backend operations across hc (herdr-app) and zero or more herdr (0.9.5)
// sessions, presenting a single unified agent/terminal space.
type Multi struct {
	hc       *HC
	herdrBin string

	mu       sync.RWMutex
	sessions map[string]*Herdr

	watchMu      sync.Mutex
	watchCtx     context.Context
	watchHandler func(Event)
	watching     map[string]bool
}

// NewMulti constructs a multi-backend router detecting hc and herdr on this machine.
func NewMulti() *Multi {
	var hc *HC
	if bin, err := FindHC(); err == nil {
		hc = &HC{Bin: bin}
	}
	herdrBin, _ := FindHerdr()
	return &Multi{
		hc:       hc,
		herdrBin: herdrBin,
		sessions: make(map[string]*Herdr),
		watching: make(map[string]bool),
	}
}

// HasHC reports whether the hc executable was found.
func (m *Multi) HasHC() bool { return m.hc != nil }

// HasHerdr reports whether the herdr executable was found.
func (m *Multi) HasHerdr() bool { return m.herdrBin != "" }

// DefaultBackend returns "hc" when hc is available, else "herdr" when herdr is available.
func (m *Multi) DefaultBackend() string {
	if m.hc != nil {
		return KindHC
	}
	if m.herdrBin != "" {
		return KindHerdr
	}
	return KindHC
}

// EnsureHerdrSession registers a herdr session and starts polling it if WatchEvents is active.
// Returns true if the session is newly registered.
func (m *Multi) EnsureHerdrSession(session string) bool {
	session = strings.TrimSpace(session)
	if session == "" || m.herdrBin == "" {
		return false
	}

	m.mu.Lock()
	h, exists := m.sessions[session]
	if !exists {
		h = &Herdr{Bin: m.herdrBin, Session: session}
		m.sessions[session] = h
	}
	m.mu.Unlock()

	m.startHerdrWatcherIfRunning(session, h)
	return !exists
}

// HerdrSessions returns the sorted list of known herdr session names.
func (m *Multi) HerdrSessions() []string {
	m.mu.RLock()
	out := make([]string, 0, len(m.sessions))
	for s := range m.sessions {
		out = append(out, s)
	}
	m.mu.RUnlock()
	sort.Strings(out)
	return out
}

func (m *Multi) herdrFor(session string) (*Herdr, error) {
	if m.herdrBin == "" {
		return nil, errors.New("herdr executable not found")
	}
	if strings.TrimSpace(session) == "" {
		session = "default"
	}
	m.EnsureHerdrSession(session)
	m.mu.RLock()
	h := m.sessions[session]
	m.mu.RUnlock()
	return h, nil
}

func (m *Multi) routeAddr(addr string) (Backend, error) {
	if sess, _, ok := ParseHerdrAddr(addr); ok {
		return m.herdrFor(sess)
	}
	if m.hc == nil {
		return nil, errors.New("hc executable not found")
	}
	return m.hc, nil
}

// List returns concise Terminal summaries from hc and all registered herdr sessions.
func (m *Multi) List(ctx context.Context) ([]Terminal, error) {
	recs, err := m.ListDetailed(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Terminal, 0, len(recs))
	for _, r := range recs {
		out = append(out, r.ToTerminal())
	}
	return out, nil
}

// ListDetailed aggregates live records from hc and every registered herdr session.
func (m *Multi) ListDetailed(ctx context.Context) ([]TermRecord, error) {
	var (
		all     []TermRecord
		lastErr error
		anyOK   bool
	)

	if m.hc != nil {
		recs, err := m.hc.ListDetailed(ctx)
		if err == nil {
			all = append(all, recs...)
			anyOK = true
		} else {
			lastErr = err
		}
	}

	m.mu.RLock()
	sessNames := make([]string, 0, len(m.sessions))
	for s := range m.sessions {
		sessNames = append(sessNames, s)
	}
	sort.Strings(sessNames)
	herdrs := make([]*Herdr, 0, len(sessNames))
	for _, s := range sessNames {
		herdrs = append(herdrs, m.sessions[s])
	}
	m.mu.RUnlock()

	for _, h := range herdrs {
		recs, err := h.ListDetailed(ctx)
		if err == nil {
			all = append(all, recs...)
			anyOK = true
		} else {
			lastErr = err
		}
	}

	if !anyOK && lastErr != nil {
		return nil, lastErr
	}
	if all == nil {
		all = []TermRecord{}
	}
	return all, nil
}

func (m *Multi) Get(ctx context.Context, addr string) (*TermRecord, error) {
	b, err := m.routeAddr(addr)
	if err != nil {
		return nil, err
	}
	return b.Get(ctx, addr)
}

func (m *Multi) SetLabels(ctx context.Context, addr string, labels map[string]string) error {
	b, err := m.routeAddr(addr)
	if err != nil {
		return err
	}
	return b.SetLabels(ctx, addr, labels)
}

func (m *Multi) Send(ctx context.Context, addr string, text string, ifStatus string) error {
	b, err := m.routeAddr(addr)
	if err != nil {
		return err
	}
	return b.Send(ctx, addr, text, ifStatus)
}

func (m *Multi) SendForce(ctx context.Context, addr string, text string) error {
	b, err := m.routeAddr(addr)
	if err != nil {
		return err
	}
	return b.SendForce(ctx, addr, text)
}

func (m *Multi) Run(ctx context.Context, opts RunOptions) (*TermRecord, error) {
	kind := opts.Backend
	if kind == "" {
		kind = m.DefaultBackend()
	}
	if kind == KindHerdr {
		h, err := m.herdrFor(opts.Session)
		if err != nil {
			return nil, err
		}
		return h.Run(ctx, opts)
	}
	if m.hc == nil {
		return nil, fmt.Errorf("hc executable not found (cannot run on backend %q)", kind)
	}
	return m.hc.Run(ctx, opts)
}

func (m *Multi) Read(ctx context.Context, addr string, lines int) (string, error) {
	b, err := m.routeAddr(addr)
	if err != nil {
		return "", err
	}
	return b.Read(ctx, addr, lines)
}

func (m *Multi) ReadANSI(ctx context.Context, addr string) (string, error) {
	b, err := m.routeAddr(addr)
	if err != nil {
		return "", err
	}
	return b.ReadANSI(ctx, addr)
}

func (m *Multi) Keys(ctx context.Context, addr string, keys ...string) error {
	b, err := m.routeAddr(addr)
	if err != nil {
		return err
	}
	return b.Keys(ctx, addr, keys...)
}

func (m *Multi) Interrupt(ctx context.Context, addr string) error {
	b, err := m.routeAddr(addr)
	if err != nil {
		return err
	}
	return b.Interrupt(ctx, addr)
}

func (m *Multi) Kill(ctx context.Context, addr string) error {
	b, err := m.routeAddr(addr)
	if err != nil {
		return err
	}
	return b.Kill(ctx, addr)
}

func (m *Multi) Remove(ctx context.Context, addr string) error {
	b, err := m.routeAddr(addr)
	if err != nil {
		return err
	}
	return b.Remove(ctx, addr)
}

// WatchEvents streams hc events (if hc is available) and concurrently polls every
// registered herdr session (plus any sessions learned dynamically while running).
func (m *Multi) WatchEvents(ctx context.Context, onEvent func(Event)) error {
	m.watchMu.Lock()
	m.watchCtx = ctx
	m.watchHandler = onEvent
	m.watching = make(map[string]bool)
	m.watchMu.Unlock()

	// Launch pollers for any already-registered herdr sessions.
	m.mu.RLock()
	for sess, h := range m.sessions {
		m.startHerdrWatcherIfRunning(sess, h)
	}
	m.mu.RUnlock()

	if m.hc == nil {
		<-ctx.Done()
		return ctx.Err()
	}

	// Keep hc events loop running; reconnect cleanly on disconnect.
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := m.hc.WatchEvents(ctx, func(ev Event) {
			ev.Backend = KindHC
			onEvent(ev)
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		_ = err
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(1 * time.Second):
		}
	}
}

func (m *Multi) startHerdrWatcherIfRunning(session string, h *Herdr) {
	m.watchMu.Lock()
	if m.watchCtx == nil || m.watchHandler == nil || m.watching[session] {
		m.watchMu.Unlock()
		return
	}
	m.watching[session] = true
	ctx := m.watchCtx
	handler := m.watchHandler
	m.watchMu.Unlock()

	go func() {
		_ = h.WatchEvents(ctx, handler)
		m.watchMu.Lock()
		delete(m.watching, session)
		m.watchMu.Unlock()
	}()
}
