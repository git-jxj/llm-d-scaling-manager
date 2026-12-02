#!/usr/bin/env bash
#
# Runs deploy/ci-pr-checks/install-kind.sh against stubbed downloads.
#
# install-kind.sh once ran a bare `curl -Lo`: when the download host answered
# with a 430-byte XML error page, the page was installed as /usr/local/bin/kind
# and the job died later at `kind version`. The installer must now refuse a
# body that is not an ELF binary, refuse one whose sha256 is not the pinned
# one, and install nothing in either case. curl, uname and sudo are stubbed,
# so no case touches the network or this machine's /usr/local/bin.
#
# The last case is static: every curl that starts a line in the CI installer
# scripts must carry -f and --retry-all-errors.

set -u

ROOT="${CHECK_ROOT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"
INSTALLER="$ROOT/deploy/ci-pr-checks/install-kind.sh"
LIB="$ROOT/deploy/ci-pr-checks/fetch-verified.sh"
for f in "$INSTALLER" "$LIB"; do
    [ -f "$f" ] || { printf 'FATAL: %s not found\n' "$f" >&2; exit 1; }
done

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

# A real ELF executable to stand in for kind: it must run, because the
# installer ends with `kind version`.
ELF_BODY="$(command -v true)"
case "$ELF_BODY" in /*) ;; *) ELF_BODY=/bin/true ;; esac
[ "$(od -An -tx1 -N4 "$ELF_BODY" | tr -d ' \n')" = "7f454c46" ] \
    || { printf 'FATAL: %s is not an ELF binary; run this check on Linux\n' "$ELF_BODY" >&2; exit 1; }
ELF_SHA="$(sha256sum "$ELF_BODY" | cut -d' ' -f1)"

# The body an object store sends with a 200 behind a broken redirect: what
# was saved as kind on the failing runs.
HTML_BODY="$WORK/error.xml"
printf '<?xml version="1.0" encoding="UTF-8"?>\n<Error><Code>InternalError</Code><Message>We encountered an internal error. Please try again.</Message></Error>\n' >"$HTML_BODY"

mkdir -p "$WORK/stub"
cat >"$WORK/stub/curl" <<'EOF'
#!/usr/bin/env bash
# Behaves as curl does on an HTTP error: with -f it exits 22 and writes
# nothing; without -f it saves the error body and exits 0.
printf '%s\n' "$*" >>"$STUB_LOG"
dest="" fail_flag=0
while [ $# -gt 0 ]; do
    case "$1" in --*) ;; -*f*) fail_flag=1 ;; esac
    case "$1" in --*) ;; -*o) dest="$2"; shift ;; esac
    shift
done
if [ "${STUB_RC:-0}" -ne 0 ] && [ "$fail_flag" -eq 1 ]; then
    exit "$STUB_RC"
fi
cp "$STUB_BODY" "$dest"
EOF
cat >"$WORK/stub/uname" <<'EOF'
#!/bin/sh
echo "${STUB_ARCH:-x86_64}"
EOF
cat >"$WORK/stub/sudo" <<'EOF'
#!/bin/sh
exec "$@"
EOF
chmod +x "$WORK/stub/curl" "$WORK/stub/uname" "$WORK/stub/sudo"

FAIL=0
PASS=0
CASES=0
fail() { FAIL=$((FAIL + 1)); echo "FAIL $1: $2"; }

# run_ NAME BODY ARCH CURL_RC SHA_OVERRIDE: runs the installer; sets RC, OUT,
# LOG (the curl arguments) and DIR (the install dir).
run_() {
    CASES=$((CASES + 1))
    DIR="$WORK/case$CASES"
    mkdir -p "$DIR/bin"
    : >"$DIR/curl.log"
    RC=0
    if [ -n "$5" ]; then
        OUT="$(PATH="$WORK/stub:$PATH" STUB_LOG="$DIR/curl.log" STUB_BODY="$2" STUB_ARCH="$3" STUB_RC="$4" \
            KIND_SHA256="$5" KIND_INSTALL_DIR="$DIR/bin" bash "$INSTALLER" 2>&1)" || RC=$?
    else
        OUT="$(PATH="$WORK/stub:$PATH" STUB_LOG="$DIR/curl.log" STUB_BODY="$2" STUB_ARCH="$3" STUB_RC="$4" \
            KIND_INSTALL_DIR="$DIR/bin" bash "$INSTALLER" 2>&1)" || RC=$?
    fi
    LOG="$(cat "$DIR/curl.log")"
}

# expect_refused NAME WANT_SUBSTRING
expect_refused() {
    if [ "$RC" -eq 0 ]; then
        fail "$1" "installer exited 0: $(printf '%s' "$OUT" | tail -2 | tr '\n' ' ')"
    elif [ -e "$DIR/bin/kind" ]; then
        fail "$1" "refused, but installed $DIR/bin/kind anyway"
    elif [ "${OUT#*"$2"}" = "$OUT" ]; then
        fail "$1" "want output containing \"$2\", got: $(printf '%s' "$OUT" | tail -2 | tr '\n' ' ')"
    else
        PASS=$((PASS + 1)); echo "ok   $1: $(printf '%s' "$OUT" | grep -m1 '::error::')"
    fi
}

# expect_installed NAME URL_SUBSTRING
expect_installed() {
    if [ "$RC" -ne 0 ]; then
        fail "$1" "exit $RC: $(printf '%s' "$OUT" | tail -2 | tr '\n' ' ')"
    elif [ ! -x "$DIR/bin/kind" ]; then
        fail "$1" "exit 0 but no executable at $DIR/bin/kind"
    elif ! cmp -s "$DIR/bin/kind" "$ELF_BODY"; then
        fail "$1" "installed kind is not the downloaded body"
    elif [ "${LOG#*"$2"}" = "$LOG" ]; then
        fail "$1" "want a download of \"$2\", curl got: $LOG"
    else
        local flag
        for flag in -fsSL --retry-all-errors; do
            case " $LOG " in
                *" $flag "*) ;;
                *) fail "$1" "curl ran without $flag: $LOG"; return ;;
            esac
        done
        PASS=$((PASS + 1)); echo "ok   $1"
    fi
}

run_ "a verified ELF body is installed (amd64)" "$ELF_BODY" x86_64 0 "$ELF_SHA"
expect_installed "a verified ELF body is installed (amd64)" "/v0.25.0/kind-linux-amd64"

run_ "a verified ELF body is installed (arm64)" "$ELF_BODY" aarch64 0 "$ELF_SHA"
expect_installed "a verified ELF body is installed (arm64)" "/v0.25.0/kind-linux-arm64"

run_ "an XML error page with a 200 is refused" "$HTML_BODY" x86_64 0 ""
expect_refused "an XML error page with a 200 is refused" "is not an ELF binary"

run_ "an ELF body with the wrong sha256 is refused" "$ELF_BODY" x86_64 0 ""
expect_refused "an ELF body with the wrong sha256 is refused" "has sha256 $ELF_SHA, want b22ff7e5"

run_ "an HTTP error is refused" "$HTML_BODY" x86_64 22 ""
expect_refused "an HTTP error is refused" "could not download"

run_ "a malformed pin is refused before downloading" "$ELF_BODY" x86_64 0 "not-a-sha"
expect_refused "a malformed pin is refused before downloading" "no sha256 pinned"
[ -z "$LOG" ] || fail "a malformed pin is refused before downloading" "curl ran anyway: $LOG"

run_ "an unsupported arch is refused" "$ELF_BODY" riscv64 0 ""
expect_refused "an unsupported arch is refused" "Unsupported architecture: riscv64"

# Without --elf (tarballs), a matching body is accepted and a wrong one refused.
CASES=$((CASES + 1))
TGZ="$WORK/x.tgz"
printf 'not an elf' >"$TGZ"
TGZ_SHA="$(sha256sum "$TGZ" | cut -d' ' -f1)"
out="$(PATH="$WORK/stub:$PATH" STUB_LOG="$WORK/lib.log" STUB_BODY="$TGZ" bash -c \
    '. "$1"; fetch_verified https://example.invalid/x.tgz "$2/ok.tgz" "$3" && ! fetch_verified https://example.invalid/x.tgz "$2/bad.tgz" "$4" && [ -f "$2/ok.tgz" ] && [ ! -e "$2/bad.tgz" ]' \
    _ "$LIB" "$WORK" "$TGZ_SHA" "$ELF_SHA" 2>&1)" \
    && { PASS=$((PASS + 1)); echo "ok   a non-ELF body is checked by sha256 alone"; } \
    || fail "a non-ELF body is checked by sha256 alone" "$out"

# Static: a CI installer curl without -f saves an error page as the file.
CASES=$((CASES + 1))
bad="$(grep -nE '^[[:space:]]*(if ! )?curl[[:space:]]' "$ROOT"/deploy/ci-pr-checks/*.sh "$ROOT"/deploy/ci-e2e-openshift/*.sh \
    | grep -vE -- '-fsSL .*--retry-all-errors' || true)"
total="$(grep -cE '^[[:space:]]*(if ! )?curl[[:space:]]' "$ROOT"/deploy/ci-pr-checks/*.sh "$ROOT"/deploy/ci-e2e-openshift/*.sh \
    | awk -F: '{s += $NF} END {print s + 0}')"
if [ "$total" -lt 4 ]; then
    fail "every CI installer curl is -fsSL with --retry-all-errors" "found only $total curl lines; the scan is not reading the installers"
elif [ -n "$bad" ]; then
    fail "every CI installer curl is -fsSL with --retry-all-errors" "$bad"
else
    PASS=$((PASS + 1)); echo "ok   every CI installer curl is -fsSL with --retry-all-errors ($total lines)"
fi

EXPECT_CASES=9
[ "$CASES" -eq "$EXPECT_CASES" ] || { FAIL=$((FAIL + 1)); echo "FAIL ran $CASES cases, expected $EXPECT_CASES"; }
echo "check-install-kind: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ] && [ "$PASS" -eq "$EXPECT_CASES" ]
