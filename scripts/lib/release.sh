# shellcheck shell=bash

die() {
	printf '%s: %s\n' "$(basename "$0")" "$*" >&2
	exit 1
}
info() { printf '==> %s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
CALLER_DIR="${GPTVOICE_CALLER_DIR:-$PWD}"
export GPTVOICE_CALLER_DIR="$CALLER_DIR"

abs_path() {
	case "$1" in
	/*) printf '%s\n' "$1" ;;
	*) printf '%s\n' "$CALLER_DIR/$1" ;;
	esac
}

check_version() {
	[[ "$1" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "the version must look like 1.2.3, not $1"
}

version_after() {
	local a b i
	IFS=. read -r -a a <<<"$1"
	IFS=. read -r -a b <<<"$2"
	for i in 0 1 2; do
		if ((10#${a[i]} != 10#${b[i]})); then
			((10#${a[i]} > 10#${b[i]}))
			return
		fi
	done
	return 1
}

config_value() {
	python3 -I -c '
import json, sys
value = json.load(open(sys.argv[1]))
for key in sys.argv[2].split("."):
    value = value[key]
print(value)' "$ROOT_DIR/mygo.json" "$1"
}

github_repo() {
	printf '%s\n' "${GPTVOICE_GITHUB_REPO:-tacshi/GPTVoice}"
}

signing_identity() {
	local identities found id="${1:-${DEVELOPER_ID_APPLICATION:-}}"
	identities="$(security find-identity -v -p codesigning)"
	if [[ -z "$id" ]]; then
		found="$(printf '%s\n' "$identities" | sed -n 's/.*"\(Developer ID Application: [^"]*\)".*/\1/p' | sort -u)"
		[[ -n "$found" ]] || die "no Developer ID Application identity in the keychain; set DEVELOPER_ID_APPLICATION"
		[[ "$(printf '%s\n' "$found" | wc -l)" -eq 1 ]] ||
			die "several Developer ID identities; set DEVELOPER_ID_APPLICATION to one of: $(printf '%s\n' "$found" | paste -sd ';' - | sed 's/;/; /g')"
		id="$found"
	fi
	printf '%s\n' "$identities" | grep -qF "\"$id\"" || die "no signing identity \"$id\" in the keychain"
	printf '%s\n' "$id"
}

notary_profile() {
	local profile="${GPTVOICE_NOTARY_PROFILE:-${LEAFLET_NOTARY_PROFILE:-Leaflet}}"
	xcrun notarytool history --keychain-profile "$profile" >/dev/null 2>&1 ||
		die "the notarytool keychain profile \"$profile\" doesn't work; make it with xcrun notarytool store-credentials"
	printf '%s\n' "$profile"
}

default_updater_key_file() {
	printf '%s\n' "${GPTVOICE_UPDATER_KEY_FILE:-$HOME/Library/Application Support/mygo/update-keys/GPTVoice/mygo-update.key}"
}

updater_private_key() {
	if [[ -n "${MYGO_UPDATER_PRIVATE_KEY:-}" ]]; then
		printf '%s' "$MYGO_UPDATER_PRIVATE_KEY"
		return 0
	fi
	local key_file key
	key_file="$(default_updater_key_file)"
	[[ -f "$key_file" ]] || die "no update signing key found; set MYGO_UPDATER_PRIVATE_KEY or place mygo-update.key at $key_file"
	[[ -r "$key_file" ]] || die "update signing key is not readable: $key_file"
	key="$(tr -d '\r\n' <"$key_file")"
	[[ -n "$key" ]] || die "update signing key is empty: $key_file"
	printf '%s' "$key"
}

check_nsis() {
	command -v makensis >/dev/null 2>&1 || die "Windows installers need NSIS (brew install makensis)"
}

utf8_locale() {
	[[ "$(locale charmap 2>/dev/null)" == "UTF-8" ]] && return
	export LC_ALL=en_US.UTF-8 LANG=en_US.UTF-8
}

check_gh() {
	command -v gh >/dev/null 2>&1 || die "uploads need the GitHub CLI, gh"
	gh auth status >/dev/null 2>&1 || [[ -n "${GH_TOKEN:-}${GITHUB_TOKEN:-}" ]] || die "uploads need gh auth login, or GH_TOKEN"
}

# Asks gh for the release v$1, with the options after it, into RELEASE. No
# such release returns 1; any other failure dies, as none of the guards that
# ask may pass for want of an answer.
find_release() {
	local tag="v$1" repo err why status=0
	shift
	repo="$(github_repo)"
	err="$(mktemp)"
	RELEASE="$(gh release view "$tag" --repo "$repo" "$@" 2>"$err")" || status=$?
	why="$(cat "$err")"
	rm -f "$err"
	((status != 0)) || return 0
	if grep -qi 'release not found' <<<"$why"; then return 1; fi
	die "could not ask GitHub for the release $tag of $repo: ${why:-gh release view failed}"
}

check_draft() {
	local repo
	repo="$(github_repo)"
	if find_release "$1" --json isDraft --jq .isDraft && [[ "$RELEASE" != true ]]; then
		die "the release v$1 of $repo is already published; a new build needs a new version"
	fi
}

check_draft_commit() {
	local repo
	repo="$(github_repo)"
	if find_release "$1" --json targetCommitish --jq .targetCommitish && [[ "$RELEASE" != "$2" ]]; then
		die "the draft release v$1 of $repo holds a build of $RELEASE, not of $2; delete the draft and run again"
	fi
}

# Dies unless the checkout is still the commit $1 with no file changed or
# added: one that git does not ignore may have gone into the build, as a
# .go file would, and the tag would not have it.
check_unchanged() {
	local changed
	changed="$(git status --porcelain --untracked-files=normal)"
	[[ "$(git rev-parse HEAD)" == "$1" && -z "$changed" ]] ||
		die "the checkout changed while $1 was built, so the build is not of the commit its draft release would record; nothing was uploaded"
}

check_pushed() {
	local repo
	repo="$(github_repo)"
	gh api "repos/$repo/commits/$1" --silent >/dev/null 2>&1 ||
		die "$repo does not have the commit $1, which its draft release would record; push it first"
}

mac_release_assets() {
	local version="$1"
	printf '%s\n' \
		"gptvoice-$version-arm64.dmg" \
		"gptvoice-$version-amd64.dmg" \
		"gptvoice-$version.dmg" \
		"gptvoice-$version-darwin-arm64.tar.gz" \
		"gptvoice-$version-darwin-amd64.tar.gz" \
		"gptvoice-$version-darwin-universal.tar.gz" \
		"update-darwin-arm64.json" \
		"update-darwin-amd64.json" \
		"update-darwin-universal.json"
}

win_release_assets() {
	local version="$1"
	printf '%s\n' \
		"gptvoice-setup-$version-amd64.exe" \
		"gptvoice-setup-$version-arm64.exe" \
		"gptvoice-$version-windows-amd64.tar.gz" \
		"gptvoice-$version-windows-arm64.tar.gz" \
		"update-windows-amd64.json" \
		"update-windows-arm64.json"
}

release_assets() {
	mac_release_assets "$1"
	win_release_assets "$1"
}

missing_assets() {
	local version="$1" have="$2" name
	while read -r name; do
		grep -qxF "$name" <<<"$have" || printf '%s\n' "$name"
	done < <(release_assets "$version")
}

# Prints, a line each, what is wrong with SHA256SUMS on the draft release v$1:
# every asset named in SHA256SUMS must exist on the release, and every release
# asset on the draft must be listed in SHA256SUMS.
checksum_problems() {
	local version="$1" repo tag dir status=0
	repo="$(github_repo)"
	tag="v$version"
	find_release "$version" --json assets --jq '.assets[].name' || return 0
	dir="$(mktemp -d)"
	printf '%s\n' "$RELEASE" >"$dir/assets"
	if ! grep -qx SHA256SUMS "$dir/assets"; then
		rm -rf "$dir"
		printf 'SHA256SUMS is missing\n'
		return 0
	fi
	if ! gh release download "$tag" --repo "$repo" --pattern 'SHA256SUMS' --dir "$dir" >/dev/null; then
		rm -rf "$dir"
		die "could not download SHA256SUMS of the release $tag of $repo"
	fi
	python3 -I - "$dir" <<'EOF' || status=$?
import os, re, sys
root = sys.argv[1]
with open(os.path.join(root, "assets"), encoding="utf-8") as f:
    assets = {
        l.strip()
        for l in f
        if l.strip()
        and l.strip() != "SHA256SUMS"
        and not (l.strip().startswith("update-") and l.strip().endswith(".json"))
    }
line_re = re.compile(r"^[0-9a-f]{64} [ *](.+)$")
with open(os.path.join(root, "SHA256SUMS"), encoding="utf-8") as f:
    listed = {m[1] for m in (line_re.match(l.rstrip("\r")) for l in f.read().split("\n")) if m}
for name in sorted(listed - assets):
    print(f"SHA256SUMS lists {name}, which the release does not have")
for name in sorted(assets - listed):
    print(f"SHA256SUMS does not list {name}")
EOF
	rm -rf "$dir"
	return "$status"
}

changelog_notes() {
	[[ -f "$1" ]] || return 0
	python3 -I - "$1" "$2" <<'EOF'
import sys
path, version = sys.argv[1:]
notes, inside = [], False
with open(path, encoding="utf-8") as f:
    lines = f.read().replace("\r\n", "\n").split("\n")
for line in lines:
    if line.startswith("## "):
        if inside:
            break
        fields = line[3:].split()
        heading = fields[0] if fields else ""
        if heading.startswith("["):
            heading = heading[1:].split("]", 1)[0]
        inside = heading.removeprefix("v") == version
        continue
    if inside:
        notes.append(line)
print("\n".join(notes).strip())
EOF
}

write_checksums() {
	local out="$1" f sum
	shift
	: >"$out"
	for f in "$@"; do
		sum="$(shasum -a 256 "$f" | awk '{print $1}')"
		printf '%s  %s\n' "$sum" "$(basename "$f")" >>"$out"
	done
	LC_ALL=C sort -k2,2 -o "$out" "$out"
}

merge_checksums() {
	python3 -I - "$1" "$2" <<'EOF'
import re, sys
line = re.compile(r"^([0-9a-f]{64}) [ *](.+)$")
def parse(path):
    with open(path, encoding="utf-8") as f:
        return {m[2]: m[1] for m in (line.match(l.rstrip("\r")) for l in f.read().split("\n")) if m}
path, earlier = sys.argv[1:]
sums = parse(path)
for name, sum in parse(earlier).items():
    sums.setdefault(name, sum)
with open(path, "w", encoding="utf-8") as f:
    f.writelines(f"{sums[name]}  {name}\n" for name in sorted(sums))
EOF
}

upload_release_assets() {
	local tag="$1" repo="$2" attempts="${GPTVOICE_UPLOAD_RETRIES:-4}"
	shift 2
	local f base attempt wait total=$# idx=0
	for f in "$@"; do
		idx=$((idx + 1))
		base="$(basename "$f")"
		attempt=1
		while :; do
			info "uploading [$idx/$total] $base to $tag of $repo"
			if gh release upload "$tag" --repo "$repo" --clobber "$f"; then
				break
			fi
			if ((attempt >= attempts)); then
				die "failed to upload $base to $tag of $repo after $attempt attempts"
			fi
			wait=$((attempt * 2))
			warn "upload of $base failed; retrying in ${wait}s (attempt $((attempt + 1))/$attempts)"
			sleep "$wait"
			attempt=$((attempt + 1))
		done
	done
}

upload_release() {
	local version="$1" out="$2" notes="$3" commit="$4" repo tag assets earlier f base
	shift 4
	local all_files=("$@")
	local files=() manifests=()
	repo="$(github_repo)"
	tag="v$version"
	((${#all_files[@]} > 0)) || die "nothing to upload in $out"
	for f in "${all_files[@]}"; do
		base="$(basename "$f")"
		if [[ "$base" == update-*.json ]]; then
			manifests+=("$f")
		else
			files+=("$f")
		fi
	done
	((${#files[@]} > 0)) || die "nothing to upload in $out"
	write_checksums "$out/SHA256SUMS" "${files[@]}"
	check_draft "$version"
	check_draft_commit "$version" "$commit"
	if find_release "$version" --json assets --jq '.assets[].name'; then
		assets="$RELEASE"
		if grep -qx SHA256SUMS <<<"$assets"; then
			earlier="$(mktemp -d)"
			gh release download "$tag" --repo "$repo" --pattern SHA256SUMS --dir "$earlier"
			merge_checksums "$out/SHA256SUMS" "$earlier/SHA256SUMS"
			rm -rf "$earlier"
		fi
	else
		info "creating the draft release $tag of $repo"
		gh release create "$tag" --repo "$repo" --draft --target "$commit" --title "$tag" --notes-file "$notes" >/dev/null
	fi
	files+=("$out/SHA256SUMS")
	info "uploading ${#files[@]} files to $tag of $repo"
	upload_release_assets "$tag" "$repo" "${files[@]}"
	if ((${#manifests[@]} > 0)); then
		info "uploading ${#manifests[@]} update manifests to $tag of $repo"
		upload_release_assets "$tag" "$repo" "${manifests[@]}"
	fi
}
