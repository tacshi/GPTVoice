#!/bin/bash
set -euo pipefail

# MyGo retries -1005, but CloudKit ticket lookup can also transiently return
# -1000. Retry that lookup on the same artifact without resubmitting it.
if [[ ${1:-} != stapler || ${2:-} != staple ]]; then
    exec "$GPTVOICE_XCRUN" "$@"
fi

for delay in 2 4 8 16 0; do
    status=0
    output=$("$GPTVOICE_XCRUN" "$@" 2>&1) || status=$?
    printf '%s\n' "$output"
    if [[ $status != 68 || $delay == 0 ||
          $output != *'NSURLErrorDomain Code=-1000 '* ||
          $output != *'https://api.apple-cloudkit.com/database/1/com.apple.gk.ticket-delivery/'* ]]; then
        exit "$status"
    fi
    sleep "$delay"
done
