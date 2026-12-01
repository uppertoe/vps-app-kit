package device

import (
	"bytes"
	"compress/zlib"
	"crypto/hmac"
	"crypto/sha1" // itsdangerous's default digest; read only, never used to sign
	"io"
	"strings"
)

// AcceptItsDangerous lets Read accept the value of an older cookie, called
// name, that a Python app signed with itsdangerous's URLSafeSerializer
// (the default SHA-1 HMAC and key derivation) using secretKey and salt. It
// exists so that a device keeps its identity when an app moves from Python to
// Go. The kit only ever reads that format: Read rewrites the value in the
// kit's own format and expires the older cookie.
//
// Remove the option, and the old secret from .env, once the older cookie's
// own lifetime has passed since the move.
func AcceptItsDangerous(name, secretKey, salt string) Option {
	if name == "" || len(secretKey) < 16 {
		panic("device: AcceptItsDangerous needs the old cookie's name and its secret key")
	}
	k := sha1.Sum([]byte(salt + "signer" + secretKey))
	return func(o *options) { o.legacy = &itsDangerous{cookie: name, key: k[:]} }
}

type itsDangerous struct {
	cookie string
	key    []byte
}

// maxLegacyJSON caps a compressed payload once it is inflated.
const maxLegacyJSON = 64 << 10

// open checks the signature and returns the JSON the value carries.
func (d *itsDangerous) open(value string) ([]byte, bool) {
	if len(value) > 4096 {
		return nil, false
	}
	i := strings.LastIndexByte(value, '.')
	if i <= 0 {
		return nil, false
	}
	payload := value[:i]
	sig, err := b64.DecodeString(value[i+1:])
	if err != nil {
		return nil, false
	}
	m := hmac.New(sha1.New, d.key)
	m.Write([]byte(payload))
	if !hmac.Equal(sig, m.Sum(nil)) {
		return nil, false
	}
	compressed := strings.HasPrefix(payload, ".")
	raw, err := b64.DecodeString(strings.TrimPrefix(payload, "."))
	if err != nil {
		return nil, false
	}
	if !compressed {
		return raw, true
	}
	zr, err := zlib.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, false
	}
	defer zr.Close()
	out, err := io.ReadAll(io.LimitReader(zr, maxLegacyJSON+1))
	if err != nil || len(out) > maxLegacyJSON {
		return nil, false
	}
	return out, true
}
