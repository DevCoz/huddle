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

func main() {
	if len(os.Args) < 2 {
		printUsage(os.Stderr)
		os.Exit(2)
	}

	var err error
	switch os.Args[1] {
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
	case "help", "-h", "--help":
		printUsage(os.Stdout)
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n\n", os.Args[1])
		printUsage(os.Stderr)
		os.Exit(2)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "huddle %s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: huddle <command>")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "commands:")
	fmt.Fprintln(w, "  version    print huddle version")
	fmt.Fprintln(w, "  daemon     run the huddle daemon in the foreground")
	fmt.Fprintln(w, "  status     show daemon status (starts daemon if not running)")
	fmt.Fprintln(w, "  agents     list live hc terminals/agents")
	fmt.Fprintln(w, "  mcp-url    print the MCP URL with auth token in the path")
	fmt.Fprintln(w, "  mcp        stdio-to-HTTP JSON-RPC bridge for desktop MCP clients")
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
