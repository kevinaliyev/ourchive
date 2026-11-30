package main

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ourchive/ourchive/internal/audit"
	"github.com/ourchive/ourchive/internal/auth"
	"github.com/ourchive/ourchive/internal/hubidentity"
)

// webHandoffLanding is where a browser goes once the app has signed it in. The web UI removes the
// parameter and remembers that this browser has used the app.
const webHandoffLanding = "/?signed_in=app"

// registerWebHandoffRoutes adds website sign-in with the app (design §10, "Website sign-in with the
// app"), the reverse of the browser handoff in routes_client.go:
//
//  1. The app, signed in with its device key, asks POST /api/auth/web-handoff for a one-time code.
//  2. It opens <hub>/auth/app?code=… in the default browser.
//  3. The hub redeems the code, sets the normal session cookie and redirects to /, so the code
//     leaves the address bar.
func (h *hubApp) registerWebHandoffRoutes(appMux *http.ServeMux) {
	authSvc := h.authSvc
	idSvc := h.identitySvc
	auditSvc := h.auditSvc

	appMux.HandleFunc("POST /api/auth/web-handoff", authSvc.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		me := auth.UserFromContext(r.Context())
		c, err := r.Cookie(auth.SessionCookieName)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "sign in first")
			return
		}
		code, exp, deviceID, err := idSvc.IssueWebHandoff(r.Context(), c.Value)
		if err != nil {
			writeIdentityError(w, err)
			return
		}
		auditSvc.Log(r.Context(), audit.Entry{
			Category:   audit.CategoryCore,
			Action:     "auth.web_handoff_issued",
			ActorID:    me.ID,
			ActorLabel: me.Label(),
			TargetType: "device",
			TargetID:   deviceID,
			IPAddress:  audit.ClientIP(r),
		})
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]string{"code": code, "expires_at": exp.Format(time.RFC3339)})
	}))

	appMux.HandleFunc("GET /auth/app", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		code := strings.TrimSpace(r.URL.Query().Get("code"))
		refuse := func(msg, reason string, actor *auth.User) {
			e := audit.Entry{
				Category:  audit.CategoryCore,
				Action:    "auth.web_handoff_failed",
				Metadata:  map[string]any{"reason": reason},
				IPAddress: audit.ClientIP(r),
			}
			if actor != nil {
				e.ActorID, e.ActorLabel = actor.ID, actor.Label()
			}
			auditSvc.Log(r.Context(), e)
			http.Redirect(w, r, "/?auth_error="+url.QueryEscape(msg), http.StatusSeeOther)
		}

		if !h.authLimiter.Allow(audit.ClientIP(r)) {
			refuse("too many sign-in attempts; please wait a minute", "rate limited", nil)
			return
		}
		// Only a navigation the browser started itself may use a code: the URL the app opens. A
		// link or redirect from any page (the hub's own included) is refused and burns the code, so
		// nobody can send you their own code to sign your browser in to their account.
		if site := strings.ToLower(r.Header.Get("Sec-Fetch-Site")); site != "" && site != "none" {
			idSvc.DiscardWebHandoff(r.Context(), code)
			refuse("this sign-in link only works when the ourchive app opens it; use Open in your browser in the app", "opened from a page ("+site+")", nil)
			return
		}
		res, err := idSvc.RedeemWebHandoff(r.Context(), code)
		if err != nil {
			msg := "this sign-in link didn't work; open it from the ourchive app again"
			var pe *hubidentity.Error
			if errors.As(err, &pe) {
				msg = pe.Msg
			}
			refuse(msg, err.Error(), nil)
			return
		}
		u, err := authSvc.GetUserByID(r.Context(), res.UserID)
		if err != nil || u == nil {
			refuse("this account no longer exists", "user not found", nil)
			return
		}
		sid, exp, err := authSvc.CreateSession(r.Context(), u.ID, auth.DefaultSessionTTL)
		if err != nil {
			refuse(sessionErrorText(err), err.Error(), u)
			return
		}
		if err := idSvc.TagWebHandoffSession(r.Context(), sid, res.DeviceID); err != nil {
			_ = authSvc.DeleteSession(r.Context(), sid)
			refuse("failed to create session", err.Error(), u)
			return
		}
		// This browser now belongs to the app's account; end whatever session it had before.
		if old, err := r.Cookie(auth.SessionCookieName); err == nil && old.Value != "" {
			_ = authSvc.DeleteSession(r.Context(), old.Value)
		}
		auth.SetSessionCookie(w, r, sid, exp)
		auditSvc.Log(r.Context(), audit.Entry{
			Category:   audit.CategoryCore,
			Action:     "auth.web_handoff_login",
			ActorID:    u.ID,
			ActorLabel: u.Label(),
			TargetType: "device",
			TargetID:   res.DeviceID,
			IPAddress:  audit.ClientIP(r),
		})
		http.Redirect(w, r, webHandoffLanding, http.StatusSeeOther)
	})
}
