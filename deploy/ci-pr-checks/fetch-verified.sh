# shellcheck shell=bash
#
# fetch_verified: download a pinned release file and refuse it unless its
# sha256 matches. Sourced by the CI tool installers; it defines functions only.
#
# Why: install-kind.sh ran a bare `curl -Lo`. When the download host answered
# with a 430-byte XML error page, curl saved the page as /usr/local/bin/kind,
# the step went on, and the job failed later at `kind version` with an
# unreadable "syntax error" from the shell. The same flake broke CI on several
# PRs and on main in one day.
#
# So: -f turns an HTTP error into a curl error instead of a saved body,
# --retry-all-errors retries HTTP 5xx (plain --retry does not), and the sha256
# check refuses any body that is not the pinned file, whatever status it came
# with. --elf also refuses a body that is not an ELF executable, checked before
# the checksum so an error page is named as one.

# fetch_verified [--elf] URL DEST SHA256
fetch_verified() {
    local elf=0
    if [ "${1:-}" = "--elf" ]; then
        elf=1
        shift
    fi
    local url="$1" dest="$2" want="$3"
    if ! printf '%s' "$want" | grep -Eq '^[0-9a-f]{64}$'; then
        echo "::error::fetch_verified: no sha256 pinned for ${url} (got '${want}')" >&2
        return 1
    fi
    rm -f "$dest"
    if ! curl -fsSL --retry 6 --retry-delay 10 --retry-all-errors -o "$dest" "$url"; then
        rm -f "$dest"
        echo "::error::could not download ${url}" >&2
        return 1
    fi
    if [ "$elf" -eq 1 ] && ! is_elf "$dest"; then
        echo "::error::${url} is not an ELF binary: $(describe_body "$dest"); refusing to install it" >&2
        rm -f "$dest"
        return 1
    fi
    local got
    got="$(sha256_of "$dest")"
    if [ "$got" != "$want" ]; then
        echo "::error::${url} has sha256 ${got}, want ${want}: $(describe_body "$dest"); refusing to install it" >&2
        rm -f "$dest"
        return 1
    fi
    echo "sha256 verified: ${got}  ${url}"
}

# is_elf FILE: true when FILE starts with the ELF magic number.
is_elf() {
    [ "$(od -An -tx1 -N4 "$1" 2>/dev/null | tr -d ' \n')" = "7f454c46" ]
}

# sha256_of FILE prints the file's sha256 in hex.
sha256_of() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | cut -d' ' -f1
    else
        shasum -a 256 "$1" | cut -d' ' -f1
    fi
}

# describe_body FILE prints its size and its first printable bytes, so a
# refused error page reads as one in the job log.
describe_body() {
    local size head
    size="$(wc -c <"$1" | tr -d ' ')"
    head="$(head -c 80 "$1" | tr -c '[:print:]' ' ')"
    printf '%s bytes, starts "%s"' "$size" "$head"
}
