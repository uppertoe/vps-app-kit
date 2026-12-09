---
title: A derived feature register
summary: A proposal for a feature register that no one maintains by hand, because a tool in Circuit derives it from small capability manifests, decision records, git and release tags, for an app and for Backbar's own components alike.
status: proposed
date: 2026-12-10
decided-by: ""
weight: 11
lastmod: 2026-12-10
---

This note proposes replacing the hand-built feature register in Machine's draft pull request 455 with a derived one. The tool that derives it, `kitregister`, is in this pull request beside `kitlint` and `kitcompat`, so an app made from the app template can keep its own register in the way that Backbar's components keep theirs. Nothing here has been accepted.

## What was wrong with the hand-built register

The draft register holds 775 rows and a check that every cited path exists. Reading it against the code showed five faults, and the third and fifth explain why it cannot be kept true.

- **Duplication.** About one row in four shares its whole set of code paths with another row, and the Circuit table lists the job queue twice, mail twice and one SQLite file per team twice. A further 196 citations point at release notes and 138 at decision records, which restates what those records already hold.
- **Wrong granularity.** Some rows are capabilities, some are a single pull request ("settings batch") and some are a lint, so what a user can do is mixed with the controls that keep it safe.
- **Unsupported claims.** A row is "built" when it cites a path containing the letters "test", so one shared Molecule file is the test for 33 rows and a documentation page can count as code. Nothing says whether a workflow runs the test.
- **No release or deployment.** "Built" cannot be told from "released".
- **Status written by hand.** Eleven of the 64 "in progress" rows cited a pull request that had merged within hours, and the check could not see it, because a merged pull request still exists.

## The manifest

Each repository keeps one `capabilities.yaml` at its root. It names what the repository can do, once, beside the code, and it holds no status. Any field that is not in the schema, including `status`, is refused when the file is read.

```yaml
schema: 1
component: Rota
slug: rota
roots: ["internal/*"]        # where capabilities live; a unit under a root that no entry claims is listed
capabilities:
  - id: rota.shift-swaps
    name: Shift swaps
    kind: capability         # capability, feature or control
    summary: A person can offer a shift and a colleague can take it.
    aka: [trade a shift]     # words a searcher might use instead
    code: [internal/swap]
    tests: [internal/swap/swap_test.go]
    decision: [design-docs/decisions/shift-swaps.md]
    prs: []                  # only work still in flight
    delivered_by: []         # optional: the pull request that shipped it
    parent: ""
```

A **capability** is something a user or an operator would name when asking whether the platform can do it. A **feature** is a separately decided option within a capability, and it is listed only when it has its own decision or its own test. A **control** is a supporting measure, such as a lint, a CI check or a hardening setting. Controls appear in a separate table, are left out of searches by default, and are evidenced in the assurance matrix, not here.

An id is the component's slug, a dot and a lowercase hyphenated name. It never changes and is never reused. A rename keeps the old id in `renamed_from`, and a capability that goes is marked `retired` with a reason and the decision, so that a search still finds the declined idea. The check refuses a manifest that has dropped an id since its base commit.

An accepted capability that nothing builds yet needs no row. Its decision record or proposal already says so, and retrieval searches those records directly. An entry may have no code only when it cites a decision, a proposal or an open pull request.

## The five statuses

Nothing below is written by hand. Each is derived, and each says unknown when the repository cannot show it.

| Status | Derived from | Values |
|---|---|---|
| Decision | the front matter `status` of each decision record or proposal the entry cites | accepted, superseded, a proposal stage, none recorded |
| Implementation | whether the code paths exist at the pinned commit, and the state of any pull request listed | present, partial, absent, in flight, retired |
| Verification | whether the tests exist and whether a workflow runs them | wired in CI, partly wired, exists but not in CI, missing, none declared |
| Availability | the first release tag that contains the code, or the one that contains the merge of `delivered_by`; and the tag that carries the newest change | a tag, unreleased |
| Deployment | a server's version manifest, supplied as `-deployed Component=TAG`, compared with the tag | yes, no, unknown |

Verification never says "passing". Code existing and a test being run are not proof that the capability works, and a test that asserts nothing passes both. The last CI result on the main branch is held in the optional snapshot, for the header, and is not used to colour a row. Deployment is unknown in a public register, because only a server knows what it runs.

The decision column reads a decision record and never writes one. A superseded record shows at once on every capability that cites it, and no tool edits a record from inferred state.

## The generator

`kitregister generate` writes the register as Markdown. It reads each component at a commit that a sources file pins, using git objects and not the working tree, and it holds no clock. The same pins, manifests and snapshot give the same bytes, and the page begins with a table of the commits it read, their dates and whether each repository could be read. A repository that cannot be read, because it is private or has no checkout, shows every cell as unknown and a line saying why.

Git alone cannot give the state of a pull request that has not merged, or a CI result. `kitregister refresh` writes both to a JSON snapshot using `gh`, and the generator reads it if it is given. Without it, a pull request is known only if its merge appears in a commit subject, and the rest are unknown. The register is built on demand, and is not committed, because a committed copy would change with every commit.

## Declaring feature impact in a pull request

Most changes need nothing. `kitregister impact` reads the diff, and it asks for a declaration in only one case: the change adds a unit under a capability root, and neither the manifest nor the pull request body says what it is. The body then needs a line such as `Feature impact: adds rota.shift-swaps`, or `Feature impact: none` with a reason. A routine fix to existing code touches entries and prints their ids, and does not fail. The declaration is checked against the manifest, so naming an id that does not exist, or adding one that already does, fails.

## Retrieval

`kitregister find WORDS` ranks capabilities, decision records, proposals, design pages and release notes, with a plain BM25 score, and a capability's name and `aka` words weigh three times its summary. Each capability hit prints its five statuses, so an agent checking a proposal reads "present, wired in CI, first released in v0.11.0, deployed unknown" and not a prose claim. The command ends by saying that a search that finds nothing is not proof that nothing exists. It is a command an agent may run and adds nothing to mandatory context. It needs no model, index file or service.

## Reconciliation

`kitregister check` does the mechanical part. It errors on a missing path, test, decision or proposal, on code that has gone with no open pull request to supply it, on a closed pull request still listed (with a snapshot), on a decision with no status, on a duplicate or malformed id, on an id removed since the base, and on a retired word in a name or summary. It warns on a merged pull request still listed, a test no workflow runs, a test shared by more than four capabilities, two entries that share most of their code or nearly their name, a capability with no test, and a unit under a root that no entry claims.

A periodic review by an independent agent does the rest: whether a summary is true of the code, whether a test exercises the claim, whether two entries are one capability, and whether an entry is obsolete. It is given the entry, its code and its decision, and its findings are listed for a person, never applied.

## One tool for apps and for Backbar

The manifest, generator, retrieval and check are the same for an app and for a Backbar component, and they depend on nothing but git. An app needs no sources file, because `kitregister` reads the repository it is run in.

A few parts only make sense for Backbar, and are therefore optional settings in the manifest and not defaults.

- **Several pinned repositories.** The sources file and `-checkouts` serve a group of components. An app has one repository.
- **Retired words and the assurance matrix.** `retired_terms` and `assurance_map` name Machine's files, and an app without them skips those checks.
- **Release notes.** `note_dirs` names Machine's `upgrading.d`, and an app lists none.
- **Deployment.** A version manifest is written by a Machine server, so an app's deployment column is unknown unless it supplies a tag.
- **CI wiring.** The reusable app workflow runs `go test`, so an app that calls it has its Go tests counted as wired. Another CI system would need its own rule.
- **Proposals.** Backbar's enhancement proposals live in Machine. The register reads their front matter and does not duplicate them.

## What to drop from the hand-built register

Drop the table of 775 rows, with its seven states, the `owner-decision` evidence form and the Markdown table scanner. Drop the rows for accepted, proposed, idea and declined items, because a decision record or proposal is already their source, and every row that is a lint or a single change. Drop the release notes and decision records cited as evidence. Keep the discrepancy list in the pull request as a list of corrections to the notes, and keep the CI check, applied to a manifest of about 80 entries.

## What the prototype measured

The prototype holds a manifest for Circuit of 26 entries, and a staged manifest for Machine of 53, which should move to Machine's root once the schema is accepted. They replace roughly 500 hand-built rows for the same two components.

Nineteen faults were injected into the hand-built register's check and into this tool. The old check caught four: a renamed path, a deleted directory, a deleted test and a renamed decision. This tool caught or made visible fifteen, adding a closed pull request (with a snapshot), a merged pull request left listed, a test no workflow runs, an entry deleted without retiring, a retired word, a duplicate, a shared test, an unreadable repository, an unreleased capability and a superseded decision. Four needed a reviewer: a stubbed implementation, a test that asserts nothing, a false description and a description that contradicts a decision. A model reviewer flagged all four, and also flagged four of eight sound entries, so a person must triage its findings.

Ten real proposals were put to a small model with and without the retrieval command, three times each, scored by a fixed rubric of verdict, evidence, release status and deployment. Both arms found that the existing capability exists, 30 of 30 against 29 of 30. The difference was in release status: the arm without the tool stated it correctly 23% of the time, and the arm with it 97%. The arm with the tool used 31% fewer turns. The whole experiment cost under one US dollar. The sample is small and the model the cheapest tier, so it shows that retrieval costs no accuracy and adds the status, not that duplicate proposals fall.

## Decisions needed

1. Whether the register is derived and built on demand, as proposed, and not committed.
2. Whether Circuit is the tool's home, with each component's manifest in its own repository.
3. Whether `Feature impact:` in a pull request body is acceptable, and only for a new unit.
4. Whether a periodic reviewer's findings should be listed for a person, as proposed.
