#!/bin/bash
set -euo pipefail

die() { echo "build-release: $*" >&2; exit 1; }

default_platforms=darwin/amd64,darwin/arm64,darwin/universal,windows/amd64,windows/arm64
version=
identity=${DEVELOPER_ID_APPLICATION:-}
profile=${GPTVOICE_NOTARY_PROFILE:-${LEAFLET_NOTARY_PROFILE:-Leaflet}}
out=build/release
platform=$default_platforms
args=()
notarize=true
while (($#)); do
    case "$1" in
        -h|--help)
            cat <<'HELP'
Usage: scripts/build-release.sh [v1.2.3] [--skip-notarize] [MyGo build flags]

Builds darwin/amd64, darwin/arm64, darwin/universal, windows/amd64, and
windows/arm64 by default; pass -platform to override the targets.
Defaults to the version in mygo.json and the sole Developer ID Application
identity for macOS targets. Set DEVELOPER_ID_APPLICATION or pass -sign to
select a certificate. Notarization uses GPTVOICE_NOTARY_PROFILE, then
LEAFLET_NOTARY_PROFILE, then the Leaflet keychain profile. Use
--skip-notarize for a signed local build or -sign - for an ad-hoc build.
HELP
            exit 0 ;;
        -skip-notarize|--skip-notarize) notarize=false ;;
        -sign|--sign|-o|--o|-platform|--platform|-max-size|--max-size|-version|--version)
            [[ $# -gt 1 && -n "$2" ]] || die "$1 needs a value"
            case "$1" in
                -sign|--sign) identity=$2 ;;
                -o|--o) out=$2 ;;
                -platform|--platform) platform=$2 ;;
                -version|--version)
                    [[ -z "$version" ]] || die "provide only one version"
                    version=$2 ;;
                *) args+=("$1" "$2") ;;
            esac
            shift ;;
        -sign=*|--sign=*) identity=${1#*=} ;;
        -o=*|--o=*) out=${1#*=} ;;
        -platform=*|--platform=*) platform=${1#*=} ;;
        -version=*|--version=*|[0-9]*|v*)
            [[ -z "$version" ]] || die "provide only one version"
            version=${1#*=}
            [[ -n "$version" ]] || die "missing version" ;;
        -*) args+=("$1") ;;
        *) die "expected a version such as 1.2.3, got $1" ;;
    esac
    shift
done

cd "$(dirname "$0")/.."
if [[ -z "$version" ]]; then
    version=$(plutil -extract version raw mygo.json)
fi
version=${version#v}
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "expected a version such as 1.2.3, got $version"
[[ -n "$out" ]] || die "missing output directory"
[[ "$out" = /* ]] || out="$PWD/$out"
[[ -n "$platform" ]] || die "missing platform"

has_darwin=false
IFS=, read -r -a targets <<< "$platform"
for target in ${targets[@]+"${targets[@]}"}; do
    target=${target#"${target%%[![:space:]]*}"}
    target=${target%"${target##*[![:space:]]}"}
    if [[ "$target" == darwin/* ]]; then
        has_darwin=true
        break
    fi
done

if ! $has_darwin || [[ "$identity" == - ]]; then
    notarize=false
else
    identities=$(security find-identity -v -p codesigning |
        sed -n 's/.*"\(Developer ID Application: [^"]*\)".*/\1/p' | sort -u)
    [[ -n "$identities" ]] || die "no Developer ID Application certificate in the keychain"
    if [[ -z "$identity" ]]; then
        [[ "$identities" != *$'\n'* ]] || die "multiple certificates found; set DEVELOPER_ID_APPLICATION"
        identity=$identities
    fi
    grep -Fxq -- "$identity" <<< "$identities" || die "Developer ID Application certificate not found: $identity"
fi

args+=(-platform "$platform" -version "$version" -o "$out")
if $has_darwin; then
    args+=(-sign "$identity")
fi
if ! $notarize; then
    exec go tool mygo build "${args[@]}" -skip-notarize
fi

# MyGo reads the notary profile only from mygo.json. Stage the project so
# concurrent debug builds and local edits never see release credentials.
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
cp -R go.mod go.sum ./*.go resources mygo.json "$stage/"
plutil -insert macos.notarize -json '{}' "$stage/mygo.json"
plutil -insert macos.notarize.keychainProfile -string "$profile" "$stage/mygo.json"
plutil -convert json "$stage/mygo.json"
mkdir "$stage/bin"
ln -s "$PWD/scripts/stapler-retry.sh" "$stage/bin/xcrun"
GPTVOICE_XCRUN="$(command -v xcrun)" PATH="$stage/bin:$PATH" \
go tool mygo build "${args[@]}" "$stage"
