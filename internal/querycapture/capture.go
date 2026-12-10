//go:build kittest

// Package querycapture carries a bounded query recording across the guarded
// SQL and team-store packages in test builds.
package querycapture

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	MaxTeams      = 8
	maxStatements = 128 // per database
	maxSQL        = 16 << 10
	maxArgument   = 32 << 10
	MaxArguments  = 128
	maxBytes      = 1 << 20 // shared across all scopes
)

var (
	ErrInput = errors.New("query observation: invalid fixture or unsupported database")
	ErrBusy  = errors.New("query observation: database already has an observation")
	ErrLimit = errors.New("query observation: capture limit exceeded; results are incomplete")
	ErrSQL   = errors.New("query observation: unsupported statement; results are incomplete")
	ErrScope = errors.New("query observation: missing, unexpected or invalidated fixture scope")
	ErrPlan  = errors.New("query observation: plan analysis could not complete")
)

type Reader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type Statement struct {
	SQL  string
	Args []driver.NamedValue
	size int
}

type Scope struct {
	Count      int
	Statements []Statement
	index      map[string]int
}

// Binding belongs to one Store. Its existing and future team handles retain
// only this binding, never a completed session or its captured arguments.
type Binding struct{ Active atomic.Pointer[Session] }

type Session struct {
	mu      sync.Mutex
	frozen  bool
	started bool
	err     error
	bytes   int
	scopes  map[string]*Scope
	// Run and Analyze are supplied by testkit; handles never leave Circuit.
	Run      func()
	Teams    []string
	Contexts []context.Context
	Analyze  func(context.Context, Reader, int, Scope) error
}

func New(teams []string) *Session {
	s := &Session{Teams: teams, scopes: make(map[string]*Scope, len(teams)+1)}
	s.scopes[""] = &Scope{index: map[string]int{}}
	for _, team := range teams {
		s.scopes[team] = &Scope{index: map[string]int{}}
	}
	return s
}

func (s *Session) Start() { s.mu.Lock(); s.started = true; s.mu.Unlock() }

func (s *Session) Invalidate(team string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.scopes[team] != nil {
		s.err = ErrScope
	}
}

func (s *Session) Overflow() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started && !s.frozen {
		s.err = ErrLimit
	}
}

func (s *Session) Freeze() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.frozen = true
	if s.err != nil {
		return s.err
	}
	for _, scope := range s.scopes {
		if scope.Count == 0 {
			return ErrScope
		}
	}
	return nil
}

// Check reads a frozen capture. The registered handles remain reserved until
// analysis finishes, so a concurrent session cannot capture analysis queries.
func (s *Session) Check(ctx context.Context, r Reader, team string, ordinal int) error {
	s.mu.Lock()
	scope := s.scopes[team]
	err := s.err
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.Analyze(ctx, r, ordinal, *scope)
}

func (s *Session) Discard() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.frozen = true
	clear(s.scopes)
}

func (s *Session) Record(team, query string, args []driver.NamedValue) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started || s.frozen || s.err != nil {
		return
	}
	scope := s.scopes[team]
	if scope == nil {
		s.err = ErrScope
		return
	}
	if len(query) > maxSQL || len(args) > MaxArguments {
		s.err = ErrLimit
		return
	}
	verb, ok := singleStatement(query)
	if !ok {
		s.err = ErrSQL
		return
	}
	switch verb {
	case "BEGIN", "END", "COMMIT", "ROLLBACK", "SAVEPOINT", "RELEASE", "PRAGMA":
		return
	case "SELECT", "WITH", "INSERT", "UPDATE", "DELETE", "REPLACE":
	default:
		s.err = ErrSQL
		return
	}
	index, exists := scope.index[query]
	if !exists && len(scope.Statements) >= maxStatements {
		s.err = ErrLimit
		return
	}
	size := len(query) + len(args)*64
	for _, arg := range args {
		n := len(arg.Name)
		switch value := arg.Value.(type) {
		case string:
			n += len(value)
		case []byte:
			n += len(value)
		case time.Time:
			zone, _ := value.Zone()
			n += len(zone) + 128
		case int64, float64, bool, nil:
		default:
			s.err = ErrSQL
			return
		}
		if n > maxArgument {
			s.err = ErrLimit
			return
		}
		size += n
	}
	old := 0
	if exists {
		old = scope.Statements[index].size
	}
	if s.bytes-old+size > maxBytes {
		s.err = ErrLimit
		return
	}
	// Clone substrings as well as mutable byte slices; a short substring may
	// otherwise hold an unbounded backing allocation alive.
	cp := make([]driver.NamedValue, len(args))
	for i, arg := range args {
		cp[i] = arg
		cp[i].Name = strings.Clone(arg.Name)
		switch value := arg.Value.(type) {
		case []byte:
			cp[i].Value = bytes.Clone(value)
		case string:
			cp[i].Value = strings.Clone(value)
		case time.Time:
			zone, offset := value.Zone()
			cp[i].Value = value.In(time.FixedZone(strings.Clone(zone), offset))
		}
	}
	if !exists {
		query = strings.Clone(query)
		index = len(scope.Statements)
		scope.index[query] = index
		scope.Statements = append(scope.Statements, Statement{SQL: query})
	}
	scope.Statements[index].Args = cp
	scope.Statements[index].size = size
	scope.Count++
	s.bytes += size - old
}

type analysisContextKey struct{}

// AnalysisContext identifies messages from a test-only planning lease so
// the normal store can log a fixed diagnostic when it must reopen a file.
func AnalysisContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, analysisContextKey{}, true)
}
func IsAnalysis(ctx context.Context) bool { return ctx.Value(analysisContextKey{}) == true }
