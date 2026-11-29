// Command signhash signs release checksums for the agent's self-updater: it prints the base64
// Ed25519 signature over a SHA-256 hex string, which internal/updater verifies with the public
// key built into release binaries. The private key comes from OURCHIVE_SIGNING_KEY_B64 (base64
// of the 32-byte seed or the 64-byte private key) and is never printed.
//
//	go run ./scripts/signhash <sha256-hex>
//	go run ./scripts/signhash -new   # make a key pair; prints both halves once
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "-new" {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			fail(err.Error())
		}
		fmt.Println("OURCHIVE_SIGNING_PUB_B64=" + base64.StdEncoding.EncodeToString(pub))
		fmt.Println("OURCHIVE_SIGNING_KEY_B64=" + base64.StdEncoding.EncodeToString(priv.Seed()))
		return
	}
	if len(os.Args) != 2 {
		fail("usage: signhash <sha256-hex> | -new")
	}
	hash := strings.ToLower(strings.TrimSpace(os.Args[1]))
	if len(hash) != 64 {
		fail("expected a 64-character SHA-256 hex string")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(os.Getenv("OURCHIVE_SIGNING_KEY_B64")))
	if err != nil {
		fail("OURCHIVE_SIGNING_KEY_B64 isn't base64")
	}
	var priv ed25519.PrivateKey
	switch len(raw) {
	case ed25519.SeedSize:
		priv = ed25519.NewKeyFromSeed(raw)
	case ed25519.PrivateKeySize:
		priv = ed25519.PrivateKey(raw)
	default:
		fail("OURCHIVE_SIGNING_KEY_B64 must hold a 32-byte seed or a 64-byte private key")
	}
	if want := strings.TrimSpace(os.Getenv("OURCHIVE_SIGNING_PUB_B64")); want != "" {
		if base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey)) != want {
			fail("OURCHIVE_SIGNING_KEY_B64 doesn't match OURCHIVE_SIGNING_PUB_B64")
		}
	}
	fmt.Println(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(hash))))
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "signhash: "+msg)
	os.Exit(1)
}
