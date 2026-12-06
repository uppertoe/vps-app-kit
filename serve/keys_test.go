package serve

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
)

// While the gateway's key set does not load, /readyz answers unready, so a
// deploy with a broken file fails its readiness check; the app keeps serving.
func TestReadyzIsUnreadyWhileTheKeySetDoesNotLoad(t *testing.T) {
	k := signedid.Generate()
	path := filepath.Join(t.TempDir(), "signing-keys.pub")
	if err := os.WriteFile(path, []byte(k.Line()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var clock atomic.Int64
	clock.Store(time.Now().Unix())
	v, err := gateway.NewVerifier(gateway.VerifierOptions{Mode: gateway.AssertionEnforce, App: "notes", KeysFile: path,
		Now: func() time.Time { return time.Unix(clock.Load(), 0) }})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	r := start(t, Options{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("app\n")) })})
	if code, _, _ := get(t, r.base+"/readyz"); code != 200 {
		t.Fatalf("readyz with a good key set: %d", code)
	}
	if err := os.WriteFile(path, []byte("broken\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	clock.Add(10)
	// The body says only "not ready": the file's path and the parse error
	// go to the log alone.
	code, body, _ := get(t, r.base+"/readyz")
	if code != 503 || body != "not ready\n" || strings.Contains(body, path) || strings.Contains(body, "signing-keys") || strings.Contains(body, "did not load") {
		t.Fatalf("readyz with a broken key set: %d %q", code, body)
	}
	if !strings.Contains(r.log.String(), path) {
		t.Fatalf("the path is not in the log:\n%s", r.log.String())
	}
	if code, body, _ := get(t, r.base+"/"); code != 200 || body != "app\n" {
		t.Fatalf("the app stopped answering: %d %q", code, body)
	}
	if !strings.Contains(r.log.String(), "did not load") {
		t.Fatalf("the reason is not in the log:\n%s", r.log.String())
	}
	if err := os.WriteFile(path, []byte(k.Line()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	clock.Add(10)
	if code, _, _ := get(t, r.base+"/readyz"); code != 200 {
		t.Fatalf("readyz once the key set loads again: %d", code)
	}
}
