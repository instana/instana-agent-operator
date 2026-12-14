#!/usr/bin/env bash
# (c) Copyright IBM Corp. 2026
set -euo pipefail
SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
source "${SCRIPT_DIR}/release-common.sh"
BOM_FILE="${SELECTED_BOM_FILE:?Run through run-promotion.sh}"
VERSION=$(jq -er '.version' "${BOM_FILE}")
DIGEST=$(jq -er '.images["operator-manifest-digest"]' "${BOM_FILE}")
SRC="icr.io/instana-agent-dev/instana-agent-operator@${DIGEST}"
ICR_KEY=$(cat /config/api-key)

copy_version() {
  # A third argument of "true" allows moving an existing tag that points at a different digest.
  local dst="$1" creds="$2" overwrite="${3:-false}" existing need_copy=true
  # List tags first: a transport/authentication failure is not an absent image.
  if skopeo list-tags --creds "${creds}" "docker://${dst%:*}" | \
      jq -e --arg tag "${dst##*:}" '.Tags | index($tag) != null' >/dev/null; then
    existing=$(skopeo inspect --creds "${creds}" --format '{{.Digest}}' "docker://${dst}")
    if [[ "${existing}" == "${DIGEST}" ]]; then
      need_copy=false
    elif [[ "${overwrite}" == true ]]; then
      echo "WARNING: moving tag ${dst} from ${existing} to ${DIGEST}" >&2
    else
      echo "ERROR: conflicting image ${dst} (existing ${existing}, expected ${DIGEST})" >&2
      return 1
    fi
  else
    # Check repository access separately, rather than treating any error as absent.
    skopeo list-tags --creds "${creds}" "docker://${dst%:*}" >/dev/null
  fi
  if [[ "${need_copy}" == true ]]; then
    skopeo copy --all --preserve-digests --src-creds "iamapikey:${ICR_KEY}" --dest-creds "${creds}" \
      "docker://${SRC}" "docker://${dst}"
  fi
  [[ $(skopeo inspect --creds "${creds}" --format '{{.Digest}}' "docker://${dst}") == "${DIGEST}" ]]
}

case "${PROMOTION_PHASE:?}" in
  redhat)
    creds=$(get_secret redhat-registry)
    # The Red Hat tag is always moved to this candidate, even if it points at an older build.
    copy_version "quay.io/redhat-isv-containers/5e961c2c93604e02afa9ebdf:${VERSION}" \
      "$(jq -er '.username' <<< "${creds}"):$(jq -er '.password' <<< "${creds}")" true
    ;;
  versioned)
    copy_version "icr.io/instana/instana-agent-operator:${VERSION}" "iamapikey:${ICR_KEY}"
    # Same credentials as the legacy Concourse pipeline used for the instana-rel repository.
    copy_version "icr.io/instana-rel/rel-docker-agent-local/instana-agent-operator:${VERSION}" \
      "iamapikey:${ICR_KEY}"
    ;;
  latest)
    # The :latest image label can be a git SHA (main builds also publish it), so guard against
    # downgrades with the published version tags: no stable tag may be newer than this release.
    tags=$(skopeo list-tags --creds "iamapikey:${ICR_KEY}" docker://icr.io/instana/instana-agent-operator)
    TAGS_JSON="${tags}" python3 - "${VERSION}" <<'PY'
import json
import os
import sys
from pathlib import Path
sys.path.insert(0, str(Path(os.environ['RELEASE_SCRIPTS'])))
from release_api import semver
new = semver(sys.argv[1])
published = [v for v in map(semver, json.loads(os.environ['TAGS_JSON'])['Tags']) if v is not None]
if new is None or any(v > new for v in published):
    raise SystemExit('Refusing an invalid or downgrading latest update')
PY
    skopeo copy --all --preserve-digests --src-creds "iamapikey:${ICR_KEY}" \
      --dest-creds "iamapikey:${ICR_KEY}" "docker://${SRC}" docker://icr.io/instana/instana-agent-operator:latest
    ;;
  *) exit 1 ;;
esac
