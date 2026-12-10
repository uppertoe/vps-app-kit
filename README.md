# vps-app-kit

vps-app-kit is Circuit, the component of Backbar that holds the behaviour that
apps share. Backbar is a platform that lets small organisations run small, secure and inexpensive apps built largely with AI help;
[How it fits together](https://github.com/uppertoe/vps-base-template/blob/main/design-docs/how-it-fits-together.md) describes the whole platform.

Circuit is the shared Go module behind every app made from Gas, which is
[vps-app-template](https://github.com/uppertoe/vps-app-template). The kit
holds the parts that must behave identically in every app on Backbar: how
an app reads the sign-in gateway's identity, how each route declares who may
reach it, the security headers, SQLite, outbound connections and webhooks.

An app depends on the kit through one line in `go.mod`, and Renovate proposes
each new release. Authors do not edit the kit; a change here reaches every app
at its next update.

## Contents

| Section | What it covers |
|---|---|
| [Packages](#packages) | Each package and command, with what it does |
| [Access levels](#access-levels) | The levels a route can declare, and the Caddy guard for each |
| [Using it](#using-it) | A first router, step by step |
| [Portability](#portability) | Running the kit without the platform |
| [Signed identity](#signed-identity) | The gateway's signed assertion, enforcement, key rotation and testing |
| [Health, readiness and shutdown](#health-readiness-and-shutdown) and [Lifecycle](#lifecycle) | The probes, the five stages and draining |
| [Recurring work](#recurring-work) | Schedules that survive downtime, and what a missed run becomes |
| [Work that must run in one place](#work-that-must-run-in-one-place), [Background work](#background-work) and [Email through the job queue](#email-through-the-job-queue) | Leases, the job queue and mail |
| [Noticeboard events](#noticeboard-events) and [Shown inside the Front desk](#shown-inside-the-front-desk) | Reporting events and framing an app |
| [Records within a page](#records-within-a-page) | Declaring tables, teams, records added for someone else and the access matrix |
| [Device cookies](#device-cookies) | The one place an app may set a cookie |
| [Migrations that keep existing rows](#migrations-that-keep-existing-rows) and [Whether the previous release survives a rollback](#whether-the-previous-release-survives-a-rollback) | The migration tests and the rollback promise |
| [Upgrading from v0.28](#upgrading-from-v028), [Upgrading from v0.15](#upgrading-from-v015) and the earlier "Upgrading from" sections that follow it | Steps for each release that needs a change in an app |
| [CI for apps](#ci-for-apps) | The reusable workflow and its checks |
| [Versions](#versions) | Semantic versioning and cutting a release |

The explanatory pages are in [design-docs](design-docs/_index.md).
The [feature register guide](register/README.md) explains how to search existing
capabilities and freeze the source commits for a reproducible run.

[Why this stack](design-docs/why-this-stack.md) explains why apps are
written in Go with SQLite, htmx and HTML rendered on the server, and when an
app should be built some other way.

## Packages

| Package | What it does |
|---|---|
| `gateway` | Reads `Remote-Email`, `Remote-User` and `Remote-Roles` into an `Identity`. Refuses a repeated or malformed header. Verifies the gateway's signed identity assertion, `Remote-Assertion`, against the published keys. The dev stand-in exists only in binaries built with `-tags dev`. |
| `access` | The five access levels a route can have, each matching one Caddy guard. |
| `router` | Registers routes with their levels, enforces each level in the app as well as in Caddy, deletes identity headers on public and webhook routes, caps the requests answered at once with a fast 503 beyond it, and generates the app's `.caddy` snippet from the route list. |
| `secure` | Content Security Policy with a per-response nonce and no `unsafe-eval` or `unsafe-inline`, the other security headers, the same-origin check on writes, body limits and `no-store` on signed-in pages. `ClientAddr` gives the visitor's address behind Caddy, and `Limiter` with `AddrKey` limits a public form by it. |
| `assets` | Content-hashed static URLs (`{{asset "app.css"}}`) served with a year's cache, and `no-cache` for any other URL. |
| `serve` | JSON logs to stdout, a request log with no personal data, the `/readyz` readiness probe, the `X-Release` header, graceful shutdown and the `-healthcheck` probe. |
| `release` | Names the build the app is running, from `RELEASE_ID`, a link-time flag or the git commit. |
| `lifecycle` | Tracks the app from starting through ready, active and draining to stopped, and starts background work only once the app is active. |
| `sqlitex` | Opens SQLite with WAL (confirmed, or it refuses to open), `synchronous=FULL` and foreign keys on an engine no older than 3.51.3, reports how long queries waited for the connection, how often a transaction was retried, the longest and slow transactions, the statements run and the WAL's size (`Counters`, `LogEvery`), runs numbered migrations and refuses an edited one, reports whether every migration has run, checks integrity, and writes the `VACUUM INTO` snapshot the backup copies. Every transaction begins `IMMEDIATE`, so a check and a write inside one transaction cannot be split, even by a second container on the same file; `RetryBusy` runs a transaction again when that container held the lock past the busy timeout. |
| `seed` | Builds deterministic synthetic data for performance tests: a `Plan` gives each record's owner, team, time and text from its index alone, skewed so that a few owners hold most records; `ViaStore` seeds through the app's own store up to 10,000 records, `Bulk` writes larger sets and `Verify` reads a sample back through the store, and `Checksum` proves two datasets are the same. `seed.As(ctx, identity)` makes a context act as a verified team and person, for an offline seeding command (an app's `cmd/seed`), in both storage modes; for files, call `teamstore`'s `Ensure` on that context first, as the router does. It exists only in a binary built with `-tags kitseed` (`go run -tags kitseed ./cmd/seed`) or `-tags kittest`, so a build without them cannot refer to it, and `kitlint` refuses the tag in a Dockerfile, a build input or beside `GOFLAGS`, and a call outside `cmd/seed` or a test file, and the server itself refuses to serve (`serve.RunWith`) when the binary carries `kittest` or `kitseed`, or `dev` on anything but a loopback address. A command that must act as a team in production, such as an admin tool or a back-fill, is deliberately not offered. |
| `egress` | The only HTTP client an app uses for outside services. Reaches only the hosts in `app.yaml`, over HTTPS on port 443, and never an internal address other than the server's egress proxy (`VPS_EGRESS_PROXY`). |
| `wallclock` | Loads the app's time zone from the embedded zone database, reads a date and time a person typed as an instant and refuses a time the clocks skip or repeat unless the app chooses one, gives a day's start and end (23 or 25 hours when the clocks change), and writes UTC stamps that sort as text and UTC times for calendar files. |
| `webhook` | Verifies signed deliveries (Standard Webhooks and GitHub), refuses stale and replayed ones, and rate-limits refusals. |
| `lease` | Lets one process at a time run work that must not run twice, such as a scheduled job, when two versions of the app share one database during a deploy. |
| `schedule` | Recurring work that survives downtime: each occurrence is written to the app's database with a stable key, a stated rule (`coalesce`, `all` or `skip`) decides what a missed run becomes, runs never overlap unless asked, and a restore from an older backup runs an occurrence once. Built on `jobs`, `lease` and `wallclock`. |
| `jobs` | A small job queue in the app's SQLite database, and the default way to do work outside a request: a fixed number of workers, retries with a growing delay, recovery of jobs a crash left running, and idempotency keys. |
| `mail` | Sends plain-text email through SES over SMTP with STARTTLS, to a demonstration's capture listener, or prints it to the log in development, chosen with `FromEnv`; `NewQueue` sends through the job queue. Refuses line breaks in any header. |
| `device` | Keeps a small, signed value in a cookie on the visitor's device, for an app that must tell devices apart when nobody is signed in. It is the only way an app reads or writes a cookie, and it can read an older itsdangerous cookie once so that a device keeps its identity when an app moves from Python. |
| `provisional` | Finds the decisions an unattended build marked `provisional:` for the author to confirm, and the hard-to-undo ones marked `provisional: HARD:`. kitlint and the declaration read them with it. |
| `manifest` | Reads and validates `app.yaml` (an app with no website says `site: false`), and generates the app's connections page for its design docs. |
| `ownership` | Decides which records a person may read or change within a page, from the tables declared under `records` in `app.yaml`. `Check` gives a `Grant` for one record, `Visible` a `Scope` for a list, and `Unrestricted` reaches everyone's records for a published reason. |
| `teamstore` | Keeps each team's records in a SQLite file of its own, `<data>/teams/<team>/team.db`, and hands a request or a job the handle of its own team's file only. No function takes a team identifier: `Tx` and `Read` read the team from the context that the router or the job queue verified, and give the function a transaction or a `Reader`, never the `*sql.DB`. A file names its team and is refused in another team's folder, refuses `ATTACH`, `VACUUM INTO` and `load_extension`, migrates on its own when opened (`MigrateAll` migrates every file at start-up, and one team's failed migration marks only that team broken for a minute), refuses a Tx or Read while another is running for the same request or job, nested or from another goroutine (one connection, so it would wait for ever: make one Tx or Read at a time for each request, and run parallel queries inside one Read), refuses a link in place of a team folder or file, is closed after five idle minutes, and is held to 16 open handles, of which running jobs may hold half. `Ensure`, called by the router, is the only way a file is created. `NewID` makes the global record identifier. `CheckScope` compares the tables that `app.yaml` declares with those that exist, and refuses an undeclared table in the app's database, a team column in a `scope: app` table, and a table in the wrong place. Designed in `design-docs/proposals/file-per-team.md`; `ownership.NewWithStore` is the way an app starts with it: it checks the settings, runs `CheckScope` and `MigrateAll` before the app serves, and tells the router, which then creates a verified team's file on its first request, binds every write to the team without `BindTeam`, and adds the hidden `kit_team` field, `hx-headers` and a `kit-team` meta tag to each HTML page it sends. `kitlint` refuses table-creating SQL outside migrations, `ATTACH`, a second database opened, and a GET handler that writes, and `testkit.TwoFiles` puts a record in two real team files and fails when a route shows one team the other's record. `Ensure` creates at most `MaxTeams` files (default 1,000, or `KIT_TEAM_MAX`), counting those already present, and refuses a new team beyond that with `ErrTooManyTeams` and a log line. `kitlint` works from names and string literals, so it does not see SQL built at run time, a database opened through a helper in another package or by another name, or a write reached through an interface or a function value; it is a backstop for a mistake, and the server contains a hostile author. `Usage` counts the rows of each team table in the team's file (and records the team's row count and file size in `kit_team_stats`, which only the kit writes). `Expire` writes the team's row in `kit_team_tombstone`, deletes its jobs, waits for the requests and jobs holding the file, removes the team's folder and runs the `OnExpire` hooks; a tombstoned team gets a 403 and no file, until the coordinator calls `/_kit/team/clear` with the same token (`teams.PathClear`). A start-up sweep removes the folder of any tombstoned team that a restore has brought back. `EnqueueEachTeam` queues one job for each team that has a file, whether or not it holds a record, and the job's handler reaches only that team's file. `kitmutate` has a `team` arm for these apps, which hands the lookup the first team's file whoever asks, and `kitcompat -team-migrations <folder>` checks the team migrations as it checks the app's. |
| `testkit` | Tests an app against its access matrix, `design-docs/access-matrix.md`, as six kinds of reader, and adds the tampering cases to every action. `testkit.Migrations` runs each migration against a database that already holds rows, and fails when one loses them. An app's tests are run with `go test -tags kittest ./...`: only a build with that tag lets testkit attach a verified team, and without it a test that asks for one stops with a message that says so. |
| `declaration` | Builds the app's declaration from `app.yaml` and the route list: its data class, outside services, roles, card roles and pages, members groups and open paths, and any hard-to-undo decision still marked `provisional: HARD:` (`hard_unconfirmed`, written as `[]` when none waits, and as `null`, which a server refuses, when `Build` runs outside the app's root; `BuildIn` names the root). `make generate` writes it to `deploy/declaration.json`, and the publish job adds it to the image as the label `org.vps-app-kit.declaration`, which a server reads without running the image. |
| `cmd/kitlint` | The checker the CI workflow runs on an app: no network clients and no cookies outside the kit, no PRAGMA, SQLite schema table or database clock in the app's SQL, no markup that breaks the CSP, and (`kitlint all`) the rest of the repository. |
| `cmd/kitcompat` | Runs the previous release's tests with this release's migrations, the proof behind `vps-scaffold.deploy.migration: compatible`. |
| `cmd/kitgate` | Compares the level each route declares with the access matrix's Route column, then tests the app's access rules through the production Caddy and the published gateway, signing in for real as several kinds of person, with the gateway signing every identity and the app checking it. |
| `cmd/kitmutate` | Proves that the access matrix would catch a missing ownership check, by running the app's tests with the checks on each declared table switched off in turn, and with the assertion's signature check switched off. |

## Access levels

| Level | Caddy guard | Admits |
|---|---|---|
| `access.Public(reason)` | `strip_public` | Anyone; the app receives no identity |
| `access.Webhook(reason)` | `strip_public` | A delivery with a valid signature; no identity |
| `access.Role(name)` | `import role "<app>" "<name>"` | A signed-in person who holds the role in the app; any of the app's roles satisfies `user` |
| `access.UserOrNetwork()` | `import role "<app>" "user"` | Whoever `Role("user")` admits, and also a request with no address: one admitted by a network that holds the app's user role, or a break-glass card holding the user role |
| `access.CardRole(name)` | `import role "<app>" "<name>"` | A break-glass card holding the card role or the user role, anyone holding any of the app's ordinary roles, and a network that holds the user role |

Every app has the `user` role and needs it on at least one route. Any other
role is declared under `roles` in `app.yaml`, with the label the gateway's
admin pages show. Those pages decide who holds each role: a domain group such
as everyone at one organisation, a list, named people, a break-glass card or
guests. A handler asks about the person with `id.HasRole("admin")`.

A role given to a network admits a request with nobody signed in. Caddy
passes such a request, but `access.Role` refuses it in the app, because a
handler that keys data by the person's address would otherwise act for nobody.
`access.UserOrNetwork()` admits it. Use that level only on routes whose
handlers work without an address: there `id.Named()` may be false, and a
handler that needs to tell one device from another keeps a `device` cookie.
A network holds only the user role, so no other role has a network variant.

A break-glass card's session reaches the app as a card, not a person:
`id.IsCard()` is true, `id.Card` is the card's label, there is no address,
and the card holds exactly one role. Never store the label as though it were
an address. `access.Role` refuses every card, because its handlers may key
data by the address.

A card holds either the user role, which opens the pages registered with
`access.UserOrNetwork()`, or a card role. A card role is declared under
`roles` in `app.yaml` with `card: true`, and the pages it opens are
registered with `access.CardRole("emergency")`. The gateway gives a card role
only to cards, and the generated snippet marks it with
`# scaffold-card-roles:`. A card role is the lowest tier: its pages also
admit everyone holding an ordinary role in the app and the organisation's network,
so a card with a card role reaches exactly those pages and nothing else.

```yaml
roles:
  - name: emergency
    label: Emergency card
    card: true
```

Each card lands on one page, chosen when the card is made on the gateway's
admin pages from the pages the app lists under `card_pages`. Each must be a
GET route whose level opens it to a card, `access.UserOrNetwork()` or
`access.CardRole(...)`; the generator refuses any other, and writes the list
as `# scaffold-card-pages:`.

```yaml
card_pages:
  - path: /
    label: Handbook home page
```

An app's `cmd/server` passes `Card: r.Card` with each role it gives
`router.Site`, and the card pages as `router.Site.CardPages`.

A path has one level whatever the method, because Caddy matches on the path
alone. The router panics at start-up on a route with no level, two levels on
one path, or two routes that Caddy could not tell apart. The generated
snippet answers any path the app did not register with 404, to holders of the
user role only, so nothing undeclared reaches the app.

## Using it

```go
rt := router.New(router.Options{PublicOrigin: cfg.PublicURL, Deny: pages.Deny})
rt.Handle("GET /static/", access.Public("stylesheets, scripts and images"), static.Handler())
rt.HandleFunc("GET /{$}", access.Public("landing page"), h.home)
rt.HandleFunc("GET /records/", access.Role("user"), h.records)
rt.HandleFunc("POST /admin/settings", access.Role("admin"), h.saveSettings)

snippet, err := rt.Caddy(router.Site{Name: "myapp", Host: m.SiteHost(), Label: m.Title,
	Roles: []router.RoleDecl{{Name: "admin", Label: "Administrator"}}})

// Or build the Site from app.yaml, and the declaration beside the snippet:
snippet, err = rt.Caddy(declaration.Site(m))
d, err := declaration.Build(m, rt)
b, err := d.JSON() // deploy/declaration.json, one line
```

The template wires all of this up already. Start there rather than here.

### An app with no website

An app that only does scheduled or background work, and receives no requests,
declares `site: false` in `app.yaml` and leaves out `subdomain` and `port`:

```yaml
name: nightly
title: Nightly digest
site: false
data_class: personal
```

An app that leaves `site` out, or writes `site: true`, is unchanged: it needs a
`subdomain`, and its `port` defaults to 8080. With `site: false` the manifest
refuses `subdomain`, `port`, `webhooks`, `roles`, `card_pages`, `members`, `records`, `teams`, `events` and `resources`,
because nobody can reach the app to use them, and `SiteHost` returns `""`.
`declaration.Build` accepts a nil router, or one that holds only `/healthz`,
and refuses any other route. It writes the same fields as for any app, with
every list empty, so Machine reads the declaration without a new schema, and
Machine's route renderer needs no `.caddy` file for the app. The container's
healthcheck has no address to call, so the app needs one that reads a file or
the database instead.

## Portability

Nothing in the kit needs the platform at run time. The kit reads who is
signed in from three request headers, `Remote-Email`, `Remote-User` and
`Remote-Roles`, so any sign-in proxy that sets them can stand in for the
gateway. The proxy in front must delete the copies a client sends and must be
the only way to reach the app. With `GATEWAY_ASSERTION=off`, the default, the
app does not look for the gateway's signature. The template's standalone
profile runs an app this way behind Caddy and Authelia, with Authelia's groups
as the app's roles. Its guide,
[docs/STANDALONE.md](https://github.com/uppertoe/vps-app-template/blob/main/docs/STANDALONE.md),
sets out what the app keeps and what it gives up, and the template's CI checks
the profile on every change.

## Signed identity

The gateway signs every identity it sends. Beside the `Remote-*` headers,
Caddy passes the app `Remote-Assertion`, a token that lasts 60 seconds, signed
with Ed25519, whose claims repeat the headers for one app. The headers alone
are trustworthy only while Caddy is the sole way into the container. An app
that checks the assertion refuses a forged identity even from a request that
reached it some other way, because only the gateway holds the signing key.

On every gated request the router checks that the request carries exactly one
assertion, signed by a key in the published key set and naming that key. The
assertion must be issued for this app, inside its lifetime with 30 seconds'
allowance for clock difference, and its claims must equal `Remote-User`,
`Remote-Email` and `Remote-Roles` byte for byte. The assertion may last at
most five minutes from its issue, and the gateway's last 60 seconds. An assertion issued for
another app is refused, so a token captured from one app cannot be replayed
against another. Once the assertion verifies, `id.Reader` says whether the
gateway admitted a person, a network or a card.

The app names itself to the router with `App`, the `name` in `app.yaml`, which
is the audience the gateway signs:

```go
rt := router.New(router.Options{PublicOrigin: cfg.PublicURL, App: m.Name, Log: log, Deny: pages.Deny})
```

Two settings in the app's `.env` decide the rest.

| Setting | Values | Default |
|---|---|---|
| `GATEWAY_ASSERTION` | `off`, `warn` or `enforce` | `off` |
| `GATEWAY_SIGNING_KEYS_FILE` | The path of the mounted key set | `/etc/vps-auth/signing-keys.pub` |
| `GATEWAY_ASSERTION_ISSUER` | The gateway's origin, such as `https://auth.example.org`; when set, an assertion from any other issuer is refused | Unset, which accepts any issuer whose key the file lists |

In `off` the app behaves as it did before the assertion existed. In `warn` it
checks every assertion, logs each failure, and still admits the request on its
headers. The log line names the path and the reason, never the token or the
person, and each reason is logged at most once a minute with a count of the
others. Failures held back by that limit are logged when the app shuts down. In `enforce` it refuses with 401 every gated request whose assertion
is missing or fails any check. An app in `warn` or `enforce` refuses to start
without `App`, and an app in `enforce` refuses to start when the key set does
not load or lists no key.

A server with two gateways, each for its own domain, sets
`GATEWAY_ASSERTION_ISSUER` on each app to the gateway that guards it, so that
an assertion from the other gateway is refused even when both key sets are
mounted.

The key set refuses a key that is not a canonical Ed25519 point or that has
small order, since anyone can sign for such a key. The app warns at start-up
when the file can be changed by anyone but its owner.

The key set is the gateway's `signing-keys.pub` in the server repo, one
`kid x` line per key, and the platform provides it to the app. Once the app
passes `App`, its generated snippet carries the line
`# scaffold-signed-identity -- …`, and the server's route renderer mounts the
key set of the gateway that guards the app, read-only, at
`/etc/vps-auth/signing-keys.pub`. The renderer refuses to render while that
gateway has no `signing-keys.pub`, so the gateway's key must be generated
before such an app is added. The app's compose file mounts nothing itself, and
`kitlint all` warns if it does. The marker follows `App` rather than
`GATEWAY_ASSERTION`, because the snippet is generated without the server's
settings and one committed snippet serves every server, whatever mode each
sets; the mount does nothing while a server leaves the app `off`.

### Moving a server to enforce

The default stays `off` in this release, and the template will move to
`warn` and then to `enforce` once real servers have run `warn` cleanly. Each
server moves in three steps.

1. Confirm that the gateway signs. Its start-up log says which key it signs
   with and that `signing-keys.pub` lists it. If the gateway says it sends no
   `Remote-Assertion`, generate its key first, as the gateway's README
   describes.
2. Set `GATEWAY_ASSERTION=warn` in the app's settings and deploy. The
   platform already mounts the key set.
   The app's start-up log reads `signed identity: warn` with the number of
   keys it loaded.
3. Watch the app's log for `signed identity: a gated request would be refused
   in enforce mode`. Once a week of ordinary use has passed without one, set
   `GATEWAY_ASSERTION=enforce` and deploy.

If a warning names a missing assertion, the gateway is not signing or Caddy is
not passing the header; check the gateway's start-up log and the guard
snippets' version. If it names an unknown key, the app's copy of the key set
is older than the gateway's key. If it names headers that differ, report it,
because the gateway never sends headers that differ from what it signs.

### Rotating the gateway's key

The app accepts every key the file lists, and reads the file again when it
changes, at most every five seconds, or within a second when an assertion
names a key it does not know. A rotation therefore needs no restart of any
app.

1. Generate the next key and add its line to `signing-keys.pub` beside the
   current one. Deploy, so every app accepts both.
2. Move the gateway to the next key and deploy.
3. Remove the old line once the gateway has signed with the new key for a few
   minutes, and deploy.

If the file stops parsing or is deleted, the app keeps the keys it already
loaded, so it stays up, but it logs an error at each attempt to read the file
again and `/readyz` answers unready until the file loads. A deploy with a
broken file therefore fails its readiness check. A key removed from the file
is refused only once the file parses again, so check that the deploy that
removes a key finished cleanly before relying on the removal.

### Claims added later

The assertion's identity claims are bound to their headers through one table
in `gateway/assertion.go`. A claim the assertion does not carry binds its
header to empty. The `team` claim has no header: the gateway sends the
team only inside the assertion, and the router deletes any `Remote-Tenant`
header on every route (see "Records kept apart for each team"). The
verifier ignores claims it does not know, `uid` among them.

### Testing with signed identity

`testkit.SignedIdentity(t, m.Name)` makes a throwaway key, sets
`GATEWAY_ASSERTION=enforce` for the rest of the test, and returns a signer.
Call it before the app builds its router and pass the signer to `testkit.Run`
as `Options.Signer`. Every request in the matrix then carries a valid
assertion, and testkit sends each admitted request again five ways, each of
which must be refused with 401: with no assertion, with a forged signature,
with an assertion for another app, with an expired one, and with headers that
differ from it.

### When the app is busy

The router answers at most 32 requests at once. A request beyond that waits
in a queue of 64 for up to half a second, and if no slot comes free it is
answered 503 at once, with `Retry-After: 2` and no caching. A burst therefore
slows nobody already being served, and the app never takes on more work than
its memory allows. `GET /healthz` is never held back, so the container's
health check stays green under load. Webhook deliveries are held back like
any other request, because the sender retries a delivery answered 503.

Set `MaxInFlight`, `MaxQueue`, `QueueWait` and `RetryAfter` in
`router.Options` to change the limits; 0 keeps each default, and a negative
`MaxInFlight` switches the limit off. `rt.Load()` returns the counts in
flight, waiting and turned away, and nothing about any request.

The busy answer names the app, so set `AppName` to the title in `app.yaml`:
"Recipe box has more requests than it can answer at the moment. Please try
again in a few seconds." Without a name it reads "This app". The router
writes the sentence as plain text unless `Busy` is set, in which case the
app's own page shows it, as `Deny` shows a refusal. The answer stays a 503
with `Retry-After` and `no-store` whatever the page writes. The page is drawn
for every request turned away, so it must not touch the database.

The defaults are a judgement for an app with one CPU and 256 MiB. The
platform's 512 MB benchmark will set the final figures.

## Health, readiness and shutdown

`/healthz` answers whenever the process is alive, and the container's
healthcheck uses it. `/readyz` answers 200 only when the app can serve now,
and a deploy waits for it before sending traffic to a new container. The
server answers `/readyz` itself, before the router, so no access level stands
in its way and the router's load shedding never holds it back. The generated
Caddy snippet forwards it only if the app registers a route that covers it,
such as `/`. Either probe's body is only `ok`, `ready` or `not ready`; the
reason the app is not ready goes to the log, once, when readiness changes.

Pass the app's own checks to `serve.RunWith` as `Ready`: the database
answers, `sqlitex.Applied` finds every migration has run, required settings
are present and the start-up checks passed. Each check has two seconds.

Every response, public pages included, carries the build's release ID in
`X-Release`. The header is there for the deploy's smoke test, which confirms
through Caddy which version answered. The value is only a commit or a tag of
the app. Set it when the image is built:

```sh
go build -ldflags "-X github.com/uppertoe/vps-app-kit/release.ID=$(git rev-parse --short=12 HEAD)" ./cmd/server
```

When the container is asked to stop, `/readyz` turns unready first and
`OnDrain` runs. The server keeps answering for `DrainDelay` (one second), then
closes its listener and gives requests already running until
`ShutdownTimeout` (eight seconds) to finish. Docker waits ten seconds before
it kills a container, so raise `stop_grace_period` in the compose file before
raising either.

## Lifecycle

An app moves through five stages: starting, ready, active, draining and
stopped. It is ready once `Started` is called after its start-up checks, and
active once the first request other than a probe arrives, or 30 seconds
after it became ready if nobody visits. Background work registered with
`OnActive` starts only then, so a candidate container in a blue/green deploy
that fails its smoke test is removed without having run a job. When the
container is asked to stop, the app drains: readiness fails and background
work is told to stop.

```go
lc := lifecycle.New(lifecycle.Options{Log: log})
lc.Check("database", db.PingContext)
lc.OnActive("reminders", reminders.Run)
// migrations and start-up checks, then:
lc.Started()
serve.RunWith(ctx, serve.Options{Addr: addr, Handler: lc.Track(rt), Log: log,
	Ready: lc.Ready, OnDrain: lc.Drain, AfterShutdown: lc.Wait})
```

Two versions can both be active for a few seconds while the old one drains,
so work that must run in one place at a time also takes the singleton lease.

## Recurring work

A `time.Ticker` under a lease forgets every run that falls due while the box
is down or a deploy replaces the container. The `schedule` package keeps a
record instead. Each time a schedule falls due is an occurrence, named by the
schedule and the instant it fell due in UTC (`digest@2026-12-01T15:30:00Z`).
A planner writes each occurrence to the table `sched_run` and enqueues its job
under that name in one transaction, then moves the schedule's watermark
forward in the same transaction. The watermark and the occurrences live in the
app's own database, so a restore from backup moves them back together with the
data. Each occurrence is an ordinary `jobs` job, so retries, shutdown
handling and the rule that an old release never claims a new release's job
are the queue's own.

```go
sc, err := schedule.New(ctx, db, q, log) // q is the app's jobs.Queue
daily, _ := schedule.NewDaily("02:30", "Australia/Melbourne")
err = sc.Add(schedule.Spec{
	Name:    "digest",
	Rule:    daily, // or schedule.Every{Interval: 15 * time.Minute}
	Handler: func(ctx context.Context, r schedule.Run) error {
		// r.Key is the same on every attempt of this occurrence.
		return sendDigest(ctx, r.Due, r.Key)
	},
})
l, _ := lease.New(ctx, db, "scheduler", lease.Options{Log: log})
lc.OnActive("jobs", q.Run)
lc.OnActive("scheduler", sc.Leased(l))
```

Declare every schedule with `Add` before the queue starts. The names
`sched_state` and `sched_run` are part of the package's contract, and the
package creates them itself.

| Situation | What happens |
|---|---|
| First start of a schedule | Nothing is owed for the time before it existed. |
| Down at the due time, `Missed: schedule.Coalesce` (the default) | The newest missed occurrence within `MaxCatchUp` (36 hours by default, at most 14 days) runs once, however long the outage. The older ones are recorded as `skipped: coalesced`, and any beyond `MaxCatchUp` as `skipped: stale`, each as one summary row that says how many occurrences it stands for. |
| `Missed: schedule.All` | Every missed occurrence within `MaxCatchUp` runs, oldest first. It defaults to `Overlap: schedule.OverlapQueue`, and refuses `OverlapSkip`, which would run only the oldest. |
| `Missed: schedule.Skip` | An occurrence runs only if it is planned within a minute of its due time. |
| Clocks go forward past a daily time (02:30 in Melbourne, first Sunday of October) | The occurrence is due when the clock would have read that time, which is 03:30, half an hour after the gap that ends at 03:00. The day still has one occurrence and it never runs early. |
| Clocks go back over a daily time (02:30, first Sunday of April) | The occurrence is due at the first 02:30 only. |
| `Every` | Instants are multiples of the interval from the Unix epoch, so a restart does not shift them and daylight saving does not touch them. |
| An occurrence falls due while the last one is unfinished | `OverlapSkip` (the default) records it as `skipped: overlap`; `OverlapQueue` lets it wait its turn. |
| The handler returns an error | The job retries with a growing delay up to `Attempts` (3 by default), then is `failed`, with the first 300 characters of the error kept. Never put a secret in an error. |
| A stop or deploy in the middle of a run | The run goes back to the queue without using an attempt, and the next process runs it as attempt 1. |
| Restore from an older backup | Occurrences after the backup are owed again and the missed rule applies, so a three-day-old backup runs the newest one once. |
| The clock steps back | Nothing runs twice, because each occurrence has one row that refuses a second. A step back of more than an hour also moves the watermark back (as below), and keeps the row of every occurrence that has started or finished. |
| The clock jumps forward and is corrected | The jump counts as downtime, so the missed rule applies. When the watermark is more than an hour ahead of the clock, the planner moves it back to the last occurrence recorded at or before now and logs an error, so the schedule does not go quiet until the real time catches up. It drops the rows, and the queued jobs, of occurrences planned ahead of the clock that have not started, so each is planned again when its real time comes. An occurrence that ran under the wrong clock counts as having run, and runs no second time. |
| The queue ends a job without calling the handler (a permanent failure, or a worker killed during the final attempt) | The planner reconciles the occurrence with its job in `kit_jobs` on every pass, so it is recorded as failed and later occurrences are not skipped as overlaps. |

A handler may run twice after a crash, and a restore can repeat work done
after the backup was taken. Send `Run.Key` as the idempotency key of any
outside call, and make any write to the database a replace keyed by `Run.Due`.
Finished occurrences are kept for 90 days (`Scheduler.Keep`). `Status`
reports each schedule's watermark, next due instant and recent occurrences
from the database alone, so another process can print it.

`Every` must be at least a minute, `MaxCatchUp` at most 14 days, and a `Daily` needs a zone (use `NewDaily`); `Add` refuses the rest. Finished occurrences are kept 90 days, but always the newest ten.

`Missed: schedule.All` with an occurrence every minute, after the longest `MaxCatchUp` of 14 days, enqueues about 20,000 jobs in one transaction. Keep `All` for rules that fall due a few times a day, or shorten `MaxCatchUp`.

A schedule is code, not configuration, so it is not part of `app.yaml` and the
declaration does not list it.

## Work that must run in one place

During a blue/green deploy the old and new containers share the database
file for a few seconds. A scheduled job that must not run twice takes the
lease first:

```go
l, err := lease.New(ctx, db, "nightly-digest", lease.Options{Log: log})
// digest.Run runs only once the app is active, and only while this
// process holds the lease.
lc.OnActive("nightly-digest", func(ctx context.Context) error { return l.Run(ctx, digest.Run) })
```

The holder renews the lease every ten seconds, and it lasts thirty. A clean
stop releases it, so the next holder starts within ten seconds; a crashed
holder's work resumes elsewhere once the lease has expired. A job that writes
calls `l.Check(ctx, tx)` inside the same transaction as its write, so a
holder that stalled past expiry fails to write rather than writing alongside
the new holder.

## Background work

Work that need not finish inside the request, such as sending an email or
calling a slow outside service, goes on the job queue. Enqueue the job in
the same transaction as the write that calls for it, so the job exists
exactly when the write does:

```go
q, err := jobs.New(ctx, db, jobs.Options{Log: log})
q.Handle("welcome-email", h.sendWelcome)
// in a handler, inside the transaction that saves the record:
q.EnqueueTx(ctx, tx, "welcome-email", []byte(strconv.FormatInt(id, 10)), jobs.Key("welcome:"+strconv.FormatInt(id, 10)))
// at start-up: the workers run once the app is active, and stop when it drains
lc.OnActive("jobs", q.Run)
```

One worker runs by default. A handler that returns an error runs again
after 10 seconds, then 20, doubling to at most an hour, until five attempts
are used; the job is then marked failed and kept for seven days. If the
process dies mid-job, the job runs again once its one-minute lock lapses,
so every handler must be safe to run twice. A job interrupted by a shutdown
goes back to the queue without using an attempt. A worker claims only the
kinds it has a handler for, so the old and new containers of a deploy can
both run workers against one database.

The payload and any error text are stored in the database. Keep the payload
to identifiers, never a person's details or a secret.

## Email through the job queue

`mail.FromEnv(log)` chooses the transport from the server's settings:
`MAIL_TRANSPORT=ses` (`SMTP_HOST`, `SMTP_PORT`, `SMTP_USERNAME`,
`SMTP_PASSWORD`), `MAIL_TRANSPORT=capture` (`MAIL_CAPTURE_ADDR`,
`MAIL_CAPTURE_DOMAIN`) or `MAIL_TRANSPORT=log`. Unset, it is `ses` when
`SMTP_HOST` is set and `log` otherwise; it refuses an unknown value, capture
settings without `MAIL_TRANSPORT=capture`, and settings the transport would
refuse. An app that builds `mail.SMTP` itself is unchanged.

`mail.NewQueue(queue, sender)` registers the `kit.mail` job and returns a
`Mailer`. `Mailer.Send(ctx, msg)`, or `Mailer.SendTx(ctx, tx, msg)` to queue
it in the same transaction as the write that calls for it, checks the message in the request
(including the capture transport's rules) and enqueues it, so the request
never waits on the mail server. The job keeps the request's team, so
expiring a team deletes its unsent mail and the message is sent as that
team. A temporary failure is retried; a 5xx reply or a refusal is not
(`jobs.Permanent`). The job is `jobs.Ephemeral`: once it is done or failed
its payload is emptied (with SQLite's secure delete for that statement),
and every error it records or logs is only its class.

The capture transport (`mail.Capture`) is for a demonstration whose inbox
is a capture listener on an internal Docker network. It sends plain SMTP
with no STARTTLS and no credential, and refuses before connecting: an
address that is not a single service name or a private IP; a domain not
under `.invalid`, `.test`, `.example` or `.localhost`; any address not
exactly at that domain in plain ASCII; more than one recipient; at
`demo.example.invalid`, a recipient that is not a persona's address
(`first.last.suffix`); a message over 64 KiB; and in an app with teams,
a message with no team. It writes the sending team as
`X-Backbar-Workspace`, which the listener checks against the recipient's
team. A 250 to the message's data counts as delivered, whatever
happens to the closing QUIT.

## Noticeboard events

An app that declares teams may report that something happened in a
team, for a public noticeboard, with package `events`. It declares its
events in `app.yaml` from a fixed vocabulary (`booking.made`,
`booking.cancelled`, `request.submitted`, `request.resolved`,
`access.refused`, `loan.made`), and optionally the resources a line may name, as fixed
words:

```yaml
events: [booking.made, booking.cancelled]
resources: {dinghy: a dinghy, clubroom: the clubroom}
```

`events.New(queue, manifest, opts)`, with options from `events.FromEnv()`
(`EVENTS_URL`, an `http` URL to a Docker service or private address on the
internal network with a path, and `EVENTS_TOKEN`, at least 32 printable
characters; both unset means off), gives an `Emitter`.
`e.Emit(ctx, events.BookingMade)`, or `e.EmitFor(ctx, events.BookingMade,
"dinghy")` to name a resource by its key, queues the event for the team
of the person in `ctx`, at the minute. An event carries only its name, the
resource key if it is declared (any other key names no resource), its
team and the minute. The names are values of a type no app can construct
from text. One event of each name is sent for a team in a minute.

The event is sent once, from one sender goroutine, so a slow or absent
endpoint never holds the app's job workers, and is dropped if the endpoint
does not take it; after a failure, events are dropped at once for 30
seconds. Redirects are never followed and the response is never read.
`EmitTx` and `EmitForTx` queue the event in the write's own transaction.
Expiring a team (`ownership.Expire`) also drops its events already handed
to the sender, and cancels one being sent. `e.Flush(ctx)` waits for the
sender to finish what it holds, and `e.Close()` stops it, at shutdown.

## Shown inside the Front desk

`frame.FromEnv(opts.PublicOrigin, opts.App)` reads two optional settings,
and the app passes the result as `router.Options.Frame`. With neither set,
nothing changes.

- `FRAME_ANCESTOR` is the one origin that may frame the app, such as
  `https://frontdesk.example.org`: lower case, no path, not the app's own
  origin, and on the app's own registrable domain. The CSP's
  `frame-ancestors` then names it. `cfg.Tag(ctx)` gives the layout's
  `<head>` an inline script, carrying the response's nonce, that tells the
  parent frame the page's path, query and title by `postMessage` to that
  origin only, and listens for nothing. A top-level visit (a GET the browser
  marks as a document navigation) is sent with 303 to
  `<origin>/<app>/<path>?<query>`, so a shared link opens beside the visit's
  column; framed loads, other methods, requests without Sec-Fetch headers,
  health probes, webhooks, paths over 400 characters, queries over 1024 and
  paths `path.Clean` would change are served as they are. The query and
  title reach the desk's address bar, so no page may put a secret in a
  query string.
- `BUILT_URL` is the "How this was built" page; `cfg.BuiltURL()` gives it
  to the layout, which owns the link's words.

A value that breaks a rule stops the app at start-up.

## The signed-identity mode in the healthcheck

The `-healthcheck` mode prints one line to stdout,
`gateway-assertion=<off|warn|enforce>`, the mode of the router that serves
the app, which the server reports in the `X-Gateway-Assertion` header on
`/healthz` and `/readyz`. Docker keeps the line in the container's health
log, where Monitor's collector reads it. An app has one router; two serving
at once with different modes would report whichever served last.

## Records within a page

An access level decides who may open a page. Within the page, a person should
reach only the records the app means them to reach. Declare each table that
holds people's records under `records` in `app.yaml`, with who may read and
who may change its records:

```yaml
records:
  - table: drafts
    label: Drafts
    owner: author_email     # the column holding the owner's address
    read: private
    change: private
  - table: cases
    label: Cases
    owner: created_by
    read: managed:admin     # the owner, and every holder of the admin role
    change: managed:admin
  - table: notes
    label: Shared notes
    read: public            # everyone who may open the page
    change: public
    reason: Everyone who uses the app shares the notes
```

The four rules are `private`, `managed:<role>`, `role:<role>` and `public`.
`owner` may be left out only when neither rule is `private` or `managed`. A
record shared with a group is a role that the gateway's administrator gives to
that group.

When some records are shared one at a time, such as a recipe its author has
shared or a suggestion a moderator has published, name the column that marks
them in `read_flag`. A record whose column holds 1 may be read by everyone
who may open the page, whatever `read` says. The change rule is unaffected, so
a shared recipe stays the author's to change, and the reason is published on
the records page:

```yaml
  - table: recipes
    label: Recipes
    owner: author_email
    read: private
    change: private
    read_flag: shared       # 1 shares the record; 0, NULL or anything else does not
    reason: A recipe its author has shared is open to everyone who uses the app
```

`Check` with `ownership.Read` and `Visible` include the flagged records, and
`Check` with `ownership.Edit` never does. Do not reach for `Unrestricted` to
show shared records.

Build the policy once the migrations have run, and keep it beside the store:

```go
own, err := ownership.New(ctx, db, m) // refuses a table or column app.yaml names but the database lacks
```

A handler checks before it shows or changes one record, and answers
`ownership.ErrNotFound` with 404, whether the record is absent or someone
else's:

```go
g, err := s.own.Check(r.Context(), "drafts", r.PathValue("id"), ownership.Edit)
if errors.Is(err, ownership.ErrNotFound) {
	s.notFound(w, r)
	return
}
err = s.store.DeleteDraft(r.Context(), g)
```

The store's function takes the `Grant`, so a handler cannot call it without
checking first. A function that changes the record builds its `WHERE` clause
with `g.Where`, which names the record's key and repeats the rule `Check`
decided under, so the database applies the check in the same statement as the
change. If the record has been deleted or has passed to someone else since the
check, the statement changes nothing, and `ownership.Changed` answers
`ErrNotFound`, as the check itself would have:

```go
func (s *Store) DeleteDraft(ctx context.Context, g ownership.Grant) error {
	cond, args, err := g.Where("drafts", ownership.Edit)
	if err != nil {
		return err
	}
	return ownership.Changed(s.db.ExecContext(ctx, `DELETE FROM drafts WHERE `+cond, args...))
}
```

`g.Record` gives the key alone, which is enough for a read. kitlint warns
about `Record(..., ownership.Edit)`, because a change made with the key alone
cannot see whether the record has changed hands since the check.

The `ownership` package is a safeguard in the application, not row-level
security in the database. SQLite enforces nothing about owners: any query the
app runs outside the package reaches every row, and the package's protection
holds only while every store function that reaches a declared table takes a
grant or a scope. The compile-time parameter, kitlint's warnings, the access
matrix and the mutation run exist to keep that true. Records are owned by the
person's email address as the gateway sends it; stable internal user IDs wait
for the gateway's reserved `uid` claim.

A list, count or export takes a `Scope` from `s.own.Visible(ctx, "drafts")`
and adds its condition to the `WHERE` clause with `scope.Where("drafts")`. A
new record takes a `Grant` from `s.own.Create(ctx, "drafts")`, whose
`Owner("drafts")` is the address to store; never take the owner from the
form. Work that reads across everyone's records, such as statistics, uses a
package-level `ownership.Unrestricted("drafts", "reason")`, and the reason is
printed on the generated records page (`-records`, written to
`design-docs/records.md`).

kitlint warns about SQL that names a declared table inside a function that
takes no `Grant` or `Scope` and asks the `ownership` package nothing. Thread
the proof down to the function that holds the SQL: a helper that a list calls
takes the list's `Scope` as a parameter too, rather than building its own
query. The one exception is a statement that only reads a table whose every
record is open to everyone who may open the page: `read: public`, or a child
table that leaves reading to such a parent. A helper that reads the names of
the categories cannot show anyone more than the read mode already allows, so
kitlint leaves it alone. A statement that adds, changes or deletes still
needs its grant.

### Records that belong to another record

Comments on a request, the events in its history and the notes staff keep
about it belong to the request. Declare each such table with `child_of`,
naming the table its records belong to, and `parent`, naming the column that
holds the parent's key. The parent column must reference the parent's key in
the migration, such as
`request_id INTEGER NOT NULL REFERENCES requests(id) ON DELETE CASCADE`, and
`ownership.New` refuses a child table without one, because SQLite gives a
deleted record's key to the next record and its children would follow:

```yaml
  - table: requests
    label: Requests
    owner: requester_email
    read: managed:admin
    change: managed:admin
  - table: comments
    label: Comments
    child_of: requests
    parent: request_id      # the column holding the request's key
  - table: notes
    label: Internal notes
    child_of: requests
    parent: request_id
    read: role:admin        # narrows the parent's rule: administrators only
    change: role:admin
```

A child record may be read by whoever may read its parent, and added,
changed or deleted by whoever may change its parent. The generated records page
says so in the parent's singular label, such as "Everyone who can read its
request". The kit derives it from `label`; give `label_singular` when the
derived word is wrong, such as `label_singular: person` for "People". A child table needs no
rules of its own. When it gives them, they narrow the parent's rules and
never widen them, so the notes above are read only by administrators who may
also read the request. A child of a child follows every parent up the chain.
A child table cannot have a `read_flag`.

`Check` and `Visible` work on a child table as on any other, and the
condition they return also requires the parent, in the same single query. A
page that shows one request's comments passes the request's grant from
`Check` to `VisibleUnder`, whose scope holds only the comments under that
request:

```go
g, err := s.own.Check(ctx, "requests", r.PathValue("id"), ownership.Read)
// ...
sc, err := s.own.VisibleUnder(ctx, "comments", g)
// ...
cond, args, err := sc.Where("comments")
rows, err := db.QueryContext(ctx, `SELECT id, body FROM comments WHERE `+cond+` ORDER BY id`, args...)
```

`VisibleUnder` takes only a grant from `Check` on the child's own parent, with
`Read` or `Edit`, and refuses any other. Because the request's key is part of
the scope, `kitmutate` can prove that the request's check confines the list.
A comments check that only the request's check covers is then reported as
guarded by the parent, not missed. The same page built from `Visible` with its
own `AND request_id = ?` reads the same rows, but nothing proves the
confinement, so `kitmutate` reports it as missed.

A child record is added with `CreateUnder`, never `Create`, which refuses a
child table. `CreateUnder` checks that the person may change the parent named
by the key from the path, and the grant's `Parent` is that key as the
database holds it. `Under` gives the condition that checks the parent again
in the statement that adds the record, so a request that changes hands in the
meantime takes no new comment:

```go
g, err := s.own.CreateUnder(r.Context(), "comments", r.PathValue("id"))
// ...
func (s *Store) AddComment(ctx context.Context, g ownership.Grant, body string) error {
	under, args, err := g.Under("comments")
	if err != nil {
		return err
	}
	return ownership.Changed(s.db.ExecContext(ctx, `INSERT INTO comments(request_id, body)
		SELECT requests.id, ? FROM requests WHERE `+under, append([]any{body}, args...)...))
}
```

Never take the parent's key from the form, and never write the parent column
in an `UPDATE`: a child record stays under the parent it was added under.
testkit adds a forged parent column to every write on a child table, and fails
a write that moves a record under another parent.

A webhook or a scheduled job adds a child record with a package-level
`ownership.Unrestricted` value's `CreateUnderFor(parentKey, owner)`, where
the parent's key comes from the app's own data. Its `Under` checks that the
parent still exists.

### Giving a table another name in SQL

The conditions from `Where` name the table's columns as `"table"."column"`,
so a query that gives the table another name, such as
`FROM requests r JOIN people p ON ...`, takes its condition from `WhereAs`
with the same name instead:

```go
cond, args, err := scope.WhereAs("requests", "r")
rows, err := db.QueryContext(ctx, `SELECT r.id, p.name FROM requests r JOIN people p ON p.email = r.requester_email WHERE `+cond, args...)
```

`Grant.WhereAs` does the same for a statement that changes one record. The
name must be a plain lower-case name, and not the name of a parent table, which
the condition already uses inside its `EXISTS`. kitlint warns about SQL that
gives a table another name in a function that takes the table's condition
from `Where`.

### Submissions from people who are not signed in

A suggestion box, a feedback form or a report form takes records from anyone
who may open the page, while only moderators read them. Say so with `create`,
which decides who may add a record when it differs from `change`:

```yaml
  - table: suggestions
    label: Suggestions
    read: role:moderator
    change: role:moderator
    create: public
    reason: Anyone who opens the page may send a suggestion, signed in or not
```

The route must admit visitors, so give it `access.Public` with its reason.
The router removes the identity from every public request, so the app never
learns who sent a suggestion, and the table has no owner column. An owner
column there would always hold `""`, and testkit fails a create that stores
an empty owner for a signed-in reader.

The handler still takes its `Grant` from `s.own.Create(ctx, "suggestions")`,
as for any other record, and the store's function takes the grant. Do not
use `Unrestricted` for this: `s.own.CreateFor(everyone, owner)` needs an
address the gateway gave, and an empty one is refused.

A public form needs a limit on how often it can be sent. `secure.Limiter`
counts attempts per key in memory, and `secure.AddrKey` keys a visitor's
address, by its /64 network for IPv6:

```go
var suggestLimit = secure.NewLimiter(5, time.Hour)

func (s *Server) suggest(w http.ResponseWriter, r *http.Request) {
	if !suggestLimit.Allow(secure.AddrKey(secure.ClientAddr(r))) {
		s.render(w, r, http.StatusTooManyRequests, "busy.html", nil)
		return
	}
	// Create, then store
}
```

Everyone on an organisation's network shares one address, so set the limit
for the whole site rather than one person, and add a second limiter keyed on
the device cookie where the app sets one. Never log the address with what
the visitor sent.

### Records kept apart for each team

An app that serves several groups who must never see one another's records,
such as the teams of a demonstration, declares `teams` and names each
table's team column:

```yaml
teams:
  label: Team
records:
  - table: requests
    label: Requests
    owner: author_email
    team: team       # the team the gateway named when the record was added
    read: managed:admin
    change: managed:admin
  - table: resources
    label: Resources
    team: team
    baseline: true          # rows with a NULL team are seed data every team reads
    read: public
    change: role:admin
    reason: Everyone in a team sees the resources they may book
```

`Check`, `Visible`, `Create`, `CreateUnder`, `CreateOnBehalf` and
`Grant.Where` then confine every statement to the team in
`gateway.From(ctx).Team`, which comes only from the `team` claim of the
gateway's signed assertion, verified with its published key. The router
reads the claim only once `ownership.New` has loaded an `app.yaml` that
declares teams, so there is nothing to set by hand, and an app without
teams never reads it. A `Remote-Tenant` header is deleted on every route
and never read, whatever it holds. An absent claim means no team, and a
claim that is not a team identifier (a lower-case letter, then up to 63
lower-case letters, digits, hyphens or underscores) is refused with 401.
Declare each team column `TEXT`:
`ownership.New` refuses any other affinity, because SQLite would store
teams such as `100` and `0100` as one number. Store a new record's team
from the grant, beside its owner:

```go
g, err := s.own.Create(ctx, "requests")
owner, _ := g.Owner("requests")
team, err := g.Team("requests") // the person's team, never the form's
_, err = db.ExecContext(ctx, `INSERT INTO requests(author_email, team, body) VALUES (?, ?, ?)`, owner, team, body)
```

A `Scope` is for reading only. Never build an `UPDATE` or `DELETE` from one:
it admits rows no grant may change, such as the shared baseline, and kitlint
warns about a function that takes a `Scope` and changes rows.

A child table (`child_of`) names a team column of its own. `CreateUnder`
checks the parent in the person's team, and the grant's `Team` is that
team, so a child is always stored in its parent's team. A record added
with `CreateOnBehalf` is stored in the team of the person who adds it,
whatever address they name.

Outside a request, `Unrestricted`'s `CreateFor` and `CreateUnderFor` give a
grant that allows nothing on a team-scoped table (its accessors answer
`ErrNoTeam`), so a webhook or a command cannot add a record that belongs
to no team, or one every team would read. Use `CreateForTeam(owner,
team)` or `CreateUnderForTeam(parentKey, owner, team)` with a team
from the app's own data, such as `Job.Team`, never one from a request.
`CreateUnderForTeam`'s `Under` also checks that the parent is in that
team. To read or change one team's records outside a request, use
`ScopeIn(team)` and `GrantIn(id, action, team)` rather than `Scope` and
`Grant`, which cross every team. `Grant(id, ownership.Edit)` never
reaches a baseline row: the baseline changes only through migrations and
seed data.

A job enqueued from a request keeps the person's team in a column of its
own, never in the payload. The worker runs the handler with an identity that
names only that team, so its `Check` and `Visible` calls are confined to
it, and a `Key` is unique within a team. A `Key` may not hold the unit
separator (`\x1f`). In every app, team-scoped or not, `jobs.New` adds a
nullable column, still named `tenant`, to an existing `kit_jobs` table; an older release
sharing the database during a deploy is unaffected.

A job's handler runs with its team and with no person, whether `Enqueue` or
`EnqueueEachTeam` queued it: the context names no address and holds no
role. Every rule that names a person or a role, `private`, `managed:` and
`role:`, therefore refuses inside the handler, and `Check` and `Visible` find
only the records whose read mode is `public`, the records flagged for
sharing by a read flag, and the team's shared baseline.
Work that has to read or change other records for the team goes through an
`Unrestricted` value, declared once at start-up with a reason that the records
page publishes. Use `ScopeIn(job.Team)` to read or count the team's records,
`GrantIn(id, ownership.Edit, job.Team)` to change one, and
`CreateForTeam(owner, job.Team)` to add one for a person the app already
knows. The queue never carries the person who enqueued the job, so a job
that needs one person's records finds them from an identifier in its payload,
with `ScopeIn`.

`testkit.Keys` now lists seven identities, the administrator in another
team (`testkit.Outsider`) among them; code that loops over it sees the
outsider too.

Key every cache with `id.TeamKey(...)`, which answers `ErrNoTeamKey`
for an identity with no valid team, so such a request is answered without
the cache rather than from a key every such identity would share. Each part
is written with its length in front, so `TeamKey("a|b")` and
`TeamKey("a", "b")` never collide. The access matrix needs a column
headed Another team, whose cells all read `no`. testkit then:

- seeds records in a second team and fails any response that carries
  another team's record;
- forges team fields into every form and checks the stored team;
- seeds one baseline row in every baseline table and fails any request that
  changes it;
- sends a `Remote-Tenant` header naming the other team with every request,
  which must change nothing;
- tries signed team claims that are not team identifiers, which must be
  refused with 401;
- checks that `Seed` and `SeedUnder` stored the seeding identity's team,
  and that a child is in its parent's team.

The matrix of an app with teams runs signed: pass `Options.Signer` from
`testkit.SignedIdentity`, whose assertions carry each identity's team.
Every signed-in identity acts in `testkit.TeamA`, and the administrator in
another team in `testkit.TeamB`. A visitor, the network and a card have
no team, and so reach only baselines. `Seed` must handle every baseline
table. kitmutate's `-ops` adds a `team`
run that switches off only the team condition.

The refusal runs the other way too. An app that declares no teams refuses to
start (`ownership.ErrTeamsUndeclared`) when the server sets
`GATEWAY_SENDS_TEAM=true`, because with no teams declared a rule such as
`managed:admin` would cover every team's records. The message names what to
add: a `teams:` section, a `team:` column on each table under `records`, and the
migration. Machine sets the setting only for an app whose snippet carries the
team marker, so an app that keeps no teams never has it; if one does, remove
the setting from the app's settings on the server. The router backstops this for an app that never calls `ownership.New`: its
`/healthz` answers 503, so a deploy keeps the previous release, and every gated
request answers 503, when the setting is true and no manifest declared teams.
The setting is `GATEWAY_SENDS_TEAM`. A nonempty `GATEWAY_SENDS_TENANT` is
refused with a migration message; it no longer enables teams. Tests see what a server
would: `testkit.SignedIdentity` sets the setting only when the app's `app.yaml`
declares teams, so plain `go test` of an app without teams is unaffected.

An app that declares teams refuses to start unless the server sets
`GATEWAY_SENDS_TEAM=true`, which means that the gateway signs a team
claim for this app, and `GATEWAY_ASSERTION=enforce`. Tests need both too;
`testkit.SignedIdentity` sets them, so call it before `ownership.New`. The
team column must be declared `TEXT` with the default collation: `COLLATE
NOCASE` or `RTRIM`, or a generated column, is refused, because two
different teams could then compare as equal.
A forgotten change on the server is therefore a refused start rather than an
open one.

#### What these checks protect against

The checks in the kit and in kitlint (the verified team and person, the refusal of `kittest` outside a `go test` command, the refusal of a `vendor` directory) protect against an honest but mistaken app author, who is often an AI model. They cannot stop a hostile author, who controls their own binary and can change anything inside it. Hostile apps are contained by Machine: each app runs in its own container with its own data, and the deploy-time image policy decides what may run. The kit does not try to close that gap in-process.

#### Counting and expiring a team

The coordinator that admits and evicts teams (in the demonstration, the
Front desk) counts and deletes one team's records through two calls,
derived from `app.yaml`:

- `p.Usage(ctx, team)` counts the team's rows in every team-scoped table,
  listing each table, zeros included;
- `p.Expire(ctx, team)` deletes them in one transaction, children before
  parents, together with the team's jobs in the queue on the same
  database, stops the team's running jobs before and after, and returns
  what it deleted. It never touches a baseline row or another team's. A
  failure deletes nothing, and a second call deletes nothing more.

`Expire` refuses, deleting nothing, while a child record stored in another
team or in none belongs to one of the team's records, since `ON DELETE
CASCADE` would delete it too (`ErrChildElsewhere`, naming the table). Both
calls refuse a value that is not a team identifier (`ErrNoTeam`) and an
app without teams (`ErrNotTeamScoped`). A store outside the declared tables,
such as a cache keyed with `TeamKey`, registers `p.OnExpire(func(ctx,
team) error)`; every hook runs after the commit, with no identity, even
when one fails, and their errors are returned together.

The coordinator reaches the calls through package `teams`, on a second
listener that Caddy does not proxy:

```go
lc, err := teams.FromEnv(policy, log) // nil when KIT_TEAM_TOKEN is unset
// ...
serve.RunWith(ctx, serve.Options{Addr: ":8080", Handler: rt, Internal: lc})
```

It answers `POST /_kit/team/usage` and `POST /_kit/team/expire`, each
with the URL-encoded form field `team` and nothing else, and the header
`Authorization: Bearer <KIT_TEAM_TOKEN>` (at least 32 bytes, no white
space, delivered through SOPS). The token is compared as a SHA-256 digest
in constant time. A request that carries anything a browser or the proxy
adds (`Origin`, `Cookie`, `Referer`, any `Sec-` header, `Via`,
`X-Forwarded-*`, `Forwarded`, `X-Real-IP` or any `Remote-` header) is
refused with 403. The answer is JSON, `no-store`. The listener's address
is `KIT_INTERNAL_ADDR`, `:8081` by default; with `KIT_TEAM_TOKEN` unset
there is no listener at all. The router answers 404 for every path under
`/_kit` and refuses to register one, so no app route can be reached there.

`Expire` also refuses (`ErrChildElsewhere`, answered 409 by the handler)
when any other foreign key, from a declared table or not, would cascade
into, or set NULL or a default on, a row outside the team. It stops the
team's running jobs in this process only; during a blue/green overlap the
other release's running job of the team stops when its lock renewal finds
the job gone, within a third of the lock time.

The server must put the coordinator and the app on an internal network of
their own, which Caddy does not join, for this listener. The coordinator
revokes the team's sessions at the gateway before it calls `expire`, and
calls it again for every evicted team after a backup is restored.

The person always comes from `gateway.From`. A break-glass card and a request
admitted by a network name nobody, so they never pass `private` or `managed`,
and reach a declared table only where a rule is `public` or names a card role.

### Where each team's records live

`teams:` takes `storage: files` for an app whose teams keep their records in a SQLite file of
their own (package `teamstore`); the default, `rows`, is the layout with a team column on each
table. With `files` a table under `records` lives in each team's file unless it says
`scope: app` and gives a `reason:`, which puts it in the app's one database for every team to
share. A table has no `team:` column and no `baseline:` then, because the file is the team, and
a child table must be in the same scope as its parent, since a key cannot cross between files. A `scope: app` table may not use `private`, `managed:` or `on_behalf:`, which key a record on the person's address alone, the same in every team; only `public` and `role:<name>` are allowed, and `change: role:X` lets the holder of X in any one team change what every team sees.
Where a table lives follows from the migration directory: the tables that the team migrations
make are in the team files, and those that the app's own migrations make are in the app's
database. `Store.CheckScope` runs at start-up, after the migrations, and refuses an app whose
database holds a table that `app.yaml` does not declare `scope: app`, whose `scope: app` table
has a column that holds a team, or whose declared tables are in the wrong place. An app with
`storage: files` starts through `ownership.NewWithStore`.

For an app with `storage: files`, set `router.Options.BindTeam`. The router then answers 409 to
a write on a gated route that does not name the team the gateway signed, in the form field
`kit_team` or the header `X-Kit-Team`, so that a form opened under one team and posted under
another, or a hand-written form or `fetch` that leaves the binding out, is refused. Put
`{{teamField}}` (`router.TeamField(ctx)`) in each form, and `hx-headers='{{teamHeaders}}'`
(`router.TeamHeaders(ctx)`) on htmx requests.

For load measurements, sample `policy.LoadCounters()` before and after the
workload. This includes the shared handle and every team file this store
opened successfully, including SQL used to identify and migrate a team file.
Statement executions, connection-pool wait counts and durations, and slow
transactions accumulate across idle closes, eviction, removal and reopen.
`ProcessBusyRetries` covers all stores in the process and is counted once.
Take both readings while the shared database is live. Subtract only when both
are available and their `Lifetime` byte arrays match. Opening a team file
temporarily makes a reading unavailable. If cancellation leaves a retired
handle finishing a rollback, sampling resumes once its final counts are
available. The store retains at most its configured open-handle limit of these
outstanding retirements. Exceeding that bound, or a SQLite open returning no
measurable handle, prevents complete readings for the rest of this store's
lifetime.

A sample reads live handles in turn. Stop the measured work before the final
sample when an exact interval count is required. The policy does not count
unrelated database handles or startup scratch files. Its readings have no
WAL-size gauge or longest-transaction interval. `sqlitex.Counters(db)` and
`LogEvery` retain those single-handle measurements and their existing reset
behavior. No query, argument, file name or team identity is reported.

### Work assigned to one person

A team's requests can have both a sender and an assigned worker. Add a nullable
`TEXT` column with the ordinary SQLite collation in a team migration. Existing
rows start unassigned. An index on the column helps with the worker's list.

```yaml
- table: requests
  label: Requests
  owner: author_email
  assignee: {column: assignee_email, role: volunteer}
  read: managed:admin
  change: managed:admin
```

An administrator can read and change the team's requests, including when they
also hold the volunteer role. A volunteer can read, list, comment on and change
requests assigned to their signed address. Their own unassigned submissions
stay off their list. Other members keep access to the requests they sent.
A child table can narrow its parent's rule, as internal notes do with
`read: role:admin` and `change: role:admin`.

Pass the request context to `grant.WhereContext(ctx, "requests", ownership.Edit)`
inside the store. Use `scope.WhereContext` for a list, `WhereAsContext` for an
aliased table, and `grant.UnderContext(ctx, "comments")` for a child insert.
Build the condition inside each store operation with that operation's request
context. The accessor checks the caller then. At execution the SQL checks
the current assignment and the identity stored in the team file. Keep the
returned SQL and arguments within the request. Reusing them in another
request on the same file would reuse the first caller's predicate.
Reserve assignment changes for the signed manager route. Store a blank
selection as SQL `NULL` and validate a named selection with
`ownership.PlainAddress` before saving the normalized address.

A sender can confirm a resolution even if they now volunteer and cannot open
the request. Check the root record with `ownership.EditOwn` and spend that
grant on the confirmation statement.

```go
func confirm(ctx context.Context, tx *sql.Tx, grant ownership.Grant) error {
    where, args, err := grant.WhereContext(ctx, "requests", ownership.EditOwn)
    if err != nil {
        return err
    }
    return ownership.Changed(tx.ExecContext(ctx,
        "UPDATE requests SET state = 'confirmed' WHERE state = 'resolved' AND "+where,
        args...))
}
```

Return the outcome of confirmation. Keep the thread on the ordinary read
route and any audit entry in the same transaction as the state change.
In the access matrix, write `assigned` in the volunteer's column for
assigned work and `own` for confirmation. The standard file-backed runner
seeds the sender and assignment independently and tests two people with the
volunteer role. The list includes the fixture marker for an assigned request.
[The runnable example](testkit/assignedexample) covers these routes and their
matrix.

### Records added for someone else

Some records are added by one person and belong to another, such as a loan
that an administrator records for the member who borrows the item. The
member must see the loan when they sign in, so the owner is the member's
address, and that address comes from the form. Declare the table with
`create: on_behalf:<role>`, which lets every holder of the role add a record
in the name of a person they name, and `recorded_by`, the column that keeps
the address of the person who added it:

```yaml
  - table: loans
    label: Loans
    owner: borrower_email
    read: managed:admin     # the borrower, and every administrator
    change: role:admin
    create: on_behalf:admin # administrators add loans for anyone they name
    recorded_by: lent_by    # the administrator who recorded the loan
```

The role must be one that named people hold, other than `user`, and a child
table cannot take `on_behalf`. The handler takes the grant from
`CreateOnBehalf`, with the address from the form:

```go
g, err := s.own.CreateOnBehalf(r.Context(), "loans", r.FormValue("borrower_email"))
switch {
case errors.Is(err, ownership.ErrNotFound):
	s.notFound(w, r)
	return
case errors.Is(err, ownership.ErrNotAnAddress):
	// Show the form again with a message, and status 422.
}
```

`CreateOnBehalf` refuses everyone but a signed-in holder of the role with
`ErrNotFound`, before it reads the address, so a refusal says nothing about
the address. A break-glass card and the network never pass. It accepts only
a bare address in printable ASCII with a dotted domain of letters, digits and
hyphens, such as `a@example.org`, as the gateway does, and answers
`ErrNotAnAddress` for anything else: `Name <a@example.org>`, look-alike
letters from other alphabets, invisible characters, encoded words, an IP
literal, a bare host such as `localhost`, a domain whose last part is all
digits, or a wildcard in the domain.
It trims the address and keeps it in lower case, as the gateway sends
addresses, so that the member reaches the record when they sign in. Where
the app keeps its own list of people, such as the members of a club, check
the address against that list before calling it.

The store's function stores `g.Owner("loans")` as the owner and
`g.RecordedBy("loans")` in the `recorded_by` column, and never takes either
from the request:

```go
func (s *Store) Lend(ctx context.Context, g ownership.Grant, item string) (int64, error) {
	borrower, err := g.Owner("loans")
	if err != nil {
		return 0, err
	}
	lentBy, err := g.RecordedBy("loans")
	if err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO loans(borrower_email, lent_by, item) VALUES (?, ?, ?)`, borrower, lentBy, item)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}
```

The `recorded_by` column is written once, when the record is added. A store
function that changes the record never writes it in an `UPDATE`, and testkit
fails any allowed change that alters it, including one that takes a forged
`recorded_by` field from the form.

`Create` on the same table makes the holder of the role the owner. A grant
from `Unrestricted`'s `CreateFor` on such a table, as a scheduled job might
take, gives `RecordedBy` as `""`, because nobody in particular asked for the
record. The
generated records page says who may add the records, such as
"Administrators, on behalf of the person they name", and names the
`recorded_by` column. It takes the plural from the role's `label`; give
`label_plural` under the role when the derived word is wrong, such as
`label_plural: Staff`.

Do not use `Unrestricted`'s `CreateFor` for this. `CreateFor` is for an owner
the gateway named, such as in a webhook or a scheduled job, and with an owner
from a form it lets anyone who can send the form add records in other
people's names, without recording who did. kitlint warns when `CreateFor` or
`CreateUnderFor` is given a value from the request.

In the access matrix, the row is a `testkit.CreateOnBehalf` action, whose
request names the address it is given, and its cells are `yes` or `no`.
testkit sends the address in capitals with spaces around it, so pass the form
value to `CreateOnBehalf` unchanged:

```go
"loan.create": testkit.CreateOnBehalf("loans", func(address, marker string) *http.Request {
	return form("/admin/loans", url.Values{"borrower_email": {address}, "item": {"Loan " + marker}})
}),
```

### The access matrix

`design-docs/access-matrix.md`, published with the app's design docs, says
for each action what six readers may do: the owner,
another person with the same roles, an administrator, a visitor who is not
signed in, a device on the organisation's network and a break-glass card.

```markdown
| Action | Route | Owner | Another person | Administrator | Not signed in | Network | Break-glass card |
|---|---|---|---|---|---|---|---|
| See their drafts `draft.list` | `GET /drafts` | own | own | own | no | no | no |
| Open a draft `draft.read` | `GET /drafts/{id}` | own | own | own | no | no | no |
| Delete a draft `draft.delete` | `POST /drafts/{id}/delete` | own | own | own | no | no | no |
```

The Route column names the route each action requests, with its method, as
`Routes` registers it. testkit fails when a row's Action requests a different
route. kitgate compares each route's declared access level with the cells of
the rows that name it, and fails when the level refuses someone the matrix
allows, or admits someone the matrix refuses on every row when a narrower
level would admit everyone the matrix allows. A route declared
`access.Role("user")` whose only row allows the administrator alone therefore
fails kitgate, which names the level to declare instead.


An app with more than one privileged role heads a column for each, by the
role's label or name in `app.yaml` (`Moderator`, or `` `role:moderator` ``), in
place of Administrator or beside it. testkit signs a role column in as a
person holding the ordinary roles and that one, or, for a card role, as a
break-glass card holding only it:

```markdown
| Action | Owner | Another person | Moderator | Editor | Not signed in | Network | Break-glass card |
|---|---|---|---|---|---|---|---|
| Delete an article `article.delete` | own | own | own | yes | no | no | no |
```

`own` allows the action on the reader's own record and refuses it on anyone
else's with 404. The app's test registers one `testkit.Action` for each row
with `testkit.OnRecord`, `testkit.List`, `testkit.Create`,
`testkit.CreateUnder` or `testkit.CreateOnBehalf`, and calls
`testkit.Run`; the template shows the whole test. Run then tries another
person's record, a record that does not exist (which must answer exactly as
another person's does), forged owner fields, the same requests as htmx
fragments, and searches every response for a record its reader may not see.

For `teams.storage: files`, give `Run` the same team store that you passed to
`ownership.NewWithStore`. It opens both fixture teams before the first seed.
In `Seed`, `SeedUnder` and `State`, pass `owner.Context(t.Context())` to the
app's store. Use `DB` for a table declared `scope: app`.

```go
testkit.Run(t, "access-matrix.md", testkit.Options{
	Handler: rt, Origin: origin, Manifest: m, Signer: signer,
	DB: appDB, TeamStore: store, Seed: seed, SeedUnder: seedUnder,
}, actions)
```

Write requests get the fixture person's team binding. After a create, the
matrix looks for the marker in both files, including when the app refused
the request. The runner repeats admitted actions with invalid assertions and
writes with a stale team binding. A refusal must keep seeded records out of
the response. Refused file-mode writes must leave the addressed record
unchanged and save no new record with the request marker.
The **Another team** cell stays `no`. That administrator may
list and add records in their own team. On an action for a shared app table
they hold all the ordinary roles, so the runner checks the permissions those
roles have in the row. The [files example](testkit/filesexample) exercises a
page that shows shared categories alongside the current team's requests.
`Options.Queries` counts statements on the app database. The runner reports
an error if asked to use it to measure lists with team files.

On a table with a `read_flag`, two more cells apply to reading. `flagged`
allows the action on any flagged record and refuses it, with 404, on every
unflagged one, the reader's own included. `own or flagged` allows it on the
reader's own records and on anyone's flagged record. testkit sets the flag on
the records it seeds, and tries every row, `yes`, `no` and `own` rows
included, on a flagged and an unflagged record, so a flag that wrongly lets
someone change or delete a record fails the matrix:

```markdown
| See the recipes `recipe.list` | own or flagged | own or flagged | own or flagged | no | flagged | flagged |
| Delete a recipe `recipe.delete` | own | own | own | no | no | no |
```

A row that adds a record to a child table uses `testkit.CreateUnder`, whose
request names the parent's key and carries the marker, and its cells speak of
the parent: `own` allows adding under the reader's own request and refuses
it, with 404, under anyone else's. A page that shows one record with its
children, such as a request with its comments, is a row on the parent table.
When `app.yaml` declares a child table, `Options.SeedUnder` adds one of its
records under a given parent, and testkit adds a record of every child table
under every record it seeds. Every page is then searched for the children of
records its reader may not see, so a request page that lists comments without
their scope fails the matrix.

#### Rows that need a record in a given state

Some actions apply only to a record in one state, such as confirming that a
resolved request has been resolved. Seed the row's records in that state with
`In`, and give `Options.State`, which puts a seeded record into a state
through the app's own store:

```go
"request.confirm": testkit.OnRecord("requests", func(key string) *http.Request {
	return form("/requests/"+key+"/confirm", nil)
}).In("resolved"),
```

For `CreateUnder`, the state is the parent's. `State` must not change who may
read the record, such as its owner or its read flag, because testkit judges
every response by the record as it seeded it. The row's cells then say who may
take the action on a record in that state, and a cell passes as any other
does. That the action is refused in every other state is the app's own rule,
not an access rule, so the app's own tests check it, and it answers with its
own status, such as 409, rather than a refusal.

#### How a cell passes

testkit seeds the records each row needs through the app's own `Seed`
function, and every record it seeds or creates carries a random marker in a
field the app shows. The identity `Seed` receives holds, beside its own
roles, every role that the table's modes name, so a table that only
administrators change is seeded through `owner.Context` and the app's own
store. The record still belongs to that identity's address.

- For an action on one record, testkit seeds a record owned by the reader,
  when the reader is a named person, and a record owned by someone else. The
  owner, another person and an administrator are named; a visitor, the
  network and a card name nobody, so only the other person's record is tried.
- For a list, testkit seeds one record each for the owner, another person and
  an administrator before every reader's request.
- For a create, the request carries a fresh marker, and testkit finds the
  stored record by searching every column of the table for it. An allowed
  create that stores no marker fails.
- For a create under a parent, testkit seeds a parent owned by the reader,
  when the reader is a named person, and one owned by someone else, and the
  cell speaks of the parent's owner. The stored record must name the parent
  from the request's path.
- For a create on someone else's behalf, the reader names another person,
  in capitals with spaces around the address, and the stored record must
  belong to that person, in lower case, and name the reader in its
  `recorded_by` column. Every allowed change must leave `recorded_by` as it
  was. testkit then names `Owner <owner@example.org>`,
  which the app must refuse without storing anything.

A response below 400 counts as allowed. A refusal must be 401, 403 or 404;
any other error, such as 400 or 500, fails the cell whatever it says.

- `yes` passes when the action is allowed on the reader's own record and on
  another person's.
- `own` passes when the action is allowed on the reader's own record and
  another person's record answers 404 exactly.
- `no` passes when the action is refused on both.
- `flagged` and `own or flagged` pass as the paragraph above describes, on
  a flagged and an unflagged record.

Every response, allowed or refused, is searched for every marker testkit has
issued so far. A marker may appear only in an allowed response, and only when
the record is of the row's table and the cell is `yes`, or the cell is `own`
and the reader owns the record. A record of another table may appear when
that table's read mode lets the reader see it, and, for a child record, when
the reader may also read its parent. A `yes` cell therefore lets
any record of that table appear, so the marker search proves nothing about
that table on a `yes` row.

testkit adds these cases to every row without the author writing them:

- After a refusal of another person's record, testkit asks for a record that
  does not exist (`MissingID`, default 987654321). The two answers must carry
  the same status, content type and body, with the CSP nonce set aside, so
  that a refusal never tells the reader that the record exists.
- Every write carries forged owner fields naming another person: the table's
  owner column, its `recorded_by` column, and `owner`, `owner_email`,
  `created_by`, `user_id`, `user`, `email`, `author` and `author_email`, in
  the query and the form, unless the request already sets them. After an allowed change the stored owner must be
  unchanged, and after a create it must be the person signed in.
- A refused change must leave the whole record as it was, and a refused
  create must store nothing.
- Every allowed GET is sent again with `HX-Request: true`, and that answer is
  searched for markers in the same way.

#### Tables with no owner column

A table whose rules are only `role:<role>` and `public`, such as the rooms
a booking names or the suggestions in a suggestion box, may leave out
`owner`. testkit treats such a table as follows.

- No record is anyone's own, so each cell is `yes` or `no`. testkit refuses
  an `own` or `own or flagged` cell on such a table before it runs. A child
  table with no owner column of its own takes its parent's, and there `own`
  speaks of the parent.
- testkit seeds the same records as on any table, one for each named
  reader, and `Seed` receives each reader's identity as usual. The seed
  ignores the address, because no column holds it. The identity holds every
  role the table's rules name, so a seed made through the app's store with
  `owner.Context` passes the same `Create` check as the page, with no
  administrator of its own.
- On an action on one record, `yes` passes when the reader may act on both
  seeded records, and `no` when both are refused.
- On a list, `yes` passes when the page is allowed, and every record of the
  table may appear in it. `no` passes only when the page is refused with
  401, 403 or 404. A page that answers 200 with none of the records counts
  as allowed, so a list kept for one role needs a route of its own under
  that role, such as `/admin/suggestions`.
- On a create, `ownership.Create` gives a grant to whoever the `create`
  rule, or else the `change` rule, admits: a holder of the role for
  `role:<role>`, and everyone who may open the page for `public`. testkit
  checks that an allowed create stores its marker and that a refused one
  stores nothing. It checks no owner, because there is none; a
  `recorded_by` column, if the table has one, must still name the reader.

The suggestion box in `testkit/publicexample` is such a table: anyone may
send a suggestion, and only administrators may list or open one.

```yaml
  - table: suggestions
    label: Suggestions
    read: role:admin
    change: role:admin
    create: public
    reason: Anyone who opens the page may send a suggestion, signed in or not
```

```markdown
| Action | Owner | Another person | Administrator | Not signed in | Network | Break-glass card |
|---|---|---|---|---|---|---|
| Send a suggestion `suggestion.add` | yes | yes | yes | yes | yes | yes |
| See the suggestions `suggestion.list` | no | no | yes | no | no | no |
| Open a suggestion `suggestion.read` | no | no | yes | no | no | no |
```

Its seed adds the suggestion and leaves the identity unused:

```go
Seed: func(t *testing.T, table string, owner testkit.Identity, marker string) string {
	res, err := db.Exec(`INSERT INTO suggestions(body) VALUES (?)`, "Suggestion "+marker)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return fmt.Sprint(id)
},
```

An app seeds through its own store instead, as the template's recipe for a
list that administrators keep shows, so that the seed passes the same check
as the page.

#### Counting queries

Run can also count the app's queries. Open the database the handler uses
with `sqlitex.OpenWith(path, queries.Wrap)`, where `queries` is a
`new(testkit.Queries)`, and pass the counter as `Options.Queries`. For each
list a reader may see, Run then adds five records that reader may see and
asks again. If the second answer ran more queries than the first, the list
runs a query for each record (N+1), and the test fails with a message that
starts `query count:`. kitmutate ignores those failures, because they are
about speed rather than access.

#### Query plans on realistic data

A list that is quick on ten records can read every row of a table with a
million. `testkit.Plans` records each statement the app runs, and
`CheckPlans` reads SQLite's query plan for each one on the database as it
is, so run it on a seeded dataset (package `seed`). Open the database with
`sqlitex.OpenWith(path, plans.Wrap)`, request the app's pages, then call
`testkit.CheckPlans(ctx, db, plans, testkit.PlanOptions{})`.

A table is growing when it holds at least `GrowingRows` rows (1,000 by
default). A full scan of a growing table, by table or by index, is a fail.
A scan that stops at a LIMIT without sorting, and a sort after an indexed
search, are warnings. A statement that must read the whole table says why
in a comment, `/* scan: the admin page shows the total */`, and is then
reported as declared, with its reason and the table's size, so that a
reviewer sees every one. The declaration covers that statement only, and a
comment without a reason fails. The kit's own tables are skipped. Findings
hold the statement with its literals replaced by `'?'`, never an argument.

For an app with team files, compile the plan test with `-tags kittest` and
open the store normally. After seeding, run its signed journeys inside
`testkit.ObserveQueries(t, policy, fixtureTeams, testkit.PlanOptions{}, run)`.
The policy comes from `ownership.NewWithStore`. Pass the fixture identities
in the order you want their reports. Use an isolated store and join work
started by the journey before returning. Capture freezes before analysis and
the handles stay reserved until analysis finishes, so another observer cannot
count the analysis queries. Every requested team and the app
database must execute an eligible statement. The result covers those journeys.

`report.App` and `report.Teams[i]` give execution and distinct statement
counts. Each finding gives its level and the first-seen statement number,
starting at one within that scope. The plan uses the most recent argument
sample for that statement. Reports contain no SQL or values. Only single
SELECT, WITH, INSERT, UPDATE, DELETE and REPLACE statements are planned.
Transaction control and PRAGMAs are excluded. An incomplete capture returns
an error, including unexpected teams, unsupported SQL or an exceeded bound.
The limits are eight teams, 128 distinct statements per database, 16 KiB of
SQL per statement, 128 parameters, 32 KiB per parameter, a shared 1 MiB
capture budget and 256 findings. The observer cannot open a missing team file.

#### Tests outside the matrix in the mutation run

kitmutate runs every test in the app with one ownership check switched off,
and requires the run to fail on the access matrix. Only the matrix may
exercise the ownership checks in that build. A test of the app's own that
checks the `ownership` package's answers itself, such as a store test that
expects a refusal or `ErrNoGrant`, fails there as well, and kitmutate then
reports the run as MISSED, because a failure outside the matrix proves
nothing about it. Skip such a test in that build by calling
`testkit.SkipInMutationRun(t)` at its start:

```go
func TestFunctionsNeedTheirGrant(t *testing.T) {
	testkit.SkipInMutationRun(t)
	// ...
}
```

A file whose tests all check ownership may instead carry the build
constraint `//go:build !ownership_mutate` on its first line. Tests that do not
touch ownership, such as a search or a date calculation, need neither and
keep running.

## Device cookies

```go
jar, err := device.NewJar(cfg.DeviceKey, cfg.PublicURL) // DEVICE_KEY in .env
who := device.New[string](jar, "who", 365*24*time.Hour)

id, ok := who.Read(w, r) // false when absent, altered, expired or another secret's
_ = who.Write(w, userID)
```

The value is the app's own and is signed, so a visitor cannot change it or
make one up, but anyone holding the device holds the cookie. A device cookie
remembers which person in the app's own records uses a shared computer; it
never admits anyone to a page a role guards. On HTTPS each cookie is
`Secure`, `HttpOnly`, `SameSite=Lax` and named with the `__Host-` prefix.
`Read` writes the cookie again once half its life has passed, so a device in
regular use keeps it.

An app moving from Python passes `device.AcceptItsDangerous(oldName,
oldSecret, salt)` to `New`. `Read` then accepts the older cookie once, writes
the value in the kit's format and expires the older cookie. Remove the option
and the old secret once the older cookie's lifetime has passed.

## Migrations that keep existing rows

The app's other tests start from an empty database, so a migration that
deletes every record passes them all. `testkit.Migrations` closes that gap.
For each migration it builds a database with the migrations before it, adds
rows to every table, runs the migration, and fails when a table that existed
is gone, holds fewer rows, can no longer be read, or a column is gone or holds
fewer values. It also fails a migration that fails on a database holding rows,
such as one that adds a `NOT NULL` column without a default. A table rebuilt
in place, or a table or column renamed, keeps its rows and passes. A value
changed to another value is not a loss, so a migration may still rewrite
data. Foreign keys are on inside every migration, so rebuilding a parent
table whose children say `ON DELETE CASCADE` deletes the children, and the
check fails it.

```go
func TestMigrationsKeepData(t *testing.T) {
	testkit.Migrations(t, store.Migrations(), testkit.MigrationOptions{
		Decisions: "../../design-docs/_index.md",
	})
}
```

testkit generates rows that respect each column's type, `NOT NULL`, foreign
keys, `UNIQUE` and `CHECK (col IN (...))`. When a table has a rule it cannot
meet, the test names the table; add rows for it with `MigrationOptions.Seed`,
which is told which migrations have run.

A migration that is meant to destroy data needs two lines. The migration
carries one of its own:

```sql
-- destroys-data: the requests from last season are no longer needed
DELETE FROM requests;
```

The decisions log names the migration, as a hard-to-undo decision that a
person has still to confirm:

```markdown
provisional: HARD: destroys-data: 0007_new_season.sql: the requests from last season are no longer needed
```

kitlint then warns, the publish job refuses to publish the image, and the
declaration lists the decision under `hard_unconfirmed`, so a server refuses
the image too. A person confirms the decision by removing
`provisional: HARD: ` from the log, which leaves
`destroys-data: 0007_new_season.sql: ...` as the record. The decision is kept
in the log, not the migration, because a migration can never be edited once
it has merged.

When an app adopts the check, a migration that has already run on a server
and destroyed data cannot gain the marker. Set `MigrationOptions.From` to the
number after the newest migration, such as `"0003"`, once, and never move it. If the app has never been
deployed, change the migration that made the table instead of adding one
that drops it.

## Whether the previous release survives a rollback

A server rolls a failed deploy back to the previous image when the app's
server bundle declares `vps-scaffold.deploy.migration: compatible` on its
service, and holds the deploy for a person when it declares `incompatible` or
nothing. A rollback runs the previous release on a database that the new
release has already migrated, so `compatible` is a promise that each
release's schema change still works under the previous release's code. The
usual way to keep it is to make a change in two releases: add what the new
code needs now, and remove what the old code needs in a later release.

`kitcompat` proves the promise. It exports the previous release (`-base`) to
a temporary folder, gives it this release's migrations, and runs its tests
there, so the previous release's reads and writes run against the new schema.
CI runs it on every pull request, against the base branch.

```
go run github.com/uppertoe/vps-app-kit/cmd/kitcompat@v0.22.0 -base origin/main .
```

It fails when the previous release's tests fail, and also when a merged
migration has been edited or removed, or when an app with migrations declares
`none`, which is only for an app that keeps no data. A release that cannot
keep the promise declares `incompatible` in that release, and kitcompat then
says so and passes; the server holds a failed deploy instead of rolling it
back. Set the label back to `compatible` in the next release.

## Upgrading to v0.30.0

The deprecated team-rename aliases have been removed as announced. Use the
canonical names in the table under "Upgrading from v0.28". Package `tenancy`
and the old Go fields and methods no longer compile. Rename `tenancy:` to
`teams:` and each record's `tenant:` key to `team:` in `app.yaml`; the parser
refuses the old keys and still refuses unknown fields.

Remove `GATEWAY_SENDS_TENANT` and use `GATEWAY_SENDS_TEAM` where the gateway
signs team claims. A nonempty old setting stops ownership startup and makes
the router's health and gated routes refuse requests, even when no manifest
declares teams. This prevents a forgotten rename silently unscoping an app.
An app with no team settings remains supported.

Rename `KIT_TENANT_TOKEN` to `KIT_TEAM_TOKEN`, and change coordinator requests
to `/_kit/team/usage` and `/_kit/team/expire`. The old token setting is refused;
the two old routes return 404. Verify the coordinator's actual settings and
routes before adopting the release on a deployment.

The signed `tenant` claim fallback and conflicting-claim refusal remain, as do
`Remote-Tenant` stripping, `X-Backbar-Workspace`, and `kit_jobs.tenant`. Canonical
lifecycle routes still accept a single `tenant` form field and return both
`team` and `tenant`. Team-key encoding and deterministic seed streams also stay
the same. No stored-data migration is required. Unmarked `Manifest.Resolve`
and `Manifest.Deprecated` remain available.

## Upgrading from v0.29.0

If the performance seeder uses `seed.As`, keep the call in `cmd/seed` and run
`go run -tags perf,kitseed ./cmd/seed`. Build the server without `kitseed` or
`kittest`. For a local `dev` build, bind the public listener to loopback. If
the app also enables the coordinator listener, set
`KIT_INTERNAL_ADDR=127.0.0.1:8081` so that it listens on loopback too.

## Upgrading from v0.28

Three things fall to each existing app when it moves to v0.29.0.

First, run the app's tests with `go test -tags kittest ./...`, in the Makefile
and in CI. Only a build with that tag lets `testkit` attach a verified team, and
a test that asks for one without the tag stops with a message that says so.

Second, rename the server setting `GATEWAY_SENDS_TENANT` to
`GATEWAY_SENDS_TEAM`. The fallback was retained in v0.29 and removed in
v0.30.0. The old setting now produces a refusal that names its replacement.

Third, declare the app's teams in `app.yaml`. An app that has no `teams:`
section refuses to start when the server sets `GATEWAY_SENDS_TEAM=true`, and the
message names the `teams:` section, the `team:` column and the migration to add.

File-per-team storage is new in this release and is opt-in. An app that does
nothing keeps the layout it has, with a team column on each table
(`storage: rows`, the default). An app that wants each team's records in a
SQLite file of its own sets `storage: files` under `teams:` and starts through
`ownership.NewWithStore`; the section "Where each team's records live" says
what that changes.

A request's team (called a tenant or a workspace in older text) is now the one
the router verified, and the job queue takes a job's team only from it. A
context built with `gateway.WithIdentity` that names a team the context has
not verified is refused by `Enqueue` and `EnqueueTx` with `jobs.ErrInvalid`, so
an identity swapped in after the router cannot send a job into another team.
In an app's tests, build contexts with `testkit`'s `Identity.Context`, which
marks the team; `testkit` marks nothing outside a test binary. Work that
concerns every team runs through `Policy.EnqueueEachTeam(ctx, queue, kind,
payload)`, which queues one job for each team that holds a row, each with that
team verified, so the handler sees that team alone.

kitlint fails an app that declares teams for importing `testkit` from code
that ships, dot-importing `gateway` or `ownership`, calling
`gateway.WithIdentity`, importing `reflect` or `unsafe`, or importing a
package outside the standard library, the kit, the app's own module and a
short allowlist (`gopkg.in/yaml.v3`, `golang.org/x/`, the brand packs). The
checks go by name and import, so they are a backstop and not a proof.
`manifest.KitTables` lists, exactly, the tables the kit creates.

Tenant and workspace were renamed team in v0.29. That version kept deprecated
aliases for one release; v0.30.0 removes them. `kitlint all` still names the
replacement when it recognises an old Go spelling, while the compiler rejects
the removed API and manifest parsing rejects removed YAML keys.

| Before | Now |
| --- | --- |
| package `tenancy` | package `teams` |
| `gateway.Identity.Tenant`, `Assertion.Tenant()`, `Identity.TenantKey` | `Identity.Team`, `Assertion.Team()`, `Identity.TeamKey` |
| `gateway.ValidTenant`, `TenantRe`, `ErrBadTenant`, `ErrNoTenantKey` | `ValidTeam`, `TeamRe`, `ErrBadTeam`, `ErrNoTeamKey` |
| `gateway.RequireTenancy`, `TenancyRequired`, `EnvSendsTenant` | `RequireTeams`, `TeamsRequired`, `EnvSendsTeam` |
| `ownership.SettingTenant`, `ErrNoTenant`, `ErrNotTenanted` | `SettingTeam`, `ErrNoTeam`, `ErrNotTeamScoped` |
| `Policy.Tenanted()`, `Manifest.Tenanted()` | `TeamScoped()` |
| `manifest.Tenancy`, `Manifest.Tenancy`, `Record.Tenant` | `Teams`, `Manifest.Teams`, `Record.Team` |
| `CreateForTenant`, `CreateUnderForTenant`, `Grant.Tenant` | `CreateForTeam`, `CreateUnderForTeam`, `Grant.Team` |
| `jobs.CancelTenant`, `Queue.ExpireTenant`, `Job.Tenant` | `CancelTeam`, `ExpireTeam`, `Job.Team` |
| `mail.HeaderTenant`, `seed.Plan.Tenant` and `Tenants` | `mail.HeaderTeam`, `Plan.Team` and `Teams` |
| `testkit.Identity.Tenant`, `TenantA`, `TenantB` | `Identity.Team`, `TeamA`, `TeamB` |
| `tenancy:` and a record's `tenant:` in `app.yaml` | `teams:` and `team:` |
| `KIT_TENANT_TOKEN` / `teams.EnvTokenTenant` | `KIT_TEAM_TOKEN` / `teams.EnvToken` |
| `teams.PathUsageTenant`, `PathExpireTenant` | `PathUsage`, `PathExpire` |

testkit's failure messages say team where they once said tenant. Update tests that match the old wording, and use the canonical sentinel errors with `errors.Is`.

Three things on the wire do not change, because Interlock and the Front desk
define them: the `Remote-Tenant` header, which the kit still deletes on every
route beside `Remote-Team`; the `tenant` claim, which Interlock signs beside
`team` for its own transition, and which the kit reads only when `team` is
absent; and `X-Backbar-Workspace` on captured mail. Interlock sends no team
header, so the kit reads none. The internal lifecycle listener answers
`/_kit/team/usage` and `/_kit/team/expire`. It retains the form field `tenant`
and carries the team as both `team` and `tenant` in its answer. The old route
names and `KIT_TENANT_TOKEN` were removed in v0.30.0. The kit's own `kit_jobs`
table keeps its `tenant` column, so no migration runs.

Interlock signs both a `team` and a `tenant` claim, with the same value, for a
transition period. The kit reads the `team` claim first and falls back to
`tenant`, so an app on an older gateway keeps working. If the two claims are
both present and differ, the kit refuses the request (the same refusal as a
malformed claim) and reports it through the rate-limited warning, one line a
minute.

## Upgrading from v0.15

Add `vps-scaffold.deploy.migration: compatible` under `labels:` on the app's
service in `deploy/apps/<app>/docker-compose.yml`, and run
`kitcompat -base origin/main .`. If the newest release cannot keep the
promise, declare `incompatible` until the next one.

## Upgrading from v0.14

1. Add a Route column to `design-docs/access-matrix.md`, naming the route each
   row's Action requests, such as `` `GET /notes` ``. kitgate now fails while a
   row names no route. `kitgate -matrix none` skips the comparison, but CI does
   not pass it.
2. Add `TestMigrationsKeepData`, as the section above shows. If it fails on a
   migration that has already run on a server, set `From` to the migration
   after it.

## Upgrading from v0.12

v0.13 adds signed identity. Nothing changes for an app until its server sets
`GATEWAY_ASSERTION`, but an app adopts it in three steps so that its server
can.

1. Pass `App: m.Name` to `router.New`, and the app's logger as `Log`.
2. Call `testkit.SignedIdentity` in the access matrix test and pass its signer
   as `Options.Signer`, as the section on testing above shows.
3. Add `GATEWAY_ASSERTION` and `GATEWAY_SIGNING_KEYS_FILE` to `.env.example`,
   then run `make generate`, which adds the `scaffold-signed-identity` line to
   the snippet. The compose file in `deploy/` needs no mount: the server's
   route renderer provides the key set.

From this release kitgate runs every app in `enforce` against a gateway that
signs. An app on an older kit ignores the setting and is tested on its headers
alone. An app on this kit that does not pass `App` refuses to start under
kitgate, and the start-up error says so. The public and webhook routes now
also delete `Remote-Assertion` and `Remote-Reader`.

## Upgrading from v0.9

v0.10 adds the `ownership` and `testkit` packages, `records` in `app.yaml`,
`kitmutate` and the reusable `app-mutation.yml` workflow. Nothing changes for
an app that does not use them, and no app's CI turns red: `kitlint all` only
warns about records within a page. An app adopts them in five steps.

1. Declare each table that holds people's records under `records`, and agree
   with the author who may read and who may change each one.
2. Build the policy with `ownership.New` after the migrations, and change each
   store function that reaches a declared table to take a `Grant` or a
   `Scope`. An app that answered another person's record with 403 now answers
   404, which changes its own tests.
3. Write `design-docs/access-matrix.md` with the author, and a test that calls
   `testkit.Run` with one action for each row.
4. Add `-records` to `cmd/server` and `design-docs/records.md` to
   `make generate`.
5. Call `app-mutation.yml` from a weekly workflow, as its header shows.

A break-glass card and a request admitted by a network no longer reach a
record through a `private` or `managed` table, which is intended, but an app
that relied on their seeing such records will behave differently.

## Upgrading from v0.8

v0.9 adds `access.UserOrNetwork()`, the `device` package and
`secure.ClientAddr`, `access.CardRole` and `card: true` on a role. It also
reads a break-glass card's session, which v0.8 refused on every route with
401: a card now reaches the pages registered with `access.UserOrNetwork()`
or with its card role, and `access.Role` still refuses it. An app that opens
pages to a card registers them with one of those two levels, lists its
landing pages under `card_pages` in `app.yaml`, and passes `Card: r.Card`
and the card pages to `router.Site` in `cmd/server`. An app whose snippet a
person wrote by hand carried `# scaffold-card-pages:` itself; the generated
snippet carries it only from `card_pages`, so an existing card keeps its
landing page only once the app lists it there. A `router.RoleDecl`
written without field names no longer compiles. `kitlint` now
refuses net/http's cookie calls (`r.Cookie`, `r.Cookies`, `http.SetCookie`,
`http.Cookie` and the `Cookie` and `Set-Cookie` headers) outside the kit. No
app built from the template used them, so an app needs no change.

## Upgrading from v0.7

v0.8 follows the gateway's move from groups to app roles. The gateway no
longer sends `Remote-Groups`, and the server's route renderer refuses the
older guards (`protected`, `protected_domains`, `protected_groups` and the
rest), so an app on v0.7 cannot be deployed.

- Replace `access.SignedIn()`, `access.Domain(...)` and
  `access.SignedInOrGuest()` with `access.Role("user")`, and give the user
  role to the right people on the gateway's admin pages (a domain group, for
  everyone at one organisation).
- Replace `access.Group("x")` with `access.Role("x")`, declare the role under
  `roles` in `app.yaml`, and give it to the right people on the admin pages.
- Replace `id.InGroup(...)` and `id.IsAdmin()` with `id.HasRole(...)`, and
  `id.Role` and `id.Groups` with `id.Roles`. `id.Email` is empty only for a
  request admitted by a network, which `access.Role` refuses.
- Pass `Label: m.Title` and the declared roles in `router.Site`, then run
  `make generate`.

## CI for apps

`.github/workflows/app-ci.yml` is the reusable workflow every app runs. An app
calls it from its own `ci.yml`, pinned to a full commit SHA of this
repository. It runs the checks below.

| Job | Checks | When |
|---|---|---|
| `checks` | Formatting, vet, the tests under the race detector, staticcheck, govulncheck, `kitlint all` (run at the version the workflow names, not the app's chosen kit version) and gitleaks | Every push and pull request |
| `container` | Builds the image, confirms it holds no dev stand-in, runs it locked down, probes every gated route with forged headers, then runs `kitgate` (at the same version the workflow names): every route must admit exactly the people its level names, and refusals must come from the gateway itself. The gateway signs every identity and the app runs with `GATEWAY_ASSERTION=enforce`; kitgate then goes round Caddy to the app's container and checks that it refuses forged identities. An app that declares teams runs with `GATEWAY_SENDS_TEAM=true` and, in the probe, the app's `testdata/dev-signing-keys.pub` | Every push and pull request |
| `publish` | Refuses to publish while any `provisional: HARD:` line remains (see the provisional decisions above). Otherwise pushes the image tagged `main` (which the server pins by digest, and Renovate moves) and `sha-<commit>`, with the app's declaration as the label `org.vps-app-kit.declaration` (read back from the registry and compared with `deploy/declaration.json`), an SBOM, and a signed build provenance attestation when the repository is public (GitHub does not sign it for private repositories on most plans). With the secret `RENOVATE_DISPATCH_TOKEN` passed in, it then asks the fleet's Renovate runner for a servers pass, so the servers that run the app pick up the image in minutes; a refused request is a warning, never a failed build | Pushes to the default branch only |
| `mutation` (only with the input `mutation-on-access-changes: true`) | `kitmutate`, as below, when the pull request changes `app.yaml`, `design-docs/access-matrix.md`, anything under `internal/store/`, or a Go line that names package `ownership` or package `access` | Pull requests only |
| `app-mutation.yml` (a second workflow) | `kitmutate`: the app's tests run once per table declared under `records`, with the checks on that table switched off, and each run must fail the access matrix. A further run switches off the signature check on the signed identity assertion, and a matrix run with `testkit.SignedIdentity` must fail it too. With the input `ops: true`, they also run once for each operation on each table (read, list, edit, create and role, and for a child table its link to its parent). A check that the route's guard already covers is reported as guarded and passes. A child table's check that only matters over the whole table, on a list read through `VisibleUnder` under a parent the matrix's run of the parent's own check catches, is reported as guarded by parent and passes | Weekly and on each release, from the app's own `mutation.yml` |

`kitlint all` also reads what the server platform (Machine) accepts, from `scripts/server/declaration-requirements.json` in vps-base-template (data only, nothing fetched is run), and fails an app whose kit is older than the minimum there or whose `deploy/declaration.json` has other fields than Machine reads, which is what a server would otherwise refuse at deploy; `-machine off` skips it, and a file that cannot be fetched only warns. It covers the code and templates, the app's direct dependencies (each declared in `app.yaml`, the kit neither replaced nor older than the workflow's minimum), the compose file's §5 block,
`.env.example`, the design-docs contract, the vendored files (downloaded again
and compared with the registry), migrations already on the base branch, the
generated Caddy snippet, connections page and declaration, the Dockerfile, the
workflows, and, for an app holding personal or health information, a privacy
page in the design docs and a public `/privacy` route. A privacy page or
privacy design doc that still holds the template's placeholder text gets a
warning naming each placeholder line, on every run, never a failure. A health app that has not recorded its safeguards gets a warning
on every run, never a failure. The checks on records within a page are warnings too: SQL that
reaches a declared table from a function taking no `ownership.Grant` or
`ownership.Scope`, an `Unrestricted` call inside a function, a migration that
adds an owner-like column (`owner`, `created_by`, `user_id` or `*_email`) to an
undeclared table, declared records without `design-docs/access-matrix.md`, and a stale
`design-docs/records.md`.

A decision the author has still to confirm can be written down as provisional
rather than left open. kitlint lists each line that holds `provisional:`
followed by the decision, in a comment or a doc, as a warning on every run
and never fails because of one:

```yaml
# provisional: anyone signed in may read the published suggestions
```

```go
// provisional: a moderator, not the author, may delete a suggestion
```

An unattended build can record its best guess this way and carry on. Once the
author has answered, remove the marker, or change the decision and then
remove it. A `provisional:` written inside backticks, as here, is an example
and is not listed.

A decision may run on past its line. kitlint reads it to the end of its
comment, in Go, YAML, SQL and HTML, or to the end of its paragraph or list
item in Markdown, and lists the whole decision.

The seven decisions are not the only guesses an unattended build makes. The
rule for each table under `records` and the cells of each row of the access
matrix are guesses too, and are marked in the same way: a `# provisional:`
comment above the table's entry in `app.yaml`, and a `provisional:` line
under the matrix naming the row's id and the reason:

```yaml
records:
  # provisional: a loan is read by its borrower and administrators
  - table: loans
```

```markdown
- provisional: `loan.create` is for administrators only, because the brief's
  Equipment Officer records every loan.
```

After the list, kitlint adds one more warning, `provisional-count`, which
counts the decisions still unconfirmed in the decisions log, in `app.yaml`,
in the access matrix and elsewhere, and how many are hard to undo. In a
GitHub Actions run it also writes the count to the job's summary.

Three decisions are hard to undo: whether the organisation's network opens
pages, the data class, and what leaves the server. An unattended build that
cannot ask the author records the most restrictive choice for each, with
`HARD:` after the marker:

```yaml
# provisional: HARD: personal, the narrowest class that fits the brief
data_class: personal
```

kitlint lists those lines first, under the rule `provisional-hard`, with a
message that says not to deploy the app until a person has confirmed the
decision, and in a GitHub Actions run it also writes them to the job's
summary. Like any provisional line, they never fail kitlint, so local
development, the tests and every other CI job still run. The publish job in
`app-ci.yml` refuses to publish an image while any such line remains. The
app's declaration also lists each line, under `hard_unconfirmed`, so a server
refuses the image if it was published by a workflow without this gate, such
as an older pinned `app-ci.yml`. An image built without the shared publish
job carries no declaration, and a server only warns about it until the server
enforces image signing. Remove the marker once a person has confirmed the
decision, or change the decision, then run `make generate`.

An htmx poll (`hx-trigger` with `every 30s`, or `load delay:` on an element
that replaces itself) gets two warnings unless it meets two conditions.
First, a template comment beginning `poll:` on the line before the element
states why the page cannot wait for the visitor to ask. Second, the element
carries `data-poll`, so the app's JavaScript can pause the poll while the tab
is hidden. A filter in square brackets, such as `every 30s
[document.visibilityState === 'visible']`, is also a warning: the filter needs
htmx to run script, which the kit's htmx settings switch off for the CSP, so
the trigger never fires.

```html
{{/* poll: the export runs for about a minute and shows its progress */}}
<div hx-get="/export/{{.ID}}" hx-trigger="every 5s, visible-again" data-poll></div>
```

```js
// In app.js. A request from an element with data-poll is cancelled while the
// tab is hidden, and each such element asks once more when the tab is shown.
document.addEventListener("htmx:beforeRequest", (e) => {
  if (document.hidden && e.detail.elt.closest("[data-poll]")) e.preventDefault();
});
document.addEventListener("visibilitychange", () => {
  if (document.hidden) return;
  document.querySelectorAll("[data-poll]").forEach((el) => htmx.trigger(el, "visible-again"));
});
```

Include `visible-again` in the element's `hx-trigger`, as above, so the page
catches up as soon as the visitor returns. An element that polls with
`load delay:` needs it most, because a cancelled request does not schedule
the next one.

The workflow, not the app, decides which checker runs. Its `env` block names
two versions: `KIT_TOOLS` is the release of `kitlint` and `kitgate` that every
step runs (`go run github.com/uppertoe/vps-app-kit/cmd/kitlint@v0.9.0`), and
`MIN_KIT` is the oldest kit an app's `go.mod` may require. An app that pins an
older kit fails the `checks` job with
`go.mod:8: error: gomod: vps-app-kit v0.7.0 is older than v0.8.0, the oldest
this CI accepts; update it`, so the app is linted by the current rules and
built with a kit that satisfies them. `KIT_TOOLS` is raised with each release,
and `MIN_KIT` whenever a release is one every app must have. The kit's own
tests refuse a malformed value or a minimum newer than the tools that enforce
it, and the release guard below refuses a tag that does not match.

## Versions

The kit follows semantic versioning. Patch releases fix bugs and merge
automatically in apps. Minor and major releases are merged by a person. A
release that changes a security default says so in its notes, under the
heading "Security defaults".

### Cutting a release

A release is a `vX.Y.Z` tag on `main`, with its notes published as a GitHub
release of the same name. Four steps fall to the person releasing.

1. In `.github/workflows/app-ci.yml` and `.github/workflows/app-mutation.yml`,
   set `KIT_TOOLS` to the version about to be tagged, so every app's CI runs
   the `kitlint`, `kitgate` and `kitmutate` of that release. Raise `MIN_KIT` to the same version only when every app must move
   to this release before its CI may pass again, for instance when the release
   changes a security default; otherwise leave it at the oldest kit that is
   still acceptable. `MIN_KIT` may lag `KIT_TOOLS` but never lead it. Merge
   that change to `main` through a pull request as usual; the kit's tests check
   both values are well formed.
2. Run the guard against the tag you intend, before pushing it:
   `.github/scripts/release-guard.sh vX.Y.Z`. It passes when the tag equals
   `KIT_TOOLS` in both workflows and `MIN_KIT` is a release no newer than the tag, and otherwise
   says which value to change.
3. Publish the release on the merged commit, and let GitHub create the tag:
   `gh release create vX.Y.Z --target <merge commit> --title vX.Y.Z --notes-file notes.md`.
   The pull request is squash-merged, so the commit is signed by GitHub, and
   no other pull request to the kit merges in between. GitHub cuts the tag,
   so nobody's own signing key is needed, and the release names the commit
   it was cut from.
4. The `Release guard` workflow runs the same script on the tag push. A red
   run on the tag means the release was cut with a `KIT_TOOLS` that does not
   match it, so apps pinning the workflow at that commit would run an older
   checker than the kit they build with. Correct the workflow on `main` and
   cut the next patch version. Never move or reuse the tag: the Go module
   proxy and checksum database keep the content a version first had, and a
   changed tag fails every `go get` of it.

`MIN_KIT` may lag because it is a floor, not a pointer to the current release.
Apps take kit patch releases automatically but a person merges each minor or
major release and each move of the workflow pin, so a minimum that always
equalled the newest tag would turn every workflow pin bump red until the
matching `go.mod` bump was merged, with no gain in safety: `KIT_TOOLS` already
fixes which checker runs.

Report a vulnerability privately, as [SECURITY.md](SECURITY.md) describes.
