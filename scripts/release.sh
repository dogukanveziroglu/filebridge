#!/usr/bin/env bash
# Makes all files of a release, on Linux:
#
#	scripts/release.sh VERSION OUT
#
# VERSION is like 1.2.3 or 1.2.3-rc1, and OUT a folder that is not there yet. Nothing is published: see docs/release.md. The
# same commit gives the same bytes, on every computer. These variables change what it does:
#
#	SYSTEMS   only these, such as "linux/amd64 windows/amd64"; the formulas for Homebrew and Scoop have zeros for the others then
#	FILES     the address below which the formulas find the archives, if it is not that of the release at GitHub
#	SCREENS   "ready" if somebody has built the screens into ui/dist already
#	NFPM      the program that makes DEB and RPM, if it was downloaded already
set -euo pipefail
cd "$(dirname "$0")/.."
fail() { echo "release.sh: $*" >&2 && exit 1; }

[ $# = 2 ] || fail "use: scripts/release.sh VERSION OUT"
version=$1 number='(0|[1-9][0-9]*)'
export LC_ALL=C # or [0-9] has other signs too, such as ³
[[ $version =~ ^$number\.$number\.$number(-(alpha|beta|rc)$number)?$ ]] || fail "$version is no version like 1.2.3 or 1.2.3-rc1"
[ ! -e "$2" ] || fail "$2 is there already"
[ -z "$(git status --porcelain --untracked-files=normal)" ] || fail "there are changes that are in no commit"
mkdir -p "$2"
out=$(cd "$2" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
nfpm=${NFPM:-}
[ -z "$nfpm" ] || nfpm=$(realpath "$nfpm")
umask 022

# A copy with this commit and nothing else. A file that git ignores would get into the program here, and Go writes a version into it that depends on
# the tags of the repository, and on whether OUT is in there.
git -c advice.detachedHead=false clone --quiet --no-local --depth 1 --no-tags --config core.autocrlf=false "$PWD" "$work/source"
if [ "${SCREENS:-}" = ready ]; then cp -R ui/dist "$work/source/ui/dist"; fi
cd "$work/source"

page=https://github.com/dogukanveziroglu/filebridge
all="linux/amd64 linux/arm64 darwin/arm64 darwin/amd64 windows/amd64 windows/arm64"
systems=${SYSTEMS:-$all}
files=${FILES:-$page/releases/download/v$version}
licence=$(cat packaging/licence) # the one place that says which one filebridge has

# Everything that could make other bytes on another computer.
SOURCE_DATE_EPOCH=$(git log -1 --format=%ct)
date=$(git log -1 --format=%cI)
GOTOOLCHAIN=go$(awk '/^go / { print $2 }' go.mod)
export SOURCE_DATE_EPOCH GOTOOLCHAIN CGO_ENABLED=0 GOFLAGS=-trimpath GOWORK=off TZ=UTC
export GOENV=off # what somebody has set with "go env -w", such as a GOAMD64 with which the program does not start on older computers
unset GOAMD64 GOARM64 GOEXPERIMENT GOFIPS140 GOOS GOARCH

# nfpm (MIT, since 2018, by the makers of GoReleaser) writes DEB and RPM. Only its files get into a package, and nothing of it itself.
if [ -z "$nfpm" ] && [[ $systems == *linux/* ]]; then
	case $(uname -m) in
	x86_64) name=Linux_x86_64 sum=494554fc9105c0bcea5c5e8e6cb9b4ac155ff5b22f27501c9e9e8d8803ca1c15 ;;
	aarch64) name=Linux_arm64 sum=c8fbda66464c76d0dff238ac6edbca5d818c14b333a10611f7dd9a492b7cefde ;;
	*) fail "there is no nfpm for this computer" ;;
	esac
	curl -fsSL --retry 5 --max-time 300 -o "$work/nfpm.tar.gz" "https://github.com/goreleaser/nfpm/releases/download/v2.49.2/nfpm_2.49.2_$name.tar.gz"
	echo "$sum *$work/nfpm.tar.gz" | sha256sum -c --quiet
	tar -xzf "$work/nfpm.tar.gz" -C "$work" nfpm
	nfpm=$work/nfpm
fi

if [ "${SCREENS:-}" != ready ]; then
	(cd ui && npm ci --ignore-scripts --no-audit --no-fund && npm run build)
fi
go generate ./internal/webui
go build -o "$work/release" ./internal/release
flags="-s -w -X github.com/dogukanveziroglu/filebridge/internal/engine.Version=$version"
# The one for this computer comes first, because it says what is in the help of all.
here=$(go env GOHOSTOS)/$(go env GOHOSTARCH)
"$work/release" licences "$here" "$version" "$work/licences.txt"
go build -ldflags "$flags" -o "$work/filebridge" ./cmd/filebridge

# fill puts values in the place of the words between @ signs. A word that nobody has filled in is a mistake.
values=("VERSION=$version" "PAGE=$page" "FILES=$files" "DATE=$date" "LICENCE=$licence")
if [ "$licence" = none ]; then
	values+=("LICENCE_FOR_RUBY=:cannot_represent" "LICENCE_OR_UNKNOWN=Unknown"
		"MISSING=**filebridge has no licence yet, so nobody may hand it on. Do not publish this.** See docs/release.md.")
else
	values+=("LICENCE_FOR_RUBY=\"$licence\"" "LICENCE_OR_UNKNOWN=$licence" "MISSING=The programs are not signed for macOS and Windows, see README.txt in the archives.")
fi
fill() { # TEMPLATE [NAME=VALUE...]
	local text value
	text=$(cat "$1")
	shift
	for value in "$@" "${values[@]}"; do text=${text//"@${value%%=*}@"/"${value#*=}"}; done
	[[ ! $text =~ @[A-Za-z_0-9]+@ ]] || fail "nobody has filled in ${BASH_REMATCH[0]}"
	printf '%s\n' "$text"
}

for system in $systems; do
	os=${system%/*} arch=${system#*/}
	name=filebridge-$version-$os-$arch
	tree=$work/$name
	echo "$name"
	mkdir -p "$tree"
	"$work/release" licences "$system" "$version" "$tree/LICENCES.txt"
	program=$tree/bin/filebridge unsigned='' stays="    ~/.config/filebridge and ~/.local/state/filebridge, and the keyring" begin="  Put the folders bin and share into ~/.local, or run bin/filebridge where it is.
  This starts it, and opens its screens in the browser:
    filebridge ui --start
  A server as a folder needs the package fuse3 of your system."
	case $os in
	windows)
		program=$tree/filebridge.exe stays="    %LOCALAPPDATA%\\filebridge"
		begin="  Put this folder where it can stay, and open a terminal in it. This starts it, and
  opens its screens in the browser. All commands begin with .\\ there, unless the
  folder is in your PATH:
    .\\filebridge ui --start
  A server as a drive needs WinFsp - Windows File System Proxy, Copyright (C)
  Bill Zissimopoulos: https://github.com/winfsp/winfsp"
		unsigned="
This program is not signed. Windows says so when you start it for the first time
from the Explorer: choose \"More info\" and then \"Run anyway\", if you have
compared its checksum with SHA256SUMS.
"
		;;
	darwin)
		stays="    ~/Library/Application Support/filebridge, and the keychain"
		begin="  Put bin/filebridge into a folder of your PATH, such as /usr/local/bin, and share
  beside that folder. This starts it, and opens its screens in the browser:
    filebridge ui --start"
		unsigned="
This program is not signed by a developer that Apple knows. If a browser has
downloaded it, macOS may refuse to start it. Compare its checksum with
SHA256SUMS first, and then run this:
  xattr -d com.apple.quarantine bin/filebridge
Homebrew does not need that.
"
		;;
	esac
	mkdir -p "$(dirname "$program")"
	if [ "$system" = "$here" ]; then cp "$work/filebridge" "$program"; else GOOS=$os GOARCH=$arch go build -ldflags "$flags" -o "$program" ./cmd/filebridge; fi
	fill packaging/README.txt "SYSTEM=$system" "BEGIN=$begin" "STAYS=$stays" "UNSIGNED=$unsigned" >"$tree/README.txt"
	if [ "$licence" != none ]; then cp LICENSE "$tree/LICENSE"; fi
	if [ "$os" = windows ]; then
		"$work/release" pack "$out/$name.zip" "$tree"
		continue
	fi

	share=$tree/share
	mkdir -p "$share/man/man1" "$share/bash-completion/completions" "$share/zsh/site-functions" "$share/fish/vendor_completions.d"
	"$work/filebridge" manual >"$share/man/man1/filebridge.1"
	# The program has to show the same licences that lie beside it.
	if [ "$system" = "$here" ]; then "$program" licences | cmp - "$tree/LICENCES.txt"; fi
	"$work/filebridge" completion bash >"$share/bash-completion/completions/filebridge"
	"$work/filebridge" completion zsh >"$share/zsh/site-functions/_filebridge"
	"$work/filebridge" completion fish >"$share/fish/vendor_completions.d/filebridge.fish"
	if [ "$os" = linux ]; then
		mkdir -p "$share/applications" "$share/icons/hicolor/scalable/apps"
		cp packaging/filebridge.desktop "$share/applications/filebridge.desktop"
		cp ui/public/favicon.svg "$share/icons/hicolor/scalable/apps/filebridge.svg"
	fi
	"$work/release" pack "$out/$name.tar.gz" "$tree"
	if [ "$os" = linux ]; then
		"$work/release" gzip "$share/man/man1/filebridge.1"
		find "$tree" -exec touch -d "@$SOURCE_DATE_EPOCH" {} +
		fill packaging/changelog.yaml "PACKAGED=${version/-/\~}-1" >"$work/changelog.yaml" # both sort 1.2.3~rc1 before 1.2.3
		# Debian looks for the licence of the program itself here, and wants no whole texts that several packages have.
		{
			echo "filebridge, $page"
			echo "Copyright (C) ${date%%-*} dogukanveziroglu"
			echo
			sed -n '3,/^This is the software of others/p' "$tree/LICENCES.txt" | sed '$d'
			echo "The software of others in it, with all terms: /usr/share/doc/filebridge/LICENCES.txt, and \"filebridge licences\"."
		} >"$work/copyright"
		touch -d "@$SOURCE_DATE_EPOCH" "$work/copyright"
		fill packaging/nfpm.yaml "ARCH=$arch" "TREE=$tree" "COPYRIGHT=$work/copyright" "CHANGES=$work/changelog.yaml" >"$work/nfpm.yaml"
		makers=() # not with the usual names of packages, because GitHub changes the ~ in them
		for kind in deb rpm; do
			"$nfpm" package --config "$work/nfpm.yaml" --packager $kind --target "$out/$name.$kind" >/dev/null &
			makers+=($!)
		done
		for maker in "${makers[@]}"; do wait "$maker"; done
	fi
done

fill packaging/notes.md >"$work/notes.md"
sums=()
for system in $all; do
	archive=$(echo "$out/filebridge-$version-${system/\//-}".*[pz])
	sum=0000000000000000000000000000000000000000000000000000000000000000
	if [ -f "$archive" ]; then sum=$(sha256sum "$archive" | cut -d' ' -f1); fi
	sums+=("SUM_${system/\//_}=$sum")
done
fill packaging/filebridge.rb "${sums[@]}" >"$out/filebridge.rb"
fill packaging/filebridge.json "${sums[@]}" >"$out/filebridge.json"
(cd "$out" && sha256sum -- * >"$work/SHA256SUMS")
cp "$work/SHA256SUMS" "$work/notes.md" "$out/"

echo
ls -l "$out" | awk 'NR > 1 { print $5, $9 }' | column -t
if [ "$licence" = none ]; then
	echo
	echo "NOT READY TO BE PUBLISHED: filebridge has no licence. Put its text into LICENSE and its name into packaging/licence, see docs/release.md."
fi
[ "$systems" = "$all" ] || echo "NOT READY TO BE PUBLISHED: these are not all systems."
echo "The programs for macOS and Windows are not signed."
