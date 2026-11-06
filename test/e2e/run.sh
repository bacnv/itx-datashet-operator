#!/bin/bash
# E2E gate for itxom-dataset-operator: T6 (mount), T7 (reconnect), T8 (multi-pod RWM), T9 (RO + no handle collision).
# Usage: test/e2e/run.sh [--keep]  (--keep leaves the kind cluster running)
# Creates its own uniquely named kind cluster (override: E2E_CLUSTER) with a
# private kubeconfig; tests: test/e2e/run_test.sh (mocked, no cluster).
set -euo pipefail

NS=e2e
KEEP="${1:-}"

# t9_ro_verdict <exec-rc> <output>: the RO probe must have run (exec rc 0, not
# a timeout/transport error), see /data mounted ro, and fail the write with
# EROFS. Anything else is a test failure, not an RO success.
t9_ro_verdict() {
  [ "$1" = 0 ] || { echo "T9 FAIL: RO probe did not run (rc=$1): $2"; return 1; }
  grep -qE '^mount-opts=ro(,|$)' <<<"$2" || { echo "T9 FAIL: /data not mounted ro: $2"; return 1; }
  grep -q '^write-rc=0$' <<<"$2" && { echo "T9 FAIL: write succeeded on ReadOnlyMany Dataset"; return 1; }
  grep -q 'Read-only file system' <<<"$2" || { echo "T9 FAIL: write failed for another reason: $2"; return 1; }
}
[ -z "${E2E_LIB_ONLY:-}" ] || return 0
cd "$(dirname "$0")/../.."

# Run-owned cluster + private kubeconfig: never reuse or delete a cluster this
# run did not create, never touch the user's kubeconfig/current-context.
CLUSTER=${E2E_CLUSTER:-itxom-e2e-$(date +%s)-$$}
WORK=$(mktemp -d)
export KUBECONFIG="$WORK/kubeconfig"
CREATED=""
cleanup() {
  if [ -z "$CREATED" ]; then rm -rf "$WORK"; return; fi
  if [ "$KEEP" = "--keep" ]; then
    echo "Kept cluster $CLUSTER. Use: export KUBECONFIG=$KUBECONFIG"
    echo "Delete: kind delete cluster --name $CLUSTER && rm -rf $WORK"
    return
  fi
  timeout 300 kind delete cluster --name "$CLUSTER" || true
  rm -rf "$WORK"
}
trap cleanup EXIT

if kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  echo "ERROR: kind cluster $CLUSTER already exists; refusing to reuse or delete it" >&2
  exit 1
fi
timeout 600 kind create cluster --wait 180s --name "$CLUSTER" --image kindest/node:v1.29.4
CREATED=1

# --- S3 backend ---
# ponytail: versitygw (posix backend) instead of MinIO — minio/minio and
# minio/mc are no longer pullable anonymously. Data lives on a PVC so it
# survives the scale 0->1 outage in T7.
S3_IMAGE=versity/versitygw:v1.0.13
CLI_IMAGE=amazon/aws-cli:2.22.35
BUSYBOX=busybox:1.36.1
kubectl create ns s3
cat <<EOF | kubectl apply -f -
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: s3-data, namespace: s3}
spec:
  accessModes: [ReadWriteOnce]
  resources: {requests: {storage: 1Gi}}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: s3, namespace: s3}
spec:
  selector: {matchLabels: {app: s3}}
  template:
    metadata: {labels: {app: s3}}
    spec:
      containers:
        - name: gw
          image: $S3_IMAGE
          args: [--port, ":9000", --access, admin, --secret, adminsecret, posix, /data]
          ports: [{containerPort: 9000}]
          volumeMounts: [{name: data, mountPath: /data}]
      volumes:
        - name: data
          persistentVolumeClaim: {claimName: s3-data}
EOF
kubectl -n s3 expose deployment s3 --port 9000
kubectl -n s3 rollout status deployment/s3 --timeout=180s
# GeeseFS runs on the node via systemd (host network, no cluster DNS): use the
# Service ClusterIP, which kube-proxy routes on the node and survives scale 0->1.
S3_URL="http://$(kubectl -n s3 get svc s3 -o jsonpath='{.spec.clusterIP}'):9000"
s3cli() { # $1 = shell snippet; $AWS is the aws CLI pointed at the gateway
  timeout 300 kubectl -n s3 run "cli-$RANDOM" --rm -i --restart=Never --pod-running-timeout=180s --image="$CLI_IMAGE" \
    --env=AWS_ACCESS_KEY_ID=admin --env=AWS_SECRET_ACCESS_KEY=adminsecret --env=AWS_DEFAULT_REGION=us-east-1 \
    --command -- /bin/sh -c "AWS='aws --endpoint-url $S3_URL'; $1"
}
s3cli '$AWS s3 mb s3://ml-data && echo hello-itxom | $AWS s3 cp - s3://ml-data/t/hello.txt'

# --- Operator + CSI driver (both built from source, loaded into kind) ---
timeout 1200 docker build --target operator -t itxom-dataset-operator:e2e .
timeout 1200 docker build --target csi      -t itxom-csi-s3:e2e .
timeout 300 kind load docker-image itxom-dataset-operator:e2e --name "$CLUSTER"
timeout 300 kind load docker-image itxom-csi-s3:e2e --name "$CLUSTER"
helm install --wait --timeout 300s op charts/itxom-dataset-operator -n csi-s3 --create-namespace \
  --set global.baseRepo=docker.io/library \
  --set dataset-operator-chart.datasetoperator.image=itxom-dataset-operator \
  --set dataset-operator-chart.datasetoperator.tag=e2e \
  --set csi-s3-chart.csis3.image=itxom-csi-s3 \
  --set csi-s3-chart.csis3.tag=e2e
kubectl -n csi-s3 rollout status deployment/itxom-dataset-operator --timeout=180s

# --- Dataset ---
kubectl create ns "$NS"
kubectl -n "$NS" create secret generic s3-creds \
  --from-literal=accessKeyID=admin --from-literal=secretAccessKey=adminsecret
cat <<EOF | kubectl apply -f -
apiVersion: itxom.com/v1alpha1
kind: Dataset
metadata: {name: e2e-data, namespace: $NS}
spec:
  bucket: ml-data
  prefix: "t/"
  endpoint: "$S3_URL"
  credentialsSecret: s3-creds
  accessMode: ReadWriteMany
EOF
kubectl -n "$NS" wait dataset/e2e-data --for=jsonpath='{.status.phase}'=Ready --timeout=180s

reader() { # $1 = pod name, [$2 = namespace]
cat <<EOF
apiVersion: v1
kind: Pod
metadata: {name: $1, namespace: ${2:-$NS}}
spec:
  containers:
    - name: r
      image: $BUSYBOX
      command: ["sh", "-c", "sleep 3600"]
      volumeMounts: [{name: data, mountPath: /data}]
  volumes:
    - name: data
      persistentVolumeClaim: {claimName: e2e-data}
EOF
}

# --- T6: real mount, read the file ---
reader reader-1 | kubectl apply -f -
kubectl -n "$NS" wait pod/reader-1 --for=condition=Ready --timeout=180s
timeout 60 kubectl -n "$NS" exec reader-1 -- cat /data/hello.txt | grep -q hello-itxom
echo "T6 PASS: pod read file from S3 mount"

# --- T7: reconnect (the go/no-go gate) ---
UID_BEFORE=$(kubectl -n "$NS" get pod reader-1 -o jsonpath='{.metadata.uid}')
kubectl -n s3 scale deployment s3 --replicas=0
kubectl -n s3 wait pod -l app=s3 --for=delete --timeout=120s
if timeout 30 kubectl -n "$NS" exec reader-1 -- cat /data/hello.txt >/dev/null 2>&1; then
  echo "T7 note: read served from GeeseFS cache while backend down (acceptable)"
else
  echo "T7 note: I/O error while backend down (expected)"
fi
kubectl -n s3 scale deployment s3 --replicas=1
kubectl -n s3 rollout status deployment/s3 --timeout=180s
# A NEW object, never cached by GeeseFS, proves the same mount reconnected.
# Bound exec from the host only: busybox `timeout` inside the container kills
# the container's PID 1 (observed: restartCount 0->1).
MARK="after-$(date +%s)"
s3cli "echo $MARK | \$AWS s3 cp - s3://ml-data/t/$MARK.txt"
ok=""
for _ in $(seq 1 24); do # <= ~2 min
  if timeout 30 kubectl -n "$NS" exec reader-1 -- cat "/data/$MARK.txt" 2>/dev/null | grep -qx "$MARK"; then ok=1; break; fi
  sleep 5
done
[ -n "$ok" ] || { echo "T7 FAIL: new object not visible through existing mount"; exit 1; }
[ "$(kubectl -n "$NS" get pod reader-1 -o jsonpath='{.metadata.uid}')" = "$UID_BEFORE" ] || { echo "T7 FAIL: pod replaced"; exit 1; }
RESTARTS=$(kubectl -n "$NS" get pod reader-1 -o jsonpath='{.status.containerStatuses[0].restartCount}')
[ "$RESTARTS" = 0 ] || { echo "T7 FAIL: container restarted ($RESTARTS)"; kubectl -n "$NS" describe pod reader-1 | tail -30; exit 1; }
echo "T7 PASS: same mount (same pod UID, 0 restarts) reads a new object after backend outage"

# --- T8: multi-pod RWM ---
reader reader-2 | kubectl apply -f -
kubectl -n "$NS" wait pod/reader-2 --for=condition=Ready --timeout=180s
timeout 60 kubectl -n "$NS" exec reader-2 -- cat /data/hello.txt | grep -q hello-itxom
echo "T8 PASS: second pod reads the same RWM Dataset"

# --- T9: ReadOnlyMany Dataset, same bucket/prefix, other namespace ---
# Must not share e2e-data's volumeHandle/staging and must mount read-only.
kubectl create ns e2e-ro
kubectl -n e2e-ro create secret generic s3-creds \
  --from-literal=accessKeyID=admin --from-literal=secretAccessKey=adminsecret
cat <<EOF | kubectl apply -f -
apiVersion: itxom.com/v1alpha1
kind: Dataset
metadata: {name: e2e-data, namespace: e2e-ro}
spec:
  bucket: ml-data
  prefix: "t/"
  endpoint: "$S3_URL"
  credentialsSecret: s3-creds
EOF
kubectl -n e2e-ro wait dataset/e2e-data --for=jsonpath='{.status.phase}'=Ready --timeout=180s
reader ro-reader e2e-ro | kubectl apply -f -
kubectl -n e2e-ro wait pod/ro-reader --for=condition=Ready --timeout=180s
timeout 60 kubectl -n e2e-ro exec ro-reader -- cat /data/hello.txt | grep -q hello-itxom
rc=0
out=$(timeout 60 kubectl -n e2e-ro exec ro-reader -- env LC_ALL=C sh -c \
  'echo "mount-opts=$(awk "\$2==\"/data\" {o=\$4} END {print o}" /proc/mounts)"
   echo x > /data/ro-probe.txt; echo "write-rc=$?"' 2>&1) || rc=$?
t9_ro_verdict "$rc" "$out" || exit 1
timeout 60 kubectl -n "$NS" exec reader-1 -- sh -c 'echo rw > /data/rw-probe.txt && cat /data/rw-probe.txt' | grep -qx rw \
  || { echo "T9 FAIL: RW Dataset lost write access"; exit 1; }
echo "T9 PASS: ROX Dataset on same bucket/prefix mounts read-only; RW Dataset still writable"

echo "ALL E2E PASSED"