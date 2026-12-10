---
title: Record the original request and search evidence in a draft proposal
status: draft
---

## Original request

~~~text
Add kitregister intake to preserve request text and its hash, search existing capabilities and proposals with derived release status, and write an unapproved draft. Require PRs declaring Feature impact to link the preserved request and search evidence; leave PRs without that declaration unaffected.
~~~

## Intake search

```json
{
  "schema": "kitregister.intake/1",
  "request_sha256": "0b95c877c77cdda54b3481a7dcffaf5584c235339189a92d4c53df54742489aa",
  "sources": [
    {
      "name": "Circuit",
      "repository": "vps-app-kit",
      "commit": "49a45bdf359b1affbb56db7f6c761a0a0b84ae61"
    },
    {
      "name": "Machine",
      "repository": "vps-base-template",
      "commit": "b4e848fad3c1d25bc03d05ee8732f36820010feb"
    },
    {
      "name": "Label",
      "repository": "vps-site-brands",
      "commit": "e5687fc00b7a02f9a2ec5df58725333ef58aed71"
    }
  ],
  "limit": 6,
  "include_controls": false,
  "hits": [
    {
      "kind": "capability",
      "id": "circuit.feature-register",
      "title": "Derived feature register",
      "source": "vps-app-kit:capabilities.yaml",
      "decision": "accepted",
      "implementation": "present",
      "first_release": "v0.30.0",
      "latest_change": "v0.30.0",
      "deployed": "unknown"
    },
    {
      "kind": "decision",
      "id": "design-docs/decisions/derived-feature-register.md",
      "title": "A derived feature register",
      "source": "vps-app-kit:design-docs/decisions/derived-feature-register.md",
      "decision": "accepted",
      "first_release": "unknown",
      "latest_change": "unknown"
    },
    {
      "kind": "decision",
      "id": "design-docs/decisions/simplification-pass.md",
      "title": "Cut complexity and attack surface before release, without losing a feature",
      "source": "vps-base-template:design-docs/decisions/simplification-pass.md",
      "decision": "accepted",
      "first_release": "unknown",
      "latest_change": "unknown"
    },
    {
      "kind": "release note",
      "id": "upgrading.d/2026-12-08-a-declared-link-between-two-apps.md",
      "title": "2026-12-08 — A declared link between two apps",
      "source": "vps-base-template:upgrading.d/2026-12-08-a-declared-link-between-two-apps.md",
      "first_release": "unknown",
      "latest_change": "unknown"
    },
    {
      "kind": "capability",
      "id": "machine.per-app-isolation",
      "title": "Per-app user ids and private links",
      "source": "vps-base-template:capabilities.yaml",
      "decision": "none recorded",
      "implementation": "present",
      "first_release": "v2026.12.07.23",
      "latest_change": "v2026.12.09.13",
      "deployed": "unknown"
    },
    {
      "kind": "release note",
      "id": "upgrading.d/2026-12-08-a-declaration-refusal-names-the-circuit-release-it-needs.md",
      "title": "2026-12-08 — A declaration refusal names the Circuit release it needs",
      "source": "vps-base-template:upgrading.d/2026-12-08-a-declaration-refusal-names-the-circuit-release-it-needs.md",
      "first_release": "unknown",
      "latest_change": "unknown"
    }
  ],
  "problems": []
}
```

Search SHA-256: `74e4104207ee5d719ba59330b26a3fc5c8eb7f02191e23d564f4a4a0f4bde913`

Results cover the listed local revisions and available observations. Unsearched drafts and unpublished work are unknown. An empty result does not establish absence.

This draft records a delegated implementation request. The [derived register decision](../decisions/derived-feature-register.md) remains the authority for capability and release status.
