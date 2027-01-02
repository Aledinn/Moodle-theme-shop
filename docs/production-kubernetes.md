# Production Kubernetes profile

The production overlay is for a dedicated single-node K3s deployment with an
empty CockroachDB volume. Use [the existing local profiles](local-kubernetes.md)
for development. They keep their insecure database and local gateway/monitoring
options. The production overlay uses a different namespace and storage claim,
requires a real website certificate and authenticates SQL clients with
certificates. It runs migrations from an operator workstation. Never apply
the local monitoring or database recovery overlays to this namespace.

## Network and access

Use a supported K3s release with its built-in NetworkPolicy controller,
CoreDNS, local storage and ServiceLB enabled. See the example
[K3s server configuration](../deploy/kubernetes/overlays/production/k3s-config.yaml).
Configure the VPS firewall and provider firewall **before starting K3s**. Allow
public inbound TCP 443 alone. Allow SSH only from an operator VPN or bastion.
Keep TCP 6443 on the management path (or administer via SSH on the server).
Deny public inbound access to other node ports, including kubelet, SQL and
CockroachDB console ports, on IPv4 and IPv6. Check this externally from
outside the management network before launch. The K3s API and kubelet have
node-level listeners, so a workload NetworkPolicy cannot enforce these controls.

The only load-balanced service is the TLS website on 443. The site proxies
the read-only catalog API routes to the backend. Backend and database Services are ClusterIP. Namespace policies
deny traffic by default and allow only HTTPS to the website, website-to-API
HTTP, API-to-database SQL, and DNS from the website and API. CockroachDB's
HTTPS console and the backend metrics listener use pod loopback. There is no
production Prometheus or Grafana ingress. Use the RBAC-authorized tunnels
below for monitoring. Keep the node, control plane, K3s ServiceLB and operators
trusted. Restrict permission to create or alter pods, workloads, selectors and
NetworkPolicies in this namespace to deployment operators. These permissions
can also enable access to mounted Secrets or spoof workload labels. The
application pods receive no Kubernetes API token.

Use individual operator identities. Limit Secret, exec and port-forward
permissions to the operators who need them. Port-forward grants are security
sensitive. A Kubernetes pod port-forward grant cannot constrain which ports an
operator forwards. Keep the administrative kubeconfig private and do not give
the public gateway or monitoring client credentials to Kubernetes.

## Initial setup

Use the repository root as the working directory. Commands below use a
Kubernetes context explicitly selected for the separate K3s server, and a
CockroachDB CLI matching the overlay. Set `CTX` to that context and `PKI` to an
absolute directory **outside the checkout** on an encrypted, access-controlled
operator volume. Use restrictive permissions (`umask 077` with a POSIX toolchain).
Use a private CA dedicated to the CockroachDB cluster. Keep its signing key
offline or in your certificate authority and keep the root and migration
client keys on the operator side. Use short-lived client certificates and
monitor their expiry. Use your HTTPS issuer for the website's real DNS name.

```bash
umask 077
mkdir -p "$PKI"
cockroach cert create-ca --certs-dir="$PKI" --ca-key="$PKI/ca.key"
cockroach cert create-node db.moodle-shop-production.svc.cluster.local 127.0.0.1 \
  --certs-dir="$PKI" --ca-key="$PKI/ca.key"
for user in root shop_migrator shop_app; do
  cockroach cert create-client "$user" --certs-dir="$PKI" \
    --ca-key="$PKI/ca.key" --lifetime=168h
done
```

These commands assume the K3s default cluster domain `cluster.local`. For a
different cluster domain, change the name in both the node certificate and
`PGHOST`. Use a website certificate and key at `$PKI/web.crt` and
`$PKI/web.key` for the next commands. Supply the certificate chain where
required. Do not copy any of these files into a source tree, build context,
Vite environment file, CI artifact or static directory.

Build the API and website images independently of any credentials:

```bash
docker build -t moodle-shop-api:production -f apps/backend/dockerfile .
docker build -t moodle-shop-web:production apps/web
```

The overlay references those tags for local imports. For deployment, override
both image references in your site Kustomization to the immutable image digests
you built and published to your registry, or import those exact images into K3s.
Update the site references for each release. The deployment requires K3s Secret
encryption and access-controlled storage, including for cluster backups.

```bash
PROD=deploy/kubernetes/overlays/production
NS=moodle-shop-production
kubectl --context "$CTX" apply -f "$PROD/namespace.yaml"
kubectl --context "$CTX" -n "$NS" create secret generic db-node-tls \
  --from-file="$PKI/ca.crt" --from-file="$PKI/node.crt" --from-file="$PKI/node.key" --dry-run=client -o yaml | kubectl --context "$CTX" -n "$NS" apply --server-side -f -
kubectl --context "$CTX" -n "$NS" create secret generic db-app-tls \
  --from-file="$PKI/ca.crt" --from-file="$PKI/client.shop_app.crt" \
  --from-file="$PKI/client.shop_app.key" --dry-run=client -o yaml | kubectl --context "$CTX" -n "$NS" apply --server-side -f -
kubectl --context "$CTX" -n "$NS" create secret tls shop-web-tls \
  --cert="$PKI/web.crt" --key="$PKI/web.key" --dry-run=client -o yaml | kubectl --context "$CTX" -n "$NS" apply --server-side -f -
kubectl --context "$CTX" apply -k "$PROD"
kubectl --context "$CTX" -n "$NS" rollout status statefulset/db --timeout=180s
```

Run SQL bootstrap and migrations over a loopback-only port-forward from a
private workstation with Kubernetes access. Leave this command running in a
separate terminal during initialization:

```bash
kubectl --context "$CTX" -n "$NS" port-forward --address 127.0.0.1 pod/db-0 32657:26257
```

Use the CockroachDB CLI in secure mode with `--certs-dir`. It validates the
server certificate for `127.0.0.1`, which is included for this tunnel. The
application uses the database Service DNS name and requires `verify-full`.

```bash
cockroach sql --certs-dir="$PKI" --host=127.0.0.1:32657 --user=root \
  --file="$PROD/bootstrap-roles.sql"
(
  set -e
  for migration in apps/backend/migrations/00[1-9]*.sql; do
    cockroach sql --certs-dir="$PKI" --host=127.0.0.1:32657 --user=shop_migrator --database=mydb \
      --file="$migration"
  done
  cockroach sql --certs-dir="$PKI" --host=127.0.0.1:32657 --user=shop_migrator --database=mydb \
    --file="$PROD/grant-runtime.sql"
  kubectl --context "$CTX" -n "$NS" rollout status deployment/backend --timeout=180s
  kubectl --context "$CTX" -n "$NS" rollout status deployment/web --timeout=180s
)
```

The migration role owns the catalog schema and can manage its objects. The
runtime role can read the catalog and manage rows in the account tables.
Reapply explicit runtime grants for future schema changes that require them.
Close the SQL tunnel after use. A missing Secret prevents the pod from
launching. The backend exits before binding HTTP when production credentials are
missing, malformed or rejected, or when server trust or hostname checks fail.
It remains unready until it can query the initialized catalog and, when accounts
are configured, the account schema. To serve account endpoints, set
`SHOP_PUBLIC_ORIGIN` in the operator-managed production API ConfigMap to the
exact deployed browser origin, such as `https://shop.example.org`. The backend
derives the WebAuthn RP ID from that origin's hostname. Before enabling
account routes, configure the shared key and trusted gateway addresses in
[abuse controls](abuse-controls.md). Keep public registration
disabled pending [#42](https://github.com/Aledinn/Moodle-theme-shop/issues/42) and operator approval of the policy documents.
The [community edge](../deploy/public-vps/Caddyfile.community) forwards
account routes and overwrites `X-Shop-Edge-Client-IP` with Caddy's connection
peer. Set `SHOP_OPERATOR_CIDR` to an approved operator network to restrict
the staff page and moderation API. The public VPS overlay trusts that header from the single-node cni0
address only. Verify this address on the target host and set
`SHOP_TRUSTED_PROXIES` for the web gateway pods. Keep the existing backend
NetworkPolicy. Rehearse header attribution, registration, submission,
moderation and rollback before applying `grant-community.sql` as schema
owner and setting `SHOP_APPROVED_AGREEMENT` to the current published revision.
On a community upgrade, reapply the community grants after the base runtime
grants, which otherwise revoke theme inserts.
The API rejects draft or stale revision values. Publish the release with its
community option to show account links while keeping design previews excluded.
The current [catalog export](database-recovery.md) excludes accounts and
community data. Record the operator's recovery and retention decision before
accepting real submissions and accounts.
For rollback, restore the read-only edge and disable community activation before
applying `revoke-community.sql`. Verify catalog reads and confirm the app role
cannot insert, update or delete themes or write to community moderation tables.
See the [account lifecycle](accounts.md) for retention, recovery and optional production SMTP setup.

## Rotation and diagnostics

For leaf renewal, issue fresh certificates into a separate secure directory
with the same identities and SANs. Replace the affected Secret through your
secret manager or pipe the matching `kubectl create secret … --dry-run=client -o
yaml` command directly to `kubectl apply --server-side -f -` in the same context.
Avoid storing that output. Restart and await the rollout of the workload that
uses the Secret (`statefulset/db`, `deployment/backend`, or `deployment/web`) and
check catalog access with TLS verification enabled. The single database node can
be briefly unavailable during a restart. Rotate the operator-only migration
and root certificates on the workstation. App certificates with the same
identity stay valid until expiry under the same CA. For a compromised key,
isolate access and terminate existing database sessions. For immediate trust
revocation, replace the CA and all dependent certificates. For planned CA
rotation, first distribute a bundle containing both CAs, rotate all leaf
certificates, then remove the retired CA and roll the affected workloads again.
See [CockroachDB certificate rotation](https://www.cockroachlabs.com/docs/v25.4/rotate-certificates).

For one-off monitoring and administration, an authorized operator can use:

```bash
kubectl --context "$CTX" -n "$NS" port-forward --address 127.0.0.1 deploy/backend 39090:9090
kubectl --context "$CTX" -n "$NS" port-forward --address 127.0.0.1 pod/db-0 38080:8080
```

Scrape `http://127.0.0.1:39090/metrics` from the workstation. For the CockroachDB
console use `https://127.0.0.1:38080` with the private CA trusted, and follow
CockroachDB's authenticated console procedures. Close both tunnels after use.
Keep the existing local monitoring overlay on local profiles only.

The gateway omits request access logs and HTTP error details. The API logs
bounded route, method, status, duration and a server-generated request ID at the
production entry point. Query strings, cookies, headers and request bodies stay
out of routine logs and labels. CockroachDB applies redaction before writing
routine log files and stderr. Keep SQL statement logging, raw traces, statement
bundles and sensitive diagnostics outside routine telemetry. Verify secret
mounts never appear in published image layers, browser assets or CI artifacts.
See [CockroachDB log configuration](https://www.cockroachlabs.com/docs/v25.4/configure-logs).

## Verification

Run the overlay on a disposable K3s instance with disposable credentials
and synthetic catalog data. In k3d, bind the API mapping to loopback and
publish only the website service port, also on loopback for the exercise.
Check public catalog and download through HTTPS. Verify legacy theme upload
through a private port-forward to backend port 8080. Through the private SQL
tunnel, connect as `shop_app` and confirm that update, delete,
truncate, schema creation and access to privileged system tables are refused.
Confirm that an absent certificate, a certificate for another SQL identity,
plaintext, an untrusted CA and a wrong server name are rejected.

From a pod outside the shop namespace and from the website pod, check that
direct backend metrics, CockroachDB SQL/console and Kubernetes administration
are unreachable where disallowed. Use pod IPs to distinguish network policy
enforcement from DNS failure. Verify public requests to internal paths return
404 and only the intended ports are published. Use a disposable labeled
pod without an API token or credentials to test each policy boundary.
Send distinctive synthetic content in cookies, query parameters, request IDs
and an uploaded theme. Search gateway/API/database logs, metrics and built
static files for those values and credential material. Use only a disposable
cluster for these checks and run the existing
[local cluster smoke](local-kubernetes.md) after stopping it.
