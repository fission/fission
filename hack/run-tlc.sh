#!/usr/bin/env bash
# SPDX-FileCopyrightText: The Fission Authors
#
# SPDX-License-Identifier: Apache-2.0

# Model-check the RFC protocol specs with TLC.
#
# The "green" configs must pass; each negative config must FAIL with an
# invariant violation — every negative model documents why a guard exists
# (queue-unguarded → the lease-epoch settle guard; eventlogsub-blindwrite → the
# version-CAS cursor commit; quota-nonatomic → the atomic quota counter;
# aliasgc-norecheck → the delete-time alias re-check).
# See docs/rfc/specs/README.md.

set -euo pipefail

# Optional local analysis. Only execute a checkout selected on the command
# line. CI runs TLC alone and keeps its logs in the temporary work directory.
specular=""
trace_dir=""
local_jar=""
while (( $# )); do
  case "$1" in
    --specular)
      specular="$(cd "${2:?provide a Specular checkout}" && pwd)"
      (cd "${specular}" && python3 -m tools.inv_checking_tool --help >/dev/null)
      shift 2
      ;;
    --jar)
      local_jar="${2:?provide the path to tla2tools.jar}"
      shift 2
      ;;
    --trace-dir)
      trace_dir="${2:?provide a new trace directory}"
      shift 2
      ;;
    *)
      echo "Usage: $0 [--jar PATH] [--specular PATH] [--trace-dir NEW_DIR]" >&2
      exit 2
      ;;
  esac
done

TLA2TOOLS_VERSION="${TLA2TOOLS_VERSION:-1.7.4}"
# SHA256 of the tla2tools.jar attached to the v1.7.4 GitHub release — the
# latest STABLE (non-prerelease) tlaplus release. Its asset has been immutable
# since 2024-08-08. Do NOT move this to v1.8.0: that tag is marked prerelease
# and the tlaplus project re-uploads its assets on every master push (the jar
# manifest carries a build date), so a v1.8.0 pin drifts daily and the job
# fails at this checksum step on unrelated PRs (#3685, #3723, then again the
# same afternoon). The pin stays so an UNEXPECTED artifact still fails loudly
# rather than silently running arbitrary downloaded code.
# Verified before pinning: manifest Main-class tlc2.TLC, Implementation-Title
# "TLA+ Tools", Implementation-Vendor "Microsoft Corp.", Implementation-Version
# "2.0 2024-08-08", X-Git-ShortRevision 5a47802, tlc2/TLC.class present,
# 2274532 bytes, downloaded from the official tlaplus/tlaplus v1.7.4 release
# URL; every green and negative config in this script passes on it.
TLA2TOOLS_SHA256="${TLA2TOOLS_SHA256:-936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88}"

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SPECS_DIR="${REPO_ROOT}/docs/rfc/specs"
WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR}"' EXIT
# TLC extracts standard modules such as Naturals.tla into java.io.tmpdir.
# Concurrent runs can otherwise read another JVM's partially written module.
mkdir "${WORK_DIR}/java-tmp"
JAR="${WORK_DIR}/tla2tools.jar"
if [[ -n "${trace_dir}" ]]; then
  mkdir -m 700 -- "${trace_dir}"
  trace_dir="$(cd "${trace_dir}" && pwd)"
else
  trace_dir="${WORK_DIR}"
fi

if [[ -n "${local_jar}" ]]; then
  cp -- "${local_jar}" "${JAR}"
else
  echo "Downloading tla2tools ${TLA2TOOLS_VERSION}..."
  curl -fsSL --retry 3 --retry-delay 2 --retry-all-errors -o "${JAR}" \
    "https://github.com/tlaplus/tlaplus/releases/download/v${TLA2TOOLS_VERSION}/tla2tools.jar"
fi

echo "Verifying checksum..."
if command -v sha256sum >/dev/null 2>&1; then
  echo "${TLA2TOOLS_SHA256}  ${JAR}" | sha256sum -c -
else
  actual="$(shasum -a 256 "${JAR}" | awk '{print $1}')"
  if [[ "${actual}" != "${TLA2TOOLS_SHA256}" ]]; then
    echo "checksum mismatch: got ${actual}, want ${TLA2TOOLS_SHA256}" >&2
    exit 1
  fi
fi

# Copy the specs into the work dir and run TLC there, so its output (states/,
# error-trace *_TTrace_* files) never lands in the tracked docs/rfc/specs/.
cp "${SPECS_DIR}"/*.tla "${SPECS_DIR}"/*.cfg "${WORK_DIR}/"

# tlc runs one config from the isolated work dir; returns non-zero on an
# invariant violation or error. A failed parse can leave TLC's default
# timestamp directory behind. Give each config its own state directory so
# the next check can start even in the same second.
tlc() {
  ( cd "${WORK_DIR}" && java -Djava.io.tmpdir="${WORK_DIR}/java-tmp" -XX:+UseParallelGC -jar "${JAR}" -deadlock -metadir "states-${1%.cfg}" -config "$1" "$2" )
}

fail=0

summarize_violation() {
  local log="$1"
  if [[ -n "${specular}" ]] && grep -Eq "Invariant .* is violated" "${log}"; then
    if ! (cd "${specular}" && python3 -m tools.inv_checking_tool "${log}" --summary); then
      echo "FAIL: Specular could not read ${log}" >&2
      fail=1
    fi
  fi
}

# Read each model's controls as data. A new model needs no runner edit.
negative_controls=()
for checks in "${SPECS_DIR}"/*.checks; do
  model="${checks##*/}"
  model="${model%.checks}"
  while IFS= read -r pair || [[ -n "${pair}" ]]; do
    if [[ ! "${pair}" =~ ^[a-zA-Z0-9_]+-[a-zA-Z0-9_-]+:[a-zA-Z0-9_]+$ ||
          "${pair%%-*}" != "${model}" ]]; then
      echo "FAIL: invalid negative control in ${checks}: ${pair}" >&2
      exit 1
    fi
    negative_controls+=("${pair}")
  done < "${checks}"
done

# Every model has a positive configuration with the same base name.
for model in "${WORK_DIR}"/*.tla; do
  spec="${model##*/}"
  cfg="${spec%.tla}.cfg"
  echo "=== TLC (must pass): ${cfg} ==="
  if tlc "${cfg}" "${spec}" 2>&1 | tee "${trace_dir}/${cfg}.out"; then
    echo "PASS: ${cfg}"
  else
    echo "FAIL: ${cfg} reported an error but was expected to pass" >&2
    fail=1
    summarize_violation "${trace_dir}/${cfg}.out"
  fi
done

# Each negative control must fail on the named invariant.
for pair in "${negative_controls[@]}"; do
  cfg="${pair%%:*}.cfg"
  spec="${pair%%-*}.tla"
  invariant="${pair##*:}"
  echo "=== TLC (must FAIL): ${cfg} ==="
  neg_out="${trace_dir}/${cfg}.out"
  if [[ -e "${neg_out}" ]]; then
    echo "FAIL: duplicate control for ${cfg}" >&2
    exit 1
  fi
  if tlc "${cfg}" "${spec}" >"${neg_out}" 2>&1; then
    echo "FAIL: ${cfg} passed but MUST fail (its guard is not being exercised)" >&2
    cat "${neg_out}" >&2
    fail=1
  elif grep -Fq "Invariant ${invariant} is violated" "${neg_out}"; then
    echo "PASS: ${cfg} failed as expected:"
    grep -E "Invariant .* is violated" "${neg_out}" || true
  else
    echo "FAIL: ${cfg} did not violate ${invariant}" >&2
    cat "${neg_out}" >&2
    fail=1
  fi
  summarize_violation "${neg_out}"
done

# The trace directory is new for each run. A missing log means a config
# was never executed, for example a negative control missing from the list.
for config in "${WORK_DIR}"/*.cfg; do
  cfg="${config##*/}"
  if [[ ! -s "${trace_dir}/${cfg}.out" ]]; then
    echo "FAIL: no TLC result for ${cfg}" >&2
    fail=1
  fi
done

if [[ "${fail}" -ne 0 ]]; then
  echo "TLC model check FAILED" >&2
  exit 1
fi
echo "TLC model check OK: all green configs pass, the negative configs fail as designed."
