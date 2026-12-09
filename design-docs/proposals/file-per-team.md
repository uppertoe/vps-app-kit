---
title: One SQLite file per team
summary: A design note for keeping each team's records in a file of its own, handed to the app only through the team that Circuit verified, so that a read across teams cannot be written and not merely is checked.
weight: 10
lastmod: 2026-12-09
---

Machine's decision of 8 December 2026, [team storage](https://github.com/uppertoe/vps-base-template/blob/main/design-docs/decisions/team-storage.md), keeps each team's records in one SQLite file and the organisation's records in the app's main database. The owner added on 9 December that a read across teams must be impossible in Circuit and not merely checked. This note sets out how Circuit would build that. Nothing here is built, and the code waits for the coordinator's review of this note.

The reason is the pilot, and the pilot's cause was different from the one first assumed, so the note starts from what the code shows. Every query in the Requests pilot's store (`internal/store/requests.go`) goes through an ownership `Grant` or `Scope`, so the author did not forget a check. The cause is that its `app.yaml` declared no teams (item 10 of its BUILD-REPORT records the teams declarations as "not built"), while the server's gateway signed team claims for the app. With no teams declared, `managed:admin` covered every team's requests, comments and internal notes alike. A separate change, [#122](https://github.com/uppertoe/vps-app-kit/pull/122), now makes `ownership.New` refuse to start an app that declares no teams when the server says its gateway sends team claims. The server says so with `GATEWAY_SENDS_TEAM=true`, the name Machine now sets; Circuit reads that name, and the older `GATEWAY_SENDS_TENANT` until v0.30.0. Because the router is built before `ownership.New` runs, the router's own refusal comes with the first gated request.

That change closes the pilot's actual hole, and this note must not reopen it by another door. If the author of a team app could leave a table out of the team files, the leak would recur in `app.db`, so the design below makes team storage the default and the exception the thing that must be argued for and checked at start-up. Given that, a file per team still earns its place: a handler holds a handle to one file, so a query has nowhere else to look.

The boundary is the one in the README's security section. Circuit stops an honest but mistaken author, and Machine contains a hostile one. This design makes the mistake unwritable, and it does not stop an author who opens another file by its path. The last section says what remains for Machine.

## The layout

Each app already has one data directory, and the main database is a file in it. The team files sit beside the main database, one directory for each team.

```
<data>/app.db                        the main database: the app's records, kit_jobs, kit_migrations
<data>/teams/<team>/team.db          one team's records
<data>/teams/<team>/team.db-wal      beside it, as SQLite makes them
```

The directory name is the team identifier after `gateway.ValidTeam`, which already allows only lower-case letters, digits, underscore and hyphen, at most 64 characters, starting with a letter. No team identifier can name a parent directory, a hidden file or a path separator. A directory, and not just a file, leaves room for the file uploads note to put a team's attachments beside its records without another design.

In an app that declares teams, every table under `records` lives in each team's file. There is nothing to write for that. A table that the whole organisation shares, such as a list of categories, must say so and give a reason, which the generated records page prints beside it.

```yaml
records:
  - table: requests          # no scope: it lives in each team's file
  - table: categories
    scope: app               # the organisation's, in the main database
    reason: The categories are the same list for every team
    read: public
    change: role:admin
```

A table of `scope: team` has no `team:` column. The column is what the current design uses to separate teams, and the file now does that. The `baseline` feature, rows with a NULL team that every team reads, becomes an ordinary `scope: app` table with `read: public`. A join between a team table and an app table is not possible in one statement, and the app does it in two.

A table of `scope: app` is shared by every team, so its rules must not key a record on the person. `private`, `managed:` and `on_behalf:` identify the person by address alone, which is the same address in every team, whereas Interlock keys a person on (team, `sub`), so the manifest refuses those three modes on an app table. Only `public` and `role:<name>` are admitted, and `change: role:X` on an app table lets the holder of X in any one team change what every team sees, which is what an app table is, and the reason the declaration needs a written `reason:`.

### Where a table lives is checked, not trusted

The location of a table follows from the migration directory: a table created by a migration in `migrations/team/` is in the team files, and one created in `migrations/` is in `app.db`. The manifest says only the exception, `scope: app` with its `reason:`, so the directory and the manifest are the only two places the fact appears and the start-up check compares them. At start-up, after the migrations, the kit reads the schema of `app.db` and refuses to start when any of these holds.

- A table in `app.db` that is not a kit table (the kit's tables begin `kit_`) and is not declared `scope: app`.
- A column named like a team column in any `scope: app` table, so that rows of one team cannot be put in the shared database under a team label.
- A declared team table that is found in `app.db`, or a `scope: app` table found in a team file.

This is a runtime check and not only kitlint, since the pilot's author did not read lints. The kit reads a team file's schema from a scratch file that it migrates at start-up. An app that declares teams and has an undeclared table in `app.db` therefore cannot start, and the message names the table and the two ways out: move it to `migrations/team/`, or declare it `scope: app` with a reason.

The ownership package keeps its rules inside one team: `private`, `managed:`, `role:` and `public` still decide which of the team's people may read or change a record. It loses only the team condition, so the table of what is checked becomes shorter and the access matrix is unchanged.

## How a handler gets its own team's handle

The new package is `teamstore`. It has no function that takes a team identifier, and the team always comes from the context.

```go
// A request or a job holds the team that the router or the job queue verified.
err := s.teams.Tx(ctx, func(tx *sql.Tx) error { ... })
err := s.teams.Read(ctx, func(db teamstore.Reader) error { ... })
```

`Tx` and `Read` take a context and a function. They read the team from package `verified`, which is under `internal` and which the router and the job queue alone write, open or reuse that team's file, and run the function against it. The function receives a transaction or a read handle and never the `*sql.DB`, so the app cannot keep the handle past the call, and the idle closer can never close a file under a query. Where `ownership` takes a team from `verified.Team(ctx)` today, `teamstore` takes it from the same place, so there is one source of the team and one way to read it.

Three properties make a cross-team handle unobtainable, and the first two are in the types.

1. No exported function, method or field of `teamstore` accepts a team identifier. The package has no `Open(team)`, and its `Store` has no map the app can index.
2. A context that carries no verified team gets `ErrNoTeam`. A background context, a context built with `gateway.WithIdentity` and a context from a request that named no team all fail the same way. The app cannot build a context with a verified team, for the reason `verified` already gives.
3. A team file opens with a meta table, `kit_team`, that records the team and the schema's identity. Opening a file whose meta table names another team is an error. A file copied into the wrong directory by a restore or by hand therefore cannot be served as someone else's.

Only Interlock's signed claim sets the team. There is no switcher in the app, no `?team=` parameter and no header that an app or a page can set, and the router reads the team from the assertion and from nowhere else. A person who belongs to two teams is in one of them for each request, as the claim says, and the roles that person holds are the roles the claim carries for that team; Circuit reads roles from the claim alone. A person who belongs to more than one team chooses between them on Interlock's `/team?app=` page, and the app may link to that page and to nothing else for the purpose. Interlock requires two things of the app in return: it ends its own session when the team changes, and it keys any account it keeps on the pair (team, `sub`), never on `sub` alone. The kit's session handling does the first, and the second is the author's rule for any app-level account table, which kitlint cannot see and the design therefore states.

A form opened under one team must not be accepted under another, as can happen when a person holds two tabs and Interlock's claim changes between them. In an app that declares teams the kit's form helper writes the team into each form as a hidden field (`kit_team`), and into the headers of htmx requests (`X-Kit-Team`). The router refuses every write, whatever its method, that carries no such field or header, and every write whose value differs from the verified team, with a 409 and a plain page that asks the person to reload. A hand-written form or a `fetch` that omits the field is refused as a missing binding, and so cannot bypass it. The field holds only the team's name, since what the router checks is equality with the claim, and a forged field can match nothing but the person's own team. The refusal is on the router, so an app has nothing to remember. A webhook route, which names no person, is outside it, as it is outside the signed-identity checks.

The main database stays an ordinary `*sql.DB` that the app opens through `sqlitex` as it does now. A request handler that needs both holds both, and its team handle is still its own team's. The kit takes the team directory from its own setting and never from the app, and the app is never given the path to `teams/`.

The team's handle is opened with `ATTACH` unavailable: the connection runs through a driver wrapper that refuses `ATTACH`, `VACUUM INTO` and `load_extension`. A statement that tried to open a second team's file through the first would fail at run time, and kitlint also refuses the words (see "How kitlint backs it up").

## Creating a team's file

Interlock is the only authority on which teams exist, and Circuit learns of a team only through the assertion that Interlock signed. Only one code path creates a file, and it is the router's: when the router has verified the assertion and the request carries a valid team, it asks the store to open that team's file with creation allowed. App code has no way to ask for creation. A job opens its team's file with creation refused, so a job that outlives its team fails permanently with a plain error and never recreates the file.

A team file is created with mode 0600 in a directory of mode 0700, its meta table is written, and its migrations run (below) before the first request uses it. Creation runs once at a time for each team, through the same single-flight lock as opening.

Creation needs a signed claim and is held to a cap: the store refuses to create more than `KIT_TEAM_MAX` files, which defaults to 1,000, and logs the refusal. A team that has been deleted must not come back on a later claim, so deletion leaves a tombstone: `expire` writes a row to the kit's table `kit_team_tombstone` in `app.db` before it removes the directory, and the store refuses to create or open a tombstoned team, answering its requests with a plain refusal. The tombstone is cleared only by the coordinator, through a third lifecycle path, `/_kit/team/clear`, on the same internal listener and with the same token. An administrator who wants a team back therefore asks the coordinator, and a claim that Interlock should no longer sign cannot quietly recreate the team's file.

## Migrations for each file

The app has two migration directories, `migrations/` for the main database as now, and `migrations/team/` for the team files. Both use `sqlitex.Migrate`, so each file has its own `kit_migrations` table and a migration that has run and then changed is refused as it is today.

A team file migrates when it is opened, and every existing file migrates once at start-up before the app reports ready. The sweep opens the files with a small bounded concurrency of four, and the readiness probe stays unready until it ends, so a deploy does not send traffic to an instance that has half its files migrated. At 50 files of a few megabytes this takes seconds. At a much larger count the sweep would need a time limit, and the note records that as a reason to revisit the design at a few hundred teams, not at 50.

When one team's migration fails, the migration runs in a transaction, so the file stays at its earlier version, and the store marks only that team as broken, logs the migration's name and the error, and answers that team's requests with a plain 503 page. Every other team keeps working. The store retries the broken team's migration on the next open, with a back-off of one minute, so a fix that ships later heals it without a restart. The count of broken teams is a counter that the readiness detail and the noticeboard report. A failed sweep does not fail the deploy by itself: the deploy gate asks `kitcompat` for the previous release's tests against the new migrations, as now, and the new `kitcompat` arm (see "How kitlint backs it up") covers a fixture team file.

During a deploy the previous and the new release share the files, as they share the main database today. The existing rule applies unchanged: a migration that the previous release cannot read is declared `migration: incompatible`, and the deploy stops the old release first.

## Identifiers that survive a move

An integer key counts from one in every file, so two teams hold record 7 and a record's key means different things in different files. Team tables therefore use a global identifier. The kit generates it, as 26 characters of time-ordered, random text in the form of a ULID, with `teamstore.NewID()`. It is `TEXT PRIMARY KEY`, and a record's key means the same thing in every file, in an export and in a report.

kitlint warns on `INTEGER PRIMARY KEY` and `AUTOINCREMENT` in a team migration. A foreign key inside a team file refers to another record in the same file by its global identifier, as before, and foreign keys stay on. A reference from a team record to an app record, such as a record's category, is a plain identifier and not a foreign key, because SQLite cannot enforce a key across files. That is a weaker guarantee than today's, and the record on the app side is read in a second query that treats a missing row as the author's case to handle.

## Idle close and the cap on open handles

The store keeps a least-recently-used table of open handles. A handle that no request or job has used for five minutes is closed, which checkpoints and removes its WAL. The store holds at most `KIT_TEAM_OPEN_MAX` handles, which defaults to 16. A request for a seventeenth team closes the least recently used handle that no one is using. If every handle is in use the request waits up to two seconds, then answers 503. A lease count, held for the length of each `Tx` or `Read`, is what makes a handle in use unclosable.

Jobs hold at most half of the open handles, eight at the default, and a request's handle may use any that remain, so that a sweep of every team's job cannot take every handle and make requests wait. A job that cannot get a handle waits and is not failed.

Opening is single-flight for each team, so a burst of requests for a team that is not open opens it once.

Each open handle uses a small page cache and no memory map: `cache_size` of 256 KiB and `mmap_size` of 0, and `journal_size_limit` of 4 MiB so a WAL does not stay large. Counters from `sqlitex` are registered when a handle opens and removed when it closes, which `sqlitex` does not do now and will need.

## What it costs at 50 teams on a 512 MB box

I measured the handles on a development machine (arm64, `sqlitex.Open`, 50 files of 2,000 rows each, one scan on each), and the figures below are measurements and not guesses. The server's resident memory on the real box is not measured and should be checked in the first pull request.

| Open handles | Go-reported memory above one handle | File descriptors |
|---|---|---|
| 1 | 12.6 MiB total, the program's own base | 3 |
| 16 | about 5 MiB more | 48 |
| 50 | about 5 MiB more | 150 |

Each open file costs exactly three descriptors, the database, its WAL and its shared-memory file. The memory cost per handle measured below 0.6 MiB, so I budget 1 MiB a handle to leave room for the schema's prepared statements and a larger cache. At the default cap of 16 open handles, the cost is about 16 MiB and 48 descriptors. If all 50 were held open, it would be about 50 MiB and 150 descriptors, which fits a 512 MB box beside Caddy and the other containers and which the cap prevents anyway. The descriptor figure is the one that needs attention: a container's default open-file limit may be 1,024, and 150 is comfortably inside it, while 1,000 open teams at 3 each would not be. Machine's decision already raises the limit in compose, and the cap makes the raise a precaution and not a requirement.

On disk, a team that holds nothing yet costs one 4 KiB page for each table and index, plus a WAL of up to 4 MiB while it is open. Fifty open teams could therefore hold up to 200 MiB of WAL in the worst case, which is the reason for `journal_size_limit` and for the cap; the typical figure is a few hundred KiB.

## Backup

Machine's backup already finds every file, and no change is needed there. `sqlite-snapshot.py` in the backup role walks each path named in a service's `BACKUP_PATHS`, recognises a SQLite database by its 16-byte file header and not by its name, copies each with SQLite's online backup, and puts the staged copy in the snapshot in place of the live file. A `team.db` under `<data>/teams/` is found by the same walk as `app.db`, provided the app's `BACKUP_PATHS` names the data directory and not the one file. The first code pull request should add an integration test to Machine's `backup/tests/integration` with fifty team files in one volume, and `check-server-files.sh` should warn if an app that declares teams names only `app.db`.

A backup is consistent for each file and not across files, since each file is copied by its own online backup at its own moment. That is acceptable because no key crosses a file: a team record refers to an app record by a plain identifier read in a second query, and `app.db` holds no team's records. The one thing that spans files is the tombstone table, and the start-up sweep deletes the directory of any tombstoned team that a restore has brought back. Four consequences are worth stating. The backup takes longer in proportion to the number of files. The staging directory holds a second copy of every file for the length of the run, so it needs the data's size in free disk, which at this scale is small. A restore returns the whole directory, so a restore can bring back a team that Interlock has since deleted, and the app should treat Interlock's list of teams as the authority after a restore. And deleting a team's file does not reach snapshots already taken, which hold it until their retention ends; the privacy policies that promise deletion must say that, as the fellows policy already does for its retention.

## Deleting a team

The coordinator's lifecycle handler on the internal listener keeps its two paths, `/_kit/team/usage` and `/_kit/team/expire`, and its token. It is the one place that takes a team identifier as a parameter, and it is in package `teams`, which authenticates the coordinator and which an app cannot call with a team of its choice, because the functions are unexported.

`expire` writes the tombstone, closes the team's handle after waiting for its leases, cancels the team's running jobs through the existing `jobs.CancelTeam`, deletes the team's jobs from `kit_jobs`, removes the `teams/<team>/` directory, and runs the hooks registered with `OnExpire` for stores outside the file. It is idempotent: a second call for the same team finds the tombstone and no directory, and reports zero. It replaces the row-by-row deletion in `ownership.Expire`, which also removes the foreign-key check `ErrChildElsewhere`, because a child of a team's record can no longer be anywhere else. `usage` opens the file read-only and counts the tables.

The job queue stays in the main database, since its workers cross teams by nature, and it holds a team identifier and an app-chosen payload for each job. An author who writes a team's personal data into a payload keeps that data after the team's file has gone, which is why `expire` deletes the jobs and why the README should say to put a record's identifier in a payload and not the record.

## Jobs and `EnqueueEachTeam`

A job queued for a team carries the verified team, as now, and its handler runs with that team verified and with no person. The handler opens its team's file with `Tx` or `Read` exactly as a request does, with creation refused. A job for a team whose file is gone ends as a permanent failure.

`EnqueueEachTeam` changes in one respect. It finds teams by listing the directories under `teams/`, and no longer by `SELECT DISTINCT` across the declared tables. It opens no team's file to do so, and it still refuses a context that carries a verified team with `ErrTeamContext`, so a request or a job of one team cannot start work in every other. A team with a file but no records now gets a job, where today a team with no rows gets none. That is the right behaviour, because the team exists, and it is noted for the changelog.

The `Unrestricted` reach across teams, with `ScopeIn`, `GrantIn` and `CreateForTeam`, is no longer needed for team tables and is removed with the team column. `Unrestricted` remains for crossing people within one team, and for `scope: app` tables.

Work that concerns every team, such as a weekly email to each team, runs as one job for each team, and each job's results stay in that team's own file. The one thing that reaches `app.db` is a set of counts that the kit defines and writes itself, the number of rows in each table of each team and the size of its file, in `kit_team_stats`, so that a coordinator or an administrator can see how large each team is. An author cannot add to it. A figure about the content of every team, such as a total of open requests, is therefore not offered, because a table of per-team results in the shared database is the cross-team read in another form. If an organisation needs such a figure, that is a decision to take for that app on its merits, outside this design.

## The export and the report

The pilot's report and export did not leak through a missing check. They ran through ownership scopes like every other query, and `managed:admin` covered every team because the app declared none. Under this design a report that reads `requests` returns the requests in the handler's team file, and nothing else exists for it to read, whatever role the person holds.

An export of a team's records is a streamed `Read` in the request: the handler writes rows to the response as it reads them from the team's file, and no file is written for download. A report across teams is not offered, for the reason given under jobs. The `testkit` gains a check that is structural and no longer a matter of mutation: it creates two real team files in a temporary directory, puts a record in each, and asserts that every route, called as team A, never returns team B's record. `kitmutate`'s team arm, which switched off the team condition, has nothing left to switch off and is replaced by running that check with a deliberately mis-scoped store. A second testkit case is the pilot's own, which #122 covers: an app whose manifest declares no teams, run with a team gateway, must refuse to start.

## How kitlint backs it up

kitlint is the backstop for a mistake, and it is not a security boundary. For an app that declares teams it adds these rules.

- It refuses the string `ATTACH`, `VACUUM INTO` and `load_extension` in any SQL the app writes, in a team migration or anywhere else.
- It refuses `sql.Open`, `sqlitex.Open` and a blank import of a SQLite driver outside the one function that opens the main database, which a comment marks, and it refuses `os` and `filepath` calls on a path that holds the data directory or a `teams` segment.
- It warns on a team migration that uses `INTEGER PRIMARY KEY` or `AUTOINCREMENT`, or declares a `team` column.
- It reports, ahead of the start-up check, a table in `migrations/` that `app.yaml` does not declare `scope: app` with a reason, and a `team` column in a `scope: app` table.
- It keeps the existing warning for SQL that names a declared table in a function that holds no `Grant` or `Scope`.

`kitcompat` gains a team arm: it runs the previous release's tests against a fixture team file migrated by the new release, which is what the rollback promise needs now that files migrate on open.

## The upgrade path

No production app uses teams yet, and #122 has already made an app that declares none refuse to start on a team gateway, so the design proposes a clean break and no compatibility layer. A release, which I suggest is v0.30.0 because the deprecated names from the team rename are already due to go then, changes the meaning of `teams:` in `app.yaml`. An app that still declares a `team:` column on a table fails at start-up with a message that names the change, and kitlint reports the same thing in CI before the image is built. Renovate's pull request for the release therefore fails visibly and does not break a running app.

The trade-off is plain. A compatibility layer, with the old shared tables and the new files side by side, would keep two code paths inside the part of Circuit whose purpose is to have exactly one, and the old path is the one that leaked. It would also need a tool to split a shared database by team, and the integer keys in the old tables would collide on the way out and need rewriting. The clean break costs an app on teams a rewrite, and the apps that I know of are the pilot's demonstration build and the template's Requests example, which hold no records that anyone needs. If an app that holds real team records appears before the release, the splitting tool becomes a separate piece of work, and the coordinator should decide then.

## What remains for Machine

Every team file is in the same container and the same volume as the app, so a hostile author can open any of them by path, and file-per-team does not prevent that. It is Machine's containment that does, and the owner agreed on 9 December 2026 that the case belongs in the hostile-app containment test. That test should open a second team's file from inside a deliberately hostile build and expect the attempt to be blocked or, if containment cannot block it, to be recorded as an accepted exception in the security model. This note adds nothing in the process to close that gap, and the README's rule against building more in-process machinery for it stands.

## What the code would contain

The `teamstore` package, the optional `scope: app` and `reason` in `manifest`, the start-up schema check, the router's creation path with the cap and the tombstone, the team-bound form field and the 409, the migration sweep, the idle closer with its cap and the jobs' sub-cap, the lifecycle handler's `expire` and `clear`, `EnqueueEachTeam` over directories, the kit's `kit_team_stats`, the removal of the team column from `ownership`, the `testkit` two-file check, the kitlint rules, the `kitcompat` arm, and the README and records pages. The Machine change is a backup integration test and a `check-server-files.sh` warning. Each is a separate commit so that the review can follow the order above.
