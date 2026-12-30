#!/usr/bin/env bash
# install-oscar-im.sh: Build the oscar-im CLI from source and install it locally.
#
# Usage: ./install-oscar-im.sh [--install-dir DIR] [--help]
# Defaults to ~/.local/bin and appends a PATH export to ~/.bashrc, ~/.zshrc, or ~/.profile.
# Key env vars: HOME, SHELL (used to select the default install path and shell profile).
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
INSTALL_DIR="$HOME/.local/bin"

# Print CLI usage instructions to stdout.
usage() {
    cat << 'USAGE'
Usage: install-oscar-im.sh [--install-dir DIR] [--help]

Builds the oscar-im CLI from this checkout and installs it in ~/.local/bin.
--install-dir is intended for isolated installs and testing.
USAGE
}

# Parse CLI arguments.
while (($#)); do
    case "$1" in
        --install-dir)
            [[ $# -ge 2 && -n "$2" ]] || {
                echo "--install-dir requires a non-empty directory" >&2
                exit 2
            }
            INSTALL_DIR="$2"
            while [[ "$INSTALL_DIR" != "/" && "$INSTALL_DIR" == */ ]]; do
                INSTALL_DIR="${INSTALL_DIR%/}"
            done
            shift 2
            ;;
        --help | -h)
            usage
            exit 0
            ;;
        *)
            echo "Unknown argument: $1" >&2
            usage >&2
            exit 2
            ;;
    esac
done

# Choose the shell profile file to update for default ~/.local/bin installs.
SHELL_PATH="${SHELL:-}"
case "${SHELL_PATH##*/}" in
    bash) PROFILE="$HOME/.bashrc" ;;
    zsh) PROFILE="$HOME/.zshrc" ;;
    *) PROFILE="$HOME/.profile" ;;
esac

# Build into a temp file inside INSTALL_DIR so installation is atomic on the same filesystem.
mkdir -p "$INSTALL_DIR"
BUILD_OUTPUT="$(mktemp "$INSTALL_DIR/.oscar-im.XXXXXX")"
trap 'rm -f "$BUILD_OUTPUT"' EXIT
(cd "$REPO_ROOT/src" && go build -o "$BUILD_OUTPUT" ./cmd/oscar-im)
chmod 0755 "$BUILD_OUTPUT"
mv -f "$BUILD_OUTPUT" "$INSTALL_DIR/oscar-im"

# Idempotently add ~/.local/bin to PATH in the detected shell profile.
PATH_LINE='export PATH="$HOME/.local/bin:$PATH"'
if [[ "$INSTALL_DIR" == "$HOME/.local/bin" ]]; then
    touch "$PROFILE"
    if ! grep -Fqx "$PATH_LINE" "$PROFILE"; then
        printf '\n%s\n' "$PATH_LINE" >> "$PROFILE"
    fi
fi

echo "Installed oscar-im at $INSTALL_DIR/oscar-im"
if [[ "$INSTALL_DIR" == "$HOME/.local/bin" ]]; then
    echo "PATH entry is in $PROFILE. Run 'source $PROFILE' or open a new shell to use oscar-im."
else
    echo "Add $INSTALL_DIR to PATH in your shell configuration to use oscar-im."
fi
