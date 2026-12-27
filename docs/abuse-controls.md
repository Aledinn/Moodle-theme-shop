# Public abuse controls

Account-enabled production requires a replica-shared, randomly generated
32-byte secret encoded in standard base64. Store it as `SHOP_ABUSE_KEY` in the
operator-managed `shop-abuse-key` Secret and use the same value on all API
replicas. Configure `SHOP_TRUSTED_PROXIES` in the production API ConfigMap with
the narrow CIDRs assigned to the shop gateway. Keep the existing backend
network policy in place. The gateway replaces `X-Shop-Client-IP` with its socket
peer, and the API reads that header only from a listed proxy address. It
ignores ordinary forwarding headers. Preserve the client source address at
the gateway. A shared intermediary address will share its budget.

Signed-out catalog reads stay available during an address restriction.
Moderators can restrict writes at one address for up to 48 hours after recent
passkey verification. Review shared-network impact before imposing a limit.
A restricted address can be cleared immediately by submitting a duration of
zero. This is supplementary to account moderation.

## Defaults

Each row is a one-minute budget shared across replicas. An account is new
during its first 24 hours. Limits can be changed with
`SHOP_LIMIT_<CLASS>_<GLOBAL|IP|ACCOUNT|NEW_ACCOUNT>`.

| Class | All | IP | Account | New account |
| --- | ---: | ---: | ---: | ---: |
| Register | 180 | 12 | | |
| Login initiation | 600 | 40 | | |
| Login finish | 600 | 40 | | |
| Auth | 600 | 40 | 20 | 10 |
| Mail | 60 | 6 | 3 | 2 |
| Proof | 300 | 20 | 10 | 5 |
| Upload | 120 | 12 | 6 | 2 |
| Community | 360 | 24 | 12 | 3 |
| Write | 600 | 40 | 20 | 6 |
| Logout | 600 | 60 | 10 | 10 |

The backend takes at most 16 concurrent protected writes per replica
(`SHOP_WRITE_CONCURRENCY`). Sign-out uses a separate pool of four and remains
available during moderator address restrictions. The production gateway additionally limits account
connections to 24 per client and 128 per gateway. The account body cap is
64 KiB (`SHOP_ACCOUNT_BODY_BYTES`), and the upload cap is 256 KiB
(`SHOP_UPLOAD_BODY_BYTES`). Operators may lower those caps. Public login initiation uses LOGIN and a normalized nickname budget scoped
to the attributed peer. Its default per-target allowance is 10
(`SHOP_LIMIT_LOGIN_NEW_ACCOUNT`). This keeps a single client's attempts from
preventing another network from starting sign-in for the same nickname.
Login completion uses LOGIN_FINISH and a one-time browser-bound challenge.
Session-backed passkey verification and enrollment use AUTH. Existing recovery
nickname, proof, and email budgets still apply, along with the independent
recovery ingress limits. Public registration and community writes remain
gated by their rollout settings and policy approval.

Counters expire at the end of their minute, and CockroachDB TTL jobs remove
expired rows hourly. Only accepted charges can create rows. All scopes charge
in one transaction to avoid multiplying allowances by replica count or
debiting a shared budget for a rejected per-user request. Serializable
conflicts are retried briefly. If storage remains unavailable, writes fail with
503 while the catalog follows its normal availability behavior. Gateway and
backend limit responses use HTTP 429 with Retry-After.

Addresses and account identifiers are keyed and scoped to the current
window. Address restrictions use a separate keyed identifier that is deleted
on expiry by the TTL job. Rotate the key across replicas as one deployment.
Existing address restrictions need to be reapplied after rotation. Signed
session cookies require a fresh sign-in after the key changes. Account
records do not retain address histories. Count backend 429 responses using the aggregate HTTP status metric. The gateway
emits fixed-field `gateway-throttle` events for rejects generated at ingress. Addresses and request content are excluded
from telemetry labels and standard access logs.

## Verification

Run the CockroachDB integration suite from [CI verification](ci-verification.md).
It checks the shared budget, spoofed headers, separate recovery scopes,
new-account limits, and expired restrictions. On an owned deployment with a
local mail sink, verify the peer received at the gateway, check that a forged
`X-Shop-Client-IP` cannot change the attributed peer, and confirm ordinary
catalog reads remain available from the same address during throttling.

Enabling the shared abuse controls requires account holders with existing
unsigned session cookies to sign in again. Roll the configuration out across
replicas together. Existing inactive session rows age out under the configured
session TTL, and normal sign-in issues the newly authenticated cookie.
