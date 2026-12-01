#!/usr/bin/env bash
#
# Installs the pinned kind release into KIND_INSTALL_DIR (default
# /usr/local/bin), refusing any download whose sha256 is not the published one
# for that version and arch. hack/check-install-kind.sh runs it against stubbed
# downloads.
#
# To bump: change KIND_VERSION and both sums, taken from the release's
# kind-linux-<arch>.sha256sum assets and checked against a download.
set -euo pipefail

# shellcheck source=deploy/ci-pr-checks/fetch-verified.sh
. "$(dirname "${BASH_SOURCE[0]}")/fetch-verified.sh"

KIND_VERSION="v0.25.0"
ARCH=$(uname -m)
case "$ARCH" in
  x86_64)
    KIND_ARCH="amd64"
    PINNED_SHA256="b22ff7e5c02b8011e82cc3223d069d178b9e1543f1deb21e936d11764780a3d8"
    ;;
  aarch64)
    KIND_ARCH="arm64"
    PINNED_SHA256="06e544e3f12ea54de5962ceaecd97513a25dbab4168a44f03f01833349afdda3"
    ;;
  *) echo "::error::Unsupported architecture: $ARCH" >&2; exit 1 ;;
esac
# KIND_SHA256 overrides the pin only so the fixture check can install a stub.
KIND_SHA256="${KIND_SHA256:-$PINNED_SHA256}"
KIND_INSTALL_DIR="${KIND_INSTALL_DIR:-/usr/local/bin}"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# The release asset directly: kind.sigs.k8s.io/dl only redirects here, and
# every hop is one more host that can answer with an error page.
fetch_verified --elf \
  "https://github.com/kubernetes-sigs/kind/releases/download/${KIND_VERSION}/kind-linux-${KIND_ARCH}" \
  "$tmp/kind" "$KIND_SHA256"
sudo install -m 0755 "$tmp/kind" "$KIND_INSTALL_DIR/kind"
"$KIND_INSTALL_DIR/kind" version
