#!/usr/bin/env bash
# install-oscar-im.test.sh: Offline unit tests for install-oscar-im.sh.
#
# Usage: ./install-oscar-im.test.sh
# Stubs 'go' in an isolated temp HOME/PATH and verifies atomic binary install, PATH profile
# idempotency for bash and zsh, and propagation of go build failures.
set -euo pipefail

# Create an isolated workspace and fake 'go' binary that logs invocation arguments.
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT
mkdir -p "$TMP_DIR/bin" "$TMP_DIR/home"
cat > "$TMP_DIR/bin/go" << 'FAKE_GO'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$PWD" "$*" > "$GO_LOG"
[[ "${FAKE_GO_FAIL:-}" != 1 ]] || exit 23
while (($#)); do
  if [[ "$1" == -o ]]; then
    printf 'fake oscar-im binary\n' > "$2"
    exit 0
  fi
  shift
done
exit 24
FAKE_GO
chmod +x "$TMP_DIR/bin/go"
export PATH="$TMP_DIR/bin:$PATH" HOME="$TMP_DIR/home" GO_LOG="$TMP_DIR/go.log"
export SHELL=/bin/bash

# Verify default bash install builds from src/, installs executable binary, and updates ~/.bashrc once.
if "$SCRIPT_DIR/install-oscar-im.sh" > "$TMP_DIR/output"; then
    :
else
    echo "installer failed unexpectedly" >&2
    exit 1
fi
[[ "$(sed -n '1p' "$GO_LOG")" == "$SCRIPT_DIR/../../src" ]] || [[ "$(sed -n '1p' "$GO_LOG")" == "$(cd "$SCRIPT_DIR/../../src" && pwd)" ]]
grep -q -- '-o '"$TMP_DIR/home/.local/bin/.oscar-im." "$GO_LOG"
[[ "$(cat "$TMP_DIR/home/.local/bin/oscar-im")" == 'fake oscar-im binary' ]]
[[ -x "$TMP_DIR/home/.local/bin/oscar-im" ]]
grep -Fq 'export PATH="$HOME/.local/bin:$PATH"' "$HOME/.bashrc"
"$SCRIPT_DIR/install-oscar-im.sh" > /dev/null
[[ "$(grep -Fc 'export PATH="$HOME/.local/bin:$PATH"' "$HOME/.bashrc")" == 1 ]]

# Verify zsh profile update when SHELL=/bin/zsh.
export SHELL=/bin/zsh
"$SCRIPT_DIR/install-oscar-im.sh" > /dev/null
grep -Fq 'export PATH="$HOME/.local/bin:$PATH"' "$HOME/.zshrc"

# Verify unset SHELL succeeds (bash may populate it from passwd) and empty SHELL falls back to ~/.profile.
env -u SHELL "$SCRIPT_DIR/install-oscar-im.sh" > /dev/null
SHELL="" "$SCRIPT_DIR/install-oscar-im.sh" > /dev/null
grep -Fq 'export PATH="$HOME/.local/bin:$PATH"' "$HOME/.profile"

# Verify empty --install-dir is rejected and trailing slash is normalized.
if "$SCRIPT_DIR/install-oscar-im.sh" --install-dir "" > /dev/null 2>&1; then
    echo "installer accepted empty --install-dir" >&2
    exit 1
fi
"$SCRIPT_DIR/install-oscar-im.sh" --install-dir "$TMP_DIR/custom/" > /dev/null
[[ -x "$TMP_DIR/custom/oscar-im" ]]

# Verify non-zero exit code from 'go build' propagates without being swallowed.
export SHELL=/bin/bash FAKE_GO_FAIL=1
if "$SCRIPT_DIR/install-oscar-im.sh" > /dev/null 2>&1; then
    echo "installer swallowed go build failure" >&2
    exit 1
else
    status=$?
    [[ "$status" == 23 ]]
fi
echo "installer tests passed"
