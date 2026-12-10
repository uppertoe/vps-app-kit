---
title: A derived feature register
summary: Circuit derives the feature register on demand from capability manifests, decision records, Git and release tags for apps and Backbar components.
status: accepted
date: 2026-12-10
decided-by: The platform's owner
weight: 11
lastmod: 2026-12-10
---

On 10 December 2026 the owner approved a derived feature register. `kitregister` lives beside `kitlint` and `kitcompat` in Circuit. Each repository keeps its own `capabilities.yaml`. People and agents generate the register on demand and keep the output out of Git. A pull request needs a feature impact declaration only when it adds a capability that the manifest has yet to account for. A person reviews findings from an independent agent before anyone acts on them.

## What was wrong with the hand-built register

The closed draft in Machine pull request 455 held 775 rows and a check that every cited path exists. Reading it against the code showed five faults, and the third and fifth explain why it cannot be kept true.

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

A **capability** is something a user or an operator would name when asking whether the platform can do it. A **feature** is a separately decided option within a capability, and it is listed only when it has its own decision or its own test. A **control** is a supporting measure, such as a lint, a CI check or a hardening setting. Controls appear in their own table. Use `kitregister find -controls` to include them in a search. The assurance matrix holds their assurance evidence.

An id is the component's slug, a dot and a lowercase hyphenated name. It never changes and is never reused. A rename keeps the old id in `renamed_from`, and a capability that goes is marked `retired` with a reason and the decision, so that a search still finds the declined idea. The check refuses a manifest that has dropped an id since its base commit.

An accepted capability that nothing builds yet needs no row. Its decision record or proposal already says so, and retrieval searches those records directly. An entry may have no code only when it cites a decision, a proposal or an open pull request.

## The five statuses

Nothing below is written by hand. Each is derived, and each says unknown when the repository cannot show it.

| Status | Derived from | Values |
|---|---|---|
| Decision | the front matter `status` of each decision record or proposal the entry cites | accepted, superseded, a proposal stage, none recorded |
| Implementation | whether the code paths exist at the pinned commit, and the state of any pull request listed | present, partial, absent, in flight, retired |
| Verification | whether the tests exist and whether the tool can see them in the workflow commands | wired in CI, partly wired, exists with wiring undetected, missing, none declared |
| Availability | the first release tag that contains the starting evidence for every code path, or the merges named in `delivered_by`, and the tag that carries the newest change | a tag, unreleased |
| Deployment | a server's version manifest, supplied as `-deployed Component=TAG`, compared with the tag | yes, no, unknown |

Wiring shows that the workflow refers to a test. An independent review checks that the test exercises the capability. The header shows a CI result from the optional snapshot when its commit matches the source. A capability row carries only its verification evidence. Deployment is unknown in a public register, because only a server knows what it runs.

The decision column reads a decision record and never writes one. A superseded record shows at once on every capability that cites it, and no tool edits a record from inferred state.

## The generator

`kitregister generate` writes the register as Markdown. It reads each component at a commit that a sources file pins, using git objects and not the working tree, and it holds no clock. The same pinned Git objects, release tags, snapshot and deployment arguments produce the same output. The page begins with a table of the commits it read, their dates and whether each repository could be read. Use a full checkout with release tags to measure availability. A shallow checkout gives unknown release history. A repository that cannot be read, because it is private or has no checkout, shows every cell as unknown and a line saying why.

`kitregister refresh` uses `gh` to collect pull request and CI state in a JSON snapshot. It reports unavailable observations, and keeps the previous snapshot if every fetch fails. With Git alone, the tool can infer a pull request's merge from a matching commit subject. The register is built on demand, and is not committed, because a committed copy would change with every commit.

## Keeping external source pins current

On 11 December 2026 the owner approved automatic updates of the combined
catalogue's external source pins. Renovate's regex manager reads each external
repository and its full commit SHA from `features/sources.yaml`. Its `git-refs`
datasource follows that repository's remote `HEAD`, the default branch, and
proposes the new digest. Circuit's self reference stays `HEAD`; the per-run lock
resolves it to the actual Circuit commit. A default-branch commit is source
availability, not a release or deployment claim.

The proposed source SHA is validated inside Circuit's ordinary CI test job.
A small preparation script reads the existing sources schema, verifies that
Renovate matches every external row and no self row, and clones their public
Git objects into a temporary directory without checking out or running their
code. The unchanged `kitregister pin` writes a new temporary lock and
`kitregister check` reconciles the pinned manifests. Missing objects, malformed
manifests or reconciliation errors fail the job. Existing warnings remain
visible and keep their existing non-failing meaning. The workflow removes its
temporary checkouts and lock after either result; neither is committed.

Only digest updates in this catalogue opt into Renovate's PR automerge. Renovate
waits for CI itself (`platformAutomerge: false`, `ignoreTests: false`) and rebases
behind main. It does not delegate an early merge to the platform. A failing or
pending check leaves the PR open. The digest datasource has no release date,
so the catalogue rule has no release-age delay. All other dependency policies
remain unchanged. There is no new privileged merge workflow.

This makes source refresh mechanical while preserving reproducible runs.
Retain the lock, Git objects and tag refs, tool version and any external
snapshot when reproducing derived status. A changed tag can still change
availability, even when source pins stay fixed. The preparation script does
not change `pin`'s offline contract or grant the external repositories any
execution authority.

Local fixtures cover a valid advancing manifest, a new reference to missing
code, an invalid manifest schema, unmatched catalogue rows and a failed fetch.
They also compare repeated SHA-only locks. These tests establish the configured
mechanism; a real Renovate-created PR and its successful or refused merge must
be observed separately before claiming the unattended update cycle works.

## Declaring feature impact in a pull request

Most changes need nothing. `kitregister impact` compares the committed trees. When a change introduces a unit under a capability root, add or extend its manifest entry. If the unit is a helper or another part with no capability of its own, record that in `not_capabilities` or write a line such as `Feature impact: none, a shared helper`. A routine change to an existing unit needs no declaration. An optional declaration such as `Feature impact: adds rota.shift-swaps` must name an actual manifest entry, and an `adds` entry must be new.

## Retrieval

`kitregister find WORDS` ranks capabilities, decision records, proposals, design pages and release notes, with a plain BM25 score, and a capability's name and `aka` words weigh three times its summary. Each capability hit prints its five statuses, so an agent checking a proposal reads "present, wired in CI, first released in v0.11.0, deployed unknown" and not a prose claim. The command ends by saying that a search that finds nothing is not proof that nothing exists. It is a command an agent may run and adds nothing to mandatory context. It needs no model, index file or service.

## Reconciliation

`kitregister check` does the mechanical part. It checks that each cited path, test and decision exists, that each decision has a status, and that the manifest keeps its IDs from the base commit. It also reports retired words, duplicate or malformed IDs, and pull requests known to have closed without merging. It warns on a merged pull request still listed, a test whose workflow wiring it cannot see, a test shared by more than four capabilities, two entries that share most of their code or nearly their name, a capability with no test, and a unit under a root that no entry claims.

A periodic review by an independent agent does the rest: whether a summary is true of the code, whether a test exercises the claim, whether two entries are one capability, and whether an entry is obsolete. It is given the entry, its code and its decision, and its findings are listed for a person, never applied.

## One tool for apps and for Backbar

The manifest, generator, retrieval and check are the same for an app and for a Backbar component, and read their evidence from Git. An app needs no sources file, because `kitregister` reads the repository it is run in.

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

The prototype used 26 entries for Circuit and 53 for Machine. They covered the same two components as roughly 500 hand-built rows.

Nineteen faults were injected into the hand-built register's check and into this tool. The old check caught four: a renamed path, a deleted directory, a deleted test and a renamed decision. This tool caught or made visible fifteen, adding a closed pull request (with a snapshot), a merged pull request left listed, a test no workflow runs, an entry deleted without retiring, a retired word, a duplicate, a shared test, an unreadable repository, an unreleased capability and a superseded decision. Four needed a reviewer: a stubbed implementation, a test that asserts nothing, a false description and a description that contradicts a decision. A model reviewer flagged all four, and also flagged four of eight sound entries, so a person must triage its findings.

Ten real proposals were put to a small model with and without the retrieval command, three times each, scored by a fixed rubric of verdict, evidence, release status and deployment. Both arms found that the existing capability exists, 30 of 30 against 29 of 30. The difference was in release status: the arm without the tool stated it correctly 23% of the time, and the arm with it 97%. The arm with the tool used 31% fewer turns. The whole experiment cost under one US dollar. The sample is small and the model the cheapest tier, so it shows that retrieval costs no accuracy and adds the status, not that duplicate proposals fall.
