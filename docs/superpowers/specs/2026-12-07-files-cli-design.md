# files CLI: Design

**Date:** 2026-12-07 (written 2026-12-10)
**Status:** Approved 10.12.2026

## Goal

A single-binary CLI, written in Go, that lets AI agents (and humans) fetch documents from a
company's file storage, edit them as local copies, and write them back without ever silently
overwriting a change a person saved. Runs on Linux, macOS and Windows with no runtime
dependencies. Public, MIT license. Binary name: `files`.

One command surface in front of several storages: Nextcloud first, then kDrive (Infomaniak), then
SharePoint and OneDrive (Microsoft Graph), more later. Same commands, output and error contract for
all of them.

The same binary serves three settings:

- **Standalone:** someone installs it, signs in to their storage, and points the agent of their
  choice at it.
- **Managed hosts:** servers and agent hosts without a browser or desktop keychain.
- **Behind a credential-injecting proxy:** sandboxes where a trusted proxy adds the credential and
  the process itself must never hold one.

## The promise

**files never overwrites a change a person saved.** Every write carries a precondition on the
version the copy was pulled from, every move and every new item refuses to land on an existing one,
and a write whose reply got lost is cleared up before anything else happens.

Where the storage reports an open edit (co-authoring, an online office editor, a lock, a
check-out), files does not write and says so (`locked`). Unsaved work in a document a person has
open cannot be protected when the storage does not report the open editor. README and
`docs/agents.md` say exactly this.

## Requirements

- **One model everywhere:** pull, edit a copy, push with a precondition. No mount, no background
  service, no sync daemon.
- **Agent-first UX.** Results on stdout, one line of JSON per error on stderr, stable exit codes and
  error kinds an agent can branch on without parsing prose.
- **The rule about writing is enforced by files itself, in three places,** not by each adapter on
  its own: the adapter interface, a shared network layer, and a shared conformance suite.
- **Never lose local work.** No command deletes or replaces a modified or new local file.
- **No raw escape hatch.** There is no `files api`: a raw request would be the way around the
  safeguards.
- **Deleting stays with people.** files has no delete.
- **No secrets in the repository, no customer data, no details of any platform** that runs files
  in proxy mode.

## Architecture

```
cmd/files                 entry point
internal/cli              cobra command tree, output, exit codes, registry
internal/engine           the commands on one account: pull, push, drop, mkdir, mv, status, info
internal/copies           local side: copies, state records, journal, scratch, free space
internal/adapter          the adapter interface, Entry, Capabilities, Op
internal/adapter/fake     in-memory backend for tests
internal/adapter/conformance  the shared test series every adapter passes
internal/adapter/<name>   nextcloud, kdrive, sharepoint
internal/guard            http.RoundTripper that refuses unprotected writes
internal/names            NFC, case folding, reserved names, scratch files, side names
internal/config           accounts, modes, config file
internal/syncdir          recognising sync client folders
internal/errs             the error contract
internal/i18n             messages in English and German
internal/lockfile         cross-process lock (O_EXCL)
internal/log              redacting request log
```

All adapters are built into the one binary, under `internal/`. There is no CLI per storage, no
adapter as a program on the `PATH` and no public Go package: only inside one binary can files
enforce the writing rule itself, an adapter is a few hundred KB of HTTP code, and a public package
would be an API to maintain. The interface is cut so that an `exec` adapter speaking a protocol
over stdio could be added later, if someone outside wants to write one. Single storages can be left
out with build tags (`no_kdrive`).

### Access modes

`FILES_MODE` is `local` (default) or `proxy`. It is set, never guessed.

- **local:** files holds the credential itself, per account in the OS keychain or in a `0600`
  file. Nextcloud via Login Flow v2, kDrive via a personal API token (OAuth later), Microsoft via
  `m365 auth token` when `m365` knows the account, else its own sign-in.
- **proxy:** files holds no credential. It talks to a proxy that adds it; see `docs/proxy.md`. The
  accounts come from `FILES_CONFIG`, a file without secrets that files only reads. The full build
  in proxy mode never sets `Authorization`, reads no credential store and never calls `m365`.

The build tag `proxyonly` produces a binary without keychain, MSAL or any sign-in code. It is
always in proxy mode, whatever `FILES_MODE` says. A test checks its dependency list.

## The adapter interface

```go
type Adapter interface {
    Capabilities() Capabilities
    Stat(ctx, path) (Entry, error)
    List(ctx, dir, cursor) ([]Entry, string, error)
    Search(ctx, Query) ([]Entry, bool, error)            // bool: more hits than the limit
    Download(ctx, path, w io.Writer) (Entry, error)      // Entry describes exactly the bytes written
    Replace(ctx, path, base Entry, body Body) (Entry, error)
    Create(ctx, path, body Body) (Entry, error)
    Mkdir(ctx, path) (Entry, error)                      // only where the name is free
    Move(ctx, src Entry, dst string) (Entry, error)      // never onto an existing item
    Reconcile(ctx, Op) (outcome string, Entry, error)    // what became of an op without reply
    Abandon(ctx, Op) error                               // clean up a left-over upload
}
```

There is no write without a precondition in this interface. `Move` covers rename (same folder) and
move (other folder).

- **`Entry`** carries path, kind, size, modified time, an opaque `version`, the storage's `id` where
  it has one, a content `hash` (`{alg, value}`, where the storage gives one: Graph quickXorHash,
  kDrive xxh3), `web_url`, and what the storage optionally knows: last editor, an open edit or lock
  (`editing`), permissions, whether the item is a root that never moves, and its top-level folder.
- **`Download` returns the version of the bytes it wrote.** If the version comes with the same
  response (an ETag on the GET), fine. Otherwise the adapter reads it before and after the download
  and accepts the copy only when both match; else it tries once more, then `busy`,
  `version_unstable`. Otherwise a copy could carry old bytes with a new version, and a later push
  would overwrite silently. Where the version hangs on a timestamp in seconds, the adapter compares
  the hash as well where the storage has one, and otherwise waits out the second.
- **`Replace` gets the whole base entry,** not only the version. Where the storage writes by id
  (kDrive, Graph), the adapter first checks that the file still sits at the expected path, else
  `gone`. The same holds for the parent folder of `Create`, `Mkdir` and the target of `Move`: if
  the remembered folder id is no longer at the expected path, the adapter drops the mapping,
  resolves the path again, and ends with `no_folder` if the path is gone. The path-to-id mapping is
  a cache, never the truth. With Graph, the cTag decides whether the content changed; the write
  uses `If-Match` on the freshly read eTag, so SharePoint rewriting Office files does not cause a
  conflict that never resolves.
- **A write returns the entry of its own bytes.** `Replace`, `Create` and `Move` return the entry
  the storage reported in the reply of that very write. Where the reply carries no version (a WebDAV
  `MOVE` may not), the adapter may read the entry afterwards, but accepts it only when id, size and
  hash (or size and SHA-256 after a download) match what was written; otherwise it returns an entry
  with an empty version, files keeps the old base for that copy and the next `pull` decides. For a
  `Move`, "what was written" means id, size and hash equal to the source entry. For a `Create`
  there is no old base: files writes no record, the file stays `new`, and its next push ends with
  `exists`, which the agent resolves like `changed`. The entry `Reconcile` returns for an arrived op
  falls under the same rule. A version read later could belong to a person's save in between and
  would make it the base.
- **`Replace` and `Move` honour open edits.** Where the storage reports an open edit, a lock or a
  check-out on the target (or the source of a move), they end with `locked` and write nothing.
- **`Body`** is repeatable (`io.ReaderAt` with a size), so a failed chunk can be sent again.
- **Every upload and every reorganisation is journalled first** (`.files/ops/<id>.json`), including
  `Create`, `Mkdir` and `Move`. Without a reply, `Reconcile` finds out on the next call what
  happened: whether the own bytes arrived (hash, or size and SHA-256 after a download), whether the
  folder exists, whether the item is at the old or the new place. A `Replace` or `Move` is recognised by the
  item's id; a `Create` by path plus size and hash, a `Mkdir` by path and kind. So an own `Create`
  never becomes a false `exists` and an own `Move` never a false `gone`. "Not arrived" is final only
  once a slow request can no longer land: for a chunked upload once `Abandon` has succeeded (the
  upload folder or session is gone); for `Mkdir`, `Move` and single-request uploads once the request
  timeout (240 s) has passed since the op's `started`. Until then the op stays in the journal and
  every command on that path ends with `outcome_unknown`, so no second write goes out in that window. If `Reconcile` fails, every command on that
  path ends with `outcome_unknown` until it succeeds. `Abandon` cleans up per storage: upload folder
  (Nextcloud), session (kDrive), upload session (Graph).
- **Chunked upload only where the final step checks the precondition.** Nextcloud: yes (measured).
  kDrive and Graph: to be measured. Where it does not check, the adapter writes files only up to the
  single-request limit and refuses larger ones (`refused`, `too_large`).
- **`Capabilities`** says what an adapter can do: content search, last editor, visible open edits,
  largest single upload, chunks, hash algorithm, and its known residual risk. Commands ask
  `Capabilities`, never the storage's name.

**Every adapter names its residual risk.** An adapter that cannot enforce the precondition is not
built. A known gap that remains (Nextcloud: two writes in the same second with the same size) is
documented in `docs/backends.md` and at `Capabilities`.

## The network layer (`internal/guard`)

Every HTTP adapter sends through one `http.RoundTripper`. Each adapter registers every route it
uses (method and path pattern) with its kind. A request to an unregistered route is refused. The
rule hangs on the kind, never on whatever header happens to be present:

| Kind | Requires | Examples |
|---|---|---|
| `read` | nothing | GET, PROPFIND, SEARCH |
| `replace` | a precondition on the target: `If-Match` with a real tag, or a WebDAV `If` whose resource is the `Destination` (or the URL); `Overwrite: F` is also accepted | Nextcloud `MOVE …/.file` with `If: <dest> (["etag"])`; kDrive upload with `If-Match`; Graph with `If-Match` |
| `create` | protection of an existing target: `Overwrite: F`, `If-None-Match: *`, `conflict=error` or `conflictBehavior=fail` | Nextcloud `MOVE …/.file` with `Overwrite: F`; kDrive `conflict=error`; Graph `conflictBehavior=fail` |
| `move` | always protection of the target; a precondition on the source is never enough | Nextcloud `MOVE` with `Overwrite: F`; Graph `PATCH` with `conflictBehavior=fail` |
| `mkdir` | `MKCOL`, or `conflictBehavior=fail` | Nextcloud `MKCOL`; Graph `POST …/children` |
| `staging` | nothing; only the adapter's own upload area | Nextcloud chunks under `/uploads/` |
| `native_no_overwrite` | nothing, but the route must be marked proven by a passed conformance case against the real storage | kDrive `rename`, kDrive `directory` |

For `MOVE` and `COPY` on a `replace` route, `If-Match` does not count (it tests the source):
only `Overwrite: F`, or a WebDAV `If` with exactly one tagged list whose resource is the
`Destination` (lists in an `If` are alternatives, so a second list could open the door). One route
has one kind: the Nextcloud final `MOVE` is registered as `replace` and serves new files as well,
because `replace` also accepts `Overwrite: F`, which is stricter.

Always refused: `Overwrite: T`, a `MOVE` or `COPY` without `Overwrite` (WebDAV then means `T`)
except on a `replace` route with a valid `If`, `conflictBehavior=replace`, and any path with a
`.` or `..` segment or an encoded `/` or `\`, because `staging` routes check nothing else. A `read`
route that uses `POST` (a search body) must have a check function that confirms the request only
reads. The kinds `read` and `staging` are additions to the plan, which listed only the writing
kinds. In proxy mode any
`Authorization` header is refused. A refusal ends with `refused`, `no_precondition` before anything
leaves the process. A test checks that every adapter sends through the guard. A route check that a
header cannot show (a field in a JSON body) is a per-route check function.

## The conformance suite

`internal/adapter/conformance` runs against the fake of each adapter and, with `FILES_LIVE=1`,
against the real storage: a person changes the file after the pull, a person saves during the
download, two names that differ only in case, a lost reply, a file renamed after the pull, a save
through a temp file (new inode), a move onto an existing target, onto a target that differs only in
case, a move of a file a person just renamed, a parent folder renamed after the pull, a new folder
with an existing name, and, where the storage reports open edits, a replace and a move of a file
open in an editor (`locked`, nothing written).

## Local copies

### Where copies live

Per account under `copies`, default `~/Files/<account>` on a computer and `/files/<account>` in
proxy mode. Two accounts may not overlap. State lives under `<copies>/.files/`:

```
.files/state/<key>.json   one record per copy
.files/ops/<id>.json      the journal
.files/tmp/               scratch for downloads, snapshots, atomic writes
.files/account.lock       the account lock
.files/connection.json    remembered stop, lockout or throttle
.files/revision           proxy mode: the connection revision (see docs/proxy.md)
.files/account.json       remembered per account: invalid_names of the last pull
.files/ids.json           path-to-id cache (storages that work with ids)
.files/budget.json        request budget shared by all processes (kDrive), under its own lock
```

**Sync folders are refused, on a best-effort basis.** files resolves links, walks up looking for
traces of a sync client (`._sync_*.db`, `.owncloudsync.log`, `.dropbox`, OneDrive's
`desktop.ini`, `~/Library/CloudStorage`, `~/Library/Mobile Documents`, iCloud Desktop and Documents,
conventional folder names, Known Folder Move on Windows) and, where possible, reads the clients'
configuration, then refuses with `refused`, `sync_folder`. Checked on every command
that writes, locally or remotely. The README says the check is not complete.

**The state protects against mistakes, not intent.** An agent with a shell can rewrite `.files/`.
`SECURITY.md` says so. In a sandbox the proxy is the boundary.

### Records

A record holds the remote path exactly as the storage spells it (bytes and case, for addressing
the storage), the base `Entry`, the SHA-256
and size of the local bytes as pulled or pushed, the local modification time as written (a
shortcut that spares hashing an untouched file), `pulled_at`, `checked_at` (last compared with the
storage) and the account. The modification time is only a shortcut for
counting (`status`): before files replaces or deletes a local file (`pull`, `drop`, `--theirs`), it
hashes the file, and it distrusts the shortcut when the file's mtime is not clearly older than the
record. Records are keyed by the folded name, so two names that fall together on
a case-insensitive file system share one key and the second is recognised as a twin.

**Which copy belongs to which original is decided by the path, never by inode.** Word, many
editors, `os.replace` and agent tools save through a temp file and get a new inode on every save; a
restarted container sees new inode numbers for every file; file systems reuse the number of a
deleted file. A copy whose path is missing is found again by size and SHA-256: if exactly such a
file without a record exists under the same root, it counts as renamed locally (`local_rename`).
Renamed and changed, it is a new file and a missing copy; `status` names both.

### Local states

`none`, `clean`, `modified`, `new`, `missing`, `unknown` (a twin), `other_account`. With the
storage asked: `behind` (clean, but the storage moved on) and `conflict` (modified, and the storage
moved on).

### Writing to disk

Downloads go to `.files/tmp/`, are `fsync`ed, their size checked against the entry, then placed,
then the record is written. **Right before placing, files classifies the local file again** (by
hash): if it changed since the plan for this pull was made, the download is discarded and the
result is `kept` (the copy is modified) or `changed`. A file that must not exist (a new copy, a side
file, a moved copy's target) is placed exclusively, with `link` or `O_EXCL`, never with a plain
rename; a taken name ends with `refused`, `local_target_taken`. This holds for `(remote)` and
`(mine)` alike, and for a local move finished from the journal (`renameat2` with
`RENAME_NOREPLACE` is not available everywhere). Without `fsync` a full network file system may
report nothing and leave an empty file. Every command that takes the
account lock first clears leftovers in `.files/tmp/` and abandoned uploads of the own account; a
command without the lock never touches `.files/tmp/`.

### Locks

One exclusive lock per account (`lockfile`, O_EXCL with stale takeover) for the length of every
command that writes locally or remotely. A second call waits up to 30 seconds, then ends with
`busy`, `copy_locked`. The holder touches the lock file every 30 seconds; a lock untouched for
five minutes counts as abandoned and is taken over. So a long pull keeps its lock while alive, and a
crashed one frees it soon. Because a suspended holder (a laptop asleep, a paused container) can
resume after a takeover, the holder checks that the lock still carries its nonce before every
local placement and every remote write, and ends with `busy`, `copy_locked` if it does not.

The plan foresaw a shared account lock for `pull` and `push` plus a lock per copy. One exclusive
lock is simpler and safe; it serialises two calls on the same account. Revisit when real use shows
parallel calls per account.

## Names

- Names files creates go to the storage in Unicode NFC. Local names and the fold key are NFC
  (plus case folding for the key). A remote name in another form (an NFD name written by a Mac
  client) stays as it is for addressing the storage: the record keeps its exact spelling, the copy
  gets the NFC name. Arguments are NFC; where the NFC path does not exist, files resolves it segment
  by segment to the exact remote spelling, listing each parent and comparing NFC. `path` in every
  result is the NFC form, the one the agent uses; `--json` adds `remote_path` with the exact spelling
  where it differs.
- **Every local path stays inside the copies root.** A remote name with `\`, a `.` or `..`
  segment, or a control character is never written locally (`invalid_name`, `encoding`).
- `pull` detects two remote names that fall together on a case-insensitive or normalising file
  system (APFS, NTFS). It keeps the one that already has a copy, else the first by bytes, so every
  pull keeps the same one; the other is reported (`invalid_name`, `collision`) and not fetched.
- `mv` and `mkdir` list the target folder first and compare folded. Another entry with the same
  folded name ends with `invalid_name`, `collision`, even where the storage itself is case
  sensitive. A rename that only changes case is not a collision.
- **Windows rules:** reserved device names, a trailing dot or space, the characters `<>:"|?*` and
  a path longer than the platform allows are `invalid_name`, `reserved`. They apply to local names
  only on Windows, so a Nextcloud file with `:` can be pulled on macOS and Linux. Names files creates
  in the storage (`push` of a new file, `mkdir`, `mv`) are checked against them on every system, so
  the storage stays usable from Windows. A file a program holds open ends with `local_busy`.

**What `push` never takes along:** `.files`, side files, copies of another account, and a built-in
list of scratch files: `~$*`, `.~lock.*#`, `*.tmp`, `.DS_Store`, `Thumbs.db`, `desktop.ini`, `._*`,
`*.swp`. Other names with a leading dot only when named explicitly.

**Side files** are named `<stem> (<label>)<ext>`: `(remote)` and `(mine)` in English, `(Ablage)`
and `(meine)` in German, chosen by the language. All four labels are recognised in either language.
**A side file is a file with such a name and no record.** A file with such a name that has a record
is a copy of a real document of that name and is treated like any copy. Side files never go out and
count against the copies budget. The copy's record keeps the SHA-256 of its storage-side file.
`files drop` removes a storage-side file (`(remote)`, `(Ablage)`) also inside a dropped folder while
it still has that hash, because the storage holds the same bytes; an edited one is removed only when
named explicitly, else `refused`, `modified_copy`. A `(mine)` or `(meine)` file
holds the agent's work not yet redone: `drop` removes it only when it is named explicitly.

## Configuration

`<os.UserConfigDir()>/files/config.json` (`0600` in a `0700` folder, written through a temp file
and rename). `FILES_CONFIG` names another file; in proxy mode it is required.

```json
{
  "default_account": "firma",
  "lang": "de",
  "accounts": {
    "firma": {
      "backend": "nextcloud",
      "server": "https://cloud.example.ch",
      "login": "daniel",
      "copies": "~/Files/firma",
      "policy": { "read_only": false, "allow_move": true, "max_copies_bytes": 0 }
    },
    "kunde": {
      "backend": "sharepoint",
      "login": "daniel@example.ch",
      "auth": "m365",
      "m365_account": "daniel",
      "libraries": ["OneDrive", "site:example.sharepoint.com:/sites/Projekte|Dokumente"],
      "copies": "~/Files/kunde"
    }
  }
}
```

The account is chosen by `--account`, then `FILES_ACCOUNT`, then `default_account`, then the only
account. Environment: `FILES_MODE`, `FILES_CONFIG`, `FILES_ACCOUNT`, `FILES_READ_ONLY=1` (only
`read` commands), `FILES_LANG`, `FILES_ALLOW_CUSTOM_BASE=1` (credentials to an address other than
the account's own; tests only), `FILES_CONFIG_DIR` (the folder of `config.json`, for tests and
managed hosts). Language: `lang`, then `FILES_LANG`, then `LANG`.

`policy.max_copies_bytes` caps the bytes of all copies of an account. A pull that would exceed it
fetches nothing and ends with `refused`, `copies_budget`, naming the size of the pull and the free
budget. No cap by default; a platform sets one in its accounts file.

Paths are always relative to the account root (`Brand/Offer.docx`, for SharePoint
`Projects/Offer.docx` with the library first). Where a storage works with ids, the adapter
translates and keeps the mapping in the state. The agent never needs an id; `--json` shows it.

## Authentication (local mode)

| Storage | `files auth login` | Stored | `files auth logout` |
|---|---|---|---|
| Nextcloud | Login Flow v2: files opens the browser and polls until the app password arrives; without a browser it prints the address. The app password is named "files CLI on <host>" | app password | revokes the app password (`DELETE /ocs/v2.php/core/apppassword`) and deletes it |
| kDrive | `--token-stdin` with a personal API token (scope `drive`); OAuth with PKCE later, through its own public app, once the rate limit is known not to be per app | token | deletes locally and says where to revoke the token |
| SharePoint, `auth: m365` | none: `m365 auth login --account <m365_account>` with the "files" function | nothing, the token lives only in memory for one call | points to `m365 auth logout` |
| SharePoint, `auth: own` | MSAL as in `m365`: browser with PKCE, else device code, first `organizations`, then pinned to the tenant | files' own MSAL cache, own lock | removes every entry of the account |

**The Microsoft path is chosen once and recorded.** `files auth login` for a SharePoint account
takes `m365` when `m365` is installed and knows `m365_account`, else `own`, and writes `auth: m365`
or `auth: own` into the account. It changes only with `files auth login --via m365|own`; an `m365`
installed later changes nothing. With `auth: m365` files checks every token's `upn` and `tid`
against the account, else `auth`, `reconnect_required`.

**Via `m365`:** files calls `m365 auth token --account <a> --scopes <…> --json` by its resolved
absolute path (or `m365_bin`), checks the minimum version with `m365 version --json` first, and
keeps the token in memory for this call only. Limit, stated openly: the token carries every right
that person and app have been granted, mail included, if the same app is consented for mail. Whoever
does not want that uses `auth: own` with their own `client_id`. README and `SECURITY.md` say so.

Signing in is for people, never agents. A sign-in with another login than configured stores
nothing, revokes where possible and names both. No credential as an argument.

**Storage** as in `m365`: keychain, secrets encrypted (AES-GCM) in a file, or the file alone with
`0600`; `storage: auto | keychain | file`. The code is copied from `m365-cli` and adapted, no shared
library. The own Microsoft sign-in uses the public app registration of `m365` by default (client
id set with `-ldflags`), so one admin consent covers both tools; `client_id` on the account replaces
it. `go install` builds without client ids; the README says so.

**Credentials go only to the account's storage:** in local mode only over HTTPS to the account's
`server` (Nextcloud), to `api.infomaniak.com` (kDrive) or to `graph.microsoft.com` (SharePoint). No
redirects are followed, except a measured one for content (Graph: 302 to the tenant's SharePoint
host), and then without `Authorization`.

## Command surface

| Command | Class | What it does |
|---|---|---|
| `search <text> [--in <folder>] [--content]` | read | storage search with the account's rights, at most 50 hits; `--content` only where `Capabilities` allows |
| `ls [<folder>]` | read | one level: name, kind, size, modified, and for items with a copy its state and `checked_at` |
| `info <path>` | read | size, modified and by whom, writable, open edit, copy state, `checked_at`, `web_url` |
| `pull <path>... [--side \| --theirs] [--dry-run]` | read | fetches files or folders as copies |
| `push <path>... [--new]` | write | writes modified copies back, only with a precondition |
| `drop <path>...` | read | removes unchanged copies and their state; never a modified or new one; changes nothing remotely |
| `mkdir <folder> [--parents \| -p]` | write | creates a folder, never over an existing one |
| `mv <source> <target>` | write; `move_folder` with `--force` for a folder (v0.2.0) | renames or moves inside one top-level folder, never onto an existing item; copies move along; a target ending in `/` is a folder |
| `relink <copy> <new path>` (v0.2.0) | write | attaches a copy to where a person moved its original, only for the same item id |
| `status [--local]` | read | modified, new, unknown, conflicts, connection, per account |
| `auth login\|status\|logout` | none | `auth status` works everywhere and without network, and names mode, storage, sign-in path (`m365` or `own`) and connection state; login and logout only in local mode, else `refused`, `proxy_mode` (full build) or `proxyonly_build` |
| `init` | none | interactive setup of an account; needs a terminal; local mode only, else `refused`, `proxy_mode` or `proxyonly_build` |
| `config set\|unset\|path`, `accounts`, `commands --json`, `version` | none | as in `m365` |

`policy.read_only` or `FILES_READ_ONLY=1` allows only `read`. `policy.allow_move: false` disables
`mv` (default `true`). `commands --json` publishes the registry; a test checks that it matches the command tree.

### pull

- Checks free space (sum of downloads plus a 1 GiB reserve, `no_local_room`) and the copies budget
  before loading anything. Loads at most four files at once. Does not reload a copy that is current
  and unchanged (`unchanged`, `checked_at` updated). An interrupted pull resumes on the next call,
  because fetched copies stay.
- A modified copy whose base is still current stays (`kept`). If the storage moved on:
  - without a flag: `changed`;
  - `--side`: the storage's version goes next to the copy as `(remote)` and becomes the copy's new
    base; the record's SHA-256 and size are those of the storage's version, so the copy reads as
    `modified`. The agent merges, drops the side file, then pushes; meant for text. A second
    `--side` while the old side file exists ends with `local_target_taken`: drop it first. An agent
    that decides to take the person's version after all copies the side file over the copy and drops
    the side file (`pull --theirs` would answer `kept`, since the base is already current);
  - `--theirs`: the local copy moves to `(mine)`, the storage's version becomes the copy. The agent
    redoes its change in the new copy; meant for Office files.
- A local file without a record where the storage has one: `exists`, or with `--theirs` the same
  as above.
- `--dry-run` reports the number of files and bytes and loads nothing.

### push

- Writes back a snapshot of each modified copy (copied to `.files/tmp/` first, so an editor saving
  during the upload cannot mix versions): `Replace` against the copy's base.
- **On a folder, only modified copies go out.** New files only when named one by one or with
  `--new`. Agents leave working files next to a document (an unpacked `.docx`, a script) and
  deleting in the storage is for people. The answer reports how many new files were skipped
  (`skipped_new`).
- A new file that is a copy renamed in the shell (same size and SHA-256 as a missing copy) is
  refused (`local_rename`), pointing to `files mv`.
- `push` creates no folder; if the parent is missing, `no_folder`, pointing to `files mkdir`.
- Before a `Create`, `push` lists the parent and compares folded, like `mkdir` and `mv`: a new
  `Offer.docx` next to a remote `offer.docx` ends with `invalid_name`, `collision`.
- **A copy with an unmerged side file does not go out.** While a storage-side file
  (`<name> (remote).<ext>` or `<name> (Ablage).<ext>`, without a record) exists next to a copy, `push` refuses that copy (`refused`, `unmerged_side`): after `pull --side` the base is
  the person's version, and pushing before merging would replace their change with a valid
  precondition. The agent merges, removes the side file with `files drop`, then pushes.
- A new file whose name is taken in the storage ends with `exists`; the agent handles it like
  `changed` (`pull --theirs`, redo, push).
- The snapshot is checked: if the local file's size or mtime changed while it was copied (an editor
  writing in place), the copy is not pushed (`local_busy`, `open_file`).
- Before anything else, the journal is reconciled: a write that arrived without a reply reports
  `already_written`.
- **Giving up a copy.** After `gone`, or once the agent has redone its work elsewhere (at
  `new_path`, under a new name), it removes the local file and runs `files drop <path>`: for a
  missing copy, `drop` deletes the record and its conflict mark. Only removing a file by hand is
  needed, so letting go of local work is always a deliberate step.

### mkdir and mv

- Never onto an existing target (`exists`), and no twin (`invalid_name`, `collision`).
- A source that does not exist ends with `not_found`; `gone` is only for a source the agent has a
  copy of and that a person moved or deleted since.
- `mkdir -p` on an existing folder succeeds and creates nothing, like the shell.
- `mv` reads the source right before (`Stat`). If there is a copy, the move carries its base version
  as a precondition; where the storage moves by id, the adapter checks the id still sits at the
  expected path. A source with an open edit ends with `locked`.
- Never moved: the account root, a team folder, a library, a share's folder, kDrive's "Common
  documents" and private folder (`refused`, `root`).
- Only inside one top-level folder (library, team folder, share, private area): else `refused`,
  `cross_root`.
- Moving a folder needs `--force` and arrives in v0.2.0; until then `refused`, `not_yet`, with or
  without `--force`. From v0.2.0, without `--force`: `refused`, `force_required`, with the number of entries only where the storage gives it
  without a walk.
- The copy and its record move along. The local target must be free (`local_target_taken`). First
  the storage, then local, both journalled. If the local step fails after the storage moved, the
  journal holds an open local move that every command touching the subtree finishes first
  (`local_busy`, `pending_local_move` until it succeeds).
- **A person moved it:** `push` ends with `gone`, `moved`, with `details.new_path` where the
  storage knows it (by id); this is in v0.1.0. In v0.2.0, `relink` attaches the copy there, only for the same id and a free local
  path; the base stays, so a person's change still ends the next push with `changed`.
- `mv` prints the old and new path and `web_url`, so the agent can tell the person.

## Output

Results on stdout: text for people, or `--json` with `schema_version: 1` as the first field. New
optional fields may appear under the same version.

Multi-path commands give one result per path: `path`, then `result` (`ok`, `unchanged`,
`already_written`, `kept`, `skipped`) with an optional `state` (`kept` carries
`state: modified`), or `kind` and `reason`, plus `web_url`, `side` and `details`
where they apply. Every answer that touches a document carries its `web_url` (Nextcloud
`https://<server>/f/<fileid>`, Graph `webUrl`, kDrive the app link), also without `--json`.

## Errors and exit codes

Every error that ends a call is one line of JSON on stderr: `{"kind","error","status","details"}`,
with `details.reason` where callers must tell cases apart. In a multi-path call, stderr carries only
an error that aborts the call; per-path failures are results on stdout, and the exit code is that of
the first path that failed. `auth`, `connecting`, `rate_limited` and `proxy_refused` abort at once. `status` with
open copies exits 0.

Exit codes: 0 success; 1 storage, network or file state; 2 invalid call or refused (`usage`,
`refused`, `invalid_name`): nothing was sent. An error files cannot classify is `server`,
`unexpected` (exit 1), never `usage`, because something may have been sent.

Deviation from the plan: the plan names the `server` reason `status_<n>`. The spec uses one reason
`status` and puts the HTTP code into the `status` field, so the set of reasons stays closed and
testable.

| kind | reasons | meaning | what the agent does |
|---|---|---|---|
| `auth` | `not_connected`, `reconnect_required`, `stopped` | not signed in or connected, sign-in expired or revoked, remembered 401 | stop and tell the person; never retry, not with `curl` either |
| `consent_required` | | Microsoft: an admin must consent | name the command from the message |
| `connecting` | | proxy mode: connection younger than 120 s after a 401 | once more after two minutes |
| `changed` | | the storage has another version than the pulled one | Office: `pull --theirs`, redo, push; text: `pull --side`, merge, push |
| `exists` | | the name is taken | `push` of a new file: like `changed` (`pull --theirs`, redo, push); `mv`, `mkdir`: another name, or tell the person |
| `gone` | `deleted`, `moved` | deleted, renamed or moved since the pull | `moved`: pull at `new_path` and redo the change there (from v0.2.0: `relink`); else tell the person, do not recreate |
| `locked` | `editing`, `lock`, `checkout` | open, locked, checked out | write your version under a new name next to it and tell the person |
| `forbidden` | | no permission in the storage | tell the person |
| `proxy_refused` | | the proxy refuses the request | tell the person |
| `server` | `status`, `unexpected` | 5xx or something unknown; `status` carries the HTTP code | later, once |
| `transport` | `timeout`, `network` | network or timeout, nothing written | later, once |
| `busy` | `copy_locked`, `version_unstable` | another call works on the account; version moved during the download | later, once |
| `outcome_unknown` | | a write or move may have arrived | nothing; the next call clears it up |
| `local_busy` | `open_file`, `pending_local_move` | a program holds the copy open; a local move is open | close the file, tell the person |
| `no_local_room` | | no room for the copies | pull less, tell the person |
| `rate_limited` | `lockout`, `throttle` (both with `until`) | the storage blocks the address after failed sign-ins, or throttles | `lockout`: tell the person; never retry before `until` |
| `no_remote_room` | | the storage is full | tell the person |
| `not_found`, `no_folder` | | does not exist or invisible; folder missing | search; create the folder with `mkdir` if it belongs there |
| `invalid_name` | `collision`, `reserved`, `encoding`, `rejected` | name invalid or falls together with another | rename, or tell the person |
| `incomplete` | | more than 50 hits | search more precisely |
| `refused` | `read_only`, `side_copy`, `other_account`, `sync_folder`, `checkout_required`, `no_precondition`, `too_large`, `root`, `cross_root`, `force_required`, `move_disabled`, `local_target_taken`, `local_rename`, `not_same_item`, `copies_budget`, `modified_copy`, `not_yet`, `unmerged_side`, `proxy_mode`, `proxyonly_build` | a safeguard | `force_required`: only on the person's explicit request; else tell the person, do not work around it |
| `usage` | | invalid call | fix the call |

`TestKindsAreComplete` checks that every kind and reason has a message in both languages, and that
every error path in `internal/` ends in a kind (no bare error reaches the renderer). No
message or log line contains a document name, a credential, or a storage response verbatim; the
logger redacts as in `m365`.

### `files status --local --json`: the contract with a supervisor

A supervisor (a harness, a scheduler) reads this at the end of a run to see what is left open. Per
account: `{"account", "backend", "connection", "modified", "new", "unknown", "conflicts",
"other_account", "moved_locally", "invalid_names"}`, counts only, no paths, no network. `new`
excludes side files and scratch files. `modified` excludes the copies counted under `conflicts`,
so the numbers add up. `conflicts` counts copies whose last `push` or `pull` ended
with `changed` or `gone` (remembered in the record, cleared by the next success), so it needs no
network. `unknown` counts local files that cannot be assigned (a twin of a recorded copy with
another spelling). `invalid_names` counts remote names the last `pull` could not fetch (collision,
reserved, encoding), remembered per account in `.files/account.json`.
`connection` is one of `connected`, `not_connected`, `connecting`, `reconnect_required`, `stopped`,
`lockout`, `throttle`. Without `--local`, `status` also asks the storage and adds `behind`; text
output lists the paths.

## Stop after a rejected sign-in

- **Nextcloud and kDrive:** after the first 401, files sends no authenticated request for the
  account any more (`auth`, `stopped`), remembered in `.files/connection.json`. It is lifted by
  `files auth login` (local) or a new connection revision (proxy). Otherwise Nextcloud blocks the
  whole address of the office or the cloud after a dozen failed attempts.
- **Microsoft:** a 401 leads once to a fresh token and a second try. Another 401 ends with `auth`,
  `reconnect_required`, without a lasting stop: Graph does not block addresses, and with
  `auth: m365` there is no `files auth login` to lift a stop.
- **Proxy mode:** within 120 seconds after `connected_at` of the revision, a 401 ends with
  `connecting`, not a stop, and no further request goes out until the window has passed. A newer
  revision (or another `connection_id`) lifts a stop only once its `connected_at` lies 120 seconds
  back; before that files answers `connecting` without a request. How a 401 looks for brokered tokens (kDrive, Microsoft) is still to be
  measured; until then this rule is experimental.

## Rate limits and timeouts

- **Nextcloud:** never retry after a 401; a 429 from the storage is a `lockout` for 30 minutes,
  remembered. A 429 with `x-proxy-reply: throttled` is a throttle of the proxy, never a lockout.
- **kDrive:** a budget per account across all processes of a host (a file with a lock under
  `.files/`), the limit to be measured; the same in proxy mode. The adapter keeps the path-to-id
  mapping and checks a parent folder once per call. `docs/backends.md` holds a table of requests
  per command.
- **Microsoft:** `Retry-After` as in `m365`.
- Agents build no retry loops of their own.
- Timeouts: 10 s to connect; a request ends when no byte flows for 30 s; only the final step of an
  upload waits up to 240 s.

## Proxy mode

See `docs/proxy.md`: the real address of the storage, replies of the proxy marked by
`x-proxy-reply` (`refused`, `throttled`, `not_connected`), the accounts file, the revision file,
state only under `.files/`. The proxy mode is experimental until it carries real use.

## Storages

- **Nextcloud** (first): WebDAV, `SEARCH` on `displayname`, every write as chunked upload v2 with
  `If` or `Overwrite: F` on the final `MOVE`, waiting out the second after a write, open edits from
  `files_lock` and office sessions as `locked`, team folders and shares as roots, Login Flow v2.
- **kDrive** (second): REST API, `If-Match` on upload with a path check, `conflict=error` for new
  files and moves, ids for paths, a shared request budget, chunks only if the final step checks.
- **SharePoint and OneDrive** (third): one account, several libraries, paths starting with the
  library; cTag for conflicts, `If-Match` on the fresh eTag, `conflictBehavior=fail`, upload
  sessions only if the final step checks, 302 to the SharePoint host without `Authorization`,
  libraries that require check-out are read-only (`checkout_required`).

Measurements about the storages are published in `docs/spikes.md` as findings only.

## Testing

Three levels:

1. **Unit tests** per package, including `TestKindsAreComplete`, the registry check, the guard's
   refusal table and fuzzing of names (NFC, folding, Windows names).
2. **The conformance suite** per adapter, against its fake and, with `FILES_LIVE=1`, against the
   real storage.
3. **e2e tests** that run the real binary against Nextcloud in Docker (also in CI), and the
   `proxyonly` build through the test proxy in `e2e/proxy/`.

Engine tests against the fake cover the behaviours a reviewer must see: a person's change is never
overwritten, a save during the download, case collisions, a lost reply, scratch files staying
local, `mv` never overwriting and moving the copy along, local renames with new inodes, the copies
budget, `--dry-run`, `drop`, `--theirs`, a full disk without leftovers, two accounts.

## CI and release

- CI on Linux, macOS and Windows: `go vet` and tests for both builds, `gofmt`, `staticcheck`, the
  registry check, the `proxyonly` dependency check, cross-compiling, gitleaks over the history.
- Release with `goreleaser` on a `v*` tag: Linux amd64 and arm64, macOS amd64 and arm64, Windows
  amd64, `checksums.txt`, and `files_<v>_linux_<arch>_proxyonly` as separate artefacts.
- Homebrew formula in `wir-drei-digital/homebrew-tap`; `go install` with the note about client ids.

## Compatibility

Commands, flags, exit codes, kinds, reasons and the `--json` schema are the public API under SemVer.
Message wording is not. Proxy mode is experimental until it carries real use.

## Releases

- **v0.1.0:** Nextcloud, local and proxy mode, every command above except folder moves and
  `relink`.
- **v0.2.0:** `mv` for folders with `--force`, `relink`, case-only renames through an intermediate
  name.
- Later: kDrive, then SharePoint and OneDrive.

## Out of scope

- Deleting, a raw request command, a mount, a background sync.
- Keeping an earlier version for comparison after `--theirs`.
- A hint at read time for stale copies (`checked_at` is there; a harness can add it later).

## Open questions

- Does the GET of a Nextcloud document carry the ETag of the delivered content (spike 0.6)?
- Nextcloud: what does `PROPFIND` show while a person has a document open in an online office
  editor, and what happens to their work when an upload goes through (spike 0.4)?
- Does the ETag stay the same when Nextcloud moves a file (spike 0.7)?
- kDrive: is the 60 requests per minute limit per app, per account or per address?
