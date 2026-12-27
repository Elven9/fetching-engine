#!/usr/bin/env bash
# Builds the Jina Reader image from a pinned upstream commit and tags it
# fetching-engine-jina-reader:<first 7 of READER_REF>. Run from the repo root.
# See deploy/README.md; every image must pass the Reader contract test
# before Compose uses it.
set -euo pipefail

READER_REPO="${READER_REPO:-https://github.com/jina-ai/reader}"
READER_REF="${READER_REF:-a9c8d46c1e4f8a2f4a4fe19e0f154c115d2aa974}"
READER_WORKDIR="${READER_WORKDIR:-.cache/jina-reader}"
READER_NODE_IMAGE="${READER_NODE_IMAGE:-node:24.14.1}"

step="setup"

fail() {
  echo "build-reader-image: step '${step}' failed${1:+: $1}" >&2
  exit 1
}
trap 'fail' ERR

if [[ ! "${READER_REF}" =~ ^[0-9a-f]{40}$ ]]; then
  step="validate"
  fail "READER_REF must be a full 40-character commit SHA, got '${READER_REF}'"
fi

for cmd in git docker; do
  if ! command -v "${cmd}" >/dev/null 2>&1; then
    step="prerequisites"
    fail "${cmd} not found"
  fi
done

# 1. Checkout.
step="checkout"
echo "==> checkout ${READER_REPO} @ ${READER_REF} into ${READER_WORKDIR}"
if [[ -d "${READER_WORKDIR}/.git" ]]; then
  git -C "${READER_WORKDIR}" fetch --tags origin
else
  mkdir -p "$(dirname "${READER_WORKDIR}")"
  git clone "${READER_REPO}" "${READER_WORKDIR}"
fi
git -C "${READER_WORKDIR}" checkout --detach "${READER_REF}"
git -C "${READER_WORKDIR}" submodule update --init --recursive
git -C "${READER_WORKDIR}" clean -fdx
workdir="$(cd "${READER_WORKDIR}" && pwd)"

# 2. Application build, mirroring upstream's oss-image.yml.
step="npm build"
echo "==> npm ci, assets:download, build in ${READER_NODE_IMAGE}"
docker run --rm --user "$(id -u):$(id -g)" -e HOME=/tmp \
  -v "${workdir}:/src" -w /src "${READER_NODE_IMAGE}" \
  sh -c 'npm ci && npm run assets:download && npm run build'

# 3. Image build with upstream's Dockerfile, unchanged.
step="docker build"
tag="fetching-engine-jina-reader:${READER_REF:0:7}"
echo "==> docker build ${tag}"
docker build --platform linux/amd64 \
  --label "org.opencontainers.image.source=${READER_REPO}" \
  --label "org.opencontainers.image.revision=${READER_REF}" \
  -t "${tag}" "${workdir}"

# 4. Report.
step="report"
id="$(docker image inspect --format '{{.Id}}' "${tag}")"
echo "tag:      ${tag}"
echo "image ID: ${id}"
