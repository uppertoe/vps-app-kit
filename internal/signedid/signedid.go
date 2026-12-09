// Package signedid mints signed identity assertions exactly as the gateway
// does (vps-scaffold-auth internal/assertion), for the kit's tests, testkit
// and kitgate. Nothing in an app's image uses it: an app only verifies.
package signedid

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
)

// Lifetime is the gateway's: exp is iat plus this.
const Lifetime = 60 * time.Second

var b64 = base64.RawURLEncoding

// Key is a signing key and its kid.
type Key struct {
	Private ed25519.PrivateKey
	KID     string
}

// Generate makes a new key.
func Generate() Key {
	seed := make([]byte, ed25519.SeedSize)
	_, _ = rand.Read(seed)
	return FromSeed(seed)
}

// FromSeed makes the key for a 32-byte seed.
func FromSeed(seed []byte) Key {
	k := ed25519.NewKeyFromSeed(seed)
	return Key{Private: k, KID: gateway.KeyID(k.Public().(ed25519.PublicKey))}
}

// SeedHex is the seed in hex, the gateway's AUTH_SIGNING_KEY.
func (k Key) SeedHex() string { return hex.EncodeToString(k.Private.Seed()) }

// Public is the public half.
func (k Key) Public() ed25519.PublicKey { return k.Private.Public().(ed25519.PublicKey) }

// Line is the key's line in signing-keys.pub: "kid x".
func (k Key) Line() string { return k.KID + " " + b64.EncodeToString(k.Public()) }

// Claims are the gateway's claims.
type Claims struct {
	Iss    string `json:"iss"`
	Aud    string `json:"aud"`
	Sub    string `json:"sub"`
	Roles  string `json:"roles"`
	Reader string `json:"reader"`
	Iat    int64  `json:"iat"`
	Exp    int64  `json:"exp"`
	Jti    string `json:"jti"`
	// Tenant is the tenant claim, the team claim's name before Interlock's
	// rename. Interlock signs it beside the team claim, with the same value,
	// during the transition; it is omitted when empty.
	Tenant string `json:"tenant,omitempty"`
	// Team is the team claim, omitted when empty, as the gateway omits it
	// for a person in no team.
	Team string `json:"team,omitempty"`
}

// NewClaims fills the claims as the gateway does for a request admitted at
// now.
func NewClaims(aud, sub, roles, reader string, now time.Time) Claims {
	var jti [12]byte
	_, _ = rand.Read(jti[:])
	return Claims{Iss: "https://auth.example.org", Aud: aud, Sub: sub, Roles: roles, Reader: reader,
		Iat: now.Unix(), Exp: now.Unix() + int64(Lifetime/time.Second), Jti: b64.EncodeToString(jti[:])}
}

// Mint signs the claims with the gateway's fixed header.
func (k Key) Mint(c Claims) string {
	body, _ := json.Marshal(c)
	return k.MintRaw(`{"alg":"EdDSA","typ":"JWT","kid":"`+k.KID+`"}`, body)
}

// MintRaw signs any header and claims, for tests of malformed tokens.
func (k Key) MintRaw(header string, claims []byte) string {
	signing := b64.EncodeToString([]byte(header)) + "." + b64.EncodeToString(claims)
	return signing + "." + b64.EncodeToString(ed25519.Sign(k.Private, []byte(signing)))
}

// ReaderFor is the reader the gateway names for a subject: card for a
// break-glass card's session, network when nobody is named, and person
// otherwise.
func ReaderFor(sub string) string {
	switch {
	case sub == "":
		return "network"
	case len(sub) >= len("breakglass:") && sub[:len("breakglass:")] == "breakglass:":
		return "card"
	}
	return "person"
}
