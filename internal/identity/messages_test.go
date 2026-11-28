package identity

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"testing"
	"time"
)

func TestActionMessageVector(t *testing.T) {
	got := hex.EncodeToString(ActionMessage(ActionSignIn, "ab", "n", ""))
	// "ourchive/v1/action/signin" 00 | len 2 "ab" | len 1 "n" | len 0
	want := hex.EncodeToString([]byte("ourchive/v1/action/signin")) + "00" +
		"00000002" + "6162" + "00000001" + "6e" + "00000000"
	if got != want {
		t.Fatalf("message = %s\nwant      %s", got, want)
	}
	// Moving bytes between fields changes the message.
	if string(ActionMessage(ActionJoin, testHub, "ab", "c")) == string(ActionMessage(ActionJoin, testHub, "a", "bc")) {
		t.Fatal("field boundaries must be unambiguous")
	}
}

func TestSignAction(t *testing.T) {
	k := testAccount(t)
	pub := k.Public().(ed25519.PublicKey)
	sig := SignAction(k, ActionLink, testHub, "user-1")
	if err := VerifyAction(pub, sig, ActionLink, testHub, "user-1"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ action, hub, field string }{
		{ActionRelink, testHub, "user-1"},
		{ActionLink, "bbbbbbbbbbbbbbbbbbbbbbbbbb", "user-1"},
		{ActionLink, testHub, "user-2"},
	} {
		if err := VerifyAction(pub, sig, c.action, c.hub, c.field); !errors.Is(err, ErrBadSignature) {
			t.Errorf("%+v accepted: %v", c, err)
		}
	}
}

func TestMoveStatement(t *testing.T) {
	old := testAccount(t)
	newKey := testAccountOther(t)
	newPub := newKey.Public().(ed25519.PublicKey)
	s, err := SignMove(old, testHub, newPub, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	m, err := VerifyMove(s, testHub)
	if err != nil {
		t.Fatal(err)
	}
	if !m.OldAccountPubkey.Equal(old.Public()) || !m.NewAccountPubkey.Equal(newPub) {
		t.Fatalf("move = %+v", m)
	}
	if _, err := VerifyMove(s, "bbbbbbbbbbbbbbbbbbbbbbbbbb"); !errors.Is(err, ErrWrongHub) {
		t.Errorf("wrong hub: %v", err)
	}
	// Signed by the new key instead of the old one.
	forged := Signed{Payload: s.Payload, Sig: ed25519.Sign(newKey, signedMessage(domainMove, s.Payload))}
	if _, err := VerifyMove(forged, testHub); !errors.Is(err, ErrBadSignature) {
		t.Errorf("forged: %v", err)
	}
	// A certificate signature can't stand in for a move.
	if _, err := VerifyMove(Signed{Payload: s.Payload, Sig: ed25519.Sign(old, signedMessage(domainCert, s.Payload))}, testHub); !errors.Is(err, ErrBadSignature) {
		t.Errorf("cross-domain: %v", err)
	}
	if _, err := SignMove(old, testHub, old.Public().(ed25519.PublicKey), time.Now()); err == nil {
		t.Error("move to the same key accepted")
	}
}
