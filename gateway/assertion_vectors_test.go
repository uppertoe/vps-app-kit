package gateway_test

import (
	"encoding/base64"
	"encoding/hex"
	"os"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
)

// TestKeyVectors runs the shared vector set (testdata/key-vectors.tsv):
// the eight small-order points and their sign-bit variants, every encoding
// with y >= p, canonical points of small y on and off the curve, random
// off-curve encodings and real keys. ParseKeySet must accept exactly the
// rows whose kit column says accept, which are the canonical points of
// large order.
func TestKeyVectors(t *testing.T) {
	b, err := os.ReadFile("testdata/key-vectors.tsv")
	if err != nil {
		t.Fatal(err)
	}
	rows := 0
	for _, line := range strings.Split(string(b), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 5 {
			t.Fatalf("malformed row %q", line)
		}
		raw, err := hex.DecodeString(f[0])
		if err != nil || len(raw) != 32 {
			t.Fatalf("malformed encoding %q", f[0])
		}
		_, err = gateway.ParseKeySet(strings.NewReader(gateway.KeyID(raw) + " " + base64.RawURLEncoding.EncodeToString(raw)))
		if got := map[bool]string{true: "accept", false: "refuse"}[err == nil]; got != f[1] {
			t.Errorf("%s (%s, %s): %s, want %s", f[0], f[4], f[3], got, f[1])
		}
		if f[1] == "accept" && f[3] != "large order" {
			t.Errorf("%s (%s) is %s but the fixture accepts it", f[0], f[4], f[3])
		}
		rows++
	}
	if rows < 100 {
		t.Fatalf("only %d vectors", rows)
	}
}
