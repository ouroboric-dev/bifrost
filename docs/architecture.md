---
title: Bifrost architecture
status: draft
date: 2026-12-23
related: [https://github.com/ouroboric-dev/yggdrasil/blob/main/docs/1-product/design/2026-12-22-tracker-adapters-design.md]
style: reference
---

# Bifrost architecture

Bifrost holds Ouroboric's adapters between Yggdrasil and outside systems, one program for each integration.

## Responsibilities

- Hold Ouroboric's adapters between Yggdrasil and outside systems, one program for each integration. `ygg` knows an
  adapter only by its program's name.
- Task tracker adapters live in `trackers/`, and code that only they share in `trackers/internal/`. The first is `bifrost-backlog`, in `trackers/backlog/`; it adapts a `backlog.md` file in the operator's working copy (see §bifrost-backlog).
- An adapter runs on the operator's machine, with the one credential the operator names, never in a sandbox.

## Depends on

- `gungnir`: the tracker item, the adapter protocol's schemas and the conformance suite that every adapter passes. Bifrost's `go.mod` requires `github.com/ouroboric-dev/gungnir` for the protocol types and the conformance suite `trackertest`.
- The outside system of each adapter. Nothing depends on `bifrost` at build time.

## bifrost-backlog

- The tracker type is `backlog.md`. The file is `<scope>/backlog.md`, where scope is `target.scope` of the request.
- An item is a section that starts with `### B-nnn: <title>` and ends before the next line that starts with `### ` or `## `.
- The six Stage words are `triage`, `ready`, `active`, `review`, `done` and `dropped`. The line `- **Stage:** <word>` holds the state of an item.
- The line `- **Report:** <comment>` holds one comment; `<!-- ygg-comment-id: -->` at its end holds the id of the comment.
- The line `Next id: B-nnn` before the first item says which number `add` takes next. `delete` leaves it as it is.
- `<!-- ygg-add-id: -->` holds the request id of an `add`, so that a repeated `add` answers the item it made.
- The `<!-- ygg-body -->` block, closed by `<!-- /ygg-body -->`, holds the body of an item `add` or `update` wrote.
- `add` puts an item at the end of `## Open`, or of the file when there is none.
- The program never runs git. A person commits the change.

## Source

The [tracker adapters design](https://github.com/ouroboric-dev/yggdrasil/blob/main/docs/1-product/design/2026-12-22-tracker-adapters-design.md). When this page and the design differ, the design wins.
