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
- Task tracker adapters live in `trackers/`, and code that only they share in `trackers/internal/`. None is built yet.
- An adapter runs on the operator's machine, with the one credential the operator names, never in a sandbox.

## Depends on

- `gungnir`: the tracker item, the adapter protocol's schemas and the conformance suite that every adapter passes.
- The outside system of each adapter. Nothing depends on `bifrost` at build time.

## Source

The [tracker adapters design](https://github.com/ouroboric-dev/yggdrasil/blob/main/docs/1-product/design/2026-12-22-tracker-adapters-design.md). When this page and the design differ, the design wins.
