#!/usr/bin/env bash
# Author: DawsonLin
# Purpose: Decide whether a release may proceed, and create its tag exactly once.
#
# Why this is a script and not a recipe block: the guard used to live inline in
# `release-check`, where no test could execute it. A test could only grep the
# recipe text, and a grep cannot notice that the condition never reads the
# revision it claims to accept. That is exactly how the defect survived review:
# the refusal message said "a repackaging of this version needs REVISION=2" while
# the condition refused REVISION=2 as well, so the remedy it named was the value
# it rejected. The same shape of defect is documented at the top of
# verify-release-artifacts.sh, which is why that check is a script too.
#
# The model implemented here is the one the version-control contract states: a
# tag names an upstream version and is never moved or duplicated, and the Debian
# revision distinguishes packagings of that same upstream version. So a second
# packaging of an already-tagged version is allowed, and it creates no second
# tag. A tag that names a different commit is refused, because REVISION=2
# repackages the upstream version the tag already names, not a later commit.
#
# Exit status:
#   0  the release may proceed
#   1  refused; the message names the reason and the remedy
#   2  usage error

set -euo pipefail

usage() {
    cat >&2 <<'USAGE'
usage: release-tag.sh check  --repo <dir> --version <0.x.y> --revision <n>
       release-tag.sh create --repo <dir> --version <0.x.y> --revision <n> [--remote <name>]

  check   Refuse a release whose tag state contradicts its revision.
  create  Create and push the tag, or confirm the existing tag already names
          this commit. Never creates a second tag for one version.
USAGE
    exit 2
}

MODE=
REPO=
VERSION=
REVISION=
REMOTE=origin

while [ $# -gt 0 ]; do
    case "$1" in
        check|create)
            MODE="$1"
            shift
            ;;
        --repo|--version|--revision|--remote)
            [ $# -ge 2 ] || { echo "ERROR: $1 needs a value" >&2; exit 2; }
            case "$1" in
                --repo) REPO="$2" ;;
                --version) VERSION="$2" ;;
                --revision) REVISION="$2" ;;
                --remote) REMOTE="$2" ;;
            esac
            shift 2
            ;;
        -h|--help)
            usage
            ;;
        *)
            echo "ERROR: unknown argument [$1]" >&2
            usage
            ;;
    esac
done

[ -n "$MODE" ] || usage
[ -n "$REPO" ] || { echo "ERROR: --repo is required" >&2; exit 2; }
[ -n "$VERSION" ] || { echo "ERROR: --version is required" >&2; exit 2; }
[ -n "$REVISION" ] || { echo "ERROR: --revision is required" >&2; exit 2; }

case "$VERSION" in
    0.[0-9]*.[0-9]*) ;;
    *) echo "ERROR: version [$VERSION] is not 0.x.y" >&2; exit 2 ;;
esac

case "$REVISION" in
    ''|*[!0-9]*) echo "ERROR: revision [$REVISION] is not a positive integer" >&2; exit 2 ;;
    0) echo "ERROR: revision must be 1 or greater; 0 is not a packaging revision" >&2; exit 2 ;;
esac

[ -d "$REPO" ] || { echo "ERROR: repo [$REPO] is not a directory" >&2; exit 2; }
git -C "$REPO" rev-parse --git-dir >/dev/null 2>&1 ||
    { echo "ERROR: [$REPO] is not a git repository" >&2; exit 2; }

TAG="v${VERSION}"
HEAD_COMMIT=$(git -C "$REPO" rev-parse HEAD)

# The tag's commit, or empty when the tag does not exist. An annotated tag is
# peeled to the commit it names, because the tag object's own id is not the
# commit a release is built from.
tag_commit=
if git -C "$REPO" rev-parse -q --verify "refs/tags/${TAG}" >/dev/null 2>&1; then
    tag_commit=$(git -C "$REPO" rev-parse -q --verify "refs/tags/${TAG}^{commit}" 2>/dev/null || true)
    [ -n "$tag_commit" ] ||
        { echo "ERROR: tag ${TAG} exists but does not resolve to a commit" >&2; exit 1; }
fi

# Decides whether the tag state permits this revision. Prints the reason and
# returns 1 when it does not. Both modes share it, so `check` and `create` can
# never disagree about which releases are allowed.
decide() {
    if [ -z "$tag_commit" ]; then
        echo "the tag ${TAG} does not exist yet; this release creates it at ${HEAD_COMMIT}"
        return 0
    fi
    if [ "$REVISION" = "1" ]; then
        echo "ERROR: tag ${TAG} already exists at ${tag_commit}; a release is never retagged, so a repackaging of this version needs REVISION=2, and a new upstream version needs a new VERSION" >&2
        return 1
    fi
    if [ "$tag_commit" != "$HEAD_COMMIT" ]; then
        echo "ERROR: tag ${TAG} names ${tag_commit} but HEAD is ${HEAD_COMMIT}; REVISION=${REVISION} repackages the upstream version the tag already names, so the tag must point at the commit being packaged" >&2
        return 1
    fi
    echo "tag ${TAG} already names HEAD ${HEAD_COMMIT}; REVISION=${REVISION} repackages it without a second tag"
    return 0
}

case "$MODE" in
    check)
        decide || exit 1
        ;;
    create)
        decide || exit 1
        if [ -n "$tag_commit" ]; then
            # The tag already names this commit, so it must already be published.
            # A local-only tag means the release is not on the remote, which is
            # the state the push below exists to prevent.
            remote_tag=$(git -C "$REPO" ls-remote --tags "$REMOTE" "refs/tags/${TAG}" 2>/dev/null | head -1 || true)
            if [ -z "$remote_tag" ]; then
                echo "ERROR: tag ${TAG} exists locally but not on remote [${REMOTE}]; push it before releasing, or the release is not published" >&2
                exit 1
            fi
            echo "tag ${TAG} is already on remote [${REMOTE}]; no second tag is created"
            exit 0
        fi
        git -C "$REPO" tag -a "$TAG" -m "release ${VERSION}" ||
            { echo "ERROR: cannot create tag ${TAG}" >&2; exit 1; }
        git -C "$REPO" push "$REMOTE" "$TAG" ||
            { echo "ERROR: cannot push tag ${TAG} to [${REMOTE}]" >&2; exit 1; }
        remote_tag=$(git -C "$REPO" ls-remote --tags "$REMOTE" "refs/tags/${TAG}" 2>/dev/null | head -1 || true)
        if [ -z "$remote_tag" ]; then
            echo "ERROR: tag ${TAG} was created locally but is not on remote [${REMOTE}]" >&2
            exit 1
        fi
        echo "tag ${TAG} created at ${HEAD_COMMIT} and verified on remote [${REMOTE}]"
        ;;
esac
