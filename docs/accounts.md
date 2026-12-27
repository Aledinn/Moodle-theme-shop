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
The [previous draft wording](https://github.com/Aledinn/Moodle-theme-shop/blob/920804dabfa77e8ab0e2380093d81c119e00ee9a/apps/web/src/Legal.tsx)
records the `2026-12-21-draft1` terms and rules. Draft
`2026-12-27-draft2` adds comment and report moderation and retention disclosures.
Existing accounts must accept the current draft before posting or editing comments.

Public activation also needs the abuse protections in
[#42](https://github.com/Aledinn/Moodle-theme-shop/issues/42).

## Account recovery

Generate offline codes from Account recovery after a recent passkey check.
The browser displays ten codes once. Store them offline. Each code has 192 bits
of randomness, is stored as a hash, and can begin recovery once. Replacing or
revoking the set invalidates unused codes and pending replacement enrollment.

Email recovery is optional. When SMTP is configured, request verification
from account settings and activate the address by opening the verification
link, signing in to the requesting account and confirming with recent passkey
verification. The old verified address stays active until its replacement
is verified. Unverified addresses collected before email verification was
available are cleared by migration 004. Older replicas can only write the
legacy field during rollout, and those values are never used for recovery.
Removal clears both verified and
pending addresses and invalidates outstanding email and enrollment tokens.
Only the signed-in account can see its verified address.

Choose Recover account and enter the nickname and an offline code, or request
an email and open the recovery link. Email links expire in 20 minutes. Their
proof is in the fragment, and opening a link only displays the form. A
successful request to begin enrollment spends the code or link, even if the
browser cancels the device prompt. Restart with another code or email if that
happens. Replacement enrollment expires after three minutes and requires
WebAuthn user verification at the configured origin. On success the shop
revokes all earlier passkeys, sessions, challenges, offline codes and pending
recovery tokens in the same transaction. The new session retains the account's
role and agreements. Banned accounts cannot complete recovery. If every
passkey and recovery method is lost, the shop has no identity override.

### Local email delivery

On the isolated Compose stack, set these values in addition to the account
settings above. The sink UI uses a dynamically allocated loopback port.

```powershell
$env:SHOP_RECOVERY_SMTP_ADDR = 'mailpit:1025'
$env:SHOP_RECOVERY_SMTP_FROM = 'shop@example.test'
docker compose -f compose.local.yml -p shop-accounts-dev --profile recovery-mail up --build --wait
docker compose -f compose.local.yml -p shop-accounts-dev port mailpit 8025
```

The existing container smoke job runs the account browser checks against
Chromium virtual authenticators and Mailpit. The local sink accepts test mail
only, and its messages contain recovery proofs. Use disposable accounts and
remove the isolated stack when finished.

### Production email delivery

Set the optional `shop-recovery-smtp` Secret keys
`SHOP_RECOVERY_SMTP_ADDR`, `SHOP_RECOVERY_SMTP_FROM`,
`SHOP_RECOVERY_SMTP_USERNAME`, and `SHOP_RECOVERY_SMTP_PASSWORD`.
Use the provider's implicit TLS SMTP endpoint (usually port 465) and an
authorized sender mailbox. Keep the Secret in the operator's secret store.
Authorize the sending domain with the provider and configure SPF, DKIM and
DMARC using the provider's documented DNS records. Avoid URL rewriting or
click tracking on these transactional messages, and configure the provider's
message and log retention before enabling it. Set the exact HTTPS
`SHOP_PUBLIC_ORIGIN`; message links use that origin.

The production overlay denies arbitrary outbound connections. Add an
operator-managed egress rule for the SMTP relay or provider and the configured
port before enabling SMTP. Recreate backend pods after changing the Secret.
The queue is bounded and in memory. An unavailable relay, full queue or
restart can drop a request. Retries require a new request and are subject to
the recovery limits. Delivery failures emit aggregate log messages without
addresses, SMTP responses or proofs.

Needs human check before enabling real delivery. Verify sending-domain
authentication, delivery to an operator-controlled mailbox, link handling
and provider retention using the deployed configuration.

### Recovery abuse controls

CockroachDB shares ten-minute rate-limit buckets across replicas. Email
recovery requests allow 120 globally and 3 per normalized nickname per window.
Code and email proof attempts allow 600 globally and 10 per nickname. Direct
API deployments also limit requests to 20 email requests and 60 attempts per
connection peer. Requests rejected by a narrower limit leave the other budgets
uncharged. Replacement finish allows 10 validated enrollment-cookie attempts per account. Recent-authenticated
settings allow 10 code generations and 10 verification attempts per account.
Verification delivery allows 3 per account and per normalized address per
window. Revoking recovery methods remains available when the limits are reached. Limit failures return 429 and
Retry-After. A database outage fails recovery closed. Counters expire at the
window boundary and the database sweeps expired rows hourly. Scoped subjects
are hashes and TTL cleanup bounds retention. Low-entropy hashes should still
be treated as private data. Pending email and recovery tokens expire even
before the TTL sweep runs. Database history may retain deleted rows until GC.

The Compose and Kubernetes backends set `SHOP_RECOVERY_BEHIND_PROXY=true`.
The backend applies global and nickname limits through the shared proxy.
Production Nginx separately limits the actual connection peer to two recovery
email requests per minute with a burst of three, and six proof requests per
minute with a burst of twelve. Its capped memory zones exclude unrelated
requests. The production Service uses local external traffic policy to
preserve client addresses where supported by the load balancer. Verify the
source addresses at the deployed ingress before enabling public account
recovery. Nginx and the backend ignore forwarded addresses.
[#42](https://github.com/Aledinn/Moodle-theme-shop/issues/42) owns trusted
proxy forwarding and shared network policy. Recovery email requests return the same response for eligible,
unknown, unverified and banned accounts. Account lookup and SMTP run after
the public response path through the bounded queue.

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
email), all agreement, passkey, recovery credential and session records, and
any pending challenges for that account in one transaction. The nickname can be reused. An account marked
banned cannot authenticate or self-delete through the panel. Operators
handling deletion requests for banned accounts must follow the shop's operator
process in the Content Rules.

Deletion removes account links from submissions, reports and audit records.
Submission content, staff-only evidence snapshots and moderation reasons are
retained for moderation history. Published themes and their portable author
text remain in the catalog until removed. Avoid adding personal information
to free-text moderation reasons. The legacy anonymous upload path is limited
to account-disabled development.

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

## Theme moderation

In local account-enabled development, sign in and accept the current shop
agreements before submitting a portable theme file. Edits create a new candidate
and leave the previously approved revision available until a moderator approves
a replacement or unpublishes the theme. Rejection reasons are visible only to
the submitter and moderators. Unpublishing removes the public catalog row and
invalidates its download URL. Existing catalog rows remain operator-curated
with no account ownership inferred from the portable author metadata.

Bootstrap the first admin through the operator's database connection after
that account has enrolled a passkey. Verify the intended account ID and
nickname in `shop_accounts` out of band. In an isolated operator transaction,
check there is no existing admin, set `role='admin'` on that active account
by its exact ID, and revoke its sessions. Record the bootstrap in the operator
change log. The admin must sign in again and confirm a passkey before granting
roles or taking sensitive actions. Staff cannot review their own submissions.
Moderators can restrict members. Only admins can manage moderator accounts and
assign elevated roles. Administrators are managed through the operator process.

Banning revokes existing sessions and in-flight recovery and sign-in challenges.
An expiring ban allows a fresh sign-in after the recorded time. Moderation
decisions and reasons are recorded transactionally. Staff-only reports retain
one evidence snapshot per reported publication revision after removal. Account deletion clears
account references in the moderation records, while approved themes remain
in the catalog until removed. Submitters can request reconsideration for a rejection or an unpublish action
through their submissions list. Moderators record a response visible to the
submitter. Configure the separate operator contact for signed-out or banned
users and finish the public abuse-control rollout before enabling public intake.

## Catalog likes and private saved themes

A single like per account contributes to the public total. Saved themes
are returned only to the signed-in owner. Removing a catalog entry (including
moderator unpublication) removes its likes and saves. Publishing a reviewed
replacement under the same catalog ID keeps them. Deleting an account
removes its likes and saves. These records are outside portable JSON and the
catalog-only backup.

## Comments

Local comments require active [abuse controls](abuse-controls.md). Comments are plain text. Comments posted in an account's first 24 hours await
moderation. Authors can see their own pending comments. Editing does not bypass
a pending review. Editing a currently reported comment submits the edit for
review and takes it out of the public list. Removing a comment clears its public text. Moderators may
remove reported comments after confirming their identity with a passkey. A
report records the revision that was reported, and a report about an older
revision cannot remove a newer one. Moderation decisions record a reason.

Account deletion removes comment attribution and displays surviving public
comments as “Deleted account.” Pending comments remain private to moderation.
Removing the catalog entry removes its comments and reports. The production
community routes stay disabled until publication and abuse policy are enabled.
