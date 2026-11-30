package clientcore

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/ourchive/ourchive/internal/clientidentity"
	"github.com/ourchive/ourchive/internal/devicekeys"
	"github.com/ourchive/ourchive/internal/hubaddr"
	"github.com/ourchive/ourchive/internal/identity"
	"github.com/ourchive/ourchive/internal/prefs"
)

// pendingJoin is an invite waiting in the join prompt. The invite code stays
// here, on the Go side; the UI only sees the hub address.
type pendingJoin struct {
	HubURL     string
	Invite     string
	ReceivedAt time.Time
}

const joinTTL = 30 * time.Minute

// PendingJoinView is an invite waiting for the user in the join prompt.
type PendingJoinView struct {
	HubURL     string    `json:"hub_url"`
	ReceivedAt time.Time `json:"received_at"`
}

// IdentityView is the identity part of State.
type IdentityView struct {
	clientidentity.Status
	Preferences     prefs.Preferences `json:"preferences"`
	PreferencesPath string            `json:"preferences_path,omitempty"`
	// Notice reports background work the user should know about, e.g. a hub
	// that didn't accept this device's new device list.
	Notice string `json:"notice,omitempty"`
}

// initIdentity opens the identity directory and preferences, unlocks a
// keep-unlocked identity, and starts following preferences.toml.
func (c *Core) initIdentity() error {
	if c.opts.IdentityDir == "" {
		return nil
	}
	mgr, err := clientidentity.New(clientidentity.Options{Dir: c.opts.IdentityDir, Device: c.device, HTTP: c.http, DeviceName: c.opts.DeviceName, KDF: c.opts.IdentityKDF})
	if err != nil {
		return err
	}
	c.ident = mgr
	if c.opts.PreferencesPath != "" {
		st, err := prefs.Open(c.opts.PreferencesPath, log.Printf)
		if err != nil {
			log.Printf("preferences unavailable (%s): %v", c.opts.PreferencesPath, err)
		} else {
			c.prefs = st
			c.wg.Add(1)
			go func() {
				defer c.wg.Done()
				st.Watch(c.ctx, 2*time.Second, c.preferencesChanged)
			}()
		}
	}
	if ok, err := mgr.AutoUnlock(); err != nil {
		log.Printf("identity: keep-unlocked key not usable: %v", err)
	} else if ok {
		c.afterUnlock()
	}
	return nil
}

// Preferences returns the current preferences (preferences.toml, or the defaults).
func (c *Core) Preferences() prefs.Preferences { return c.preferences() }

func (c *Core) preferences() prefs.Preferences {
	if c.prefs == nil {
		return prefs.Defaults
	}
	return c.prefs.Get()
}

// preferencesChanged applies an edit made in preferences.toml.
func (c *Core) preferencesChanged(p prefs.Preferences) {
	switch p.KeepUnlocked {
	case "no":
		if err := c.ident.SetKeepUnlocked(false); err != nil {
			log.Printf("identity: %v", err)
		}
	case "yes":
		if c.ident.Unlocked() && !c.ident.Status().KeepUnlocked && clientidentity.SecureStoreAvailable() {
			if err := c.ident.SetKeepUnlocked(true); err != nil {
				log.Printf("identity: %v", err)
			}
		}
	}
	c.changed()
}

func (c *Core) identityView() *IdentityView {
	if c.ident == nil {
		return nil
	}
	v := &IdentityView{Status: c.ident.Status(), Preferences: c.preferences()}
	if c.prefs != nil {
		v.PreferencesPath = c.prefs.Path()
	}
	c.mu.Lock()
	v.Notice = c.identityNotice
	c.mu.Unlock()
	return v
}

func (c *Core) setIdentityNotice(msg string) {
	c.mu.Lock()
	c.identityNotice = msg
	c.mu.Unlock()
	c.changed()
}

// afterUnlock applies "keep unlocked: yes" and hands this device's certificate for every saved
// hub the identity is on to the device keys, which then sign in to the ones without a session
// (except hubs the user signed out of) and keep them signed in while the identity is locked.
func (c *Core) afterUnlock() {
	if c.preferences().KeepUnlocked == "yes" && clientidentity.SecureStoreAvailable() && !c.ident.Status().KeepUnlocked {
		if err := c.ident.SetKeepUnlocked(true); err != nil {
			log.Printf("identity: %v", err)
		}
	}
	for _, h := range c.hubs.List() {
		_, member := c.ident.MembershipByURL(h.URL)
		_ = c.hubs.SetIdentity(h.ID, member)
		if member {
			c.certifyAsync(h)
		} else if !c.sessions.SignedIn(h.URL) {
			c.recognizeAsync(h)
		}
	}
	c.linkHostsAsync()
	c.changed()
}

// recognizeAsync checks whether the unlocked identity already has an account on hub (one it
// lost track of, after a restore from the phrase) and, if so, marks the hub and signs in.
func (c *Core) recognizeAsync(hub Hub) {
	if c.ident == nil || !c.ident.Unlocked() {
		return
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		ok, err := c.ident.Recognize(c.ctx, hub.URL)
		if err != nil {
			log.Printf("identity: checking %s for your account: %v", hub.URL, err)
			return
		}
		if !ok {
			return
		}
		_ = c.hubs.SetIdentity(hub.ID, true)
		c.changed()
		if err := c.certifyHub(c.ctx, hub); err != nil {
			log.Printf("identity: certifying this device on %s: %v", hub.URL, err)
		}
	}()
}

// certifyHub issues this device's certificate for hub (the identity must be unlocked and on it)
// and hands it to the device keys, which sign in soon if the hub needs a session.
func (c *Core) certifyHub(ctx context.Context, hub Hub) error {
	if c.ident == nil || c.device == nil {
		return errors.New("identities aren't available in this build")
	}
	cert, err := c.ident.DeviceCert(ctx, hub.URL)
	if err != nil {
		return err
	}
	return c.device.Certify(ctx, cert)
}

// certifyAsync runs certifyHub in the background.
func (c *Core) certifyAsync(hub Hub) {
	if c.ident == nil || !c.ident.Unlocked() {
		return
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		if err := c.certifyHub(c.ctx, hub); err != nil {
			log.Printf("identity: certifying this device on %s: %v", hub.URL, err)
			return
		}
		c.changed()
	}()
}

// identitySignIn signs in to hub with this device's key now, because the user asked to (it also
// undoes a sign-out). The device keys sign in, wherever they are held; the identity, when it is
// unlocked, first renews the certificate (and follows a hub that moved), and pushes the device
// list once if the hub doesn't list this device. A locked identity can still sign in to a hub
// the device holds a certificate for.
func (c *Core) identitySignIn(ctx context.Context, hub Hub) error {
	if c.ident == nil || c.device == nil {
		return errors.New("identities aren't available in this build")
	}
	if c.ident.Unlocked() {
		if err := c.certifyHub(ctx, hub); err != nil && !errors.Is(err, clientidentity.ErrNotMember) {
			return err
		}
	}
	_, err := c.device.SignIn(ctx, hub.URL)
	var he *clientidentity.HubError
	if errors.As(err, &he) && he.Status == http.StatusForbidden && c.ident.Unlocked() {
		if pushed, perr := c.ident.EnsureListed(ctx, hub.URL); perr != nil {
			return perr
		} else if pushed {
			_, err = c.device.SignIn(ctx, hub.URL)
		}
	}
	if errors.Is(err, devicekeys.ErrNoCert) {
		if !c.ident.Unlocked() {
			return clientidentity.ErrLocked
		}
		return clientidentity.ErrNotMember
	}
	if err != nil {
		return err
	}
	if err := c.sessions.Refresh(ctx); err != nil {
		log.Printf("reloading hub sessions: %v", err)
	}
	c.mu.Lock()
	c.signInState = &SignInStatus{HubID: hub.ID, At: time.Now().UTC()}
	c.mu.Unlock()
	c.probeHubAsync(hub)
	c.changed()
	return nil
}

// queueJoin holds an ourchive://join link for the join prompt. It never joins
// by itself: the user confirms in the app's own UI.
func (c *Core) queueJoin(hubRaw, invite string) error {
	hubURL, err := hubaddr.Normalize(hubRaw)
	if err != nil {
		return err
	}
	if strings.TrimSpace(invite) == "" {
		return errors.New("this join link has no invite code")
	}
	c.mu.Lock()
	c.joining = &pendingJoin{HubURL: hubURL, Invite: strings.TrimSpace(invite), ReceivedAt: time.Now()}
	c.mu.Unlock()
	c.changed()
	c.shell.ShowWindow()
	return nil
}

func (c *Core) pendingJoinView() *PendingJoinView {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.joining == nil || time.Since(c.joining.ReceivedAt) > joinTTL {
		return nil
	}
	return &PendingJoinView{HubURL: c.joining.HubURL, ReceivedAt: c.joining.ReceivedAt}
}

func (c *Core) identityRoutes(mux *http.ServeMux) {
	need := func(next http.HandlerFunc) http.HandlerFunc {
		return c.mutating(func(w http.ResponseWriter, r *http.Request) {
			if c.ident == nil {
				writeJSONError(w, http.StatusNotImplemented, "identities aren't available in this build")
				return
			}
			next(w, r)
		})
	}
	type profileReq struct {
		DisplayName string `json:"display_name"`
		Email       string `json:"email"`
		Avatar      []byte `json:"avatar,omitempty"`
	}
	toProfile := func(p profileReq) identity.Profile {
		return identity.Profile{DisplayName: p.DisplayName, Email: p.Email, Avatar: p.Avatar}
	}

	mux.HandleFunc("POST /_client/identity/create", need(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			profileReq
			Password     string `json:"password"`
			UseSecretKey bool   `json:"use_secret_key"`
			Passphrase   string `json:"passphrase"`
		}
		if !decodeJSONLimit(w, r, &req, 1<<20) {
			return
		}
		created, err := c.ident.Create(clientidentity.CreateOptions{Profile: toProfile(req.profileReq), Password: req.Password, UseSecretKey: req.UseSecretKey, Passphrase: req.Passphrase})
		if err != nil {
			writeJSONError(w, identityStatus(err), err.Error())
			return
		}
		c.afterUnlock()
		writeJSON(w, http.StatusCreated, created)
	}))

	mux.HandleFunc("POST /_client/identity/restore-phrase", need(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			profileReq
			Phrase       string `json:"phrase"`
			Passphrase   string `json:"passphrase"`
			Password     string `json:"password"`
			UseSecretKey bool   `json:"use_secret_key"`
		}
		if !decodeJSONLimit(w, r, &req, 1<<20) {
			return
		}
		created, err := c.ident.RestorePhrase(req.Phrase, clientidentity.CreateOptions{Profile: toProfile(req.profileReq), Password: req.Password, UseSecretKey: req.UseSecretKey, Passphrase: req.Passphrase})
		if err != nil {
			writeJSONError(w, identityStatus(err), err.Error())
			return
		}
		c.afterUnlock()
		writeJSON(w, http.StatusCreated, created)
	}))

	mux.HandleFunc("POST /_client/identity/restore-file", need(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			File      []byte `json:"file"`
			Password  string `json:"password"`
			SecretKey string `json:"secret_key"`
		}
		if !decodeJSONLimit(w, r, &req, 4<<20) {
			return
		}
		if err := c.ident.RestoreFile(req.File, req.Password, req.SecretKey); err != nil {
			writeJSONError(w, identityStatus(err), err.Error())
			return
		}
		// Bring back the identity's hubs, tell each about this device, then sign in.
		for _, mem := range c.ident.Status().Hubs {
			if _, err := c.hubs.Add(mem.Name, mem.URL); err != nil {
				log.Printf("identity: re-adding %s: %v", mem.URL, err)
			}
		}
		c.changed()
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			failed := c.ident.PushRosters(c.ctx)
			if len(failed) > 0 {
				for id, err := range failed {
					log.Printf("identity: device list for hub %s: %v", id, err)
				}
				c.setIdentityNotice("Some hubs haven't accepted this device yet; the app will try again when you sign in to them.")
			}
			c.afterUnlock()
		}()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	mux.HandleFunc("POST /_client/identity/unlock", need(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Password  string `json:"password"`
			SecretKey string `json:"secret_key"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if err := c.ident.Unlock(req.Password, req.SecretKey); err != nil {
			writeJSONError(w, identityStatus(err), err.Error())
			return
		}
		c.afterUnlock()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	mux.HandleFunc("POST /_client/identity/lock", need(func(w http.ResponseWriter, r *http.Request) {
		c.ident.Lock()
		c.changed()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	mux.HandleFunc("POST /_client/identity/keep-unlocked", need(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Keep bool `json:"keep"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if err := c.ident.SetKeepUnlocked(req.Keep); err != nil {
			writeJSONError(w, identityStatus(err), err.Error())
			return
		}
		if c.prefs != nil {
			answer := "no"
			if req.Keep {
				answer = "yes"
			}
			if _, err := c.prefs.Set(prefs.KeyKeepUnlocked, answer); err != nil {
				log.Printf("preferences: %v", err)
			}
		}
		c.changed()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	mux.HandleFunc("POST /_client/identity/export", need(func(w http.ResponseWriter, r *http.Request) {
		data, err := c.ident.Export()
		if err != nil {
			writeJSONError(w, identityStatus(err), err.Error())
			return
		}
		path, err := c.shell.SaveFileDialog("identity.ourchive")
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if path == "" {
			writeJSON(w, http.StatusOK, map[string]any{"saved": false})
			return
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"saved": true, "path": path})
	}))

	mux.HandleFunc("POST /_client/identity/profile", need(func(w http.ResponseWriter, r *http.Request) {
		var req profileReq
		if !decodeJSONLimit(w, r, &req, 1<<20) {
			return
		}
		if err := c.ident.UpdateProfile(toProfile(req)); err != nil {
			writeJSONError(w, identityStatus(err), err.Error())
			return
		}
		c.changed()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	mux.HandleFunc("POST /_client/preferences", need(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if c.prefs == nil {
			writeJSONError(w, http.StatusNotImplemented, "preferences aren't available")
			return
		}
		if req.Key == prefs.KeyKeepUnlocked {
			// keep_unlocked also moves the key in or out of the secure store.
			if err := c.ident.SetKeepUnlocked(req.Value == "yes"); err != nil && req.Value == "yes" {
				writeJSONError(w, identityStatus(err), err.Error())
				return
			}
		}
		p, err := c.prefs.Set(req.Key, req.Value)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		c.changed()
		writeJSON(w, http.StatusOK, p)
	}))

	// Join prompt (§8.4, D8). preview checks the hub and holds the invite; join sends it.
	mux.HandleFunc("POST /_client/identity/join/preview", need(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input string `json:"input"`
			Hub   string `json:"hub"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if strings.TrimSpace(req.Input) != "" {
			hubRaw, invite, err := clientidentity.ParseInvite(req.Input, req.Hub)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			hubURL, err := hubaddr.Normalize(hubRaw)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			c.mu.Lock()
			c.joining = &pendingJoin{HubURL: hubURL, Invite: invite, ReceivedAt: time.Now()}
			c.mu.Unlock()
			c.changed()
		}
		pj := c.pendingJoinView()
		if pj == nil {
			writeJSONError(w, http.StatusBadRequest, "paste an invite link or code")
			return
		}
		preview, err := c.ident.PreviewJoin(r.Context(), pj.HubURL)
		if err != nil {
			writeJSONError(w, identityStatus(err), err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"preview": preview, "remembered": c.preferences().JoinIdentity})
	}))

	mux.HandleFunc("POST /_client/identity/join/cancel", need(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.joining = nil
		c.mu.Unlock()
		c.changed()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	mux.HandleFunc("POST /_client/identity/join", need(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Choice   string     `json:"choice"` // profile | separate
			Profile  profileReq `json:"profile"`
			Remember bool       `json:"remember"`
		}
		if !decodeJSONLimit(w, r, &req, 1<<20) {
			return
		}
		if req.Choice != "profile" && req.Choice != "separate" {
			writeJSONError(w, http.StatusBadRequest, "choose your profile or a separate identity")
			return
		}
		c.mu.Lock()
		pj := c.joining
		c.mu.Unlock()
		if pj == nil || time.Since(pj.ReceivedAt) > joinTTL {
			writeJSONError(w, http.StatusBadRequest, "the invite expired in the app; paste it again")
			return
		}
		sess, err := c.ident.Join(r.Context(), clientidentity.JoinOptions{
			HubURL: pj.HubURL, Invite: pj.Invite, Separate: req.Choice == "separate", Override: toProfile(req.Profile),
		})
		if err != nil {
			writeJSONError(w, identityStatus(err), err.Error())
			return
		}
		mem, _ := c.ident.MembershipByURL(pj.HubURL)
		hub, err := c.hubs.Add(mem.Name, pj.HubURL)
		if err == nil {
			err = c.hubs.SetIdentity(hub.ID, true)
		}
		if err == nil {
			err = c.sessions.Set(r.Context(), hub.URL, sess.Token, sess.Expires)
		}
		if err == nil {
			err = c.hubs.SetActive(hub.ID)
		}
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if req.Remember && c.prefs != nil {
			if _, err := c.prefs.Set(prefs.KeyJoinIdentity, req.Choice); err != nil {
				log.Printf("preferences: %v", err)
			}
		}
		c.mu.Lock()
		c.joining = nil
		c.signInState = &SignInStatus{HubID: hub.ID, At: time.Now().UTC()}
		c.mu.Unlock()
		c.certifyAsync(hub)
		c.probeHubAsync(hub)
		c.changed()
		writeJSON(w, http.StatusCreated, hub)
	}))

	mux.HandleFunc("POST /_client/hubs/{id}/link", need(func(w http.ResponseWriter, r *http.Request) {
		hub, ok := c.hubs.Get(r.PathValue("id"))
		if !ok {
			writeJSONError(w, http.StatusNotFound, ErrUnknownHub.Error())
			return
		}
		token, ok := c.sessions.Token(r.Context(), hub.URL)
		if !ok {
			writeJSONError(w, http.StatusBadRequest, "sign in to "+hub.Name+" first, then link it")
			return
		}
		sess, err := c.ident.Link(r.Context(), hub.URL, token)
		if err != nil {
			writeJSONError(w, identityStatus(err), err.Error())
			return
		}
		_ = c.hubs.SetIdentity(hub.ID, true)
		if err := c.sessions.Set(r.Context(), hub.URL, sess.Token, sess.Expires); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		c.certifyAsync(hub)
		c.changed()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	// "Your devices → Add a server": look a server's pairing code up on a hub this identity is on,
	// then approve it with a server certificate and a new device list.
	pairingHub := func(w http.ResponseWriter, r *http.Request) (Hub, string, string, bool) {
		hub, ok := c.hubs.Get(r.PathValue("id"))
		if !ok {
			writeJSONError(w, http.StatusNotFound, ErrUnknownHub.Error())
			return Hub{}, "", "", false
		}
		mem, ok := c.ident.MembershipByURL(hub.URL)
		if !ok {
			writeJSONError(w, http.StatusBadRequest, "your identity isn't on "+hub.Name)
			return Hub{}, "", "", false
		}
		token, ok := c.sessions.Token(r.Context(), hub.URL)
		if !ok {
			writeJSONError(w, http.StatusBadRequest, "sign in to "+hub.Name+" first")
			return Hub{}, "", "", false
		}
		return hub, mem.HubID, token, true
	}
	mux.HandleFunc("POST /_client/hubs/{id}/pairing/lookup", need(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Code string `json:"code"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		_, hubID, token, ok := pairingHub(w, r)
		if !ok {
			return
		}
		p, err := c.ident.LookupServer(r.Context(), hubID, req.Code, token)
		if err != nil {
			writeJSONError(w, identityStatus(err), err.Error())
			return
		}
		writeJSON(w, http.StatusOK, p)
	}))
	mux.HandleFunc("POST /_client/hubs/{id}/pairing/approve", need(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Code string `json:"code"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		_, hubID, token, ok := pairingHub(w, r)
		if !ok {
			return
		}
		p, err := c.ident.PairServer(r.Context(), hubID, req.Code, token)
		if err != nil {
			writeJSONError(w, identityStatus(err), err.Error())
			return
		}
		c.changed()
		writeJSON(w, http.StatusOK, p)
	}))

	// "Devices": this identity's device list on a hub, and removing one from it (the hub then
	// ends that device's sessions; a paired server is refused by the tunnel).
	devicesHub := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		hub, ok := c.hubs.Get(r.PathValue("id"))
		if !ok {
			writeJSONError(w, http.StatusNotFound, ErrUnknownHub.Error())
			return "", false
		}
		mem, ok := c.ident.MembershipByURL(hub.URL)
		if !ok {
			writeJSONError(w, http.StatusBadRequest, "your identity isn't on "+hub.Name)
			return "", false
		}
		return mem.HubID, true
	}
	mux.HandleFunc("GET /_client/hubs/{id}/devices", need(func(w http.ResponseWriter, r *http.Request) {
		hubID, ok := devicesHub(w, r)
		if !ok {
			return
		}
		list, err := c.ident.Devices(r.Context(), hubID)
		if err != nil {
			writeJSONError(w, identityStatus(err), err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"devices": list})
	}))
	mux.HandleFunc("POST /_client/hubs/{id}/devices/remove", need(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Pubkey ed25519.PublicKey `json:"pubkey"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		hubID, ok := devicesHub(w, r)
		if !ok {
			return
		}
		if err := c.ident.RemoveDevice(r.Context(), hubID, req.Pubkey); err != nil {
			writeJSONError(w, identityStatus(err), err.Error())
			return
		}
		c.changed()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	// "Remove from all my hubs": a device has a different key on each hub, so it's found by name
	// and kind; the UI shows the matches, and only the matches it confirmed are removed.
	type deviceQuery struct {
		Name    string              `json:"name"`
		Kind    string              `json:"kind"`
		Pubkeys []ed25519.PublicKey `json:"pubkeys,omitempty"`
	}
	failedText := func(failed map[string]error) map[string]string {
		out := map[string]string{}
		for id, err := range failed {
			out[id] = err.Error()
		}
		return out
	}
	mux.HandleFunc("POST /_client/devices/find", need(func(w http.ResponseWriter, r *http.Request) {
		var req deviceQuery
		if !decodeJSON(w, r, &req) {
			return
		}
		matches, failed := c.ident.FindDeviceEverywhere(r.Context(), req.Name, req.Kind)
		writeJSON(w, http.StatusOK, map[string]any{"matches": matches, "failed": failedText(failed)})
	}))
	mux.HandleFunc("POST /_client/devices/remove-everywhere", need(func(w http.ResponseWriter, r *http.Request) {
		var req deviceQuery
		if !decodeJSON(w, r, &req) {
			return
		}
		matches, _ := c.ident.FindDeviceEverywhere(r.Context(), req.Name, req.Kind)
		var confirmed []clientidentity.DeviceMatch
		for _, m := range matches {
			for _, pk := range req.Pubkeys {
				if m.Pubkey.Equal(pk) {
					confirmed = append(confirmed, m)
				}
			}
		}
		failed := c.ident.RemoveDevices(r.Context(), confirmed)
		c.changed()
		writeJSON(w, http.StatusOK, map[string]any{"removed": len(confirmed) - len(failed), "failed": failedText(failed)})
	}))

	mux.HandleFunc("POST /_client/hubs/{id}/identity-sign-in", need(func(w http.ResponseWriter, r *http.Request) {
		hub, ok := c.hubs.Get(r.PathValue("id"))
		if !ok {
			writeJSONError(w, http.StatusNotFound, ErrUnknownHub.Error())
			return
		}
		if err := c.identitySignIn(r.Context(), hub); err != nil {
			writeJSONError(w, identityStatus(err), err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))
}

// identityStatus maps identity errors to HTTP statuses for the bridge.
func identityStatus(err error) int {
	var he *clientidentity.HubError
	switch {
	case errors.As(err, &he):
		if he.Status >= 400 && he.Status < 500 {
			return he.Status
		}
		return http.StatusBadGateway
	case errors.Is(err, clientidentity.ErrLocked), errors.Is(err, clientidentity.ErrNoIdentity):
		return http.StatusConflict
	case errors.Is(err, devicekeys.ErrNoCert), errors.Is(err, devicekeys.ErrNoDevice):
		return http.StatusConflict
	case errors.Is(err, clientidentity.ErrExists), errors.Is(err, clientidentity.ErrAlreadyMember):
		return http.StatusConflict
	case errors.Is(err, identity.ErrUnlock), errors.Is(err, identity.ErrNeedSecretKey):
		return http.StatusUnauthorized
	case errors.Is(err, clientidentity.ErrHubKeyChanged):
		return http.StatusConflict
	default:
		return http.StatusBadRequest
	}
}

func decodeJSONLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(v); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}
