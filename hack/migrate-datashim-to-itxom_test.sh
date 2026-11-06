#!/bin/bash
# Mock-kubectl tests for migrate-datashim-to-itxom.sh. Never talks to a cluster.
# Run: hack/migrate-datashim-to-itxom_test.sh
set -euo pipefail
SCRIPT="$(cd "$(dirname "$0")" && pwd)/migrate-datashim-to-itxom.sh"
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
mkdir -p "$T/bin"
cat > "$T/bin/kubectl" <<'EOF'
#!/bin/bash
echo "kubectl $*" >> "$MOCK_LOG"
args="$*"
case "$args" in
  "get crd datasets.itxom.com") [ -z "${MOCK_NO_CRD:-}" ] ;;
  "get datasets.datashim.io "*) cat "$MOCK_OLD" ;;
  "get secret "*) [ -z "${MOCK_NO_SECRET:-}" ] || exit 1
    def='{"data":{"accessKeyID":"QUs=","secretAccessKey":"U0s="}}'
    echo "${MOCK_SECRET_JSON:-$def}" ;;
  "get storageclass "*) [ -z "${MOCK_NO_SC:-}" ] || exit 1
    echo "{\"provisioner\":\"${MOCK_SC_PROVISIONER:-ru.yandex.s3.csi}\"}" ;;
  "apply --dry-run=server -f -") cat > "$MOCK_DIR/dryrun.json"; [ -z "${MOCK_DRYRUN_FAIL:-}" ] ;;
  "get pods "*) cat "${MOCK_PODS:-/dev/null}" 2>/dev/null || echo '{"items":[]}' ;;
  "apply -f -") cat > "$MOCK_DIR/applied.json" ;;
  *) true ;;
esac
EOF
chmod +x "$T/bin/kubectl"

fail=0
old() { # $1 = jq expression for .spec.local
  jq -n "{apiVersion:\"datashim.io/v1alpha1\",kind:\"Dataset\",metadata:{name:\"ds\",namespace:\"ns\",uid:\"u\"},spec:{local:($1)}}"
}
run() { # name, expect(ok|fail), local-spec, [env...]
  local name=$1 expect=$2 spec=$3; shift 3
  local d="$T/$name"; mkdir -p "$d"
  old "$spec" > "$d/old.json"
  echo '{"items":[]}' > "$d/pods.json"
  local rc=0
  env PATH="$T/bin:$PATH" MOCK_LOG="$d/log" MOCK_DIR="$d" MOCK_OLD="$d/old.json" MOCK_PODS="$d/pods.json" \
    BACKUP_DIR="$d" "$@" bash "$SCRIPT" ns ds >"$d/out" 2>&1 || rc=$?
  if [ "$expect" = ok ] && [ $rc -ne 0 ]; then echo "FAIL $name: rc=$rc" >&2; cat "$d/out" >&2; fail=1; fi
  if [ "$expect" = fail ]; then
    if [ $rc -eq 0 ]; then echo "FAIL $name: expected failure" >&2; fail=1; fi
    if grep -qE '^kubectl (delete|apply -f -)' "$d/log" 2>/dev/null; then echo "FAIL $name: destructive call before validation" >&2; fail=1; fi
    if ls "$d"/datashim-*.json >/dev/null 2>&1; then echo "FAIL $name: backup written for rejected input" >&2; fail=1; fi
  fi
  echo "$d"
}

GOOD='{bucket:"ml-data",endpoint:"http://s3:9000","secret-name":"creds",prefix:"prod/"}'

d=$(run quoted ok "$GOOD" | tail -1)
[ "$(jq -r .spec.prefix "$d/applied.json")" = "prod/" ] || { echo "FAIL quoted: prefix"; fail=1; }
[ "$(jq -r .spec.accessMode "$d/applied.json")" = "ReadOnlyMany" ] || { echo "FAIL quoted: accessMode"; fail=1; }
[ "$(jq -r '.spec | has("region")' "$d/applied.json")" = false ] || { echo "FAIL quoted: empty region kept"; fail=1; }
# Order: dry-run, then backup, then delete, then apply.
grep -n "" "$d/log" | grep -q "dry-run" || { echo "FAIL quoted: no dry-run"; fail=1; }
[ "$(grep -n 'apply --dry-run' "$d/log" | cut -d: -f1)" -lt "$(grep -n '^kubectl delete' "$d/log" | cut -d: -f1)" ] \
  || { echo "FAIL quoted: delete before dry-run"; fail=1; }
ls "$d"/datashim-ns-ds-*.json >/dev/null || { echo "FAIL quoted: no backup"; fail=1; }

d=$(run yamlish ok '{bucket:"ml-data",endpoint:"http://s3:9000","secret-name":"creds",prefix:"a: b #c"}' | tail -1)
[ "$(jq -r .spec.prefix "$d/applied.json")" = "a: b #c" ] || { echo "FAIL yamlish: prefix"; fail=1; }

run missing-bucket fail '{endpoint:"http://s3:9000","secret-name":"creds"}' >/dev/null
# Each must fail BEFORE any destructive call (asserted in run()).
run ftp-endpoint     fail '{bucket:"ml-data",endpoint:"ftp://s3.example.com","secret-name":"creds"}' >/dev/null
run hostless-endpoint fail '{bucket:"ml-data",endpoint:"http://","secret-name":"creds"}' >/dev/null
# Malformed endpoints with valid credentials + correct StorageClass (default
# mocks), so only the URL check can stop them. First three: reviewer repro,
# all rejected by Go url.Parse in the controller.
i=0
for ep in 'http://bad host' 'http://s3:invalid' 'http://s3/%zz' 'http://s3/a%2' 'http://s3:-1' \
          'http://s3:99999' 'http://[::1' 'http://[zz::1]' 'http://user:pw@s3' ' http://s3' \
          $'http://s3\tx' $'http://s3\x01' 'http:///path' 'http://-bad.example' 'http://s3#f%zz'; do
  i=$((i+1)); run "bad-endpoint-$i" fail "{bucket:\"ml-data\",endpoint:$(jq -Rn --arg e "$ep" '$e'),\"secret-name\":\"creds\"}" >/dev/null
done
# Real-world endpoints must still pass.
i=0
for ep in 'https://s3.amazonaws.com' 'http://10.96.0.1:9000' 'http://[::1]:9000' 'https://[2001:db8::1]/' \
          'http://s3.example.com:443/path?x=1&y=%2F' 'http://minio.minio.svc.cluster.local:9000' 'HTTPS://S3.EXAMPLE.COM'; do
  i=$((i+1)); d=$(run "good-endpoint-$i" ok "{bucket:\"ml-data\",endpoint:$(jq -Rn --arg e "$ep" '$e'),\"secret-name\":\"creds\"}" | tail -1)
  [ "$(jq -r .spec.endpoint "$d/applied.json" 2>/dev/null)" = "$ep" ] || { echo "FAIL good-endpoint-$i: $ep" >&2; fail=1; }
done
# python3 (URL parser) missing: fail at preflight, nothing touched.
d="$T/no-python"; mkdir -p "$d/bin"; old "$GOOD" > "$d/old.json"
ln -s "$T/bin/kubectl" "$d/bin/kubectl"; ln -s "$(command -v jq)" "$d/bin/jq"
if env PATH="$d/bin" MOCK_LOG="$d/log" MOCK_DIR="$d" MOCK_OLD="$d/old.json" BACKUP_DIR="$d" \
  /bin/bash "$SCRIPT" ns ds >"$d/out" 2>&1 || ! grep -q "python3 not found" "$d/out" || [ -s "$d/log" ]; then
  echo "FAIL no-python: not rejected at preflight" >&2; fail=1; fi
run bad-bucket       fail '{bucket:"Bad_Bucket",endpoint:"http://s3:9000","secret-name":"creds"}' >/dev/null
run no-secret-name   fail '{bucket:"ml-data",endpoint:"http://s3:9000"}' >/dev/null
run secret-missing   fail "$GOOD" MOCK_NO_SECRET=1 >/dev/null
run secret-empty     fail "$GOOD" 'MOCK_SECRET_JSON={"data":{}}' >/dev/null
run secret-no-sk     fail "$GOOD" 'MOCK_SECRET_JSON={"data":{"accessKeyID":"QUs="}}' >/dev/null
run secret-blank-ak  fail "$GOOD" 'MOCK_SECRET_JSON={"data":{"accessKeyID":"","secretAccessKey":"U0s="}}' >/dev/null
run sc-missing       fail "$GOOD" MOCK_NO_SC=1 >/dev/null
run sc-wrong-driver  fail "$GOOD" MOCK_SC_PROVISIONER=ebs.csi.aws.com >/dev/null
d="$T/bad-accessmode"; mkdir -p "$d"; old "$GOOD" > "$d/old.json"
if env PATH="$T/bin:$PATH" MOCK_LOG="$d/log" MOCK_DIR="$d" MOCK_OLD="$d/old.json" BACKUP_DIR="$d" \
  bash "$SCRIPT" ns ds ReadWriteOnce >"$d/out" 2>&1 || grep -q '^kubectl delete' "$d/log" 2>/dev/null; then
  echo "FAIL bad-accessmode: not rejected"; fail=1; fi
run no-crd        fail "$GOOD" MOCK_NO_CRD=1 >/dev/null
run dryrun-reject fail "$GOOD" MOCK_DRYRUN_FAIL=1 >/dev/null

# Active consumer pod blocks the migration.
d="$T/inuse"; mkdir -p "$d"; old "$GOOD" > "$d/old.json"
echo '{"items":[{"metadata":{"name":"w"},"status":{"phase":"Running"},"spec":{"volumes":[{"persistentVolumeClaim":{"claimName":"ds"}}]}}]}' > "$d/pods.json"
if env PATH="$T/bin:$PATH" MOCK_LOG="$d/log" MOCK_DIR="$d" MOCK_OLD="$d/old.json" MOCK_PODS="$d/pods.json" BACKUP_DIR="$d" \
  bash "$SCRIPT" ns ds >"$d/out" 2>&1 || grep -q '^kubectl delete' "$d/log"; then echo "FAIL inuse: not blocked"; fail=1; fi

[ $fail -eq 0 ] && echo "PASS migrate-datashim-to-itxom" || exit 1
