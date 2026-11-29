package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/ourchive/ourchive/internal/auth"
)

func TestMyHostsUsageListsOnlyOwnMachines(t *testing.T) {
	app, h := setupTestHub(t)
	ctx := context.Background()
	admin, err := app.authSvc.SetupHostAdmin(ctx, "admin@example.com", "", "Admin", "password1234")
	if err != nil {
		t.Fatal(err)
	}
	member, err := app.authSvc.CreateUser(ctx, "m@example.com", "Member", "password1234", auth.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	enrollTestNode(t, app.broker, admin.ID, "admin-pc")
	enrollTestNode(t, app.broker, member.ID, "member-nas")

	rec := doReq(t, h, http.MethodGet, "/api/me/hosts/usage", makeSessionCookie(t, app.authSvc, member.ID), nil)
	var out struct {
		Hosts []struct {
			DisplayName string `json:"display_name"`
			Status      string `json:"status"`
		} `json:"hosts"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusOK || len(out.Hosts) != 1 || out.Hosts[0].DisplayName != "member-nas" || out.Hosts[0].Status != "offline" {
		t.Fatalf("usage: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(t, h, http.MethodGet, "/api/me/hosts/usage", nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("without a session: %d", rec.Code)
	}
}
