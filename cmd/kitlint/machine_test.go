package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const machineJSON = `{"declaration_schema":1,"min_circuit":"v0.17.0","required_fields":["data_class","hard_unconfirmed","name","schema"]}`

const goodDecl = `{"data_class":"none","hard_unconfirmed":[],"name":"demo","schema":1}`

func machineApp(t *testing.T, kit, decl string) (root, req string) {
	root = t.TempDir()
	write(t, root, "go.mod", "module x\n\nrequire (\n\tgithub.com/uppertoe/vps-app-kit "+kit+"\n)\n")
	if decl != "" {
		write(t, root, declarationRel, decl)
	}
	req = root + "/machine.json"
	write(t, root, "machine.json", machineJSON)
	return root, req
}

func TestMachineAcceptsACurrentApp(t *testing.T) {
	root, req := machineApp(t, "v0.28.0", goodDecl)
	f, w := checkMachine(root, req)
	if len(f)+len(w) != 0 {
		t.Fatalf("flagged:\n%s\n%s", rules(f), rules(w))
	}
	if f, w := checkMachine(root, "off"); len(f)+len(w) != 0 {
		t.Fatal("off still checked")
	}
}

// The 8 December incident: monitor was built on v0.14.0, whose declaration
// had no hard_unconfirmed, and Machine refused the image at deploy.
func TestMachineRefusesAnOldKitAndADeclarationWithoutTheField(t *testing.T) {
	root, req := machineApp(t, "v0.14.0", `{"data_class":"none","name":"demo","schema":1}`)
	f, _ := checkMachine(root, req)
	got := rules(f)
	for _, want := range []string{"v0.14.0 is older than v0.17.0", "lacks hard_unconfirmed", "v0.17.0 or later"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func TestMachineRefusesAFieldItDoesNotRead(t *testing.T) {
	root, req := machineApp(t, "v0.28.0", `{"data_class":"none","hard_unconfirmed":[],"name":"demo","schema":1,"extra":1}`)
	f, _ := checkMachine(root, req)
	if !strings.Contains(rules(f), "has extra") {
		t.Fatalf("not flagged:\n%s", rules(f))
	}
}

func TestMachineWarnsOnAnotherSchemaAndWhenUnreachable(t *testing.T) {
	root, req := machineApp(t, "v0.28.0", `{"schema":2}`)
	f, w := checkMachine(root, req)
	if len(f) != 0 || len(w) != 1 {
		t.Fatalf("another schema: %v %v", f, w)
	}
	f, w = checkMachine(root, root+"/nope.json")
	if len(f) != 0 || len(w) != 1 || !strings.Contains(w[0].msg, "could not read") {
		t.Fatalf("unreachable must warn, not fail: %v %v", f, w)
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	if f, w = checkMachine(root, srv.URL); len(f) != 0 || len(w) != 1 {
		t.Fatalf("a 404 must warn, not fail: %v %v", f, w)
	}
}

func TestMachineReadsAURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(machineJSON)) }))
	defer srv.Close()
	root, _ := machineApp(t, "v0.14.0", goodDecl)
	f, _ := checkMachine(root, srv.URL)
	if !strings.Contains(rules(f), "older than v0.17.0") {
		t.Fatalf("not flagged:\n%s", rules(f))
	}
}

func TestMachineRejectsAMalformedRequirementsFile(t *testing.T) {
	root, _ := machineApp(t, "v0.28.0", goodDecl)
	for _, body := range []string{`{}`, `{"declaration_schema":1,"min_circuit":"latest","required_fields":["a"]}`, `{"x":1}`, `nope`} {
		write(t, root, "bad.json", body)
		if f, w := checkMachine(root, root+"/bad.json"); len(f) != 0 || len(w) != 1 {
			t.Errorf("%s: %v %v", body, f, w)
		}
	}
}

func TestKitVersionIn(t *testing.T) {
	for in, want := range map[string]string{
		"require github.com/uppertoe/vps-app-kit v0.9.1\n":                                       "v0.9.1",
		"require (\n\tgithub.com/other/x v1.0.0\n\tgithub.com/uppertoe/vps-app-kit v0.28.0\n)\n": "v0.28.0",
		"module x\n": "",
	} {
		if got := kitVersionIn(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
