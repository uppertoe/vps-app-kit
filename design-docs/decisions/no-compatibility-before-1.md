---
title: No compatibility promises before 1.0
summary: Remove superseded paths before 1.0, with upgrade notes, tests and explicit data and rollout safeguards.
status: accepted
date: 2026-12-11
lastmod: 2026-12-11
---

Before Backbar 1.0, components make no compatibility promises. Remove
superseded code paths instead of retaining aliases, opt-in alternative modes
or deprecation periods.

Every breaking change ships a short note saying what broke and how to fix it,
written so that an agent can follow it, and tests covering failures the note
might miss.

A breaking change that touches stored data must ship a migration tool. Before
release, drill that tool on a copy of realistic data. Tests prove the code;
only the drill proves the data.

Machine changes reach the demo server first, through the release rings. That
demo-first ring tests changes that could take a server offline unattended,
before wider promotion.

The complexity ledger records removals as well as growth. Pull requests name
removed modes and aliases and report the reduction in complexity.

This policy changes compatibility expectations. The charter's independent
review, owner approval and release gates still apply.
