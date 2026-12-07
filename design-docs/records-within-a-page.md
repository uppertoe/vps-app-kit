---
title: Records within a page
summary: How an app declares whose records each person may read and change, how the kit makes a missing check fail to compile, and how the access matrix tests it.
weight: 2
lastmod: 2026-12-07
---

## What the kit decides, and what the app declares

The access levels decide who may open a page. Within a page, a person who may
open it must still reach only the records the app means them to reach. A
person who opens the drafts page should see their own drafts and never
another person's, even when they change the number in the address.

The kit cannot know which records belong to whom, so the app declares it. Each
table that holds people's records is listed once in the app's manifest, under
`records`, with one rule for reading and one for changing. A rule takes one of
four forms.

| Rule | Who it admits |
|---|---|
| `private` | The person who added the record, and nobody else |
| `managed:<role>` | The person who added the record, and every signed-in holder of the role |
| `role:<role>` | Every holder of the role, on every record in the table |
| `public` | Everyone who may open the page, with a published reason |

A record shared with a group is a role that the gateway's administrator gives
to that group. The decision about who belongs to the group therefore stays in
the gateway, and the app makes no extra call for each request.

## How a missing check becomes a compile error

The app reaches a declared table only through the kit's `ownership` package.
A handler asks the package about one record before showing or changing it,
and receives a grant, which names the table, the action and the record's key
as the database holds it. For a list, a count or an export, the handler asks
for a scope, which is the condition that limits the query to the records the
person may read. The app's store functions that read or change a declared
table take a grant or a scope as a parameter. A handler that has not checked
has neither, so the call does not compile.

A record that does not exist and a record that belongs to someone else give
the same answer, from the same single query, and the app answers both with the
same "not found" page. A reader cannot learn from the answer whether a record
exists.

The person always comes from the gateway's identity, never from the request.
A break-glass card and a device on the organisation's network name nobody, so
they never pass a `private` or `managed` rule. They reach a declared table only
where its rule is `public` or names one of the app's card roles.

Some work genuinely reads across everyone's records, such as a statistics
page or a weekly summary. The app does this through `Unrestricted`, which
takes the table and a reason. The reasons are printed on the app's generated
records page, beside the reasons for any table declared `public`, so a
reviewer reads them in one place.

## Records added for someone else

Some records are added by one person and belong to another, such as a loan an
administrator records for the member who borrows the item. This is the one
place an owner comes from the form, so the app declares it on the table:
`create: on_behalf:<role>` names the role whose holders may add records in
other people's names, and `recorded_by` names the column that keeps who added
each one. The kit refuses everyone else before it reads the address, accepts
only a plain email address, and gives the store both addresses, so the app
never takes either from the request. The access matrix's tests check that the
record belongs to the person named, that it records who added it, and that an
address in any other form is refused. kitlint warns when the app instead
gives an owner from the request to `Unrestricted`, which records neither.

## The check and the change happen together

A grant records the rule under which the check admitted the person, as well
as the record's key. The store function that changes the record builds its
condition from the grant, so the database tests the owner in the same
statement that makes the change. If the record passes to someone else, or is
deleted, between the check and the change, the statement changes nothing and
the person sees the same "not found" page as for any record they cannot
reach. The kit's tests prove this with many writers racing a transfer of the
record: no change ever lands while someone else owns it.

## What the package is, and what it is not

The `ownership` package is a safeguard in the application. It is not
row-level security in the database, because SQLite enforces nothing about
who owns a row. A query that the app runs outside the package reaches every
row. The package's protection therefore holds only while every store
function that reaches a declared table takes a grant or a scope, and the
compile-time parameter, kitlint's warnings, the access matrix and the
mutation run exist to keep that true. A record's owner is the person's email
address as the gateway sends it. Stable internal user IDs will replace the
address once the gateway ships its reserved `uid` claim.

## Records that belong to another record

Comments on a request, or the notes staff keep about it, belong to the
request rather than to a person. An app declares such a table as a child of
the request's table, and the kit then derives who may reach a comment from
who may reach its request: whoever may read the request reads its comments,
and whoever may change the request adds, changes and deletes them. The child
table may also give rules of its own, which narrow the parent's and never
widen them, so internal notes can be kept to administrators who may also read
the request.

The kit checks the parent in the same query as the child, so a comment is
never reached through a request its reader may not see, and a comment is
added with a check of the request named in the address, never one named in
the form. The access matrix's tests add comments under every request they
seed, including other people's, and search every page for them, so a page
that lists comments without asking the kit is caught. The mutation run
switches off the link between a comment and its request on its own, to prove
that the matrix would notice it missing.

## Records kept apart for each tenant

Some apps serve several groups of people who must never see one another's
records, such as the workspaces of a public demonstration or the teams of a
shared service. An app declares this once in its manifest, under `tenancy`,
with a plain word for one tenant, and every table under `records` then names
the column that holds its tenant.

```yaml
tenancy:
  label: Workspace
records:
  - table: requests
    label: Requests
    owner: author_email
    tenant: workspace
    read: managed:admin
    change: managed:admin
```

The tenant is a second condition beside the owner. Every check, list, count
and export that the `ownership` package builds is confined to the person's
tenant before the owner and role rules apply, so an administrator reaches
every record in their own tenant and none in another. A record of another
tenant answers 404, exactly as a missing record does. Adding a record gives a
grant that carries the person's tenant, and the store saves that tenant with
the owner. Only `Unrestricted` reaches across tenants, and its reason is
published on the records page.

The tenant comes only from the sign-in gateway, as the `tenant` claim in the
signed identity assertion, which the app verifies with the gateway's
published key. It never comes from a header, a form, a query or a cookie the
app sets: the router deletes any `Remote-Tenant` header on every route, and
reads the claim only once the kit has loaded a manifest that declares
tenancy, so the app has nothing to set by hand and every other app is
unaffected by it. A gated request whose assertion names no workspace is
refused, as is a claim that is not a tenant identifier, because the gateway
admits only members of a workspace to such an app. For the same reason the
app may not open a page to the organisation's network or to a break-glass
card, neither of which belongs to a workspace. Public and webhook pages stay
open, and reach only the shared baseline. A webhook finds its workspace
through the app's own verified means, never from a tenant claim.
An app that declares tenancy refuses to start until the server confirms,
with the setting `GATEWAY_SENDS_TENANT=true`, that its gateway signs a
tenant claim for this app, and until it enforces the signed assertion with
`GATEWAY_ASSERTION=enforce`.

A child table keeps a tenant column of its own, and its records are added
in the tenant of the parent they belong to. A record added by a webhook or a
job takes its tenant from the app's own data through `Unrestricted`'s
`CreateForTenant`, and a job enqueued from a request runs in the tenant of
the person who made the request.

A tenant identifier begins with a letter, and the tenant column must be
declared `TEXT`. With numeric affinity, SQLite would store `100`, `0100` and
`1e2` as one number, and three tenants would share their records, so the kit
refuses to start with any other column type.

A table may also declare `baseline: true`. Its rows with no tenant are then a
shared baseline that every tenant reads under the table's read rule and none
can change, such as the resources a booking app starts with. A scope for a
list includes the baseline, so it is for reading only, and a change is always
built from one record's grant. Keys for a cache
or any other store outside the database are built with the identity's
`TenantKey`, so one tenant's cached answer is never served to another.

The same address in two workspaces is two accounts. The gateway can switch a
browser from one workspace to the other between two requests, and cannot
clear the app's cookies when it does. The router therefore keeps a marker
cookie naming the workspace and person the browser's state belongs to. When
a request names someone else, the router ends every cookie the app keeps
before any page runs: a page that only reads is shown to the new account
with nothing carried over, and a form sent for the previous account is not
applied, and the browser goes to the app's start page instead. Each cookie
is also sealed for the workspace and person it was written for, so it can
never be read by anyone else even if the marker were bypassed.

## The access matrix

Each app keeps an access matrix, `design-docs/access-matrix.md`, which is
published with its design docs, so that the person who owns the app can
read and approve it. Each row is an action in plain words, such as "Delete a
draft", and each column is one of six kinds of reader: the record's owner,
another person with the same role, an administrator, a visitor who is not
signed in, a device on the organisation's network, and a break-glass card.
An app that declares tenancy adds a seventh column for an administrator in
another tenant, every cell of which reads `no`, and its network and card
cells all read `no`. Its tests also try the record owner's own address in
the other tenant on every row, which must reach none of the owner's records.
Each cell reads `yes`, `no` or `own`. `own` means that the action is allowed on
the reader's own record and refused on anyone else's.

The app's tests register one test for each row. The tests fail when a row has
no test or a test has no row, so the matrix and the code cannot drift apart.
For every action, the kit's `testkit` package then tries the requests an
attacker would try, without the author writing them:

- another person's record, which must be refused, and with 404 wherever the
  matrix says `own`;
- a record that does not exist, which must be answered exactly as another
  person's record is;
- form fields that name someone else as the owner, after which the stored
  owner must still be the person signed in;
- the same requests as htmx fragments, which are often built by different
  code;
- form fields that name another tenant, after which the stored tenant must
  still be the person's own;
- a shared baseline row in every baseline table, which no request may change;
- records stored under tenants that look like numbers, which must come back
  exactly as written and appear to nobody;
- and a search of every response for a marker from any record its reader may
  not see, including every record of another tenant.

A response below 400 counts as allowed, and a refusal must be 401, 403 or 404.
A `yes` cell passes when the action is allowed on the reader's own record and
on another person's; an `own` cell passes when another person's record
answers 404; a `no` cell passes when both are refused. A marker may appear in
a response only when the cell lets the reader see that record, so a `yes` cell
lets any record of its table appear, and the marker search proves nothing
about that table on that row. A refused change must leave the record exactly
as it was, and a refused create must store nothing. The kit's README sets out
each rule in full.

## Proving that the matrix would notice

A matrix that passes may still be too weak to notice a missing check. The
mutation run answers that question. It builds the app's tests with the kit's
checks on one declared table switched off, as though the author had forgotten
them, and requires the matrix to fail. It repeats this for every declared
table, so it runs the tests once for each table, and each app therefore runs
it weekly and on each release rather than on every push. Asked to, it also
switches off one operation at a time: showing one record, a list or an
export, a change or a deletion, adding a record, the role a mode names, and
the tenant condition.
A deletion is a change to package ownership, and an export is a list, so
each of those shares a run. A child table's link to its parent is switched off in a
run of its own.

While a check is switched off, package ownership records whether it let
anyone reach a record the check would have refused. When nobody was let
through, the route's guard had already refused everyone the check would
refuse, as it does when the page asks for the moderator role and the table's
modes name the same role. The run then reports the check as guarded rather
than missed, because the matrix had nothing to notice. A child table's list
read under one parent record, through `VisibleUnder`, is confined by the
parent's own check. When that is all that stopped a switched-off check on the
child from widening the list, and the matrix catches the parent's check
switched off, the run reports the child's check as guarded by parent. The switch exists only in a test build, and
a program built with it refuses to start outside the tests.

## What remains the author's

The kit's checks within a page are warnings, never failures, because who may
reach which records is the author's decision. kitlint warns about SQL that
reaches a declared table from a function that takes no grant or scope, about a
migration that adds an owner-like column to an undeclared table, and about an
app that declares records without an access matrix. SQL assembled while the
app runs can escape the warning, but the matrix's marker search still finds
the record it exposes.
