---
title: The checks in CI
summary: What kitlint and kitgate check before an app's image is published, the rest of the shared workflow, and how a kit release keeps every app on the current rules.
weight: 5
lastmod: 2026-12-06
---

## The shared workflow

Every app made from the template runs one shared CI workflow, which lives in
the kit's repository. An app calls it from its own workflow, pinned to an
exact commit of the kit. The workflow has three jobs, and an image is
published only when the first two pass.

| Job | What it checks | When it runs |
|---|---|---|
| Checks | Formatting, Go's own checks, the tests with the race detector, a static analyser, a check for known vulnerabilities in the app's dependencies, kitlint across the whole repository, and a search of the history for committed secrets | Every push and pull request |
| Container | Builds the image, confirms that it holds no development stand-in and does not run as root, runs it locked down, sends forged identity headers to every guarded page, and then runs kitgate | Every push and pull request |
| Publish | Pushes the image with the app's declaration as a label, a software bill of materials, and a signed record of how it was built when the repository is public, then, when the app has been given a token for the purpose, asks the platform's Renovate runner to offer the new image to the servers | Pushes to the default branch only |

## kitlint

kitlint checks an app for the mistakes that the kit cannot prevent by
construction. Each finding fails the run.

| Rule | What kitlint refuses |
|---|---|
| Network clients | Any way of making a connection outside the kit's outbound client, such as Go's default client, a new client or transport, a raw network or TLS connection, a reverse proxy, or remote procedure calls |
| Cookies | Reading or writing a cookie with Go's own calls, or touching the cookie headers directly, anywhere outside the kit |
| Programs | Running another program, or loading code while the app runs |
| Escaping | Marking text as safe so that the page template skips escaping it |
| Markup | Inline event handlers, style attributes, style blocks, script without the response's random value, scripts or styles loaded from another site, and the htmx and Alpine features that run or insert unescaped content |

The cookie rule exists so that every cookie an app keeps goes through the
device package, which signs it and sets its protections, as [Pages, forms and
cookies](pages-forms-and-cookies.md) describes. kitlint ignores test files,
which run only in CI and need their own clients to drive the app from outside.

Run across the whole repository, kitlint adds the checks below.

| Area | What kitlint requires |
|---|---|
| Manifest | A valid `app.yaml`, and a declaration there for every third-party library the app requires directly |
| Kit version | The kit itself, unreplaced, at a version no older than the workflow's minimum |
| Container | The server's container rules on every service: a non-root user, every capability dropped and none added back, no privilege escalation, a read-only file system, memory and process limits and a health check. No service may publish a port, join the host's network or turn off a protection, and the app's networks come from the server repository. |
| Settings | An example settings file in which every secret is left blank or as a placeholder, and no development sign-in setting anywhere in the deployment |
| Design docs | The docs site's contract: a front page with its required fields, a title on every page, links only to pages that exist, and nothing shaped like a secret setting's name or an internal identifier |
| Vendored scripts | Each vendored script listed with its exact version and fingerprint, downloaded again and compared with the published copy |
| Schema history | No edit to, or deletion of, a schema change that has already been merged |
| Generated files | The Caddy snippet, connections page and declaration identical to a fresh generation |
| Dockerfile | Base images pinned by digest, and no build with the development flag |
| Workflows | Every action pinned to an exact commit, a declared permissions block, and none of the triggers that run untrusted code with secrets |
| Privacy | For an app holding personal or health information, a privacy page in its design docs and a public privacy page in the app |

An app that holds health information, and has not recorded that the
health-information safeguards are in place on its server, receives a warning
on every run and shows a banner. The warning never fails the run.

kitlint also warns about records within a page, and these warnings never fail
the run either. It warns about SQL that reaches a table declared under
`records` without a grant or scope for that table, about a
call to `Unrestricted` inside a function, whose reason the records page would
miss, about a migration that adds an owner-like column, such as one named
`created_by` or ending in `_email`, to a table that is not declared, about an
app that declares records without an access matrix, and about a records page
that differs from a fresh generation.

kitlint judges each SQL statement by the table it reaches. A statement is
covered when its function takes a grant or a scope, or takes a condition for
that same table from `Where`, `WhereAs`, `Owner` or `Record`. The scope of an
`Unrestricted` variable covers a statement that only reads its table, never
one that adds or changes a record. A call about another table, or a mention
of `ownership.ErrNotFound`, covers nothing.

## The mutation run

An app that declares records runs a second shared workflow weekly and on each
release. It runs the app's tests once for each declared table, with the kit's
checks on that table switched off, and each run must fail the access matrix.
A run that passes means the matrix would not notice if the app forgot its
checks on that table, and the workflow fails. With the `ops` input, the
workflow also switches off each operation on each table in turn: showing one
record, a list or an export, a change or a deletion, adding a record, and the
role a mode names. [Records within a page](records-within-a-page.md)
describes the matrix.

One further run switches off the check on the signed identity's signature,
so that the app accepts a token anyone signed. An app whose matrix runs with
signed identity sends every admitted request again with a forged signature,
so the run must fail. An app whose matrix runs on the headers alone never
reaches the check, and the run reports it as unused.

A run is not counted as missed when the checks were reached but switching
them off let nobody reach a record they would have refused. That happens
when a page's route already guards it with the role the table's modes name,
so the router refuses everyone before the checks are reached. The run
reports such a check as guarded and passes, because there is nothing for the
matrix to catch.

A child table's list read through `VisibleUnder`, under one parent record
whose grant came from `Check`, holds the parent's key in its own condition.
When switching off a check on the child would have widened the list over the
whole table but not under that parent, the parent's check is what confines
the list. The run reports the check as guarded by parent and passes, but only
when the run that switches off the parent's own check is caught. Otherwise
the run is missed, and the message names the parent's run. A list built from
`Visible` with the app's own `AND request_id = ?` proves nothing about the
parent, so it is reported as missed.

An app can also ask its ordinary CI to run the mutation on a pull request
that changes the access rules, by passing `mutation-on-access-changes: true`
to the shared workflow. A change to `app.yaml`, to the access matrix, to
anything under `internal/store/`, or to a Go line that names package
`ownership` or package `access` then runs it, and a matrix too weak to notice
a missing check fails the pull request rather than the next weekly run.

## kitcompat

An app that declares `vps-scaffold.deploy.migration: compatible` promises
that the previous release still works on the data this release's migrations
leave, because a server rolls a failed deploy back to the previous image.
kitcompat runs the previous release's own tests with this release's
migrations, on every pull request, and fails when they fail. A release that
declares `incompatible` is not run, and the server holds its failed deploy
for a person instead.

## kitgate

kitgate tests an app's access rules through the real sign-in chain rather
than by reading the code. It starts the production Caddy with the gateway's
guard snippets, the published gateway image and the app's own image. It
renders the app's generated snippet with the scaffold's route renderer, as a
server would, so a snippet the server would refuse fails here first.

Before anything starts, kitgate compares the level each route declares with
the app's access matrix. Each row of the matrix names the route its action
requests, and kitgate fails a route whose level refuses someone the matrix
allows, or admits someone the matrix refuses when a narrower level would do.
The rest of kitgate proves that the gateway enforces each declared level, so
this comparison is what catches a level declared for the wrong role.

An administrator then signs in, sets up an authenticator with the gateway's
setup code, and gives each role the app uses to its own test person, as the
gateway's admin pages do on a server. kitgate signs in as
the holder of each role, as a signed-in person with no role in the app, and
as nobody, each time reading the one-time code from the gateway's log. Where
the app has pages open to a network or a card, kitgate also sends requests
through a stand-in for the organisation's network and signs in with a
break-glass card.

Each person requests every page, and each page must admit exactly the people
its level names. kitgate also confirms that the refusals come from the gateway
itself, and that every guarded page refuses forged identity headers, altered
spellings of its path, and that every page which accepts writes refuses one
sent from another site. The altered
spellings include a change of case, a doubled slash, dot segments, a trailing
slash and percent-encoded characters, which are the usual ways to slip past a
guard that matches paths too literally.

The gateway in kitgate signs every identity it sends, and the app runs with
the signed identity check in enforce mode, so every admitted request also
proves that the app accepts the real gateway's tokens. kitgate then goes round
Caddy, straight to the app's container, and confirms that the app refuses
forged identity headers with no token, a token issued for another app, a
forged signature, a key the server does not publish and an expired token. It
also sends one token made with the published key, which the app must admit,
so that the refusals are known to be the app's own. An app on a kit older than
the check is tested on its headers alone, and kitgate says so.

An app that keeps its records apart for each workspace starts only with the
gateway's tenant setting and in enforce mode, so kitgate starts it with
`GATEWAY_SENDS_TENANT=true` and refuses any other `-assertion`. The standard
gateway signs no tenant claim, so every person kitgate signs in through Caddy
is in no workspace. The route levels do not depend on the workspace, so they
are checked that way. Going round Caddy, kitgate also sends a token with a
tenant claim made with the published key, which the app must admit, and one
whose claim the gateway never signs, which the app must refuse. The comparison
with the matrix leaves out the Another tenant column, which says nothing about
a route's level; the access matrix's own tests check it. The locked-down probe
starts such an app with the same settings and the app's development key set,
`testdata/dev-signing-keys.pub`.

## Which version of the checks runs

The workflow, not the app, decides which kitlint and kitgate run. The
workflow names one release of the tools, which every step runs, and the
oldest kit an app may build with. An app therefore cannot choose a weaker or
forked checker, and an app that pins an older kit than the minimum fails until
it updates.

The kit follows semantic versioning. Apps take patch releases automatically,
and a person merges each minor or major release. Each release raises the
tools' version in the workflow, and raises the minimum only when every app
must move. The kit's release guard checks each release tag against the tools'
version that the workflow names, and a mismatch turns the tag's run red, so
the next patch release corrects it. Every change to the kit is
reviewed before it merges. A release is a GitHub release on a GitHub-signed
squash-merge commit, cut with `gh release create`, so no maintainer's own
key is needed; the README's "Cutting a release" gives the steps.
