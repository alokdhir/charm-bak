# charm-bak design

How charm-bak is put together. Why each piece is the way it is: `docs/notes.md` for what was tested on macOS and restic, `AGENTS.md` for the decisions.

## Shape

```
                    Unix socket (NDJSON)
 charm-bak TUI ───────────────────────────▶ charm-bak-daemon (this Mac) ──restic──▶ this Mac's repository
 menu bar app ─────────────────────────────▶   child of charm-bak.app          └──restic──▶ each remote's repository (reads)
                                                    │
                                                    │ mutual TLS, port 7457
                                                    ▼
                                            charm-bak-daemon (a remote) ──restic──▶ its own repository
                                              systemd, launchd or a Windows service
```

- **`charm-bak-daemon`** (Go) owns everything on its host: sources, schedules, retention, run history, pins and notes, the repository and its credentials, the job queue, and every restic call. The same code runs on the Mac and on every remote.
- **`charm-bak.app`** (Swift) is a thin shell: the menu bar icon, notifications, app updates (release builds check GitHub's latest release and install it only after asking, and only if it's signed by the same Developer ID team and notarized) and the login item. It carries the daemon inside its bundle and starts it as a child, so the daemon inherits the app's Full Disk Access.
- **The TUI** (Go, Bubble Tea) is a client of the Mac's daemon. It holds no credentials and never runs restic.
- **Remotes** are the same daemon on another host (Linux, a Mac or Windows). Each backs up on its own schedule with its own credentials, whether the Mac is on or not.

## The daemon

- **Scheduler:** every minute it asks which sources are due. A source's next run is its interval after the last run ended, so runs missed while a host slept or was off happen as soon as it's back.
- **Job queue:** one restic job at a time, because a repository locks. "Back up now" queues; it never interrupts.
- **A backup:** `restic backup --json --tag src:<id>`, then `forget` with the source's retention (pinned snapshots are never forgotten). Retention periods are restic's calendar ones.
- **Cleanup:** `prune` runs separately, weekly, between 01:00 and 05:00 (or at any hour once it's a day overdue). It locks the repository exclusively, so reads answer "busy" while it runs.
- **Integrity:** a weekly `check` that reads back a sample of the data.
- **Its own state:** SQLite beside the daemon. Daily, a copy of it is backed up into the repository under the tag `charm-bak:state`.
- **Credentials:** on a Mac in the Keychain, read through `security` for each restic process; elsewhere in owner-only files in the daemon's state directory. They reach restic through that process's environment only, never a command line or a log.

## Browsing

- Every restic call pays about a second of startup and index loading, so browsing is cached:
  - the first folder opened in a snapshot starts one listing of the whole snapshot in the background, and every later folder comes from it;
  - those listings are kept in a SQLite cache of their own (one row per folder, up to 512 MB, least recently used first out), so a snapshot opened once stays instant across restarts;
  - listing a source's snapshots warms the newest one.
- **Changes** between a snapshot and the one before it come from `restic diff --metadata` and are cached the same way: two snapshots never change.

## Sources

- A source has a name, one or more paths, exclude rules, a schedule and a retention. Unset fields inherit the host's defaults. In the repository it exists only as the tag `src:<id>` on its snapshots, so editing its paths doesn't start a new retention group.
- **The picker** is a tree over the live disk: tick what's in, untick what's out. The ticks compile to paths, anchored excludes and re-includes (`internal/backup/selection.go`). restic doesn't look inside an excluded folder, so to keep one child of an excluded folder the compiler excludes the folder's contents (`dir/*`) and re-includes the child (`!dir/child`). Names containing `* ? [ \` are escaped.
- **Patterns** that aren't one path (`node_modules`, `*.tmp`) are a list beside the picker.
- **Every source also gets** `--exclude-caches`, `--exclude-if-present .nobackup` and, on macOS and Windows, `--exclude-cloud-files`. On Windows, excludes are case-insensitive (`--iexclude`), open files are read from a shadow copy (`--use-fs-snapshot`), and paths are converted at the edges: charm-bak and the protocol use restic's `/C/...` form, restic's backup arguments and the live disk `C:\...`.
- **A backup that couldn't read some files** still made a snapshot: it's a warning (health `skipped`), notified, with every file and the reason kept beside the run for `^N`'s details.
- **Snapshots without a charm-bak tag,** and those of a source removed with its snapshots kept, show under an "untagged" pseudo-source. Nothing is hidden.

## Remotes

- **Pairing:** Add Remote shows one command to paste on the new host. It fetches an installer and the daemon from the Mac over HTTPS on port 7458, checked against the Mac's key pin, using a one-time code. The installer sets the daemon up as a service (systemd on Linux, a launchd daemon on a Mac, a Windows service with restart-on-failure, a firewall rule and restic beside it on Windows, where the command runs in an administrator PowerShell) listening on port 7457. Both sides then pin each other's key; from then on only the Mac connects, over mutual TLS.
- **Relay:** a TUI request that names a host goes from the Mac's daemon to that remote; the remote's events come back the same way, tagged with its name.
- **Reading a remote's backups:** the Mac keeps a copy of each remote's repository password and storage credentials in its Keychain, and saves the remote's repository location, sources, pins and notes whenever it answers. Snapshot lists, folder listings, previews and changes are read from the remote's repository by the Mac's own daemon, so a remote that's off or dead can still be browsed and restored from. Only changes to the remote (its sources, schedules, a backup now) need it to answer.
- **Updates:** the app carries the daemon for Linux and Windows (amd64, arm64) and the Mac-remote bundle. Each time the Mac connects to a remote whose build differs, it sends the new one over the paired connection; the remote checks the hash, replaces itself and restarts in place (on Windows by renaming the running executable aside and letting the service manager restart it). Windows remotes also run `restic self-update` weekly, since their restic is a copy no package manager updates.
- **Retry:** a remote that isn't answering is tried again every few seconds.
- **Removal:** taking a remote away uninstalls its daemon there and unpairs it, optionally deleting its snapshots first; if that deletion fails, nothing is uninstalled.
- **AWS keys:** for S3, setup can sign in to AWS once and make the bucket, a limit no host's key can exceed, a key manager (kept in the Mac's Keychain, able only to manage users under IAM path `/charm-bak/` within that limit) and each host's own user, limited to its folder. Keys charm-bak made are rotated every 90 days, or on demand: a second key, the host moved onto it and checked, the old key deleted, nothing changed if a step fails. Keys from before (a `charm-bak-<host>` user elsewhere) can be adopted with one sign-in for every host waiting. Removing a host with its backups deletes the user charm-bak made for it.

## Socket protocol

Newline-delimited JSON over a Unix socket that only its owner can open. Requests and replies are matched by `id`; events arrive on a connection that subscribed. The contract, with an example of every method and event, is [protocol.md](protocol.md) and `testdata/protocol/`.

## Behind the protocol

What the daemon does for the methods whose wire shape is in [protocol.md](protocol.md).

**Reading**
- `hello` isn't enforced; a connection that only subscribes may skip it.
- `ls` with `"live"` skips entries that vanish mid-listing. `dump` caps `max` at 1 MiB (also when it's 0 or absent) and guesses `binary` from the first bytes. `changes` comes from `restic diff --metadata` and is cached: two snapshots never change. A folder's path in it ends in `/`; touched folders aren't listed.
- `restore` keeps each path's place below the deepest folder the paths share (`/a/b/f.txt` to `/tmp/x` makes `/tmp/x/f.txt`), so `"original"` puts things back where they were. restic makes a missing target; `always` still skips files whose contents match.
- `cancel` stops restic with SIGINT, which lets it remove its lock and keep what it finished.
- `RepositoryInfo` describes credentials by where they come from ("Keychain charm-bak-repo / studio"); a password command that isn't the usual Keychain lookup isn't shown at all, since it could contain the password.

**Settings**
- `defaults_set` sends `source_changed` for every source, since the ones that inherit now show and run on the new values.
- `source_rewrite` runs `restic rewrite --forget --tag src:<id> --exclude …` (each changed snapshot is replaced by one whose `original` is the old ID), moves notes and pins to the replacements, then prunes. It doesn't change the source's own excludes. The menu bar app notifies when it finishes.
- Before it, `dry_run` with `background` counts the snapshots that have the paths, as a `count` job beside the queue: it takes no lock, so backups go on. Its run records how many and an estimate for the rewrite: the count's own length (both walk the same folders) plus how long the last rewrite on that host took to free the space (180 s before the first). The menu bar app notifies when it finishes, and the question is asked from there, in an open TUI or from `^N`.
- Reads aren't refused while a `prune` or `rewrite` runs. They take no lock, so one can rarely fail (its snapshot was just replaced, or an index file just deleted); the daemon answers that with `busy` and the job, and the TUI reads it again when the job ends.
- `repository_probe` runs on the host that will use the location (its network, drives and keys) with restic `cat config`; it stops at restic's first retry, so a wrong key answers in a second or two. A location under `/Volumes/<drive>` whose drive isn't mounted fails with "The drive … isn't connected." rather than restic making the folder on the startup disk.
- `repository_setup` on a Mac puts the secrets in the Keychain (`charm-bak-repo/<host>`, credentials as `charm-bak-env/<host>`); a remote gets them through `repository_set`, and the Mac keeps the same copy. Without `init`, the password must open the repository there (checked first).
- `repository_set` writes `repo-password`, `aws` (`KEYID:SECRET`) and `credentials` (JSON) as 0600 files in a 0700 state directory, then inits or checks the repository, drops caches and sends `state_changed`. restic reads the password file itself (`RESTIC_PASSWORD_FILE`). `busy` while a job runs.

**Hosts**
- `pair_start` makes a one-time code (10 minutes, single use) and serves, on port 7458 with the daemon's identity key: the install script (`/i/<code>`), the daemons (`/d/<code>/<arch>`, and a Mac remote's bundle as a tar.gz under `/m/`) and the pairing call (`POST /p/<code>`, where the remote presents its key in the TLS handshake). The command is `curl -fsS --pinnedpubkey '<pin>' -k https://<lan ip>:7458/i/<code> | sudo sh`: `-k` because the certificate is self-signed, and the pin is the check (curl enforces it even with `-k`; `TestPairing`). A new `pair_start` replaces one in progress.
- `host_repair` serves the same script minus pairing: it reinstalls the daemon (a Mac's whole bundle) and its service, leaving the state directory (database, identity key, secrets, pairing) alone.
- `host_set` takes `host` or `host:port` (7457 if omitted), reconnects at once and sends `host_changed`. The pin doesn't change, so another machine at that address is still refused.
- `host_remove` sends `uninstall`, then unpairs. A remote that doesn't answer is unpaired anyway and `message` gives the commands to run there, unless `delete_backups` (only the remote can delete them: `host_unreachable`). A remote that answers with an error stays paired. With `delete_backups` the Mac also drops its Keychain copies of the remote's secrets and deletes the AWS user charm-bak made for it.
- `uninstall` pauses, cancels jobs and, with `delete_backups`, forgets the remote's own snapshots (its sources' and `charm-bak:state`; other hosts' in a shared repository stay) and prunes, all before replying; if that fails nothing is uninstalled. Then it disables and deletes its service, executable and state directory, and exits. The repository stays.
- `access_settings` reveals the bundle in Finder and opens System Settings at Full Disk Access in the logged-in user's session (`launchctl asuser`); `bad_request` off macOS or with nobody logged in. `full_disk_access` in `status` is whether the daemon can open the system TCC database.
- `self_update`: whenever the Mac connects to a remote whose `build` differs from the daemon it carries for that OS and CPU, it sends it, once per run in each form. The remote stages the pieces beside its executable, checks the SHA-256 on the last one, renames it over its executable and re-execs after a clean shutdown (exit 75 if exec fails, for the service manager to restart it). `busy` while a job runs; out-of-order pieces or a bad hash change nothing. A Mac remote running from its bundle (`bundle`) gets the whole bundle as a tar.gz, unpacked beside its own and swapped in, so the Info.plist and signature follow; one that isn't is reinstalled with Add Remote instead. The Mac's own daemon refuses: it ships inside the signed app.
- `notice_show` is kept two minutes; `notice_take` hands it to one TUI.

**AWS**
- `aws_keys` with `sign_in` runs `aws login` (browser sign-in into a temporary config folder, never `~/.aws`; up to 10 minutes) and with those credentials: makes the bucket if missing (`charm-bak-<account id>` by default; private, SSE-S3, a lifecycle transition to Intelligent-Tiering, nothing that expires or archives), the managed policy `charm-bak-boundary-<bucket>` (that bucket only: the most any host's key can do), and the key manager, IAM user `charm-bak-manager` with no S3 access that can only create, change and delete users at path `/charm-bak/` and only with that boundary (`iam:PermissionsBoundary` conditions, IAM's documented delegation pattern). Its key goes into the Keychain (`charm-bak-aws/manager`). Each sign-in adds its bucket to those the manager serves.
- Either way the host gets IAM user `charm-bak-<host>` at `/charm-bak/` with the boundary and an inline policy for `<bucket>/<host>/` only; old keys are deleted and the reply waits until the new key works (IAM is eventually consistent). A same-named user charm-bak didn't make is refused.
- `key_rotate` queues a `rotate` job: the manager makes a second key, the host is moved onto it and checked, this Mac's copy follows, the old key is deleted; any failure deletes the new key instead. Keys charm-bak made are rotated at 90 days on their own; a busy or offline host is tried again within the hour (the run is `cancelled`).
- `aws_adopt` takes over keys charm-bak didn't make, all with one sign-in: the key's user must be `charm-bak-<host>`; it moves to `/charm-bak/` with the boundary and the folder-only policy, this Mac's copy becomes the credentials item, and the key is recorded with its real creation date so it's rotated from then on.

## Not done

- **Mounting a snapshot as a drive:** `restic mount` needs FUSE, which on macOS means macFUSE.
- **Object Lock or other immutable storage,** and several repositories per host.
