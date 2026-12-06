---
title: Pages, forms and cookies
summary: The headers on every response, the check that refuses forms posted from other sites, and the device cookie, which is the only cookie an app may keep.
weight: 3
lastmod: 2026-12-06
---

## The headers on every response

The kit sets these headers on every response from every app. An app does not
set them itself and cannot forget them.

| Header | What it does |
|---|---|
| Content security policy | Allows scripts, styles, fonts and images only from the app's own site. Inline script runs only with a fresh random value issued for that response, and the policy allows no inline styles and no evaluation of text as code. The page may not be framed by another site, and forms may post only to the app. |
| No sniffing | Stops the browser guessing a file's type, so an upload cannot be run as a script. |
| Referrer policy | Sends the page address only to the app's own site. |
| Cross-origin opener and resource policies | Keep other sites from holding a handle on the app's window or loading its files. |
| Permissions policy | Turns off the camera, microphone, location, payment and USB features. |
| No store | Every page behind a role is marked never to be cached, so a shared computer's browser keeps no copy of a signed-in page. |

The kit also caps the size of every request body before anything reads it, at
64 KiB by default and 256 KiB for a webhook, where Caddy applies the same cap.
Static files are served under addresses that carry a hash of their content,
which lets a browser keep them for a year and still fetch a new copy as soon
as a file changes.

## When the app is busy

Each app answers a limited number of requests at once, 32 by default. A
request beyond that waits briefly in a short queue, and if no place comes
free within half a second the app answers, under its own name, that it has
more requests than it can answer at the moment, and asks the browser to try
again in two seconds. People already being served are not
slowed by a burst, and the app never takes on more work than its memory
allows. The container's health check is never held back, so a busy app is
not mistaken for a broken one. An app can change the limits, or switch them
off, in its router settings.

## Forms from other sites are refused

The gateway's session cookie covers the whole domain, so a browser sends it to
every app. Without a further check, a form on another site, or on a sibling
app, could make a signed-in person's browser post to an app and act as that
person. The kit therefore refuses any request that changes something unless
the browser says that it came from the app's own address. The kit compares
that address exactly with the address configured for the app, and never
trusts the host the request names. A request that gives no origin at all is
refused as well.

## The device cookie

Some requests name nobody: a request admitted by the organisation's network, a
break-glass card's session, and every request to a public page. An app that
must still tell one device from another, for example to remember which
colleague uses a shared computer, keeps that in a device cookie.

The kit's device package is the only way an app reads or writes a cookie.
kitlint fails any app whose code reads or writes a cookie with Go's own calls,
or touches the cookie headers directly, so every cookie an app keeps passes
through the package and receives the same treatment.

| Property | What the package does |
|---|---|
| Signed | The value is the app's own and is signed with a key held in the app's settings. A visitor can read the value but cannot change it or make one up. The signature also covers the cookie's name, so a value made for one cookie is refused by another. |
| Locked to the app | Each cookie is hidden from scripts, and the browser withholds it from requests that other sites start, apart from following a link. When the app is served over HTTPS, the cookie is also sent only over HTTPS and named so that a sibling site on the same domain cannot set or overwrite it. |
| Limited in life | Each cookie has a lifetime the app chooses, between a minute and the 400 days browsers allow. The package writes the cookie again once half that time has passed, so a device in regular use keeps it. |
| Revocable | Changing the app's signing key signs every device out of its cookies at once. |

A device cookie is not a sign-in. Anyone holding the device holds the cookie,
so a device cookie must never admit anyone to a page that a role guards. The
kit cannot enforce that rule, because the cookie's meaning belongs to the app;
[What the author decides](what-the-author-decides.md) returns to it.

An app that replaces an older app written in Python can ask the package to accept the
Python app's cookie once. The package then rewrites the value in the kit's
own format and expires the older cookie, so each device keeps its identity
across the move. The app drops that option, and the old secret, once the older
cookie's lifetime has passed.

## Rate limits where nobody is signed in

A public form, such as one that takes a code, needs a limit on how often it
can be tried. The kit gives the app the visitor's address as Caddy saw it, so
the app can key a limit on it. The kit's guidance is that the address is
never treated as an identity and never logged with what the visitor sent.
Everyone inside an organisation reaches the
server through one shared address, so the guidance is also to key the limit
on the device cookie, or on what is being guessed, as well, and to keep the
limit per address generous enough for a whole site.

The kit's limiter counts attempts per key in fixed windows, in memory, and
holds a bounded number of keys, so a flood of new addresses cannot grow it
without limit. Once it is full, a new address is refused until a window ends,
while addresses already counting keep their own allowance. An IPv6 address
is counted by its /64 network, because one household or phone holds a whole
/64.

## Logs

The kit writes one log line per request, recording the method, the route
pattern that matched, the status and the time taken. It records no address,
no identity, no query string and no raw path, because a path can carry an
identifier.
