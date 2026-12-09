package manifest_test

import (
	"strings"
	"testing"
)

func TestTenancyGlobalTables(t *testing.T) {
	ok := rvTenancy + "  global:\n    - {table: currencies, reason: The list belongs to no team}\nrecords:\n" + rvRequests
	m, err := rvParse(ok)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Tenancy.Global) != 1 || m.Tenancy.Global[0].Table != "currencies" {
		t.Fatalf("%+v", m.Tenancy)
	}
	for name, c := range map[string]struct{ global, want string }{
		"a declared table": {"{table: requests, reason: x}", "cannot also be global"},
		"listed twice":     {"{table: a, reason: x}, {table: a, reason: y}", "listed twice"},
		"no reason":        {"{table: a}", "reason"},
		"a blank reason":   {"{table: a, reason: ' '}", "reason"},
		"a bad name":       {"{table: Currencies, reason: x}", "lower-case"},
		"a kit table":      {"{table: kit_jobs, reason: x}", "kit keeps"},
		"a misspelt key":   {"{table: a, reasn: x}", "reasn"},
	} {
		_, err := rvParse(rvTenancy + "  global: [" + c.global + "]\nrecords:\n" + rvRequests)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}
