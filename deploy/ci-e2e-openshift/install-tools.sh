#!/usr/bin/env bash
set -euo pipefail

# Every download goes through fetch_verified: curl -f with retries on HTTP
# 5xx, then a sha256 check, so an error page is refused instead of installed.
# shellcheck source=deploy/ci-pr-checks/fetch-verified.sh
. "$(dirname "${BASH_SOURCE[0]}")/../ci-pr-checks/fetch-verified.sh"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

sudo apt-get update && sudo apt-get install -y make jq
# mikefarah/yq — required for patching llm-d Kustomize manifests.
# Sums from the release's checksums file (SHA-256 column), checked against a
# download.
YQ_VERSION="v4.45.1"
ARCH=$(uname -m)
case "$ARCH" in
  x86_64)  YQ_ARCH="amd64"; YQ_SHA256="654d2943ca1d3be2024089eb4f270f4070f491a0610481d128509b2834870049" ;;
  aarch64) YQ_ARCH="arm64"; YQ_SHA256="ceea73d4c86f2e5c91926ee0639157121f5360da42beeb8357783d79c2cc6a1d" ;;
  *) echo "::error::Unsupported arch for yq: $ARCH"; exit 1 ;;
esac
fetch_verified --elf "https://github.com/mikefarah/yq/releases/download/${YQ_VERSION}/yq_linux_${YQ_ARCH}" \
  "$tmp/yq" "$YQ_SHA256"
sudo install -m 0755 "$tmp/yq" /usr/local/bin/yq
yq --version
# Install kubectl - use pinned version for reproducible CI builds
# Pinned 2025-12: v1.31.0 tested compatible with OpenShift 4.16+
# Update this version when upgrading target cluster or during regular dependency reviews
KUBECTL_VERSION="v1.31.0"
echo "Installing kubectl version: $KUBECTL_VERSION"
# The sum is the one dl.k8s.io publishes beside the binary.
curl -fsSL --retry 6 --retry-delay 10 --retry-all-errors -o "$tmp/kubectl.sha256" \
  "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/amd64/kubectl.sha256"
fetch_verified --elf "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/amd64/kubectl" \
  "$tmp/kubectl" "$(tr -d '[:space:]' <"$tmp/kubectl.sha256")"
sudo install -m 0755 "$tmp/kubectl" /usr/local/bin/kubectl
# Install oc (OpenShift CLI). "stable" moves, so there is no sum to pin: the
# tarball is checked against the sha256sum.txt the mirror publishes beside it.
OC_BASE="https://mirror.openshift.com/pub/openshift-v4/clients/ocp/stable"
curl -fsSL --retry 6 --retry-delay 10 --retry-all-errors -o "$tmp/oc-sha256sum.txt" "${OC_BASE}/sha256sum.txt"
OC_SHA256="$(awk '$2 == "openshift-client-linux.tar.gz" {print $1}' "$tmp/oc-sha256sum.txt")"
fetch_verified "${OC_BASE}/openshift-client-linux.tar.gz" "$tmp/oc.tgz" "$OC_SHA256"
tar -xzf "$tmp/oc.tgz" -C "$tmp" oc
sudo install -m 0755 "$tmp/oc" /usr/local/bin/oc
# Install helm: the pinned release ci-pr-checks.yaml installs, not the
# get-helm-3 script from helm's main branch.
HELM_VERSION="v3.19.0"
HELM_SHA256="a7f81ce08007091b86d8bd696eb4d86b8d0f2e1b9f6c714be62f82f96a594496"
fetch_verified "https://get.helm.sh/helm-${HELM_VERSION}-linux-amd64.tar.gz" "$tmp/helm.tgz" "$HELM_SHA256"
tar -xzf "$tmp/helm.tgz" -C "$tmp" linux-amd64/helm
sudo install -m 0755 "$tmp/linux-amd64/helm" /usr/local/bin/helm
helm version --short
