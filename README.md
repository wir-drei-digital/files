# files

Work on documents in your company's Nextcloud from the shell: pull a copy,
edit it with any tool, push it back. **files never overwrites a change a
person saved.** Every write carries a precondition on the version the copy was
pulled from; a write that would land on someone else's change is refused and
says so.

Built for AI agents and for people. stdout carries only the result; every
error is one line of JSON on stderr with a stable `kind` to branch on.

```sh
files pull Brand/Offers          # local copies under ~/Files/<account>
# ... edit the copies ...
files push Brand/Offers          # only modified copies go back
```

Storages: Nextcloud now. kDrive and SharePoint/OneDrive are planned.

## Install

Homebrew (macOS, Linux):

```sh
brew install wir-drei-digital/tap/files
```

Binaries for macOS, Linux and Windows are on the
[releases page](https://github.com/wir-drei-digital/files/releases), with
`checksums.txt`. With Go 1.26 or newer:

```sh
go install github.com/wir-drei-digital/files/cmd/files@latest
```

A binary built with `go install` reports its version as `dev`. Nextcloud needs
no client id; the storages that will need one (SharePoint) read it from the
account's `client_id` in the config.

## Set up an account

```sh
files init            # asks for a name, the storage and its address
files auth login      # opens the browser; approve the sign-in in Nextcloud
files auth status     # account, mode, connection
```

`files auth login` uses Nextcloud's Login Flow v2: Nextcloud creates an app
password named after your computer, and files keeps it in the system keychain
(macOS Keychain, Windows Credential Manager, Secret Service on Linux). It never
asks for your password and never stores it in a file. `files auth logout`
revokes the app password and removes it.

The config lives in `files/config.json` under your user config folder (or at
`FILES_CONFIG`):

```json
{
  "default_account": "company",
  "accounts": {
    "company": {
      "backend": "nextcloud",
      "server": "https://cloud.example.com",
      "login": "anna",
      "copies": "~/Files/company"
    }
  }
}
```

`files config` reads and changes it. Pick an account with `--account`, then
`FILES_ACCOUNT`, then `default_account`. Output language follows `lang`, then
`FILES_LANG`, then `LANG` (English and German).

## Copies

Paths are always relative to the account root, as Nextcloud shows them:
`Brand/Offer.docx`, `Projects/2026/Notes.md`. Copies land under the account's
`copies` folder (default `~/Files/<account>`), with the same paths. files keeps
what it needs to know about each copy in `<copies>/.files/`.

**Do not put the copies inside a sync folder** (the Nextcloud desktop client,
Dropbox, OneDrive, iCloud). The sync client would upload your edits on its
own, past every check files makes. files looks for traces of sync clients and
refuses such a folder, but the check cannot know every client.

| command | what it does |
|---|---|
| `ls [folder]` | one level of a folder |
| `search <text>` | search by name, at most 50 hits |
| `info <path>` | size, last change, who has it open, permissions, copy state |
| `pull <path>...` | fetch files or folders as copies; an unchanged copy costs one check |
| `push [path]...` | write modified copies back; new files only when named or with `--new` |
| `mkdir <folder>` | create a folder, never over an existing one |
| `mv <from> <to>` | rename or move a file inside one top-level folder, never onto an existing item |
| `drop <path>...` | remove copies you no longer need; changes nothing in the storage |
| `status` | modified, new, unknown and conflicting copies per account |

`files <command> --help` explains each; `files commands --json` lists all of
them for programs. files has no delete: deleting is for people, in Nextcloud.

## What happens when someone else was faster

- **The file changed since your pull:** `push` ends with `changed`, nothing is
  written. `pull --side` puts their version next to your copy so you can merge;
  `pull --theirs` makes theirs the copy and keeps yours next to it.
- **Someone has the file open** (a lock, or the online office editor):
  `locked`, nothing is written. Save your version under another name.
- **The name is taken:** a new file, `mv` and `mkdir` end with `exists`.
- **The file was moved or deleted:** `gone`, with the new path when files can
  find it.
- **The reply of a write got lost:** `outcome_unknown`. The next call finds out
  whether the write arrived before it does anything else.

**What files promises:** a change a person saved in Nextcloud is never
overwritten. **What it cannot promise:** unsaved work in a document a person
has open, when Nextcloud does not report the open editor. Nextcloud's own
version history keeps earlier states either way. The limits per storage are in
[docs/backends.md](docs/backends.md).

## For agents

[docs/agents.md](docs/agents.md) is written to be handed to an agent: the
loop, and what to do for each error. Use `--json` for machine-readable output
(`schema_version` 1).

Errors are one line on stderr:

```json
{"kind":"changed","error":"someone changed the file since you pulled it; nothing was written","details":{"path":"Brand/Offer.docx"}}
```

Exit codes: `0` success, `1` storage, network or file state, `2` invalid call
or refused by a safeguard (nothing was sent). Branch on `kind` and
`details.reason`, never on the message text.

After a rejected sign-in (401) files stops sending for that account until you
sign in again, so a revoked app password never trips Nextcloud's brute-force
protection, which would block the whole office's address.

## Sandboxes and proxy mode

For agents in a sandbox without credentials, files can talk to a proxy that
adds them: `FILES_MODE=proxy`. The `_proxyonly` Linux archives contain a build
without any sign-in or keychain code that always runs this way.
[docs/proxy.md](docs/proxy.md) describes what such a proxy must do.
**Proxy mode is experimental.**

## Compatibility

Commands, flags, exit codes, error kinds and reasons, and the `--json` schema
are the public API and follow semantic versioning. Message wording is not part
of it. Before 1.0, a minor version may still change the API; the release notes
say so.

## Security

See [SECURITY.md](SECURITY.md) for what files protects against, what it does
not, and how to report a vulnerability.

## License

MIT
