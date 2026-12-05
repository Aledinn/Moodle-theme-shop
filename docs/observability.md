# Local operational telemetry

Issue #31 adds measurements for experiments, not availability or performance
claims. Start from the [local Kubernetes prerequisites](local-kubernetes.md),
with Docker 28+ (platform-specific image archives), at least 8 GiB free on the
workspace drive and sufficient Docker storage, roughly 4 CPUs and 8 GiB Docker
memory for the monitored stack. Bootstrap checks workspace free space before
creating or modifying a cluster:

```sh
node tools/kubernetes/local.mjs monitor-render
node tools/kubernetes/local.mjs monitor-up
```

This creates the owned `moodle-shop-monitor` kind cluster and the same shop,
database/PVC and bootstrap resources as the local profile, plus pinned
Prometheus 3.10.0, Grafana 12.3.0 and kube-state-metrics 2.18.0. Runtime images
are pulled and loaded before rollout deadlines. Application images are built
from this checkout with unique tags. Compose remains independent.

For temporary access, use two terminals from the repository root:

```sh
kubectl --kubeconfig .cache/kubernetes/moodle-shop-monitor/kubeconfig --context kind-moodle-shop-monitor -n moodle-shop-local port-forward --address=127.0.0.1 service/prometheus 9091:9090
kubectl --kubeconfig .cache/kubernetes/moodle-shop-monitor/kubeconfig --context kind-moodle-shop-monitor -n moodle-shop-local port-forward --address=127.0.0.1 service/grafana 3000:3000
```

Open `http://127.0.0.1:3000/d/shop-operations` for the provisioned dashboard,
or `http://127.0.0.1:9091/alerts` for evaluated alerts. Grafana permits anonymous
Viewer access only, disables basic auth/login/signup and creates no initial
admin account. There is no notification receiver or external message delivery.
Stop forwarding with Ctrl+C. Remove this cluster and its database data with:

```sh
node tools/kubernetes/local.mjs monitor-down
```

All monitoring Services are ClusterIP; API metrics have no Service or public
route. No monitoring host ports, NodePorts, LoadBalancers or Ingress are added.
The API defaults to `METRICS_ADDR=127.0.0.1:9090` outside Kubernetes; only the
monitoring overlay binds it to the Pod network. `/metrics` on port 8080 never
serves telemetry. The cluster trusts its internal network; this is not a shared
or production deployment. Do not expose these unauthenticated endpoints publicly.

The collector ServiceAccount reads Pod metadata for app/gateway discovery and
uses `nodes/proxy` for the existing kubelet cAdvisor endpoint. That proxy
permission is broader than a metrics-only API; keep this profile local. State
metrics use a separate account limited to Pod/Deployment list/watch in the shop
namespace. Kubelet samples are filtered to the shop namespace and the required
CPU/memory counters; scrape/sample/query limits bound collection work.

To include the existing TLS gateway, use `tls-monitor-render`, `tls-monitor-up`
and `tls-monitor-down` instead. This composes the unchanged gateway/Nginx
configuration with monitoring in the owned `moodle-shop-tls-monitor` cluster.
Follow the [TLS trust setup](local-https.md), substituting that cluster name in
the cache paths. Use its kubeconfig/context for the same loopback port-forwards.
The Envoy job reuses the proxy's `/stats/prometheus` endpoint on port 19001;
without the TLS profile its dashboard panel is intentionally empty.

## Measurements, units and privacy

The official [Prometheus Go client](https://prometheus.io/docs/guides/go-application/)
exports `shop_http_requests_total{route,method,status}`, `shop_http_in_flight`
and `shop_http_request_duration_seconds` histograms. Route labels are a fixed
set of templates (including `/api/themes/{id}/download` and `unmatched`).
Methods use a fixed HTTP allowlist plus `OTHER`. Status codes provide error
counts without adding arbitrary error messages. IDs, query strings, URLs,
authors and theme content never become labels. Scrapes run separately and do
not inflate application request counts. The HTTP wrapper measures responses
outside the timeout handler, including timeout 503s.

Go/process collectors and `go_sql_*` database-pool metrics use the static pool
name `shop`. `shop_database_ready` reports the last bounded schema/database
readiness check, initially zero; `shop_database_checks_total{result}` counts
success/failure. This is sampled readiness, not a per-query success claim.
Prometheus discovers Running API Pods even when unready, while normal Service
traffic stops reaching them. Existing [kubelet resource metrics](https://kubernetes.io/docs/concepts/cluster-administration/observability/)
and kube-state-metrics supply CPU, memory, restarts, configured limits, readiness
and available Deployment replicas.

Each completed API request emits one JSON `http_request` log with a validated
or generated `X-Request-ID`, bounded route/method, status and duration in seconds.
One incoming ID of 1–64 ASCII letters/digits/underscore/hyphen is accepted;
otherwise a fresh random 128-bit hexadecimal ID is returned and logged. Request
bodies, raw paths/queries, cookies, credentials and theme content are omitted.
Handler error events also omit raw database/validation errors, which may contain
submitted values. Logs stay on stdout; no log-storage service is introduced.

The dashboard defaults to the last 30 minutes and refreshes every 15 seconds.
Rates and p50/p95/p99 latency use explicit 5-minute windows; restart/error
increases use the selected display range. Panels label requests/second,
seconds, CPU cores, bytes, fractions and counts. Pod legends support replica
comparison. Histogram quantiles are estimates and need enough traffic.

Initial operational rules in `deploy/kubernetes/overlays/monitoring/alerts.yml`:

| Rule | Starting threshold | Hold |
| --- | --- | --- |
| Sustained API errors | API 5xx fraction >10%, 5-minute rate | 2 minutes |
| Serving replicas unavailable | Available API replicas <1 | 1 minute |
| Database not ready | At least one API database readiness signal is zero | 1 minute |
| API telemetry missing | No API targets, or all scrapes failing | 1 minute |

These are configurable starting rules, not an SLO or demonstrated availability.
Edit the rule file and rerun `*-up` to provision changes. Prometheus stores at
most 6 hours / 256 MB of retained TSDB blocks in a 512 MiB ephemeral volume;
WAL/head data also needs space within that volume. Its CPU/memory request is
100m/256 MiB and limit 1 core/512 MiB. Grafana uses 50m/128 MiB requested and
500m/256 MiB limited, with 128 MiB ephemeral storage. State metrics use
25m/32 MiB requested and 200m/128 MiB limited. Pod replacement discards monitoring
history. A single database and one host still do not provide high availability.

## Executable validation

```sh
node tools/kubernetes/local.mjs monitor-smoke
# Also validate existing gateway metrics and outage responses:
node tools/kubernetes/local.mjs tls-monitor-smoke
```

Both commands create a fresh owned `moodle-shop-test-*` cluster and use bounded
HTTP requests, commands, alert waits and a 30-minute overall deadline. They
verify the provisioned Grafana dashboard, Go/DB pool/state/resource collection,
normal shared fixture catalog/details/download traffic, a controlled 400 and
histogram/count updates. They then scale only the test database to zero, send
controlled 500s through a pre-established API Pod port-forward, verify database
readiness failure and three firing operational alerts, restore the database,
verify fixture retention and resolved alerts, and require the API Pod UID and
restart count to remain unchanged. The TLS version also requires an Envoy
scrape, request metric and gateway 5xx/recovery. Each TLS snapshot records the
actual gateway status: a database failure can propagate as an API 500. The pre-established direct
forward deliberately bypasses Service readiness to exercise API error handling.

Smoke replaces only its in-memory rule ConfigMap with short test thresholds:
`MONITOR_TEST_ERROR_COUNT` (1–10, default 1 errors in 1 minute) and
`MONITOR_TEST_HOLD_SECONDS` (1–30, default 15). It does not change the checked-in
operational rules. Normal/outage/recovery metric snapshots, scrape durations
and sample counts remain in `.cache/kubernetes-evidence/<cluster>.json` after
scoped cluster cleanup. CI retains only those metric snapshots for 7 days.

CI also runs pinned `promtool check config --syntax-only` and
`promtool test rules alerts.test.yml` against the original operational rules;
the live smoke validates service-account files, discovery and access. No
browser automation is needed for this telemetry check; the existing browser
and Compose flow checks remain separate.

Scrape duration/sample counts are collection diagnostics, not a measurement of
application instrumentation overhead. Future load tests must record workload,
versions, replica count, rate window, collector/app CPU/memory, scrape duration
and samples, and compare the same load with collection enabled/disabled before
making performance claims. No performance or availability achievement is
asserted by this change.
