package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/DevriesL/huddle/internal/backend"
	"github.com/DevriesL/huddle/internal/caller"
	"github.com/DevriesL/huddle/internal/hub"
	"github.com/DevriesL/huddle/internal/ipc"
	"github.com/DevriesL/huddle/internal/mcpserver"
	"github.com/DevriesL/huddle/internal/paths"
	"github.com/gofrs/flock"
)

// Config configures the huddle daemon.
type Config struct {
	Version string
	Backend backend.Backend
}

type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// ScrubEnvironment removes terminal/agent identity variables so commands spawned
// by the daemon (notably `hc send` and `hc run`) are never tagged with an agent's
// `<hc from="tN">` or parented under whichever terminal launched the daemon.
func ScrubEnvironment() {
	for _, kv := range os.Environ() {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if key == "HC_TERMINAL_ID" || key == "HUDDLE_ID" || strings.HasPrefix(key, "HERDR_") {
			_ = os.Unsetenv(key)
		}
	}
}

// Run starts the huddle daemon in the foreground and blocks until ctx is
// cancelled or a fatal server error occurs.
func Run(ctx context.Context, cfg Config) error {
	ScrubEnvironment()

	if cfg.Backend == nil {
		cfg.Backend = backend.NewMulti()
	}

	if _, err := paths.EnsureRuntimeDir(); err != nil {
		return fmt.Errorf("ensure runtime dir: %w", err)
	}
	if _, err := paths.EnsureConfigDir(); err != nil {
		return fmt.Errorf("ensure config dir: %w", err)
	}
	relayDir, err := paths.EnsureRelayDir()
	if err != nil {
		return fmt.Errorf("ensure relay dir: %w", err)
	}

	lockPath, err := paths.LockPath()
	if err != nil {
		return err
	}
	fl := flock.New(lockPath)
	locked, err := fl.TryLock()
	if err != nil {
		return fmt.Errorf("acquire daemon lock %s: %w", lockPath, err)
	}
	if !locked {
		return fmt.Errorf("huddle daemon is already running (lock held: %s)", lockPath)
	}
	defer func() {
		_ = fl.Unlock()
	}()

	logPath, err := paths.LogPath()
	if err != nil {
		return err
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open daemon log %s: %w", logPath, err)
	}
	defer func() {
		_ = logFile.Close()
	}()

	logDest := chooseLogWriter(logFile)
	logLine := func(format string, args ...any) {
		msg := fmt.Sprintf("%s daemon %s\n", time.Now().Format(time.RFC3339), fmt.Sprintf(format, args...))
		_, _ = io.WriteString(logDest, msg)
	}

	port, err := paths.MCPPort()
	if err != nil {
		return err
	}
	tokenPath, err := paths.TokenPath()
	if err != nil {
		return err
	}
	token, err := mcpserver.LoadOrCreateToken(tokenPath)
	if err != nil {
		return fmt.Errorf("load mcp token: %w", err)
	}

	mainsPath, err := paths.MainsPath()
	if err != nil {
		return err
	}
	deliveriesPath, err := paths.DeliveriesPath()
	if err != nil {
		return err
	}
	questionsDir, err := paths.QuestionsDir()
	if err != nil {
		return err
	}
	turnsDir, err := paths.TurnsDir()
	if err != nil {
		return err
	}
	resultsDir, err := paths.ResultsDir()
	if err != nil {
		return err
	}
	opsDir, err := paths.OpsDir()
	if err != nil {
		return err
	}

	mcpAddr := fmt.Sprintf("127.0.0.1:%d", port)
	mcpLn, err := net.Listen("tcp", mcpAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", mcpAddr, err)
	}
	defer func() {
		_ = mcpLn.Close()
	}()

	sockPath, err := paths.SocketPath()
	if err != nil {
		return err
	}
	_ = os.Remove(sockPath)
	unixLn, err := net.Listen("unix", sockPath)
	if err != nil {
		return fmt.Errorf("listen on unix socket %s: %w", sockPath, err)
	}
	_ = os.Chmod(sockPath, 0o600)
	defer func() {
		_ = unixLn.Close()
		_ = os.Remove(sockPath)
	}()

	h := hub.New(hub.Config{
		Backend:        cfg.Backend,
		MainsPath:      mainsPath,
		DeliveriesPath: deliveriesPath,
		QuestionsDir:   questionsDir,
		TurnsDir:       turnsDir,
		ResultsDir:     resultsDir,
		OpsDir:         opsDir,
		Logf:           logLine,
	})
	if envSessions := strings.TrimSpace(os.Getenv("HUDDLE_HERDR_SESSION")); envSessions != "" {
		for _, part := range strings.Split(envSessions, ",") {
			if s := strings.TrimSpace(part); s != "" {
				h.EnsureHerdrSession(s)
			}
		}
	}
	h.Start(ctx)

	startedAt := time.Now()
	mcpURL := fmt.Sprintf("http://%s/mcp", mcpAddr)

	httpSrv := &http.Server{
		Handler: mcpserver.NewHandler(mcpserver.Config{
			Version:   cfg.Version,
			Port:      port,
			Token:     token,
			Hub:       h,
			LogWriter: logDest,
		}),
		ConnContext: func(connCtx context.Context, _ net.Conn) context.Context {
			return caller.WithConnCache(connCtx)
		},
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          log.New(logDest, "http ", log.LstdFlags),
	}

	st := ipcState{
		pid:        os.Getpid(),
		version:    cfg.Version,
		startedAt:  startedAt,
		socketPath: sockPath,
		mcpURL:     mcpURL,
		backend:    cfg.Backend,
		hub:        h,
		logf:       logLine,
	}

	httpErrCh := make(chan error, 1)
	go func() {
		if err := httpSrv.Serve(mcpLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			httpErrCh <- err
		}
		close(httpErrCh)
	}()

	ipcErrCh := make(chan error, 1)
	go func() {
		ipcErrCh <- serveIPC(ctx, unixLn, st)
	}()

	go serveRelay(ctx, relayDir, st)

	logLine("started pid=%d version=%s sock=%s relay=%s mcp=%s", os.Getpid(), cfg.Version, sockPath, relayDir, mcpURL)

	var runErr error
	select {
	case <-ctx.Done():
	case err := <-httpErrCh:
		if err != nil {
			runErr = fmt.Errorf("mcp http server: %w", err)
		}
	case err := <-ipcErrCh:
		if err != nil {
			runErr = fmt.Errorf("ipc socket server: %w", err)
		}
	}

	_ = unixLn.Close()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)

	logLine("stopped pid=%d", os.Getpid())
	return runErr
}

type ipcState struct {
	pid        int
	version    string
	startedAt  time.Time
	socketPath string
	mcpURL     string
	backend    backend.Backend
	hub        *hub.Hub
	logf       func(format string, args ...any)
}

func serveIPC(ctx context.Context, ln net.Listener, st ipcState) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return nil
			}
			return err
		}
		go handleIPCConn(ctx, conn, st)
	}
}

func isLongWaitOp(op string) bool {
	switch op {
	case ipc.OpAsk, ipc.OpSpawn, ipc.OpSend, ipc.OpWait:
		return true
	default:
		return false
	}
}

func handleIPCConn(ctx context.Context, conn net.Conn, st ipcState) {
	defer func() {
		_ = conn.Close()
	}()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))

	var req ipc.Request
	if err := ipc.ReadMessage(conn, &req); err != nil {
		if errors.Is(err, io.EOF) {
			return
		}
		_ = ipc.WriteMessage(conn, ipc.Response{
			OK: false,
			Error: &ipc.Error{
				Code:    "bad_request",
				Message: err.Error(),
			},
		})
		return
	}
	_ = conn.SetDeadline(time.Time{})

	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Detect client disconnect during long synchronous waits (ask, spawn, send, wait).
	if isLongWaitOp(req.Op) {
		go func() {
			var buf [1]byte
			_, err := conn.Read(buf[:])
			if err != nil {
				cancel()
			}
		}()
	}

	resp := dispatchIPC(reqCtx, req, st)
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_ = ipc.WriteMessage(conn, resp)
}

func dispatchIPC(ctx context.Context, req ipc.Request, st ipcState) ipc.Response {
	via := req.Via
	if via == "" {
		via = ipc.ViaCLI
	}
	if st.hub != nil {
		st.hub.LearnCallerSession(req.From)
	}

	switch req.Op {
	case ipc.OpStatus:
		res := ipc.StatusResult{
			PID:           st.pid,
			Version:       st.version,
			StartedAt:     st.startedAt,
			UptimeSeconds: int64(time.Since(st.startedAt).Seconds()),
			SocketPath:    st.socketPath,
			MCPURL:        st.mcpURL,
		}
		return okResponse(res)

	case ipc.OpAgents:
		reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		terminals, err := st.backend.List(reqCtx)
		if err != nil {
			return errResponse("backend_error", err.Error())
		}
		if terminals == nil {
			terminals = []backend.Terminal{}
		}
		return okResponse(ipc.AgentsResult{Agents: terminals})

	case ipc.OpMe:
		var args ipc.MeArgs
		if len(req.Args) > 0 {
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return errResponse("bad_request", err.Error())
			}
		}
		reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		res, err := st.hub.Me(reqCtx, req.From, args)
		if err != nil {
			return mapHubError(err)
		}
		return okResponse(res)

	case ipc.OpPeers:
		var args ipc.PeersArgs
		if len(req.Args) > 0 {
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return errResponse("bad_request", err.Error())
			}
		}
		reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		res, err := st.hub.Peers(reqCtx, req.From, args)
		if err != nil {
			return mapHubError(err)
		}
		return okResponse(res)

	case ipc.OpTell:
		var args ipc.TellArgs
		if len(req.Args) > 0 {
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return errResponse("bad_request", err.Error())
			}
		}
		reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		res, err := st.hub.Tell(reqCtx, req.From, via, args)
		if err != nil {
			return mapHubError(err)
		}
		return okResponse(res)

	case ipc.OpAsk:
		var args ipc.AskArgs
		if len(req.Args) > 0 {
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return errResponse("bad_request", err.Error())
			}
		}
		res, err := st.hub.Ask(ctx, req.From, via, args)
		if err != nil {
			return mapHubError(err)
		}
		return okResponse(res)

	case ipc.OpReply:
		var args ipc.ReplyArgs
		if len(req.Args) > 0 {
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return errResponse("bad_request", err.Error())
			}
		}
		reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		res, err := st.hub.Reply(reqCtx, req.From, via, args)
		if err != nil {
			return mapHubError(err)
		}
		return okResponse(res)

	case ipc.OpProfiles:
		res, err := st.hub.Profiles(ctx)
		if err != nil {
			return mapHubError(err)
		}
		return okResponse(res)

	case ipc.OpSpawn:
		var args ipc.SpawnArgs
		if len(req.Args) > 0 {
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return errResponse("bad_request", err.Error())
			}
		}
		res, err := st.hub.Spawn(ctx, req.From, args)
		if err != nil {
			return mapHubError(err)
		}
		return okResponse(res)

	case ipc.OpSend:
		var args ipc.SendArgs
		if len(req.Args) > 0 {
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return errResponse("bad_request", err.Error())
			}
		}
		res, err := st.hub.Send(ctx, req.From, args)
		if err != nil {
			return mapHubError(err)
		}
		return okResponse(res)

	case ipc.OpWait:
		var args ipc.WaitArgs
		if len(req.Args) > 0 {
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return errResponse("bad_request", err.Error())
			}
		}
		res, err := st.hub.Wait(ctx, req.From, args)
		if err != nil {
			return mapHubError(err)
		}
		return okResponse(res)

	case ipc.OpResult:
		var args ipc.ResultArgs
		if len(req.Args) > 0 {
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return errResponse("bad_request", err.Error())
			}
		}
		reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		res, err := st.hub.Result(reqCtx, req.From, args)
		if err != nil {
			return mapHubError(err)
		}
		return okResponse(res)

	case ipc.OpSteer:
		var args ipc.SteerArgs
		if len(req.Args) > 0 {
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return errResponse("bad_request", err.Error())
			}
		}
		reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if err := st.hub.Steer(reqCtx, req.From, args); err != nil {
			return mapHubError(err)
		}
		return okResponse(struct{}{})

	case ipc.OpStop:
		var args ipc.NameArgs
		if len(req.Args) > 0 {
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return errResponse("bad_request", err.Error())
			}
		}
		reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if err := st.hub.Stop(reqCtx, req.From, args); err != nil {
			return mapHubError(err)
		}
		return okResponse(struct{}{})

	case ipc.OpClose:
		var args ipc.NameArgs
		if len(req.Args) > 0 {
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return errResponse("bad_request", err.Error())
			}
		}
		reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		res, err := st.hub.Close(reqCtx, req.From, args)
		if err != nil {
			return mapHubError(err)
		}
		return okResponse(res)

	case ipc.OpLs:
		reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		res, err := st.hub.ListSubs(reqCtx, req.From)
		if err != nil {
			return mapHubError(err)
		}
		return okResponse(res)

	case ipc.OpPeek:
		var args ipc.PeekArgs
		if len(req.Args) > 0 {
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return errResponse("bad_request", err.Error())
			}
		}
		reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		res, err := st.hub.Peek(reqCtx, req.From, args)
		if err != nil {
			return mapHubError(err)
		}
		return okResponse(res)

	case ipc.OpAnswer:
		var args ipc.AnswerArgs
		if len(req.Args) > 0 {
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return errResponse("bad_request", err.Error())
			}
		}
		reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		res, err := st.hub.Answer(reqCtx, req.From, args)
		if err != nil {
			return mapHubError(err)
		}
		return okResponse(res)

	case ipc.OpStartMain:
		var args ipc.StartMainArgs
		if len(req.Args) > 0 {
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return errResponse("bad_request", err.Error())
			}
		}
		reqCtx, cancel := context.WithTimeout(ctx, 130*time.Second)
		defer cancel()
		res, err := st.hub.StartMain(reqCtx, req.From, hub.StartMainOptions{
			CLI:     args.CLI,
			Profile: args.Profile,
			Backend: args.Backend,
			Session: args.Session,
			Dir:     args.Dir,
			Prompt:  args.Prompt,
			Name:    args.Name,
			FromMCP: false,
		})
		if err != nil {
			return mapHubError(err)
		}
		return okResponse(res)

	case ipc.OpHerdrEvent:
		var args ipc.HerdrEventArgs
		if len(req.Args) > 0 {
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return errResponse("bad_request", err.Error())
			}
		}
		reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if err := st.hub.HandleHerdrHook(reqCtx, req.From, args); err != nil {
			return mapHubError(err)
		}
		return okResponse(struct{}{})

	default:
		return errResponse("unknown_op", fmt.Sprintf("unknown operation %q", req.Op))
	}
}

func mapHubError(err error) ipc.Response {
	var ref *hub.RefusedError
	if errors.As(err, &ref) {
		return errResponse("refused", ref.Message)
	}
	return errResponse("internal_error", err.Error())
}

func okResponse(v any) ipc.Response {
	raw, err := json.Marshal(v)
	if err != nil {
		return errResponse("internal_error", err.Error())
	}
	return ipc.Response{
		OK:     true,
		Result: raw,
	}
}

func errResponse(code, msg string) ipc.Response {
	return ipc.Response{
		OK: false,
		Error: &ipc.Error{
			Code:    code,
			Message: msg,
		},
	}
}

func chooseLogWriter(logFile *os.File) io.Writer {
	stderrStat, err1 := os.Stderr.Stat()
	logStat, err2 := logFile.Stat()
	if err1 == nil && err2 == nil && os.SameFile(stderrStat, logStat) {
		return &syncWriter{w: logFile}
	}
	return &syncWriter{w: io.MultiWriter(os.Stderr, logFile)}
}
