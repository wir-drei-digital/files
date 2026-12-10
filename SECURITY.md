# Security

## What the credential can do

`files` signs in as you and can do what you can do in the storage, nothing more:

- **Nextcloud:** an app password from Login Flow v2, named "files CLI on <host>". An app password
  carries the rights of your account through Nextcloud's APIs, not only the files `files` touches.
  You see it and can revoke it under Settings > Security.
- **kDrive:** a personal API token with the scope `drive`, which you create in your Infomaniak
  profile and pipe in with `files auth login --token-stdin`.

Anyone who copies the stored credential (and, for keychain storage, its key) can act as you
within those rights until you revoke it.

The guardrails (preconditions on every write, `policy.read_only`, `FILES_READ_ONLY`,
`policy.allow_move`, proxy mode) protect against an agent making a mistake. They are not a defence
against someone who already holds your credential, and not a boundary against an agent with
shell access as your user: the `FILES_*` variables can be set by anything that runs the binary,
and the credential file and your keychain are readable by any process running as you. To confine
an agent, run it in a sandbox with the proxyonly build (`files_<version>_linux_<arch>_proxyonly`) and let a proxy outside the sandbox
hold the credential and enforce its rules (see [docs/proxy.md](docs/proxy.md)).

## Where it lives

- **`keychain` storage** (default where available): a random 256-bit key in the OS keychain
  (macOS Keychain, Windows Credential Manager, Secret Service on Linux); the credential
  AES-GCM-encrypted with that key in a `0600` file next to the config (`credentials/`). The
  encrypted file alone is useless. With `storage: auto`, a keychain that refuses writes (locked,
  for example over SSH) makes `files` fall back to `file` storage and say so.
- **`file` storage**: the credential as a plain `0600` file in a `0700` directory. Use it only on
  hosts without a keychain, and protect the host like the credential it holds.
- **Proxy mode** and the proxyonly build hold no credential at all and never set an
  `Authorization` header; the proxyonly build contains no sign-in code.

On Windows file modes do not apply; the files are protected by the ACLs of your user profile.
The config file holds no secrets. `files auth status` reads neither the keychain nor the network.

## Where it goes

- The credential is sent only to the account's own address, over HTTPS. A request to any other
  host is refused before it leaves. Plain `http` and another address need
  `FILES_ALLOW_CUSTOM_BASE=1`, which exists for tests.
- Redirects are never followed, so a redirect cannot carry the credential elsewhere.
- During Login Flow v2, the poll endpoint, the approval address and the server named in the
  result must all belong to the configured server; otherwise nothing is stored and the new app
  password is revoked. A sign-in as another login than the one configured is handled the same way.
- After the first `401` from Nextcloud or kDrive, `files` sends no authenticated request for that
  account any more until you sign in again. Nextcloud blocks a whole address after a dozen failed
  attempts, and that address may be your office's. `files auth logout` does not send an app
  password the storage already rejected.

## Documents

Document names, contents and storage responses never appear in error messages or log lines;
results with paths go to stdout only. Remote names are treated as hostile: a name that would leave
the copies folder (`..`, absolute paths, drive letters, separators inside a name) is never
written, and the network layer refuses `.`/`..` segments and encoded separators in any request
path.

## How to revoke

1. `files auth logout` revokes the Nextcloud app password on the server and deletes the stored
   credential and its keychain key.
2. In Nextcloud you can also revoke the app password yourself under Settings > Security.
3. For kDrive, `files auth logout` deletes the token here; revoke it in your Infomaniak profile
   under API tokens.

## Reporting a vulnerability

Report security issues privately through GitHub Security Advisories on this repository
(Security, then "Report a vulnerability"). Please do not open a public issue for a vulnerability.
