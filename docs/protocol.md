# charm-bak socket protocol, v1

The TUI and the menu bar app talk to `charm-bak-daemon` over a Unix socket; paired daemons speak the same protocol to each other over TLS. This file is the contract: what goes over the wire. What the daemon does behind each method is in [design.md](design.md). `internal/protocol` (Go) and the menu bar app's `Protocol.swift` implement it, and `testdata/protocol/*.json` has one worked example per method and event, which both sides' tests decode.

Contents: [Transport](#transport) · [Messages](#messages) · [Types](#types) · [Core](#core) · [Settings](#settings) · [Hosts](#hosts) · [AWS](#aws) · [Daemon to daemon](#daemon-to-daemon) · [Events](#events) · [Versions](#versions)

## Transport

- Socket: `~/Library/Application Support/charm-bak/app.sock` on the Mac, `/run/charm-bak/daemon.sock` for a root daemon elsewhere. Mode 0600: file permissions are the authentication.
- Between paired daemons: TLS 1.3, mutual, with pinned keys, on port 7457.
- One JSON object per line (UTF-8, `\n`-terminated), at most 16 MiB; a longer line closes the connection.
- Use one connection for requests and one for events. Replies on a connection may come out of order: match them by `id`.

## Messages

```json
{"id": 7, "method": "ls", "params": {"snapshot": "2438fde6", "path": "/Users/alok/src"}}
{"id": 7, "result": {"entries": [], "total": 0, "next_offset": null}}
{"id": 7, "error": {"code": "not_found", "message": "no such path in snapshot 2438fde6"}}
{"event": "progress", "job_id": "j-42", "percent": 0.11}
```

- `id` is a non-negative integer, unique among the client's requests in flight. `params` may be left out when a method takes none.
- A reply has exactly one of `result` or `error`. Events have `event` and no `id`, and arrive only on a connection that sent `subscribe`.
- Any request may also carry `host` (see [Hosts](#hosts)).
- Readers ignore fields they don't know, so fields can be added without a new version. A `null` field may also be left out.
- Times are RFC 3339 with offset; sizes are bytes; durations are seconds; paths are absolute, as restic stores them. Snapshot IDs are full in replies; requests take the full or the short ID.

**Errors**: `message` is a sentence the TUI may show as is.

| code | meaning | `data` |
|---|---|---|
| `bad_request` | malformed, or not allowed here | |
| `unknown_method` | | |
| `unsupported_protocol` | `hello` asked for a version the daemon doesn't speak | `{protocol}`: the one it does |
| `not_found` | no such source, snapshot, path, job or host | |
| `busy` | a job is in the way: the repository is locked, or a read failed because it's being cleaned up (try again when the job ends) | `{job}` |
| `restic_failed` | restic exited non-zero | `{exit, stderr}` |
| `not_configured` | no repository yet (or no AWS key manager, for `aws_*`) | |
| `host_unreachable` | the named remote isn't answering | |
| `internal` | a bug in the daemon | |

## Types

**Source**
```json
{
  "id": "3f9a",                      // its restic tag is "src:3f9a"
  "name": "src",
  "host": "studio",
  "paths": ["/Users/alok/src"],
  "excludes": ["node_modules", "!/Users/alok/src/keep/node_modules"],
  "schedule": {"every": 3600},       // null: manual only
  "retention": {"last": 10, "hourly": 48, "daily": 7, "weekly": 4, "monthly": 12, "yearly": 3},   // -1: unlimited
  "inherited": ["retention"],        // fields taken from the host's defaults
  "paused": false,
  "health": "ok",                    // ok | overdue | failed | skipped | never
  "files": 1832, "bytes": 41234567,  // its newest snapshot
  "last_run": Run,                   // or null
  "next_run": "2026-11-19T14:00:00-05:00"   // or null
}
```

**Snapshot**: restic's, plus charm-bak's own fields.
```json
{
  "id": "2438fde6…", "short_id": "2438fde6",
  "time": "…", "end": "…",
  "paths": ["/Users/alok/src"], "hostname": "studio.local", "tags": ["src:3f9a"],
  "files": 1832, "bytes": 41234567, "bytes_added": 1203,
  "kept_by": ["last snapshot", "daily snapshot"],   // [] = the next forget removes it
  "pinned": false,                   // never forgotten
  "note": ""
}
```

**Entry**: `{name, type, size, mode, mtime}`; `type` is `dir`, `file`, `symlink` or `other`.

**Job**: `{id, kind, source, started, excludes?, step?, about?}`; `kind` is `backup`, `forget`, `prune`, `check`, `restore`, `rewrite`, `count`, `rotate` or `state` (the daemon backing up its own database); `source` is null for repository-wide jobs. `excludes` are a rewrite's or a count's paths. A rewrite's `step` is `rewrite`, then `prune` (a `state_changed` says so), and `about` is how many seconds it's expected to take in all, from `started`.

**Run**: a finished job.
```json
{"job": "j-42", "kind": "backup", "source": "3f9a", "started": "…", "ended": "…",
 "status": "ok",                     // ok | incomplete (some files unreadable) | failed | cancelled
 "files_new": 3, "files_changed": 12, "bytes_added": 52311,
 "files": 1832, "bytes": 41234567,
 "snapshot": "2438fde6…", "error": "", "skipped": 0}
```
A `rewrite` or `count` also has `excludes`; a `count` has `snapshots` (how many have them) and `about` (seconds removing them should take).

**Host**: `{name, local, address, state, error, last_seen, key_made?}`; `state` is `ok` or `unreachable`; `key_made` is when charm-bak made the host's AWS key.

**RepositoryInfo**: `{location, password_from, aws_from, stored_bytes, logical_bytes, last_prune, last_check, next_maintenance}`. Credentials are described by where they come from, never sent.

**Defaults**: `{schedule, retention, excludes}`, what a host's sources inherit.

## Core

What a client needs to show and restore backups.

| method | params | result |
|---|---|---|
| `hello` | `{protocol, client}` | `{protocol, app, build, os, arch, bundle?}` |
| `subscribe` | | `{}`, then events on this connection |
| `status` | | `{repository, state, job, paused, background?, full_disk_access?}` |
| `sources` | | `{sources: [Source]}` |
| `snapshots` | `{source}` | `{snapshots: [Snapshot]}`, newest first |
| `ls` | `{snapshot, path, offset?, limit?}` | `{entries: [Entry], total, next_offset}` |
| `dump` | `{snapshot, path, max}` | `{data, size, truncated, binary}` |
| `diff` | `{snapshot, path}` | `{entries: [{name, type, change}]}` |
| `changes` | `{snapshot, base}` | `{changes: [{path, change}], added, removed, changed, touched, bytes_added}` |
| `restore` | `{snapshot, paths, target, overwrite, from?}` | `{job}` |
| `backup_now` | `{source}` | `{job}` |
| `cancel` | `{job}` | `{}` |
| `history` | `{since}` | `{runs: [Run]}`, oldest first |
| `run` | `{job}` | `{run, skipped_files}` |
| `pause` / `resume` | | `{}` |

- **`hello`** comes first on a request connection. `app` is the daemon's version; `build` the SHA-256 of its executable (with `bundle`, of the Mac remote's bundle); `os`/`arch` are Go's.
- **`status`**: `state` is `idle`, `running`, `pruning` or `paused`; `job` the running one or null; `background` the `count` jobs running beside the queue; `full_disk_access` on macOS only.
- **`snapshots`** with `source: "untagged"` lists snapshots charm-bak didn't tag, and those of removed sources.
- **`ls`** lists one folder's direct children, folders first, 1000 a page by default; `next_offset` is null on the last page.
- **`dump`** returns up to `max` bytes (at most 1 MiB) base64 in `data`; `binary` files come back with no `data`.
- **`snapshot: "live"`** in `ls` and `dump` reads the disk as it is now, so a client can browse or diff without disk access of its own.
- **`diff`** compares a snapshot's folder with the disk: `change` is `added` (only on disk), `removed` (only in the snapshot), `changed` or `same`.
- **`changes`** lists what `snapshot` added, removed or changed since `base`, an earlier snapshot of the same source, at most 5000 paths; `touched` is the same contents with different details (a timestamp). The counts cover everything.
- **`restore`**: `paths` empty means the whole snapshot. `target` is `"original"` or an absolute folder; `overwrite` is `never`, `if_newer` or `always`. `from: "<host>"` restores from that remote's repository onto this host.
- **`run`**: `skipped_files` names the files an incomplete backup couldn't read, with the reason (up to 1000).
- **Jobs belong to the daemon.** A client going away never cancels one; `cancel` does, and the run ends `cancelled`.

## Settings

| method | params | result |
|---|---|---|
| `source_add` | `{name, paths, excludes, schedule?, retention?, back_up_now}` | `{source}` |
| `source_set` | `{id, …fields, inherit?}` | `{source}` |
| `source_remove` | `{id, keep_snapshots}` | `{}` |
| `source_rewrite` | `{id, excludes, dry_run?, background?}` | `{snapshots, job?}` |
| `snapshot_set` | `{id, note?, pinned?}` | `{snapshot}` |
| `repository` | | `{repository: RepositoryInfo or null, defaults: Defaults}` |
| `defaults_set` | `{schedule?, retention?, excludes?}` | `{defaults}` |
| `repository_probe` | `{location, env?, password?}` | `{state, message?}` |
| `repository_setup` | `{host, location, env?, password?, init}` | `{repository, password?}` |

- **`source_set`** and **`defaults_set`** change only the fields they carry. `schedule: {"every": 0}` means manual; `excludes: []` clears; `inherit: ["schedule"]` goes back to the default.
- **`source_rewrite`** takes `excludes` (absolute paths) out of the source's existing snapshots, as a `rewrite` job. `dry_run` only counts the snapshots that have them; with `background` it answers at once with a `count` job, whose run has the number.
- **`repository_probe`** checks a location before anything is saved: `state` is `empty` (can be created), `opens`, `password` (doesn't open with it) or `failed` (`message` says why).
- **`repository_setup`** saves a host's repository, creating it with `init` (the generated `password` is returned once). Refused when the host already has one.
- `env` is a backend's credentials, as restic's environment variables.

## Hosts

A request with `"host": "<name>"` is for that paired remote; without one (or with the daemon's own name) it's local. The Mac's daemon passes it on and returns the remote's reply, with these exceptions:

- **Reads come from the repository.** `snapshots`, `ls`, `changes` and `dump` (not `"live"`) are answered by the Mac reading the remote's repository itself, so a remote that's off can still be browsed and restored from.
- **Saved copies.** `sources`, `repository` and `snapshot_meta` are relayed and saved; while the remote is off, the saved copy is returned.
- Everything else needs the remote: `host_unreachable` if it isn't answering.
- Events from remotes arrive on the same subscription with `host` beside `event`.

| method | params | result |
|---|---|---|
| `hosts` | | `{hosts: [Host]}`, this daemon first |
| `pair_start` | `{name}` | `{command, expires}`: the command to run on the new host |
| `host_repair` | `{name}` | `{command, expires}`: reinstalls a paired remote's daemon, keeping its state |
| `host_set` | `{name, address}` | `{host}`: where a remote is reached |
| `host_remove` | `{name, delete_backups?}` | `{uninstalled, message?}` |
| `access_settings` | | `{}`: opens Full Disk Access settings on that Mac's screen |
| `notice_show` | `{host, job}` | `{}`: from the menu bar app when a notification is clicked |
| `notice_take` | | `{notice?: {host, job}}`: a TUI claims it, so only one shows it |

## AWS

On the Mac's daemon only. Making and rotating S3 keys so nobody makes IAM users by hand.

| method | params | result |
|---|---|---|
| `aws_status` | | `{cli, manager?: {account, bucket, buckets, region}}` |
| `aws_keys` | `{host, bucket?, region?, sign_in}` | `{bucket, region, env, bucket_created?}`: a new key for the host |
| `key_rotate` | `{host}` | `{job}` |
| `aws_adopt` | `{hosts}` | `{adopted: [{host, user, key_made}], failed: [{host, error}]}` |

`sign_in` opens AWS's browser sign-in first; `aws_step` events report progress meanwhile. Without it, the key manager made by an earlier sign-in does the work.

## Daemon to daemon

Sent by the Mac's daemon to a remote, never by a client.

| method | params | result |
|---|---|---|
| `repository_set` | `{location, password, aws_key, init, env?}` | as `repository` |
| `snapshot_meta` | `{source}` | `{pinned: [ids], notes: {id: text}, added: {id: bytes}}` |
| `self_update` | `{sha256, size, offset, data, bundle?}` | `{received, restarting}` |
| `uninstall` | `{delete_backups?}` | `{}` |

- **`repository_set`** stores a repository and its secrets on the remote (`bad_request` on a daemon that keeps secrets in the Keychain).
- **`snapshot_meta`** is what the remote knows about its snapshots that the repository doesn't: pins, notes, added sizes.
- **`self_update`** sends a new daemon in pieces of at most 1 MiB, in order; on the last one the remote checks the hash and restarts on it.
- **`uninstall`** removes the remote's daemon and its state, after deleting its snapshots if asked.

## Events

| event | fields |
|---|---|
| `job_started` | `job` |
| `progress` | `job_id`, `percent` (0–1), `files_done`, `total_files`, `bytes_done`, `total_bytes`, `current`: at most one a second |
| `job_finished` | `run` |
| `source_changed` | `source` |
| `state_changed` | `state`, `job` |
| `host_changed` | `host_info`: a remote started or stopped answering, or was added or removed |
| `notice_show` | `host`, `job`: a clicked notification waiting for a TUI |
| `aws_step` | `for`, `step` (`signed_in`, `bucket`, `manager`, `user`, `key_works`), `account`, `bucket` |

## Versions

`protocol` is an integer. Adding fields, methods, events or error codes doesn't change it; removing one or changing its meaning does.
