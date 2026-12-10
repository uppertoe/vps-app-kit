//go:build kittest

package querycapture

import (
	"database/sql/driver"
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestCaptureStatementsAndBuffers(t *testing.T) {
	for _, q := range []string{"SELECT ';'", "-- heading\nSELECT [a;b], 'c'';d'; /* done */", "SELECT :name,$owner,@count,?1", "SELECT X'1234'"} {
		if _, ok := singleStatement(q); !ok {
			t.Errorf("single fixture rejected: %q", q)
		}
	}
	for _, q := range []string{"SELECT 1;SELECT 2", "SELECT 'unfinished", "SELECT 1; /* incomplete", "SELECT 1\x00", "SELECT $qualified::name(note)"} {
		if _, ok := singleStatement(q); ok {
			t.Errorf("unsupported fixture accepted: %q", q)
		}
	}
	s := New(nil)
	s.Start()
	b := []byte("before")
	s.Record("", "SELECT ?", []driver.NamedValue{{Ordinal: 1, Value: b}})
	b[0] = 'X'
	s.Record("", "SELECT ';' /* comment */", nil)
	s.Record("", "ROLLBACK", nil)
	if err := s.Freeze(); err != nil {
		t.Fatal(err)
	}
	scope := s.scopes[""]
	if scope.Count != 2 || len(scope.Statements) != 2 || string(scope.Statements[0].Args[0].Value.([]byte)) != "before" {
		t.Fatal("incorrect capture")
	}
	s.Record("", "SELECT 3", nil)
	if scope.Count != 2 {
		t.Fatal("analysis entered frozen capture")
	}
	s.Discard()
	if len(s.scopes) != 0 {
		t.Fatal("retained captured inputs")
	}
}

func TestCaptureReportsOverflowAndUnsupportedSQL(t *testing.T) {
	for _, tc := range []struct {
		q    string
		args []driver.NamedValue
		want error
	}{
		{"SELECT 1; SELECT 2", nil, ErrSQL},
		{"SELECT ?", []driver.NamedValue{{Value: strings.Repeat("x", maxArgument+1)}}, ErrLimit},
		{strings.Repeat("x", maxSQL+1), nil, ErrLimit},
		{"SELECT 1", make([]driver.NamedValue, MaxArguments+1), ErrLimit},
	} {
		s := New(nil)
		s.Start()
		s.Record("", tc.q, tc.args)
		if err := s.Freeze(); !errors.Is(err, tc.want) {
			t.Errorf("got %v, want %v", err, tc.want)
		}
	}
}

func TestCaptureBudgetsApplyAcrossTeamsAndToReplacements(t *testing.T) {
	s := New([]string{"a", "b"})
	s.Start()
	for i := range maxStatements + 1 {
		s.Record("a", "SELECT "+strconv.Itoa(i), nil)
	}
	if err := s.Freeze(); !errors.Is(err, ErrLimit) {
		t.Fatalf("distinct budget: %v", err)
	}
	s = New([]string{"a", "b"})
	s.Start()
	value := strings.Repeat("x", maxArgument)
	for i := range 40 {
		team := "a"
		if i%2 == 0 {
			team = "b"
		}
		s.Record(team, "SELECT ? /* "+strconv.Itoa(i)+" */", []driver.NamedValue{{Ordinal: 1, Value: value}})
	}
	if err := s.Freeze(); !errors.Is(err, ErrLimit) {
		t.Fatalf("shared byte budget: %v", err)
	}
	s = New(nil)
	s.Start()
	for range 70 {
		s.Record("", "SELECT ?", []driver.NamedValue{{Ordinal: 1, Value: value}})
	}
	if err := s.Freeze(); err != nil {
		t.Fatalf("replacing same argument counted prior sample: %v", err)
	}
}
