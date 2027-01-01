# Catalog backup and restore

The catalog recovery command exports the ID and portable theme fields for each row in `mydb.public.themes`,
the shop schema created by [migration 001](../apps/backend/migrations/001.sql).
It uses a serializable, read-only SQL transaction and records its timestamp.
The artifact keeps IDs as decimal strings and retains metadata and JSONB rules.
A restore inserts the rows in a single serializable transaction into the existing
schema. Apply the migration on a fresh CockroachDB cluster before restoring.
The internal publication revision is regenerated on restore. Account data is outside this backup and restore workflow. See [account retention](accounts.md).
Later schema changes must update this workflow and its format if they change the
data that needs recovery.

The tool checks for CockroachDB v25.4.17, the deployment's pinned release. It uses
ordinary SQL through the existing PostgreSQL driver. The recovery smoke exercises
it on the pinned single-node development image with no license key configured.
The export covers application rows. Database users, grants, cluster settings,
and other database objects must be provisioned separately. Review the
[CockroachDB licensing FAQ](https://www.cockroachlabs.com/docs/stable/licensing-faqs)
for the terms of a self-hosted deployment.

## Create and retain a backup

Use Go 1.26.4 and a private, pre-created directory on operator-controlled
storage outside the database pod and PVC. The filesystem must support hard
links within the directory. Use restrictive directory permissions or Windows
ACLs and encrypted storage. The backup contains raw catalog data. Keep it
out of the worktree and CI artifact uploads. Keep a second copy in a different
failure domain if the first copy shares the database host.

In PowerShell, using the local development profile, forward the source SQL
service from its explicit context in a separate terminal:

```powershell
kubectl --context kind-moodle-shop-local -n moodle-shop-local port-forward --address=127.0.0.1 service/db 26257:26257
```

Pass `--kubeconfig` if the kind context lives in the script's private kubeconfig.
The example's insecure DSN is for the local deployment. Supply the connection
through an environment variable or an operator-managed secret and use verified
TLS with authenticated connections on secure deployments.

```powershell
$backupDir = 'D:\cache\shop-backups'
$stamp = [DateTime]::UtcNow.ToString('yyyyMMddTHHmmssfffZ')
$artifact = Join-Path $backupDir "catalog-$stamp.json"
$env:SHOP_BACKUP_SOURCE_DSN = 'postgresql://root@127.0.0.1:26257/mydb?sslmode=disable&connect_timeout=5'
go -C apps/backend run ./cmd/catalog-recovery backup --file $artifact --timeout 2m
```

The CLI exits nonzero on failure and refuses to replace an existing filename.
It publishes a complete file containing the snapshot, source cluster ID,
version, and checksum. The checksum detects accidental damage. Protect
the storage and its access controls against modification. The file limit is
32 MiB. The SQL deadline defaults to two minutes and can be set up to ten
minutes. Record the emitted `snapshot` as the recoverable point and alert when
the scheduled backup fails or the most recent successful snapshot is too old.

Run daily as a starting point and select a retention window based on recovery
needs. Keep the latest successfully restored artifact even if older than that
window. After a successful backup and verification, review the candidates in
the dedicated directory. Set the directory, window and verified filename for
the deployment. The following example previews deletion and leaves files from
other workflows outside the selection.

```powershell
$retentionDays = 14
$lastVerified = 'catalog-YYYYMMDDTHHMMSSmmmZ.json'
$cutoff = [DateTime]::UtcNow.AddDays(-$retentionDays)
Get-ChildItem -LiteralPath $backupDir -File |
    Where-Object {
        $_.Name -cmatch '^catalog-\d{8}T\d{9}Z\.json$' -and
        $_.Name -ne $lastVerified -and $_.LastWriteTimeUtc -lt $cutoff
    } |
    ForEach-Object { Remove-Item -LiteralPath $_.FullName -WhatIf }
```

Remove `-WhatIf` after confirming the candidates. Apply the same retention
policy to additional copies. A live backup may have a temporary
`.catalog-backup-*` file in the same directory. Remove orphan temporary files
only after confirming no backup writer is running.

## Restore and check the API

1. Provision an isolated disposable namespace with a new CockroachDB
   StatefulSet and volume claim from the local deployment manifests, pinned
   to v25.4.17. Wait for the bootstrap Job to complete. Keep catalog writes
   disabled while restoring and validating. The [automated drill](#automated-drill)
   provisions this target using the repo manifests.
2. With the target's explicit kubeconfig, context, and namespace, read its
   cluster UUID and open a separate SQL forward. Use the UUID returned by
   the target pod and the port belonging to that same target.

   ```powershell
   kubectl --context $targetContext -n $targetNamespace exec db-0 -- /cockroach/cockroach sql --insecure -e 'SELECT crdb_internal.cluster_id();'
   kubectl --context $targetContext -n $targetNamespace port-forward --address=127.0.0.1 service/db 26258:26257
   ```

3. In another terminal, set `$targetId` to that UUID and `$artifact` to the
   selected backup's path. Run the restore from the repository root.

   ```powershell
   $env:SHOP_BACKUP_TARGET_DSN = 'postgresql://root@127.0.0.1:26258/mydb?sslmode=disable&connect_timeout=5'
   go -C apps/backend run ./cmd/catalog-recovery restore --file $artifact --target-cluster-id $targetId --timeout 2m
   ```

   A missing, malformed, or checksum-mismatching file fails before connecting.
   Restore requires a cluster UUID that matches the connected target and differs
   from the source UUID. It refuses to write if the target already has catalog
   rows. If the connection drops during commit, check the target via the API
   before deciding whether to retry.
4. Forward the target backend and compare the theme count, IDs and metadata
   with the expected catalog across all pages. Download a known theme via
   `GET /api/themes/{id}/download` and compare the portable rules and metadata.
   Record the time from the start of provisioning through a successful download,
   as well as the CLI's shorter restore duration.
5. Close the forwards and clear the DSN environment variables. After the drill,
   delete only the disposable namespace or kind cluster created for recovery.
   Archive the verified artifact in the designated backup directory.

## Automated drill

From the repository root, using the [local Kubernetes prerequisites](local-kubernetes.md)
and Go 1.26.4, run:

```sh
node tools/kubernetes/local.mjs recovery-smoke
```

Set `KUBE_CACHE_DIR` to keep cluster state, logs and synthetic backups on a
specific drive. Each drill generates its own kind cluster name and uses two
separate claims.
It confirms the target is empty after missing/corrupt backup and wrong-target
checks, then compares both restored API summaries and contract downloads. It
also verifies the source rows still match the original dataset and a second
restore into the populated target fails. The output includes the snapshot and
both recovery timings. Cleanup removes the drill's cluster and state directory.
CI runs the recovery drill sequentially with the short Kubernetes smoke and
uploads no recovery artifacts.
