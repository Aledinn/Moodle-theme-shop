# Local Kubernetes replica experiments

Use the pinned kind and kubectl versions in the [Kubernetes CI workflow](../.github/workflows/kubernetes-ci.yml). With Docker running, execute from the repository root.

```sh
node --test tools/kubernetes/replica-load.test.mjs
node tools/kubernetes/local.mjs replica-smoke
node tools/kubernetes/local.mjs replica-full
```

The runner creates a new owned kind cluster and targets its private kubeconfig and the `moodle-shop-local` namespace. It collects evidence before removing the disposable cluster. Use only synthetic traffic. Both commands use the single-node local profile. Worker loss is outside this profile, and local workers on one host would still share that host's failure domain.

The dataset contains 60 themes derived from the portable editor fixture with stable IDs. Both replica counts use the same database and run a warmup before measurement. The catalog, detail and download mix is 60/30/10, with a rotating theme ID per ten offered requests. The smoke uses 10 offered requests per second, two seconds of warmup and eight seconds of measurement per replica count. The full run uses 40 requests per second, ten seconds of warmup and thirty seconds of measurement. The client reuses connections to the web gateway, caps outstanding requests at 64 and applies a two-second deadline per request. In the disposable experiment cluster, the gateway opens a fresh connection to the backend Service for each request so Kubernetes can select an endpoint for each connection. This adds upstream connection setup to the measured latency. The original smoke run with default upstream reuse served all 80 successful requests on one of two ready pods. Delayed or capacity-limited launch slots count as generator misses.

Each backend pod requests 100m CPU and 64 MiB memory and has limits of one CPU and 256 MiB. Two pods double the aggregate request to 200m and 128 MiB and the aggregate limit to two CPUs and 512 MiB. The web gateway and database stay at one replica. The database and gateway cache state is retained between measurements, with an explicit warmup in each phase.

Evidence is saved under `.cache/kubernetes-replica-evidence/<cluster>/`. The raw request files show observed status or timeout, schedule and latency. The summary records node capacity, image IDs, per-pod resource settings, HTTP outcomes, achieved and successful request rates, latency percentiles and generator CPU, RSS, event-loop lag and peak in-flight requests. Steady-state phases also capture per-pod counters from the API metrics listener and sample backend process CPU and RSS. These are process samples, so use the raw measurements with the recorded workload when comparing runs.

The full variant runs pod deletion, rollout restart, rollback and a separate database scale-down/restore while the generator continues sending traffic. The database phase runs for 100 seconds and starts the scale-down at five seconds. It requires both Services to lose their ready endpoints, records HTTP 5xx responses while the replicas share the database outage, and requires the backend to regain two ready endpoints and serve successful requests within the measurement window. The result records action start and finish, first and last observed failures and the first subsequent successful request inside the window. A null recovery timestamp means the window did not establish recovery or contained no failures. The final steady-state phase verifies that the application serves traffic again.

CI runs the steady-state comparison as part of the existing cluster smoke and retains the evidence as an artifact. Its assertions cover successful traffic, no missed launch slots and a positive request-counter change on every ready replica. Use the first valid full measurement to set explicit performance budgets. The dedicated readiness-loss/convergence test, drain verification, multi-worker profile and measured performance budgets remain follow-up work for issue #32.
