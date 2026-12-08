package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// machineRequirementsURL is where Machine (vps-base-template, the server
// platform) publishes what its deploy-time declaration check accepts. The
// check refuses an image whose declaration lacks a field, so an app built on
// an older Circuit (this kit) than that field needs would be held back at
// deploy. kitlint all reads the file and fails the app's own CI instead.
// It is data only: nothing fetched is run.
const machineRequirementsURL = "https://raw.githubusercontent.com/uppertoe/vps-base-template/main/scripts/server/declaration-requirements.json"

// machineRequirements is the published file. Machine tests that it says what
// its check says (docker/tests/test_check_app_declarations.py).
type machineRequirements struct {
	Schema         int      `json:"declaration_schema"`
	MinCircuit     string   `json:"min_circuit"`
	RequiredFields []string `json:"required_fields"`
}

var semverRe = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

// loadMachineRequirements reads the file from a URL or a path.
func loadMachineRequirements(src string) (*machineRequirements, error) {
	var r io.Reader
	if strings.HasPrefix(src, "https://") || strings.HasPrefix(src, "http://") {
		c := &http.Client{Timeout: 10 * time.Second}
		resp, err := c.Get(src)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("status %d", resp.StatusCode)
		}
		r = resp.Body
	} else {
		f, err := os.Open(src)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		r = f
	}
	b, err := io.ReadAll(io.LimitReader(r, 64<<10))
	if err != nil {
		return nil, err
	}
	var req machineRequirements
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return nil, err
	}
	if req.Schema < 1 || !semverRe.MatchString(req.MinCircuit) || len(req.RequiredFields) == 0 {
		return nil, fmt.Errorf("the file does not say a schema, a minimum Circuit and the required fields")
	}
	return &req, nil
}

// kitVersionIn returns the vps-app-kit version a go.mod requires, or "".
func kitVersionIn(gomod string) string {
	block := ""
	for _, line := range strings.Split(gomod, "\n") {
		t := strings.TrimSpace(line)
		switch {
		case strings.HasSuffix(t, "("):
			block = strings.Fields(t)[0]
			continue
		case t == ")":
			block = ""
			continue
		}
		if block != "require" && !strings.HasPrefix(t, "require ") {
			continue
		}
		if mm := requireLine.FindStringSubmatch(t); mm != nil && mm[1] == kitModule {
			return mm[2]
		}
	}
	return ""
}

// checkMachine fails an app that Machine would hold back at deploy: a kit
// older than the minimum Machine publishes, or a deploy/declaration.json
// whose schema or fields differ from the ones Machine reads. Machine being
// unreachable is a warning, not a failure, so a network fault never fails an
// app's CI.
func checkMachine(root, src string) (findings, warnings []finding) {
	if src == "" || src == "off" {
		return nil, nil
	}
	req, err := loadMachineRequirements(src)
	if err != nil {
		return nil, []finding{{"go.mod", "machine", "could not read what the server platform (Machine) requires, so the kit version and the declaration were not compared with it: " + err.Error()}}
	}
	if b, err := os.ReadFile(filepath.Join(root, "go.mod")); err == nil {
		if v := kitVersionIn(string(b)); v != "" && semverLess(v, req.MinCircuit) {
			findings = append(findings, finding{"go.mod", "machine", fmt.Sprintf(
				"vps-app-kit (Circuit) %s is older than %s, the oldest whose declarations the server platform (Machine) accepts: a server would refuse this app's image at deploy. Update vps-app-kit to %s or later, then run make generate", v, req.MinCircuit, req.MinCircuit)})
		}
	}
	b, err := os.ReadFile(filepath.Join(root, declarationRel))
	if err != nil {
		return findings, warnings // checkDeclarationPresent says so
	}
	var d map[string]json.RawMessage
	if err := json.Unmarshal(b, &d); err != nil {
		return append(findings, finding{declarationRel, "machine", "the declaration is not a JSON object; run make generate"}), warnings
	}
	var schema int
	if err := json.Unmarshal(d["schema"], &schema); err != nil {
		return append(findings, finding{declarationRel, "machine", "the declaration has no schema number (or it is not a number); run make generate"}), warnings
	}
	if schema != req.Schema {
		// Machine reads other schemas as "no declaration"; it is not refused.
		return findings, append(warnings, finding{declarationRel, "machine", fmt.Sprintf("the declaration is schema %d and Machine reads schema %d, so a server will not compare it with what it allows", schema, req.Schema)})
	}
	var missing, unknown []string
	want := map[string]bool{}
	for _, f := range req.RequiredFields {
		want[f] = true
		if _, ok := d[f]; !ok {
			missing = append(missing, f)
		}
	}
	for f := range d {
		if !want[f] {
			unknown = append(unknown, f)
		}
	}
	sort.Strings(missing)
	sort.Strings(unknown)
	switch {
	case len(missing) > 0:
		findings = append(findings, finding{declarationRel, "machine", fmt.Sprintf(
			"the declaration lacks %s, which the server platform (Machine) requires, so a server would refuse this app's image at deploy; rebuild with vps-app-kit (Circuit) %s or later and run make generate",
			strings.Join(missing, ", "), req.MinCircuit)})
	case len(unknown) > 0:
		findings = append(findings, finding{declarationRel, "machine", fmt.Sprintf(
			"the declaration has %s, which the server platform (Machine) does not read, so a server would refuse this app's image at deploy until its scaffold is updated",
			strings.Join(unknown, ", "))})
	}
	return findings, warnings
}
