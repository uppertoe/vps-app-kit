---
title: Who can reach each page
summary: The identity an app receives from the gateway, the five access levels a page can have, and the Caddy routes generated from the same list.
weight: 1
lastmod: 2026-12-07
---

## The identity an app receives

Caddy asks the [gateway](../gateway/how-it-works.md) about every request to
a guarded page, naming the app and the role the page needs. When the gateway
admits the request, Caddy passes the app three headers: the person's address
twice, as user and as email, and the roles the person holds in that app.
Caddy deletes any copy of these headers that the browser sent, and only Caddy
can reach the app's container, so the app can trust what arrives.

The kit reads these headers strictly. It refuses a request that carries any
of them more than once, rather than choosing one, because Caddy sets each
exactly once and a second copy means something else added it. It also refuses
an address that is not exactly one plain address, a role name of the wrong
shape, and a request with no role at all, since the gateway admits nobody
without one. Each refusal answers 401, and the page's handler never runs.

Some admitted requests name nobody. A request admitted because it came from
the organisation's network carries roles but no address. A break-glass card's
session carries the card's label in place of an address and exactly one role.
The kit reads such a card as a card, never as a person, and an app must never
store the label as though it were an address. [Break-glass
cards](../gateway/break-glass-cards.md) describes the cards themselves.

## The signed identity

The gateway also signs what it sends. Beside the three headers, Caddy passes
the app a token that lasts a minute, signed with the gateway's key, whose
claims repeat the headers and name the one app they are for. The server
publishes the gateway's public keys in a file that both the gateway and each
app read. The app's generated snippet says that it checks the token, and the
server's route renderer then mounts the right gateway's key file into it, so
no app mounts the file itself.

An app that checks the token no longer relies on Caddy alone. A request that
reaches the container without passing the gateway cannot carry a valid token,
and a token issued for one app is refused by every other. The router checks
the signature, the app's name, the token's lifetime and that every header
equals its claim exactly, and refuses the request with 401 if any check fails.

Each server moves through three settings. In off, the app ignores the token.
In warn, the app checks every token and logs each failure, but still admits
the request, so the server's owner can confirm that the gateway and every app
agree before anyone is refused. In enforce, a failure refuses the request. The
kit's default is off in this release, and the template will move to warn and
then to enforce once real servers have run warn cleanly.

The app accepts every key the file lists and reads the file again when it
changes, so the gateway's key can be rotated without restarting any app. The
next key is published beside the current one first, the gateway moves to it,
and the old key is then removed.

If the file cannot be read, the app keeps the keys it already had, so that it
stays up, and reports itself unready, so that a deploy with a broken file
fails. A key removed from the file is therefore refused only once the file
reads cleanly again.

## The five access levels

Every page an app registers carries exactly one access level. The kit offers
five, and an app cannot make any other, because a level can be built only by
these five constructors.

| Level | Caddy's guard | Who is admitted |
|---|---|---|
| Public | None; identity headers are stripped | Anyone. The app receives no identity. |
| Webhook | None; identity headers are stripped | A delivery from an outside service with a valid signature. The app receives no identity. |
| Role | The gateway's role guard, for the named role | A signed-in person who holds the role in the app. Any of the app's roles satisfies the user role. |
| User or network | The role guard, for the user role | Whoever the user role admits, and also a request from a network that holds the user role, or a break-glass card that holds it |
| Card role | The role guard, for the card role | A break-glass card that holds the card role or the user role, anyone holding an ordinary role in the app, and a network that holds the user role |

Every app has the user role and must use it on at least one page. Any other
role is declared in the app's manifest, `app.yaml`, with the label the
gateway's admin pages show. The app does not decide who holds a role. The
gateway's administrators give each role to a domain group, a list, named
people, a break-glass card, a network or guests, as [Who can reach
what](../gateway/who-can-reach-what.md) describes.

A public or webhook page must give a one-line reason for being open. That
reason is written into the generated Caddy snippet and appears in the server's
table of who can reach what, so every open page is visible to a reviewer with
its justification beside it.

## Two gates from one declaration

Caddy and the gateway form the first gate. The app's own router forms the
second, and it checks the level again on every request, whatever Caddy has
already decided. The router builds both gates from the one list of routes the
app declares, so they cannot be written separately and drift apart.

```mermaid
flowchart LR
  routes["The app's route list<br/>(one level per path)"] --> router["The app's router<br/>checks each request"]
  routes --> gen["Generated Caddy snippet"]
  manifest["app.yaml<br/>(roles, card pages)"] --> gen
  gen --> render["The server's route renderer"]
  render --> caddy["Caddy and the gateway<br/>check each request"]
  caddy --> router
```

The second check matters in a few specific places. Caddy passes a request from
the organisation's network on any page guarded by the user role, but the Role level
refuses it in the app, because a handler that keeps records by the person's
address would otherwise act for nobody. Only pages registered as User or
network admit such a request, and their handlers must work without an
address. The Role level also refuses every break-glass card.

On a public or webhook page the router deletes the identity headers before the
handler runs. A handler there therefore cannot be tricked into acting on an
identity that a visitor forged.

## What the router refuses

The router stops the app at start-up, rather than at the first request, when
a route breaks the rules. It refuses a route with no level, a path given two
different levels, and a webhook route whose handler does not come from the
kit's webhook package. A path has one level whatever the method, because
Caddy matches on the path alone. The generator then refuses two routes that
the app can tell apart but Caddy cannot, when they carry different levels.

The generator also checks the snippet against the manifest. It refuses a page
that needs a role the manifest does not declare, a card role used as an
ordinary role or the reverse, an app whose guarded pages never use the user
role, and a card landing page that is not a GET page a card can open.

## The generated Caddy snippet

The snippet holds one block for each registered path, ordered most specific
first, as Go's router chooses. Each block carries the guard for its level. A
final block answers 404 for any path the app did not register, so nothing
undeclared reaches the container; on an app with roles, that answer is given
only to holders of the user role.

Above the site block, the snippet carries the lines that the server's route
renderer and the gateway read. These name the app's label, its declared roles
with their labels, its card roles, the pages a card may land on, the reason
for each open path, and any gateway groups whose members the app reads. The
server renders every app's snippet into the manifest that the gateway loads,
so the roles an administrator can give for an app are the ones the app
declares here.

The snippet is never edited by hand. CI generates it afresh and fails the app
if the committed copy differs, and kitgate renders it with the scaffold's own
route renderer to prove the server will accept it, as [The checks in
CI](the-checks-in-ci.md) describes.

## The development stand-in

On a developer's computer there is no gateway, so the kit offers a page for
choosing a test identity. That page, and the code that reads its choice,
exist only in a binary built with a development flag. kitlint refuses a
Dockerfile that builds with that flag, and the CI workflow inspects the built
binary to confirm that the stand-in is absent.
