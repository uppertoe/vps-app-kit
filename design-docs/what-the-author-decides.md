---
title: What the author decides
summary: The decisions the kit cannot make for an app, and which a reviewer should look at in each app's own design docs.
weight: 6
lastmod: 2026-12-06
---

The kit makes the common mistakes on access hard to make. A page cannot be
left without a level, the two gates cannot disagree, and a forged identity
cannot reach a handler. The kit still cannot know what an app is for, so the
decisions below rest with the person who writes the app. A reviewer of an app
should look for each of them in the app's own design docs and code.

## Which level each page has

The kit guarantees that every page has a level and that the level is
enforced. The author chooses the level. A page registered as public is open to
the internet, and the kit can only insist that the author writes down a
reason. The reasons appear in the generated snippet and in the server's table
of who can reach what, which is where a reviewer should read them.

## What a role holder may see within a page

A level decides who may open a page. Within the page, the author decides which
records each person sees and changes, and declares it in the manifest for each
table that holds people's records. The kit then enforces the declaration
through its `ownership` package, and an app whose store functions take the
package's grant cannot change a declared record without checking first, as
[Records within a page](records-within-a-page.md) describes. The kit cannot
know that a table holds people's records until the author declares it, so a
reviewer should compare the app's tables with its declarations and read its
access matrix, which says in plain words who may do what. kitlint warns about
a table that looks as though it holds people's records but is not declared,
and the warning never fails CI.

## How pages that name nobody behave

A page registered as User or network, or with a card role, admits requests
that carry no address. The handler for such a page must not keep or look up
records by the person's address, and must tell one device from another with a
device cookie instead. The same browser can arrive without a name and later
with one, once someone signs in on it, so whatever belongs to the device is
kept against the device cookie. The kit enforces the levels, but it cannot see
what a handler does with the identity it is given.

## What a device cookie may do

A device cookie is signed, so a visitor cannot forge one, but anyone who
holds the device holds the cookie. The author must never let a device cookie
open anything that a role guards. The kit cannot check this rule, because the
meaning of a cookie's value belongs to the app.

## Who holds each role

The app declares its roles and labels them. The gateway's administrators
decide who holds each one, as [Who can reach
what](../gateway/who-can-reach-what.md) describes. An app's author should say
in the app's design docs whom each role is meant for, so that the
administrators give it to the right people.

## What the app holds and whom it talks to

The author declares, in the manifest, the class of information the app holds
and every outside service it calls. The kit enforces the list of services and
requires a privacy page for personal or health information, but it relies on
the author to declare the class truthfully and to describe on the privacy page
what the app holds, who sees it, where it is kept and for how long. An app
that holds health information shows a warning until its author records that
the server's health-information safeguards are in place, and the warning
says that until then the app must not hold real health information. The warning
never fails CI.

## The rest of the app's own work

Several other parts of an app's behaviour remain the author's. The author
writes each schema change and decides what a webhook does with a delivery,
ideally making it safe to repeat. The author sets any rate limit on a public
form, and keeps personal details out of the app's own log lines. The checks
in CI catch the ordinary ways of going around the kit, but they are not a
sandbox, and code written to evade them can do so. [Building a
tool](../platform/building-a-tool.md) lists the decisions to settle before an
app is started.
