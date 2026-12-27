#!/usr/bin/env bash
set -euo pipefail

mode=${1:-}
context=${2:-}
api=${3:-}
web=${4:-}
if [[ $# != 4 || ( $mode != render && $mode != check && $mode != apply ) || -z $context ]]; then
  printf '%s\n' 'Usage: release.sh <render|check|apply> <kubectl-context> <API image@sha256> <web image@sha256>' >&2
  exit 2
fi
digest_ref='^[a-z0-9.-]+(/[a-z0-9_.-]+)+@sha256:[a-f0-9]{64}$'
if [[ ! $api =~ $digest_ref || ! $web =~ $digest_ref ]]; then
  printf '%s\n' 'Release images must be registry references pinned to sha256 digests.' >&2
  exit 2
fi

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
rendered=$(mktemp)
trap 'rm -f -- "$rendered"' EXIT
kubectl kustomize "$root/deploy/kubernetes/overlays/public-vps" |
  awk -v api="$api" -v web="$web" '
    $1 == "image:" && $2 == "moodle-shop-api:production" { sub(/moodle-shop-api:production$/,api); apiCount++ }
    $1 == "image:" && $2 == "moodle-shop-web:production" { sub(/moodle-shop-web:production$/,web); webCount++ }
    { print }
    END { if (apiCount != 1 || webCount != 1) exit 1 }
  ' > "$rendered"

case "$mode" in
  render) cat "$rendered" ;;
  check) kubectl --context "$context" apply --dry-run=server -f "$rendered" ;;
  apply)
    kubectl --context "$context" apply --dry-run=server -f "$rendered"
    kubectl --context "$context" apply -f "$rendered"
    ;;
esac
