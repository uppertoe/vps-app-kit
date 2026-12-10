---
title: Remove the team rename aliases in v0.30.0
summary: Complete the announced source and configuration rename while preserving the gateway, lifecycle payload and stored-data contracts.
status: accepted
date: 2026-12-11
decided-by: The published v0.30.0 removal promise, implemented under independent shared-interface review
lastmod: 2026-12-11
---

The v0.29 upgrade guide and the deprecated Go declarations promised removal in
v0.30.0. This change completes that promise under the charter's independent
review requirement for shared interfaces. It does not decide a new migration
policy or change the authority of a team claim.

Remove the deprecated Go names and fields, package `tenancy`, the old `tenancy`
and record `tenant` keys in `app.yaml`, and the `GATEWAY_SENDS_TENANT` fallback.
Also remove the explicitly deprecated `KIT_TENANT_TOKEN` setting and the two
`/_kit/tenant/usage` and `/_kit/tenant/expire` routes. Old configuration is
recognised only to refuse it with a replacement name. An app with no team
settings remains supported; an obsolete setting must not silently turn a team
app into an unscoped app.

Keep the signed `tenant` claim fallback and refusal of conflicting signed claims,
`Remote-Tenant` header stripping, the `X-Backbar-Workspace` mail header, and the
`kit_jobs.tenant` column. The lifecycle form field `tenant` and duplicate JSON
`tenant` response field were not marked for removal, so they remain on the
canonical team routes. `Manifest.Resolve` and `Manifest.Deprecated` were not
marked for removal either. There is no stored-data migration.

Retire `circuit.team-rename-aliases` with this decision and a reason. Keep its ID
searchable; do not reuse it for the canonical team API. Release checks cover
canonical consumers, old configuration refusals, the preserved wire/storage
contracts and the complete native test suite. A deployment still needs its own
inventory of coordinator routes and settings before adopting the release.
