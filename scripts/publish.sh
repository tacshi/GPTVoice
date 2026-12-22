#!/usr/bin/env bash
# Publishes a GPTVoice release to GitHub: the macOS disk images, Windows
# installers, signed auto-update archives/deltas/manifests, and SHA256SUMS that
# scripts/build-release.sh builds, for macOS and Windows unless --mac or --win
# picks one.
#
#   scripts/publish.sh 0.2.0                 # build, review the notes, publish
#   scripts/publish.sh 0.2.0 --mac           # for macOS only
#   scripts/publish.sh 0.2.0 --win           # for Windows only
#   scripts/publish.sh 0.2.0 --dry-run       # check, show the notes and the steps
#   scripts/publish.sh 0.2.0 --no-upload     # build into build/release only
#   scripts/publish.sh 0.2.0 --allow-branch  # release from a branch, not main
#   scripts/publish.sh 0.2.0 --allow-partial # publish one platform alone
#
# By default a published release includes all macOS and Windows installers.
# --mac or --win alone uploads its build to the draft and stops without
# tagging; running this for the other platform from the same commit adds that
# build and publishes both. --allow-partial publishes without the rest.
#
# A draft records the commit it was made from, and a run from any other is
# refused, before it builds and again before it publishes: the tag would name
# that commit over a build of another. Delete a draft left by an abandoned run
# and run again.
#
# Release notes come from the "## <version>" section of CHANGELOG.md when it
# has one. Otherwise they are drafted from the subjects of commits since the
# last v* tag and shown for review: [y]es publishes them, [e]dit opens them in
# $EDITOR and shows them again, anything else aborts.
#
# A dry run runs every check and reports every problem instead of stopping at
# the first, then shows the notes and the commands it would run. It builds,
# tags, pushes, and uploads nothing, and leaves build/release alone.
#
# A release tags the commit it was built from, which must still be checked out,
# unchanged, and with no untracked non-ignored files once the build finishes,
# and is marked latest: its version must come after every v* tag locally and on
# origin.
#
# A run that stops after upload (at tagging, pushing, or publishing) can be
# finished by running it again from the same commit: with the tag at that
# commit and the draft holding every asset, it skips building and finishes the
# remaining steps with the notes already on the draft.
#
# Signing, notarization, and NSIS follow scripts/build-release.sh. The
# committed mygo.json and CHANGELOG.md are never modified.
set -euo pipefail
# shellcheck source-path=SCRIPTDIR
source "$(dirname "${BASH_SOURCE[0]}")/lib/release.sh"
cd "$ROOT_DIR"

VERSION=""
MAC=false
WIN=false
DRY_RUN=false
NO_UPLOAD=false
ALLOW_BRANCH=false
ALLOW_PARTIAL=false
for arg in "$@"; do
	case "$arg" in
	--mac) MAC=true ;;
	--win) WIN=true ;;
	--dry-run | -n) DRY_RUN=true ;;
	--no-upload) NO_UPLOAD=true ;;
	--allow-branch) ALLOW_BRANCH=true ;;
	--allow-partial) ALLOW_PARTIAL=true ;;
	-h | --help)
		sed -n '/^set -euo pipefail/q;2,$p' "$0" | sed 's/^# \{0,1\}//'
		exit 0
		;;
	-*) die "unknown option: $arg" ;;
	*)
		[[ -z "$VERSION" ]] || die "one version, please: $VERSION or $arg"
		VERSION="${arg#v}"
		;;
	esac
done
[[ -n "$VERSION" ]] || die "usage: scripts/publish.sh <version> [--mac] [--win] [--dry-run] [--no-upload] [--allow-branch] [--allow-partial]"
check_version "$VERSION"
if ! $MAC && ! $WIN; then
	MAC=true
	WIN=true
fi
[[ "$(uname -s)" == "Darwin" ]] || die "GPTVoice releases are built on macOS"
TOOLS=(go git python3)
if $MAC; then TOOLS+=(xcrun security); fi
for tool in "${TOOLS[@]}"; do
	command -v "$tool" >/dev/null 2>&1 || die "needs $tool"
done
PLATFORM_ARGS=()
if $MAC; then PLATFORM_ARGS+=(--mac); fi
if $WIN; then PLATFORM_ARGS+=(--win); fi

TAG="v$VERSION"
REPO="$(github_repo)"
STAGE_DIR="$ROOT_DIR/build/release"
if $DRY_RUN; then
	WORK_DIR="$(mktemp -d)"
	trap 'rm -rf "$WORK_DIR"' EXIT
else
	WORK_DIR="$STAGE_DIR"
fi

PROBLEMS=0
problem() {
	$DRY_RUN || die "$*"
	printf 'problem: %s\n' "$*" >&2
	PROBLEMS=$((PROBLEMS + 1))
}

check() {
	if ! $DRY_RUN; then
		"$@" >/dev/null
		return
	fi
	local err
	err="$({ "$@" >/dev/null; } 2>&1)" || problem "${err#"$(basename "$0"): "}"
}

run() {
	if $DRY_RUN; then
		local arg
		printf '  would run:'
		for arg in "$@"; do printf ' %q' "${arg#"$ROOT_DIR/"}"; done
		printf '\n'
	else
		"$@"
	fi
}

problem_list() { paste -sd ';' - <<<"$1" | sed 's/;/; /g'; }

check_assets() {
	local missing
	missing="$(missing_assets "$VERSION" "$1" | paste -sd ' ' - | sed 's/ /, /g')"
	[[ -n "$missing" ]] || return 0
	if $ALLOW_PARTIAL; then
		warn "$TAG has no $missing"
	else
		problem "$TAG is missing $missing; run this for the other platform from the same commit to add its build to the draft, or pass --allow-partial to publish without it"
	fi
}

BRANCH="$(git branch --show-current)"
COMMIT="$(git rev-parse HEAD)"
SHORT="$(git rev-parse --short HEAD)"
info "GPTVoice $VERSION for ${PLATFORM_ARGS[*]#--} from ${BRANCH:-a detached HEAD} at $SHORT, as $TAG of $REPO"

if $MAC; then
	check signing_identity
	check notary_profile
fi
if $WIN; then
	check check_nsis
fi
$NO_UPLOAD || check check_gh
$NO_UPLOAD || check updater_private_key

if [[ "$BRANCH" != "main" ]] && ! $ALLOW_BRANCH; then
	problem "releases are cut from main, and this is ${BRANCH:-a detached HEAD} (--allow-branch to override)"
fi
[[ -z "$(git status --porcelain --untracked-files=normal)" ]] ||
	problem "the working tree has changes, or files git neither tracks nor ignores; commit or stash them first"
LOCAL_TAG="$(git rev-parse -q --verify "refs/tags/$TAG^{commit}" || true)"
REMOTE_TAG=""
RESUME=false
if $NO_UPLOAD && [[ -n "$LOCAL_TAG" ]]; then
	problem "the tag $TAG already exists"
fi

check_resume() {
	local where="here" draft target assets missing
	if [[ -z "$LOCAL_TAG" ]]; then
		where="on origin"
	elif [[ -n "$REMOTE_TAG" ]]; then
		where="here and on origin"
	fi
	[[ -z "$LOCAL_TAG" || "$LOCAL_TAG" == "$COMMIT" ]] ||
		die "the tag $TAG already exists, at $(git rev-parse --short "$LOCAL_TAG"), not at $SHORT, which this would publish"
	[[ -z "$REMOTE_TAG" || "$REMOTE_TAG" == "$COMMIT" ]] ||
		die "the tag $TAG already exists on origin, at ${REMOTE_TAG:0:7}, not at $SHORT, which this would publish"
	find_release "$VERSION" --json isDraft,targetCommitish,assets --jq '.isDraft, .targetCommitish, .assets[].name' ||
		die "the tag $TAG already exists $where, at $SHORT, and $REPO has no draft release $TAG to publish; delete the tag and run again"
	{
		read -r draft
		read -r target
		assets="$(cat)"
	} <<<"$RELEASE"
	[[ "$draft" == true ]] || die "the tag $TAG already exists $where, and the release $TAG of $REPO is already published"
	[[ "$target" == "$COMMIT" ]] ||
		die "the tag $TAG already exists $where, at $SHORT, and the draft release $TAG holds a build of $target; delete the tag and the draft and run again"
	missing="$(
		grep -qx SHA256SUMS <<<"$assets" || echo SHA256SUMS
		$ALLOW_PARTIAL || missing_assets "$VERSION" "$assets"
	)"
	[[ -z "$missing" ]] ||
		die "the tag $TAG already exists $where, at $SHORT, and the draft release $TAG has no $(paste -sd ' ' - <<<"$missing" | sed 's/ /, /g'), so there is no finished build to publish; delete the tag and run again"
	missing="$(checksum_problems "$VERSION")" || exit 1
	[[ -z "$missing" ]] ||
		die "the tag $TAG already exists $where, at $SHORT, and on the draft release $TAG $(problem_list "$missing"), so there is no finished build to publish; delete the tag and run again"
}

check_draft_checksums() {
	local found
	found="$(checksum_problems "$VERSION")" || exit 1
	[[ -z "$found" ]] ||
		die "on the draft release $TAG $(problem_list "$found"); run this again to re-upload the build"
}

if ! $NO_UPLOAD; then
	if ! ORIGIN="$(git remote get-url origin 2>/dev/null)"; then
		problem "there is no git remote origin to push $TAG to; add github.com/$REPO as origin"
	else
		case "$ORIGIN" in
		*github.com[:/]"$REPO" | *github.com[:/]"$REPO".git | *github.com[:/]"$REPO"/) ;;
		*) problem "origin is $ORIGIN, not github.com/$REPO" ;;
		esac
		if [[ -z "$BRANCH" ]]; then
			problem "HEAD is detached, so no branch of origin has the commit $TAG would name"
		elif ! REMOTE_REFS="$(git ls-remote origin "refs/heads/$BRANCH" "refs/tags/v*")"; then
			problem "could not reach origin, $ORIGIN"
		else
			[[ "$(awk -v ref="refs/heads/$BRANCH" '$2 == ref { print $1 }' <<<"$REMOTE_REFS")" == "$COMMIT" ]] ||
				problem "HEAD is not what origin/$BRANCH is; push or pull first, so the tag names a published commit"
			REMOTE_TAG="$(awk -v ref="refs/tags/$TAG" '$2 == ref || $2 == ref "^{}" { commit = $1 } END { print commit }' <<<"$REMOTE_REFS")"
			if [[ -n "$LOCAL_TAG$REMOTE_TAG" ]]; then
				BEFORE=$PROBLEMS
				check check_resume
				if ((PROBLEMS == BEFORE)); then RESUME=true; fi
			fi
		fi
	fi
	LATEST=""
	while read -r tag; do
		if $RESUME && [[ "$tag" == "$TAG" ]]; then continue; fi
		if [[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] && { [[ -z "$LATEST" ]] || version_after "${tag#v}" "${LATEST#v}"; }; then
			LATEST="$tag"
		fi
	done < <(
		git tag --list 'v*'
		awk '{ sub("^refs/tags/", "", $2); print $2 }' <<<"${REMOTE_REFS:-}"
	)
	if [[ -n "$LATEST" ]] && ! version_after "$VERSION" "${LATEST#v}"; then
		problem "$VERSION does not come after $LATEST, the latest release, and a release is marked the latest"
	fi
	check check_draft "$VERSION"
	check check_draft_commit "$VERSION" "$COMMIT"
fi

NOTES_FILE="$WORK_DIR/notes.md"
$DRY_RUN || $RESUME || rm -rf "$STAGE_DIR"
mkdir -p "$WORK_DIR"

has_notes() { grep -qE '[^[:space:]]' "$NOTES_FILE"; }

show_notes() {
	printf '\n--- release notes for %s ---\n' "$VERSION"
	if has_notes; then cat "$NOTES_FILE"; else printf '(none)\n'; fi
	printf -- '---\n'
}

KEPT_NOTES=false
if $RESUME; then
	info "resuming: $TAG is tagged at $SHORT and its draft release has its builds, so nothing is built"
	KEPT_NOTES=true
	(find_release "$VERSION" --json body --jq .body && printf '%s\n' "$RELEASE") >"$NOTES_FILE" ||
		problem "could not read the notes of the draft release $TAG, which a resumed run publishes"
	has_notes || problem "the draft release $TAG has no notes, which a resumed run publishes; write them on the draft and run again"
fi
FROM_CHANGELOG=false
$KEPT_NOTES || changelog_notes "$ROOT_DIR/CHANGELOG.md" "$VERSION" >"$NOTES_FILE"
if $KEPT_NOTES; then
	info "notes:    those of the draft release $TAG, which the run this resumes gave it"
	if $DRY_RUN; then show_notes; fi
elif has_notes; then
	FROM_CHANGELOG=true
	info "notes:    the $VERSION section of CHANGELOG.md"
	if $DRY_RUN; then show_notes; fi
else
	PREV_TAG="$(git describe --tags --abbrev=0 --match 'v*' --exclude "$TAG" 2>/dev/null || true)"
	if [[ -n "$PREV_TAG" ]]; then
		LOG_ARGS=("$PREV_TAG..HEAD")
		info "notes:    drafted from $PREV_TAG..HEAD (CHANGELOG.md has no $VERSION section)"
	else
		LOG_ARGS=(-n 30 HEAD)
		info "notes:    drafted from the last 30 commits (no previous tag, and CHANGELOG.md has no $VERSION section)"
	fi
	git log --no-merges --pretty=tformat:'- %s' "${LOG_ARGS[@]}" |
		grep -viE '^- (wip([^[:alnum:]]|$)|fixup!|squash!|amend!)' >"$NOTES_FILE" || true

	KEEP_DRAFT="To keep the notes, add them to CHANGELOG.md under \"## $VERSION\" and commit
it, then run again: that section is used verbatim."
	if $DRY_RUN; then
		show_notes
		$NO_UPLOAD || info "a real run asks to publish these notes, [y]es / [e]dit / [N]o"
	elif ! $NO_UPLOAD && [[ ! -t 0 ]]; then
		die "drafted release notes need an interactive review before upload.
$KEEP_DRAFT"
	elif ! $NO_UPLOAD; then
		while :; do
			show_notes
			printf '\nPublish these notes? [y]es / [e]dit / [N]o: '
			read -r reply
			case "$reply" in
			y | Y) break ;;
			e | E) sh -c "${VISUAL:-${EDITOR:-vi}} \"\$1\"" editor "$NOTES_FILE" ;;
			*) die "aborted. The draft is $NOTES_FILE.
$KEEP_DRAFT" ;;
			esac
		done
	fi
fi
$KEPT_NOTES || has_notes || problem "the notes for $VERSION are empty; write them in CHANGELOG.md under \"## $VERSION\""

if $FROM_CHANGELOG && [[ -f "$ROOT_DIR/CHANGELOG.md" ]]; then
	cp "$ROOT_DIR/CHANGELOG.md" "$WORK_DIR/CHANGELOG.md"
elif [[ -f "$ROOT_DIR/CHANGELOG.md" ]]; then
	{
		printf '## %s\n\n%s\n\n' "$VERSION" "$(cat "$NOTES_FILE")"
		cat "$ROOT_DIR/CHANGELOG.md"
	} >"$WORK_DIR/CHANGELOG.md"
else
	printf '## %s\n\n%s\n' "$VERSION" "$(cat "$NOTES_FILE")" >"$WORK_DIR/CHANGELOG.md"
fi
BUILD_ARGS=("$VERSION" "${PLATFORM_ARGS[@]}" -o "$STAGE_DIR/out" --changelog "$STAGE_DIR/CHANGELOG.md")
$NO_UPLOAD || BUILD_ARGS+=(--upload)

if ! $RESUME; then
	$DRY_RUN || info "building GPTVoice $VERSION at $SHORT"
	run "$ROOT_DIR/scripts/build-release.sh" "${BUILD_ARGS[@]}"
fi

if ! $NO_UPLOAD; then
	if ! $DRY_RUN && ! $RESUME && { [[ "$(git rev-parse HEAD)" != "$COMMIT" ]] || [[ -n "$(git status --porcelain --untracked-files=normal)" ]]; }; then
		die "the checkout changed while GPTVoice $VERSION was built from $SHORT, so which commit the draft release $TAG holds a build of is not known; delete the draft and run again"
	fi
	if $DRY_RUN; then
		ASSETS="$(gh release view "$TAG" --repo "$REPO" --json assets --jq '.assets[].name' 2>/dev/null || true)"
		if $MAC; then ASSETS+=$'\n'"$(mac_release_assets "$VERSION")"; fi
		if $WIN; then ASSETS+=$'\n'"$(win_release_assets "$VERSION")"; fi
	else
		check_draft_commit "$VERSION" "$COMMIT"
		ASSETS="$(gh release view "$TAG" --repo "$REPO" --json assets --jq '.assets[].name')"
	fi
	check_assets "$ASSETS"
	if ! $RESUME; then
		if ! $DRY_RUN; then check check_draft_checksums; fi
		run git tag -a "$TAG" --cleanup=whitespace -F "$STAGE_DIR/notes.md" "$COMMIT"
	fi
	if ! $RESUME || [[ -z "$REMOTE_TAG" ]]; then run git push origin "$TAG"; fi
	run gh release edit "$TAG" --repo "$REPO" --draft=false --latest --title "GPTVoice $VERSION" --notes-file "$STAGE_DIR/notes.md"
fi

if $DRY_RUN; then
	((PROBLEMS == 0)) || die "dry run: $PROBLEMS problem(s) above would stop this release"
	info "dry run: the checks pass; nothing was built, tagged or published"
elif $NO_UPLOAD; then
	info "built into build/release/out; nothing was published"
else
	info "published https://github.com/$REPO/releases/tag/$TAG"
fi
