package testkit

import "github.com/uppertoe/vps-app-kit/manifest"

// seeder is the identity that seeds a record of table for owner: the same
// person, holding as well every role that a mode of the table, or of a
// table it belongs to, names. A reference table that only administrators
// change, such as a list of categories, is then seeded through the app's
// own store with owner.Context, without the app's Seed building an
// administrator of its own. Who owns the record is unchanged, because a
// record is owned by the address, never by a role. A card role is never
// added, because a card names nobody and cannot own a record.
func (r *runner) seeder(table, owner string) Identity {
	id := r.ids[owner]
	if !id.Named() {
		return id
	}
	cards := map[string]bool{}
	for _, role := range r.o.Manifest.Roles {
		if role.Card {
			cards[role.Name] = true
		}
	}
	have := map[string]bool{}
	for _, role := range id.Roles {
		have[role] = true
	}
	roles := append([]string(nil), id.Roles...)
	seen := map[string]bool{}
	for rec, ok := r.o.Manifest.RecordFor(table); ok && !seen[rec.Table]; rec, ok = r.o.Manifest.RecordFor(rec.ChildOf) {
		seen[rec.Table] = true
		for _, mode := range []string{rec.Read, rec.Change, rec.Create} {
			kind, role, _ := manifest.ParseMode(mode)
			if role == "" || have[role] || cards[role] || kind == manifest.ModePrivate || kind == manifest.ModePublic {
				continue
			}
			have[role] = true
			roles = append(roles, role)
		}
		if !rec.IsChild() {
			break
		}
	}
	id.Roles = roles
	return id
}
