package shares

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestUnlockCookieIsBoundToPasswordAndExpiry(t *testing.T) {
	s := &Service{cookieSecret: []byte("secret")}
	sl := &ShareLink{Slug: "clip", HasPassword: true, passwordHash: "hash-1"}
	with := func(v string) *http.Request {
		r := httptest.NewRequest("GET", "/clip/raw", nil)
		r.AddCookie(&http.Cookie{Name: "ourchive_unlock_clip", Value: v})
		return r
	}
	good := s.signUnlockCookie(sl, time.Now().Add(time.Hour).Unix())
	if !s.isUnlocked(with(good), sl) {
		t.Fatal("a fresh cookie didn't unlock")
	}
	if s.isUnlocked(with(s.signUnlockCookie(sl, time.Now().Add(-time.Minute).Unix())), sl) {
		t.Fatal("an expired cookie unlocked")
	}
	renewed := &ShareLink{Slug: "clip", HasPassword: true, passwordHash: "hash-2"}
	if s.isUnlocked(with(good), renewed) {
		t.Fatal("a cookie for the old password unlocked the recreated share")
	}
	if s.isUnlocked(with("9999999999.deadbeef"), sl) {
		t.Fatal("a forged cookie unlocked")
	}
}
