#!/bin/bash
# E2E gate for itxom-dataset-operator: T6 (mount), T7 (reconnect), T8 (multi-pod RWM).
# Usage: test/e2e/run.sh [--keep]  (--keep leaves the kind cluster running)
set -euo pipefail
cd "$(dirname "$0")/../.."

CLUSTER=itxom-e2e
NS=e2e
KEEP="${1:-}"
cleanup() { [ "$KEEP" = "--keep" ] || kind delete cluster --name "$CLUSTER"; }
trap cleanup EXIT

kind create cluster --name "$CLUSTER" --image kindest/node:v1.29.4

# --- MinIO ---
kubectl create ns minio
kubectl -n minio create deployment minio --image=minio/minio:latest \
  -- /bin/sh -c 'minio server /data --address :9000'
kubectl -n minio set env deployment/minio MINIO_ROOT_USER=minioadmin MINIO_ROOT_PASSWORD=minioadmin
kubectl -n minio expose deployment minio --port 9000
kubectl -n minio rollout status deployment/minio --timeout=120s
kubectl -n minio run mc --rm -i --restart=Never --image=minio/mc -- /bin/sh -c '
  mc alias set m http://minio:9000 minioadmin minioadmin &&
  mc mb m/ml-data &&
  echo hello-itxom | mc pipe m/ml-data/t/hello.txt'

# --- Operator + CSI driver (both built from source, loaded into kind) ---
docker build --target operator -t itxom-dataset-operator:e2e .
docker build --target csi      -t itxom-csi-s3:e2e .
kind load docker-image itxom-dataset-operator:e2e --name "$CLUSTER"
kind load docker-image itxom-csi-s3:e2e --name "$CLUSTER"
helm install op charts/itxom-dataset-operator -n csi-s3 --create-namespace \
  --set global.baseRepo=docker.io/library \
  --set dataset-operator-chart.datasetoperator.image=itxom-dataset-operator \
  --set dataset-operator-chart.datasetoperator.tag=e2e \
  --set csi-s3-chart.csis3.image=itxom-csi-s3 \
  --set csi-s3-chart.csis3.tag=e2e
kubectl -n csi-s3 rollout status deployment/itxom-dataset-operator --timeout=180s

# --- Dataset ---
kubectl create ns "$NS"
kubectl -n "$NS" create secret generic s3-creds \
  --from-literal=accessKeyID=minioadmin --from-literal=secretAccessKey=minioadmin
cat <<EOF | kubectl apply -f -
apiVersion: itxom.com/v1alpha1
kind: Dataset
metadata: {name: e2e-data, namespace: $NS}
spec:
  bucket: ml-data
  prefix: "t/"
  endpoint: "http://minio.minio.svc.cluster.local:9000"
  credentialsSecret: s3-creds
  accessMode: ReadWriteMany
EOF
kubectl -n "$NS" wait dataset/e2e-data --for=jsonpath='{.status.phase}'=Ready --timeout=180s

reader() { # $1 = pod name
cat <<EOF
apiVersion: v1
kind: Pod
metadata: {name: $1, namespace: $NS}
spec:
  containers:
    - name: r
      image: busybox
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
kubectl -n "$NS" exec reader-1 -- cat /data/hello.txt | grep -q hello-itxom
echo "T6 PASS: pod read file from S3 mount"

# --- T7: reconnect (the go/no-go gate) ---
kubectl -n minio scale deployment minio --replicas=0
sleep 15
if kubectl -n "$NS" exec reader-1 -- timeout 10 cat /data/hello.txt >/dev/null 2>&1; then
  echo "T7 note: read served from GeeseFS cache while backend down (acceptable)"
else
  echo "T7 note: I/O error while backend down (expected)"
fi
kubectl -n minio scale deployment minio --replicas=1
kubectl -n minio rollout status deployment/minio --timeout=120s
sleep 15
# THE assertion: same mount recovers with NO pod restart.
kubectl -n "$NS" exec reader-1 -- cat /data/hello.txt | grep -q hello-itxom
echo "T7 PASS: mount recovered after backend outage without pod restart"

# --- T8: multi-pod RWM ---
reader reader-2 | kubectl apply -f -
kubectl -n "$NS" wait pod/reader-2 --for=condition=Ready --timeout=180s
kubectl -n "$NS" exec reader-2 -- cat /data/hello.txt | grep -q hello-itxom
echo "T8 PASS: second pod reads the same RWM Dataset"

echo "ALL E2E PASSED"