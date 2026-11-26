package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"time"

	"github.com/DevriesL/huddle/internal/ipc"
	"github.com/DevriesL/huddle/internal/paths"
)

const (
	dialTimeout  = 500 * time.Millisecond
	startTimeout = 5 * time.Second
	pollInterval = 50 * time.Millisecond
)

// Call sends an IPC request to the daemon, auto-starting it detached if no
// daemon is currently answering on the unix socket.
func Call(ctx context.Context, op string, args any, out any) error {
	sockPath, err := paths.SocketPath()
	if err != nil {
		return err
	}

	rawArgs, err := marshalArgs(args)
	if err != nil {
		return err
	}

	req := ipc.Request{
		Op:   op,
		Args: rawArgs,
		From: ipc.CurrentFrom(),
	}

	resp, dialErr, callErr := sendOnce(ctx, sockPath, req)
	if dialErr != nil {
		if err := startDaemon(); err != nil {
			return fmt.Errorf("start daemon: %w", err)
		}
		resp, callErr = waitAndSend(ctx, sockPath, req)
	}
	if callErr != nil {
		return callErr
	}
	if !resp.OK {
		if resp.Error != nil {
			return resp.Error
		}
		return fmt.Errorf("daemon returned error for %q", op)
	}
	if out != nil && len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, out); err != nil {
			return fmt.Errorf("decode %q response: %w", op, err)
		}
	}
	return nil
}

// EnsureDaemon makes sure the local huddle daemon is running and answering
// requests, starting it detached if necessary.
func EnsureDaemon(ctx context.Context) error {
	var st ipc.StatusResult
	return Call(ctx, ipc.OpStatus, nil, &st)
}

func waitAndSend(ctx context.Context, sockPath string, req ipc.Request) (ipc.Response, error) {
	deadline := time.Now().Add(startTimeout)
	var lastErr error
	for {
		resp, dialErr, callErr := sendOnce(ctx, sockPath, req)
		if dialErr == nil {
			return resp, callErr
		}
		lastErr = dialErr

		if time.Now().After(deadline) {
			return ipc.Response{}, fmt.Errorf("daemon did not answer on %s within %s: %w", sockPath, startTimeout, lastErr)
		}
		select {
		case <-ctx.Done():
			return ipc.Response{}, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

func sendOnce(ctx context.Context, sockPath string, req ipc.Request) (resp ipc.Response, dialErr error, callErr error) {
	var d net.Dialer
	d.Timeout = dialTimeout
	conn, err := d.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return ipc.Response{}, err, nil
	}
	defer func() {
		_ = conn.Close()
	}()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	}

	if err := ipc.WriteMessage(conn, req); err != nil {
		return ipc.Response{}, nil, fmt.Errorf("write request: %w", err)
	}
	if err := ipc.ReadMessage(conn, &resp); err != nil {
		return ipc.Response{}, nil, fmt.Errorf("read response: %w", err)
	}
	return resp, nil, nil
}

func startDaemon() error {
	if _, err := paths.EnsureRuntimeDir(); err != nil {
		return err
	}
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

	devNull, err := os.OpenFile(os.DevNull, os.O_RDONLY, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", os.DevNull, err)
	}
	defer func() {
		_ = devNull.Close()
	}()

	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable path: %w", err)
	}

	cmd := exec.Command(exe, "daemon")
	cmd.Stdin = devNull
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = detachedSysProcAttr()

	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	return nil
}

func marshalArgs(args any) (json.RawMessage, error) {
	if args == nil {
		return nil, nil
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	return raw, nil
}
