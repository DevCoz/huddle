package client

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/DevriesL/huddle/internal/ipc"
	"github.com/DevriesL/huddle/internal/paths"
)

const (
	dialTimeout        = 500 * time.Millisecond
	startTimeout       = 5 * time.Second
	pollInterval       = 50 * time.Millisecond
	relayPollInterval  = 100 * time.Millisecond
	relayClaimDeadline = 5 * time.Second
)

// Call sends an IPC request to the daemon over the local unix socket,
// auto-starting the daemon detached if no daemon answers. If connecting to the
// socket fails with a permission error (sandboxed agent), Call automatically
// falls back to the file-based relay in RelayDir and sets Via="relay".
func Call(ctx context.Context, op string, args any, out any) error {
	return CallAs(ctx, ipc.CurrentFrom(), op, args, out)
}

// CallAs sends an IPC request to the daemon with an explicit FromInfo identity.
func CallAs(ctx context.Context, from ipc.FromInfo, op string, args any, out any) error {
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
		From: from,
	}

	var resp ipc.Response
	var callErr error

	resp, dialErr, callErr := sendOnce(ctx, sockPath, req)
	if dialErr != nil {
		if isPermissionError(dialErr) {
			resp, callErr = callRelay(ctx, req)
		} else {
			if startErr := startDaemon(); startErr != nil {
				if isPermissionError(startErr) {
					resp, callErr = callRelay(ctx, req)
				} else {
					return fmt.Errorf("start daemon: %w", startErr)
				}
			} else {
				resp, callErr = waitAndSend(ctx, sockPath, req)
			}
		}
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

func isPermissionError(err error) bool {
	return errors.Is(err, os.ErrPermission) ||
		errors.Is(err, syscall.EPERM) ||
		errors.Is(err, syscall.EACCES)
}

func callRelay(ctx context.Context, req ipc.Request) (ipc.Response, error) {
	relayDir, err := paths.RelayDir()
	if err != nil {
		return ipc.Response{}, err
	}
	if err := os.MkdirAll(relayDir, 0o700); err != nil {
		return ipc.Response{}, fmt.Errorf("open relay dir %s: %w", relayDir, err)
	}

	req.Via = ipc.ViaRelay
	data, err := json.Marshal(req)
	if err != nil {
		return ipc.Response{}, err
	}
	data = append(data, '\n')

	id := newRelayID()
	tmpPath := filepath.Join(relayDir, "."+id+".req.tmp")
	reqPath := filepath.Join(relayDir, id+".req.json")
	respPath := filepath.Join(relayDir, id+".resp.json")

	if err := os.WriteFile(tmpPath, data, 0o600); err != nil {
		return ipc.Response{}, fmt.Errorf("write relay request: %w", err)
	}
	if err := os.Rename(tmpPath, reqPath); err != nil {
		_ = os.Remove(tmpPath)
		return ipc.Response{}, fmt.Errorf("publish relay request: %w", err)
	}

	sentAt := time.Now()
	ticker := time.NewTicker(relayPollInterval)
	defer ticker.Stop()

	for {
		raw, readErr := os.ReadFile(respPath)
		if readErr == nil {
			_ = os.Remove(respPath)
			var resp ipc.Response
			if err := json.Unmarshal(raw, &resp); err != nil {
				return ipc.Response{}, fmt.Errorf("decode relay response: %w", err)
			}
			return resp, nil
		}

		// If the request file is still sitting unclaimed after relayClaimDeadline,
		// no daemon is watching this relay directory.
		if time.Since(sentAt) >= relayClaimDeadline {
			if _, statErr := os.Stat(reqPath); statErr == nil {
				_ = os.Remove(reqPath)
				return ipc.Response{}, fmt.Errorf(
					"this sandbox cannot reach the daemon socket and no huddle daemon picked up the relay request in %s",
					relayDir,
				)
			}
		}

		select {
		case <-ctx.Done():
			_ = os.Remove(reqPath)
			return ipc.Response{}, ctx.Err()
		case <-ticker.C:
		}
	}
}

func newRelayID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "r-" + hex.EncodeToString(b[:])
}

func waitAndSend(ctx context.Context, sockPath string, req ipc.Request) (ipc.Response, error) {
	deadline := time.Now().Add(startTimeout)
	var lastErr error
	for {
		resp, dialErr, callErr := sendOnce(ctx, sockPath, req)
		if dialErr == nil {
			return resp, callErr
		}
		if isPermissionError(dialErr) {
			return callRelay(ctx, req)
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

	// Respect ctx cancellation cleanly even when waiting indefinitely (e.g. `huddle ask`).
	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer stopCancel()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}

	if err := ipc.WriteMessage(conn, req); err != nil {
		if ctx.Err() != nil {
			return ipc.Response{}, nil, ctx.Err()
		}
		return ipc.Response{}, nil, fmt.Errorf("write request: %w", err)
	}
	if err := ipc.ReadMessage(conn, &resp); err != nil {
		if ctx.Err() != nil {
			return ipc.Response{}, nil, ctx.Err()
		}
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
