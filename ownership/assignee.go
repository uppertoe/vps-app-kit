package ownership

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
)

func checkAssigneeColumn(ctx context.Context, db *sql.DB, t table) error {
	var typ string
	var required bool
	var primaryKey int
	var def sql.NullString
	col := t.assignee.Column
	err := db.QueryRowContext(ctx, `SELECT type, "notnull", pk, dflt_value FROM pragma_table_xinfo(?) WHERE name = ?`, t.name, col).Scan(&typ, &required, &primaryKey, &def)
	if err != nil {
		return fmt.Errorf("ownership: checking %s.%s: %w", t.name, col, err)
	}
	if !strings.EqualFold(typ, "TEXT") || required || primaryKey != 0 || (def.Valid && !strings.EqualFold(strings.TrimSpace(def.String), "NULL")) {
		return fmt.Errorf("ownership: %s.%s must be a nullable TEXT column with a NULL default", t.name, col)
	}
	return plainColumn(ctx, db, t.name, col, "assignee")
}

func (p *Policy) tableReach(t table, r rule, who gateway.Identity) reach {
	base := p.reach(r, who)
	if base == own && t.assignee.Column != "" && p.holds(who, t.assignee.Role) {
		return assigned
	}
	return base
}

// A grant or scope checks its request when the store asks for the predicate.
// The resulting SQL checks the file and row, and carries no live caller.
type requestBinding struct {
	token any
	who   gateway.Identity
}

func bindRequest(ctx context.Context, t table, who gateway.Identity) *requestBinding {
	if !t.assignmentBound {
		return nil
	}
	return &requestBinding{verified.Token(ctx), who}
}

func (b *requestBinding) matches(ctx context.Context) bool {
	if b == nil {
		return true
	}
	if ctx == nil || b.token == nil || b.token != verified.Token(ctx) || b.who.Team == "" {
		return false
	}
	who := identity(ctx)
	return who.Team == b.who.Team && who.Email == b.who.Email && who.Card == b.who.Card && slices.Equal(who.Roles, b.who.Roles)
}

func (b *requestBinding) inFile(c cond) cond {
	if b == nil {
		return c
	}
	c.sql = "(" + c.sql + ") AND EXISTS (SELECT 1 FROM main.kit_team WHERE team = ?)"
	c.args = append(append([]any(nil), c.args...), b.who.Team)
	return c
}
