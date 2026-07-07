#!/bin/bash
# migrate-datashim-to-itxom.sh
# Usage: ./migrate-datashim-to-itxom.sh <namespace> <dataset-name> [accessMode]
# Prerequisite: workload pods using the dataset are scaled down (step 3).

set -euo pipefail
NS=$1
NAME=$2
ACCESS_MODE=${3:-ReadOnlyMany}   # check the original dataset — Datashim datasets may be RW

kubectl get datasets.datashim.io -n "$NS" "$NAME" -o yaml > "/tmp/datashim-$NS-$NAME.yaml"

kubectl delete datasets.datashim.io -n "$NS" "$NAME"
kubectl wait --for=delete datasets.datashim.io -n "$NS" "$NAME" --timeout=120s
kubectl wait --for=delete pvc -n "$NS" "$NAME" --timeout=120s

# Datashim schema → itxom schema (hyphenated keys must be quoted in yq).
# Use yq -r so generated YAML is plain strings, not quoted YAML scalars nested inside YAML.
cat <<EOF | kubectl apply -f -
apiVersion: itxom.com/v1alpha1
kind: Dataset
metadata:
  name: $NAME
  namespace: $NS
spec:
  bucket: $(yq -r '.spec.local.bucket' "/tmp/datashim-$NS-$NAME.yaml")
  prefix: $(yq -r '.spec.local.prefix // ""' "/tmp/datashim-$NS-$NAME.yaml")
  endpoint: $(yq -r '.spec.local.endpoint' "/tmp/datashim-$NS-$NAME.yaml")
  region: $(yq -r '.spec.local.region // ""' "/tmp/datashim-$NS-$NAME.yaml")
  credentialsSecret: $(yq -r '.spec.local["secret-name"]' "/tmp/datashim-$NS-$NAME.yaml")
  accessMode: $ACCESS_MODE
  storageClassName: k8s-csi-s3
EOF

echo "Migrated $NS/$NAME. Verify the PVC is Bound, then scale workload pods back up."
echo "Rollback: kubectl delete datasets.itxom.com -n $NS $NAME && kubectl apply -f /tmp/datashim-$NS-$NAME.yaml"