#!/bin/bash
set -euo pipefail

cd "$(dirname "$0")/.."
exec go tool mygo build -o build/release "$@"
