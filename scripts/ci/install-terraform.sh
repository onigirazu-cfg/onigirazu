#!/usr/bin/env bash
# Puts a fixed Terraform on the PATH of the job. hashicorp/setup-terraform asks
# for the list of all versions first, and the job fails when that list is down.
# A new version needs its linux_amd64 line from
# https://releases.hashicorp.com/terraform/<version>/terraform_<version>_SHA256SUMS
set -euo pipefail

VERSION=1.17.3
SHA256=c020da3e2b9e6ab1484119034bfe4233aa2b1669fc10e2455edded020ccd0510

# the tool cache stays on the runner between jobs
dir="${RUNNER_TOOL_CACHE:-$RUNNER_TEMP}/onigirazu-terraform/$VERSION-$SHA256"
if [ ! -x "$dir/terraform" ]; then
  work="$(mktemp -d)"
  trap 'rm -rf "$work"' EXIT
  curl -fsSL --retry 5 --retry-all-errors --connect-timeout 20 --max-time 300 -o "$work/terraform.zip" \
    "https://releases.hashicorp.com/terraform/$VERSION/terraform_${VERSION}_linux_amd64.zip"
  echo "$SHA256  $work/terraform.zip" | sha256sum -c -
  if command -v unzip > /dev/null; then
    unzip -q "$work/terraform.zip" terraform -d "$work"
  else
    python3 -m zipfile -e "$work/terraform.zip" "$work"
  fi
  chmod 755 "$work/terraform"
  mkdir -p "$dir"
  # complete under its name at once: another job may look at the same time
  cp "$work/terraform" "$dir/terraform.$$"
  mv "$dir/terraform.$$" "$dir/terraform"
fi
"$dir/terraform" version
echo "$dir" >> "$GITHUB_PATH"
