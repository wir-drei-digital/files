# files for agents

files lets you work on documents in the company's storage without ever
overwriting what a person saved. Pull a copy, edit it locally, push it back.

## The loop

```sh
files pull Brand/Offers --json     # copies land under the root in the answer
# ... edit the copy with your tools ...
files push Brand/Offers --json     # only modified copies go back
```

- **Pull before you read.** Copies outlive a session; `info` shows when a copy
  was last compared (`checked_at`). `pull` on an unchanged copy costs one check.
- **Paths are relative to the account root** (`Brand/Offer.docx`). Use the
  local path from the answer; it is the same in the cloud and on a laptop.
- **New files go out only on purpose:** name them (`files push Brand/New.docx`)
  or pass `--new`. Scratch files (an unpacked `.docx`, a script) stay local.
- **Deleting is for people.** files has no delete.
- **Give the person the link.** Answers carry `web_url`; pass it on.

## When something is in the way

Branch on `kind` (and `details.reason`) of the error, never on the text.

| kind | do |
|---|---|
| `changed` | Office file: `files pull --theirs <path>`, redo your change in the new copy, push again. Text: `files pull --side <path>`, merge the side file into the copy, remove it with `files drop`, push again. A second `--side` waits until the old side file is dropped. |
| `locked` | The person has it open. Write your version under a new name next to it (`Offer (draft).docx`), push that, and tell them. |
| `exists` | After `push` of a new file: handle it like `changed` (`files pull --theirs`, redo, push). After `mv` or `mkdir`: pick another name, or tell the person. |
| `gone` | Tell the person; do not create it again. With `reason: moved`, pull it at `details.new_path` and redo your change there. Then remove your old copy and run `files drop <old path>`. |
| `no_folder` | `files mkdir <folder>` if it belongs there. |
| `auth` | Stop and tell the person. Never retry, never work around it with `curl`. |
| `rate_limited` | Do not retry before `details.until`. |
| `outcome_unknown` | Do nothing; the next files call clears it up. |
| `refused` | A safeguard. With `force_required`, repeat only on the person's explicit request. With `other_account`, the copy was pulled under another sign-in: `files drop` removes it if it is unchanged, then pull again; if `drop` refuses it, it holds work nobody has written back, so tell the person. Otherwise tell the person. |

With nobody in the conversation (a scheduled run), put what you would have
told the person into the run's result.

## Before moving

`files mv` renames or moves inside one top-level folder and never onto an
existing item. Ask before moving something other people use. A copy you
renamed in the shell is not a move: `push` refuses it (`local_rename`), use
`files mv`.

## What files cannot protect

Unsaved work in a document a person has open, when the storage does not
report the open editor. Saved changes are always protected.
