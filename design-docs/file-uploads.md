---
title: File uploads
summary: A design note for photos and other files attached to a record, which the kit does not yet support, covering where the files are kept, the limits on size and type, the backup, who may reach them, and the content security policy.
weight: 8
lastmod: 2026-12-07
---

The kit has no way for an app to accept a file, such as a photo of a damaged
boat attached to a damage report. This note sets out how the kit would
support one, so that building it can be decided on its merits. Nothing here
is built, and building it is a separate decision for the owner.

The design treats a file as part of the record it is attached to. Each
section below follows from that.

## Where the files are kept

The files would be kept in the app's own data volume, in a folder beside the
database, and never in the image, in a folder Caddy serves, or with an
outside storage service. Each file would be saved under a random name that the
app chooses. The name the person's device gave the file would be kept only as text in
the database, because a name from the request can carry a path or characters
that a file system treats specially.

A table in the database would list the files, one row for each, with the record
it belongs to, its stored name, its type, its size and a hash of its
contents. The app would declare that table under `records` as a child of the
record's table, such as `photos` with `child_of: faults`. The kit would then
decide who may reach a file exactly as it decides who may reach the record,
and the access matrix and the mutation run would test it as they test any
child table.

## Limits on size and type

The router limits every request body to 64 KiB by default, a webhook's
excepted, and the limit applies to the whole app. An upload route would take
a limit of its own from `app.yaml`, such as
a few megabytes for a photo, and the kit would stop reading the request once
the body passes it. The app would also declare a total for all its files, so
that one app cannot fill the server's disk.

The kit would decide a file's type from its first bytes, never from its
name or the type the browser sends, and accept only the types the app declares,
such as JPEG, PNG and PDF. The kit would refuse SVG, because an SVG file can carry
script, and HTML for the same reason. The kit would decode each photo and
save it again, which removes the location and the other details a camera
writes into the file, and would refuse a photo that does not decode.

## The backup

The server's backup copies the database's snapshot folder, not the live
database. Files therefore need a place in the backup of their own, and the
copy must agree with the snapshot: a row in the snapshot must never name a
file the backup lacks. The kit would save each file and flush it to disk
before it adds the row that names it, and delete a file only after its row
has gone. The backup would copy the snapshot first and the files second, so
that every row in the snapshot finds its file. A file without a row, left by
a failure between the two steps, would be removed by a periodic sweep.

Photos are much larger than rows, so the total from `app.yaml` would also be
checked against the server's backup budget before an app is deployed.

## Who may reach a file

Only the app's own handler would serve a file, after a check of the file's row,
which also checks the record the file belongs to. A file that does not exist
and a file the reader may not reach would give the same answer, as for any record.
Every response would carry `X-Content-Type-Options: nosniff` and a private cache
header. A photo would be shown in the page, and any other type, such as a PDF,
would be sent as a download, so that the browser never opens it as a page of the
app's site.

The person who uploads a file would be the person signed in, as for any
record. Deleting a record would delete its files, through the database's cascade and the
order described under the backup.

## The content security policy

The policy already allows images from the app's own site (`img-src 'self'`),
so a photo served by the handler needs no change to it. The upload itself would be
an ordinary form with `enctype="multipart/form-data"`, which the policy's
`form-action 'self'` already allows, and it would work with htmx and without
script. A preview of a photo before it is sent would need `blob:` in
`img-src`, so the first version would show the photo only once it is saved.
PDFs would not be shown in a frame, so `frame-src` would stay closed.

## What stays with the author

Whether the app accepts files at all, which types, and how large, are the
author's to decide and to record in `app.yaml`. A photo of a person is
personal information, so an app that accepts photos holds personal
information at least, and its data class and privacy page say so.
