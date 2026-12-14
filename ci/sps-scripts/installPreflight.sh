#!/usr/bin/env bash
# (c) Copyright IBM Corp. 2026
set -euo pipefail

# renovate: datasource=github-releases depName=redhat-openshift-ecosystem/openshift-preflight
PREFLIGHT_VERSION="1.23.0"

ARCH="${1:-$(uname -m)}"
case "${ARCH}" in
  x86_64|amd64)
    PREFLIGHT_ARCH="amd64"
    ;;
  aarch64|arm64)
    PREFLIGHT_ARCH="arm64"
    ;;
  s390x)
    PREFLIGHT_ARCH="s390x"
    ;;
  ppc64le)
    PREFLIGHT_ARCH="ppc64le"
    ;;
  *)
    echo "ERROR: unsupported architecture: ${ARCH}" >&2
    exit 1
    ;;
esac

OS="${2:-$(uname -s | tr '[:upper:]' '[:lower:]')}"

INSTALL_DIR="${INSTALL_DIR:-/usr/local/bin}"
mkdir -p "${INSTALL_DIR}"

echo "=== Installing Red Hat OpenShift Preflight ${PREFLIGHT_VERSION} (${OS}-${PREFLIGHT_ARCH}) ==="
BASE_URL="https://github.com/redhat-openshift-ecosystem/openshift-preflight/releases/download"
PREFLIGHT_URL="${BASE_URL}/${PREFLIGHT_VERSION}/preflight-${OS}-${PREFLIGHT_ARCH}"

curl --silent --fail --show-error -L "${PREFLIGHT_URL}" -o "${INSTALL_DIR}/preflight"
chmod +x "${INSTALL_DIR}/preflight"
