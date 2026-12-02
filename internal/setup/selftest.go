package setup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/DevriesL/huddle/internal/backend"
	"github.com/DevriesL/huddle/internal/client"
	"github.com/DevriesL/huddle/internal/config"
	"github.com/DevriesL/huddle/internal/ipc"
)

var preferredSelftestProfile = map[string]string{
	"claude": "claude",
	"codex":  "codex",
	"kimi":   "kimi",
	"grok":   "grok",
	"agy":    "agy",
}

// SelftestOptions configures `huddle selftest`.
type SelftestOptions struct {
	Kinds   []string
	Backend string // "" = auto (hc if reachable, else herdr)
	Keep    bool
	Timeout time.Duration // per-CLI timeout (default 360s)
}

type selftestRow struct {
	Kind    string
	Profile string
	Passed  bool
	Skipped bool
	Took    time.Duration
	Detail  string
}

type selftestTarget struct {
	Kind    string
	Profile string
	Skip    bool
	FailMsg string
}

// planSelftest resolves which CLIs to test, skip, or fail given the loaded config,
// explicitly named CLI kinds (empty = all installed), and a CLI finder.
func planSelftest(cfg *config.Config, explicitKinds []string, findCLI func(string) string) ([]selftestTarget, int, string) {
	explicit := len(explicitKinds) > 0
	var wanted []string
	if !explicit {
		for _, k := range config.Kinds {
			if findCLI(k) != "" {
				wanted = append(wanted, k)
			}
		}
		if len(wanted) == 0 {
			return nil, 1, "huddle selftest: none of claude, codex, kimi, grok or agy is installed"
		}
	} else {
		for _, k := range explicitKinds {
			if !slices.Contains(config.Kinds, k) {
				return nil, 2, fmt.Sprintf("huddle selftest: unknown CLI %q; choose from %s", k, strings.Join(config.Kinds, ", "))
			}
			if findCLI(k) == "" {
				return nil, 1, fmt.Sprintf("huddle selftest: %s is not installed", k)
			}
			wanted = append(wanted, k)
		}
	}

	targets := make([]selftestTarget, 0, len(wanted))
	for _, k := range wanted {
		prof := findProfileForKind(cfg, k)
		if prof == "" {
			if !explicit {
				targets = append(targets, selftestTarget{Kind: k, Skip: true})
			} else {
				targets = append(targets, selftestTarget{Kind: k, FailMsg: "no profile in agents.toml"})
			}
			continue
		}
		targets = append(targets, selftestTarget{Kind: k, Profile: prof})
	}
	return targets, 0, ""
}

func findProfileForKind(cfg *config.Config, kind string) string {
	if pref := preferredSelftestProfile[kind]; pref != "" {
		if p, ok := cfg.Profiles[pref]; ok && p.Kind == kind {
			return pref
		}
	}
	for _, name := range cfg.ProfileOrder {
		if cfg.Profiles[name].Kind == kind {
			return name
		}
	}
	return ""
}

// RunSelftest exercises each installed CLI with a configured profile as a subagent
// of a throwaway main agent in a temporary project folder, verifies the final
// message, cleans up every resource, and prints a results table.
func RunSelftest(opts SelftestOptions, stdout, stderr io.Writer) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "huddle selftest: load agents.toml: %v\n", err)
		return 1
	}

	targets, errCode, errMsg := planSelftest(cfg, opts.Kinds, config.FindCLI)
	if errCode != 0 {
		fmt.Fprintln(stderr, errMsg)
		return errCode
	}

	rows := make([]selftestRow, len(targets))
	var toRun []int
	var runKinds, skipKinds []string
	for i, tgt := range targets {
		switch {
		case tgt.Skip:
			rows[i] = selftestRow{Kind: tgt.Kind, Skipped: true, Detail: "no profile in agents.toml"}
			skipKinds = append(skipKinds, tgt.Kind)
		case tgt.FailMsg != "":
			rows[i] = selftestRow{Kind: tgt.Kind, Passed: false, Detail: tgt.FailMsg}
		default:
			toRun = append(toRun, i)
			runKinds = append(runKinds, tgt.Kind)
		}
	}

	if len(toRun) > 0 {
		backendKind, err := chooseSelftestBackend(opts.Backend)
		if err != nil {
			fmt.Fprintf(stderr, "huddle selftest: %v\n", err)
			return 1
		}

		ctx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stopSig()

		ensureCtx, cancelEnsure := context.WithTimeout(ctx, 15*time.Second)
		err = client.EnsureDaemon(ensureCtx)
		cancelEnsure()
		if err != nil {
			fmt.Fprintf(stderr, "huddle selftest: daemon unavailable: %v\n", err)
			return 1
		}

		tmpDir, err := os.MkdirTemp("", "huddle-selftest-*")
		if err != nil {
			fmt.Fprintf(stderr, "huddle selftest: create temp dir: %v\n", err)
			return 1
		}
		if resolved, err := filepath.EvalSymlinks(tmpDir); err == nil {
			tmpDir = resolved
		}
		if !opts.Keep {
			defer os.RemoveAll(tmpDir)
		}
		_ = exec.Command("git", "init", "-q", tmpDir).Run()
		_ = os.WriteFile(filepath.Join(tmpDir, "README.md"), []byte("# huddle selftest\n"), 0o644)

		header := fmt.Sprintf("huddle selftest: backend=%s, dir=%s, CLIs=%s", backendKind, tmpDir, strings.Join(runKinds, ", "))
		if len(skipKinds) > 0 {
			header += fmt.Sprintf(" (skipped: %s)", strings.Join(skipKinds, ", "))
		}
		fmt.Fprintln(stdout, header)
		fmt.Fprintln(stdout, "Starting a throwaway main agent and running one subagent turn per CLI...")

		parentFrom, cleanupParent, err := startThrowawayParent(ctx, backendKind, tmpDir, opts.Keep)
		if err != nil {
			fmt.Fprintf(stderr, "huddle selftest: start throwaway parent: %v\n", err)
			return 1
		}
		defer cleanupParent()

		// Bound concurrency so we never exceed max_children in agents.toml.
		maxPar := cfg.Limits.MaxChildren
		if maxPar <= 0 || maxPar > 3 {
			maxPar = 3
		}
		if maxPar > len(toRun) {
			maxPar = len(toRun)
		}
		perTimeout := opts.Timeout
		if perTimeout <= 0 {
			perTimeout = 360 * time.Second
		}

		sem := make(chan struct{}, maxPar)
		var wg sync.WaitGroup

		for _, idx := range toRun {
			idx := idx
			tgt := targets[idx]
			wg.Add(1)
			go func() {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					rows[idx] = selftestRow{Kind: tgt.Kind, Profile: tgt.Profile, Passed: false, Detail: "cancelled"}
					return
				}
				rows[idx] = runOneSelftestCLI(ctx, parentFrom, tmpDir, tgt.Kind, tgt.Profile, perTimeout, opts.Keep)
			}()
		}
		wg.Wait()

		if opts.Keep {
			defer fmt.Fprintf(stdout, "kept temp dir: %s\n", tmpDir)
		}
	}

	return renderSelftestSummary(rows, stdout)
}

func renderSelftestSummary(rows []selftestRow, stdout io.Writer) int {
	fmt.Fprintln(stdout)
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CLI\tPROFILE\tSTATUS\tTIME\tDETAIL")
	passed, tested, skipped := 0, 0, 0
	for _, row := range rows {
		st := "FAIL"
		took := row.Took.Round(time.Second).String()
		switch {
		case row.Skipped:
			st = "SKIP"
			took = "-"
			skipped++
		case row.Passed:
			st = "PASS"
			passed++
			tested++
		default:
			if row.Took == 0 {
				took = "-"
			}
			tested++
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
			row.Kind,
			nonEmpty(row.Profile, "-"),
			st,
			took,
			row.Detail,
		)
	}
	_ = tw.Flush()

	if skipped > 0 {
		fmt.Fprintf(stdout, "\n%d/%d passed (%d skipped)\n", passed, tested, skipped)
	} else {
		fmt.Fprintf(stdout, "\n%d/%d passed\n", passed, tested)
	}
	if passed != tested {
		return 1
	}
	return 0
}

func runOneSelftestCLI(ctx context.Context, parentFrom ipc.FromInfo, tmpDir, kind, profile string, timeout time.Duration, keep bool) selftestRow {
	start := time.Now()
	if profile == "" {
		return selftestRow{Kind: kind, Passed: false, Detail: "no matching profile in agents.toml"}
	}

	name := "st-" + kind
	token := fmt.Sprintf("SELFTEST-%s-OK", strings.ToUpper(kind))
	prompt := fmt.Sprintf("Reply with exactly one line: %s", token)

	if !keep {
		defer func() {
			closeCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			_ = client.CallAs(closeCtx, parentFrom, ipc.OpClose, ipc.NameArgs{Name: name}, nil)
		}()
	}

	callCtx, cancel := context.WithTimeout(ctx, timeout+30*time.Second)
	defer cancel()

	var out ipc.TurnOutcome
	err := client.CallAs(callCtx, parentFrom, ipc.OpSpawn, ipc.SpawnArgs{
		Profile:        profile,
		Name:           name,
		Description:    "huddle selftest",
		Dir:            tmpDir,
		Prompt:         prompt,
		TimeoutSeconds: timeout.Seconds(),
	}, &out)
	took := time.Since(start)
	if err != nil {
		return selftestRow{Kind: kind, Profile: profile, Passed: false, Took: took, Detail: err.Error()}
	}
	if out.Status != "done" {
		msg := out.Status
		if detail := summarizeSelftestNote(out.Note); detail != "" {
			msg += ": " + detail
		}
		return selftestRow{Kind: kind, Profile: profile, Passed: false, Took: took, Detail: msg}
	}
	if !strings.Contains(out.Text, token) {
		excerpt := firstLine(out.Text)
		if len(excerpt) > 80 {
			excerpt = excerpt[:77] + "..."
		}
		return selftestRow{
			Kind:    kind,
			Profile: profile,
			Passed:  false,
			Took:    took,
			Detail:  fmt.Sprintf("missing %s (got %q)", token, excerpt),
		}
	}
	return selftestRow{Kind: kind, Profile: profile, Passed: true, Took: took, Detail: token}
}

func summarizeSelftestNote(note string) string {
	lines := strings.Split(note, "\n")
	fallback := ""
	for _, raw := range lines {
		ln := strings.TrimSpace(raw)
		if ln == "" || strings.Trim(ln, "-─═│| ") == "" {
			continue
		}
		lower := strings.ToLower(ln)
		if strings.Contains(lower, "error") || strings.Contains(lower, "failed") || strings.Contains(lower, "denied") {
			if len(ln) > 100 {
				return ln[:97] + "..."
			}
			return ln
		}
		if fallback == "" {
			fallback = ln
		}
	}
	if len(fallback) > 100 {
		return fallback[:97] + "..."
	}
	return fallback
}

func chooseSelftestBackend(explicit string) (string, error) {
	explicit = strings.TrimSpace(strings.ToLower(explicit))
	if explicit != "" {
		if explicit != backend.KindHC && explicit != backend.KindHerdr {
			return "", fmt.Errorf("unknown backend %q (choose hc or herdr)", explicit)
		}
		return explicit, nil
	}
	if hcBin, err := backend.FindHC(); err == nil && hcBin != "" {
		code, _ := runQuickCmd(8*time.Second, nil, hcBin, "ls", "--json")
		if code == 0 {
			return backend.KindHC, nil
		}
	}
	if runtime.GOOS != "windows" {
		if herdrBin, err := backend.FindHerdr(); err == nil && herdrBin != "" {
			return backend.KindHerdr, nil
		}
	}
	return "", fmt.Errorf("neither hc (reachable) nor herdr is available")
}

func startThrowawayParent(ctx context.Context, backendKind, tmpDir string, keep bool) (ipc.FromInfo, func(), error) {
	var raw [3]byte
	_, _ = rand.Read(raw[:])
	parentID := "selftest-" + hex.EncodeToString(raw[:])

	if backendKind == backend.KindHC {
		hc := backend.NewHC()
		argv := []string{"/bin/sh", "-c", "sleep 1800"}
		if runtime.GOOS == "windows" {
			argv = []string{"cmd", "/C", "timeout", "/T", "1800", "/NOBREAK"}
		}
		rec, err := hc.Run(ctx, backend.RunOptions{
			Name:     parentID,
			Cwd:      tmpDir,
			Argv:     argv,
			NoNotify: true,
			Labels: map[string]string{
				"huddle.id":      parentID,
				"huddle.tier":    "main",
				"huddle.kind":    "claude",
				"huddle.managed": "1",
				"huddle.project": tmpDir,
			},
		})
		if err != nil {
			return ipc.FromInfo{}, nil, fmt.Errorf("hc run throwaway parent: %w", err)
		}
		addr := rec.Address
		from := ipc.FromInfo{
			PID: os.Getpid(),
			CWD: tmpDir,
			Env: map[string]string{
				"HC_TERMINAL_ID": addr,
				"HUDDLE_ID":      parentID,
			},
		}
		cleanup := func() {
			if keep {
				return
			}
			cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			// Close any subagent still attached to this parent first.
			var ls ipc.LsResult
			if err := client.CallAs(cctx, from, ipc.OpLs, nil, &ls); err == nil {
				for _, sub := range ls.Subagents {
					short := sub.ID
					if _, after, ok := strings.Cut(short, "/"); ok {
						short = after
					}
					_ = client.CallAs(cctx, from, ipc.OpClose, ipc.NameArgs{Name: short}, nil)
				}
			}
			_ = hc.Kill(cctx, addr)
			_ = hc.Remove(cctx, addr)
		}
		return from, cleanup, nil
	}

	// herdr backend fallback when hc is absent.
	herdrBin, err := backend.FindHerdr()
	if err != nil {
		return ipc.FromInfo{}, nil, err
	}
	sess := strings.TrimSpace(os.Getenv("HUDDLE_HERDR_SESSION"))
	startedOwnServer := false
	if sess == "" {
		sess = "huddle-selftest"
		startedOwnServer = true
		srvCmd := exec.Command(herdrBin, "--session", sess, "server")
		srvCmd.Stdin = nil
		srvCmd.Stdout = nil
		srvCmd.Stderr = nil
		if err := srvCmd.Start(); err != nil {
			return ipc.FromInfo{}, nil, fmt.Errorf("start herdr selftest server: %w", err)
		}
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			if code, _ := runQuickCmd(3*time.Second, nil, herdrBin, "--session", sess, "workspace", "list"); code == 0 {
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
	}

	out, err := exec.CommandContext(ctx, herdrBin, "--session", sess, "workspace", "create", "--cwd", tmpDir, "--label", parentID, "--no-focus").CombinedOutput()
	if err != nil {
		if startedOwnServer && !keep {
			_ = exec.Command(herdrBin, "--session", sess, "server", "stop").Run()
		}
		return ipc.FromInfo{}, nil, fmt.Errorf("herdr workspace create: %v: %s", err, strings.TrimSpace(string(out)))
	}
	var wsResp struct {
		Result struct {
			RootPane struct {
				PaneID string `json:"pane_id"`
			} `json:"root_pane"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &wsResp); err != nil || wsResp.Result.RootPane.PaneID == "" {
		return ipc.FromInfo{}, nil, fmt.Errorf("parse herdr workspace create: %s", strings.TrimSpace(string(out)))
	}
	paneID := wsResp.Result.RootPane.PaneID
	_ = exec.CommandContext(ctx, herdrBin, "--session", sess, "pane", "report-metadata", paneID,
		"--source", "huddle",
		"--display-agent", parentID,
		"--token", "huddle=1",
		"--token", "huddle_id="+parentID,
		"--token", "huddle_tier=main",
		"--token", "huddle_kind=claude",
		"--token", "huddle_managed=1",
		"--token", "huddle_project="+tmpDir,
		"--token", "huddle_agent="+paneID,
	).Run()

	home, _ := os.UserHomeDir()
	sockPath := filepath.Join(home, ".config", "herdr", "sessions", sess, "herdr.sock")
	if sess == "default" {
		sockPath = filepath.Join(home, ".config", "herdr", "herdr.sock")
	}

	from := ipc.FromInfo{
		PID: os.Getpid(),
		CWD: tmpDir,
		Env: map[string]string{
			"HERDR_PANE_ID":        paneID,
			"HERDR_SOCKET_PATH":    sockPath,
			"HUDDLE_HERDR_SESSION": sess,
			"HUDDLE_ID":            parentID,
		},
	}

	cleanup := func() {
		if keep {
			return
		}
		cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var ls ipc.LsResult
		if err := client.CallAs(cctx, from, ipc.OpLs, nil, &ls); err == nil {
			for _, sub := range ls.Subagents {
				short := sub.ID
				if _, after, ok := strings.Cut(short, "/"); ok {
					short = after
				}
				_ = client.CallAs(cctx, from, ipc.OpClose, ipc.NameArgs{Name: short}, nil)
			}
		}
		_ = exec.Command(herdrBin, "--session", sess, "pane", "close", paneID).Run()
		if startedOwnServer {
			_ = exec.Command(herdrBin, "--session", sess, "server", "stop").Run()
		}
	}
	return from, cleanup, nil
}
