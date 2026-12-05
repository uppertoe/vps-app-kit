package access

import (
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
)

func TestAllowsMatrix(t *testing.T) {
	user := gateway.Identity{Email: "ann@example.org", Roles: []string{"user"}}
	admin := gateway.Identity{Email: "boss@example.org", Roles: []string{"admin"}}
	both := gateway.Identity{Email: "cat@example.org", Roles: []string{"user", "admin"}}
	editor := gateway.Identity{Email: "dan@example.net", Roles: []string{"editor"}}
	network := gateway.Identity{Roles: []string{"user"}}
	networkAdmin := gateway.Identity{Roles: []string{"admin"}}
	networkBoth := gateway.Identity{Roles: []string{"user", "admin"}}
	card := gateway.Identity{Card: "Front desk", Roles: []string{"user"}}
	emergency := gateway.Identity{Card: "ED trolley", Roles: []string{"emergency"}}
	otherCard := gateway.Identity{Card: "Room 4", Roles: []string{"visitor"}}
	personWithCardRole := gateway.Identity{Email: "x@example.org", Roles: []string{"emergency"}}
	none := gateway.Identity{Email: "eve@example.org"}

	type row struct {
		id   gateway.Identity
		want bool
	}
	cases := []struct {
		level Level
		rows  []row
	}{
		{Role("user"), []row{{user, true}, {admin, true}, {both, true}, {editor, true}, {network, false}, {card, false}, {emergency, false}, {none, false}}},
		{Role("emergency"), []row{{emergency, false}, {user, false}}},
		{CardRole("emergency"), []row{{emergency, true}, {otherCard, false}, {card, true}, {user, true}, {admin, true}, {editor, true}, {network, true}, {networkAdmin, false}, {personWithCardRole, false}, {none, false}}},
		{Role("admin"), []row{{admin, true}, {both, true}, {user, false}, {editor, false}, {network, false}}},
		{Role("Editor"), []row{{editor, true}, {admin, false}}},
		{UserOrNetwork(), []row{{user, true}, {admin, true}, {both, true}, {editor, true}, {network, true}, {card, true}, {emergency, false}, {networkAdmin, false}, {networkBoth, false}, {none, false}}},
		{Public("landing page"), []row{{user, false}}},
		{Webhook("github pushes"), []row{{user, false}}},
	}
	for _, c := range cases {
		for _, r := range c.rows {
			if got := c.level.Allows(r.id); got != r.want {
				t.Errorf("%s allows %q %v: got %v, want %v", c.level, r.id.Email, r.id.Roles, got, r.want)
			}
		}
	}
}

func TestCaddyLines(t *testing.T) {
	got := Role("admin").CaddyLines("block-skills", "block-skills:8080", 0)
	if len(got) != 1 || got[0] != `import role "block-skills" "admin" block-skills:8080` {
		t.Fatalf("got %q", got)
	}
}

func TestUserOrNetworkGuardsAsUser(t *testing.T) {
	want := Role("user").CaddyLines("caffeine", "caffeine:8080", 0)
	got := UserOrNetwork().CaddyLines("caffeine", "caffeine:8080", 0)
	if len(got) != 1 || got[0] != want[0] {
		t.Fatalf("Caddy must guard UserOrNetwork exactly as Role(\"user\"): got %q, want %q", got, want)
	}
	if UserOrNetwork().Equal(Role("user")) {
		t.Fatal("UserOrNetwork admits more than Role(\"user\"), so the two must not be equal")
	}
	if UserOrNetwork().RoleName() != "user" || UserOrNetwork().Anonymous() {
		t.Fatal("UserOrNetwork is a gated level that needs the user role")
	}
}

func TestZeroLevelIsInvalid(t *testing.T) {
	var l Level
	if l.Valid() || l.Allows(gateway.Identity{Email: "a@x.org", Roles: []string{"admin"}}) {
		t.Fatal("the zero level must admit nobody")
	}
}

func TestConstructorsRefuseBadInput(t *testing.T) {
	bad := map[string]func(){
		"empty reason":    func() { Public("") },
		"brace in reason": func() { Public("see {x}") },
		"newline":         func() { Webhook("a\nb") },
		"empty role":      func() { Role("") },
		"space in role":   func() { Role("a b") },
		"quote in role":   func() { Role(`a"`) },
		"leading hyphen":  func() { Role("-admin") },
		"card role user":  func() { CardRole("user") },
		"bad card role":   func() { CardRole("Emergency room") },
	}
	for name, f := range bad {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("expected a panic")
				}
			}()
			f()
		})
	}
}
