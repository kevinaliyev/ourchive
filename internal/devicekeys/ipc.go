package devicekeys

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ourchive/ourchive/internal/hubaddr"
	"github.com/ourchive/ourchive/internal/ipc"
)

// Methods the app's background service offers over internal/ipc (protocol version 1):
//
//	device.ensure                  -> {"ok": true}
//	device.pubkey    {hub_id}      -> {pubkey}
//	device.certify   {cert}        -> {"ok": true}
//	device.forget    {hub_url}     -> {"ok": true}
//	device.hubs                    -> [HubView]
//	device.sign-in   {hub_url}     -> {expires}
//	device.subscribe               -> {"ok": true}, then "keys" events (no data) on every change
//
// Errors: "no_cert", "no_device", "hub_changed", or "hub_<status>" for a hub's refusal.
const (
	MethodEnsure    = "device.ensure"
	MethodPubkey    = "device.pubkey"
	MethodCertify   = "device.certify"
	MethodForget    = "device.forget"
	MethodHubs      = "device.hubs"
	MethodSignIn    = "device.sign-in"
	MethodSubscribe = "device.subscribe"
	// EventKeys is pushed after sessions or certificates change.
	EventKeys = "keys"
)

// Register adds the device methods for k to srv.
func Register(srv *ipc.Server, k *Keeper) {
	ok := map[string]bool{"ok": true}
	srv.Handle(MethodEnsure, func(ctx context.Context, _ *ipc.Conn, _ json.RawMessage) (any, error) {
		if err := k.Ensure(ctx); err != nil {
			return nil, toIPC(err)
		}
		return ok, nil
	})
	srv.Handle(MethodPubkey, func(ctx context.Context, _ *ipc.Conn, params json.RawMessage) (any, error) {
		var req struct {
			HubID string `json:"hub_id"`
		}
		if err := json.Unmarshal(params, &req); err != nil || req.HubID == "" {
			return nil, &ipc.Error{Code: ipc.CodeBadRequest, Message: "params must include hub_id"}
		}
		pub, err := k.PublicKey(ctx, req.HubID)
		if err != nil {
			return nil, toIPC(err)
		}
		return map[string]ed25519.PublicKey{"pubkey": pub}, nil
	})
	srv.Handle(MethodCertify, func(ctx context.Context, _ *ipc.Conn, params json.RawMessage) (any, error) {
		var req struct {
			Cert Cert `json:"cert"`
		}
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ipc.Error{Code: ipc.CodeBadRequest, Message: "params must be {\"cert\": {…}}"}
		}
		if err := k.Certify(ctx, req.Cert); err != nil {
			return nil, toIPC(err)
		}
		return ok, nil
	})
	hubURL := func(params json.RawMessage) (string, error) {
		var req struct {
			HubURL string `json:"hub_url"`
		}
		if err := json.Unmarshal(params, &req); err != nil || req.HubURL == "" {
			return "", &ipc.Error{Code: ipc.CodeBadRequest, Message: "params must include hub_url"}
		}
		norm, err := hubaddr.Normalize(req.HubURL)
		if err != nil {
			return "", &ipc.Error{Code: ipc.CodeBadRequest, Message: err.Error()}
		}
		return norm, nil
	}
	srv.Handle(MethodForget, func(ctx context.Context, _ *ipc.Conn, params json.RawMessage) (any, error) {
		u, err := hubURL(params)
		if err != nil {
			return nil, err
		}
		if err := k.Forget(ctx, u); err != nil {
			return nil, toIPC(err)
		}
		return ok, nil
	})
	srv.Handle(MethodHubs, func(context.Context, *ipc.Conn, json.RawMessage) (any, error) {
		return k.Hubs(), nil
	})
	srv.Handle(MethodSignIn, func(ctx context.Context, _ *ipc.Conn, params json.RawMessage) (any, error) {
		u, err := hubURL(params)
		if err != nil {
			return nil, err
		}
		exp, err := k.SignIn(ctx, u)
		if err != nil {
			return nil, toIPC(err)
		}
		return map[string]time.Time{"expires": exp}, nil
	})
	srv.Handle(MethodSubscribe, func(_ context.Context, c *ipc.Conn, _ json.RawMessage) (any, error) {
		changed := make(chan struct{}, 1)
		stop := k.Watch(func() {
			select {
			case changed <- struct{}{}:
			default:
			}
		})
		go func() {
			defer stop()
			for {
				select {
				case <-c.Context().Done():
					return
				case <-changed:
					if err := c.Send(EventKeys, nil); err != nil {
						return
					}
				}
			}
		}()
		return ok, nil
	})
}

// toIPC turns the keyring's errors into codes the window can map back.
func toIPC(err error) error {
	var he *HubError
	switch {
	case errors.As(err, &he):
		return &ipc.Error{Code: "hub_" + strconv.Itoa(he.Status), Message: he.Msg}
	case errors.Is(err, ErrNoCert):
		return &ipc.Error{Code: "no_cert", Message: err.Error()}
	case errors.Is(err, ErrNoDevice):
		return &ipc.Error{Code: "no_device", Message: err.Error()}
	case errors.Is(err, ErrHubChanged):
		return &ipc.Error{Code: "hub_changed", Message: err.Error()}
	}
	return err
}

// fromIPC undoes toIPC.
func fromIPC(err error) error {
	var ie *ipc.Error
	if !errors.As(err, &ie) {
		return err
	}
	switch {
	case ie.Code == "no_cert":
		return ErrNoCert
	case ie.Code == "no_device":
		return ErrNoDevice
	case ie.Code == "hub_changed":
		return ErrHubChanged
	case strings.HasPrefix(ie.Code, "hub_"):
		if status, perr := strconv.Atoi(strings.TrimPrefix(ie.Code, "hub_")); perr == nil {
			return &HubError{Status: status, Msg: ie.Message}
		}
	}
	return errors.New(ie.Message)
}

// Caller makes calls on the window's connection to the service.
type Caller interface {
	Call(ctx context.Context, method string, params, result any) error
}

// Remote is the window's view of the device keys the service holds. It never sees the device
// secret or a session token.
type Remote struct {
	link Caller

	mu        sync.Mutex
	certified map[string]bool // hub address -> has a certificate
}

// NewRemote returns the keys the service at the other end of link holds. Call Refresh once
// connected, and again on every "keys" event and reconnect.
func NewRemote(link Caller) *Remote {
	return &Remote{link: link, certified: map[string]bool{}}
}

// Refresh reloads which hubs the service holds a certificate for.
func (r *Remote) Refresh(ctx context.Context) error {
	var hubs []HubView
	if err := r.link.Call(ctx, MethodHubs, nil, &hubs); err != nil {
		return err
	}
	m := make(map[string]bool, len(hubs))
	for _, h := range hubs {
		m[h.URL] = true
	}
	r.mu.Lock()
	r.certified = m
	r.mu.Unlock()
	return nil
}

func (r *Remote) Ensure(ctx context.Context) error {
	return fromIPC(r.link.Call(ctx, MethodEnsure, nil, nil))
}

func (r *Remote) PublicKey(ctx context.Context, hubID string) (ed25519.PublicKey, error) {
	var res struct {
		Pubkey ed25519.PublicKey `json:"pubkey"`
	}
	if err := r.link.Call(ctx, MethodPubkey, map[string]string{"hub_id": hubID}, &res); err != nil {
		return nil, fromIPC(err)
	}
	if len(res.Pubkey) != ed25519.PublicKeySize {
		return nil, errors.New("the background service sent a malformed device key")
	}
	return res.Pubkey, nil
}

func (r *Remote) Certify(ctx context.Context, c Cert) error {
	if err := r.link.Call(ctx, MethodCertify, map[string]any{"cert": c}, nil); err != nil {
		return fromIPC(err)
	}
	if norm, err := hubaddr.Normalize(c.URL); err == nil {
		r.mu.Lock()
		r.certified[norm] = true
		r.mu.Unlock()
	}
	return nil
}

func (r *Remote) Forget(ctx context.Context, hubURL string) error {
	if err := r.link.Call(ctx, MethodForget, map[string]string{"hub_url": hubURL}, nil); err != nil {
		return fromIPC(err)
	}
	if norm, err := hubaddr.Normalize(hubURL); err == nil {
		r.mu.Lock()
		delete(r.certified, norm)
		r.mu.Unlock()
	}
	return nil
}

func (r *Remote) SignIn(ctx context.Context, hubURL string) (time.Time, error) {
	var res struct {
		Expires time.Time `json:"expires"`
	}
	if err := r.link.Call(ctx, MethodSignIn, map[string]string{"hub_url": hubURL}, &res); err != nil {
		return time.Time{}, fromIPC(err)
	}
	return res.Expires, nil
}

func (r *Remote) Has(hubURL string) bool {
	norm, err := hubaddr.Normalize(hubURL)
	if err != nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.certified[norm]
}
