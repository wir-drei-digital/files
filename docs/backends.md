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
  with exactly the same size, goes unnoticed. Nextcloud's versions keep the
  overwritten state.
- **Open documents.** A file a person has locked, or has open in an online
  office editor, ends a `push` or `mv` with `locked`; nothing is written.
- **Team folders and shares** are roots: they never move.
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
