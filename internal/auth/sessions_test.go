package auth

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/db"
)

func TestSessionsAreStoredHashed(t *testing.T) {
	ctx := context.Background()
	store, err := db.OpenSQLite(ctx, filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := NewService(store)
	u, err := svc.SetupHostAdmin(ctx, "a@example.com", "", "A", "password1234")
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := svc.CreateSession(ctx, u.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE id = ?`, tok).Scan(&n)
	if n != 0 {
		t.Fatal("the raw session token is in the database")
	}
	if got, err := svc.GetSessionUser(ctx, tok); err != nil || got.ID != u.ID {
		t.Fatalf("GetSessionUser: %v %v", got, err)
	}
	if _, err := svc.GetSessionUser(ctx, SessionKey(tok)); err == nil {
		t.Fatal("the stored key works as a session token")
	}

	// A session stored before hashing still works, once, and is stored hashed from then on.
	legacy := "legacy-token-123"
	if _, err := store.DB.ExecContext(ctx, `INSERT INTO sessions (id, user_id, expires_at, created_at) VALUES (?, ?, ?, ?)`,
		legacy, u.ID, time.Now().Add(time.Hour).UTC().Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if got, err := svc.GetSessionUser(ctx, legacy); err != nil || got.ID != u.ID {
		t.Fatalf("legacy session: %v %v", got, err)
	}
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE id = ?`, legacy).Scan(&n)
	if n != 0 {
		t.Fatal("the legacy session wasn't re-stored hashed")
	}
	if _, err := svc.GetSessionUser(ctx, legacy); err != nil {
		t.Fatalf("legacy session after re-storing: %v", err)
	}
	if err := svc.DeleteSession(ctx, tok); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GetSessionUser(ctx, tok); err == nil {
		t.Fatal("a deleted session still works")
	}
}
