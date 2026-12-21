# Accounts

Use a nickname and a passkey to create an account. Nicknames are unique without
regard to case and use 3–24 ASCII letters, digits or underscores. The browser
asks for device-level verification for each passkey registration and assertion.
There are member, moderator and admin roles. Registrations create active
members. The account panel grants no elevated actions or role changes.

## Local setup and registration activation

For an isolated Compose development stack, set these values before starting
`compose.local.yml` and browse to `http://localhost:8098/account`.

```powershell
$env:WEB_PORT = '8098'
$env:SHOP_PUBLIC_ORIGIN = 'http://localhost:8098'
$env:SHOP_LOCAL_REGISTRATION = 'true'
docker compose -f compose.local.yml -p shop-accounts-dev up --build --wait
```

Use the same origin throughout a passkey's lifetime. Leaving the origin unset
disables account flows. The production profile accepts only an explicit HTTPS
origin and rejects the local registration switch. Registration requires current terms and content-rule acceptance on the server. Draft policy text and version are in `apps/web/src/Legal.tsx`; synchronize the version with `apps/backend/internal/accounts/agreements.go`. Archive previous wording, approve operator details and licence, and update the version for material changes.
Public activation also needs the abuse protections in
[#42](https://github.com/Aledinn/Moodle-theme-shop/issues/42).

The recovery email setting is optional and unverified. Saving an address
collects it for potential recovery and removal clears it. The shop sends no
mail, treats the address as unusable for authentication, and always requires
at least one passkey. Verification, email delivery and offline recovery codes
belong to [#40](https://github.com/Aledinn/Moodle-theme-shop/issues/40).

## Security and deletion

The account panel and mutations use the owner from a revocable session. A
session expires after 30 days and is checked against the current account
status and role on each protected request. The browser holds a random
credential in a host-only HttpOnly SameSite=Strict cookie, marked Secure on
HTTPS. The database holds only its SHA-256 hash. Mutations require the exact
configured Origin. WebAuthn challenges live for at most three minutes and are
consumed before credential validation. The database sweeps expired session
and challenge rows hourly. Adding and removing passkeys, changing recovery
email and deleting the account require passkey verification within five
minutes. Confirming identity rotates the current session credential.

Self-service deletion requires an active account and recent verification.
It deletes the account row (including nickname, role, status and optional
email), all agreement, passkey and session records, and any pending challenges for that
account in one transaction. The nickname can be reused. An account marked
banned cannot authenticate or self-delete through the panel. Operators
handling deletion requests for banned accounts must follow the shop's operator
process when it is defined in #39 and #41.

This schema has no owned uploads, comments or moderation history. All current
themes are curated rows without account linkage. Deletion leaves those themes
and their portable author text in place. The legacy anonymous upload path is
limited to the account-disabled development profile and is disabled in
production. [#41](https://github.com/Aledinn/Moodle-theme-shop/issues/41) must
define what happens to owned submissions and the minimum moderation records
that survive deletion before storing either.

The [catalog backup](database-recovery.md) exports only the existing themes
table, including theme authors as supplied in those records. It never contains
account IDs, credentials, nicknames from the account table, session rows or
recovery email. Catalog expiry follows the operator's catalog retention
window, including its exception for the last verified backup. Restoring that
artifact cannot resurrect an account. Deleted rows can still exist in
CockroachDB MVCC history until the configured GC window and collection pass.
The repo provisions no account snapshots. Any separately configured full
database backups need an explicit expiry and a deletion reconciliation
procedure before they are used for an account-enabled rollout.

## Physical passkey check

On a supported phone or computer at the configured origin, create a local
test account using the platform passkey prompt, sign out, sign back in and
confirm identity. If available, add a credential from a second authenticator,
then confirm sign-in using that credential. Remove the test account and verify
the original passkey can no longer sign in. Browser CI uses a virtual
authenticator and does not verify operating-system or hardware prompts.
