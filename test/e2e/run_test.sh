#!/bin/bash
# Mocked tests for test/e2e/run.sh: cluster ownership/cleanup and the T9
# read-only verdict. Never creates or deletes a real cluster.
# Run: test/e2e/run_test.sh
set -euo pipefail
RUN="$(cd "$(dirname "$0")" && pwd)/run.sh"
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
fail=0
bad() { echo "FAIL $*" >&2; fail=1; }

# --- mocks: kind logs calls (+ the KUBECONFIG it saw); kubectl fails, which
# aborts run.sh right after cluster creation (a partial-failure run).
mkdir -p "$T/bin"
cat > "$T/bin/kind" <<'EOF'
#!/bin/bash
echo "kind $* KUBECONFIG=$KUBECONFIG" >> "$MOCK_LOG"
case "$1 $2" in
  "get clusters") printf '%s\n' ${MOCK_EXISTING:-} ;;
  "create cluster")
    [ -z "${MOCK_CREATE_FAIL:-}" ] || { echo "ERROR: failed to create cluster: node(s) already exist" >&2; exit 1; } ;;
esac
EOF
printf '#!/bin/bash\necho "kubectl $*" >> "$MOCK_LOG"; exit 1\n' > "$T/bin/kubectl"
chmod +x "$T/bin/kind" "$T/bin/kubectl"

mkdir -p "$T/home/.kube"; echo "user-config" > "$T/home/.kube/config"
run() { # name, [env...] ; extra args via RUN_ARGS
  local d="$T/$1"; shift; mkdir -p "$d"
  env PATH="$T/bin:$PATH" HOME="$T/home" KUBECONFIG="$T/home/.kube/config" MOCK_LOG="$d/log" \
    "$@" bash "$RUN" ${RUN_ARGS:-} >"$d/out" 2>&1 || true
  touch "$d/log"; echo "$d"
}

# 1. Pre-existing cluster name: refuse, never create or delete it.
d=$(run existing E2E_CLUSTER=mine MOCK_EXISTING=mine)
grep -q "already exists" "$d/out" || bad "existing: no refusal message"
grep -qE '^kind (create|delete)' "$d/log" && bad "existing: touched pre-existing cluster"

# 2. create fails (race / name taken): no delete of a cluster we did not create.
d=$(run create-failed E2E_CLUSTER=mine MOCK_CREATE_FAIL=1)
grep -q '^kind delete' "$d/log" && bad "create-failed: deleted a cluster it did not create"

# 3. Created, then a later step fails: delete exactly the run-owned cluster
#    with a private kubeconfig; user's kubeconfig untouched.
d=$(run cleanup)
name=$(sed -n 's/^kind create cluster .*--name \([^ ]*\) .*/\1/p' "$d/log")
[[ "$name" == itxom-e2e-* ]] || bad "cleanup: cluster name not run-unique: '$name'"
grep -q "^kind delete cluster --name $name " "$d/log" || bad "cleanup: run-owned cluster not deleted"
[ "$(grep -c '^kind delete' "$d/log")" = 1 ] || bad "cleanup: unexpected deletes"
grep '^kind create' "$d/log" | grep -q "KUBECONFIG=$T/home/.kube/config" && bad "cleanup: used the user's kubeconfig"
[ "$(cat "$T/home/.kube/config")" = user-config ] || bad "cleanup: user kubeconfig modified"

# 4. --keep: no delete, prints how to reuse and clean up.
d=$(RUN_ARGS=--keep run keep)
grep -q '^kind delete' "$d/log" && bad "keep: deleted cluster"
grep -q 'export KUBECONFIG=' "$d/out" && grep -q 'kind delete cluster --name itxom-e2e-' "$d/out" \
  || bad "keep: no reuse/cleanup instructions"
kc=$(sed -n 's/.*Use: export KUBECONFIG=//p' "$d/out")
[ -n "$kc" ] && [ -d "$(dirname "$kc")" ] || bad "keep: kubeconfig dir not kept"
[ -n "$kc" ] && rm -rf "$(dirname "$kc")"

# --- T9 read-only verdict (sourced, no cluster) ---
E2E_LIB_ONLY=1 source "$RUN"
ok() { t9_ro_verdict "$@" >/dev/null || bad "t9 should pass: $*"; }
no() { ! t9_ro_verdict "$@" >/dev/null || bad "t9 should fail: $*"; }
EROFS=$'mount-opts=ro,nosuid,nodev,relatime\nsh: can\'t create /data/ro-probe.txt: Read-only file system\nwrite-rc=1'
ok 0 "$EROFS"
no 124 ""                                                          # timeout
no 1 "error: unable to upgrade connection: container not found"    # kubectl exec failure
no 0 $'mount-opts=rw,nosuid\nwrite-rc=0'                           # writable
no 0 $'mount-opts=rw,nosuid\nsh: can\'t create /data/x: Read-only file system\nwrite-rc=1' # not ro mount
no 0 $'mount-opts=ro,nosuid\nsh: can\'t create /data/x: Input/output error\nwrite-rc=1'    # backend failure
no 0 $'mount-opts=ro,nosuid\nwrite-rc=0'                           # ro flag but write ok
no 0 $'mount-opts=\nwrite-rc=1'                                    # /data not mounted

[ $fail -eq 0 ] && echo "PASS e2e run.sh ownership + T9 verdict" || exit 1
