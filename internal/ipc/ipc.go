// Package ipc is the local connection between Ourchive's per-user background service and its
// front ends (the app window, the CLI). It is one AF_UNIX socket per user, on every OS, carrying
// newline-delimited JSON:
//
//	request   {"v":1,"id":7,"method":"status","params":{…}}
//	response  {"id":7,"result":{…}}  or  {"id":7,"error":{"code":"…","message":"…"}}
//	event     {"event":"status","data":{…}}   (pushed by the service, e.g. after "subscribe")
//
// A request can also switch its connection to another protocol (Server.HandleUpgrade,
// DialUpgrade); the service's hub proxy carries HTTP that way.
//
// Access control is the socket's location: a directory only the user can open, and a 0600 socket
// where the OS honours file modes.
package ipc

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// ProtocolVersion is the version every request carries in "v".
const ProtocolVersion = 1

// MaxMessage bounds one JSON line in either direction.
const MaxMessage = 4 << 20

// ErrServiceRunning is returned by Listen when another service already answers on the socket.
var ErrServiceRunning = errors.New("an Ourchive service is already running for this user")

// ErrNoService is returned by Dial when nothing listens on the socket.
var ErrNoService = errors.New("no Ourchive service is running for this user")

// Request is one call from a front end.
type Request struct {
	V      int             `json:"v"`
	ID     uint64          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Error is a failed call. Code is stable for programs; Message is for people.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Standard error codes.
const (
	CodeUnknownMethod      = "unknown_method"
	CodeUnsupportedVersion = "unsupported_version"
	CodeBadRequest         = "bad_request"
	CodeFailed             = "failed"
)

// Event is a message the service pushes without a request.
type Event struct {
	Event string          `json:"event"`
	Data  json.RawMessage `json:"data,omitempty"`
}

// frame is anything the service writes: a response (ID set, or an error) or an event.
type frame struct {
	ID     uint64          `json:"id,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
	Event  string          `json:"event,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
}

// Hello is the built-in "hello" method's result.
type Hello struct {
	Protocol int    `json:"protocol"`
	Service  string `json:"service"`
	Version  string `json:"version"`
	PID      int    `json:"pid"`
}

// DefaultSocketPath is the per-user socket:
//   - Windows: %LOCALAPPDATA%\Ourchive\service.sock
//   - macOS: ~/Library/Application Support/Ourchive/service.sock
//   - elsewhere: $XDG_RUNTIME_DIR/ourchive/service.sock, or ~/.config/ourchive/service.sock
func DefaultSocketPath() string {
	switch runtime.GOOS {
	case "windows":
		if dir := os.Getenv("LOCALAPPDATA"); dir != "" {
			return filepath.Join(dir, "Ourchive", "service.sock")
		}
	case "darwin":
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, "Library", "Application Support", "Ourchive", "service.sock")
		}
	default:
		if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
			return filepath.Join(dir, "ourchive", "service.sock")
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".config", "ourchive", "service.sock")
}

// Listen opens the service socket at path. A socket file left behind by a crashed service is
// replaced; a live service makes it fail with ErrServiceRunning.
func Listen(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); err == nil {
		if c, err := net.DialTimeout("unix", path, 500*time.Millisecond); err == nil {
			_ = c.Close()
			return nil, ErrServiceRunning
		}
		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("remove stale socket: %w", err)
		}
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0o600); err != nil {
			_ = l.Close()
			return nil, err
		}
	}
	return l, nil
}

// errTooLong is returned by readLine for a line over the limit.
var errTooLong = errors.New("ipc: message too long")

// readLine reads one newline-terminated message of at most max bytes, without the newline. A last
// message without a newline is returned before io.EOF.
func readLine(r *bufio.Reader, max int) ([]byte, error) {
	var line []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(line)+len(chunk) > max+1 {
			return nil, errTooLong
		}
		line = append(line, chunk...)
		switch {
		case err == nil:
			return line[:len(line)-1], nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && len(line) > 0:
			return line, nil
		default:
			return nil, err
		}
	}
}

// bufferedConn is a connection whose first bytes may already sit in r, after a protocol switch.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }
