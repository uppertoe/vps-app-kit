---
title: Data and connections
summary: How an app keeps its database, which outside services it may call, how it accepts webhooks and sends email, and how it reads a group's members from the gateway.
weight: 4
lastmod: 2026-12-06
---

## The manifest

Each app has a manifest, `app.yaml`, which names the app and records the most
sensitive kind of information it holds: none, personal or health. The
manifest also lists every outside service the app calls and what each
receives, every service that sends it webhooks, how it sends email, its roles,
the pages a break-glass card may land on, and every third-party library it
uses directly. The kit refuses a manifest with a field it does not know, so a
misspelt entry is never silently ignored. CI generates the app's connections
page for its design docs from the manifest, and a change to the manifest shows
in a pull request like any other change, so the manifest is the reviewed
record of whom the app talks to.

## The declaration

Whenever `make generate` runs, the kit writes a summary of the manifest and
the route list to `deploy/declaration.json`. The summary, called the
declaration, records the app's data class, the outside services and mail
server it sends information to, its roles, card roles and card pages, the
groups whose members it reads, and the paths it opens to everyone, to
webhooks, or to a network or a break-glass card. kitlint fails a pull request
in which the file differs from a fresh generation, and CI adds the file to
the published image as the label `org.vps-app-kit.declaration`. The same
commit always gives the same label.

Each server reads the label before it deploys a new image, without running
the image. The server refuses an image that declares a higher data class than
the server allows, or that does not declare the card roles and card pages the
server's snippet grants, and the app keeps running its previous version. A
new outside service is reported as a warning until the server enforces its
outbound allow-list. An image without a declaration deploys with a warning
until the server enforces image signing.

## The database

Apps keep their records in SQLite, a database held in a single file. The kit
opens that file the same way in every app.

| Rule | What the kit does |
|---|---|
| Safe settings | Write-ahead logging and foreign keys are on for every connection, and there is a timeout for a busy database. The app uses one connection, so two writes never contend. Every commit is synced to disk before it returns (`synchronous=FULL`), so a saved record survives a power cut. |
| Settings confirmed | SQLite can decline write-ahead logging without reporting an error, so the kit reads back the mode and refuses to open the database unless SQLite confirms it. The kit also refuses an SQLite engine older than 3.51.3, which fixed a fault that could lose committed data, and the kit's CI fails if the engine it embeds is older. |
| Waiting for the database | The app can log, at an interval it sets, how many queries waited for the connection and for how long. Nothing is logged for an interval without waits, and the line holds counts and times only, never a query. |
| Owner only | The database and its log file are readable by the app's own user and nobody else. |
| Fixed history | Schema changes are numbered files, each run once in its own transaction. The kit records a fingerprint of each file and refuses to start if a file that has already run has since been edited, so a change to the schema is always a new file. kitlint also fails a pull request that edits or deletes a file that has already been merged. |
| Integrity | The app can ask SQLite for a quick check at start-up and daily, and the kit reports damage as its own error so that the app can raise an alert. |
| Snapshot for the backup | The kit writes a complete copy of the database on a schedule the app sets, and the server's backup copies that snapshot rather than the live file. Copying a live file and its log at different instants can produce a backup that does not restore. The snapshot is written beside the old one and renamed over it, so a failure part-way leaves the previous snapshot intact. |

## Outbound calls

An app calls outside services only through the kit's outbound client. That
client connects only to the hosts listed in the manifest, only over HTTPS on
port 443, and never to a private, loopback, link-local or cloud metadata
address. The kit checks the address after the name is looked up, so a listed
name that points inside the server is still refused. Each redirect is checked
against the same rules, and proxy settings in the environment are ignored.

kitlint fails an app whose code makes its own client or connection in any of
the usual ways, and fails a third-party library that the manifest does not
declare. A library that brings its own client is therefore seen in review.

The kit is candid about the limit here. The boundary that the server actually
enforces is its container firewall, which allows outbound traffic only to a
short list of ports, not to named hosts. The outbound client guards the calls
made through it, and kitlint catches ordinary code that goes around it, but
code written deliberately to evade both can do so. The check is a guard on
ordinary mistakes, not a sandbox.

## Webhooks

A webhook page sits outside the gateway, so the signature is the only thing
that admits a delivery. The router accepts a webhook page only with a handler
from the kit's webhook package, so an unverified webhook cannot be served by
mistake.

| Step | What the kit does |
|---|---|
| Signature | The kit checks the signature before anything parses the body, comparing in constant time. It supports the Standard Webhooks scheme and GitHub's. Each secret must be at least 32 bytes, and two secrets are accepted while one is being replaced. |
| Freshness | A Standard Webhooks delivery whose timestamp is more than five minutes from the server's clock is refused. GitHub signs no timestamp, so its deliveries rely on the replay record alone. |
| Replay | Each delivery's ID is remembered, for 72 hours by default and for 90 days for GitHub. A repeated delivery that was already handled is acknowledged without being handled again. |
| Failure | A delivery is marked as done only once the app has handled it successfully. If the app fails, the delivery is released at once, and if the app stops part-way, the claim on it lapses after five minutes. Either way the sender's retry is handled afresh, and a retry that arrives while the first attempt is still running is asked to try again later. |
| Refusals | Every refusal gets the same answer, and the reason goes only to the app's log. Refusals are rate limited, at 30 a minute by default. |

## Email

The kit sends plain-text email through Amazon SES, or prints it to the log on
a developer's computer. The kit refuses to send if the mail server does not
offer an encrypted connection, so the sending credentials never cross the
network in the clear. Every header is checked for line breaks before the
message is built, so text a person typed can never add a header or a
recipient. kitlint fails an app that uses Go's own mail-sending package in place of the kit's.

## A group's members

Some work happens when nobody is signed in, such as a weekly email to the
members of a group. For that, an app can ask the gateway who is in a group
that the manifest names. The request travels over a private network between
the app and the gateway, which the server creates only for an app whose
manifest asks for it, and the kit refuses to send it anywhere but an internal
address. The membership stays in the gateway: the app reads it when needed and
keeps no copy. A refusal means the app may not read that group, or the group
does not exist, and the kit reports it as an error, never as an empty group.
