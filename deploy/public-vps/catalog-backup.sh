#!/usr/bin/env bash
set -euo pipefail
umask 077

: "${SHOP_BACKUP_MOUNT:?Set the off-host backup mountpoint}"
: "${SHOP_BACKUP_SOURCE_DSN:?Set the TLS-verified catalog reader DSN}"
: "${SHOP_BACKUP_EXPECTED_CLUSTER_ID:?Set the approved CockroachDB source UUID}"
: "${SHOP_BACKUP_CONTEXT:?Set the private Kubernetes context}"
: "${SHOP_BACKUP_KUBECONFIG:?Set the restricted port-forward kubeconfig}"
: "${SHOP_BACKUP_RETENTION_DAYS:=14}"
: "${SHOP_LAST_VERIFIED_BACKUP:=}"

if [[ ! $SHOP_BACKUP_MOUNT =~ ^/[^/].* || ! $SHOP_BACKUP_RETENTION_DAYS =~ ^[1-9][0-9]{0,2}$ ]]; then
  printf '%s\n' 'Invalid backup mount or retention.' >&2
  exit 2
fi
if [[ -n $SHOP_LAST_VERIFIED_BACKUP && ! $SHOP_LAST_VERIFIED_BACKUP =~ ^catalog-[0-9]{8}T[0-9]{9}Z\.json$ ]]; then
  printf '%s\n' 'Invalid verified-backup filename.' >&2
  exit 2
fi
mountpoint -q -- "$SHOP_BACKUP_MOUNT"
case "$(findmnt -rn -o FSTYPE --mountpoint "$SHOP_BACKUP_MOUNT")" in
  nfs|nfs4|cifs|fuse.sshfs) ;;
  *) printf '%s\n' 'The configured mount must be an off-host filesystem.' >&2; exit 2 ;;
esac
backup_dir="$SHOP_BACKUP_MOUNT/catalog"
mkdir -p -- "$backup_dir"
metric_dir=/var/lib/prometheus/node-exporter
metric="$metric_dir/shop-backup.prom"

forward_pid=
forward_log=
metric_tmp=
cleanup() {
  result=$?
  if [[ -n $forward_pid ]]; then
    kill "$forward_pid" 2>/dev/null || true
    wait "$forward_pid" 2>/dev/null || true
  fi
  if [[ -n $forward_log ]]; then rm -f -- "$forward_log"; fi
  if [[ -n $metric_tmp ]]; then rm -f -- "$metric_tmp"; fi
  exit "$result"
}
trap cleanup EXIT

forward_log=$(mktemp)
/usr/local/bin/k3s kubectl --kubeconfig "$SHOP_BACKUP_KUBECONFIG" --context "$SHOP_BACKUP_CONTEXT" \
  -n moodle-shop-production port-forward --address 127.0.0.1 pod/db-0 32658:26257 > "$forward_log" 2>&1 &
forward_pid=$!
forward_ready=false
for attempt in {1..20}; do
  if ! kill -0 "$forward_pid"; then
    printf '%s\n' 'The requested backup SQL forward failed to start.' >&2
    exit 1
  fi
  if grep -Fq 'Forwarding from 127.0.0.1:32658 -> 26257' "$forward_log"; then
    forward_ready=true
    break
  fi
  sleep 1
done
if [[ $forward_ready != true ]]; then
  printf '%s\n' 'The requested backup SQL forward did not become ready.' >&2
  exit 1
fi
stamp=$(date -u +%Y%m%dT%H%M%S%3NZ)
artifact="$backup_dir/catalog-$stamp.json"
/usr/local/bin/shop-catalog-recovery backup --timeout 2m --source-cluster-id "$SHOP_BACKUP_EXPECTED_CLUSTER_ID" --file "$artifact"
# Verify the new file exists off-host before cleaning older snapshots.
test -s "$artifact"
if [[ -n $SHOP_LAST_VERIFIED_BACKUP ]]; then
  test -s "$backup_dir/$SHOP_LAST_VERIFIED_BACKUP"
  find "$backup_dir" -xdev -maxdepth 1 -type f -regextype posix-extended \
    -regex '.*/catalog-[0-9]{8}T[0-9]{9}Z\.json' \
    ! -name "$SHOP_LAST_VERIFIED_BACKUP" -mtime "+$SHOP_BACKUP_RETENTION_DAYS" -delete
fi
metric_tmp=$(mktemp "$metric_dir/.shop-backup.XXXXXX")
printf 'shop_backup_last_success_timestamp_seconds %s\n' "$(date +%s)" > "$metric_tmp"
chmod 0644 "$metric_tmp"
mv -f -- "$metric_tmp" "$metric"
metric_tmp=
