---
title: The app kit
summary: The shared Go module and CI workflow behind every app made from the app template, which decide how an app reads the sign-in, guards its pages, keeps its data and talks to the outside world.
status: live
contact: Eamonn Upperton
decided-by: Eamonn Upperton, for the department's data lab
lastmod: 2026-12-07
---

The app kit, called Circuit, is the part of Backbar that every app made from the
[app template](../app-template/_index.md) shares. Here an app means one of the
department's web tools, written in Go and run in its own container behind the
server's reverse proxy. The kit is one Go module, `vps-app-kit`, together
with the CI workflow that every such app runs before its image is published.
These pages explain what the kit guarantees, why an app built on it is hard to
get wrong on access, and what the kit still leaves to the person writing the
app. They are written for a reviewer who has not read the code.

[Building a tool](../platform/building-a-tool.md) explains when a new tool
should start from the app template rather than from the static site template.
[The sign-in gateway](../gateway/_index.md) describes the service that signs
people in and decides who holds each role. The kit is the other side of that
arrangement: it is how an app reads what the gateway has decided, and how the
app declares the roles and pages that the gateway enforces.

## Why the kit exists

An app depends on the kit through one line in its module file, and Renovate
proposes each new release to every app. The authors of apps do not edit the
kit. The parts of an app that must behave the same in every app therefore live
in one place, are reviewed once, and reach every app at its next update. A
release that changes a security default says so in its notes, under the
heading "Security defaults".

## What the kit guarantees

| Area | The guarantee | Page |
|---|---|---|
| Gateway identity | An app reads a person's address and roles only from the headers the gateway set, and refuses a request whose headers are repeated or malformed. | [Who can reach each page](who-can-reach-each-page.md) |
| Access-checked routing | Every page carries exactly one of five access levels, and the app checks that level on every request as well as Caddy. | [Who can reach each page](who-can-reach-each-page.md) |
| Generated Caddy routes | The app's Caddy snippet, with its role lines, is generated from the same route list, so the two gates cannot disagree, and any path the app did not register is answered 404. | [Who can reach each page](who-can-reach-each-page.md) |
| Security headers | Every response carries a strict content security policy and the other standard headers, and a form posted from any other site is refused. | [Pages, forms and cookies](pages-forms-and-cookies.md) |
| Device cookies | The device package is the only way an app keeps a cookie, and its cookies are signed and locked to the app's own site. | [Pages, forms and cookies](pages-forms-and-cookies.md) |
| SQLite | The database opens with safe settings, a schema change that has already run can never be edited, and the backup copies a consistent snapshot. | [Data and connections](data-and-connections.md) |
| Egress | Outbound calls reach only the services the app's manifest lists, over HTTPS, and never an address inside the server. | [Data and connections](data-and-connections.md) |
| Webhooks | A delivery from an outside service is admitted only with a valid signature, and a replayed delivery is refused. | [Data and connections](data-and-connections.md) |
| kitlint | CI fails an app that builds its own network client, handles a cookie outside the kit, or writes markup that would break the security policy, among other checks on the whole repository. | [The checks in CI](the-checks-in-ci.md) |
| kitgate | CI signs in for real, through the production Caddy and the published gateway, as several kinds of person, and fails unless every page admits exactly the people its level names. | [The checks in CI](the-checks-in-ci.md) |

## The pages

[Who can reach each page](who-can-reach-each-page.md) covers the identity an
app receives, the five access levels, and the Caddy snippet generated from
the route list. [Pages, forms and cookies](pages-forms-and-cookies.md) covers
the security headers, the check on forms, and the device cookie.
[Data and connections](data-and-connections.md) covers the database, outbound
calls, webhooks, email and the gateway's members list. [The checks in
CI](the-checks-in-ci.md) covers kitlint, kitgate, the rest of the app
workflow and how a kit release is cut. [What the author
decides](what-the-author-decides.md) sets out what the kit cannot decide for
an app. [Why this stack](why-this-stack.md) explains why apps are
written in Go with SQLite and htmx, and when an app should be built some
other way. The [roadmap](roadmap.md) lists what the kit may add next, and
[File uploads](file-uploads.md) is the design note for photos and other
files attached to a record, which the kit does not yet support.
