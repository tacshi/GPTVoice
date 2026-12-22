#!/usr/bin/env bash
# Builds GPTVoice's release installers for macOS and Windows.
#
#   scripts/build-release.sh                  # macOS and Windows, the version in mygo.json
#   scripts/build-release.sh 0.2.0            # another version
#   scripts/build-release.sh --mac            # macOS only
#   scripts/build-release.sh --win            # Windows only
#   scripts/build-release.sh --arch arm64     # only some: arm64, x64, universal
#   scripts/build-release.sh --skip-notarize  # macOS signed, not notarized (faster)
#   scripts/build-release.sh -sign -          # ad-hoc local macOS build
#   scripts/build-release.sh -o out           # another output directory
#   scripts/build-release.sh 0.2.0 --upload   # upload to a draft GitHub release
#   scripts/build-release.sh --changelog f.md # notes from f.md, not CHANGELOG.md
#   scripts/build-release.sh --allow-unsigned # let --upload take unnotarized macOS builds
#
# The installers go to build/release: GPTVoice-<version>-{arm64,x64,universal}.dmg
# for macOS (Apple silicon, Intel, universal) and
# GPTVoice-<version>-{x64,arm64}-setup.exe for Windows, beside a folder per
# platform with the app. --arch picks among each platform's targets: universal
# is macOS only, so --arch universal alone builds macOS only.
#
# --upload, once every installer is built and every disk image notarized, puts
# the installers, signed update archives/deltas, SHA256SUMS, and update
# manifests (update-<target>.json) in the draft release v<version> of
# tacshi/GPTVoice with gh, before moving the installers to build/release: on
# GitHub they keep MyGo's names, gptvoice-<version>-<arch>.dmg
# (gptvoice-<version>.dmg for universal), gptvoice-setup-<version>-<arch>.exe,
# gptvoice-<version>-<target>.tar.gz, optional .delta files, and
# update-<target>.json. A release that is published already is refused, as is a
# draft from another commit, a dirty working tree, or -o inside the checkout
# outside what git ignores.
#
# Updates: signs archives, deltas, and manifests with MYGO_UPDATER_PRIVATE_KEY,
# or the key file at GPTVOICE_UPDATER_KEY_FILE (defaulting to
# ~/Library/Application Support/mygo/update-keys/GPTVoice/mygo-update.key).
# --upload requires the signing key so installed copies can auto-update.
#
# macOS: signs with DEVELOPER_ID_APPLICATION, or the keychain's sole Developer
# ID Application identity, and notarizes with a notarytool keychain profile:
# GPTVOICE_NOTARY_PROFILE, then LEAFLET_NOTARY_PROFILE, then "Leaflet".
#
# Windows: needs NSIS (brew install makensis) for the installers.
#
# Paths given to -o and --changelog are relative to where this is run.
# scripts/publish.sh runs this with --changelog, -o, and --upload.
set -euo pipefail
# shellcheck source-path=SCRIPTDIR
source "$(dirname "${BASH_SOURCE[0]}")/lib/release.sh"
cd "$ROOT_DIR"

VERSION=""
MAC=false
WIN=false
ARCHES=()
CUSTOM_PLATFORM=""
IDENTITY="${DEVELOPER_ID_APPLICATION:-}"
NOTARIZE=true
UPLOAD=false
ALLOW_UNSIGNED=false
if [[ "${GPTVOICE_ALLOW_UNSIGNED:-}" == 1 ]]; then ALLOW_UNSIGNED=true; fi
CHANGELOG=""
OUT_DIR="$ROOT_DIR/build/release"
EXTRA_ARGS=()
SKIP_DMG=false
SKIP_INSTALLER=false

while (($#)); do
	case "$1" in
	--mac) MAC=true ;;
	--win) WIN=true ;;
	--arch)
		[[ $# -ge 2 && -n "$2" ]] || die "--arch needs arm64, x64 or universal"
		ARCHES+=("$2")
		shift
		;;
	--arch=*)
		[[ -n "${1#*=}" ]] || die "--arch needs arm64, x64 or universal"
		ARCHES+=("${1#*=}")
		;;
	-platform | --platform)
		[[ $# -ge 2 && -n "$2" ]] || die "$1 needs a value"
		CUSTOM_PLATFORM="$2"
		shift
		;;
	-platform=* | --platform=*)
		CUSTOM_PLATFORM="${1#*=}"
		[[ -n "$CUSTOM_PLATFORM" ]] || die "missing platform"
		;;
	-sign | --sign)
		[[ $# -ge 2 && -n "$2" ]] || die "$1 needs a value"
		IDENTITY="$2"
		shift
		;;
	-sign=* | --sign=*) IDENTITY="${1#*=}" ;;
	-skip-notarize | --skip-notarize) NOTARIZE=false ;;
	-skip-dmg | --skip-dmg)
		SKIP_DMG=true
		EXTRA_ARGS+=("$1")
		;;
	-skip-installer | --skip-installer)
		SKIP_INSTALLER=true
		EXTRA_ARGS+=("$1")
		;;
	--upload) UPLOAD=true ;;
	--allow-unsigned) ALLOW_UNSIGNED=true ;;
	--changelog)
		[[ $# -ge 2 && -n "$2" ]] || die "--changelog needs a file"
		CHANGELOG="$2"
		shift
		;;
	--changelog=*)
		CHANGELOG="${1#*=}"
		[[ -n "$CHANGELOG" ]] || die "--changelog needs a file"
		;;
	-o | --o)
		[[ $# -ge 2 && -n "$2" ]] || die "$1 needs a directory"
		OUT_DIR="$2"
		shift
		;;
	-o=* | --o=*)
		OUT_DIR="${1#*=}"
		[[ -n "$OUT_DIR" ]] || die "missing output directory"
		;;
	-version | --version)
		[[ $# -ge 2 && -n "$2" ]] || die "$1 needs a value"
		[[ -z "$VERSION" ]] || die "one version, please: $VERSION or $2"
		VERSION="${2#v}"
		shift
		;;
	-version=* | --version=*)
		[[ -z "$VERSION" ]] || die "one version, please: $VERSION or ${1#*=}"
		VERSION="${1#*=}"
		VERSION="${VERSION#v}"
		[[ -n "$VERSION" ]] || die "missing version"
		;;
	-max-size | --max-size)
		[[ $# -ge 2 && -n "$2" ]] || die "$1 needs a value"
		EXTRA_ARGS+=("$1" "$2")
		shift
		;;
	-h | --help)
		sed -n '/^set -euo pipefail/q;2,$p' "$0" | sed 's/^# \{0,1\}//'
		exit 0
		;;
	-*) EXTRA_ARGS+=("$1") ;;
	*)
		[[ -z "$VERSION" ]] || die "one version, please: $VERSION or $1"
		VERSION="${1#v}"
		;;
	esac
	shift
done

[[ "$(uname -s)" == "Darwin" ]] || die "releases are built on macOS"
for tool in go python3; do
	command -v "$tool" >/dev/null 2>&1 || die "needs $tool"
done
if $UPLOAD && [[ -z "$VERSION" ]]; then
	die "--upload needs the version to release, as in scripts/build-release.sh 0.2.0 --upload"
fi
[[ -n "$VERSION" ]] || VERSION="$(config_value version)"
check_version "$VERSION"
OUT_DIR="$(abs_path "$OUT_DIR")"
if [[ -n "$CHANGELOG" ]]; then
	CHANGELOG="$(abs_path "$CHANGELOG")"
	[[ -f "$CHANGELOG" ]] || die "no changelog $CHANGELOG"
	CHANGELOG="$(cd "$(dirname "$CHANGELOG")" && pwd)/$(basename "$CHANGELOG")"
fi

PLATFORMS=()
MAC_ARCHES=()
WIN_ARCHES=()
goarch() { if [[ "$1" == x64 ]]; then echo amd64; else echo "$1"; fi; }
arch_label() { if [[ "$1" == amd64 ]]; then echo x64; else echo "$1"; fi; }

if [[ -n "$CUSTOM_PLATFORM" ]]; then
	($MAC || $WIN || ((${#ARCHES[@]} > 0))) && die "use either -platform or --mac/--win/--arch, not both"
	IFS=, read -r -a raw_targets <<<"$CUSTOM_PLATFORM"
	for target in ${raw_targets[@]+"${raw_targets[@]}"}; do
		target="${target#"${target%%[![:space:]]*}"}"
		target="${target%"${target##*[![:space:]]}"}"
		[[ -n "$target" ]] || continue
		PLATFORMS+=("$target")
		case "$target" in
		darwin/*)
			MAC=true
			MAC_ARCHES+=("$(arch_label "${target#darwin/}")")
			;;
		windows/*)
			WIN=true
			WIN_ARCHES+=("$(arch_label "${target#windows/}")")
			;;
		esac
	done
	((${#PLATFORMS[@]} > 0)) || die "missing platform"
else
	PICKED=true
	if ! $MAC && ! $WIN; then
		MAC=true
		WIN=true
		PICKED=false
	fi
	for arch in ${ARCHES[@]+"${ARCHES[@]}"}; do
		case "$arch" in
		arm64 | x64 | amd64 | universal) ;;
		*) die "unknown --arch $arch: arm64, x64 or universal" ;;
		esac
		if [[ "$arch" == amd64 ]]; then arch=x64; fi
		if $MAC; then MAC_ARCHES+=("$arch"); fi
		if $WIN && [[ "$arch" != universal ]]; then WIN_ARCHES+=("$arch"); fi
	done
	if $MAC && ((${#MAC_ARCHES[@]} == 0)); then MAC_ARCHES=(arm64 x64 universal); fi
	if $WIN && ((${#ARCHES[@]} == 0)); then WIN_ARCHES=(x64 arm64); fi
	if $WIN && ((${#WIN_ARCHES[@]} == 0)); then
		$PICKED && die "Windows has no universal build; --arch arm64 or x64"
		WIN=false
	fi
	if $MAC; then for arch in "${MAC_ARCHES[@]}"; do PLATFORMS+=("darwin/$(goarch "$arch")"); done; fi
	if $WIN; then for arch in "${WIN_ARCHES[@]}"; do PLATFORMS+=("windows/$(goarch "$arch")"); done; fi
fi

BUILD_ARGS=(-platform "$(
	IFS=,
	echo "${PLATFORMS[*]}"
)" -version "$VERSION" -o "$OUT_DIR")
if ((${#EXTRA_ARGS[@]} > 0)); then
	BUILD_ARGS+=("${EXTRA_ARGS[@]}")
fi

PROFILE=""
if $MAC; then
	for tool in xcrun security; do
		command -v "$tool" >/dev/null 2>&1 || die "needs $tool"
	done
	if [[ "$IDENTITY" == - ]]; then
		NOTARIZE=false
	else
		IDENTITY="$(signing_identity "$IDENTITY")"
	fi
	BUILD_ARGS+=(-sign "$IDENTITY")
	if $NOTARIZE; then
		PROFILE="$(notary_profile)"
	else
		if $UPLOAD && ! $ALLOW_UNSIGNED; then
			die "--upload with --skip-notarize or -sign - would publish unnotarized macOS builds; add --allow-unsigned (or GPTVOICE_ALLOW_UNSIGNED=1) to upload them anyway"
		fi
		BUILD_ARGS+=(-skip-notarize)
	fi
else
	NOTARIZE=false
	BUILD_ARGS+=(-skip-notarize)
fi

if $WIN && ! $SKIP_INSTALLER; then
	check_nsis
	utf8_locale
fi

UPDATER_KEY=""
if $UPLOAD; then
	UPDATER_KEY="$(updater_private_key)"
elif [[ -n "${MYGO_UPDATER_PRIVATE_KEY:-}" || -n "${GPTVOICE_UPDATER_KEY_FILE:-}" || -f "$(default_updater_key_file)" ]]; then
	UPDATER_KEY="$(updater_private_key)"
else
	warn "no update signing key found; building installers without signed update manifests"
fi

COMMIT=""
if $UPLOAD; then
	check_gh
	check_draft "$VERSION"
	command -v git >/dev/null 2>&1 || die "needs git"
	case "$OUT_DIR/" in
	"$ROOT_DIR"/*)
		git check-ignore -q "$OUT_DIR" ||
			die "--upload needs -o outside the checkout or in a folder git ignores, as build/ is: what the build writes would otherwise count as a change to the commit it records"
		;;
	esac
	[[ -z "$(git status --porcelain --untracked-files=normal)" ]] ||
		die "--upload needs a clean working tree, with no file git neither tracks nor ignores, as the draft release records the commit as what was built; commit or stash the changes first"
	COMMIT="$(git rev-parse HEAD)"
	check_pushed "$COMMIT"
	check_draft_commit "$VERSION" "$COMMIT"
fi

info "building GPTVoice $VERSION for ${PLATFORMS[*]}"
USE_STAGE=false
if $NOTARIZE || [[ -n "$CHANGELOG" ]]; then
	USE_STAGE=true
fi
if $USE_STAGE; then
	# MyGo reads the notary profile and changelog only from the project
	# directory. Stage the project so concurrent debug builds and local edits
	# never see release credentials or temporary changelogs.
	STAGE="$(mktemp -d)"
	trap 'rm -rf "$STAGE"' EXIT
	cp -R go.mod go.sum ./*.go resources mygo.json entitlements.plist "$STAGE/"
	if [[ -n "$CHANGELOG" ]]; then
		cp "$CHANGELOG" "$STAGE/CHANGELOG.md"
	elif [[ -f "$ROOT_DIR/CHANGELOG.md" ]]; then
		cp "$ROOT_DIR/CHANGELOG.md" "$STAGE/CHANGELOG.md"
	fi
	if $NOTARIZE; then
		plutil -insert macos.notarize -json '{}' "$STAGE/mygo.json"
		plutil -insert macos.notarize.keychainProfile -string "$PROFILE" "$STAGE/mygo.json"
		plutil -convert json "$STAGE/mygo.json"
		mkdir "$STAGE/bin"
		ln -s "$ROOT_DIR/scripts/stapler-retry.sh" "$STAGE/bin/xcrun"
	fi
	(
		if [[ -n "$UPDATER_KEY" ]]; then
			export MYGO_UPDATER_PRIVATE_KEY="$UPDATER_KEY"
		fi
		if $NOTARIZE; then
			GPTVOICE_XCRUN="$(command -v xcrun)"
			export GPTVOICE_XCRUN
			export PATH="$STAGE/bin:$PATH"
		fi
		go tool mygo build "${BUILD_ARGS[@]}" "$STAGE"
	)
else
	(
		if [[ -n "$UPDATER_KEY" ]]; then
			export MYGO_UPDATER_PRIVATE_KEY="$UPDATER_KEY"
		fi
		go tool mygo build "${BUILD_ARGS[@]}"
	)
fi

BUILT=()
NAMES=()
UPDATE_FILES=()
UPDATE_MANIFESTS=()
if $MAC && ! $SKIP_DMG; then
	for arch in "${MAC_ARCHES[@]}"; do
		case "$arch" in
		universal) dir=darwin-universal dmg="gptvoice-$VERSION.dmg" ;;
		*) dir="darwin-$(goarch "$arch")" dmg="gptvoice-$VERSION-$(goarch "$arch").dmg" ;;
		esac
		[[ -f "$OUT_DIR/$dir/$dmg" ]] || die "expected $OUT_DIR/$dir/$dmg after the build"
		if $NOTARIZE; then
			xcrun stapler validate "$OUT_DIR/$dir/$dmg" >/dev/null || die "$OUT_DIR/$dir/$dmg is not notarized"
		fi
		BUILT+=("$OUT_DIR/$dir/$dmg")
		NAMES+=("GPTVoice-$VERSION-$arch.dmg")
	done
fi
if $WIN && ! $SKIP_INSTALLER; then
	for arch in "${WIN_ARCHES[@]}"; do
		dir="windows-$(goarch "$arch")"
		setup="$OUT_DIR/$dir/gptvoice-setup-$VERSION-$(goarch "$arch").exe"
		[[ -f "$setup" ]] || die "expected $setup after the build"
		BUILT+=("$setup")
		NAMES+=("GPTVoice-$VERSION-$arch-setup.exe")
	done
fi
if [[ -n "$UPDATER_KEY" ]]; then
	shopt -s nullglob
	for target in "${PLATFORMS[@]}"; do
		dir="${target/\//-}"
		archive="$OUT_DIR/$dir/gptvoice-$VERSION-$dir.tar.gz"
		manifest="$OUT_DIR/$dir/update-$dir.json"
		[[ -f "$archive" ]] || die "expected $archive after the build"
		[[ -f "$manifest" ]] || die "expected $manifest after the build"
		UPDATE_FILES+=("$archive")
		for delta in "$OUT_DIR/$dir/gptvoice-"*"-to-$VERSION-$dir.delta"; do
			UPDATE_FILES+=("$delta")
		done
		UPDATE_MANIFESTS+=("$manifest")
	done
	shopt -u nullglob
fi

if $UPLOAD; then
	(
		NOTES="$(mktemp)"
		trap 'rm -f "$NOTES"' EXIT
		changelog_notes "${CHANGELOG:-$ROOT_DIR/CHANGELOG.md}" "$VERSION" >"$NOTES"
		check_unchanged "$COMMIT"
		UPLOAD_FILES=("${BUILT[@]}")
		if ((${#UPDATE_FILES[@]} > 0)); then UPLOAD_FILES+=("${UPDATE_FILES[@]}"); fi
		if ((${#UPDATE_MANIFESTS[@]} > 0)); then UPLOAD_FILES+=("${UPDATE_MANIFESTS[@]}"); fi
		upload_release "$VERSION" "$OUT_DIR" "$NOTES" "$COMMIT" "${UPLOAD_FILES[@]}"
	)
	info "uploaded to the draft release v$VERSION of $(github_repo); publish it once every platform is there"
fi

for i in "${!BUILT[@]}"; do
	mv -f "${BUILT[$i]}" "$OUT_DIR/${NAMES[$i]}"
	info "$OUT_DIR/${NAMES[$i]}"
done
