# Vendored upstream: yandex-cloud/k8s-csi-s3

- URL: https://github.com/yandex-cloud/k8s-csi-s3
- Tag: v0.43.7
- Commit SHA: cd2d29f0e655e30812c75fa5fb4c212cc04631b4
- Import date: 2026-07-07
- License: Apache-2.0 (preserved in-tree)

Update only through an isolated import commit; CI checks this file exists and records a SHA.

## Local patches (not upstream)

- `pkg/driver/nodeserver.go`: honour CSI readonly — `NodePublishVolume` mounts the
  target `ro` when `readonly=true` or the access mode is reader-only. The ro bind is
  prepared on a private scratch mount and then bound to the target, because a plain
  `remount,bind,ro` does not propagate out of the plugin container to the host.
  Staging is never touched, so RW publishes of the same volume keep working. A target
  already mounted rw by an older driver stays rw until the pod is recreated.
  Upstream only logged the flag.
- `pkg/driver/nodeserver.go`: `volumeBucketPrefix` reads bucket/prefix from the
  `itxom.com/bucket` / `itxom.com/prefix` volume attributes (set by the itxom
  operator with a per-Dataset volumeHandle) and falls back to parsing the volume
  ID for PVs without them (legacy itxom PVs, upstream dynamic volumes).
- Tests: `pkg/driver/nodeserver_itxom_test.go` (real bind mounts, run as root).

Re-apply these on every upstream import.
