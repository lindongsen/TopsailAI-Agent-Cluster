#!/usr/bin/env bash
# Author: DawsonLin
# Purpose: Verify that the two artifacts of one release describe that release
#          consistently, before the release target creates and pushes its tag.
#
# Why this is a script and not a recipe block: the check used to live inline in
# the `release` recipe, where no test could execute it. A test could only grep the
# recipe text, and a grep cannot notice that the two sides of a comparison are
# different kinds of version. That is exactly how the defect this script replaces
# survived review: the recipe compared the image's product-version label against
# the package's release version, two fields that are defined to differ, so the
# comparison could never pass and the release path was unreachable.
#
# The two versions this script compares are deliberately different fields:
#
#   * The package version is the release version `0.x.y-<revision>`. The revision
#     is Debian packaging metadata: `-1` is the first packaging of upstream
#     `0.x.y`, and `-2` means the same upstream version was repackaged.
#   * The image label `org.opencontainers.image.version` is the product version
#     `0.x.y`, because it is rendered from the same build argument that feeds the
#     binary's own `version` field. Injecting the revision there would make the
#     binary claim a version no release ever had, and an operator comparing the
#     binary against a tag would find no such tag.
#
# The release string is carried by the image *tag*, which is the release version.
# So the check is: the tag names the release, the package version names the
# release, and the label names the product the release ships. A stale image is
# still refused, because its label names a different product version.
#
# Exit status:
#   0  every artifact describes the release consistently
#   1  a verification failed; the message names the artifact and the remedy
#   2  a usage error, such as a missing required argument

set -euo pipefail

# Get the absolute path of the script and its directory.
EXE_FILE=$(readlink -f "$0")
EXE_FOLDER=$(dirname "${EXE_FILE}")

# The caller is the Makefile, which runs from the project root, and every path
# this script accepts (DEB_DIR, the Dockerfile) is written relative to that root.
# Resolving against the project root therefore keeps one meaning for a relative
# path instead of silently reinterpreting it against scripts/.
PROJECT_ROOT="${EXE_FOLDER}/.."
cd "${PROJECT_ROOT}" || exit 1

usage() {
    cat <<'USAGE'
Verify the package and the image of one release describe it consistently.

Usage:
  verify-release-artifacts.sh --release-version <0.x.y-rev> --base-version <0.x.y> [options]

Required:
  --release-version <v>  The release version, which is the package version and the
                         image tag, for example 0.1.0-1.
  --base-version <v>     The product version the image label and the binary must
                         report, for example 0.1.0. It is the release version with
                         the Debian revision removed.

Options:
  --repo <name>          Image repository name. Default: agent-cluster-server
  --deb-dir <path>       Directory holding the built packages. Default: .tmp/deb
  --arch <arch>          Package architecture. Default: amd64
  --provider-type <t>    Also require the Provider package for this type, for
                         example topsailai. Omitted: no Provider is expected, so
                         a release that ships one must pass it explicitly.
  -h, --help             Print this help and exit 0.

Examples:
  verify-release-artifacts.sh --release-version 0.1.0-1 --base-version 0.1.0
  verify-release-artifacts.sh --release-version 0.1.0-2 --base-version 0.1.0 \
      --deb-dir /srv/artifacts/deb --provider-type topsailai

Exit status:
  0  every artifact describes the release consistently
  1  a verification failed
  2  a usage error
USAGE
}

RELEASE_VERSION=""
BASE_VERSION=""
IMAGE_REPO="agent-cluster-server"
DEB_DIR=".tmp/deb"
ARCH="amd64"
# Empty means "no Provider package is expected". A release that ships one passes
# --provider-type, so the check is opt-in rather than silently skipped: a caller
# that forgets the flag gets the old behaviour, and the release target always
# passes it.
PROVIDER_TYPE=""

while [ "$#" -gt 0 ]; do
    case "$1" in
        --release-version) RELEASE_VERSION="${2:-}"; shift 2 ;;
        --base-version) BASE_VERSION="${2:-}"; shift 2 ;;
        --repo) IMAGE_REPO="${2:-}"; shift 2 ;;
        --deb-dir) DEB_DIR="${2:-}"; shift 2 ;;
        --arch) ARCH="${2:-}"; shift 2 ;;
        --provider-type) PROVIDER_TYPE="${2:-}"; shift 2 ;;
        -h | --help) usage; exit 0 ;;
        *)
            echo "ERROR: unknown argument '$1'; run with --help for the accepted arguments" >&2
            exit 2
            ;;
    esac
done

if [ -z "${RELEASE_VERSION}" ]; then
    echo "ERROR: --release-version is required; it is the package version and the image tag" >&2
    exit 2
fi
if [ -z "${BASE_VERSION}" ]; then
    echo "ERROR: --base-version is required; it is the product version the image label must report" >&2
    exit 2
fi

# The base version must be the release version with the revision removed. A
# caller that passes an unrelated pair would make the two comparisons below
# agree with each other while describing two different builds, so the relation is
# checked instead of assumed.
if [ "${RELEASE_VERSION%-*}" != "${BASE_VERSION}" ]; then
    echo "ERROR: --base-version '${BASE_VERSION}' is not the release version '${RELEASE_VERSION}' with its revision removed" >&2
    exit 2
fi

for tool in dpkg-deb docker; do
    if ! command -v "${tool}" >/dev/null 2>&1; then
        echo "ERROR: ${tool} is not on PATH, so the release artifacts cannot be verified" >&2
        exit 1
    fi
done

# The package is located by its exact release name. A glob is used because the
# package name carries a site suffix for the config packages, but the count is
# required to be exactly one: a directory holding two candidates is the state
# where `dpkg -i *.deb` installs whichever file the shell expands last, so an
# ambiguous match is refused rather than resolved by picking the first.
shopt -s nullglob
packages=("${DEB_DIR}/agent-cluster-server_${RELEASE_VERSION}"*"_${ARCH}.deb")
shopt -u nullglob

if [ "${#packages[@]}" -eq 0 ]; then
    echo "ERROR: no server package named ${RELEASE_VERSION} was produced in ${DEB_DIR}" >&2
    exit 1
fi
if [ "${#packages[@]}" -gt 1 ]; then
    echo "ERROR: ${#packages[@]} server packages match ${RELEASE_VERSION} in ${DEB_DIR}; a release must name exactly one artifact" >&2
    printf '  %s\n' "${packages[@]}" >&2
    exit 1
fi
package="${packages[0]}"

package_version=$(dpkg-deb -f "${package}" Version)
if [ "${package_version}" != "${RELEASE_VERSION}" ]; then
    echo "ERROR: package ${package} reports Version ${package_version}, expected ${RELEASE_VERSION}" >&2
    exit 1
fi

# The Provider package is checked only when the caller names a type, because a
# release that ships no Provider is a valid release. When it is named, the same
# exactly-one rule applies: two candidates for one Provider type is the state
# where `dpkg -i *.deb` installs whichever file the shell expands last.
#
# This check exists because `deb` deliberately excludes the Provider, so a release
# that forgot to build it would otherwise pass verification and tag a release whose
# Provider package does not exist. The failure is silent without this: the tag is
# created, the release is announced, and the missing artifact is discovered later.
if [ -n "${PROVIDER_TYPE}" ]; then
    shopt -s nullglob
    provider_packages=("${DEB_DIR}/agent-cluster-provider-${PROVIDER_TYPE}_${RELEASE_VERSION}"*"_${ARCH}.deb")
    shopt -u nullglob

    if [ "${#provider_packages[@]}" -eq 0 ]; then
        echo "ERROR: no Provider package for type ${PROVIDER_TYPE} named ${RELEASE_VERSION} was produced in ${DEB_DIR}; build it with 'make deb-provider' or 'make deb-all'" >&2
        exit 1
    fi
    if [ "${#provider_packages[@]}" -gt 1 ]; then
        echo "ERROR: ${#provider_packages[@]} Provider packages for type ${PROVIDER_TYPE} match ${RELEASE_VERSION} in ${DEB_DIR}; a release must name exactly one artifact" >&2
        printf '  %s\n' "${provider_packages[@]}" >&2
        exit 1
    fi
    provider_package="${provider_packages[0]}"
    provider_version=$(dpkg-deb -f "${provider_package}" Version)
    if [ "${provider_version}" != "${RELEASE_VERSION}" ]; then
        echo "ERROR: package ${provider_package} reports Version ${provider_version}, expected ${RELEASE_VERSION}" >&2
        exit 1
    fi
fi

# The ac_tool plugin package is checked unconditionally, unlike the Provider.
#
# The Provider is optional because a site may run a different one, so a release
# that ships none is valid and the check is opt-in. The plugin is not optional in
# the same way: it lives in this repository and the release set is defined to
# include it, so a release without it is an incomplete release rather than a
# different one. Making this check opt-in would let a release that forgot
# `deb-plugin` pass verification and tag a release whose plugin package does not
# exist, and the omission would be discovered only when a node tried to install
# the set.
PLUGIN_PACKAGE="topsailai-plugin-ac-tool"
# The plugin package is named `<package>-<version>.deb`, not the
# `<package>_<version>_<arch>.deb` form the role packages use: it is built by the
# host-level Cython packager, which names its artifact after the package and the
# version only. The glob therefore matches the hyphenated form, and the version is
# read from the control file rather than parsed out of the filename.
#
# The `*` sits outside the quotes, as it does for the server and Provider globs
# above. A fully quoted pattern is a literal path, so `nullglob` never applies and
# the array always holds one entry: the "no package was produced" branch below
# would be unreachable, and a missing package would surface as a dpkg error about
# a file that does not exist instead of the message naming the target to run.
shopt -s nullglob
plugin_packages=("${DEB_DIR}/${PLUGIN_PACKAGE}-${RELEASE_VERSION}"*.deb)
shopt -u nullglob

if [ "${#plugin_packages[@]}" -eq 0 ]; then
    echo "ERROR: no ${PLUGIN_PACKAGE} package named ${RELEASE_VERSION} was produced in ${DEB_DIR}; build it with 'make deb-plugin' or 'make deb-all'" >&2
    exit 1
fi
if [ "${#plugin_packages[@]}" -gt 1 ]; then
    echo "ERROR: ${#plugin_packages[@]} ${PLUGIN_PACKAGE} packages match ${RELEASE_VERSION} in ${DEB_DIR}; a release must name exactly one artifact" >&2
    printf '  %s\n' "${plugin_packages[@]}" >&2
    exit 1
fi
plugin_package="${plugin_packages[0]}"
plugin_version=$(dpkg-deb -f "${plugin_package}" Version)
if [ "${plugin_version}" != "${RELEASE_VERSION}" ]; then
    echo "ERROR: package ${plugin_package} reports Version ${plugin_version}, expected ${RELEASE_VERSION}" >&2
    exit 1
fi

image="${IMAGE_REPO}:${RELEASE_VERSION}"

# The image's existence and its label are two separate facts, and the previous
# check conflated them: it read the label with stderr discarded, so a missing
# image and an image without the label both produced an empty string and the same
# misleading message. They are distinguished here because the remedy differs.
if ! docker image inspect "${image}" >/dev/null 2>&1; then
    echo "ERROR: image ${image} does not exist; the release tag must name a built image" >&2
    exit 1
fi

image_label=$(docker image inspect "${image}" \
    --format '{{index .Config.Labels "org.opencontainers.image.version"}}')
if [ -z "${image_label}" ]; then
    echo "ERROR: image ${image} carries no org.opencontainers.image.version label" >&2
    exit 1
fi

# The label is the product version, not the release version. See the header for
# why the two differ by design rather than by accident.
if [ "${image_label}" != "${BASE_VERSION}" ]; then
    echo "ERROR: image ${image} label reports ${image_label}, expected the product version ${BASE_VERSION}" >&2
    exit 1
fi

if [ -n "${PROVIDER_TYPE}" ]; then
    echo "package ${package} carries ${RELEASE_VERSION}; provider package ${provider_package} carries ${RELEASE_VERSION}; plugin package ${plugin_package} carries ${RELEASE_VERSION}; image ${image} is tagged ${RELEASE_VERSION} and labels product version ${BASE_VERSION}"
else
    echo "package ${package} carries ${RELEASE_VERSION}; plugin package ${plugin_package} carries ${RELEASE_VERSION}; image ${image} is tagged ${RELEASE_VERSION} and labels product version ${BASE_VERSION}"
fi
