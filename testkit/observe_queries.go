//go:build kittest

package testkit

import (
	"context"
	"database/sql/driver"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/querycapture"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/ownership"
)

// QueryPlanResult identifies the first-seen statement ordinal and its plan
// classification. Query text, argument values and SQLite details stay private.
type QueryPlanResult struct {
	Statement int
	Level     string
}

// QueryScopeReport counts SELECT, WITH, INSERT, UPDATE, DELETE and REPLACE
// executions (including failed driver attempts and rolled-back transactions).
// Preparing a statement, transaction control and PRAGMA do not count.
type QueryScopeReport struct {
	Executions int
	Distinct   int
	Findings   []QueryPlanResult
}

// QueryObservation covers the shared database and the requested fixture
// teams, in the caller's order. It contains no fixture identifiers.
type QueryObservation struct {
	App   QueryScopeReport
	Teams []QueryScopeReport
}

// ObserveQueries observes one synchronous journey through an isolated,
// file-backed policy created by ownership.NewWithStore. Seed before calling,
// and join all work in run before returning. Every required scope must execute
// a supported statement. Other team traffic makes the observation incomplete.
// For each distinct statement the plan uses its most recent argument sample.
func ObserveQueries(t testing.TB, p *ownership.Policy, teams []Identity, opts PlanOptions, run func()) (QueryObservation, error) {
	if !testing.Testing() || t == nil || run == nil || len(teams) == 0 || len(teams) > querycapture.MaxTeams || p == nil {
		return QueryObservation{}, querycapture.ErrInput
	}
	ctx := t.Context()
	names := make([]string, 0, len(teams))
	contexts := make([]context.Context, 0, len(teams))
	for _, who := range teams {
		if who.Key == Anonymous || !gateway.ValidTeam(who.Team) {
			return QueryObservation{}, querycapture.ErrInput
		}
		for _, name := range names {
			if name == who.Team {
				return QueryObservation{}, querycapture.ErrInput
			}
		}
		names = append(names, who.Team)
		fixtureCtx := who.Context(ctx)
		if name, ok := verified.Team(fixtureCtx); !ok || name != who.Team {
			return QueryObservation{}, querycapture.ErrInput
		}
		contexts = append(contexts, fixtureCtx)
	}
	s := querycapture.New(names)
	s.Contexts = contexts
	s.Run = run
	report := QueryObservation{Teams: make([]QueryScopeReport, len(teams))}
	totalFindings := 0
	s.Analyze = func(ctx context.Context, r querycapture.Reader, ordinal int, scope querycapture.Scope) error {
		out := QueryScopeReport{Executions: scope.Count, Distinct: len(scope.Statements)}
		for i, st := range scope.Statements {
			input := Plans{order: []string{st.SQL}, stmts: map[string][]driver.NamedValue{st.SQL: st.Args}}
			found, err := checkPlans(ctx, r, &input, opts)
			if err != nil {
				return querycapture.ErrPlan
			}
			for _, finding := range found {
				if totalFindings >= 256 {
					return querycapture.ErrLimit
				}
				totalFindings++
				out.Findings = append(out.Findings, QueryPlanResult{Statement: i + 1, Level: finding.Level})
			}
		}
		if ordinal == 0 {
			report.App = out
		} else {
			report.Teams[ordinal-1] = out
		}
		return nil
	}
	if err := p.ObserveTestQueries(ctx, s); err != nil {
		return QueryObservation{}, err
	}
	return report, nil
}
