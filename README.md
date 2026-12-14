# itxom-dataset-operator

A Kubernetes operator that turns an S3 bucket (or prefix) into a normal
`PersistentVolumeClaim`. You describe the bucket in a `Dataset` custom
resource (`itxom.com/v1alpha1`); the operator creates a static PV/PVC pair
backed by the [yandex-cloud/k8s-csi-s3](https://github.com/yandex-cloud/k8s-csi-s3)
CSI driver, which mounts the bucket with
[GeeseFS](https://github.com/yandex-cloud/geesefs) (FUSE). Workloads then
mount the claim like any other volume.

- Namespaced `Dataset` CRD, `ReadOnlyMany` (default) or `ReadWriteMany`
- Credential rotation: changes to the referenced Secret are re-applied (in
  effect from the next mount, see below)
- Safe delete: a finalizer drains children; running pods are reported first
- Drop-in replacement for [Datashim](https://github.com/datashim-io/datashim)
  datasets (`hack/migrate-datashim-to-itxom.sh`)

## Install

Images are not published by this repo: CI builds them from source
(`docker build --target operator` and `--target csi`, see `Dockerfile`).
Push them to a registry you control and set `global.baseRepo` — the chart
default is empty and renders plain `name:tag` refs.

```sh
helm install itxom charts/itxom-dataset-operator -n itxom --create-namespace \
  --set global.baseRepo=ghcr.io/example
```

With that, the chart pulls `ghcr.io/example/itxom-dataset-operator:0.1.0` and
`ghcr.io/example/itxom-csi-s3:0.43.7` (override the image/tag values under
`dataset-operator-chart` and `csi-s3-chart` if yours differ). The CSI
sidecars default to `registry.k8s.io/sig-storage`. Useful values:
`global.dockerRegistrySecret` (image pull secret), `storageClass.create` /
`storageClass.name` (default `k8s-csi-s3`).

The Helm value is only the class the chart creates. Datasets reference a
StorageClass by name, defaulting to `k8s-csi-s3`: if you rename it, also set
`spec.storageClassName` on every Dataset and export `STORAGE_CLASS` when
running the migration script. The class must be provisioned by
`ru.yandex.s3.csi`.

## Usage

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: s3-creds
stringData:
  accessKeyID: AKIA...
  secretAccessKey: ...
---
apiVersion: itxom.com/v1alpha1
kind: Dataset
metadata:
  name: ml-data
spec:
  bucket: ml-data
  prefix: "datasets/"          # optional
  endpoint: https://s3.example.com
  credentialsSecret: s3-creds
  accessMode: ReadWriteMany    # default ReadOnlyMany
  # region: us-east-1          # optional
  # storage: 5Gi               # default 5Gi
  # storageClassName: k8s-csi-s3
  # mountOptions: ["--memory-limit", "2000"]
```

The operator creates a PVC also named `ml-data` in the same namespace and a
cluster-scoped PV named `itxom-<namespace>-<name>-<hash>`. Watch progress
with `kubectl get dataset ml-data` (`Phase` becomes `Ready` once the PVC is
Bound). Mount it from a pod:

```yaml
  volumes:
    - name: data
      persistentVolumeClaim: {claimName: ml-data}
```

All spec fields are immutable (`bucket`, `endpoint`, `credentialsSecret`,
`prefix`, `region`, `accessMode`, `storageClassName`, `storage`,
`mountOptions`) — delete and recreate the Dataset to change them.

Secret *contents* can change freely: the operator re-applies them to the
driver Secret, but the CSI driver reads credentials only when it stages the
volume, so a running mount keeps the old keys until every pod using the
volume on that node has stopped and it is staged again. A rolling update
that starts the new pod beside the old one on the same node reuses the old
mount.

## Deleting a Dataset

`kubectl delete dataset ml-data`. A finalizer (`itxom.com/pv-cleanup`) then
deletes the PVC → PV → driver Secret in order. While running pods still
mount the claim the Dataset stays `Terminating` and emits a `DatasetInUse`
event; scale those pods down (or wait) to proceed. To skip the drain,
annotate the Dataset before or while it is being deleted:

```sh
kubectl annotate dataset ml-data itxom.com/force-delete=true
```

Force-delete removes the finalizer immediately and skips the ordered drain.
The PVC and driver Secret carry owner references and are garbage-collected;
the cluster-scoped PV has no owner and is left behind. Remove it with:

```sh
kubectl get pv -l itxom.com/namespace=<ns>,itxom.com/name=ml-data
kubectl delete pv <pv-name>
```

Delete that PV before recreating a Dataset with the same namespace and name:
PV names are derived from them, and the leftover PV carries the old
Dataset's UID, so the new Dataset fails with `refusing to adopt foreign PV`.

## Migrating from Datashim

Scale the workload pods down, then:

```sh
hack/migrate-datashim-to-itxom.sh <namespace> <dataset-name> [accessMode]
```

It validates the new Dataset offline (same rules as the controller), checks
the Secret and StorageClass, writes a JSON backup to `/tmp`, then deletes the
old Datashim dataset and applies the new one. Requires `kubectl`, `jq`,
`python3`. The rollback path has not been exercised against a real Datashim
install — keep the printed backup.

## Development

Go 1.26. `make test` runs the controller tests against envtest
(`go vet ./...` is also run in CI). Unit tests for the migration script and
the e2e harness need no cluster:

```sh
hack/migrate-datashim-to-itxom_test.sh
test/e2e/run_test.sh
```

The full e2e (kind cluster, real CSI mounts, ~15 min) needs Docker and a
root-capable host:

```sh
test/e2e/run.sh
```

`make build` produces `bin/manager`; `make manifests` regenerates the CRDs
and RBAC under `config/`. The CSI driver and GeeseFS sources live in
`third_party/` and are compiled into the `itxom-csi-s3` image; the Helm
chart only carries a modified copy of the driver's chart templates. Upstream
versions and local patches are recorded in `third_party/*/UPSTREAM.md`.

## License

This repository is MIT (see `LICENSE`). The upstream license is kept in tree
for the vendored code under `third_party/geesefs/` and
`third_party/k8s-csi-s3/` (Apache-2.0). Derived from the latter:
`charts/itxom-dataset-operator/charts/csi-s3-chart/templates/` is a modified
copy of the k8s-csi-s3 Helm templates, and each file carries a note saying
so. Upstream commits are pinned in each `UPSTREAM.md`.
