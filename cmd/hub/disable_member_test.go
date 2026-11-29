package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/auth"
)

// TestDisableMember: a disabled member is signed out and can't sign in, their invites stop, and
// enabling them restores everything; nothing is deleted.
func TestDisableMember(t *testing.T) {
	ctx := context.Background()
	app, h := setupTestHub(t)
	admin, err := app.authSvc.SetupHostAdmin(ctx, "admin@example.com", "", "Admin", "password1234")
	if err != nil {
		t.Fatal(err)
	}
	ada, err := app.authSvc.CreateUserWithOptions(ctx, auth.CreateUserOptions{Email: "ada@example.com", DisplayName: "Ada", Password: "password1234", Role: auth.RoleHostAdmin})
	if err != nil {
		t.Fatal(err)
	}
	adaSess, _, _ := app.authSvc.CreateSession(ctx, ada.ID, time.Hour)
	inv, err := app.authSvc.CreateInviteKey(ctx, ada, auth.CreateInviteRequest{Role: auth.RoleMember, MaxUses: 5}, false)
	if err != nil {
		t.Fatal(err)
	}
	adminSess, _, _ := app.authSvc.CreateSession(ctx, admin.ID, time.Hour)
	do := func(method, path, body, session string) int {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if session != "" {
			r.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if code := do("POST", "/api/users/"+admin.ID+"/disable", "", adminSess); code != http.StatusBadRequest {
		t.Fatalf("disabling yourself: %d", code)
	}
	if code := do("POST", "/api/users/"+ada.ID+"/disable", "", adminSess); code != http.StatusOK {
		t.Fatalf("disable: %d", code)
	}
	if code := do("GET", "/api/nodes", "", adaSess); code != http.StatusUnauthorized {
		t.Fatalf("a disabled member's session still works: %d", code)
	}
	if code := do("POST", "/api/auth/login", `{"identifier":"ada@example.com","password":"password1234"}`, ""); code != http.StatusForbidden {
		t.Fatalf("a disabled member signed in: %d", code)
	}
	if code := do("POST", "/api/users/"+admin.ID+"/disable", "", adaSess); code == http.StatusOK {
		t.Fatal("a disabled admin acted")
	}
	if code := do("POST", "/api/auth/register", `{"invite_code":"`+inv.Code+`","email":"eve@example.com","display_name":"Eve","password":"password1234"}`, ""); code != http.StatusForbidden {
		t.Fatalf("a disabled member's invite worked: %d", code)
	}
	if code := do("POST", "/api/users/"+ada.ID+"/enable", "", adminSess); code != http.StatusOK {
		t.Fatalf("enable: %d", code)
	}
	if code := do("POST", "/api/auth/login", `{"identifier":"ada@example.com","password":"password1234"}`, ""); code != http.StatusOK {
		t.Fatalf("an enabled member can't sign in: %d", code)
	}
}
