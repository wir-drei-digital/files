# Findings about the storages

What measurements against the storages showed, as findings only. Measured
against Nextcloud 35.0.3 (official Apache image, SQLite, local storage),
groupfolders and `files_lock`.

## Nextcloud

- **ETag and the second.** Two writes within the same second usually keep
  the ETag (76 of 80 pairs, the size made no difference); a write with the
  older tag then passes. Across a second boundary the tag always changed.
- **The GET of a file carries its ETag**, the same as `getetag` in
  `PROPFIND`, so a `GET` with `If-Match` delivers exactly the named version.
- **`If-Match`** needs the quoted tag exactly; an unquoted or weak tag gives
  412, an empty `If-Match` is no precondition at all.
- **Chunked upload v2:** `MKCOL /remote.php/dav/uploads/<user>/<id>` with a
  `Destination`, chunks `PUT …/<n>` (1 to 10000) with `OC-Total-Length`, then
  `MOVE …/.file`. On that `MOVE`, `If-Match` and `If-None-Match` test the
  upload, not the target; only `If: <target> (["<tag>"])` and `Overwrite: F`
  protect the target (412 when it changed or exists, 404 when it is gone). A
  successful `MOVE` removes the upload folder; a failed one leaves it.
- **A single `PUT` cut short** writes the received bytes straight into an
  existing file, with a new tag.
- **`MOVE` keeps ETag and file id** and the reply names both. `MOVE` with
  `Overwrite: F` onto an existing name gives 412, into a missing folder 409.
  `MKCOL` on an existing name gives 405, under a missing folder 409.
- **Names differ by case** on Linux: `a.txt` and `A.txt` can live side by
  side. Names are stored in NFC.
- **Locks** (`files_lock`) show in `PROPFIND` as `nc:lock`, `nc:lock-owner`
  and `nc:lock-owner-type`; taking a lock changes the ETag; a write by anyone
  but the owner gets 423.
- **Read-only team folders** answer 403 to a write; permissions `MG`.
- **Team folders and shares** are `nc:is-mount-root` at the top level
  (`nc:mount-type` `group` or `shared`); a team folder cannot be moved.
- **Search** (`SEARCH /remote.php/dav/`, `like` on `displayname`) finds names
  at once after a write, at about 30 ms for 5000 hits with a limit of 51.
- **Brute-force protection:** the twelfth failed sign-in within 30 minutes
  from one address gives 429 to every sign-in from that address, valid ones
  of every user included, without `Retry-After`. A revoked app password
  counts like a wrong one; a request without credentials does not.
