#!/usr/bin/env bash
set -euo pipefail
dir=/var/lib/prometheus/node-exporter
tmp=$(mktemp "$dir/.shop-backup-failure.XXXXXX")
trap 'rm -f -- "$tmp"' EXIT
printf 'shop_backup_last_failure_timestamp_seconds %s\n' "$(date +%s)" > "$tmp"
chmod 0644 "$tmp"
mv -f -- "$tmp" "$dir/shop-backup-failed.prom"
