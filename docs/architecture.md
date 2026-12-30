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
- Task tracker adapters live in `trackers/`, and code that only they share in `trackers/internal/`. `bifrost-backlog`, in `trackers/backlog/`, adapts a `backlog.md` file in the operator's working copy (see §bifrost-backlog). `bifrost-beads`, in `trackers/beads/`, adapts a beads database through the operator's installed `bd` program (see §bifrost-beads). `bifrost-github`, in `trackers/github/`, adapts the issues of one GitHub repository through GitHub's REST API (see §bifrost-github).
- An adapter runs on the operator's machine, with the one credential the operator names, never in a sandbox.

## Depends on

- `gungnir`: the tracker item, the adapter protocol's schemas and the conformance suite that every adapter passes. Bifrost's `go.mod` requires `github.com/ouroboric-dev/gungnir` for the protocol types and the conformance suite `trackertest`.
- The outside system of each adapter. Nothing depends on `bifrost` at build time.

## bifrost-backlog

- The tracker type is `backlog.md`. The file is `<scope>/backlog.md`, where scope is `target.scope` of the request.
- An item is a section that starts with `### B-nnn: <title>` and ends before the next heading of level two or three.
- The six Stage words are `triage`, `ready`, `active`, `review`, `done` and `dropped`. The line `- **Stage:** <word>` holds the state of an item.
- The line `- **Report:** <comment>` holds one comment; `<!-- ygg-comment-id: -->` at its end holds the id of the comment.
- The line `Next id: B-nnn` before the first item says which number `add` takes next. `delete` leaves it as it is.
- `<!-- ygg-add-id: -->` holds the request id of an `add`, so that a repeated `add` answers the item it made.
- The `<!-- ygg-body -->` block, closed by `<!-- /ygg-body -->`, holds the body of an item `add` or `update` wrote.
- `add` puts an item at the end of `## Open`, or of the file when there is none.
- The program never runs git. A person commits the change.

## bifrost-beads

- The tracker type is `beads`; a project names it as `tracker.type: beads` in its `umbrella.yaml`.
- Scope (`target.scope`) is the folder of the operator's working copy that holds the beads database. A request without scope is refused. With `run: host`, the default, the adapter runs `bd` from `PATH` in that folder (with settings, in the folder that its links resolve to), with `BEADS_DIR=<scope>/.beads` and without the operator's other `BEADS_*` and `BD_*` variables, so bd uses that database and no other.
- The adapter speaks versions 1 and 2 of the protocol, and `describe` answers both. Version 2 carries the entry's `settings`, which name how `bd` runs. A request of version 1 has none: `bd` runs on the host as said above, each command for at most 30 seconds, and the adapter starts no container.
- The settings are these and no other. An unknown setting, a value that is not allowed, a missing required setting and a setting that contradicts another are refused as `invalid` before any program runs, and a value with a control character is refused.

  | Setting | Value | Default | Allowed |
  | --- | --- | --- | --- |
  | `run` | `host` or `container` | `host` | always |
  | `image` | the image that holds `bd` | none | with `container`, where it is required |
  | `name` | what a container's name starts with: lowercase letters, digits, `.`, `_` and `-`, a letter or digit first | `bifrost-beads` | with `container` |
  | `actor` | the name that `bd` records with a change | `agent` | with `container` |
  | `sync` | `yes` or `no` | `yes` with `container`, `no` with `host` | always |
  | `remote` | the address of the one remote, named `origin`, that a sync may reach: with `://`, and with no password, white space, quote, `\` or `#` | none | when the entry syncs; required with `container` |
  | `pull_after` | how old the copy may be before a read pulls, such as `5m` | `5m` | when the entry syncs |
  | `socket` | the absolute path of the SSH agent's socket | none | when the entry syncs with `auth: ssh-agent`; required with `container` |
  | `fingerprint` | the fingerprint of the one key that the agent may hold, `SHA256:` first | none | when the entry syncs with `container` and `auth: ssh-agent`, where it is required |
  | `auth` | how a sync reaches the remote: `ssh-agent`, `creds`, `env` or `none` | `ssh-agent` | when the entry syncs; `none` only with `run: host` |
  | `creds` | the absolute path of the folder that holds the credentials, mounted read-only at `/tmp/.dolt` | none | when the entry syncs with `auth: creds`; required with `container` |
  | `env` | the names of the variables that hold the credentials, comma-separated, each an upper letter or `_` first and upper letters, digits and `_` after it: names only, never values | none | when the entry syncs with `auth: env`; required with `container` |

  The `auth` dispatch of a sync:

  | Auth | Mount | Network | Credential |
  | --- | --- | --- | --- |
  | `ssh-agent` (default) | the `socket` at `/agent.sock`, with `SSH_AUTH_SOCK=/agent.sock` | on for a pull and a push | the one key that `fingerprint` names, checked against the agent before each sync |
  | `creds` | `creds` at `/tmp/.dolt`, read-only (`:ro,z`); never the agent's socket | on for a pull and a push | the folder's credentials, mounted only |
  | `env` | none; `-e <name>` for each name of `env` | on for a pull and a push | the named variables, passed through by name alone: `podman` gets only those names of the adapter's environment, and no other variable |
  | `none` | none | on for a pull and a push | none; `run: host` only, refused with `run: container` |

  A setting that belongs to another `auth` is refused, as is a `socket` or `fingerprint` with any other `auth`.

- With settings, places are judged after every link in them is resolved. The scope folder, the socket and the `creds` folder are absolute paths with no `:` and no line break. The socket and the `creds` folder lie outside the scope folder, and so does every link on the way to either. The scope folder is not `/`, the home folder or a folder above it, holds neither `~/.local/state/bifrost/beads` nor a link on the way to it, and does not lie inside it. With `run: container` it does not hold the engine's socket that `CONTAINER_HOST` names, or a link on the way to it. The scope folder of an entry that syncs lies outside every repository: no folder that holds `.git`, for the folder and for each link followed to it.
- With `run: container`, every `bd` command runs in a new container that `podman` starts and removes: the scope folder at `/data`, no network (but for a pull and a push, which get what the `auth` dispatch names: the agent's socket, the `creds` folder, or the `env` names), 1 CPU, 1 GB, no capability, the user of the operator, and none of the engine's proxy variables (`--http-proxy=false`). The engine is the one that `CONTAINER_HOST` names. `podman` gets `PATH`, `HOME`, `TMPDIR`, the locale variables and `CONTAINER_HOST` of the adapter's environment, and no other variable, but for the `env` names of an `auth: env` entry on a syncing shape, which it gets by name alone. Before the first container the adapter checks that the scope folder holds `.beads` and that the engine answers and has the image; it never builds or pulls one. The checks have 3 seconds, the commands of one request 40 seconds together in an entry that does not sync, and a container that runs past them, or whose `podman` failed, was killed, held its output open or answered more than 64 MiB, is removed with `podman rm -f -t 0`, in at most 3 seconds. A container goes on when its client is gone, so of a command that writes the answer then says that a change may have been made. When a command that writes succeeded earlier in the same request, every later error says that a change was made, and for `add` to look with `list` before trying again; an `add` that undid its item says neither.
- Every `bd` container, in both shapes, runs no hook, neither git's (`core.hooksPath=/dev/null`) nor bd's (`BD_NO_HOOKS=1`); git sees no repository but the one that bd names (`GIT_DIR=/dev/null`); reads no git config outside the image's own (`GIT_CONFIG_GLOBAL=/dev/null`, `GIT_CONFIG_NOSYSTEM=1`) and no ssh config outside it either (`GIT_SSH_COMMAND` names the image's own file); reaches a git remote over `ssh` alone (`GIT_ALLOW_PROTOCOL=ssh`, `DOLT_SSH_COMMAND=/bin/false`); and sends no usage event (`BD_DISABLE_METRICS=1`, `DOLT_METRICS_DISABLED=1`). One list, the same on both shapes.
- An entry that syncs does so with `bd dolt pull` and `bd dolt push`. A change pulls first, then does its work, then pushes when the mark is there (`not-sent` or `sending`, below); that push sends an older unsent change too, also when the change itself is refused after its pull. A read that finds the mark pulls and pushes before it answers, however recent the copy is. A read without the mark pulls only when the copy is old. `describe` never syncs, and a request that is refused for its own content is refused before a sync. A pull or a push has succeeded only when `bd` exits 0 and prints its own line `Pull complete.` or `Push complete.`.
- When `remote` is set, the adapter asks the database for its remotes (`bd dolt remote list`) before it syncs, and does not sync unless there is exactly one, named `origin`, and its address is exactly the setting, written as that list prints it: `git+ssh://` for SSH. The message prints neither address. With `run: host` and `auth: ssh-agent`, `bd` gets the setting `socket` as `SSH_AUTH_SOCK` for a pull and a push alone, and the adapter does not check the agent. In an entry that syncs, `bd` of the host has a process group of its own, and a cut-off ends the whole group; a program that already left the group, or one that `bd` leaves running after it ends by itself, goes on.
- An entry that syncs has a state folder for its scope folder, `~/.local/state/bifrost/beads/<id>`, with the home folder of `HOME` (`XDG_STATE_HOME` is not read) and `<id>` the first 32 hex digits of the SHA-256 of the scope folder's path with its links resolved. It belongs to the operator alone (mode 0700) and holds up to seven files: `lock`, `held-lock`, the marks `not-sent`, `sending` and `held`, and the times `last-pull` and `last-sync`. No link is followed there. A change holds the lock alone from its pull to its push, and a read holds it alone while it syncs. The mark is made before the first command that writes; a push renames `not-sent` to `sending` and removes `sending` alone, when it succeeded, so no mark is lost. `held` is the mark of something that writes for as long as it is open: no sync removes it, a read then syncs by the age of the copy and pushes too, and an answer that did not follow a sync that succeeded says that edits may be unsent.
- A read pulls when the last pull is older than `pull_after`. No record, a record that cannot be read and a time in the future count as too old; exactly `pull_after` old does not; with `0s` every read pulls. A read needs the agent and the network only for a sync, and a sync that it cannot have never fails it: it answers from the local copy. `stale` then says why, and when the copy was last pulled, if the copy is too old; `as_of` says when it was last pulled, if it is not. After a pull that succeeded the answer holds neither. A read that waited for the lock looks again, and does not sync when another command has done so. A read whose state folder cannot be used answers that the age of the copy and an unsent change are not known. `as_of` is always in UTC.
- A change whose pull fails, or that cannot take the lock, is refused as `unreachable`, and nothing is written. When `bd` cannot merge the two copies, the message says that a person must decide; the adapter never chooses a side.
- `not_sent` says that the copy holds a change that was not sent, and why, in every answer of an entry that syncs, one with an error too. A change whose push fails is answered as a change that succeeded, with `not_sent`: it is safe on this machine, the next operation tries again, and `bifrost-beads sync` sends it now. A request that wrote nothing of its own says that an earlier change was not sent yet.
- Before each pull and push, the adapter looks through the scope folder and does not sync when:
  - the git cache of the database (`git-remote-cache`) holds anything that git does not write there: a line of a `config` outside what git writes for the setting `remote`, a `config.worktree`, `commondir`, `alternates`, `remotes` or `branches` file, a link, or a second cache;
  - a link lies below `.beads`;
  - `.beads` holds `.env`, `.git`, `redirect`, `config.local.yaml` or `config.json`;
  - `.beads/config.yaml` holds anything but comments, `sync.remote` equal to the setting `remote`, the settings `issue-prefix`, `actor`, `agent.profile`, `create.require-description`, `hierarchy.max-depth`, `output.title-length`, `list.limit`, `validation.on-create`, `validation.on-close`, `validation.on-sync`, `dolt.auto-commit`, `import.auto`, `prime.max-memories`, `prime.max-memory-chars`, `prime.disabled` and `memories.budget-chars` with a plain value, and `export.auto`, `export.git-add`, `backup.enabled`, `backup.git-push` and `dolt.auto-push` as `false`;
  - `.beads/metadata.json` is not there, or holds anything but what a database that bd opens itself in the folder has: `database`, `backend` `dolt`, `dolt_mode` `embedded`, `dolt_database`, `project_id`, `last_bd_version`, `stale_closed_issues_days` and `deletions_retention_days`;
  - a database's own Dolt config, `<database>/.dolt/config.json`, of any folder below `.beads/embeddeddolt`, holds a key;
  - a folder below `.beads/embeddeddolt`, other than the cache itself, has the name `git-remote-cache`;
  - a database's list of remotes, `<database>/.dolt/repo_state.json`, does not hold exactly the remote `origin` at the address of the setting `remote`;
  - a key is given twice in one of these files.

  The message names the file and the folder; a person can change or remove it, and bd makes the cache again. When a container of a command that writes, or any other container, is left, nothing is pushed and the change stays marked. Every container of a request, and of `sync`, has `--timeout`, a little above its own share, so that it ends when the adapter was killed. The containers of the command `bd` have none: they have no network and no agent's socket.
- Before a sync with `run: container` and `auth: ssh-agent`, the adapter also checks that the SSH agent runs and holds exactly one key, the one that `fingerprint` names. It never starts an agent and never loads a key. With any other `auth` it makes no agent check. A read is refused for the scope folder, the engine and the image alone.
- An entry that syncs answers within 55 seconds. The lock has 13, the checks 3, the pull 9, the commands that do the work 8, the push 19 and the removal of late containers 3. A change does not start its work with less than 27 seconds left for the work and the push, and no command that writes starts with less than 3 seconds of the work's share left.
- With no argument the program speaks the protocol. With a command it serves a person and their scripts. Every command takes `--scope DIR` and the settings as repeated `--set NAME=VALUE`, through the same check; `run=container` needs `CONTAINER_HOST`.

  | Command | Does |
  | --- | --- |
  | `bd [--changes] [--wait SECONDS] [--limit SECONDS] -- ARGUMENT...` | runs one `bd` command and never syncs; in a container it has no network. With `--changes` it makes the mark `not-sent` before and after the command and holds the lock, shared, while the command runs; when the lock is not free in time it goes on. `dolt pull` and `dolt push` are refused |
  | `sync [--first] [--wait SECONDS]` | checks as the protocol does, then pulls and pushes under the lock, each for at most 60 seconds. When the lock, the pull or the push does not succeed it prints one line that starts with `not synced:` and exits 1. On a signal it removes its container, frees the lock and exits with 128 and the signal's number. A remote that holds no tracker data fails the pull, and the line says when `sync --first` is right. With `--first` the pull runs as before, and the push follows only when the line that `bd` begins its failure with is, whole, that the remote has no branches: a remote that holds a tracker gets nothing, and every other failure of the pull is one. `--first` marks before it pushes, and a push that fails says to run it again. A remote that holds a tracker of another history fails every pull with the advice to move `.beads` away and run `bootstrap`; a Git repository with no commit gets a line of its own. The lines in which `bd` says what it merged by itself (`Notice:`) are printed, cleaned, on standard error |
  | `bootstrap` | makes the first copy of a tracker in a scope folder that has no `.beads`: `bd bootstrap --yes` in a new folder inside it, with a `config.yaml` that holds `remote`, and `.beads` is moved into the scope folder only when `bd` made it whole and a sync would run with it, the checks of the files and of the remote included. Its container has `--timeout 600` |
  | `status` | prints the last pull, the last sync and whether a change is unsent, one line each, and starts no program; a last sync that lies ahead reads `not known`. Like `mark`, it is refused for a scope folder that is not there |
  | `mark [--hold \| --release]` | makes the mark `not-sent`; with `--hold` it makes `held`; with `--release` it makes `not-sent` and removes `held`, and does nothing when there is no `held`. `--hold` and `--release` wait for each other on a lock of their own, `held-lock` |
  | `version` | prints `bifrost-beads` and the number of this interface, `2` now, on one line. It reads and starts nothing. The number goes up when a script would need a newer program, or when a check of a sync gets stricter |

  `bd` passes the output and the exit code of `bd` through, and its own standard input only for an argument `-` or one that ends in `=-`. `--wait` is 60 seconds by default. The program sets `bootstrap` no time limit of its own, and `bd` none without `--limit`. With `--limit`, of at most a day, the engine and the program both end the command after that many seconds. The program ends `podman`, then removes the container, and looks once more a moment later when there was none (on the host, it kills `bd`'s process group; when standard input is a terminal, `bd` stays in the program's group and only `bd` is killed), one line says so and the exit code is 124. A `bd` command after whose flags comes `sync`, `federation`, `bootstrap`, `dolt pull`, `dolt push` or `dolt remote reset-data` is refused, and so is a flag before the command that the program does not know. `sync` and `bootstrap` remove the `.bootstrap-` folders that a killed `bootstrap` left. `sync` and `mark` are refused for an entry that does not sync, where `--changes` does nothing. A refusal or failure of the program itself is one line on standard error that starts with `bifrost-beads:`. Its exit code is 120 when what was asked for did not start, and 125 when it failed after it started. `bd`'s own exit codes pass through, and so do 125 to 127 of `podman` for a container that it could not run.
- The operator installs `bd`, or has an image that holds it, and sets up the database. The adapter does neither: it never runs `bd init`, never upgrades or migrates.
- An item is a bd issue: key is the bd id, state is the bd status word as bd gives it. The adapter fills parent, depends_on, priority (`P0` to `P4`), labels and type. On a `get` only, it also fills blocked_by: the keys of `blocks` dependencies that are not `closed`, of the item and of each of its ancestors, fetched one by one, and a blocker or parent that cannot be fetched refuses the get. `list` runs `bd list --all --limit 0`, so bd's limit of 50 never cuts it. `add` keeps its request id as the external reference `ygg-add:<id>`; a comment keeps its id in a last line `<!-- ygg-comment-id: <id> -->`. `delete` runs `bd delete --force`.
- bd has one closed status, `closed`. A project that wants the `dropped` stage apart from `done` sets up a custom bd status and names it under `dropped` in its map, for example `dropped` (an example name, not one the adapter needs). The adapter knows no name for that status and maps no status to a stage.
- `add` passes `labels`, `type`, `parent` and `depends_on` on create, each only when set. A repeated `add` with the same id
  makes no second issue. It sets the requested status only while the issue is still `open`, so it finishes an `add` that
  stopped half way and leaves an issue that was moved since.
- A comment sent with an id the issue already has is not added when the last comment with that id has the same text.
  With other text it is added as a further comment, because bd 1.4.2 has no command that edits one. So on a beads issue,
  the comment of a run is a series, and the last one with its id is current.
- A key is the whole id of an issue. bd also takes a part of an id, so before `get`, `update` or `delete` the adapter
  reads the issue and answers `not_found` when its id is not the key.
- Each stage needs a status of its own: `ygg` refuses a map that gives one status to two stages. A new bd issue is
  `open`, so map `open` to triage, and give ready a custom status that a person promotes an issue to. Were triage and
  ready both `open`, everything an agent adds would count as ready. An example, in which `ready`, `review` and `dropped`
  are custom statuses and their names are only examples:

  ```yaml
  tracker:
    type: beads
    stages: {triage: [open], ready: [ready], active: [in_progress], review: [review], done: [closed], dropped: [dropped]}
  ```

- Tried with bd 1.4.2 (2026-12-23), in a container without a network. The tests of this repository use a fake bd that
  behaves as it did there. The adapter has not been tried with another version, or with a bd server.
- bd refuses to close an issue that is blocked or has open children. The adapter answers `transition_refused`.
- bd 1.4.2 sends anonymous usage metrics unless they are turned off. The adapter passes no `BD_*` variable to bd, so
  turn them off with `bd metrics off`.
- Beads changes fast, and one of its upgrades cannot be undone: back up the database before upgrading bd.
- The adapter runs on the operator's machine, never in a sandbox, and writes no credential to its output.

## bifrost-github

- It speaks Gungnir's tracker adapter protocol version 1. It is built from `trackers/github/cmd/bifrost-github`, and a project names it as `tracker.type: github`.
- Scope (`target.scope`) is the repository as `owner/repo`, for example `acme/shop`. The `url` is the API base, for example `https://api.github.com`, which is the default when none is given.
- A state is a label named in `mapped_states`, or `open`, `closed:completed` or `closed:not_planned`. GitHub has one label for every letter case of a name, so a label `YGG:Ready` is the state `ygg:ready`, and `add` refuses it as a plain label. A label not in `mapped_states` is never a state. An open issue with two state labels is invalid, and `list` leaves it out. Every request but describe needs `mapped_states` (B-575).
- A repeated `add` with the same id opens nothing. GitHub's list of issues leaves out for a moment an issue that was just opened, so before it opens one, `add` also asks by number for what follows the newest listed issue or pull request, until three numbers in a row were never given. A deleted issue counts as given. If the item was to start closed and the issue it finds is still `open`, the adapter closes it, so that an `add` whose close failed is finished by its retry.
- A redirect is followed on the same host only, and never when it would change the method: a write answered 301, 302 or 303 is an error. An issue that was transferred elsewhere is not found.
- `url` must be `https`, except for a loopback host.
- A 403 with `retry-after`, or one that names the secondary rate limit, is `rate_limited`.
- The key is `owner/repo#<number>` and the ref is the node id of the issue. The adapter fills `url` and `labels`.
- `delete` needs a token with admin rights; without them it answers `unsupported`. Deleting cannot be undone.
- The token comes only from `YGG_TRACKER_TOKEN`, and goes only to the host of the API base.
- The adapter runs on the operator's machine, never in a sandbox.
- The tests use a fake GitHub API. Trials against real GitHub on 2026-12-24 found the late list, the letter case of a label and the numbers of deleted issues; the fake now does all three, and the third trial passed every check. A read-only token was not tried. GitHub Enterprise is not tested.

## Source

The [tracker adapters design](https://github.com/ouroboric-dev/yggdrasil/blob/main/docs/1-product/design/2026-12-22-tracker-adapters-design.md). When this page and the design differ, the design wins.
