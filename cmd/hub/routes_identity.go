package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/ourchive/ourchive/internal/audit"
	"github.com/ourchive/ourchive/internal/auth"
	"github.com/ourchive/ourchive/internal/hubidentity"
	"github.com/ourchive/ourchive/internal/identity"
	"github.com/ourchive/ourchive/internal/tunnel"
	"github.com/ourchive/ourchive/pkg/protocol"
)

// maxIdentityBody caps identity request bodies (an avatar is at most 256 KiB before base64).
const maxIdentityBody = 1 << 20

// registerIdentityRoutes adds the identity protocols (docs/identity-and-devices-design.md §8):
// key sign-in, join, link, device-list updates, move, re-link, and the admin actions.
func (h *hubApp) registerIdentityRoutes(appMux *http.ServeMux) {
	authSvc := h.authSvc
	idSvc := h.identitySvc
	auditSvc := h.auditSvc
	limiter := h.authLimiter

	limited := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !limiter.Allow(audit.ClientIP(r)) {
				w.Header().Set("Retry-After", "60")
				writeError(w, http.StatusTooManyRequests, "too many attempts; please wait a minute")
				return
			}
			next(w, r)
		}
	}

	// openSession signs the browser or app in after a successful key protocol.
	openSession := func(w http.ResponseWriter, r *http.Request, res *hubidentity.SignInResult, action string, status int) {
		u, err := authSvc.GetUserByID(r.Context(), res.UserID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to load user")
			return
		}
		sid, exp, err := authSvc.CreateSession(r.Context(), u.ID, auth.DefaultSessionTTL)
		if err != nil {
			writeSessionError(w, err)
			return
		}
		if err := idSvc.TagSession(r.Context(), sid, res.DeviceID); err != nil {
			_ = authSvc.DeleteSession(r.Context(), sid)
			writeSessionError(w, err)
			return
		}
		auth.SetSessionCookie(w, r, sid, exp)
		auditSvc.Log(r.Context(), audit.Entry{
			Category:   audit.CategoryCore,
			Action:     action,
			ActorID:    u.ID,
			ActorLabel: u.Label(),
			TargetType: "device",
			TargetID:   res.DeviceID,
			IPAddress:  audit.ClientIP(r),
		})
		writeJSON(w, status, map[string]any{"user": u, "device_id": res.DeviceID})
	}

	appMux.HandleFunc("POST /api/identity/challenge", limited(func(w http.ResponseWriter, r *http.Request) {
		nonce, exp, err := idSvc.Challenge(r.Context())
		if err != nil {
			writeIdentityError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"nonce": nonce, "expires": exp.Format(time.RFC3339), "hub_id": idSvc.HubID()})
	}))

	appMux.HandleFunc("POST /api/identity/session", limited(func(w http.ResponseWriter, r *http.Request) {
		var req hubidentity.SignInRequest
		if !decodeIdentityBody(w, r, &req) {
			return
		}
		res, err := idSvc.SignIn(r.Context(), req)
		if err != nil {
			auditSvc.Log(r.Context(), audit.Entry{
				Category:  audit.CategoryCore,
				Action:    "identity.signin_failed",
				Metadata:  map[string]any{"reason": err.Error()},
				IPAddress: audit.ClientIP(r),
			})
			writeIdentityError(w, err)
			return
		}
		openSession(w, r, res, "identity.signin", http.StatusOK)
	}))

	appMux.HandleFunc("POST /api/identity/join", limited(func(w http.ResponseWriter, r *http.Request) {
		var req hubidentity.JoinRequest
		if !decodeIdentityBody(w, r, &req) {
			return
		}
		_, res, err := idSvc.Join(r.Context(), req)
		if err != nil {
			writeIdentityError(w, err)
			return
		}
		openSession(w, r, res, "identity.joined", http.StatusCreated)
	}))

	appMux.HandleFunc("POST /api/identity/link", authSvc.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		me := auth.UserFromContext(r.Context())
		// Linking gives an app lasting key access to the account, so a stolen old session can't do
		// it: the sign-in has to be recent (the app links right after its own sign-in).
		if c, err := r.Cookie(auth.SessionCookieName); err != nil || !recentSession(r.Context(), authSvc, c.Value) {
			writeError(w, http.StatusForbidden, "for safety, linking the app needs a recent sign-in: sign out, sign in again, then link within 10 minutes")
			return
		}
		var req hubidentity.LinkRequest
		if !decodeIdentityBody(w, r, &req) {
			return
		}
		res, err := idSvc.Link(r.Context(), me.ID, req)
		if err != nil {
			writeIdentityError(w, err)
			return
		}
		openSession(w, r, res, "identity.linked", http.StatusOK)
	}))

	// The signed-in member's own app identity: which keys and devices are linked, and unlinking
	// them all. Linking only happens from the app; this lets a member who didn't link one notice
	// it and remove it.
	appMux.HandleFunc("GET /api/auth/identity", authSvc.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		me := auth.UserFromContext(r.Context())
		info, err := idSvc.ForUser(r.Context(), me.ID)
		if err != nil {
			writeIdentityError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, info)
	}))
	appMux.HandleFunc("POST /api/auth/identity/unlink", authSvc.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		me := auth.UserFromContext(r.Context())
		n, err := idSvc.Unlink(r.Context(), me.ID)
		if err != nil {
			writeIdentityError(w, err)
			return
		}
		auditSvc.Log(r.Context(), audit.Entry{
			Category: audit.CategoryCore, Action: "identity.unlinked", ActorID: me.ID, ActorLabel: me.Label(),
			TargetType: "user", TargetID: me.ID, Metadata: map[string]any{"keys": n}, IPAddress: audit.ClientIP(r),
		})
		writeJSON(w, http.StatusOK, map[string]int{"revoked_keys": n})
	}))

	appMux.HandleFunc("PUT /api/identity/roster", limited(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Roster identity.Signed `json:"roster"`
		}
		if !decodeIdentityBody(w, r, &req) {
			return
		}
		roster, err := idSvc.PutRoster(r.Context(), req.Roster)
		if err != nil {
			writeIdentityError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"version": roster.Version})
	}))

	// A device reads its account's newest device list before building a new one (a restored
	// device isn't on it yet, so this takes the account key's signature, not a session). It's
	// cheap and the app calls it often (Your devices), so it isn't on the sign-in rate limit.
	appMux.HandleFunc("POST /api/identity/roster/latest", func(w http.ResponseWriter, r *http.Request) {
		var req hubidentity.RosterRequest
		if !decodeIdentityBody(w, r, &req) {
			return
		}
		signed, err := idSvc.LatestRoster(r.Context(), req)
		if err != nil {
			writeIdentityError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"roster": signed})
	})

	// --- Server pairing ("Add a server", design §9) ---

	// A headless server starts pairing with its device key for this hub; no account needed.
	appMux.HandleFunc("POST /api/identity/pairing", limited(func(w http.ResponseWriter, r *http.Request) {
		var req hubidentity.PairingStart
		if !decodeIdentityBody(w, r, &req) {
			return
		}
		code, expires, err := idSvc.StartPairing(r.Context(), req)
		if err != nil {
			writeIdentityError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"code": code, "expires_at": expires.Format(time.RFC3339)})
	}))

	// The owner's app shows which server a code belongs to before approving it.
	appMux.HandleFunc("GET /api/identity/pairing/{code}", authSvc.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		p, err := idSvc.LookupPairing(r.Context(), r.PathValue("code"))
		if err != nil {
			writeIdentityError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, p)
	}))

	appMux.HandleFunc("POST /api/identity/pairing/{code}/complete", authSvc.RequireAuth(limited(func(w http.ResponseWriter, r *http.Request) {
		u := auth.UserFromContext(r.Context())
		var req hubidentity.PairingComplete
		if !decodeIdentityBody(w, r, &req) {
			return
		}
		if err := idSvc.CompletePairing(r.Context(), u.ID, r.PathValue("code"), req); err != nil {
			writeIdentityError(w, err)
			return
		}
		auditSvc.Log(r.Context(), audit.Entry{
			Category:   audit.CategoryCore,
			Action:     "identity.server_paired",
			ActorID:    u.ID,
			ActorLabel: u.Label(),
			TargetType: "device",
			IPAddress:  audit.ClientIP(r),
		})
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))

	// A paired server adds itself as one of its owner's machines with its certificate instead of
	// an enrollment token. Its machine is linked to the device, so the tunnel refuses it once the
	// device is revoked or dropped from the owner's device list.
	if h.broker != nil {
		h.broker.DeviceCheck = func(ctx context.Context, deviceID string) error {
			err := idSvc.DeviceActive(ctx, deviceID)
			if errors.Is(err, hubidentity.ErrDeviceInactive) {
				return tunnel.ErrDeviceRevoked
			}
			return err
		}
		idSvc.DevicesChanged = h.broker.RecheckDevices
		h.broker.HubID = idSvc.HubID()
	}
	appMux.HandleFunc("POST /api/agent/enroll-server", limited(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			protocol.EnrollRequest
			Server hubidentity.ServerProof `json:"server"`
		}
		if !decodeIdentityBody(w, r, &req) {
			return
		}
		srv, err := idSvc.CheckServer(r.Context(), req.Server)
		if err != nil {
			writeIdentityError(w, err)
			return
		}
		if strings.TrimSpace(req.DisplayName) == "" {
			req.DisplayName = srv.Name
		}
		res, err := h.broker.EnrollServerNode(r.Context(), srv.UserID, srv.DeviceID, srv.Pubkey, req.EnrollRequest)
		if err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		auditSvc.Log(r.Context(), audit.Entry{
			Category:   audit.CategoryCore,
			Action:     "node.server_enrolled",
			ActorID:    srv.UserID,
			ActorLabel: res.DisplayName,
			TargetType: "node",
			TargetID:   res.NodeID,
			IPAddress:  audit.ClientIP(r),
		})
		writeJSON(w, http.StatusCreated, res)
	}))

	// An enrolled machine moves onto key sign-in: its own key, certified as a server device by
	// its owner's identity, signs the request, and the node is linked to that device. Folders,
	// shares and settings stay; nothing is re-keyed.
	appMux.HandleFunc("POST /api/agent/link-device", limited(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			NodeID string                  `json:"node_id"`
			Server hubidentity.ServerProof `json:"server"`
		}
		if !decodeIdentityBody(w, r, &req) {
			return
		}
		srv, err := idSvc.CheckNodeLink(r.Context(), req.Server, req.NodeID)
		if err != nil {
			writeIdentityError(w, err)
			return
		}
		if err := h.broker.LinkNodeToDevice(r.Context(), req.NodeID, srv.UserID, srv.DeviceID, srv.Pubkey); err != nil {
			status := http.StatusConflict
			if errors.Is(err, tunnel.ErrNodeNotFound) {
				status = http.StatusNotFound
			}
			writeError(w, status, err.Error())
			return
		}
		auditSvc.Log(r.Context(), audit.Entry{
			Category:   audit.CategoryCore,
			Action:     "node.linked_device",
			ActorID:    srv.UserID,
			ActorLabel: srv.Name,
			TargetType: "node",
			TargetID:   req.NodeID,
			IPAddress:  audit.ClientIP(r),
		})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "node_id": req.NodeID})
	}))

	// The server collects its certificate, proving it holds the paired key. 202 while pending.
	appMux.HandleFunc("POST /api/identity/pairing/{code}/collect", limited(func(w http.ResponseWriter, r *http.Request) {
		var req hubidentity.PairingCollect
		if !decodeIdentityBody(w, r, &req) {
			return
		}
		cert, ready, err := idSvc.CollectPairing(r.Context(), r.PathValue("code"), req)
		if err != nil {
			writeIdentityError(w, err)
			return
		}
		if !ready {
			writeJSON(w, http.StatusAccepted, map[string]bool{"pending": true})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"cert": cert})
	}))

	appMux.HandleFunc("POST /api/identity/move", limited(func(w http.ResponseWriter, r *http.Request) {
		var req hubidentity.MoveRequest
		if !decodeIdentityBody(w, r, &req) {
			return
		}
		res, err := idSvc.Move(r.Context(), req)
		if err != nil {
			writeIdentityError(w, err)
			return
		}
		openSession(w, r, res, "identity.moved", http.StatusOK)
	}))

	appMux.HandleFunc("POST /api/identity/relink", limited(func(w http.ResponseWriter, r *http.Request) {
		var req hubidentity.RelinkRequest
		if !decodeIdentityBody(w, r, &req) {
			return
		}
		res, err := idSvc.Relink(r.Context(), req)
		if err != nil {
			writeIdentityError(w, err)
			return
		}
		openSession(w, r, res, "identity.relinked", http.StatusOK)
	}))

	// --- Avatars ---
	appMux.HandleFunc("GET /api/users/{id}/avatar", authSvc.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		data, ct, err := authSvc.Avatar(r.Context(), r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, "no avatar")
			return
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Cache-Control", "private, max-age=300")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		_, _ = w.Write(data)
	}))

	// --- Admin actions (host admins) ---
	hostAdmin := func(next http.HandlerFunc) http.HandlerFunc {
		return authSvc.RequireRoles([]string{auth.RoleHostAdmin}, next)
	}
	adminAudit := func(r *http.Request, action, targetType, targetID string, meta map[string]any) {
		me := auth.UserFromContext(r.Context())
		auditSvc.Log(r.Context(), audit.Entry{
			Category:   audit.CategoryCore,
			Action:     action,
			ActorID:    me.ID,
			ActorLabel: me.Label(),
			TargetType: targetType,
			TargetID:   targetID,
			Metadata:   meta,
			IPAddress:  audit.ClientIP(r),
		})
	}

	appMux.HandleFunc("PATCH /api/users/{id}/label", hostAdmin(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Label string `json:"label"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		id := r.PathValue("id")
		if err := authSvc.SetAdminLabel(r.Context(), id, req.Label); err != nil {
			if errors.Is(err, auth.ErrNotFound) {
				writeError(w, http.StatusNotFound, "user not found")
				return
			}
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		adminAudit(r, "user.label_updated", "user", id, nil)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	appMux.HandleFunc("GET /api/users/{id}/identity", hostAdmin(func(w http.ResponseWriter, r *http.Request) {
		info, err := idSvc.ForUser(r.Context(), r.PathValue("id"))
		if err != nil {
			writeIdentityError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, info)
	}))

	appMux.HandleFunc("POST /api/users/{id}/identity/keys/{keyId}/revoke", hostAdmin(func(w http.ResponseWriter, r *http.Request) {
		id, keyID := r.PathValue("id"), r.PathValue("keyId")
		if err := idSvc.RevokeKey(r.Context(), id, keyID); err != nil {
			writeIdentityError(w, err)
			return
		}
		adminAudit(r, "identity.key_revoked", "account_key", keyID, map[string]any{"user_id": id})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	appMux.HandleFunc("POST /api/users/{id}/identity/devices/{deviceId}/revoke", hostAdmin(func(w http.ResponseWriter, r *http.Request) {
		id, deviceID := r.PathValue("id"), r.PathValue("deviceId")
		if err := idSvc.RevokeDevice(r.Context(), id, deviceID); err != nil {
			writeIdentityError(w, err)
			return
		}
		adminAudit(r, "identity.device_revoked", "device", deviceID, map[string]any{"user_id": id})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	appMux.HandleFunc("POST /api/users/{id}/identity/relink-code", hostAdmin(func(w http.ResponseWriter, r *http.Request) {
		me := auth.UserFromContext(r.Context())
		id := r.PathValue("id")
		code, exp, err := idSvc.CreateRelinkCode(r.Context(), id, me.ID)
		if err != nil {
			writeIdentityError(w, err)
			return
		}
		adminAudit(r, "identity.relink_code_issued", "user", id, nil)
		writeJSON(w, http.StatusCreated, map[string]any{"code": code, "expires": exp.Format(time.RFC3339)})
	}))

	h.registerWebHandoffRoutes(appMux)
}

func decodeIdentityBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxIdentityBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

func writeIdentityError(w http.ResponseWriter, err error) {
	var pe *hubidentity.Error
	if errors.As(err, &pe) {
		if pe.Code != "" {
			writeJSON(w, pe.Status, map[string]string{"error": pe.Msg, "code": pe.Code})
			return
		}
		writeError(w, pe.Status, pe.Msg)
		return
	}
	log.Printf("identity: %v", err)
	writeError(w, http.StatusInternalServerError, "identity request failed")
}

// hubIdentityHealth is added to /api/health so the app can pin the hub (§8.1).
func (h *hubApp) hubIdentityHealth() (hubID, hubPubkey string) {
	if h.identitySvc == nil {
		return "", ""
	}
	return h.identitySvc.HubID(), base64.StdEncoding.EncodeToString(h.identitySvc.HubPubkey())
}

// recentSessionWindow is how old a sign-in may be for actions that hand out lasting access.
const recentSessionWindow = 10 * time.Minute

func recentSession(ctx context.Context, authSvc *auth.Service, token string) bool {
	created, err := authSvc.SessionCreatedAt(ctx, token)
	return err == nil && time.Since(created) <= recentSessionWindow
}
