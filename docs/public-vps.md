# One-VPS public catalog

Use this profile for the curated read-only catalog on a dedicated Ubuntu Server
26.04 LTS or 24.04 LTS amd64 VPS with systemd. The initial sizing target is 4 vCPU, 8 GiB RAM and
80 GiB SSD. Budget approximately 2 GiB and 25 GiB for K3s and its images, 2 GiB
and 25 GiB for CockroachDB and data, 1 GiB and 5 GiB for private monitoring, and
the remainder for the website, edge, upgrades and operating-system headroom.
The baseline is K3s v1.36.2+k3s1, Caddy 2.10 or later in the supported 2.x series,
and CockroachDB v25.4.17 as pinned by the production overlay. Record the exact
host package and runtime versions in the deployment log. Verify vendor support
and apply security updates using the rehearsal checklist before changing pins.
A single VPS has no host-level high availability.
[K3s requirements](https://docs.k3s.io/installation/requirements) ·
[Ubuntu 26.04 release notes](https://documentation.ubuntu.com/release-notes/26.04/) ·
[Ubuntu 24.04 release notes](https://documentation.ubuntu.com/release-notes/24.04/) ·
[Caddy HTTPS](https://caddyserver.com/docs/automatic-https)

Estimate recurring hosting at USD 20–50/month, an independent backup
destination at USD 3–10/month and domain registration at USD 10–30/year.
These are planning allowances. Confirm actual prices, traffic charges and
retention costs with the chosen providers before purchase.

## Owner-controlled setup

Provider purchase, paid resources, DNS edits, release publication and public
rollout each require owner authorization. Record the host identity, approved
domain, ACME registration email, SSH operator network, off-host storage, alert
webhook and approved release digests. Use a disposable owned server for the
first rehearsal. Install updated packages from the OS repositories and use an
individual privileged operator account.

Before installing K3s, record the OS release (`cat /etc/os-release`),
architecture and kernel (`uname -m`, `uname -r`), systemd version
(`systemctl --version`), and cgroup filesystem (`stat -fc %T /sys/fs/cgroup`).
Check that the host reports `x86_64` and `cgroup2fs`. Run the rehearsal checklist
on the Ubuntu release and package versions selected for rollout. Record that
result before deploying publicly.

Configure both provider and host firewalls before K3s. Permit SSH only from
the operator network, public TCP 80/443, established replies, and the
pod/service traffic required by K3s. Do not expose node API, kubelet,
CockroachDB, monitoring or SSH publicly. Apply the same boundary to IPv6 if
enabled and confirm there is no directly reachable node port. Install
`sshd-shop.conf` as a site drop-in. Run `sshd -t` and reload
`ssh.service` with `systemctl reload ssh.service`. Check the effective
`sshd -T` settings for the intended operator and source network, including
`AuthenticationMethods`, `PasswordAuthentication`, and
`KbdInteractiveAuthentication`. Keep the original session open until a
second key-authenticated session succeeds and password and keyboard-interactive
authentication are rejected. Key-based access and
private local administration are required for initial provisioning. Follow
the K3s firewall guidance for the selected pod and service CIDRs.
[K3s networking and firewall requirements](https://docs.k3s.io/installation/requirements#networking)

Place [k3s-config.yaml](../deploy/public-vps/k3s-config.yaml) at
`/etc/rancher/k3s/config.yaml`. From the
[pinned K3s release](https://github.com/k3s-io/k3s/releases/tag/v1.36.2%2Bk3s1),
download the amd64 `k3s` binary and `sha256sum-amd64.txt` into a private
directory. Verify the binary with
`sha256sum --check --ignore-missing sha256sum-amd64.txt`. Install the verified
binary as `/usr/local/bin/k3s` with mode 0755. Download and review the official
installer from `https://get.k3s.io`, then run the saved installer as root
with `INSTALL_K3S_SKIP_DOWNLOAD=true` and `INSTALL_K3S_EXEC=server`. Verify
the node becomes Ready with `k3s kubectl get nodes`.
Leave the K3s data directory and local-path provisioner on persistent SSD
storage at `/var/lib/rancher/k3s`. Keep the admin kubeconfig root-readable only.
Caddy retains ACME state at `/var/lib/caddy`. Keep credentials and operator
configuration under `/etc/moodle-shop` with service-specific permissions.
[K3s installation options](https://docs.k3s.io/installation/configuration)

Provision certificate-authenticated CockroachDB roles, secrets, and schema
from [the production profile](production-kubernetes.md). Use a dedicated
production SQL CA. For the private web hop, issue a separate certificate with
SAN `shop-web.internal` from an operator-managed production CA and install it
in `shop-web-tls`. Install that CA's trust bundle as
`/etc/caddy/shop-web-ca.pem`. Keep both CA keys offline. Apply the production
namespace and create its Secrets before rendering the public overlay. Leave
`SHOP_PUBLIC_ORIGIN` unset for this initial release. When following the
production guide, reuse its certificate, namespace, Secret, and SQL steps.
Use the digest-based commands below for workloads and apply the SQL steps
after the database starts. Skip the production guide's local image builds,
its direct production-overlay apply, and its load-balancer setup.
The edge permits catalog
reads, assets, and policy pages only. Account routes, writes and design samples
are excluded.

## Release, rollback and public routing

Run the [manual release workflow](../.github/workflows/publish-public-shop.yml)
on `main` only after release authorization. It pushes both images under
unique build tags, verifies that both digests resolve, and publishes a
`shop-vMAJOR.MINOR.PATCH` GitHub release containing the single
`shop-release.json` descriptor. The descriptor identifies the source commit
and both immutable image references. Treat only a published descriptor as a
deployable version. Retrying a failed publication must use a new version if
the prior attempt already reserved the release name. For private GHCR packages,
configure the server's root-owned mode-0600 `/etc/rancher/k3s/registries.yaml`
with a dedicated packaging identity that can read the specific packages.

```yaml
configs:
  "ghcr.io":
    auth:
      username: REGISTRY_READ_IDENTITY
      password: REGISTRY_READ_TOKEN
```

Set the credential through the operator's secret store. Restart K3s during
the rehearsal so containerd picks up the registry configuration. Verify
pulling the two approved digests before touching the running workloads.
[K3s private registry configuration](https://docs.k3s.io/installation/private-registry) Pull-request verification
does not publish images or deploy.

On the authorized host, use a checkout at the recorded release SHA. Preview,
validate and apply the digest pair from the repository root:

```bash
bash deploy/public-vps/release.sh render "$CTX" "$API_DIGEST_REF" "$WEB_DIGEST_REF"
bash deploy/public-vps/release.sh check "$CTX" "$API_DIGEST_REF" "$WEB_DIGEST_REF"
bash deploy/public-vps/release.sh apply "$CTX" "$API_DIGEST_REF" "$WEB_DIGEST_REF"
kubectl --context "$CTX" -n moodle-shop-production rollout status statefulset/db --timeout=180s
```

On first install, apply each SQL migration as documented in the production
guide before waiting for API readiness. Migrations initialize an empty catalog.
Restore an operator-approved catalog artifact into the empty database using
the [catalog restore procedure](database-recovery.md#restore-and-check-the-api)
with the production TLS connection and the target cluster UUID. For rehearsal,
create that artifact in a separate disposable source with the repository's
synthetic theme fixture. Before opening the edge, verify an expected theme ID,
details, and the portable bytes via a private forward. Record the approved
artifact and theme IDs. For upgrades, take and verify an off-host backup first.
Apply only migrations shown to be backward-compatible with the preceding release
if using image rollback. After the first migration and for every upgrade or
rollback, wait for both application deployments to complete their rollouts:

```bash
kubectl --context "$CTX" -n moodle-shop-production rollout status deployment/backend --timeout=180s
kubectl --context "$CTX" -n moodle-shop-production rollout status deployment/web --timeout=180s
```

Treat either timeout as a failed release even when old replicas still serve
traffic. Verify the public endpoint after both commands pass, then mark the
digest pair as last known good. If rollout or endpoint verification fails,
reapply the previous checkout and digest pair, then repeat both checks.
A schema-incompatible rollback requires the isolated restoration procedure below.

Caddy terminates public TLS, renews certificates, and redirects HTTP to HTTPS.
Install `caddy` from the vendor's signed stable APT repository using the
[official Ubuntu installation steps](https://caddyserver.com/docs/install#debian-ubuntu-raspbian).
Before installing, confirm `apt-cache policy caddy` selects the vendor
repository and a supported 2.x candidate at or above 2.10. Verify the
installed version with `caddy version`. The package starts a default service,
so keep edge traffic blocked during installation and stop that service
until the shop configuration is ready.
Configure its systemd environment with `SHOP_DOMAIN` and
`SHOP_ACME_EMAIL`, then install [Caddyfile](../deploy/public-vps/Caddyfile)
as the service configuration. Validate it as the Caddy service user. The
private ClusterIP `10.43.0.80:443` is reserved for the website, and Caddy
verifies the upstream hostname and production CA. Use the ACME staging
endpoint for a DNS rehearsal, then switch to the default trusted issuer for
production. After authorization, point the domain to the host, open ports
80 and 443, and enable and start `caddy` with `systemctl enable --now caddy`.
Verify
both public ports from outside the management network. Publish AAAA only
if IPv6 is actually routed and its firewall has been verified.
[Caddy automatic issuance and renewal](https://caddyserver.com/docs/automatic-https)

## Service identities and private forwarding

Apply [forward-rbac.yaml](../deploy/public-vps/forward-rbac.yaml) to the
production namespace with the operator context. Issue two separate approved,
time-bounded Kubernetes client certificates. Use the certificate common names
`shop-backup-forward` and `shop-metrics-forward`, with no privileged group
membership. Use an operator-approved Kubernetes signing request with signer
`kubernetes.io/kube-apiserver-client` and usage `client auth`. Build separate
single-context kubeconfigs that use the local K3s API and its trusted server
CA, and the respective client certificate and key. Keep them out of source
control. Do not copy the admin kubeconfig to the services. Schedule renewal
before expiry and verify each service after credential rotation.

The backup identity can forward to the database pod. The metrics role
locates the backend deployment's current pod. Kubernetes grants port forward
at the pod level, so protect the metrics kubeconfig as a private namespace
credential and keep it on this host. Neither identity needs Secret reads.
In the rehearsal, verify both forwards and confirm that Secret reads and
forwarding outside the namespace are denied when using either kubeconfig.

## Backup, restore and recovery

Build the existing `catalog-recovery` command from the approved release with
Go 1.26.4 and install it as `/usr/local/bin/shop-catalog-recovery`. Create a
dedicated certificate-authenticated `shop_backup` role using
[grant-backup.sql](../deploy/public-vps/grant-backup.sql). Use the same
verified SQL TLS settings as the production profile, except connect to
`127.0.0.1:32658` using the backup identity. Give the backup account a
private Kubernetes kubeconfig with only namespace-scoped pod discovery and
port-forward permissions required for the database pod. Keep it separate
from the API metrics forward's kubeconfig.

Mount an approved separate-host NFS, CIFS or SSHFS destination at a dedicated
mountpoint. For NFS/CIFS use a private network and encrypted
transport or a VPN. For SSHFS, pin the storage server's SSH host key.
Confirm independent failure domains, filesystem hard-link support,
encryption and off-host capacity. Configure a persistent network filesystem
mount in `/etc/fstab` or a systemd mount unit. Create OS user and group
`shop-backup` and grant it write access to the dedicated mount and Prometheus
textfile directory. Install the
[site drop-in template](../deploy/public-vps/shop-catalog-backup-site.conf.example)
as `/etc/systemd/system/shop-catalog-backup.service.d/site.conf` and replace its
example mount path and unit name. Derive the unit name with
`systemd-escape --path --suffix=mount "$SHOP_BACKUP_MOUNT"`. The service
waits for the mount attempt to finish. If it failed, the script's mount check
fails inside the backup service and invokes its failure-reporting unit.
Verify both reboot mounting and failure reporting during the rehearsal.
Install the two backup scripts as
`/usr/local/libexec/shop-catalog-backup` and
`/usr/local/libexec/shop-backup-failed`, then install the matching three
systemd unit files from the same directory.

Set `SHOP_BACKUP_MOUNT`, `SHOP_BACKUP_SOURCE_DSN`, `SHOP_BACKUP_EXPECTED_CLUSTER_ID`,
`SHOP_BACKUP_CONTEXT`,
`SHOP_BACKUP_KUBECONFIG` and optionally `SHOP_BACKUP_RETENTION_DAYS` in
`/etc/moodle-shop/backup.env`. Record the UUID from the approved production cluster before installing the
service. A mismatch fails before exporting data. Start the service once and confirm it created
a complete off-host catalog file. Enable the timer only after this check.
Restore from an isolated cluster using [the catalog recovery guide](database-recovery.md)
and confirm catalog, details and portable download. Record actual restoration
time and set `SHOP_LAST_VERIFIED_BACKUP` to the verified filename to enable
retention while preserving that file. No account data is expected in this
initial profile. Never use the catalog-only backup to claim account recovery.

For full-server recovery, provision another authorized VPS and repeat the
pinned installation and secret bootstrap. Restore the verified catalog into
the fresh isolated DB, validate privately, then approve DNS cutover and
issue the public certificate. Keep the prior host's storage until the
operator accepts the restored data. For teardown, revoke service credentials,
remove the DNS records after approval, securely retire storage on the
chosen retention schedule and cancel provider resources only after confirming
they are dedicated to this deployment.

## Private alerts and rehearsal

Run Prometheus, Alertmanager, node exporter and blackbox exporter bound to
loopback. Use the [blackbox configuration](../deploy/public-vps/blackbox.yml)
to check HTTPS with certificate validation enabled. Install the [Prometheus template](../deploy/public-vps/prometheus.yml),
replace `SHOP_DOMAIN` with the approved hostname, and install the
[API alerts](../deploy/public-vps/shop-app-alerts.yml) and
[VPS alerts](../deploy/public-vps/shop-vps-alerts.yml) alongside it.
The public probe and API telemetry detect availability in this single-replica
profile without a Kubernetes state-metrics dependency.
After the host and provider firewalls are in force, install the Ubuntu
packages `prometheus`, `prometheus-alertmanager`, `prometheus-node-exporter`,
and `prometheus-blackbox-exporter`. Stop their units while installing the
private configuration. Place the rendered Prometheus config, its two rule
files, the Alertmanager config and the blackbox config under
`/etc/prometheus`. Set `ARGS` in the matching `/etc/default` files:

| File | ARGS |
| --- | --- |
| `prometheus` | `--config.file=/etc/prometheus/prometheus.yml --storage.tsdb.path=/var/lib/prometheus/metrics2 --storage.tsdb.retention.time=7d --storage.tsdb.retention.size=1GB --web.listen-address=127.0.0.1:9090` |
| `prometheus-alertmanager` | `--config.file=/etc/prometheus/alertmanager.yml --storage.path=/var/lib/prometheus/alertmanager --web.listen-address=127.0.0.1:9093 --cluster.listen-address=` |
| `prometheus-node-exporter` | `--web.listen-address=127.0.0.1:9100 --collector.textfile.directory=/var/lib/prometheus/node-exporter` |
| `prometheus-blackbox-exporter` | `--config.file=/etc/prometheus/blackbox.yml --web.listen-address=127.0.0.1:9115` |

Keep the package service accounts and ensure their storage is writable and
configuration readable. Confirm the unit options using `systemctl cat` and
validate the configs with `promtool check config` and `amtool check-config`.
Set `SystemMaxUse=256M` in a `[Journal]` drop-in.
Create the system user and group `shop-monitor`. Install
[shop-metrics-forward.service](../deploy/public-vps/shop-metrics-forward.service)
in `/etc/systemd/system`. Set `SHOP_MONITOR_KUBECONFIG` to the metrics identity
kubeconfig and `SHOP_MONITOR_CONTEXT` to its context name in
`/etc/moodle-shop/monitor.env`. Keep the privately readable kubeconfig, key
and CA outside home directories so the unit can access them under its service
account. Reload the systemd units and enable and start `shop-metrics-forward`.
Verify the forward with `curl --fail http://127.0.0.1:39090/metrics`.
Both services use
`/usr/local/bin/k3s` from the pinned installation.
Keep the operator webhook in `/etc/moodle-shop/alerts-webhook-url`,
readable only by Alertmanager, and load the supplied
[Alertmanager configuration](../deploy/public-vps/alertmanager.yml).
Check the config and webhook file readability as the service user shown by
`systemctl show -p User --value prometheus-alertmanager`.
Enable and start the four monitor units with `systemctl enable --now`.
Verify the Prometheus `up{job="api"}` signal before testing notifications.
Verify ports 9090, 9093, 9100, 9115 and 39090 are bound only to loopback
using `ss -lntup`. Alertmanager clustering is disabled on this single host.
Access metrics through an authenticated SSH tunnel only. Configure a second
reachability probe outside the VPS's failure domain with the same operator
destination to catch total host loss.

Use the following checklist first on owned disposable infrastructure and
then for the approved release. Record evidence and timestamps for each item.

1. Install fresh and verify public HTTP redirects to publicly trusted HTTPS.
   Verify the configured issuer and certificate renewal with an ACME staging
   rehearsal. Check public catalog, details, download and extension import
   with the supported deployed shop origin and a synthetic Moodle host.
   Build the extension with `VITE_SHOP_URL=https://$SHOP_DOMAIN/` using the
   [repository build instructions](../README.md). Load the build in Chromium,
   verify that the popup opens the public shop, then import the downloaded
   JSON from the captured Moodle tab. Check application, reload and scope.
2. Confirm account APIs, SQL, admin and metrics are unreachable externally.
   Verify SSH is key-only and restricted to the management path.
3. Restart the host and verify the database still serves the known fixture,
   Caddy recovers, and timers and monitoring resume. Exercise a failed
   image update on the disposable host and restore the preceding digest pair.
4. Trigger an unreachable endpoint, disk/resource-pressure alert and a failed
   backup using synthetic conditions on the disposable host. Verify fired
   and resolved messages reach the approved destination. Complete an
   isolated off-host restore before recording the release.
