package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// HC implements Backend using herdr-core's `hc` CLI (read-only in M1).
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
	Address    string        `json:"address"`
	Cwd        string        `json:"cwd"`
	Foreground *hcForeground `json:"foreground"`
	Name       *string       `json:"name"`
	Parent     *string       `json:"parent"`
	State      string        `json:"state"`
	Status     *hcStatus     `json:"status"`
	Title      string        `json:"title"`
	Turn       int           `json:"turn"`
}

type hcForeground struct {
	Cwd  string `json:"cwd"`
	Name string `json:"name"`
}

type hcStatus struct {
	App   string `json:"app"`
	Msg   string `json:"msg"`
	State string `json:"state"`
}

// List returns all live hc terminals enriched with `hc get <address> --json`.
func (h *HC) List(ctx context.Context) ([]Terminal, error) {
	bin := h.Bin
	if bin == "" {
		var err error
		bin, err = FindHC()
		if err != nil {
			return nil, err
		}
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
		return []Terminal{}, nil
	}

	type getResult struct {
		term Terminal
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
				var exitErr *exec.ExitError
				if errors.As(err, &exitErr) && exitErr.ExitCode() == 3 {
					// Terminal exited between ls and get (hc exit code 3 = not_found).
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

			results[idx] = getResult{term: mapTerminal(li, g)}
		}(i, item)
	}
	wg.Wait()

	out := make([]Terminal, 0, len(liveItems))
	for _, r := range results {
		if r.err != nil {
			return nil, r.err
		}
		if r.skip {
			continue
		}
		out = append(out, r.term)
	}
	return out, nil
}

func mapTerminal(li hcListItem, g hcGetOutput) Terminal {
	addr := g.Address
	if addr == "" {
		addr = li.Address
	}

	name := li.Name
	if g.Name != nil && *g.Name != "" {
		name = *g.Name
	}

	program := li.Agent
	if g.Status != nil && g.Status.App != "" {
		program = g.Status.App
	}

	folder := g.Cwd
	if g.Foreground != nil && g.Foreground.Cwd != "" {
		folder = g.Foreground.Cwd
	}
	if folder == "" {
		folder = li.Cwd
	}

	status := li.Status
	if g.Status != nil && g.Status.State != "" {
		status = g.Status.State
	}

	doing := ""
	if g.Status != nil {
		doing = g.Status.Msg
	}

	parent := li.Parent
	if g.Parent != nil && *g.Parent != "" {
		parent = *g.Parent
	}

	return Terminal{
		Address: addr,
		Name:    name,
		Program: program,
		Folder:  folder,
		Status:  status,
		Doing:   doing,
		Title:   g.Title,
		Parent:  parent,
		Turn:    g.Turn,
	}
}

func runHC(ctx context.Context, bin string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("%w: %s", err, msg)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}
