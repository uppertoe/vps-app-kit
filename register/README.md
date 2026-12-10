# Finding what already exists

`kitregister` reads a repository's capability manifest and committed evidence.
It searches capabilities and design records, derives their status, and checks
that the manifest agrees with the repository. The [accepted design](../design-docs/decisions/derived-feature-register.md)
sets the meaning of each status. A proposal or decision remains authoritative;
a generated register is not another document to maintain.

An app needs only its own `capabilities.yaml`:

```sh
go run ./cmd/kitregister find -dir /path/to/app shift swaps
```

For Backbar's combined register, `features/sources.yaml` names the participating
repositories. Put each non-self checkout under the directory passed to
`-checkouts`, with the basename in its `repo` field. The catalogue now includes
Circuit, Machine and Label. Other repositories are not searched automatically.

## Freeze the source commits for a run

`pin` writes a new sources file using the existing schema. It resolves all refs,
including self HEAD, to full commit IDs. Without an override it uses the ref
already in the catalogue. An override names exactly one existing component:

```sh
go run ./cmd/kitregister pin \
  -dir . -sources features/sources.yaml -checkouts /path/to/components \
  -ref Machine=origin/main -ref Label=origin/main \
  -out /tmp/backbar-sources.lock.yaml

go run ./cmd/kitregister find \
  -dir . -sources /tmp/backbar-sources.lock.yaml -checkouts /path/to/components \
  engineering dashboard

go run ./cmd/kitregister check \
  -dir . -sources /tmp/backbar-sources.lock.yaml -checkouts /path/to/components
```

The output must not exist, and its parent directory must already exist. The
command creates a complete file with mode 0600 without replacing an existing
file or symlink. A failed source resolution leaves no partial lock. Two writers
competing for one output cannot replace each other's result.

Refs may be HEAD, a full commit object ID, or an unambiguous local branch/tag.
Use `refs/heads/name` or `refs/tags/name` when both exist. Abbreviated object IDs
and revision expressions such as `main~2` are outside this interface; resolve
them explicitly to a full commit before calling pin.

Each supplied checkout must be its repository worktree root. Symlinks to that
root and linked worktrees are supported; an empty subdirectory cannot select
its parent repository. Inherited `GIT_*` settings are ignored, so they cannot
redirect the command to another repository or inject Git configuration.

The command reads local Git objects and parses each manifest with the existing
strict schema. It does not fetch, select a latest release, edit a manifest or
change any Git ref. Locally available Git objects are required; partial/promisor checkouts
are refused because an ordinary Git read there may download missing objects.
Git transports are disabled as well, including on older Git versions.
A shallow checkout can pin objects it holds, but cannot establish complete
release history. If a local branch is stale, its resolved commit will be stale too. Refresh the
checkout through the existing fetch workflow when newer evidence is wanted.
The declared repository name is input metadata, not a source-authenticity check.

Pinning is not the full manifest reconciliation check. Run `check` on the output
to check capability references and report missing or undetected evidence. Pinning
also does not accept a proposal or authorise any implementation or deployment.

## Reproduce the result

Keep the lock beside the run's evidence. The committed catalogue deliberately
uses HEAD for Circuit itself: its own eventual commit ID cannot be written into
that same commit. A run lock freezes that self reference without making the
catalogue stop following its own changes. Updating an external catalogue default
is a separate reviewed change; pin does not perform it implicitly.

A source lock alone does not freeze every input to derived status. Keep the tool
version, source Git objects, release-tag refs, optional GitHub snapshot and any
`-deployed` arguments with the evidence. A new or moved tag can change release
availability even when source commits stay fixed. Replay from those same inputs,
and report changed inputs before claiming identical results. Keep generated
register pages out of Git.

`refresh` retains its existing purpose: it collects pull-request and CI
observations through `gh` into a snapshot. It does not update source pins. Search
and generation continue to use their supplied Git objects and optional snapshot;
they do not invoke pin or refresh automatically.

## Intake remains separate

A search that finds nothing is not proof that a feature is absent. The selected
commits do not include an unmerged proposal unless its branch/ref was explicitly
included. Read relevant existing proposals before writing another one.

This command freezes source inputs only. It does not capture a conversational
request, create an intake receipt, impose a new PR gate or change the charter's
approval rules. A separate bounded intake trial is under consideration.
