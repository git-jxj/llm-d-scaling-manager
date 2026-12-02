#!/usr/bin/env bash
#
# Checks how `scaling-manager-admin.sh upgrade` decides whether to apply
# KEDA's side (scaling-manager-keda.yaml and the namespace label), against
# the stub kubectl of hack/check-kubectl-scripts.sh:
#
#   - with neither --keda nor --no-keda it reads keda from the settings
#     first: absent skips KEDA's side and says so; auto, an empty key and no
#     settings ConfigMap apply it, as before the read existed;
#   - a read that is Forbidden, or fails otherwise, or a value that is
#     neither auto nor absent, stops it before anything is applied, exit 1,
#     naming the permission and the two flags: it is never read as absent;
#   - --keda and --no-keda decide without the read; --print reads nothing.
#
# Then it breaks a copy of the script one rule at a time and requires a case
# to catch each break. CHECK_ADMIN=<script> runs the cases against another
# copy (a parent commit's), without the breaks.
#
# Reads no cluster. Needs bash only.

set -u

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ADMIN="${CHECK_ADMIN:-$ROOT/deploy/kubectl/scaling-manager-admin.sh}"
BASH_BIN="$(command -v bash)"
PASS=0
FAIL=0
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

ok() { PASS=$((PASS + 1)); echo "  ok: $1"; }
bad() { FAIL=$((FAIL + 1)); echo "  FAIL: $1"; }

DL="$WORK/dl"
mkdir -p "$DL"
for f in scaling-manager.yaml scaling-manager-keda.yaml; do echo "# $f" > "$DL/$f"; done
STUB="$WORK/stub"
mkdir -p "$STUB"
{ printf '#!%s\n' "$BASH_BIN"; tr -d '\r' < "$ROOT/hack/testdata/kubectl-scripts/kubectl-stub"; } > "$STUB/kubectl"
chmod +x "$STUB/kubectl"

READ="kubectl get configmap scaling-manager-settings -n scaling-manager-system -o 'jsonpath=keda={.data.keda}'"
APPLY="kubectl apply --server-side -f ./scaling-manager.yaml"
KEDA_APPLY="kubectl apply --server-side -n keda -f ./scaling-manager-keda.yaml"
KEDA_LABEL="kubectl label namespace keda scaling-manager.llmd.ai/keda=true --overwrite"
FORBIDDEN='Error from server (Forbidden): configmaps "scaling-manager-settings" is forbidden: User "u" cannot get resource "configmaps" in API group "" in the namespace "scaling-manager-system"'
NOTFOUND='Error from server (NotFound): configmaps "scaling-manager-settings" not found'
REFUSED='E1201 10:00:00.000000    1 memcache.go:265] couldn not get current server API group list
The connection to the server localhost:8080 was refused - did you specify the right host or port?'
OTHER_NOTFOUND='Error from server (NotFound): the server could not find the requested resource'

lines() { local l out=""; for l in "$@"; do out+="$l"$'\n'; done; printf '%s' "$out"; }

# The cases: a name, then fields separated by "|": the stub's settings read
# (stdout, stderr, exit), the upgrade arguments, the exit wanted, the calls
# wanted (one per line, in order), and text the output must hold.
declare -A C_OUT C_ERR C_RC C_ARGS C_EXIT C_CALLS C_SAYS
NAMES=()
add() {
    NAMES+=("$1")
    C_OUT[$1]="$2" C_ERR[$1]="$3" C_RC[$1]="$4" C_ARGS[$1]="$5" C_EXIT[$1]="$6" C_CALLS[$1]="$7" C_SAYS[$1]="$8"
}
add absent "keda=absent" "" 0 "" 0 "$(lines "$READ" "$APPLY")" "keda=absent"
add absent-with-a-warning "keda=absent" "Warning: a deprecated API" 0 "" 0 "$(lines "$READ" "$APPLY")" "keda=absent"
add auto "keda=auto" "" 0 "" 0 "$(lines "$READ" "$APPLY" "$KEDA_APPLY" "$KEDA_LABEL")" ""
add no-key "keda=" "" 0 "" 0 "$(lines "$READ" "$APPLY" "$KEDA_APPLY" "$KEDA_LABEL")" ""
add missing "" "$NOTFOUND" 1 "" 0 "$(lines "$READ" "$APPLY" "$KEDA_APPLY" "$KEDA_LABEL")" ""
add forbidden "" "$FORBIDDEN" 1 "" 1 "$(lines "$READ")" "get on configmaps in scaling-manager-system is Forbidden"
add read-fails "" "$REFUSED" 1 "" 1 "$(lines "$READ")" "exit 1: The connection to the server"
add other-notfound "" "$OTHER_NOTFOUND" 1 "" 1 "$(lines "$READ")" "could not find the requested resource"
add no-value "" "" 0 "" 1 "$(lines "$READ")" "gave no value"
add unknown-value "keda=off" "" 0 "" 1 "$(lines "$READ")" "keda=off, neither auto nor absent"
add keda-flag-over-absent "keda=absent" "" 0 "--keda" 0 "$(lines "$APPLY" "$KEDA_APPLY" "$KEDA_LABEL")" ""
add keda-flag-over-forbidden "" "$FORBIDDEN" 1 "--keda" 0 "$(lines "$APPLY" "$KEDA_APPLY" "$KEDA_LABEL")" ""
add no-keda-flag-over-auto "keda=auto" "" 0 "--no-keda" 0 "$(lines "$APPLY")" ""
add no-keda-flag-over-forbidden "" "$FORBIDDEN" 1 "--no-keda" 0 "$(lines "$APPLY")" ""
add both-flags "keda=auto" "" 0 "--keda --no-keda" 2 "" "pass one"

# run_case <script> <name>: 0 when the case holds, else 1 with the reason in
# $WORK/why.
run_case() {
    local script="$1" name="$2" log="$WORK/case.log" out="$WORK/case.out" rc
    : > "$log"
    # shellcheck disable=SC2086
    (cd "$DL" && env -i PATH="$STUB" STUB_LOG="$log" STUB_SETTINGS_OUT="${C_OUT[$name]}" \
        STUB_SETTINGS_ERR="${C_ERR[$name]}" STUB_SETTINGS_RC="${C_RC[$name]}" \
        "$BASH_BIN" "$script" upgrade ${C_ARGS[$name]}) > "$out" 2>&1
    rc=$?
    if [ "$rc" != "${C_EXIT[$name]}" ]; then
        printf 'exit %s, want %s: %s' "$rc" "${C_EXIT[$name]}" "$(head -1 "$out")" > "$WORK/why"; return 1
    fi
    if [ "$(cat "$log")" != "$(printf '%s' "${C_CALLS[$name]}")" ]; then
        printf 'kubectl calls [%s], want [%s]' "$(paste -sd';' "$log")" "$(printf '%s' "${C_CALLS[$name]}" | paste -sd';' -)" > "$WORK/why"; return 1
    fi
    if [ -n "${C_SAYS[$name]}" ] && ! grep -qF -- "${C_SAYS[$name]}" "$out"; then
        printf 'the output does not say "%s": %s' "${C_SAYS[$name]}" "$(head -1 "$out")" > "$WORK/why"; return 1
    fi
    if [ "${C_EXIT[$name]}" = 1 ] && ! { grep -qF -- --no-keda "$out" && grep -qF -- --keda "$out"; }; then
        printf 'a stop that does not name --no-keda and --keda: %s' "$(head -1 "$out")" > "$WORK/why"; return 1
    fi
    if [ "$name" = absent ] && [ "$(grep -c 'keda=absent' "$out")" != 1 ]; then
        printf 'keda=absent said on %s lines, want one' "$(grep -c 'keda=absent' "$out")" > "$WORK/why"; return 1
    fi
    return 0
}

# --- the cases ----------------------------------------------------------------
for name in "${NAMES[@]}"; do
    if run_case "$ADMIN" "$name"; then ok "upgrade, $name"; else bad "upgrade, $name: $(cat "$WORK/why")"; fi
done

log="$WORK/print.log"; : > "$log"
(cd "$DL" && env -i PATH="$STUB" STUB_LOG="$log" "$BASH_BIN" "$ADMIN" --print upgrade) > "$WORK/print.out" 2>&1
if [ ! -s "$log" ] && grep -q '^# .*--print reads nothing' "$WORK/print.out" && grep -qxF "$KEDA_APPLY" "$WORK/print.out"; then
    ok "upgrade --print reads nothing, says so, and prints KEDA's side"
else
    bad "upgrade --print: $(wc -l < "$log") kubectl calls; output: $(paste -sd';' "$WORK/print.out")"
fi

# --- each rule, broken, is caught ----------------------------------------------
# break <label> <case that must catch it> <old> <new>: a copy of the script
# with <old>, which must occur exactly once, replaced by <new>.
break_rule() {
    local label="$1" want="$2" old="$3" new="$4" src copy="$WORK/broken.sh"
    src="$(cat "$ADMIN")"$'\n'
    if [[ "$src" != *"$old"* ]]; then bad "break $label: the text to break is not in the script"; return; fi
    local rest="${src#*"$old"}"
    if [[ "$rest" == *"$old"* ]]; then bad "break $label: the text to break occurs more than once"; return; fi
    printf '%s' "${src/"$old"/"$new"}" > "$copy"
    if run_case "$copy" "$want"; then
        bad "break $label: case $want still holds"
    else
        ok "break $label: caught by case $want ($(cat "$WORK/why"))"
    fi
}
if [ -z "${CHECK_ADMIN:-}" ]; then
    break_rule "upgrade never reads the settings" absent \
        '                settings_keda'$'\n' '                SETTINGS_KEDA=auto'$'\n'
    break_rule "keda=absent applies KEDA's side" absent \
        '                        KEDA=false ;;' '                        ;;'
    break_rule "a Forbidden read is taken as absent" forbidden \
        '*"(Forbidden)"*)' '*"(Forbidden)"*) SETTINGS_KEDA=absent; return 0 ;; *"(never)"*)'
    break_rule "a failed read is taken as auto" read-fails \
        '        exit 1'$'\n''    fi'$'\n''    while' '        SETTINGS_KEDA=auto; return 0'$'\n''    fi'$'\n''    while'
    break_rule "no settings ConfigMap stops the upgrade" missing \
        '*"(NotFound): configmaps \"$SETTINGS\" not found"*) SETTINGS_KEDA=auto; return 0 ;;' '*"(never)"*) ;;'
    break_rule "any NotFound is taken as no ConfigMap" other-notfound \
        '*"(NotFound): configmaps \"$SETTINGS\" not found"*)' '*"(NotFound)"*)'
    break_rule "the error shown is the first line, a klog line" read-fails \
        '"$NS" "$SETTINGS" "$rc" "$(last_line "$out")"' '"$NS" "$SETTINGS" "$rc" "${out%%$'"'"'\n'"'"'*}"'
    break_rule "a value that is neither is taken as auto" unknown-value \
        '                    auto) ;;' '                    *) ;;'
    break_rule "--keda still reads the settings" keda-flag-over-absent \
        'if [ -z "$KEDA_FLAG" ]; then' 'if [ "$KEDA_FLAG" != --no-keda ]; then'
    break_rule "a warning is read as part of the value" absent-with-a-warning \
        'case "$line" in keda=*) SETTINGS_KEDA="${line#keda=}"; found=true ;; esac' 'SETTINGS_KEDA="${out#keda=}"; found=true'
fi

echo
echo "admin upgrade keda: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
