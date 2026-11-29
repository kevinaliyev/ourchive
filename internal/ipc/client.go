package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Client is a front end's connection to the service.
type Client struct {
	nc     net.Conn
	enc    *json.Encoder
	encMu  sync.Mutex
	nextID atomic.Uint64

	mu      sync.Mutex
	pending map[uint64]chan frame
	err     error

	events chan Event
	done   chan struct{}
}

// Dial connects to the service socket at path. It returns ErrNoService when nothing listens.
func Dial(ctx context.Context, path string) (*Client, error) {
	var d net.Dialer
	nc, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, errors.Join(ErrNoService, err)
	}
	c := &Client{
		nc:      nc,
		enc:     json.NewEncoder(nc),
		pending: map[uint64]chan frame{},
		events:  make(chan Event, 64),
		done:    make(chan struct{}),
	}
	go c.read()
	return c, nil
}

// DialUpgrade connects to the service at path and switches the connection to another protocol
// with method (see Server.HandleUpgrade). The connection it returns carries only that protocol.
func DialUpgrade(ctx context.Context, path, method string) (net.Conn, error) {
	var d net.Dialer
	nc, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, errors.Join(ErrNoService, err)
	}
	// Abort the exchange below if ctx ends; the connection is the caller's once it succeeds.
	stop := context.AfterFunc(ctx, func() { _ = nc.SetDeadline(time.Unix(1, 0)) })
	conn, err := upgrade(nc, method)
	if !stop() {
		err = errors.Join(ctx.Err(), err)
	}
	if err != nil {
		_ = nc.Close()
		return nil, err
	}
	return conn, nil
}

func upgrade(nc net.Conn, method string) (net.Conn, error) {
	if err := json.NewEncoder(nc).Encode(Request{V: ProtocolVersion, ID: 1, Method: method}); err != nil {
		return nil, err
	}
	r := bufio.NewReader(nc)
	line, err := readLine(r, 64<<10)
	if err != nil {
		return nil, err
	}
	var f frame
	if err := json.Unmarshal(line, &f); err != nil {
		return nil, errors.New("ipc: unexpected reply to " + method)
	}
	if f.Error != nil {
		return nil, f.Error
	}
	return &bufferedConn{Conn: nc, r: r}, nil
}

// Events delivers events the service pushes. It is closed when the connection ends. Events are
// dropped if the channel is full, so a slow reader sees the latest state, not every change.
func (c *Client) Events() <-chan Event { return c.events }

// Close ends the connection.
func (c *Client) Close() error { return c.nc.Close() }

// Call invokes method with params and decodes the result into result (which may be nil).
func (c *Client) Call(ctx context.Context, method string, params, result any) error {
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		raw = b
	}
	id := c.nextID.Add(1)
	ch := make(chan frame, 1)
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return err
	}
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	c.encMu.Lock()
	err := c.enc.Encode(Request{V: ProtocolVersion, ID: id, Method: method, Params: raw})
	c.encMu.Unlock()
	if err != nil {
		return err
	}
	select {
	case f, ok := <-ch:
		if !ok {
			return c.closedErr()
		}
		if f.Error != nil {
			return f.Error
		}
		if result != nil && len(f.Result) > 0 {
			return json.Unmarshal(f.Result, result)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) closedErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	return net.ErrClosed
}

func (c *Client) read() {
	sc := bufio.NewScanner(c.nc)
	sc.Buffer(make([]byte, 0, 64<<10), MaxMessage)
	for sc.Scan() {
		var f frame
		if err := json.Unmarshal(sc.Bytes(), &f); err != nil {
			continue
		}
		if f.Event != "" {
			select {
			case c.events <- Event{Event: f.Event, Data: f.Data}:
			default:
			}
			continue
		}
		c.mu.Lock()
		ch := c.pending[f.ID]
		c.mu.Unlock()
		if ch != nil {
			ch <- f
		}
	}
	err := sc.Err()
	if err == nil {
		err = net.ErrClosed
	}
	c.mu.Lock()
	c.err = err
	for id, ch := range c.pending {
		close(ch)
		delete(c.pending, id)
	}
	c.mu.Unlock()
	close(c.events)
	close(c.done)
}
