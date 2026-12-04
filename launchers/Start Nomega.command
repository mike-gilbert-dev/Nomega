#!/bin/sh
# macOS: double-click to start Nomega. Picks the launcher that
# matches this Mac's processor (Apple Silicon or Intel).
cd "$(dirname "$0")" || exit 1
if [ "$(uname -m)" = "arm64" ]; then
  exec ./nomega-mac-apple-silicon "$@"
else
  exec ./nomega-mac-intel "$@"
fi
