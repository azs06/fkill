#!/usr/bin/env bash
# Build and install the `fkill` command (a folder cleanup TUI inspired by
# npkill) so it can be run from anywhere.
set -euo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

echo "==> Building & installing fkill…"
( cd "$DIR" && go install ./cmd/fkill )

BIN="$(go env GOBIN)"
[ -z "$BIN" ] && BIN="$(go env GOPATH)/bin"

echo "==> Installed: $BIN/fkill"
case ":$PATH:" in
  *":$BIN:"*)
    echo "==> $BIN is on your PATH."
    echo "    Run it from anywhere:  fkill        (analyzes the current directory)"
    echo "                            fkill PATH   (analyzes any folder)"
    ;;
  *)
    echo "==> WARNING: $BIN is not on your PATH. Add this to ~/.zshrc:"
    echo "      export PATH=\"$BIN:\$PATH\""
    ;;
esac
