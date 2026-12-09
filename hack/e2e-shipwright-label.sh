#!/usr/bin/env bash
# Reports whether the Go test files under the given path declare a Ginkgo
# "shipwright" label. Newlines are collapsed before matching so multiline
# Label(...) calls are detected, matching Ginkgo's actual label semantics.
#
# Usage: e2e-shipwright-label.sh [path]   (default: e2e-tests/tests)
# Exit: 0 when a label is found, 1 when none, 2 on path errors.
set -euo pipefail

path="${1:-e2e-tests/tests}"
if [[ ! -e "$path" ]]; then
  echo "path not found: $path" >&2
  exit 2
fi

while IFS= read -r -d '' file; do
  if tr '\n' ' ' < "$file" | grep -Eqi 'Label\([^)]*shipwright'; then
    exit 0
  fi
done < <(find "$path" -name '*_test.go' -print0)

exit 1
