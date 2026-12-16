#!/bin/sh
# Installs gitsi on Linux or macOS, or updates it, in ~/.local/bin and without root:
#   curl -fsSL https://github.com/ShizukaJiku/gitsi/releases/latest/download/install.sh | sh
# A given version: curl ... | GITSI_VERSION=3.8.0 sh
set -eu

fail() {
  echo "gitsi: $1" >&2
  exit 1
}

# everything is in a function called at the end: a download cut half-way runs nothing
main() {
  releases='https://github.com/ShizukaJiku/gitsi/releases'
  dir="$HOME/.local/bin"

  case "$(uname -s)" in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) fail "this script is for Linux and macOS, not $(uname -s)" ;;
  esac
  case "$(uname -m)" in
    x86_64 | amd64) arch=amd64 ;;
    arm64 | aarch64) arch=arm64 ;;
    *) fail "there is no build for this processor ($(uname -m))" ;;
  esac

  mkdir -p "$dir"
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp" "$dir/.gitsi-new"' EXIT

  if [ -n "${GITSI_VERSION:-}" ]; then
    from="$releases/download/v${GITSI_VERSION#v}"
  else
    from="$releases/latest/download"
  fi
  curl -fsSL "$from/SHA256SUMS.txt" -o "$tmp/SHA256SUMS.txt" || fail "could not download $from/SHA256SUMS.txt"
  line=$(grep -E "^[0-9a-f]{64}  gitsi-[0-9A-Za-z.+-]+-$os-$arch\.tar\.gz\$" "$tmp/SHA256SUMS.txt" | head -n 1) || true
  [ -n "$line" ] || fail "$from has no gitsi for $os $arch"
  want=${line%% *}
  name=${line##* }
  version=${name#gitsi-}
  version=${version%-"$os"-"$arch".tar.gz}

  echo "Downloading gitsi $version ($os $arch)..."
  # by its version, not 'latest': a release published right now would not match the sums already read
  curl -fsSL "$releases/download/v$version/$name" -o "$tmp/$name" || fail "could not download $name"
  if command -v sha256sum >/dev/null 2>&1; then
    got=$(sha256sum "$tmp/$name")
  else
    got=$(shasum -a 256 "$tmp/$name")
  fi
  got=${got%% *}
  [ "$got" = "$want" ] || fail "the SHA256 of $name does not match: expected $want, got $got. Nothing was installed"

  tar -xzf "$tmp/$name" -C "$tmp" gitsi
  cp "$tmp/gitsi" "$dir/.gitsi-new" # in its folder, so that the rename below replaces a running gitsi at once
  chmod 755 "$dir/.gitsi-new"
  says=$("$dir/.gitsi-new" version) || fail "the downloaded gitsi does not run here. Nothing was installed"
  mv -f "$dir/.gitsi-new" "$dir/gitsi"

  echo "Installed: $says"
  echo "           $dir/gitsi"
  first=$(command -v gitsi || true)
  if [ -z "$first" ]; then
    echo "Add it to your PATH, in your shell's profile: export PATH=\"\$HOME/.local/bin:\$PATH\""
  elif [ "$first" != "$dir/gitsi" ]; then
    echo "Warning: another gitsi comes first in the PATH, and it is the one that runs: $first" >&2
  fi
}

main
