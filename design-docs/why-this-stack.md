---
title: Why this stack
summary: Why an app made from the kit is written in Go, keeps its data in SQLite and renders its pages on the server with htmx, and when an app should be built some other way.
weight: 7
lastmod: 2026-12-06
---

Every app made from the kit is a Go program that renders its pages as HTML on
the server and keeps its data in one SQLite file. The parts of a page that
change without a reload use htmx, with a little Alpine. The kit chose this
stack deliberately, and a coding agent working on an app should not replace
any part of it.

## Cheap to run

Each app builds to one static binary of about 14 MB, which runs in a
distroless container with no shell, and keeps its data in one SQLite file
beside it. Measured locally on 2026-12-06, the template app used 11 MiB of
memory at rest and 19 MiB while answering 3,500 requests, 24 at a time,
including 500 writes. The template's compose file gives the app a ceiling of
128 MiB.

## The servers it suits

Because each app needs so little memory, a VPS with 1 to 2 GB runs several
apps beside the reverse proxy and the sign-in gateway. A small organisation
can therefore keep its tools on one inexpensive server.

## Coding agents write it well

Go and htmx are well represented in the code that language models learnt
from, so a coding agent writes them reliably. Rendering HTML on the server
keeps each page's logic in one place, in Go, rather than splitting it between
a server and a client application that must agree with each other.

## Less to trust

An app has no front-end build chain and no npm dependency tree. The two
JavaScript libraries, htmx and Alpine, are vendored as single files and
checked against a recorded hash, so the code an app runs comes from the Go
standard library, the kit and the modules declared in `app.yaml`.

## The security that follows

Because no page needs inline script, every response carries a strict content
security policy with a per-response nonce and neither `unsafe-inline` nor
`unsafe-eval`. The app keeps no session of its own: the gateway signs people
in, and the app's data stays on the server rather than in the browser. The
app reads who a person is only from the identity headers that Caddy sets once
the gateway has admitted them. Caddy strips any such headers a visitor sends,
and the app publishes no port that anything other than Caddy can reach.

## Backups

The kit writes a consistent snapshot of the database with `VACUUM INTO` on a
schedule the app sets, and the server's restic backup copies that snapshot.
Restoring an app's data means putting one file back.

## When to choose something else

This stack is not the right choice for heavy real-time collaboration, such as
several people editing one document at once. Nor does it suit very large
datasets, or an app with many people writing at the same moment, because
SQLite accepts one write at a time. Such an app should run on a server of its
own, sized for its load, or be built with another stack outside the kit. An
app built outside the kit does not get the checks these pages describe, and
its author takes responsibility for them.
