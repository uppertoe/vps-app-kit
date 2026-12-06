# Security

Please report a vulnerability through GitHub's private reporting on this
repository (Security, then Report a vulnerability), not in a public issue.

The kit is the shared security layer for every app made from
[vps-app-template](https://github.com/uppertoe/vps-app-template), so a report
is treated as urgent. A release that changes a security default says so in its
notes, under the heading "Security defaults".

## Records within a page

The `ownership` package enforces what an app declares under `records` in
`app.yaml`, and nothing it has not declared. Its guarantees are these:

- A store function that takes a `Grant` or a `Scope` cannot be called without
  a check, because the handler has neither until it checks.
- The person comes only from the gateway's identity. A break-glass card and a
  request admitted by a network never pass `private` or `managed`.
- A record that is absent and a record that belongs to someone else give the
  same error from the same single query.
- The `ownership_mutate` build tag, which switches checks off for the
  mutation run, stops any program built with it from starting outside
  `go test`.

A report that any of these can be broken is treated as a vulnerability. The
author decides which tables to declare and what each rule says, and the kit
only warns about an undeclared table that looks as though it holds people's
records.
