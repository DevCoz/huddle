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
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/DevriesL/huddle/internal/client"
	"github.com/DevriesL/huddle/internal/daemon"
	"github.com/DevriesL/huddle/internal/ipc"
	"github.com/DevriesL/huddle/internal/mcpserver"
	"github.com/DevriesL/huddle/internal/paths"
)

// Version is set at build time via -ldflags "-X main.Version=...".
var Version = "2.0.0-dev"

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
		fmt.Println(Version)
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
	case "version", "help", "daemon", "mcp-url", "mcp":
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
	fmt.Fprintln(w, "  version                                   print huddle version")
	fmt.Fprintln(w, "  daemon                                    run the huddle daemon in the foreground")
	fmt.Fprintln(w, "  status                                    show daemon status (starts daemon if not running)")
	fmt.Fprintln(w, "  agents                                    list live hc terminals/agents")
	fmt.Fprintln(w, "  me [--charter X] [--doing X] [--json]     show or set your charter and what you are doing")
	fmt.Fprintln(w, "  peers [words...] [--json]                 list main agents and their charters")
	fmt.Fprintln(w, "  find <words...> [--json]                  find main agents matching words")
	fmt.Fprintln(w, "  tell <to> [text...]                       send a one-way message to a main agent")
	fmt.Fprintln(w, "  ask <to> [text...] [--no-wait] [--timeout S]  ask a main agent and wait for its reply")
	fmt.Fprintln(w, "  reply <qid> [text...]                     answer a question addressed to you")
	fmt.Fprintln(w, "  mcp-url                                   print the MCP URL with auth token in the path")
	fmt.Fprintln(w, "  mcp                                       stdio-to-HTTP JSON-RPC bridge for desktop MCP clients")
}

func runDaemon() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return daemon.Run(ctx, daemon.Config{Version: Version})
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
	fmt.Println(formatMain(rec, rec.ID))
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
	lines := make([]string, 0, len(res.Agents))
	for _, a := range res.Agents {
		lines = append(lines, formatMain(a, res.You))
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

func formatMain(rec ipc.AgentRecord, you string) string {
	youSuffix := ""
	if you != "" && rec.ID == you {
		youSuffix = " (you)"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s%s  [%s, %s]  %s", rec.ID, youSuffix, rec.Kind, rec.State, rec.Project)
	if rec.Charter != "" {
		fmt.Fprintf(&b, "\n    charter: %s", rec.Charter)
	}
	if rec.Doing != "" {
		fmt.Fprintf(&b, "\n    doing:   %s", rec.Doing)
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
			req.Header.Set("User-Agent", "huddle-mcp/"+Version)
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
