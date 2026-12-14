# Local Kubernetes replica experiments

Use the pinned kind and kubectl versions in the [Kubernetes CI workflow](../.github/workflows/kubernetes-ci.yml). With Docker running, execute from the repository root.

```sh
node --test tools/kubernetes/replica-load.test.mjs
node tools/kubernetes/local.mjs replica-smoke
node tools/kubernetes/local.mjs replica-full
node tools/kubernetes/local.mjs replica-multi-worker
```

The runner creates a new owned kind cluster and targets its private kubeconfig and the `moodle-shop-local` namespace. It collects evidence before removing the disposable cluster. Use only synthetic traffic. The smoke and full commands use the single-node profile. The separate multi-worker command keeps the database, gateway and storage on the control plane and places one API replica on each worker. It stops one owned worker container during a 180-second run at 10 requests per second. After its API endpoint leaves the Service, it waits ten seconds before restarting the worker. The final five seconds before restart and the first five seconds after both endpoints recover must serve every offered request. The rest of the worker-loss phase permits at most 1% generator misses, which remain in the raw results and count against achieved throughput. The control plane and both workers share a host, so the experiment measures local worker loss only.

The dataset contains 60 themes derived from the portable editor fixture with stable IDs. Both replica counts use the same database and run a warmup before measurement. The catalog, detail and download mix is 60/30/10, with a rotating theme ID per ten offered requests. The smoke uses 10 offered requests per second, two seconds of warmup and eight seconds of measurement per replica count. The full run uses 40 requests per second, ten seconds of warmup and thirty seconds of measurement. The client reuses connections to the web gateway, caps outstanding requests at 64 and applies a two-second deadline per request. In the disposable experiment cluster, the gateway opens a fresh connection to the backend Service for each request so Kubernetes can select an endpoint for each connection. This adds upstream connection setup to the measured latency. The original smoke run with default upstream reuse served all 80 successful requests on one of two ready pods. Delayed or capacity-limited launch slots count as generator misses.

Each backend pod requests 100m CPU and 64 MiB memory and has limits of one CPU and 256 MiB. Two pods double the aggregate request to 200m and 128 MiB and the aggregate limit to two CPUs and 512 MiB. The web gateway and database stay at one replica. The database and gateway cache state is retained between measurements, with an explicit warmup in each phase.

Evidence is saved under `.cache/kubernetes-replica-evidence/<cluster>/`. The raw request files show observed status or timeout, schedule and latency. The summary records node capacity, image IDs, per-pod resource settings, HTTP outcomes, achieved and successful request rates, latency percentiles and generator CPU, RSS, event-loop lag and peak in-flight requests. Each traffic phase samples API process CPU, RSS and request counters from ready pods before and after the measurement. Compare samples by pod UID. A pod that is no longer ready at the end has no after sample.

The full variant runs pod deletion, rollout restart, rollback and a separate database scale-down/restore while the generator continues sending traffic. The database phase runs for 150 seconds, starts the scale-down at five seconds and caps concurrency at 128 to sustain 40 requests per second when requests take the full two-second deadline. It allows CockroachDB's 60-second termination grace period plus time for API readiness probes and endpoint propagation. It requires both Services to lose their ready endpoints, records HTTP 5xx responses while the replicas share the database outage, and requires the backend to regain two ready endpoints and serve successful requests within the measurement window. The result records action start and finish, first and last observed failures and the first subsequent successful request inside the window. A null recovery timestamp means the window did not establish recovery or contained no failures. The final steady-state phase verifies that the application serves traffic again.

For drain verification, the full command builds an explicit experiment image with an eight-second probe handler. The gateway sends a probe, the runner identifies the pod that accepted it from its log, and Kubernetes deletes that pod. The check observes the pod in termination while the request is still in flight and requires a successful response from the same pod confirming it observed SIGTERM. The standard release build excludes the probe. For isolated readiness loss, the runner sets one pod's custom readiness gate to false, waits for the EndpointSlice and allows two seconds for routing propagation. It checks that the still-running target's API request counter stays flat during ten seconds of traffic while the peer's counter increases. The final five seconds must serve every offered request. The runner then restores readiness and verifies traffic on both pods again.

CI runs the steady-state comparison as part of the existing cluster smoke and retains its evidence as an artifact. It requires successful traffic, zero missed launch slots and a positive request-counter change on every ready replica.

The initial successful 40-request/s Windows kind baseline served 1,200 of 1,200 requests in both steady phases. The higher observed steady p95 and p99 were 5.94 ms and 11.41 ms. Pod deletion, restart and rollback had 1, 27 and 28 failures. The longest recovery after the fault was about 12 seconds for those three API scenarios and 75 seconds for database unavailability. The full command uses these fixed budgets for later runs, allowing margin for scheduling and shared-host variation.

| Phase | Acceptance budget |
| --- | --- |
| Steady state | At least 39.5 successful requests/s, all offered requests successful, p95 at most 25 ms and p99 at most 50 ms |
| Pod deletion | At most 1% failed requests and recovery within 15 seconds of the fault if any request failed |
| Restart and rollback | At most 10% failed requests and recovery within 18 seconds of the fault if any request failed |
| Database outage | Confirm the outage and restore Service traffic within 120 seconds of the fault |

These are local regression budgets at the documented offered rate. Both replica counts sustained 40 requests/s in the baseline, so it establishes routing and low-load behavior. A capacity claim would require a higher offered rate and evidence that the generator can sustain it.
