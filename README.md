# files

Work on documents in a company's file storage (Nextcloud first; kDrive and
SharePoint later) from the shell: pull a copy, edit it, push it back. files
never silently overwrites a change a human saved: every write carries a
precondition on the state the copy was pulled from.

Built for agents and humans. stdout carries only the result; every error is
one line of JSON on stderr with a stable `kind`.

**Status:** under construction, nothing released yet.

License: MIT.
