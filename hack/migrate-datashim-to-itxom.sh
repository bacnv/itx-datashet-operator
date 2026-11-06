#!/bin/bash
# migrate-datashim-to-itxom.sh
# Usage: ./migrate-datashim-to-itxom.sh <namespace> <dataset-name> [accessMode]
# Prerequisite: workload pods using the dataset are scaled down (step 3).
# Nothing is deleted until the backup is written and the new Dataset has
# passed offline validation (same rules as the controller), credential and
# StorageClass checks, and a server-side dry-run.
# Not covered (residual): endpoint reachability / credential validity (no
# network calls by design) and the rollback path, which has not been exercised
# against a real Datashim install — keep the printed backup.

set -euo pipefail
die() { echo "ERROR: $*" >&2; exit 1; }

[ $# -ge 2 ] || die "usage: $0 <namespace> <dataset-name> [accessMode]"
NS=$1
NAME=$2
ACCESS_MODE=${3:-ReadOnlyMany}   # check the original dataset — Datashim datasets may be RW
STORAGE_CLASS=${STORAGE_CLASS:-k8s-csi-s3}
case "$ACCESS_MODE" in ReadOnlyMany|ReadWriteMany) ;; *) die "accessMode must be ReadOnlyMany or ReadWriteMany";; esac

# --- Preflight (read-only) ---
for bin in kubectl jq python3; do command -v "$bin" >/dev/null || die "$bin not found in PATH"; done
kubectl get crd datasets.itxom.com >/dev/null || die "itxom Dataset CRD not installed"

OLD=$(kubectl get datasets.datashim.io -n "$NS" "$NAME" -o json) || die "cannot read datashim Dataset $NS/$NAME"

# Serialize with jq (proper JSON escaping: prefixes like "prod/" or "a: b" stay strings).
# Offline checks follow api/v1alpha1/validate.go (ValidateSpec) so a spec the
# controller would mark Failed is caught BEFORE anything is deleted. Keep in sync.
NEW=$(jq -e --arg mode "$ACCESS_MODE" --arg sc "$STORAGE_CLASS" '
  .spec.local as $l
  | if ($l.bucket // "") == "" or ($l.endpoint // "") == "" or ($l["secret-name"] // "") == ""
    then error("spec.local.bucket/endpoint/secret-name required") else . end
  | if ($l.bucket | test("^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$")) | not
    then error("bucket \($l.bucket) violates S3 bucket naming rules") else . end
  | {apiVersion: "itxom.com/v1alpha1", kind: "Dataset",
     metadata: {name: .metadata.name, namespace: .metadata.namespace},
     spec: ({bucket: $l.bucket, endpoint: $l.endpoint, credentialsSecret: $l["secret-name"],
             prefix: ($l.prefix // ""), region: ($l.region // ""),
             accessMode: $mode, storageClassName: $sc}
            | with_entries(select(.value != "")))}' <<<"$OLD") \
  || die "cannot convert $NS/$NAME (invalid or unsupported datashim spec, see jq error above)"

# Endpoint: parsed with Python's urllib (no network). Accepts a conservative
# subset of what the controller's Go url.Parse accepts: http/https, host =
# DNS name | IPv4 | [IPv6], optional port 0-65535, printable-ASCII path/query
# with valid %XX escapes, no userinfo. Anything else fails closed.
ENDPOINT=$(jq -r .spec.endpoint <<<"$NEW")
python3 -I - "$ENDPOINT" <<'PY' || die "endpoint $ENDPOINT is not a valid http(s) URL"
import ipaddress, re, sys
from urllib.parse import urlsplit

def valid(e):
    if not re.fullmatch(r"[!-~]+", e):             # printable ASCII: no space/control/non-ASCII
        return False
    if re.search(r"%(?![0-9A-Fa-f]{2})", e):       # every % must start a valid escape
        return False
    u = urlsplit(e)
    if u.scheme not in ("http", "https") or not u.netloc or "@" in u.netloc:
        return False
    u.port                                         # ValueError on non-numeric/out-of-range port
    if u.netloc.startswith("["):
        if not re.fullmatch(r"\[[0-9A-Fa-f:.]+\](:\d*)?", u.netloc):
            return False
        ipaddress.IPv6Address(u.hostname)          # ValueError if not IPv6
        return True
    host = u.netloc.rsplit(":", 1)[0]
    label = r"[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?"
    return len(host) <= 253 and re.fullmatch(rf"{label}(\.{label})*\.?", host) is not None

try:
    sys.exit(0 if valid(sys.argv[1]) else 1)
except ValueError:
    sys.exit(1)
PY

# Same check as the controller: both keys present and non-empty.
SECRET=$(jq -r .spec.credentialsSecret <<<"$NEW")
kubectl get secret -n "$NS" "$SECRET" -o json \
  | jq -e '(.data.accessKeyID // "") != "" and (.data.secretAccessKey // "") != ""' >/dev/null \
  || die "secret $NS/$SECRET missing or lacks non-empty accessKeyID/secretAccessKey"
kubectl get storageclass "$STORAGE_CLASS" -o json | jq -e '.provisioner == "ru.yandex.s3.csi"' >/dev/null \
  || die "StorageClass $STORAGE_CLASS missing or not provisioned by ru.yandex.s3.csi"
# Schema/CEL only — the controller does not run in a dry-run.
kubectl apply --dry-run=server -f - <<<"$NEW" >/dev/null || die "new Dataset rejected by API server (dry-run)"

# Refuse while pods still mount the PVC (deleting it would hang on pvc-protection).
USERS=$(kubectl get pods -n "$NS" -o json | jq -r --arg c "$NAME" \
  '.items[] | select(.status.phase != "Succeeded" and .status.phase != "Failed")
   | select(any(.spec.volumes[]?; .persistentVolumeClaim.claimName == $c)) | .metadata.name')
[ -z "$USERS" ] || die "PVC $NAME still used by pods: $(echo $USERS) — scale them down first"

# Backup without overwriting anything (fails if file exists).
BACKUP_DIR=${BACKUP_DIR:-/tmp}
BACKUP="$BACKUP_DIR/datashim-$NS-$NAME-$(date +%Y%m%d%H%M%S).json"
( set -o noclobber; jq 'del(.metadata.resourceVersion, .metadata.uid, .metadata.creationTimestamp,
    .metadata.generation, .metadata.managedFields, .metadata.finalizers, .status)' <<<"$OLD" > "$BACKUP" ) \
  || die "cannot write backup $BACKUP"
echo "Backup: $BACKUP"

# --- Destructive part ---
kubectl delete datasets.datashim.io -n "$NS" "$NAME"
kubectl wait --for=delete datasets.datashim.io -n "$NS" "$NAME" --timeout=120s
kubectl wait --for=delete pvc -n "$NS" "$NAME" --timeout=120s
kubectl apply -f - <<<"$NEW"

echo "Migrated $NS/$NAME. Verify the PVC is Bound, then scale workload pods back up."
echo "Rollback: kubectl delete datasets.itxom.com -n $NS $NAME && kubectl apply -f $BACKUP"
