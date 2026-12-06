package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/DevriesL/huddle/internal/client"
	"github.com/DevriesL/huddle/internal/config"
	"github.com/DevriesL/huddle/internal/daemon"
	"github.com/DevriesL/huddle/internal/hub"
	"github.com/DevriesL/huddle/internal/ipc"
	"github.com/DevriesL/huddle/internal/mcpserver"
	"github.com/DevriesL/huddle/internal/paths"
	"github.com/DevriesL/huddle/internal/setup"
	"github.com/DevriesL/huddle/internal/version"
)

const exitTimeout = 124

type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

func main() {
	if len(os.Args) < 2 {
		printUsage(os.Stderr)
		os.Exit(2)
	}

	cmd := os.Args[1]
	args := os.Args[2:]

	if !isLocalCommand(cmd) && !strings.HasPrefix(cmd, "-") {
		if err := checkCodexSharedServer(); err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			os.Exit(1)
		}
	}

	var err error
	switch cmd {
	case "version", "--version", "-v":
		fmt.Println(version.Version)
	case "install":
		err = runInstall(args)
	case "uninstall":
		err = runUninstall(args)
	case "doctor":
		err = runDoctor(args)
	case "selftest":
		err = runSelftest(args)
	case "up":
		fmt.Println("huddle up is no longer needed; the huddle daemon starts automatically (run: huddle status)")
	case "attach":
		fmt.Println("huddle attach is no longer needed; open herdr-app to view your agents (or run: herdr session attach for legacy herdr)")
	case "daemon":
		err = runDaemon()
	case "status":
		err = runStatus()
	case "agents":
		err = runAgents()
	case "mcp-url":
		err = runMCPURL()
	case "mcp":
		err = runMCPBridge()
	case "me":
		err = runMe(args)
	case "peers":
		err = runPeers(args, false)
	case "find":
		err = runPeers(args, true)
	case "tell":
		err = runTell(args)
	case "ask":
		err = runAsk(args)
	case "reply":
		err = runReply(args)
	case "profiles":
		err = runProfiles(args)
	case "spawn":
		err = runSpawn(args)
	case "send":
		err = runSend(args)
	case "wait":
		err = runWait(args)
	case "result":
		err = runResult(args)
	case "steer":
		err = runSteer(args)
	case "stop":
		err = runStop(args)
	case "close":
		err = runClose(args)
	case "ls":
		err = runLs(args)
	case "peek":
		err = runPeek(args)
	case "answer":
		err = runAnswer(args)
	case "claude", "codex", "kimi", "grok", "agy":
		err = runStartMain(cmd, args)
	case "_startup":
		err = runHerdrHook("startup")
	case "_detected":
		err = runHerdrHook("detected")
	case "_closed":
		err = runHerdrHook("closed")
	case "help", "-h", "--help":
		printUsage(os.Stdout)
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n\n", cmd)
		printUsage(os.Stderr)
		os.Exit(2)
	}

	if err != nil {
		var xe *exitError
		if errors.As(err, &xe) {
			if xe.msg != "" {
				fmt.Fprintln(os.Stderr, xe.msg)
			}
			os.Exit(xe.code)
		}
		var ipcErr *ipc.Error
		if errors.As(err, &ipcErr) && ipcErr.Code == "refused" {
			fmt.Fprintf(os.Stderr, "huddle: %s\n", ipcErr.Message)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "huddle %s: %v\n", cmd, err)
		os.Exit(1)
	}
}

func isLocalCommand(cmd string) bool {
	switch cmd {
	case "version", "help", "daemon", "mcp-url", "mcp", "profiles",
		"install", "uninstall", "doctor", "selftest", "up", "attach",
		"_startup", "_detected", "_closed":
		return true
	default:
		return false
	}
}

func checkCodexSharedServer() error {
	inside := os.Getenv("HC_TERMINAL_ID") != "" ||
		os.Getenv("HERDR_PANE_ID") != "" ||
		os.Getenv("HUDDLE_ID") != ""
	if !inside && os.Getenv("CODEX_THREAD_ID") != "" {
		return errors.New(
			"huddle: this Codex session gives its commands no herdr-app terminal (HC_TERMINAL_ID is unset), so huddle cannot " +
				"tell which agent you are. If this Codex runs in herdr-app, its session is running in Codex's shared background " +
				"server: start Codex with --no-daemon (or ask your user to turn off Codex's background server) and restart this Codex.",
		)
	}
	return nil
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: huddle <command> [args]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "commands:")
	fmt.Fprintln(w, "  version                                         print huddle version")
	fmt.Fprintln(w, "  install [--yes]                                 set up huddle, daemon service, CLI rules, and desktop MCP")
	fmt.Fprintln(w, "  uninstall [--yes] [--purge]                     undo huddle install (--purge also removes config dir)")
	fmt.Fprintln(w, "  doctor                                          check install, daemon, backends, CLIs, and desktop MCP")
	fmt.Fprintln(w, "  selftest [clis...] [--backend hc|herdr] [--keep] run one subagent turn per installed CLI")
	fmt.Fprintln(w, "  daemon                                          run the huddle daemon in the foreground")
	fmt.Fprintln(w, "  status                                          show daemon status (starts daemon if not running)")
	fmt.Fprintln(w, "  agents                                          list live hc terminals/agents")
	fmt.Fprintln(w, "  me [--charter X] [--doing X] [--json]           show or set your charter and what you are doing")
	fmt.Fprintln(w, "  peers [words...] [--json]                       list main agents and their charters")
	fmt.Fprintln(w, "  find <words...> [--json]                        find main agents matching words")
	fmt.Fprintln(w, "  tell <to> [text...]                             send a one-way message to a main agent")
	fmt.Fprintln(w, "  ask <to> [text...] [--no-wait] [--timeout S]    ask a main agent and wait for its reply")
	fmt.Fprintln(w, "  reply <qid> [text...]                           answer a question addressed to you")
	fmt.Fprintln(w, "  profiles [--json]                               list installed subagent profiles")
	fmt.Fprintln(w, "  spawn <profile> -n NAME [-d DESC] [-C DIR] [--no-wait] [--timeout S] [prompt]")
	fmt.Fprintln(w, "  send NAME [--no-wait] [--timeout S] [prompt]    send a follow-up prompt to a subagent")
	fmt.Fprintln(w, "  wait NAME [--timeout S]                         wait for a subagent's current turn")
	fmt.Fprintln(w, "  result NAME [N | --turn N]                      print a finished turn's final message")
	fmt.Fprintln(w, "  steer NAME [text...]                            send a note to a subagent mid-turn")
	fmt.Fprintln(w, "  stop NAME                                       interrupt a subagent's running turn")
	fmt.Fprintln(w, "  close NAME                                      end and remove a subagent")
	fmt.Fprintln(w, "  ls [--json]                                     list your live subagents")
	fmt.Fprintln(w, "  peek NAME [-n|--lines N]                        show the bottom of a subagent's screen")
	fmt.Fprintln(w, "  answer NAME [keys...] [--text T]                answer a subagent's blocked dialog")
	fmt.Fprintln(w, "  <cli> [-C DIR] [-n NAME] [prompt]               start a main agent (claude|codex|kimi|grok|agy) in a new tab")
	fmt.Fprintln(w, "  mcp-url                                         print the MCP URL with auth token in the path")
	fmt.Fprintln(w, "  mcp                                             stdio-to-HTTP JSON-RPC bridge for desktop MCP clients")
}

func runDaemon() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return daemon.Run(ctx, daemon.Config{Version: version.Version})
}

func runInstall(args []string) error {
	yes := false
	for _, a := range args {
		switch a {
		case "--yes", "-y":
			yes = true
		case "-h", "--help":
			fmt.Println("usage: huddle install [--yes]")
			return nil
		default:
			return &exitError{code: 2, msg: fmt.Sprintf("huddle install: unknown flag %q", a)}
		}
	}
	env, err := setup.DefaultEnv()
	if err != nil {
		return err
	}
	if code := setup.RunInstall(env, yes, os.Stdin, os.Stdout, os.Stderr); code != 0 {
		return &exitError{code: code}
	}
	return nil
}

func runUninstall(args []string) error {
	yes := false
	purge := false
	for _, a := range args {
		switch a {
		case "--yes", "-y":
			yes = true
		case "--purge":
			purge = true
		case "-h", "--help":
			fmt.Println("usage: huddle uninstall [--yes] [--purge]")
			return nil
		default:
			return &exitError{code: 2, msg: fmt.Sprintf("huddle uninstall: unknown flag %q", a)}
		}
	}
	env, err := setup.DefaultEnv()
	if err != nil {
		return err
	}
	if code := setup.RunUninstall(env, yes, purge, os.Stdin, os.Stdout, os.Stderr); code != 0 {
		return &exitError{code: code}
	}
	return nil
}

func runDoctor(args []string) error {
	for _, a := range args {
		if a == "-h" || a == "--help" {
			fmt.Println("usage: huddle doctor")
			return nil
		}
		return &exitError{code: 2, msg: fmt.Sprintf("huddle doctor: unexpected argument %q", a)}
	}
	env, err := setup.DefaultEnv()
	if err != nil {
		return err
	}
	if code := setup.RunDoctor(env, os.Stdout); code != 0 {
		return &exitError{code: code}
	}
	return nil
}

func runSelftest(args []string) error {
	var opts setup.SelftestOptions
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--keep":
			opts.Keep = true
		case a == "--backend":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: "huddle selftest: --backend requires hc or herdr"}
			}
			i++
			opts.Backend = args[i]
		case strings.HasPrefix(a, "--backend="):
			opts.Backend = strings.TrimPrefix(a, "--backend=")
		case a == "--timeout":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: "huddle selftest: --timeout requires seconds"}
			}
			i++
			secs, err := strconv.ParseFloat(args[i], 64)
			if err != nil || secs <= 0 {
				return &exitError{code: 2, msg: fmt.Sprintf("huddle selftest: invalid --timeout %q", args[i])}
			}
			opts.Timeout = time.Duration(secs * float64(time.Second))
		case strings.HasPrefix(a, "--timeout="):
			raw := strings.TrimPrefix(a, "--timeout=")
			secs, err := strconv.ParseFloat(raw, 64)
			if err != nil || secs <= 0 {
				return &exitError{code: 2, msg: fmt.Sprintf("huddle selftest: invalid --timeout %q", raw)}
			}
			opts.Timeout = time.Duration(secs * float64(time.Second))
		case a == "-h", a == "--help":
			fmt.Println("usage: huddle selftest [claude|codex|kimi|grok|agy...] [--backend hc|herdr] [--keep] [--timeout S]")
			return nil
		case strings.HasPrefix(a, "-"):
			return &exitError{code: 2, msg: fmt.Sprintf("huddle selftest: unknown flag %q", a)}
		default:
			opts.Kinds = append(opts.Kinds, a)
		}
	}
	if code := setup.RunSelftest(opts, os.Stdout, os.Stderr); code != 0 {
		return &exitError{code: code}
	}
	return nil
}

func runStatus() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var st ipc.StatusResult
	if err := client.Call(ctx, ipc.OpStatus, nil, &st); err != nil {
		return err
	}

	uptime := (time.Duration(st.UptimeSeconds) * time.Second).String()
	fmt.Printf("pid:     %d\n", st.PID)
	fmt.Printf("version: %s\n", st.Version)
	fmt.Printf("uptime:  %s\n", uptime)
	fmt.Printf("socket:  %s\n", st.SocketPath)
	fmt.Printf("mcp:     %s\n", st.MCPURL)
	return nil
}

func runAgents() error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var res ipc.AgentsResult
	if err := client.Call(ctx, ipc.OpAgents, nil, &res); err != nil {
		return err
	}
	if len(res.Agents) == 0 {
		fmt.Println("No live agents.")
		return nil
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ADDRESS\tNAME\tPROGRAM\tFOLDER\tSTATUS\tDOING\tPARENT")
	for _, a := range res.Agents {
		fmt.Fprintf(
			tw,
			"%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			dashEmpty(a.Address),
			dashEmpty(a.Name),
			dashEmpty(a.Program),
			dashEmpty(a.Folder),
			dashEmpty(a.Status),
			dashEmpty(oneLine(a.Doing)),
			dashEmpty(a.Parent),
		)
	}
	return tw.Flush()
}

func runMe(args []string) error {
	var (
		charter  *string
		doing    *string
		wantJSON bool
	)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--json":
			wantJSON = true
		case arg == "--charter":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: "huddle me: --charter requires a value"}
			}
			i++
			v := args[i]
			charter = &v
		case strings.HasPrefix(arg, "--charter="):
			v := strings.TrimPrefix(arg, "--charter=")
			charter = &v
		case arg == "--doing":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: "huddle me: --doing requires a value"}
			}
			i++
			v := args[i]
			doing = &v
		case strings.HasPrefix(arg, "--doing="):
			v := strings.TrimPrefix(arg, "--doing=")
			doing = &v
		case arg == "-h" || arg == "--help":
			fmt.Println("usage: huddle me [--charter X] [--doing X] [--json]")
			return nil
		default:
			return &exitError{code: 2, msg: fmt.Sprintf("huddle me: unexpected argument %q", arg)}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var rec ipc.AgentRecord
	if err := client.Call(ctx, ipc.OpMe, ipc.MeArgs{Charter: charter, Doing: doing}, &rec); err != nil {
		return err
	}
	if wantJSON {
		return printJSON(rec)
	}
	if rec.Tier == "sub" {
		fmt.Println(formatSub(rec))
	} else {
		fmt.Println(formatMain(rec, rec.ID, false))
	}
	return nil
}

func runPeers(args []string, requireQuery bool) error {
	var (
		wantJSON bool
		query    []string
	)
	cmdName := "peers"
	if requireQuery {
		cmdName = "find"
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			query = append(query, args[i+1:]...)
			i = len(args)
		case arg == "--json":
			wantJSON = true
		case arg == "-h" || arg == "--help":
			if requireQuery {
				fmt.Println("usage: huddle find <words...> [--json]")
			} else {
				fmt.Println("usage: huddle peers [words...] [--json]")
			}
			return nil
		case strings.HasPrefix(arg, "-"):
			return &exitError{code: 2, msg: fmt.Sprintf("huddle %s: unknown flag %q", cmdName, arg)}
		default:
			query = append(query, arg)
		}
	}
	if requireQuery && len(query) == 0 {
		return &exitError{code: 2, msg: "usage: huddle find <words...> [--json]"}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var res ipc.PeersResult
	if err := client.Call(ctx, ipc.OpPeers, ipc.PeersArgs{Query: query}, &res); err != nil {
		return err
	}
	if wantJSON {
		if res.Agents == nil {
			res.Agents = []ipc.AgentRecord{}
		}
		return printJSON(res.Agents)
	}
	if len(res.Agents) == 0 {
		fmt.Println("(no main agents)")
		return nil
	}
	// Run outside herdr-app and herdr, peers lists every session; name each agent's.
	showSession := res.Scope == ""
	lines := make([]string, 0, len(res.Agents))
	for _, a := range res.Agents {
		lines = append(lines, formatMain(a, res.You, showSession))
	}
	fmt.Println(strings.Join(lines, "\n"))
	return nil
}

func runTell(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
			fmt.Println("usage: huddle tell <to> [text...]")
			return nil
		}
		return &exitError{code: 2, msg: "usage: huddle tell <to> [text...]"}
	}
	to := args[0]
	text, err := readMessageText(args[1:])
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var res ipc.TellResult
	if err := client.Call(ctx, ipc.OpTell, ipc.TellArgs{To: to, Text: text}, &res); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "[huddle] message for %s queued; it arrives when %s is idle and its input box is empty\n", res.To, res.To)
	return nil
}

func runAsk(args []string) error {
	var (
		noWait     bool
		timeoutSec float64
		pos        []string
	)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		case arg == "--no-wait":
			noWait = true
		case arg == "--timeout":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: "huddle ask: --timeout requires a value"}
			}
			i++
			v, err := strconv.ParseFloat(args[i], 64)
			if err != nil || v < 0 {
				return &exitError{code: 2, msg: fmt.Sprintf("huddle ask: invalid --timeout %q", args[i])}
			}
			timeoutSec = v
		case strings.HasPrefix(arg, "--timeout="):
			raw := strings.TrimPrefix(arg, "--timeout=")
			v, err := strconv.ParseFloat(raw, 64)
			if err != nil || v < 0 {
				return &exitError{code: 2, msg: fmt.Sprintf("huddle ask: invalid --timeout %q", raw)}
			}
			timeoutSec = v
		case arg == "-h" || arg == "--help":
			fmt.Println("usage: huddle ask <to> [text...] [--no-wait] [--timeout S]")
			return nil
		case strings.HasPrefix(arg, "-") && len(pos) == 0:
			return &exitError{code: 2, msg: fmt.Sprintf("huddle ask: unknown flag %q", arg)}
		default:
			pos = append(pos, arg)
		}
	}
	if len(pos) == 0 {
		return &exitError{code: 2, msg: "usage: huddle ask <to> [text...] [--no-wait] [--timeout S]"}
	}

	to := pos[0]
	text, err := readMessageText(pos[1:])
	if err != nil {
		return err
	}

	var (
		ctx    context.Context
		cancel context.CancelFunc
	)
	if noWait {
		ctx, cancel = context.WithTimeout(context.Background(), 20*time.Second)
	} else {
		ctx, cancel = signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	}
	defer cancel()

	var res ipc.AskResult
	err = client.Call(ctx, ipc.OpAsk, ipc.AskArgs{
		To:             to,
		Text:           text,
		NoWait:         noWait,
		TimeoutSeconds: timeoutSec,
	}, &res)
	if err != nil {
		if !noWait && errors.Is(err, context.Canceled) {
			return &exitError{code: 130}
		}
		return err
	}

	if res.Queued {
		fmt.Fprintf(os.Stderr, "[huddle] question %s for %s queued; the reply will be delivered to you\n", res.ID, res.To)
		return nil
	}
	if res.TimedOut {
		fmt.Fprintf(os.Stderr, "[huddle] no reply from %s yet; it will be delivered to you when it comes (%s)\n", res.To, res.ID)
		return &exitError{code: exitTimeout}
	}

	fmt.Fprintf(os.Stderr, "[huddle] reply from %s to %s:\n", res.To, res.ID)
	fmt.Println(res.Reply)
	return nil
}

func runReply(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
			fmt.Println("usage: huddle reply <qid> [text...]")
			return nil
		}
		return &exitError{code: 2, msg: "usage: huddle reply <qid> [text...]"}
	}
	qid := args[0]
	text, err := readMessageText(args[1:])
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var res ipc.ReplyResult
	if err := client.Call(ctx, ipc.OpReply, ipc.ReplyArgs{ID: qid, Text: text}, &res); err != nil {
		return err
	}
	target := res.From
	if target == "" {
		target = "caller"
	}
	fmt.Fprintf(os.Stderr, "[huddle] reply to %s sent to %s\n", res.ID, target)
	return nil
}

// --- M3 subagent subcommands ---

func runProfiles(args []string) error {
	var wantJSON bool
	for _, arg := range args {
		switch arg {
		case "--json":
			wantJSON = true
		case "-h", "--help":
			fmt.Println("usage: huddle profiles [--json]")
			return nil
		default:
			return &exitError{code: 2, msg: fmt.Sprintf("huddle profiles: unexpected argument %q", arg)}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var res ipc.ProfilesResult
	if err := client.Call(ctx, ipc.OpProfiles, nil, &res); err != nil {
		return err
	}
	if res.Profiles == nil {
		res.Profiles = []config.Profile{}
	}
	if wantJSON {
		return printJSON(res.Profiles)
	}
	if len(res.Profiles) == 0 {
		fmt.Println("(no profiles)")
		return nil
	}
	for _, p := range res.Profiles {
		fmt.Printf("%s  (%s)\n    %s\n", p.Name, p.Kind, p.Use)
	}
	return nil
}

func runSpawn(args []string) error {
	var (
		name       string
		desc       string
		dir        string
		noWait     bool
		timeoutSec float64
		pos        []string
	)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		case arg == "-n" || arg == "--name":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: "huddle spawn: -n/--name requires a value"}
			}
			i++
			name = args[i]
		case strings.HasPrefix(arg, "--name="):
			name = strings.TrimPrefix(arg, "--name=")
		case arg == "-d" || arg == "--description":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: "huddle spawn: -d/--description requires a value"}
			}
			i++
			desc = args[i]
		case strings.HasPrefix(arg, "--description="):
			desc = strings.TrimPrefix(arg, "--description=")
		case arg == "-C":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: "huddle spawn: -C requires a directory"}
			}
			i++
			dir = args[i]
		case arg == "--no-wait":
			noWait = true
		case arg == "--timeout":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: "huddle spawn: --timeout requires a value"}
			}
			i++
			v, err := strconv.ParseFloat(args[i], 64)
			if err != nil || v < 0 {
				return &exitError{code: 2, msg: fmt.Sprintf("huddle spawn: invalid --timeout %q", args[i])}
			}
			timeoutSec = v
		case strings.HasPrefix(arg, "--timeout="):
			raw := strings.TrimPrefix(arg, "--timeout=")
			v, err := strconv.ParseFloat(raw, 64)
			if err != nil || v < 0 {
				return &exitError{code: 2, msg: fmt.Sprintf("huddle spawn: invalid --timeout %q", raw)}
			}
			timeoutSec = v
		case arg == "-h" || arg == "--help":
			fmt.Println("usage: huddle spawn <profile> -n NAME [-d DESC] [-C DIR] [--no-wait] [--timeout S] [prompt...|stdin]")
			return nil
		case strings.HasPrefix(arg, "-") && len(pos) <= 1:
			return &exitError{code: 2, msg: fmt.Sprintf("huddle spawn: unknown flag %q", arg)}
		default:
			pos = append(pos, arg)
		}
	}

	if len(pos) == 0 || name == "" {
		return &exitError{code: 2, msg: "usage: huddle spawn <profile> -n NAME [-d DESC] [-C DIR] [--no-wait] [--timeout S] [prompt...|stdin]"}
	}
	profile := pos[0]
	prompt, err := readMessageText(pos[1:])
	if err != nil {
		return err
	}

	var (
		ctx    context.Context
		cancel context.CancelFunc
	)
	if noWait {
		ctx, cancel = context.WithTimeout(context.Background(), 20*time.Second)
	} else {
		ctx, cancel = signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	}
	defer cancel()

	var out ipc.TurnOutcome
	err = client.Call(ctx, ipc.OpSpawn, ipc.SpawnArgs{
		Profile:        profile,
		Name:           name,
		Description:    desc,
		Dir:            dir,
		Prompt:         prompt,
		NoWait:         noWait,
		TimeoutSeconds: timeoutSec,
	}, &out)
	if err != nil {
		if !noWait && errors.Is(err, context.Canceled) {
			return &exitError{code: 130}
		}
		return err
	}
	if out.Status == "queued" {
		fmt.Fprintf(os.Stderr, "[huddle] %s starting; its answer will be delivered to you\n", out.Name)
		return nil
	}
	return handleTurnOutcome(out)
}

func runSend(args []string) error {
	var (
		noWait     bool
		timeoutSec float64
		pos        []string
	)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		case arg == "--no-wait":
			noWait = true
		case arg == "--timeout":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: "huddle send: --timeout requires a value"}
			}
			i++
			v, err := strconv.ParseFloat(args[i], 64)
			if err != nil || v < 0 {
				return &exitError{code: 2, msg: fmt.Sprintf("huddle send: invalid --timeout %q", args[i])}
			}
			timeoutSec = v
		case strings.HasPrefix(arg, "--timeout="):
			raw := strings.TrimPrefix(arg, "--timeout=")
			v, err := strconv.ParseFloat(raw, 64)
			if err != nil || v < 0 {
				return &exitError{code: 2, msg: fmt.Sprintf("huddle send: invalid --timeout %q", raw)}
			}
			timeoutSec = v
		case arg == "-h" || arg == "--help":
			fmt.Println("usage: huddle send NAME [--no-wait] [--timeout S] [prompt...|stdin]")
			return nil
		case strings.HasPrefix(arg, "-") && len(pos) <= 1:
			return &exitError{code: 2, msg: fmt.Sprintf("huddle send: unknown flag %q", arg)}
		default:
			pos = append(pos, arg)
		}
	}
	if len(pos) == 0 {
		return &exitError{code: 2, msg: "usage: huddle send NAME [--no-wait] [--timeout S] [prompt...|stdin]"}
	}
	name := pos[0]
	prompt, err := readMessageText(pos[1:])
	if err != nil {
		return err
	}

	var (
		ctx    context.Context
		cancel context.CancelFunc
	)
	if noWait {
		ctx, cancel = context.WithTimeout(context.Background(), 20*time.Second)
	} else {
		ctx, cancel = signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	}
	defer cancel()

	var out ipc.TurnOutcome
	err = client.Call(ctx, ipc.OpSend, ipc.SendArgs{
		Name:           name,
		Prompt:         prompt,
		NoWait:         noWait,
		TimeoutSeconds: timeoutSec,
	}, &out)
	if err != nil {
		if !noWait && errors.Is(err, context.Canceled) {
			return &exitError{code: 130}
		}
		return err
	}
	if out.Status == "queued" {
		fmt.Fprintf(os.Stderr, "[huddle] turn %d for %s queued; its answer will be delivered to you\n", out.Turn, out.Name)
		return nil
	}
	return handleTurnOutcome(out)
}

func runWait(args []string) error {
	var (
		timeoutSec float64
		pos        []string
	)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--timeout":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: "huddle wait: --timeout requires a value"}
			}
			i++
			v, err := strconv.ParseFloat(args[i], 64)
			if err != nil || v < 0 {
				return &exitError{code: 2, msg: fmt.Sprintf("huddle wait: invalid --timeout %q", args[i])}
			}
			timeoutSec = v
		case strings.HasPrefix(arg, "--timeout="):
			raw := strings.TrimPrefix(arg, "--timeout=")
			v, err := strconv.ParseFloat(raw, 64)
			if err != nil || v < 0 {
				return &exitError{code: 2, msg: fmt.Sprintf("huddle wait: invalid --timeout %q", raw)}
			}
			timeoutSec = v
		case arg == "-h" || arg == "--help":
			fmt.Println("usage: huddle wait NAME [--timeout S]")
			return nil
		case strings.HasPrefix(arg, "-"):
			return &exitError{code: 2, msg: fmt.Sprintf("huddle wait: unknown flag %q", arg)}
		default:
			pos = append(pos, arg)
		}
	}
	if len(pos) != 1 {
		return &exitError{code: 2, msg: "usage: huddle wait NAME [--timeout S]"}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var out ipc.TurnOutcome
	if err := client.Call(ctx, ipc.OpWait, ipc.WaitArgs{Name: pos[0], TimeoutSeconds: timeoutSec}, &out); err != nil {
		if errors.Is(err, context.Canceled) {
			return &exitError{code: 130}
		}
		return err
	}
	return handleTurnOutcome(out)
}

func handleTurnOutcome(out ipc.TurnOutcome) error {
	switch out.Status {
	case "blocked":
		fmt.Fprintf(os.Stderr, "[huddle] %s is blocked at a dialog:\n%s\n\nAnswer with: huddle answer %s <keys>   then resume waiting with: huddle wait %s\n",
			out.Name, out.Screen, out.Name, out.Name)
		return &exitError{code: hub.ExitBlocked}
	case "timeout":
		fmt.Fprintf(os.Stderr, "[huddle] %s is still on turn %d; resume waiting with: huddle wait %s\n", out.Name, out.Turn, out.Name)
		return &exitError{code: hub.ExitTimeout}
	default:
		msg := fmt.Sprintf("[huddle] %s turn %d: %s after %s.", out.Name, out.Turn, out.Status, out.Took)
		if out.Note != "" {
			msg += " " + out.Note
		}
		fmt.Fprintln(os.Stderr, msg)
		fmt.Println(out.Text)
		if out.ExitCode != 0 {
			return &exitError{code: out.ExitCode}
		}
		return nil
	}
}

func runResult(args []string) error {
	var (
		turnN int
		pos   []string
	)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--turn":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: "huddle result: --turn requires a number"}
			}
			i++
			v, err := strconv.Atoi(args[i])
			if err != nil || v <= 0 {
				return &exitError{code: 2, msg: fmt.Sprintf("huddle result: invalid --turn %q", args[i])}
			}
			turnN = v
		case strings.HasPrefix(arg, "--turn="):
			raw := strings.TrimPrefix(arg, "--turn=")
			v, err := strconv.Atoi(raw)
			if err != nil || v <= 0 {
				return &exitError{code: 2, msg: fmt.Sprintf("huddle result: invalid --turn %q", raw)}
			}
			turnN = v
		case arg == "-h" || arg == "--help":
			fmt.Println("usage: huddle result NAME [N | --turn N]")
			return nil
		case strings.HasPrefix(arg, "-"):
			return &exitError{code: 2, msg: fmt.Sprintf("huddle result: unknown flag %q", arg)}
		default:
			pos = append(pos, arg)
		}
	}
	if len(pos) == 0 || len(pos) > 2 {
		return &exitError{code: 2, msg: "usage: huddle result NAME [N | --turn N]"}
	}
	if len(pos) == 2 {
		v, err := strconv.Atoi(pos[1])
		if err != nil || v <= 0 {
			return &exitError{code: 2, msg: fmt.Sprintf("huddle result: invalid turn %q", pos[1])}
		}
		turnN = v
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var res ipc.ResultResponse
	if err := client.Call(ctx, ipc.OpResult, ipc.ResultArgs{Name: pos[0], Turn: turnN}, &res); err != nil {
		return err
	}
	fmt.Println(res.Text)
	return nil
}

func runSteer(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
			fmt.Println("usage: huddle steer NAME [text...|stdin]")
			return nil
		}
		return &exitError{code: 2, msg: "usage: huddle steer NAME [text...|stdin]"}
	}
	name := args[0]
	text, err := readMessageText(args[1:])
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	return client.Call(ctx, ipc.OpSteer, ipc.SteerArgs{Name: name, Text: text}, nil)
}

func runStop(args []string) error {
	if len(args) != 1 || args[0] == "-h" || args[0] == "--help" {
		if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
			fmt.Println("usage: huddle stop NAME")
			return nil
		}
		return &exitError{code: 2, msg: "usage: huddle stop NAME"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	if err := client.Call(ctx, ipc.OpStop, ipc.NameArgs{Name: args[0]}, nil); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "[huddle] interrupted %s; shell commands it started may keep running\n", args[0])
	return nil
}

func runClose(args []string) error {
	if len(args) != 1 || args[0] == "-h" || args[0] == "--help" {
		if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
			fmt.Println("usage: huddle close NAME")
			return nil
		}
		return &exitError{code: 2, msg: "usage: huddle close NAME"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	var res ipc.CloseResult
	if err := client.Call(ctx, ipc.OpClose, ipc.NameArgs{Name: args[0]}, &res); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "[huddle] closed %s\n", res.ID)
	return nil
}

func runLs(args []string) error {
	var wantJSON bool
	for _, arg := range args {
		switch arg {
		case "--json":
			wantJSON = true
		case "-h", "--help":
			fmt.Println("usage: huddle ls [--json]")
			return nil
		default:
			return &exitError{code: 2, msg: fmt.Sprintf("huddle ls: unexpected argument %q", arg)}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var res ipc.LsResult
	if err := client.Call(ctx, ipc.OpLs, nil, &res); err != nil {
		return err
	}
	if res.Subagents == nil {
		res.Subagents = []ipc.AgentRecord{}
	}
	if wantJSON {
		return printJSON(res.Subagents)
	}
	if len(res.Subagents) == 0 {
		fmt.Println("(no subagents)")
		return nil
	}
	lines := make([]string, 0, len(res.Subagents))
	for _, s := range res.Subagents {
		lines = append(lines, formatSub(s))
	}
	fmt.Println(strings.Join(lines, "\n"))
	return nil
}

func runPeek(args []string) error {
	lines := 30
	var pos []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-n" || arg == "--lines":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: "huddle peek: -n/--lines requires a number"}
			}
			i++
			v, err := strconv.Atoi(args[i])
			if err != nil || v <= 0 {
				return &exitError{code: 2, msg: fmt.Sprintf("huddle peek: invalid lines %q", args[i])}
			}
			lines = v
		case strings.HasPrefix(arg, "--lines="):
			raw := strings.TrimPrefix(arg, "--lines=")
			v, err := strconv.Atoi(raw)
			if err != nil || v <= 0 {
				return &exitError{code: 2, msg: fmt.Sprintf("huddle peek: invalid lines %q", raw)}
			}
			lines = v
		case arg == "-h" || arg == "--help":
			fmt.Println("usage: huddle peek NAME [-n|--lines LINES]")
			return nil
		case strings.HasPrefix(arg, "-"):
			return &exitError{code: 2, msg: fmt.Sprintf("huddle peek: unknown flag %q", arg)}
		default:
			pos = append(pos, arg)
		}
	}
	if len(pos) != 1 {
		return &exitError{code: 2, msg: "usage: huddle peek NAME [-n|--lines LINES]"}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var res ipc.PeekResult
	if err := client.Call(ctx, ipc.OpPeek, ipc.PeekArgs{Name: pos[0], Lines: lines}, &res); err != nil {
		return err
	}
	fmt.Println(formatSub(res.Agent))
	fmt.Println(res.Screen)
	return nil
}

func runAnswer(args []string) error {
	var (
		text string
		pos  []string
	)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		case arg == "--text":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: "huddle answer: --text requires a value"}
			}
			i++
			text = args[i]
		case strings.HasPrefix(arg, "--text="):
			text = strings.TrimPrefix(arg, "--text=")
		case arg == "-h" || arg == "--help":
			fmt.Println("usage: huddle answer NAME [keys...] [--text T]")
			return nil
		case strings.HasPrefix(arg, "-") && len(pos) == 0:
			return &exitError{code: 2, msg: fmt.Sprintf("huddle answer: unknown flag %q", arg)}
		default:
			pos = append(pos, arg)
		}
	}
	if len(pos) == 0 {
		return &exitError{code: 2, msg: "usage: huddle answer NAME [keys...] [--text T]"}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	var res ipc.AnswerResult
	if err := client.Call(ctx, ipc.OpAnswer, ipc.AnswerArgs{Name: pos[0], Text: text, Keys: pos[1:]}, &res); err != nil {
		return err
	}
	fmt.Println(res.Screen)
	return nil
}

func runStartMain(cli string, args []string) error {
	var (
		dir         string
		name        string
		profile     string
		backendKind string
		session     string
		pos         []string
	)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		case arg == "-C" || arg == "--cwd":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: fmt.Sprintf("huddle %s: %s requires a directory", cli, arg)}
			}
			i++
			dir = args[i]
		case strings.HasPrefix(arg, "--cwd="):
			dir = strings.TrimPrefix(arg, "--cwd=")
		case arg == "-n" || arg == "--name":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: fmt.Sprintf("huddle %s: -n/--name requires a value", cli)}
			}
			i++
			name = args[i]
		case strings.HasPrefix(arg, "--name="):
			name = strings.TrimPrefix(arg, "--name=")
		case arg == "--profile":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: fmt.Sprintf("huddle %s: --profile requires a value", cli)}
			}
			i++
			profile = args[i]
		case strings.HasPrefix(arg, "--profile="):
			profile = strings.TrimPrefix(arg, "--profile=")
		case arg == "--backend":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: fmt.Sprintf("huddle %s: --backend requires a value", cli)}
			}
			i++
			backendKind = args[i]
		case strings.HasPrefix(arg, "--backend="):
			backendKind = strings.TrimPrefix(arg, "--backend=")
		case arg == "--session":
			if i+1 >= len(args) {
				return &exitError{code: 2, msg: fmt.Sprintf("huddle %s: --session requires a value", cli)}
			}
			i++
			session = args[i]
		case strings.HasPrefix(arg, "--session="):
			session = strings.TrimPrefix(arg, "--session=")
		case arg == "-h" || arg == "--help":
			fmt.Printf("usage: huddle %s [-C DIR] [-n NAME] [--profile PROFILE] [--session herdr-app|NAME] [prompt...]\n", cli)
			return nil
		case strings.HasPrefix(arg, "-") && len(pos) == 0:
			return &exitError{code: 2, msg: fmt.Sprintf("huddle %s: unknown flag %q", cli, arg)}
		default:
			pos = append(pos, arg)
		}
	}

	if dir != "" {
		if abs, err := filepath.Abs(dir); err == nil {
			dir = abs
		}
	}

	prompt := ""
	if len(pos) > 0 {
		prompt = strings.Join(pos, " ")
	} else {
		fi, err := os.Stdin.Stat()
		if err == nil && (fi.Mode()&os.ModeCharDevice) == 0 {
			if raw, readErr := io.ReadAll(os.Stdin); readErr == nil {
				text := strings.TrimRight(string(raw), "\r\n")
				if strings.TrimSpace(text) != "" {
					prompt = text
				}
			}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 135*time.Second)
	defer cancel()

	var res ipc.StartMainResult
	if err := client.Call(ctx, ipc.OpStartMain, ipc.StartMainArgs{
		CLI:     cli,
		Profile: profile,
		Backend: backendKind,
		Session: session,
		Dir:     dir,
		Prompt:  prompt,
		Name:    name,
	}, &res); err != nil {
		return err
	}
	fmt.Printf("id:      %s\n", res.Agent)
	fmt.Printf("address: %s\n", res.Address)
	return nil
}

func runHerdrHook(event string) error {
	paneID := ""
	if event == "detected" {
		if raw := strings.TrimSpace(os.Getenv("HERDR_PLUGIN_EVENT_JSON")); raw != "" {
			var parsed any
			if json.Unmarshal([]byte(raw), &parsed) == nil {
				paneID = findJSONStringKey(parsed, "pane_id")
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return client.Call(ctx, ipc.OpHerdrEvent, ipc.HerdrEventArgs{
		Event:  event,
		PaneID: paneID,
	}, nil)
}

func findJSONStringKey(v any, key string) string {
	switch x := v.(type) {
	case map[string]any:
		if s, ok := x[key].(string); ok && s != "" {
			return s
		}
		for _, val := range x {
			if found := findJSONStringKey(val, key); found != "" {
				return found
			}
		}
	case []any:
		for _, item := range x {
			if found := findJSONStringKey(item, key); found != "" {
				return found
			}
		}
	}
	return ""
}

func readMessageText(parts []string) (string, error) {
	if len(parts) > 0 {
		return strings.Join(parts, " "), nil
	}
	fi, err := os.Stdin.Stat()
	if err == nil && (fi.Mode()&os.ModeCharDevice) == 0 {
		raw, err := io.ReadAll(os.Stdin)
		if err != nil {
			return "", fmt.Errorf("read stdin: %w", err)
		}
		text := strings.TrimRight(string(raw), "\r\n")
		if strings.TrimSpace(text) != "" {
			return text, nil
		}
	}
	return "", &exitError{code: 1, msg: "huddle: give the text as an argument or on stdin (heredoc)"}
}

func formatMain(rec ipc.AgentRecord, you string, showSession bool) string {
	youSuffix := ""
	if you != "" && rec.ID == you {
		youSuffix = " (you)"
	}
	var b strings.Builder
	if showSession && rec.Scope != "" {
		fmt.Fprintf(&b, "%s%s  [%s, %s, %s]  %s", rec.ID, youSuffix, rec.Kind, rec.State, rec.Scope, rec.Project)
	} else {
		fmt.Fprintf(&b, "%s%s  [%s, %s]  %s", rec.ID, youSuffix, rec.Kind, rec.State, rec.Project)
	}
	if rec.Charter != "" {
		fmt.Fprintf(&b, "\n    charter: %s", rec.Charter)
	}
	if rec.Doing != "" {
		fmt.Fprintf(&b, "\n    doing:   %s", rec.Doing)
	}
	return b.String()
}

func formatSub(rec ipc.AgentRecord) string {
	turnState := "no turn"
	if rec.Turn != nil && rec.Turn.N > 0 {
		turnState = fmt.Sprintf("turn %d %s %s", rec.Turn.N, rec.Turn.Status, rec.Turn.Took)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s  [%s, %s]  %s", hub.ShortName(rec.ID), rec.Profile, rec.State, turnState)
	if rec.Description != "" {
		fmt.Fprintf(&b, "\n    %s", rec.Description)
	}
	if rec.Doing != "" {
		fmt.Fprintf(&b, "\n    doing: %s", rec.Doing)
	}
	return b.String()
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	return enc.Encode(v)
}

func runMCPURL() error {
	tokenPath, err := paths.TokenPath()
	if err != nil {
		return err
	}
	token, err := mcpserver.LoadOrCreateToken(tokenPath)
	if err != nil {
		return err
	}
	port, err := paths.MCPPort()
	if err != nil {
		return err
	}
	fmt.Printf("http://127.0.0.1:%d/mcp/%s\n", port, token)
	return nil
}

func runMCPBridge() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := client.EnsureDaemon(ctx); err != nil {
		return err
	}

	tokenPath, err := paths.TokenPath()
	if err != nil {
		return err
	}
	token, err := mcpserver.LoadOrCreateToken(tokenPath)
	if err != nil {
		return err
	}
	port, err := paths.MCPPort()
	if err != nil {
		return err
	}

	endpoint := fmt.Sprintf("http://127.0.0.1:%d/mcp", port)
	httpClient := &http.Client{
		Timeout: 60 * time.Second,
	}

	reader := bufio.NewReader(os.Stdin)
	var sessionID string

	for {
		line, readErr := reader.ReadBytes('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return fmt.Errorf("read stdin: %w", readErr)
		}

		payload := bytes.TrimSpace(line)
		if len(payload) > 0 {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
			if err != nil {
				return err
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("User-Agent", "huddle-mcp/"+version.Version)
			if sessionID != "" {
				req.Header.Set("Mcp-Session-Id", sessionID)
			}

			resp, err := httpClient.Do(req)
			if err != nil {
				return fmt.Errorf("post mcp message: %w", err)
			}
			if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
				sessionID = sid
			}
			body, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil {
				return fmt.Errorf("read mcp response: %w", err)
			}

			if resp.StatusCode != http.StatusAccepted {
				trimmed := bytes.TrimSpace(body)
				if len(trimmed) > 0 {
					var compacted bytes.Buffer
					if err := json.Compact(&compacted, trimmed); err == nil {
						compacted.WriteByte('\n')
						if _, err := os.Stdout.Write(compacted.Bytes()); err != nil {
							return fmt.Errorf("write stdout: %w", err)
						}
					} else {
						fmt.Fprintf(os.Stderr, "huddle mcp: HTTP %d: %s\n", resp.StatusCode, oneLine(string(trimmed)))
					}
				}
			}
		}

		if errors.Is(readErr, io.EOF) {
			return nil
		}
	}
}

func dashEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	return strings.TrimSpace(s)
}
