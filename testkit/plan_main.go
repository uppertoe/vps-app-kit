package testkit

import (
	"context"
	"database/sql/driver"
	"regexp"
	"slices"
	"strings"
)

// SQLite prints both a main-qualified table and a quoted alias such as
// "main.big" as main.big in EXPLAIN QUERY PLAN. It preserves the spelling
// of a real schema qualifier. Check its provenance before counting that
// table in main or treating it as a kit table.
func mainPlanTargets(ctx context.Context, db planReader, q string, args []driver.NamedValue, plan []string) (map[int]string, error) {
	if !slices.ContainsFunc(plan, mainPlanLine.MatchString) {
		return nil, nil
	}
	probe := alternateMainSpelling(q)
	if probe == q {
		return nil, nil
	}
	// Explain an equivalent statement, without executing it. Only accept
	// nodes whose target follows the spelling change, with every other
	// part of the plan unchanged. An ambiguous name remains unresolved.
	alternate, err := explain(ctx, db, probe, args)
	if err != nil || len(alternate) != len(plan) {
		return nil, err
	}
	matched := make(map[int]string)
	for i, line := range alternate {
		if line == plan[i] {
			continue
		}
		parts := mainPlanLine.FindStringSubmatchIndex(plan[i])
		if parts == nil {
			return nil, nil
		}
		schemaStart := parts[2]
		want := []byte(plan[i])
		changeMainCase(want, schemaStart)
		if line != string(want) {
			return nil, nil
		}
		matched[i] = plan[i][parts[4]:parts[5]]
	}
	return matched, nil
}

const planNamePattern = `[a-zA-Z_][a-zA-Z_0-9]*`

var (
	mainPlanLine   = regexp.MustCompile(`^(?:SCAN|SEARCH) ((?i:main))\.(` + planNamePattern + `)(?: |$)`)
	simplePlanName = regexp.MustCompile(`^` + planNamePattern + `$`)
)

// Keep quoted names, strings, comments and complete identifiers together.
// This probe recognises only ordinary source/target clauses followed by
// main and a simple table name. Other spellings can remain unresolved.
var planTokens = regexp.MustCompile(
	`(?s)--[^\n]*|/\*.*?(?:\*/|$)|` +
		`'(?:''|[^'])*'|"(?:""|[^"])*"|\[[^\]]*\]|` +
		"`(?:``|[^`])*`|" +
		`[a-zA-Z0-9_$\x{80}-\x{10FFFF}]+|[^[:space:]]`)

func changeMainCase(sql []byte, pos int) {
	if sql[pos] == 'm' {
		sql[pos] = 'M'
	} else {
		sql[pos] = 'm'
	}
}

func alternateMainSpelling(q string) string {
	type token struct {
		text string
		pos  int
	}
	var last [3]token
	var alternate []byte
	for _, pos := range planTokens.FindAllStringIndex(q, -1) {
		word := q[pos[0]:pos[1]]
		if strings.HasPrefix(word, "--") || strings.HasPrefix(word, "/*") {
			continue
		}
		if last[2].text == "." && strings.EqualFold(last[1].text, "main") && simplePlanName.MatchString(word) {
			switch strings.ToUpper(last[0].text) {
			case "FROM", "JOIN", "UPDATE", "INTO":
				if alternate == nil {
					alternate = []byte(q)
				}
				changeMainCase(alternate, last[1].pos)
			}
		}
		last[0], last[1], last[2] = last[1], last[2], token{word, pos[0]}
	}
	if alternate == nil {
		return q
	}
	return string(alternate)
}
