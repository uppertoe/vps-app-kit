package main

import (
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // TOTP (RFC 6238) is defined over HMAC-SHA1, as the gateway uses it.
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// setUpAuthenticator takes the signed-in administrator through the gateway's
// admin door, as the first administrator on a server does: the door asks for
// TOTP_SETUP_CODE, shows a new authenticator's key, and opens the admin pages
// once a code from that key is entered. A gateway that opens the admin pages
// without an authenticator needs none of this.
func (t *tester) setUpAuthenticator(boss *person) error {
	authHost := "https://auth." + domain
	r, err := boss.b.do("GET", authHost+"/admin/", "", nil, nil)
	if err != nil {
		return err
	}
	if r.status == http.StatusOK {
		return nil
	}
	if !strings.HasPrefix(r.location, authHost+"/totp?rd=") {
		return fmt.Errorf("the admin pages answered %s, not the authenticator door", describe(r))
	}
	door := r.location
	nav := map[string]string{"Origin": "null", "Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "navigate"}
	page, err := boss.b.do("GET", door, "", nil, nil)
	if err != nil {
		return err
	}
	form := hidden(page.body)
	form.Set("code", t.totpSetup)
	if r, err := boss.b.do("POST", authHost+"/totp/setup", "", form, nav); err != nil || r.status != http.StatusSeeOther {
		return fmt.Errorf("entering the setup code: %v %s", err, describe(r))
	}
	page, err = boss.b.do("GET", door, "", nil, nil)
	if err != nil {
		return err
	}
	m := regexp.MustCompile(`<p class="setup-key">([A-Z2-7 ]+)</p>`).FindStringSubmatch(page.body)
	if m == nil {
		return fmt.Errorf("the door shows no authenticator key (%d)", page.status)
	}
	code, err := totpCode(strings.ReplaceAll(m[1], " ", ""), time.Now())
	if err != nil {
		return err
	}
	form = hidden(page.body)
	form.Set("code", code)
	if r, err := boss.b.do("POST", authHost+"/totp/setup/confirm", "", form, nav); err != nil || (r.status != http.StatusFound && r.status != http.StatusOK) {
		return fmt.Errorf("entering the first authenticator code: %v %s", err, describe(r))
	}
	if r, err := boss.b.do("GET", authHost+"/admin/", "", nil, nil); err != nil || r.status != http.StatusOK {
		return fmt.Errorf("the admin pages after the authenticator was saved: %v %s", err, describe(r))
	}
	return nil
}

// totpCode is the six-digit RFC 6238 code for a base32 secret at t: HMAC-SHA1
// over 30-second steps, as the gateway checks it.
func totpCode(secret string, t time.Time) (string, error) {
	secret = strings.ToUpper(strings.TrimSpace(secret))
	if n := len(secret) % 8; n != 0 {
		secret += strings.Repeat("=", 8-n)
	}
	key, err := base32.StdEncoding.DecodeString(secret)
	if err != nil {
		return "", fmt.Errorf("the authenticator key is not base32: %w", err)
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(t.Unix()/30))
	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0xf
	v := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", v%1_000_000), nil
}
