# Storages

What each adapter relies on, and the risk it leaves. Commands ask an
adapter's capabilities, never the storage's name.

## Nextcloud

Tested against Nextcloud 35 (`e2e/nextcloud/`, also in CI) with team folders
(groupfolders) and `files_lock`.

- **Every write is a chunked upload.** files sends the bytes into an upload
  folder of its own and ends with one `MOVE` of the upload onto the file. That
  `MOVE` carries the precondition: a WebDAV `If` with the file's ETag when
  files replaces a file, `Overwrite: F` when it creates one. A single `PUT` is
  never used: one cut short overwrites the file in place with half the bytes.
  A lost upload leaves its folder; the next call removes it before it decides
  that nothing arrived.
- **The same second.** Nextcloud keeps a file's ETag when it is written twice
  within the same second, so a stale tag can pass. files waits out the second
  before it trusts a tag it read or wrote, and compares the size as well.
  **Residual risk:** a person's save in the same second as the agent's write,
  with exactly the same size, goes unnoticed, and stays so: the next `pull`
  keeps the old copy, and a later `push` replaces their text. Nextcloud's
  versions keep the overwritten state.
- **`changed` without a change.** Nextcloud also gives a file a new ETag when
  somebody only locks and unlocks it or opens it in the text editor. A `push`
  then ends with `changed` although the bytes are the same.
- **Open documents.** A file a person has locked, or has open in an online
  office editor, ends a `push` or `mv` with `locked`; nothing is written. Two
  writes at the same moment can end one of them with `locked` too; that lock is
  gone at once, so try again.
- **Team folders and shares** are roots: they never move. In a folder shared
  with the right to change but not to create, `push` ends with `forbidden`,
  although `info` says `writable`.
- **`gone`** also means «no longer visible»: a share was taken back, or the
  file moved to where the account sees nothing.
- **Search** looks at names only (`SEARCH` on `displayname`), across the
  person's own files, team folders and shares. Nextcloud matches case only in
  ASCII on some databases. Content search is not available.
- **Sign-in.** Login Flow v2 creates an app password named
  «files CLI on <computer>». After the first 401 files sends nothing more for
  the account: Nextcloud blocks the whole address of the office after a dozen
  failed sign-ins within 30 minutes, for every user, and answers 429 while it
  does. files remembers a 429 as a 30-minute lockout.
- **Not used:** the last editor of a file (it is only in the versions endpoint).

Requests per command, as a rough guide: `pull` of one file 2 to 3, `push` of
one file 6 to 7 (check, upload folder, chunks, final step, check after the
second), `mv` 2 to 3, `mkdir` 2.
