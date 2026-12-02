# Local HTTPS gateway

This profile implements issue #30 on top of the [local Kubernetes stack](local-kubernetes.md).
It uses **Envoy Gateway v1.10.0**, pinned in `tools/kubernetes/tls.mjs`, including
the release's Gateway API and Envoy CRDs. The installer is the upstream
[versioned install.yaml](https://gateway.envoyproxy.io/docs/install/install-yaml/).
Only the script's owned kind cluster is modified; do not apply this cluster-wide
installer to a shared cluster with existing Gateway API CRDs/controllers.

Use the kind/kubectl/Docker/Node versions from the local Kubernetes guide and
OpenSSL **3.x** on PATH (`OPENSSL_BIN` may point to its executable). No Helm,
paid load balancer, DNS provider, or registry publication is required. Allow
additional memory for the controller and Envoy proxy. Ports **8080 and 8443**
must be free for persistent `tls-up`; the disposable smoke selects free loopback
ports and renders its redirect with the chosen HTTPS port.

```sh
node tools/kubernetes/local.mjs tls-render
node tools/kubernetes/local.mjs tls-up
```

`tls-up` creates a separate `moodle-shop-tls` cluster, builds/loads the same app
images, installs the controller, creates the local certificate Secret, validates
the overlay against the server, and waits for application readiness and Gateway
programming. Repeated `tls-up` retains the PVC and CA and renews the leaf
certificate. The older `up`/`smoke` port-forward profile remains available as
the #29 regression check; HTTPS is the documented external access profile.

For browser use, add `127.0.0.1 moodle-shop.test` to your hosts file (Windows:
`C:\Windows\System32\drivers\etc\hosts`; Linux/macOS: `/etc/hosts`). Import
`.cache/kubernetes/moodle-shop-tls/ca.crt` into the browser/OS trusted certificate
authorities, scoped to your development machine. Review its fingerprint with
`openssl x509 -in .cache/kubernetes/moodle-shop-tls/ca.crt -noout -fingerprint -sha256`
before trusting it. Then open **https://moodle-shop.test:8443**.
**http://moodle-shop.test:8080** redirects there, retaining path and query.
Only the HTTP listener has the redirect route, so HTTPS cannot loop.

The private CA and leaf keys are generated locally under the ignored `.cache/`
directory; they and the TLS Secret are never checked in or uploaded as artifacts.
The CA lasts 30 days and leaf certificates 7 days. After CA expiry, remove this
profile and recreate it, then replace the trusted CA. Remove this CA from your
trust store when finished. The script does not edit hosts or global trust stores.
Use filesystem permissions appropriate to your machine for the local private keys.

For a client without hosts-file or global trust changes:

```sh
curl --cacert .cache/kubernetes/moodle-shop-tls/ca.crt --resolve moodle-shop.test:8443:127.0.0.1 https://moodle-shop.test:8443/api/themes
```

Never use `-k`, `NODE_TLS_REJECT_UNAUTHORIZED=0`, or browser certificate bypasses.

## Request path and boundaries

1. **External listener:** kind's Docker port mappings bind only `127.0.0.1`,
   forwarding host 8080/8443 to node 30080/30443. Envoy's NodePort Service accepts
   these connections. This is a local entry point, not a managed-cloud load balancer.
2. **HTTP routing and TLS:** the Envoy controller reconciles GatewayClass,
   Gateway, HTTPRoute and the local certificate Secret into Envoy configuration.
   Envoy terminates TLS for `moodle-shop.test`. The HTTPS HTTPRoute sends the
   element prefix `/api` (including exact `/api` and `/api/*`) to `backend:8080`,
   preserving path/query, and other requests to `web:8080`. `/apix` and `/apiary`
   are website paths. No URL rewrite, error interception or SQL/admin/metrics
   backend reference is configured. Unknown hostnames have no matching listener.
3. **Service endpoint selection:** Kubernetes Service selectors and EndpointSlices
   identify ready Pods; Envoy watches these and selects ready backend endpoints.
   Application Services stay ClusterIP. No Compose DNS resolver is involved.
4. **Application readiness:** Go `/ready` checks database/schema availability;
   unready API Pods leave eligible endpoints after convergence. Nginx `/healthz`
   checks static serving independently. Gateway `Programmed` does not replace
   application readiness or an actual traffic check.

The TLS overlay replaces the mounted Kubernetes Nginx configuration with static
serving only. `/api` reaching Nginx fails closed with 404. Deep-link navigations
return `index.html`; missing `/assets/`, `/design/` and dotted filenames remain
404 even with `Accept: text/html`. API errors and attachments pass directly
through Envoy. The Go catch-all currently returns a JSON API banner for unknown
paths such as `/api`; the gateway preserves this existing behavior. Compose's
Nginx template and Docker DNS proxy remain unchanged, as does the #29 overlay.

The database SQL/admin ports and controller/proxy metrics/admin ports have no
public HTTPRoute or host mappings. This is an insecure single-node development
database with no network isolation from other cluster workloads. HTTPS at the
edge does not secure database traffic or provide host/database high availability.

## Automated validation and cleanup

```sh
node tools/kubernetes/local.mjs tls-smoke
node tools/kubernetes/local.mjs tls-down
```

The bounded smoke owns a fresh `moodle-shop-test-*` cluster/PVC and trusts only
its generated CA in the Node HTTPS client, keeping hostname/SNI verification.
Its DNS override maps only `moodle-shop.test` to loopback; global trust and hosts
remain untouched. A wrong-CA request must fail. It checks redirects without
loops, catalog/query handling, exact-prefix and near-prefix cases, existing API
JSON errors, the shared fixture with ID `9007199254740993`, attachment headers
and byte stability, deep-link refresh HTTP responses, real/missing assets,
API scale-to-zero outage (503 rather than SPA HTML), recovery without restarting
web, and fixture retention after database Pod replacement. It checks route
Accepted/ResolvedRefs conditions. Browser rendering and extension import/apply
remain covered by the separate #29 and Compose smoke checks; this HTTPS smoke
does not claim to execute a browser refresh or import into live Moodle.

Requests and retries have deadlines within the existing 30-minute execution
budget. Cleanup deletes only this invocation's owned test cluster, including
generated keys; persistent `tls-up` state remains until `tls-down`. CI runs both
profiles, and interrupted-run cleanup is scoped to the recorded test-cluster name.
Do not delete arbitrary clusters, Docker volumes, hosts entries or trust roots.
