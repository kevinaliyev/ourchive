package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"os"
	"sync"
)

// Handler answers one method. It may keep using c after returning (e.g. to push events for a
// subscription) until c.Context() is done, which happens when the front end disconnects.
type Handler func(ctx context.Context, c *Conn, params json.RawMessage) (any, error)

// Server dispatches requests on accepted connections to registered handlers.
type Server struct {
	name, version string

	mu       sync.RWMutex
	handlers map[string]Handler
}

// NewServer returns a server that answers "hello" with name and version.
func NewServer(name, version string) *Server {
	s := &Server{name: name, version: version, handlers: map[string]Handler{}}
	s.Handle("hello", func(context.Context, *Conn, json.RawMessage) (any, error) {
		return Hello{Protocol: ProtocolVersion, Service: s.name, Version: s.version, PID: os.Getpid()}, nil
	})
	return s
}

// Handle registers h for method, replacing any earlier handler.
func (s *Server) Handle(method string, h Handler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handlers[method] = h
}

// Serve accepts connections until ctx is done or l fails. It closes l when it returns.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	go func() {
		<-ctx.Done()
		_ = l.Close()
	}()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		nc, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.serveConn(ctx, nc)
		}()
	}
}

// Conn is one front end's connection, as seen by handlers.
type Conn struct {
	ctx context.Context
	mu  sync.Mutex
	enc *json.Encoder
}

// Context is done when the front end disconnects or the server stops.
func (c *Conn) Context() context.Context { return c.ctx }

// Send pushes an event to this front end.
func (c *Conn) Send(event string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return c.write(frame{Event: event, Data: raw})
}

func (c *Conn) write(f frame) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.enc.Encode(f)
}

func (s *Server) serveConn(parent context.Context, nc net.Conn) {
	if err := checkPeer(nc); err != nil {
		log.Printf("service socket: %v", err)
		_ = nc.Close()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	go func() {
		<-ctx.Done()
		_ = nc.Close()
	}()
	c := &Conn{ctx: ctx, enc: json.NewEncoder(nc)}
	sc := bufio.NewScanner(nc)
	sc.Buffer(make([]byte, 0, 64<<10), MaxMessage)
	for sc.Scan() {
		var req Request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			_ = c.write(frame{Error: &Error{Code: CodeBadRequest, Message: "invalid JSON"}})
			continue
		}
		_ = c.write(s.call(ctx, c, req))
	}
}

func (s *Server) call(ctx context.Context, c *Conn, req Request) frame {
	if req.V != ProtocolVersion {
		return frame{ID: req.ID, Error: &Error{Code: CodeUnsupportedVersion, Message: "this service speaks protocol version 1"}}
	}
	s.mu.RLock()
	h := s.handlers[req.Method]
	s.mu.RUnlock()
	if h == nil {
		return frame{ID: req.ID, Error: &Error{Code: CodeUnknownMethod, Message: "unknown method " + req.Method}}
	}
	res, err := h(ctx, c, req.Params)
	if err != nil {
		var ie *Error
		if errors.As(err, &ie) {
			return frame{ID: req.ID, Error: ie}
		}
		return frame{ID: req.ID, Error: &Error{Code: CodeFailed, Message: err.Error()}}
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return frame{ID: req.ID, Error: &Error{Code: CodeFailed, Message: "encode result: " + err.Error()}}
	}
	return frame{ID: req.ID, Result: raw}
}
