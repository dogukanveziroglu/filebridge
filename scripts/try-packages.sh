#!/usr/bin/env bash
# Makes the files of a release for one system, twice, and installs them, for the CI. It changes the computer that it runs on.
set -euo pipefail
cd "$(dirname "$0")/.."
[ -n "${GITHUB_ACTIONS:-}" ] || { echo "try-packages.sh: this installs things, so it runs only on a computer of the CI" >&2 && exit 1; }
work=$(mktemp -d)
export SYSTEMS=linux/amd64 SCREENS=ready
FILES=file://$work/one scripts/release.sh 0.0.1 "$work/one"
git tag v0.0.0 # as in the copy of somebody who has made a release before
(umask 077 && FILES=file://$work/one scripts/release.sh 0.0.1 "$work/two" >/dev/null)
diff "$work/one/SHA256SUMS" "$work/two/SHA256SUMS" # the same source gives the same bytes

sudo dpkg --install "$work"/one/*.deb
filebridge version | grep '^filebridge 0.0.1$'
man --warnings filebridge >"$work/page" 2>"$work/warnings"
cat "$work/warnings"
grep -q 'filebridge connections add' "$work/page"
[ ! -s "$work/warnings" ]
filebridge licences | cmp - /usr/share/doc/filebridge/LICENCES.txt
export FILEBRIDGE_HOME=$work/home
filebridge init --key-file "$work/key"
filebridge engine start
sudo dpkg --install "$work"/one/*.deb | grep 'goes on with the version from before'
filebridge status | grep 'Warning: filebridge was updated or installed again'
filebridge engine stop
sudo dpkg --remove filebridge | grep 'filebridge was removed'
[ ! -e /usr/bin/filebridge ]

# Homebrew takes formulas only from a tap, which is a folder with a repository.
eval "$(/home/linuxbrew/.linuxbrew/bin/brew shellenv)"
export HOMEBREW_NO_AUTO_UPDATE=1 HOMEBREW_NO_INSTALL_CLEANUP=1 HOMEBREW_NO_ANALYTICS=1
brew tap-new --no-git try/packages
cp "$work/one/filebridge.rb" "$(brew --repository try/packages)/Formula/filebridge.rb"
brew install try/packages/filebridge
"$(brew --prefix)/bin/filebridge" version | grep '^filebridge 0.0.1$' # "brew style" and "brew test" would get their tools from the network first
jq -e '.version == "0.0.1"' "$work/one/filebridge.json"
