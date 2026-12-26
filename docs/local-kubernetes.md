# Local Kubernetes

For the HTTPS external entry point, use the [local TLS gateway profile](local-https.md).
For API metrics, dashboards and controlled outage alerts, use the
[local monitoring profile](observability.md).
For catalog backups and the isolated restore drill, use the
[database recovery runbook](database-recovery.md).
The port-forward profile below remains the baseline regression/development path.

This development stack uses kind **v0.33.0**, Kubernetes **v1.34.11** (node image
pinned by digest in `deploy/kubernetes/kind.yaml`), kubectl **1.34.x**, Docker
with Linux containers, and Node **24**. Allow roughly 4 CPUs and 6 GiB of Docker
memory. No cloud account, registry publication or ingress is needed. Compose
continues to work independently as documented in [local containers](local-containers.md).

Install kind from its [official release](https://github.com/kubernetes-sigs/kind/releases/tag/v0.33.0),
verify the platform binary against its accompanying SHA256 checksum, and put it
on PATH. `KIND_BIN` and `KUBECTL_BIN` can instead point to those executables.
Use the matching kubectl from the [official installation instructions](https://kubernetes.io/docs/tasks/tools/).

From a fresh checkout, in PowerShell or Bash:

```sh
node tools/kubernetes/local.mjs up
```

The command creates the named `moodle-shop-local` cluster, builds the existing
web/API Dockerfiles with explicit unique `<git-revision>-<build-id>` image tags,
loads them into kind, renders the local Kustomize overlay, validates it against
the API server, applies it and waits for database/bootstrap/API/web readiness.
Application images use `imagePullPolicy: Never`; there is no `latest` tag or paid
registry. The command takes at most 30 minutes plus bounded diagnostics/cleanup;
each subprocess, rollout and Job also has its own deadline.

It prints a loopback-only, temporary access command, for example:

```sh
kubectl --kubeconfig .cache/kubernetes/moodle-shop-local/kubeconfig --context kind-moodle-shop-local -n moodle-shop-local port-forward --address=127.0.0.1 service/web 8090:8080
```

Open `http://127.0.0.1:8090`; the API is on the same origin at `/api/themes`.
Stop forwarding with Ctrl+C. A fresh database starts empty. Run `up` again to
rebuild/reload/reapply and rerun the idempotent bootstrap without deleting data.
The migration ConfigMap is generated directly from
`apps/backend/migrations/000-local.sql`, `001.sql`, `002-accounts.sql`, `003-agreements.sql`, `004-recovery.sql`, `005-moderation.sql`, `006-abuse.sql`, `007-engagement.sql` and `008-comments.sql`. Production applies the eight schema migrations separately.

The script uses a private kubeconfig under `.cache/kubernetes/`, explicitly
specifies its context and namespace on every kubectl command, and does not change
the current user context. It refuses to adopt an existing cluster without its
local ownership record. Keep that directory while using the development cluster.
Remove this cluster **and its local database data** when finished:

```sh
node tools/kubernetes/local.mjs down
```

## Resources and behavior

`deploy/kubernetes/base/` defines internal ClusterIP Services, web/API Deployments,
the single CockroachDB StatefulSet and its 1 GiB PVC, a bounded bootstrap Job,
configuration, and requests/limits and probes for every long-running container.
`overlays/local/` adds the namespace and a generated development Secret referenced
by the API. Its `root` user and empty password match `--insecure`; these are
deliberate local defaults, not real credentials. The SQL port and admin console
have no host ports, NodePorts, LoadBalancers or port-forwards. Cluster-internal
access is trusted; this configuration is unsuitable for shared/public clusters.

API startup/liveness use `/health`; readiness uses the implemented bounded `/ready`
database/schema check. A database outage removes API endpoints without triggering
liveness restarts of an otherwise live process. The 25-second termination grace
exceeds Go's 15-second SIGTERM drain. Web probes use local `/healthz`, so an API
outage does not restart Nginx. See [Kubernetes probe semantics](https://kubernetes.io/docs/concepts/workloads/pods/probes/).

The mounted Kubernetes Nginx configuration resolves `backend` via cluster DNS at
startup to its stable Service IP. API Pod replacement changes Service endpoints,
so Nginx stays running and keeps routing. It never assumes Compose's `127.0.0.11`
resolver exists. Recreating the backend **Service** with a different ClusterIP
requires a web rollout. The existing Compose template and path are preserved.

This is **not high availability**: there is one database, one web/API replica,
and the kind nodes and local storage all share one host. PVC data survives Pod
replacement, not cluster deletion, host loss or local Docker storage loss. Even
adding more local nodes would not provide host failure isolation. This issue
provides a foundation for routing/resilience experiments, not production hosting.

## Executable verification

Install the locked browser/extension dependencies once:

```sh
npm ci --prefix apps/web
npm ci --prefix apps/extension
```

From `apps/web`, run `npx playwright install chromium` (Linux CI adds
`--with-deps`), then from the repository root:

```sh
node tools/kubernetes/local.mjs render
node tools/kubernetes/local.mjs smoke
```

The bounded smoke creates a unique `moodle-shop-test-*` cluster and fresh PVC,
checks empty API/browser initialization, inserts only the controlled shared
`editor-export.json` fixture twice, reruns the actual bootstrap Job, and proves
catalog/details/deep-link refresh and browser/API JSON downloads. It replaces
the API Pod while requiring Nginx to stay running, then replaces the database Pod
and checks the same sample remains. It also runs the existing browser smoke and
complete website-to-extension import/apply flow against the cluster origin and
a local Moodle fixture. It never contacts a university site.

HTTP requests, browser operations, commands and waits have deadlines. A `finally`
block closes the browser/port-forward and deletes only the test cluster created
by that invocation. CI additionally uses an `always()` cleanup for its exact
run-specific name if interrupted. No command deletes a cluster it found already
existing. A hard kill/power loss may require manually deleting the printed test
cluster by exact name; never delete unrelated clusters or Docker volumes.

[Local Kubernetes CI](../.github/workflows/kubernetes-ci.yml) renders the overlay
and executes server-side validation and this smoke with pinned kind/kubectl.
[Extended Kubernetes CI](../.github/workflows/kubernetes-extended.yml) runs the
trusted HTTPS, API outage, Prometheus rule, and live monitoring checks when
relevant deployment files change. It also runs weekly and supports manual
dispatch from GitHub Actions for pre-release verification. Both workflows use
the [same pinned tool installer](../.github/actions/setup-local-kubernetes/action.yml).
The existing [flow checks](complete-flow.md) and Compose smoke remain separate
regression checks. Failed smoke output includes scoped Pod/PVC/Job status,
events and bootstrap/API log tails; no kubeconfig or Secret dump is uploaded.
