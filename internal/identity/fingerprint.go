package identity

import (
	"crypto/sha256"
	"encoding/base32"
	"strings"
)

// Fingerprint is a short, readable digest of a public key ("abcd-efgh-ijkl-mnop"). A server
// prints it next to its pairing code and the app shows it before approving, so the user can see
// both ends hold the same key.
func Fingerprint(pub []byte) string {
	sum := sha256.Sum256(pub)
	s := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:10]))
	return s[0:4] + "-" + s[4:8] + "-" + s[8:12] + "-" + s[12:16]
}
