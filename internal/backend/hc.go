package backend

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// HC implements Backend using herdr-core's `hc` CLI.
type HC struct {
	// Bin optionally pins the hc executable path. When empty, FindHC resolves it.
	Bin string
}

// NewHC returns an HC backend that locates hc via PATH or ~/.local/bin/hc.
func NewHC() *HC {
	return &HC{}
}

// FindHC locates the hc executable on PATH, falling back to ~/.local/bin/hc.
func FindHC() (string, error) {
	if p, err := exec.LookPath("hc"); err == nil {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("hc not found on PATH and cannot resolve home directory: %w", err)
	}
	name := "hc"
	if runtime.GOOS == "windows" {
		name = "hc.exe"
	}
	candidate := filepath.Join(home, ".local", "bin", name)
	info, err := os.Stat(candidate)
	if err == nil && !info.IsDir() {
		return candidate, nil
	}
	return "", fmt.Errorf("hc executable not found on PATH or at %s", candidate)
}

func (h *HC) resolveBin() (string, error) {
	if h.Bin != "" {
		return h.Bin, nil
	}
	return FindHC()
}

type hcListOutput struct {
	Terminals []hcListItem `json:"terminals"`
}

type hcListItem struct {
	Address string `json:"address"`
	Agent   string `json:"agent"`
	Cwd     string `json:"cwd"`
	Name    string `json:"name"`
	Parent  string `json:"parent"`
	State   string `json:"state"`
	Status  string `json:"status"`
	Turn    int    `json:"turn"`
}

type hcGetOutput struct {
	Address    string            `json:"address"`
	Argv       []string          `json:"argv"`
	Cwd        string            `json:"cwd"`
	Foreground *hcForeground     `json:"foreground"`
	Labels     map[string]string `json:"labels"`
	Name       *string           `json:"name"`
	Parent     *string           `json:"parent"`
	Reported   bool              `json:"reported"`
	State      string            `json:"state"`
	Status     *hcStatus         `json:"status"`
	Title      string            `json:"title"`
	Turn       int               `json:"turn"`
}

type hcForeground struct {
	Argv []string `json:"argv"`
	Cwd  string   `json:"cwd"`
	Name string   `json:"name"`
}

type hcStatus struct {
	App   string `json:"app"`
	Msg   string `json:"msg"`
	State string `json:"state"`
}

type hcErrorEnvelope struct {
	Error struct {
		Kind    string `json:"kind"`
		Message string `json:"message"`
		Hint    string `json:"hint"`
	} `json:"error"`
}

// List returns all live hc terminals enriched with `hc get <address> --json`.
func (h *HC) List(ctx context.Context) ([]Terminal, error) {
	recs, err := h.ListDetailed(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Terminal, 0, len(recs))
	for _, r := range recs {
		out = append(out, r.ToTerminal())
	}
	return out, nil
}

// ListDetailed returns full TermRecords for all live hc terminals.
func (h *HC) ListDetailed(ctx context.Context) ([]TermRecord, error) {
	bin, err := h.resolveBin()
	if err != nil {
		return nil, err
	}

	rawList, err := runHC(ctx, bin, "ls", "--json")
	if err != nil {
		return nil, fmt.Errorf("hc ls --json: %w", err)
	}

	var lsOut hcListOutput
	if err := json.Unmarshal(rawList, &lsOut); err != nil {
		return nil, fmt.Errorf("parse hc ls --json: %w", err)
	}

	liveItems := make([]hcListItem, 0, len(lsOut.Terminals))
	for _, item := range lsOut.Terminals {
		if item.State != "" && item.State != "live" {
			continue
		}
		liveItems = append(liveItems, item)
	}
	if len(liveItems) == 0 {
		return []TermRecord{}, nil
	}

	type getResult struct {
		rec  TermRecord
		skip bool
		err  error
	}

	results := make([]getResult, len(liveItems))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup

	for i, item := range liveItems {
		wg.Add(1)
		go func(idx int, li hcListItem) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[idx] = getResult{err: ctx.Err()}
				return
			}

			rawGet, err := runHC(ctx, bin, "get", li.Address, "--json")
			if err != nil {
				if errors.Is(err, ErrNotFound) {
					results[idx] = getResult{skip: true}
					return
				}
				results[idx] = getResult{err: fmt.Errorf("hc get %s --json: %w", li.Address, err)}
				return
			}

			var g hcGetOutput
			if err := json.Unmarshal(rawGet, &g); err != nil {
				results[idx] = getResult{err: fmt.Errorf("parse hc get %s --json: %w", li.Address, err)}
				return
			}
			if g.State != "" && g.State != "live" {
				results[idx] = getResult{skip: true}
				return
			}

			results[idx] = getResult{rec: mapRecord(&li, g)}
		}(i, item)
	}
	wg.Wait()

	out := make([]TermRecord, 0, len(liveItems))
	for _, r := range results {
		if r.err != nil {
			return nil, r.err
		}
		if r.skip {
			continue
		}
		out = append(out, r.rec)
	}
	return out, nil
}

// Get fetches a single terminal's full record via `hc get <addr> --json`.
func (h *HC) Get(ctx context.Context, addr string) (*TermRecord, error) {
	bin, err := h.resolveBin()
	if err != nil {
		return nil, err
	}
	raw, err := runHC(ctx, bin, "get", addr, "--json")
	if err != nil {
		return nil, fmt.Errorf("hc get %s --json: %w", addr, err)
	}
	var g hcGetOutput
	if err := json.Unmarshal(raw, &g); err != nil {
		return nil, fmt.Errorf("parse hc get %s --json: %w", addr, err)
	}
	rec := mapRecord(nil, g)
	return &rec, nil
}

// SetLabels updates labels on addr using `hc label <addr> k=v...`. Empty values remove keys.
func (h *HC) SetLabels(ctx context.Context, addr string, labels map[string]string) error {
	if len(labels) == 0 {
		return nil
	}
	bin, err := h.resolveBin()
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	args := make([]string, 0, 3+len(keys))
	args = append(args, "label", "--json", "--", addr)
	for _, k := range keys {
		args = append(args, k+"="+labels[k])
	}
	if _, err := runHC(ctx, bin, args...); err != nil {
		return fmt.Errorf("hc label %s: %w", addr, err)
	}
	return nil
}

// Send delivers text to addr using `hc send [--if <ifStatus>] -- <addr> <text>`.
func (h *HC) Send(ctx context.Context, addr string, text string, ifStatus string) error {
	bin, err := h.resolveBin()
	if err != nil {
		return err
	}
	args := []string{"send", "--json"}
	if ifStatus != "" {
		args = append(args, "--if", ifStatus)
	}
	args = append(args, "--", addr, text)
	if _, err := runHC(ctx, bin, args...); err != nil {
		return fmt.Errorf("hc send %s: %w", addr, err)
	}
	return nil
}

// SendForce delivers text to addr with `--force` (used for answering blocked dialogs).
func (h *HC) SendForce(ctx context.Context, addr string, text string) error {
	bin, err := h.resolveBin()
	if err != nil {
		return err
	}
	args := []string{"send", "--json", "--force", "--", addr, text}
	if _, err := runHC(ctx, bin, args...); err != nil {
		return fmt.Errorf("hc send --force %s: %w", addr, err)
	}
	return nil
}

// Run starts a new background terminal via `hc run --bg ...`.
func (h *HC) Run(ctx context.Context, opts RunOptions) (*TermRecord, error) {
	bin, err := h.resolveBin()
	if err != nil {
		return nil, err
	}
	args := []string{"run", "--json", "--bg"}
	if opts.NoNotify {
		args = append(args, "--no-notify")
	}
	if opts.Keep {
		args = append(args, "--keep")
	}
	if opts.Parent != "" {
		args = append(args, "--parent", opts.Parent)
	} else {
		args = append(args, "--no-parent")
	}
	if opts.Name != "" {
		args = append(args, "--name", opts.Name)
	}
	if opts.Cwd != "" {
		args = append(args, "--cwd", opts.Cwd)
	}
	if len(opts.Labels) > 0 {
		keys := make([]string, 0, len(opts.Labels))
		for k := range opts.Labels {
			if opts.Labels[k] != "" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			args = append(args, "--label", k+"="+opts.Labels[k])
		}
	}

	argv := opts.Argv
	if len(opts.Env) > 0 && runtime.GOOS != "windows" {
		envKeys := make([]string, 0, len(opts.Env))
		for k := range opts.Env {
			envKeys = append(envKeys, k)
		}
		sort.Strings(envKeys)
		wrapped := make([]string, 0, 1+len(envKeys)+len(argv))
		wrapped = append(wrapped, "env")
		for _, k := range envKeys {
			wrapped = append(wrapped, k+"="+opts.Env[k])
		}
		wrapped = append(wrapped, argv...)
		argv = wrapped
	}

	args = append(args, "--")
	args = append(args, argv...)

	raw, err := runHC(ctx, bin, args...)
	if err != nil {
		return nil, fmt.Errorf("hc run: %w", err)
	}
	var out struct {
		Address string `json:"address"`
		Name    string `json:"name"`
		Parent  string `json:"parent"`
		Cwd     string `json:"cwd"`
		State   string `json:"state"`
		Turn    int    `json:"turn"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parse hc run --json: %w", err)
	}
	return &TermRecord{
		Backend:    KindHC,
		Address:    out.Address,
		RawAddress: out.Address,
		Name:       out.Name,
		Parent:     out.Parent,
		Cwd:        out.Cwd,
		State:      out.State,
		Turn:       out.Turn,
		Labels:     maps.Clone(opts.Labels),
	}, nil
}

// Read returns the terminal's visible screen plus `lines` of history (`--lines 0` = screen only).
func (h *HC) Read(ctx context.Context, addr string, lines int) (string, error) {
	bin, err := h.resolveBin()
	if err != nil {
		return "", err
	}
	if lines < 0 {
		lines = 0
	}
	raw, err := runHC(ctx, bin, "read", "--lines", strconv.Itoa(lines), "--", addr)
	if err != nil {
		return "", fmt.Errorf("hc read %s: %w", addr, err)
	}
	return strings.ReplaceAll(string(raw), "\r\n", "\n"), nil
}

// ReadANSI returns the visible screen for hc (plain text; hc handles input-box safety natively).
func (h *HC) ReadANSI(ctx context.Context, addr string) (string, error) {
	return h.Read(ctx, addr, 0)
}

// Keys presses named keys in addr via `hc keys -- <addr> <keys...>`.
func (h *HC) Keys(ctx context.Context, addr string, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	bin, err := h.resolveBin()
	if err != nil {
		return err
	}
	args := make([]string, 0, 3+len(keys))
	args = append(args, "keys", "--json", "--", addr)
	args = append(args, keys...)
	if _, err := runHC(ctx, bin, args...); err != nil {
		return fmt.Errorf("hc keys %s: %w", addr, err)
	}
	return nil
}

// Interrupt sends the stop key via `hc interrupt`.
func (h *HC) Interrupt(ctx context.Context, addr string) error {
	bin, err := h.resolveBin()
	if err != nil {
		return err
	}
	if _, err := runHC(ctx, bin, "interrupt", "--json", "--", addr); err != nil {
		return fmt.Errorf("hc interrupt %s: %w", addr, err)
	}
	return nil
}

// Kill ends the terminal's program via `hc kill`.
func (h *HC) Kill(ctx context.Context, addr string) error {
	bin, err := h.resolveBin()
	if err != nil {
		return err
	}
	if _, err := runHC(ctx, bin, "kill", "--json", "--", addr); err != nil {
		return fmt.Errorf("hc kill %s: %w", addr, err)
	}
	return nil
}

// Remove deletes a finished terminal via `hc rm`.
func (h *HC) Remove(ctx context.Context, addr string) error {
	bin, err := h.resolveBin()
	if err != nil {
		return err
	}
	if _, err := runHC(ctx, bin, "rm", "--json", "--", addr); err != nil {
		return fmt.Errorf("hc rm %s: %w", addr, err)
	}
	return nil
}

// WatchEvents follows `hc events --json` until ctx is cancelled or the stream ends.
func (h *HC) WatchEvents(ctx context.Context, onEvent func(Event)) error {
	bin, err := h.resolveBin()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, bin, "events", "--json")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start hc events: %w", err)
	}

	reader := bufio.NewReader(stdout)
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			if ev, ok := parseEventLine(line); ok {
				onEvent(ev)
			}
		}
		if readErr != nil {
			waitErr := cmd.Wait()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(readErr, io.EOF) && waitErr == nil {
				return io.EOF
			}
			msg := strings.TrimSpace(stderr.String())
			if msg != "" {
				return fmt.Errorf("hc events ended: %v (%s)", waitErr, msg)
			}
			if waitErr != nil {
				return fmt.Errorf("hc events ended: %w", waitErr)
			}
			return readErr
		}
	}
}

func parseEventLine(line []byte) (Event, bool) {
	var raw struct {
		Method    string          `json:"method"`
		Params    json.RawMessage `json:"params"`
		Terminals []hcGetOutput   `json:"terminals"`
	}
	if err := json.Unmarshal(line, &raw); err != nil {
		return Event{}, false
	}

	if raw.Method == "" && raw.Terminals != nil {
		recs := make([]TermRecord, 0, len(raw.Terminals))
		for _, t := range raw.Terminals {
			recs = append(recs, mapRecord(nil, t))
		}
		return Event{
			Kind:     EventSnapshot,
			Snapshot: recs,
		}, true
	}

	if raw.Method != "event" || len(raw.Params) == 0 {
		return Event{}, false
	}

	var params struct {
		Terminal string          `json:"terminal"`
		Type     string          `json:"type"`
		Data     json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw.Params, &params); err != nil || params.Terminal == "" {
		return Event{}, false
	}

	switch params.Type {
	case "created":
		var g hcGetOutput
		if err := json.Unmarshal(params.Data, &g); err != nil {
			return Event{}, false
		}
		rec := mapRecord(nil, g)
		return Event{Kind: EventCreated, Terminal: params.Terminal, Record: &rec}, true

	case "foreground":
		var fg hcForeground
		if err := json.Unmarshal(params.Data, &fg); err != nil {
			return Event{}, false
		}
		return Event{
			Kind:     EventForeground,
			Terminal: params.Terminal,
			FgCwd:    fg.Cwd,
			FgName:   fg.Name,
			FgArgv:   fg.Argv,
		}, true

	case "status":
		var st struct {
			Reported bool      `json:"reported"`
			Status   *hcStatus `json:"status"`
		}
		if err := json.Unmarshal(params.Data, &st); err != nil {
			return Event{}, false
		}
		ev := Event{
			Kind:     EventStatus,
			Terminal: params.Terminal,
			Reported: st.Reported,
		}
		if st.Status != nil {
			ev.HasStatus = true
			ev.StatusApp = st.Status.App
			ev.StatusState = st.Status.State
			ev.StatusMsg = st.Status.Msg
		}
		return ev, true

	case "labels":
		var lb struct {
			Labels map[string]string `json:"labels"`
		}
		if err := json.Unmarshal(params.Data, &lb); err != nil {
			return Event{}, false
		}
		return Event{
			Kind:     EventLabels,
			Terminal: params.Terminal,
			Labels:   lb.Labels,
		}, true

	case "title":
		var ti struct {
			Title string `json:"title"`
		}
		if err := json.Unmarshal(params.Data, &ti); err != nil {
			return Event{}, false
		}
		return Event{
			Kind:     EventTitle,
			Terminal: params.Terminal,
			Title:    ti.Title,
		}, true

	case "finished":
		return Event{Kind: EventFinished, Terminal: params.Terminal}, true

	case "removed":
		return Event{Kind: EventRemoved, Terminal: params.Terminal}, true

	default:
		return Event{}, false
	}
}

func mapRecord(li *hcListItem, g hcGetOutput) TermRecord {
	rec := TermRecord{
		Backend:    KindHC,
		Address:    g.Address,
		RawAddress: g.Address,
		State:      g.State,
		Cwd:        g.Cwd,
		Argv:       g.Argv,
		Reported:   g.Reported,
		Title:      g.Title,
		Turn:       g.Turn,
		Labels:     maps.Clone(g.Labels),
	}
	if rec.Labels == nil {
		rec.Labels = make(map[string]string)
	}
	if g.Name != nil {
		rec.Name = *g.Name
	}
	if g.Parent != nil {
		rec.Parent = *g.Parent
	}
	if g.Foreground != nil {
		rec.ForegroundCwd = g.Foreground.Cwd
		rec.ForegroundName = g.Foreground.Name
		rec.ForegroundArgv = g.Foreground.Argv
	}
	if g.Status != nil {
		rec.HasStatus = true
		rec.StatusApp = g.Status.App
		rec.StatusState = g.Status.State
		rec.StatusMsg = g.Status.Msg
	}

	if li != nil {
		if rec.Address == "" {
			rec.Address = li.Address
			rec.RawAddress = li.Address
		}
		if rec.Name == "" {
			rec.Name = li.Name
		}
		if rec.Parent == "" {
			rec.Parent = li.Parent
		}
		if rec.Cwd == "" {
			rec.Cwd = li.Cwd
		}
		if rec.StatusState == "" {
			rec.StatusState = li.Status
		}
		rec.AgentHint = li.Agent
	}
	return rec
}

func runHC(ctx context.Context, bin string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, classifyHCError(err, stderr.Bytes())
	}
	return stdout.Bytes(), nil
}

func classifyHCError(err error, stderr []byte) error {
	var kind, msg string
	trimmed := bytes.TrimSpace(stderr)
	if len(trimmed) > 0 {
		var env hcErrorEnvelope
		if json.Unmarshal(trimmed, &env) == nil && env.Error.Kind != "" {
			kind = env.Error.Kind
			msg = env.Error.Message
		} else {
			msg = string(trimmed)
		}
	}

	var exitCode int
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		exitCode = exitErr.ExitCode()
	}

	var sentinel error
	switch {
	case kind == "not_found" || exitCode == 3:
		sentinel = ErrNotFound
	case kind == "blocked" || exitCode == 9:
		sentinel = ErrBlocked
	case kind == "status_mismatch" || exitCode == 10:
		sentinel = ErrStatusMismatch
	case kind == "finished" || exitCode == 11:
		sentinel = ErrFinished
	}

	if sentinel != nil {
		if msg != "" {
			return fmt.Errorf("%w: %s", sentinel, msg)
		}
		return sentinel
	}
	if msg != "" {
		return fmt.Errorf("%w: %s", err, msg)
	}
	return err
}
