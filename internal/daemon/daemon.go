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
	"sync"
	"time"

	"github.com/DevriesL/huddle/internal/backend"
	"github.com/DevriesL/huddle/internal/caller"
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

// Run starts the huddle daemon in the foreground and blocks until ctx is
// cancelled or a fatal server error occurs.
func Run(ctx context.Context, cfg Config) error {
	if cfg.Backend == nil {
		cfg.Backend = backend.NewHC()
	}

	if _, err := paths.EnsureRuntimeDir(); err != nil {
		return fmt.Errorf("ensure runtime dir: %w", err)
	}
	if _, err := paths.EnsureConfigDir(); err != nil {
		return fmt.Errorf("ensure config dir: %w", err)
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
	// Holding daemon.lock guarantees no live instance owns this socket path.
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

	startedAt := time.Now()
	mcpURL := fmt.Sprintf("http://%s/mcp", mcpAddr)

	httpSrv := &http.Server{
		Handler: mcpserver.NewHandler(mcpserver.Config{
			Version:   cfg.Version,
			Port:      port,
			Token:     token,
			Backend:   cfg.Backend,
			LogWriter: logDest,
		}),
		ConnContext: func(connCtx context.Context, _ net.Conn) context.Context {
			return caller.WithConnCache(connCtx)
		},
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          log.New(logDest, "http ", log.LstdFlags),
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
		ipcErrCh <- serveIPC(ctx, unixLn, ipcState{
			pid:        os.Getpid(),
			version:    cfg.Version,
			startedAt:  startedAt,
			socketPath: sockPath,
			mcpURL:     mcpURL,
			backend:    cfg.Backend,
		})
	}()

	logLine("started pid=%d version=%s sock=%s mcp=%s", os.Getpid(), cfg.Version, sockPath, mcpURL)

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

func handleIPCConn(ctx context.Context, conn net.Conn, st ipcState) {
	defer func() {
		_ = conn.Close()
	}()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))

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

	resp := dispatchIPC(ctx, req, st)
	_ = ipc.WriteMessage(conn, resp)
}

func dispatchIPC(ctx context.Context, req ipc.Request, st ipcState) ipc.Response {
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

	default:
		return errResponse("unknown_op", fmt.Sprintf("unknown operation %q", req.Op))
	}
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
