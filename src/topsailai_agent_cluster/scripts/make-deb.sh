#!/bin/bash
# Author: DawsonLin
# Purpose: Build a Debian package for one Agent Cluster node role.
#
# A node is installed from two packages: a binary package that is identical on
# every machine, and a config package that carries this site's identity. The
# split exists because a site replaces the shipped certificate with its own, and
# a certificate that lives in the binary package is overwritten on every upgrade.
#
# The binary package carries the program payload, laid out so the whole product is
# visible in one directory:
#
#   /opt/agent-cluster/            program payload, one directory per node
#     agent-clusterctl             controller
#     bin/agent-cluster-<role>     role binary
#     bin/agent-cluster-cli        operator CLI (endpoint only)
#     bin/agent-cluster-node-setup env-file regenerator
#     lib/cli-env.sh               shared env writer
#     skills/                      shipped skill documents and their scripts
#                                  (endpoint only, beside the CLI that reads them)
#     conf/                        configuration conffiles
#     certs/                       TLS material
#     data/                        SQLite state
#     logs/                        log files
#     run/                         pid files
#   /usr/local/sbin/agent-clusterctl, agent-cluster-<role>, agent-cluster-cli,
#   topsailai_agent_cluster, topsailai2, agent-cluster-node-setup
#                                  symlinks to the payload above
#
# The config package carries conf/<role>/node.conf, certs/ca.pem, certs/node.pem and
# certs/node-key.pem, plus the endpoint allowlist. It ships no catalog: the catalog is
# Provider-side configuration an operator installs by hand. It is built per site and is
# not interchangeable between machines.
#
# Configuration, TLS material, state, logs and pid files are real directories
# inside /opt/agent-cluster, not symlinks into /etc, /var/lib, /var/log and /run.
# A symlinked layout silently redirects a write to whatever filesystem the link
# names, so a state directory can land on a full root filesystem while the
# operator believes it lives under /opt. dpkg honours a conffile at any absolute
# path, so an operator edit under conf/ still survives an upgrade.
#
# Multiple roles may share one product root. Role-specific configuration,
# certificates, state, logs and pid files live below role directories so the
# Server and Endpoint packages can coexist on one host.
#
# Binaries are built statically (CGO disabled) so the package does not depend on
# the node libc; the SQLite driver is pure Go, so nothing is lost.
#
# Usage:
#   make-deb.sh --role <node|server|endpoint|config|provider> --dest <dir> [options]
#
# Options:
#   --role      node, server, endpoint, config or provider (required)
#   --dest      directory that receives the .deb (required)
#   --version   package version (default: derived from git)
#   --revision  package revision (default: a development revision derived from
#               the commit; pass 1 only for an authorised release)
#   --arch      target architecture (default: dpkg --print-architecture)
#   --config    site configuration a config package is built from (required for
#               --role config; there is no default, because the example template
#               installs a loopback configuration over the site's real one)
#   --config-role  role a config package configures: server or endpoint (required
#               for --role config)
#   --allow-example-config  build a config package from conf/node.<role>.conf.example
#               on purpose, for a local packaging check. Without it a config build
#               with no --config is refused.
#   --site      site identifier that suffixes a config package name, so two sites
#               produce distinguishable artifacts (required for --role config)
#   --cert      leaf certificate to embed (default: development certificate)
#   --key       private key paired with --cert (default: development key)
#   --ca        CA certificate (default: /opt/agent-cluster/certs/ca.pem)
#   --adapters  adapter JSON for the endpoint role; replaces the template value
#   --provider-type  Provider type a provider package carries (default: topsailai)
#   --build-dir staging tree root (default: .tmp/deb/build)
#   --keep      keep the staging tree for inspection
#
# The provider role builds agent-cluster-provider-topsailai. Its payload path is
# fixed, so an Adapter configuration names one executable and never has to be
# rewritten when the package version changes. The manifest beside the binary
# records the identity the binary reports, so the installed path and the identity
# still cannot disagree.

set -uo pipefail

SCRIPT_DIR=$(dirname "$(readlink -f "$0")")
PROJECT_DIR=$(dirname "${SCRIPT_DIR}")
LOCAL_CERTS="/opt/agent-cluster/certs"

# The program payload lives in one directory so a node can be inspected, backed
# up or removed as a unit. Entry points are symlinks in /usr/local/sbin, which is
# on the default PATH. Configuration, state, logs and pid files are real
# directories inside OPT_DIR, so the whole product is one real tree.
OPT_DIR="/opt/agent-cluster"
SBIN_DIR="/usr/local/sbin"

ROLE=""
DEST=""
VERSION=""
# The revision is empty by default so the script decides it, and the default is a
# development build: `0.dev<commit-time>.<short-commit>`. A release revision is
# never inferred, because a clean tree means only that the work is committed, not
# that a human approved shipping it. An explicit `--revision` is therefore the
# only way to produce a release, and it also keeps a test build deterministic.
REVISION=""
ARCH=""
CONFIG=""
# A config package carries one site's addresses and TLS identity, so building it
# from the example template installs a loopback configuration over the site's real
# one. That happened once: a release passed no configuration, the template was used
# silently, and installing the package replaced the node's node.conf with
# ENDPOINT_ID=local-endpoint and CHANNEL_ADDRESS=wss://127.0.0.1:53943, dropping
# the cluster to online(3)|offline(1). The fallback is therefore opt-in: a config
# build with no --config is refused unless the caller asks for the example on
# purpose, so an unset variable can never mean "ship the loopback template".
ALLOW_EXAMPLE_CONFIG=""
# A config package is built per site, so the role it configures cannot be inferred
# from the package name. --config-role names it explicitly.
CONFIG_ROLE=""
# A config package carries one site's identity, so two sites build packages with
# identical names and versions but different contents. dpkg cannot tell them
# apart, and installing the wrong one is accepted silently. --site suffixes the
# package name so the artifact itself states which site it belongs to.
SITE=""
CERT=""
KEY=""
CA="${LOCAL_CERTS}/ca.pem"
ADAPTERS=""
# A provider package carries one Provider type. The type names the payload
# directory and the package name, so two Provider types never share a path.
PROVIDER_TYPE="topsailai"
# The staging tree is where the package payload is assembled before dpkg-deb
# packs it. It is separate from --dest so the output directory holds only
# finished packages, and so a caller can place the staging tree on a different
# filesystem than the artifacts.
BUILD_DIR="${PROJECT_DIR}/.tmp/deb/build"
KEEP=0
PRINT_VERSION=0

function die() {
    echo "ERROR: $*" >&2
    exit 1
}

function warn() {
    echo "WARNING: $*" >&2
}

function usage() {
    sed -n '2,70p' "$0" | sed 's/^# \{0,1\}//' >&2
    exit 2
}

while [ $# -gt 0 ]; do
    case "$1" in
        --role) ROLE="${2:-}"; shift 2 ;;
        --dest) DEST="${2:-}"; shift 2 ;;
        --version) VERSION="${2:-}"; shift 2 ;;
        --revision) REVISION="${2:-}"; shift 2 ;;
        --arch) ARCH="${2:-}"; shift 2 ;;
        --config) CONFIG="${2:-}"; shift 2 ;;
        --allow-example-config) ALLOW_EXAMPLE_CONFIG=1; shift ;;
        --config-role) CONFIG_ROLE="${2:-}"; shift 2 ;;
        --site) SITE="${2:-}"; shift 2 ;;
        --cert) CERT="${2:-}"; shift 2 ;;
        --key) KEY="${2:-}"; shift 2 ;;
        --ca) CA="${2:-}"; shift 2 ;;
        --adapters) ADAPTERS="${2:-}"; shift 2 ;;
        --provider-type) PROVIDER_TYPE="${2:-}"; shift 2 ;;
        --build-dir) BUILD_DIR="${2:-}"; shift 2 ;;
        --keep) KEEP=1; shift ;;
        --print-version) PRINT_VERSION=1; shift ;;
        -h | --help) usage ;;
        *) die "unknown argument $1" ;;
    esac
done

# The release version has exactly one source: the VERSION file at the project
# root. Deriving it from git instead made the number a function of the commit
# count, so editing a document raised the version and no release could state a
# semantic version at all. The file is what lets a human decide that a change is
# a feature (raise x) or a fix (raise y), which is the whole point of the scheme.
#
# A missing or empty file is a hard failure rather than a fallback. A silent
# default produces a version nobody can explain, and the build still succeeds, so
# the mistake surfaces only when an operator compares two artifacts.
#
# A development build does not consume a version number. The base version stays
# put and the build stamp lives in the Debian revision, so a local build never
# burns a release number and never outranks the release it came from.
function default_version() {
    local version_file="${PROJECT_DIR}/VERSION" version
    if [ ! -f "${version_file}" ]; then
        echo "ERROR: ${version_file} is missing; the release version has one source" >&2
        return 1
    fi
    version=$(tr -d '[:space:]' <"${version_file}")
    if [ -z "${version}" ]; then
        echo "ERROR: ${version_file} is empty" >&2
        return 1
    fi
    # The scheme is 0.x.y and the major stays 0 until a human authorises 1.0.0.
    # Rejecting anything else here keeps a typo from producing a version the
    # release rules forbid, and it is the only place that can refuse it before an
    # artifact exists.
    case "${version}" in
        0.[0-9]*.[0-9]*) ;;
        *)
            echo "ERROR: ${version_file} holds '${version}'; the scheme is 0.x.y and the major stays 0 until 1.0.0 is authorised" >&2
            return 1
            ;;
    esac
    echo "${version}"
}

# The Debian revision, which is where a development build's identity lives.
#
# The default is always a development revision, `0.dev<commit-time>.<short-commit>`,
# whatever the tree state. A clean tree means only that the work is committed; it
# does not mean a human approved shipping it, so inferring the release revision
# from cleanliness would produce a release nobody authorised. A release revision
# is therefore reachable only through an explicit `--revision`, which is a
# deliberate act rather than an accident of the working tree.
#
# That form is chosen because it is the intersection of two grammars that
# disagree: Debian accepts `~` and `+`, and Docker rejects both as
# `invalid reference format`. The dot-and-hyphen form is legal in both, so one
# string can serve the package and the image.
#
# The leading `0` is what carries the ordering. Debian compares the revision
# lexically, so `0.dev...` sorts below `1`: a development build never outranks
# its own release, and installing the release is an upgrade rather than a
# downgrade. `~` would have expressed the same ordering and is unusable for the
# image, which is why it is gone.
#
# The timestamp comes from the commit, not from the build. A build-time stamp
# makes one commit produce different versions on two machines and inverts the
# order when a clock steps backwards; the commit's own time is reproducible.
#
# A snapshot produced by `git archive` carries no repository metadata, so the
# revision cannot be derived there. It refuses rather than guessing, because the
# only guess available is the release revision, and a snapshot is not evidence
# that anyone approved a release. A caller building from a snapshot states the
# revision explicitly.
function default_revision() {
    local commit_time short_commit
    if ! git -C "${PROJECT_DIR}" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
        echo "ERROR: cannot derive a development revision without git metadata; pass --revision explicitly" >&2
        return 1
    fi
    # The probe asks git whether it is inside a work tree rather than testing for
    # a `.git` directory, because this project is a subdirectory of the repository
    # and `.git` lives at the repository root. A `.git` test here is always false,
    # which silently disables the probe and makes every build look like a snapshot.
    # `--date=format` renders the commit's own recorded time zone, so the value
    # is the same on every builder whatever its TZ. `--date=format-local` renders
    # the commit instant in the builder's zone instead: under TZ=UTC it produced
    # 20261213085717 for a commit recorded at 20261213165717 +0800, so the same
    # commit yielded two versions depending on which packager built it.
    #
    # That difference is not cosmetic here. The ac_tool plugin package is built by
    # the host-level `dev-tools deb-build-cython-py3`, which derives its stamp with
    # `--date=format`, and the release set must carry one version: the archive
    # refuses a directory holding two, and a plugin package naming a different
    # version than the role packages cannot be installed as a set. The shared
    # packager is not owned by this repository, so this side adopts its derivation
    # rather than the reverse.
    commit_time=$(git -C "${PROJECT_DIR}" log -1 --date=format:%Y%m%d%H%M%S --format=%cd 2>/dev/null) || commit_time=""
    short_commit=$(git -C "${PROJECT_DIR}" rev-parse --short HEAD 2>/dev/null) || short_commit=""
    if [ -z "${commit_time}" ] || [ -z "${short_commit}" ]; then
        echo "ERROR: cannot derive the development revision; git reports no commit" >&2
        return 1
    fi
    echo "0.dev${commit_time}.${short_commit}"
}

# The version a binary reports about itself, which is never the Debian package
# version.
#
# The two differ by the revision: the package carries `0.1.0-1` or
# `0.1.0-0.dev...`, while the binary reports the product version `0.1.0`. The
# revision is packaging metadata, so injecting it would make the binary claim a
# version no release ever had, and an operator comparing the binary against a tag
# would find no such tag.
#
# The dirty fact does not travel here at all. It is reported in the binary's own
# `treeState` field, which is why this helper has nothing to strip: the version
# is pure by construction, and the helper exists so both injection sites route
# through one seam that states that rule.
function binary_version() {
    echo "${VERSION}"
}

# Resolves the package version once, so the printed value and the built value
# cannot disagree. Two callers need it: `--print-version`, which the `deb` target
# uses to pin one version for a whole run, and the build itself. A second copy of
# this logic would let the pinned value and the built value drift, and the drift
# would appear as a set of packages whose dependencies name a version that was
# never produced.
#
# A caller may pass the full package version, which already carries the revision.
# Splitting it keeps `--version 0.1.0-1` idempotent: the `deb` target pins the
# printed version and passes it back to every role build, so without the split the
# revision would be appended twice and produce `0.1.0-1-1`. The split runs only
# when no revision was given, so an explicit `--revision` still wins.
function resolve_version() {
    if [ -z "${VERSION}" ]; then
        VERSION=$(default_version) || return 1
    fi
    if [ -z "${REVISION}" ]; then
        case "${VERSION}" in
            *-*)
                REVISION="${VERSION#*-}"
                VERSION="${VERSION%%-*}"
                ;;
        esac
    fi
    if [ -z "${REVISION}" ]; then
        REVISION=$(default_revision) || return 1
    fi
    FULL_VERSION="${VERSION}-${REVISION}"
}

# The compatibility window a role package declares for its sibling packages.
#
# A patch release within one major.minor is interchangeable: the launcher, the
# daemon and the config schema do not change, so a patch bump must install alone
# instead of forcing every sibling package to be rebuilt at the same version. An
# exact pin cannot express that, because `=` means "this version and no other",
# so a one-line fix in the CLI forced the node package and all four site config
# packages to be rebuilt, and a forgotten rebuild left dpkg refusing the install.
#
# A minor release is a coordinated change, so the window closes at the next
# minor. The ceiling is not optional: a new launcher passing a flag an older
# binary does not register fails at startup, and an older launcher omitting a
# flag a newer binary requires fails the same way, so an unbounded `>=` would
# accept a pair that cannot run together.
#
# The floor is the .0 of the current minor rather than the version being built.
# Using the built version as the floor would reintroduce the defect for the next
# patch: a 1.5.3 endpoint would demand a 1.5.3 node, so the patch that motivated
# this window would still need every sibling rebuilt.
function compat_window() {
    local base="${VERSION%%-*}" major minor
    case "${base}" in
        *.*)
            major="${base%%.*}"
            minor="${base#*.}"
            minor="${minor%%.*}"
            ;;
        *)
            major="${base}"
            minor="0"
            ;;
    esac
    echo "${major}.${minor}.0 ${major}.$((minor + 1)).0"
}

# Renders one sibling dependency with the compatibility window, so the rule is
# stated once instead of repeating two bounds on every dependency line.
function version_range() {
    local window floor ceiling
    window=$(compat_window)
    floor="${window%% *}"
    ceiling="${window##* }"
    echo "$1 (>= ${floor}), $1 (<< ${ceiling})"
}

# Resolving the version is a separate mode so that one `make deb` run can pin a
# single version for every package. Each invocation otherwise re-derives it from
# git, and a commit landing between two builds yields a set whose role packages
# depend on a controller version that was never produced.
if [ "${PRINT_VERSION}" -eq 1 ]; then
    resolve_version || die "cannot resolve the package version"
    echo "${FULL_VERSION}"
    exit 0
fi

case "${ROLE}" in
    node | server | endpoint) ;;
    config)
        # A config package carries site data, so it must name the role it
        # configures. Without the role the server and endpoint config packages
        # would share one name and one version, and installing the second would
        # silently replace the first.
        case "${CONFIG_ROLE}" in
            server | endpoint) ;;
            *) die "--role config requires --config-role server or endpoint" ;;
        esac
        ;;
    provider)
        # A Provider type names a payload directory and a package name, so it must
        # be a plain lowercase token. A type carrying a slash would escape the
        # provider root, and a type carrying an uppercase letter would produce a
        # package name dpkg rejects.
        case "${PROVIDER_TYPE}" in
            *[!a-z0-9-]* | "") die "--provider-type must be lowercase letters, digits and hyphens, got '${PROVIDER_TYPE}'" ;;
        esac
        # The Mock Provider exists only to prove the protocol in tests, so it must
        # never reach a deployment. Rejecting the type here is the only place that
        # can stop it: the module directory exists, so the build would otherwise
        # succeed and produce an installable package.
        [ "${PROVIDER_TYPE}" != "mock" ] ||
            die "--provider-type mock is refused: the Mock Provider is a test artifact and is never packaged"
        ;;
    *) die "--role must be node, server, endpoint, config or provider" ;;
esac
[ -n "${DEST}" ] || die "--dest is required"

# Both directories are resolved to absolute paths before use. A relative value is
# taken against the caller's working directory, which is what a shell user
# expects, and resolving it here keeps the staging tree and the artifact path
# stable even though the builder changes directory while assembling the payload.
# readlink -m normalises the path without requiring it to exist yet.
DEST=$(readlink -m "${DEST}") || die "cannot resolve --dest ${DEST}"
BUILD_DIR=$(readlink -m "${BUILD_DIR}") || die "cannot resolve --build-dir ${BUILD_DIR}"
[ "${DEST}" != "${BUILD_DIR}" ] ||
    die "--dest and --build-dir must differ; the staging tree must not sit in the output directory"

# A version that cannot be resolved is a build failure, not an empty string. The
# script runs without `set -e`, so a bare assignment would swallow the error and
# produce a package whose version is blank.
resolve_version || die "cannot resolve the package version"
[ -n "${ARCH}" ] || ARCH=$(dpkg --print-architecture 2>/dev/null) ||
    die "cannot determine the target architecture; pass --arch"
BUILD_TIME=$(date -u +%Y-%m-%dT%H:%M:%SZ)
# The tree state is decided once per package build, at build time, and never by the
# running process: a binary cannot observe the tree state of the machine it happens
# to run on. It is a separate field rather than a suffix on the commit, because a
# dirty tree means the binary contains code that is not in HEAD and reporting the
# bare hash would point an investigation at source that does not match the running
# bytes.
#
# The probe asks git whether it is inside a work tree rather than testing for a
# `.git` directory, because this project is a subdirectory of the repository and
# `.git` lives at the repository root. A `.git` test here is always false, which
# silently labels a dirty build clean.
if git -C "${PROJECT_DIR}" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    if git -C "${PROJECT_DIR}" diff --quiet HEAD 2>/dev/null; then
        TREE_STATE="clean"
    else
        TREE_STATE="dirty"
    fi
else
    TREE_STATE="unknown"
fi
# The control Version field carries the plain upstream version and the Debian
# revision, with no epoch. The epoch existed to outrank versions installed under
# an older numbering scheme, and this project has no such history to preserve:
# the fleet is small, every node is reinstalled from scratch, and an epoch would
# add a component that has to be reasoned about forever. A version that starts at
# 0.1.0 and only ever rises needs no epoch to sort correctly.
CONTROL_VERSION="${FULL_VERSION}"
# A config package is named after the role it configures and the site it belongs
# to. The role keeps the server and endpoint config packages distinct; the site
# keeps two sites' packages distinct, because they carry identical names and
# versions but different contents and dpkg would accept the wrong one silently.
# The unsuffixed name stays available as a virtual package, so a generic binary
# package can depend on it without naming any site.
if [ "${ROLE}" = "config" ]; then
    [ -n "${SITE}" ] || die "--site is required for --role config; without it two sites build indistinguishable packages"
    case "${SITE}" in
        *[!a-z0-9-]* | "") die "--site must be lowercase letters, digits and hyphens, got '${SITE}'" ;;
    esac
    CONFIG_PACKAGE_BASE="agent-cluster-config-${CONFIG_ROLE}"
    PACKAGE="${CONFIG_PACKAGE_BASE}-${SITE}"
elif [ "${ROLE}" = "provider" ]; then
    # A provider package is named after the Provider type it carries, so two
    # Provider types never collide and an operator reading dpkg output knows which
    # Provider a package installs.
    PACKAGE="agent-cluster-provider-${PROVIDER_TYPE}"
else
    PACKAGE="agent-cluster-${ROLE}"
fi
# The config role builds the configuration for another role, so every decision
# that depends on the role being configured reads this value instead of ROLE.
# Without it a config build would look for conf/<role>/node.config.conf.example and
# would never append the endpoint-only keys.
EFFECTIVE_ROLE="${ROLE}"
[ "${ROLE}" = "config" ] && EFFECTIVE_ROLE="${CONFIG_ROLE}"
# The control description names what the package actually provides. A config
# package provides the site configuration for a role, not the role itself, and
# saying otherwise would mislead an operator reading dpkg output. A provider
# package provides one Provider CLI, not a node role.
if [ "${ROLE}" = "config" ]; then
    ROLE_PHRASE="the ${EFFECTIVE_ROLE} configuration for this site"
elif [ "${ROLE}" = "provider" ]; then
    ROLE_PHRASE="the ${PROVIDER_TYPE} Provider CLI"
else
    ROLE_PHRASE="the ${ROLE} role"
fi
MAINTAINER="DawsonLin <dawson@yunify.com>"

BUILD_ROOT="${BUILD_DIR}/${ROLE}"
PKG_ROOT="${BUILD_ROOT}/root"
DEB_PATH="${DEST}/${PACKAGE}_${FULL_VERSION}_${ARCH}.deb"

function cleanup() {
    if [ "${KEEP}" -eq 1 ]; then
        echo "staging tree kept at ${BUILD_ROOT}"
        return
    fi
    rm -rf "${BUILD_ROOT}"
}
trap cleanup EXIT

rm -rf "${BUILD_ROOT}"
mkdir -p "${PKG_ROOT}/DEBIAN" "${DEST}" || die "cannot create ${BUILD_ROOT}"

# Installs one file into the package tree with an explicit mode.
function add_file() {
    local source="$1"
    local target="$2"
    local mode="$3"
    [ -f "${source}" ] || die "missing ${source}"
    mkdir -p "$(dirname "${PKG_ROOT}${target}")" || die "cannot create ${target}"
    install -m "${mode}" "${source}" "${PKG_ROOT}${target}" ||
        die "cannot install ${target}"
}

# Installs one directory into the package tree with an explicit mode.
function add_dir() {
    local target="$1"
    local mode="$2"
    mkdir -p "${PKG_ROOT}${target}" || die "cannot create ${target}"
    chmod "${mode}" "${PKG_ROOT}${target}" || die "cannot restrict ${target}"
}

# Adds a symlink to the package tree.
function add_link() {
    local target="$1"
    local destination="$2"
    mkdir -p "$(dirname "${PKG_ROOT}${target}")" || die "cannot create ${target}"
    ln -sfn "${destination}" "${PKG_ROOT}${target}" || die "cannot link ${target}"
}

# Installs the shipped skill tree beside the CLI.
#
# The skills are documents plus the scripts those documents tell an operator to
# run, so the tree is copied with its own layout and its own modes rather than
# flattened into one directory. A behaviour script that loses its executable bit
# still runs through the interpreter, but the executor's shebang is what the
# trigger wrapper points at, so the mode is part of what the document promises.
#
# Only tracked files are copied. The tree carries a .gitignore and, after any
# local run, __pycache__ directories; shipping either would put a repository
# artifact and a build by-product into a product payload, and the by-product is
# also stale the moment the source changes.
#
# The tree is installed under the product root rather than under /usr/share so
# the whole product stays one directory, which is the same reason conf/, certs/
# and data/ are real directories there.
function add_skills_tree() {
    local source_root="${PROJECT_DIR}/skills"
    [ -d "${source_root}" ] || die "missing skill tree ${source_root}"
    local target_root="${OPT_DIR}/skills"
    local listing
    listing=$(cd "${PROJECT_DIR}" && git ls-files -- skills 2>/dev/null) || listing=""
    if [ -z "${listing}" ]; then
        # A build from an exported tree has no index, so the tracked-file filter
        # is unavailable. The same exclusions are applied by path instead, so the
        # fallback ships the same set rather than a larger one.
        listing=$(cd "${source_root}" && find . -type f \
            ! -path '*/__pycache__/*' ! -path '*/bin/*' ! -name '.gitignore' |
            sed 's|^\./||' | sort) || listing=""
    fi
    local count=0
    local relative
    while IFS= read -r relative; do
        [ -n "${relative}" ] || continue
        case "${relative}" in
            skills/.gitignore|*/__pycache__/*|*/bin/*) continue ;;
        esac
        relative="${relative#skills/}"
        local source="${source_root}/${relative}"
        [ -f "${source}" ] || continue
        local mode=0644
        [ -x "${source}" ] && mode=0755
        add_file "${source}" "${target_root}/${relative}" "${mode}"
        count=$((count + 1))
    done <<<"${listing}"
    # An empty payload would install a directory that promises skills and holds
    # none, which reads as a working install until an operator opens it.
    [ "${count}" -gt 0 ] || die "the skill tree shipped no file"
    echo "  skills  : ${count} files under ${target_root}"
}

# Adds the /opt layout directories that make one directory show the whole product.
#
# The program payload lives under /opt/agent-cluster, and configuration, TLS
# material, state, logs and pid files are real directories beside the controller
# rather than symlinks into /etc, /var/lib, /var/log and /run. The controller
# resolves every relative path against its own directory, so conf/<role>/node.conf,
# certs/, data/, logs/ and run/ resolve without any absolute override in the
# configuration.
#
# Real directories are deliberate: a symlinked layout silently redirects a write
# to whatever filesystem the link names, so a state directory can land on a full
# root filesystem while the operator believes it lives under /opt. One real tree
# also makes backup, removal and inspection a single-path operation.
#
# run/ is created empty on purpose. It holds pid files only, so a package must not
# ship a stale pid that would make the controller believe a daemon is running.
function add_layout_dirs() {
    add_dir "${OPT_DIR}/conf" 0755
    add_dir "${OPT_DIR}/certs" 0755
    add_dir "${OPT_DIR}/data" 0750
    add_dir "${OPT_DIR}/logs" 0750
    add_dir "${OPT_DIR}/run" 0755
    add_dir "${OPT_DIR}/conf/${EFFECTIVE_ROLE}" 0755
    add_dir "${OPT_DIR}/certs/${EFFECTIVE_ROLE}" 0755
    add_dir "${OPT_DIR}/data/${EFFECTIVE_ROLE}" 0750
    add_dir "${OPT_DIR}/logs/${EFFECTIVE_ROLE}" 0750
    add_dir "${OPT_DIR}/run/${EFFECTIVE_ROLE}" 0755
}

# Adds only the directories the config package populates. State, logs and pid
# files belong to the binary package, so a config package does not claim them.
# Declaring conf/ and certs/ in both packages is intentional: dpkg reports a
# conflict only when two packages ship the same file, not when they share a
# directory.
function add_config_layout_dirs() {
    add_dir "${OPT_DIR}/conf" 0755
    add_dir "${OPT_DIR}/certs" 0755
    add_dir "${OPT_DIR}/conf/${EFFECTIVE_ROLE}" 0755
    add_dir "${OPT_DIR}/certs/${EFFECTIVE_ROLE}" 0755
}
# Builds one static binary into the package tree.
#
# The version identity is injected so the installed binary can state which
# release it came from. `binary_version` rather than `VERSION`: the Debian
# revision belongs to the package, not to the binary's own identity, and the
# manifest already records it separately. The dirty fact reaches the binary
# through `TreeState`, which is why the version it reports stays a version a
# release actually had.
#
# The commit is read from the working tree once per build. A packaged binary that
# cannot name its source revision is indistinguishable from one built from a
# different commit under the same version, which is exactly the ambiguity an
# operator is trying to resolve when they ask a binary what it is.
function build_binary() {
    local pkg="$1"
    local target="$2"
    local commit
    commit=$(cd "${PROJECT_DIR}" && git rev-parse HEAD 2>/dev/null) || commit="unknown"
    ( cd "${PROJECT_DIR}" && CGO_ENABLED=0 go build -trimpath \
        -ldflags "-s -w -X topsailai_agent_cluster/internal/version.Version=$(binary_version) -X topsailai_agent_cluster/internal/version.Commit=${commit} -X topsailai_agent_cluster/internal/version.TreeState=${TREE_STATE} -X topsailai_agent_cluster/internal/version.BuildDate=${BUILD_TIME}" \
        -o "${PKG_ROOT}${target}" "${pkg}" ) ||
        die "static build failed for ${pkg}"
    chmod 0755 "${PKG_ROOT}${target}" || die "cannot set mode on ${target}"
}

# Writes the copyright file Debian policy expects under /usr/share/doc.
function add_copyright() {
    local target="/usr/share/doc/${PACKAGE}/copyright"
    mkdir -p "$(dirname "${PKG_ROOT}${target}")" || die "cannot create ${target}"
    {
        echo "Copyright (c) DawsonLin."
        echo "Internal distribution only; no public license is granted."
        echo ""
        echo "Built from the topsailai_agent_cluster project."
    } >"${PKG_ROOT}${target}" || die "cannot write ${target}"
    chmod 0644 "${PKG_ROOT}${target}"
}

# Writes the control file. Installed-Size is the on-disk size in KiB, which dpkg
# uses to plan disk usage before unpacking.
function write_control() {
    local depends="$1"
    local conflicts="$2"
    local description="$3"
    local installed_size
    installed_size=$(du -sk "${PKG_ROOT}" | cut -f1)

    {
        echo "Package: ${PACKAGE}"
        echo "Version: ${CONTROL_VERSION}"
        echo "Architecture: ${ARCH}"
        echo "Maintainer: ${MAINTAINER}"
        echo "Installed-Size: ${installed_size}"
        echo "Section: admin"
        echo "Priority: optional"
        echo "Depends: ${depends}"
        # A site-suffixed config package also provides the unsuffixed name, so a
        # generic binary package can depend on one stable name instead of naming
        # a site. The version is included because the binary package pins it.
        if [ -n "${CONFIG_PACKAGE_BASE:-}" ]; then
            echo "Provides: ${CONFIG_PACKAGE_BASE} (= ${CONTROL_VERSION})"
        fi
        if [ -n "${conflicts}" ]; then
            echo "Conflicts: ${conflicts}"
        fi
        echo "Description: ${description}"
        echo " Agent Cluster is a provider-neutral management plane: a Server"
        echo " collects inventory from machine-scoped Endpoints and routes"
        echo " operator commands back to them."
        echo " ."
        echo " This package provides ${ROLE_PHRASE}."
    } >"${PKG_ROOT}/DEBIAN/control" || die "cannot write the control file"
    chmod 0644 "${PKG_ROOT}/DEBIAN/control"
}

# Installs the role configuration as the conffile. The template's relative paths
# are kept unchanged: the packaged controller resolves them against
# /opt/agent-cluster, where conf, certs, data, logs and run are real directories
# beside the controller. One configuration shape therefore serves both the bundle
# and the package, and no absolute override has to be appended.
#
# The conffiles live under /opt/agent-cluster/conf rather than /etc. dpkg honours
# a conffile at any absolute path, so an operator edit still survives an upgrade;
# keeping them beside the controller is what makes the whole product one real
# directory instead of a directory of links into the policy locations.
function write_role_config() {
    local template="$1"
    local config="${OPT_DIR}/conf/${EFFECTIVE_ROLE}/node.conf"

    add_file "${template}" "${config}" 0640

    # The endpoint package ships command-allowlist.conf, so the packaged
    # configuration must reference it. A site configuration replaces the template
    # wholesale and may not carry the key, and an empty path makes the Endpoint
    # skip loading the allowlist entirely, which permits every command instead of
    # failing closed. Append the relative path only when the configuration does
    # not already set one, so a site that points elsewhere keeps its own value.
    if [ "${EFFECTIVE_ROLE}" = "endpoint" ]; then
        if ! grep -qE '^[[:space:]]*COMMAND_ALLOWLIST_FILE=' \
            "${PKG_ROOT}${config}"; then
            {
                echo ""
                echo "# The package ships this conffile beside the controller."
                echo "COMMAND_ALLOWLIST_FILE=command-allowlist.conf"
            } >>"${PKG_ROOT}${config}" ||
                die "cannot append the allowlist path"
        fi
    fi

    # An adapter override is appended because the last assignment wins and the
    # value must stay single-quoted for the shell that sources it.
    if [ -n "${ADAPTERS}" ]; then
        [ "${EFFECTIVE_ROLE}" = "endpoint" ] || die "--adapters only applies to the endpoint role"
        case "${ADAPTERS}" in
            *"'"*) die "--adapters must not contain a single quote" ;;
        esac
        {
            echo ""
            echo "# Adapter override supplied when the package was built."
            echo "ADAPTERS='${ADAPTERS}'"
        } >>"${PKG_ROOT}${config}" ||
            die "cannot append the adapter override"
    fi

    echo "${config}" >"${PKG_ROOT}/DEBIAN/conffiles" ||
        die "cannot write conffiles"
    # The allowlist is a conffile too: an operator edits it in place, so an upgrade
    # must not silently replace the policy in force with the shipped default.
    if [ "${EFFECTIVE_ROLE}" = "endpoint" ]; then
        echo "${OPT_DIR}/conf/${EFFECTIVE_ROLE}/command-allowlist.conf" >>"${PKG_ROOT}/DEBIAN/conffiles" ||
            die "cannot register the allowlist conffile"
    fi
    # The TLS material is a conffile for the same reason, and the consequence of
    # omitting it is worse. A site replaces the shipped development certificate
    # with its own identity, and the certificate subject is what names the node to
    # its peer. Without a conffile entry dpkg overwrites that identity on every
    # upgrade, so the certificate silently reverts to the build host's name while
    # node.conf keeps the site ENDPOINT_ID. The hello identity then disagrees with
    # the certificate and the Server rejects the connection, which looks like a
    # network fault. Registering the material keeps the operator's copy in force
    # and leaves the shipped copy as a .dpkg-dist file to compare against.
    echo "${OPT_DIR}/certs/${EFFECTIVE_ROLE}/ca.pem" >>"${PKG_ROOT}/DEBIAN/conffiles" ||
        die "cannot register the CA conffile"
    echo "${OPT_DIR}/certs/${EFFECTIVE_ROLE}/node.pem" >>"${PKG_ROOT}/DEBIAN/conffiles" ||
        die "cannot register the certificate conffile"
    echo "${OPT_DIR}/certs/${EFFECTIVE_ROLE}/node-key.pem" >>"${PKG_ROOT}/DEBIAN/conffiles" ||
        die "cannot register the private key conffile"
    chmod 0644 "${PKG_ROOT}/DEBIAN/conffiles"
}

# Warns about values a real deployment must replace before the package is used.
function warn_placeholders() {
    local config="$1"
    if grep -q "127.0.0.1" "${config}"; then
        warn "the configuration still points at 127.0.0.1; pass --config with the site addresses"
    fi
}

# Resolves the TLS material, defaulting to the development certificates so a
# local package can be built without extra arguments.
function resolve_tls() {
    if [ -z "${CERT}" ]; then
        case "${EFFECTIVE_ROLE}" in
            server) CERT="${LOCAL_CERTS}/server.pem" ;;
            endpoint) CERT="${LOCAL_CERTS}/node.pem" ;;
        esac
        [ -n "${CERT}" ] && warn "using the development certificate ${CERT}; pass --cert for a real deployment"
    fi
    if [ -z "${KEY}" ]; then
        case "${EFFECTIVE_ROLE}" in
            server) KEY="${LOCAL_CERTS}/server-key.pem" ;;
            endpoint) KEY="${LOCAL_CERTS}/node-key.pem" ;;
        esac
        [ -n "${KEY}" ] && warn "using the development key ${KEY}; pass --key for a real deployment"
    fi
    [ -f "${CERT}" ] || die "missing certificate ${CERT}"
    [ -f "${KEY}" ] || die "missing private key ${KEY}"
    [ -f "${CA}" ] || die "missing CA ${CA}"
}

# Builds the role-independent controller package.
function build_node_package() {
    add_file "${SCRIPT_DIR}/agent-clusterctl" "${OPT_DIR}/agent-clusterctl" 0755
    add_file "${SCRIPT_DIR}/lib/cli-env.sh" "${OPT_DIR}/lib/cli-env.sh" 0644
    add_file "${SCRIPT_DIR}/agent-cluster-node-setup" \
        "${OPT_DIR}/bin/agent-cluster-node-setup" 0755
    add_link "${SBIN_DIR}/agent-clusterctl" "${OPT_DIR}/agent-clusterctl"
    add_link "${SBIN_DIR}/agent-cluster-node-setup" "${OPT_DIR}/bin/agent-cluster-node-setup"
    add_copyright

    write_control "bash (>= 4.0), coreutils, dpkg" "" \
        "Agent Cluster node controller and CLI configuration helper"
}

# Builds one role package: the binary and its command entry points only.
#
# Configuration and TLS material are shipped by the matching config package, so
# this package is identical on every machine of the same architecture. A site
# identity therefore never enters a binary artifact, and replacing a binary
# cannot overwrite the identity the site installed.
function build_role_package() {
    build_binary "./src/main/agent-cluster-${ROLE}" "${OPT_DIR}/bin/agent-cluster-${ROLE}"
    add_link "${SBIN_DIR}/agent-cluster-${ROLE}" "${OPT_DIR}/bin/agent-cluster-${ROLE}"
    if [ "${ROLE}" = "endpoint" ]; then
        # The CLI keeps its native name, which is also the name it prints in its
        # own usage text. The product-facing aliases are symlinks to it, so every
        # spelling reaches the same binary and none is a second copy.
        build_binary "./src/main/agent-cluster-cli" "${OPT_DIR}/bin/agent-cluster-cli"
        add_link "${SBIN_DIR}/agent-cluster-cli" "${OPT_DIR}/bin/agent-cluster-cli"
        add_link "${SBIN_DIR}/topsailai_agent_cluster" "agent-cluster-cli"
        add_link "${SBIN_DIR}/topsailai2" "agent-cluster-cli"
        # The skills document the CLI surface, so they ship with the package that
        # installs the CLI. A Server-only node has no operator CLI and therefore
        # no reader for them, which is why this is not part of the shared layout.
        add_skills_tree
    fi
    add_layout_dirs
    add_copyright

    # The init-system unit ships with the binary package, not with the config
    # package, because the unit describes how to run the binary and the config
    # package describes what the binary reads. A node that installs the binary
    # without a config package therefore still has a unit, and the unit fails on a
    # missing EnvironmentFile rather than the node silently having no supervision at
    # all.
    #
    # The template is specialised here rather than at build time for the whole
    # script, because @ROLE@ differs per package and one shared substitution would
    # make the last package built decide the content of every unit.
    add_file "${SCRIPT_DIR}/deb/agent-cluster-role.service" \
        "/lib/systemd/system/agent-cluster-${ROLE}.service" 0644
    sed -i "s|@ROLE@|${ROLE}|g; s|@OPT_DIR@|${OPT_DIR}|g" \
        "${PKG_ROOT}/lib/systemd/system/agent-cluster-${ROLE}.service" ||
        die "cannot specialise the ${ROLE} unit"

    # The maintainer scripts are what make the unit take effect at install time
    # instead of waiting for an operator to enable it by hand. Both are specialised
    # with the same role substitution as the unit.
    add_file "${SCRIPT_DIR}/deb/postinst.role" "/DEBIAN/postinst" 0755
    sed -i "s|@ROLE@|${ROLE}|g" "${PKG_ROOT}/DEBIAN/postinst" ||
        die "cannot specialise the ${ROLE} postinst"
    add_file "${SCRIPT_DIR}/deb/prerm.role" "/DEBIAN/prerm" 0755
    sed -i "s|@ROLE@|${ROLE}|g" "${PKG_ROOT}/DEBIAN/prerm" ||
        die "cannot specialise the ${ROLE} prerm"

    # The config package is a hard dependency rather than a recommendation: the
    # daemon cannot start without node.conf and its TLS material, so installing
    # the binary alone would leave a service that fails on every start.
    #
    # The dependency is a compatibility window rather than an exact pin, so a
    # patch release of this package installs without rebuilding the node package
    # or any site config package. See compat_window for why the window closes at
    # the next minor instead of staying open.
    if [ "${ROLE}" = "endpoint" ]; then
        write_control "$(version_range agent-cluster-node), $(version_range agent-cluster-config-endpoint), bash (>= 4.0), coreutils" \
            "" \
            "Agent Cluster endpoint daemon and operator CLI"
    else
        write_control "$(version_range agent-cluster-node), $(version_range agent-cluster-config-server), bash (>= 4.0), coreutils" \
            "" \
            "Agent Cluster server daemon"
    fi
}

# Builds the configuration package for one role: the conffile, the TLS material
# and, for the endpoint role, the allowlist. It ships no catalog, because the catalog
# is Provider-side configuration an operator installs by hand.
#
# This package carries site data, so it is built per site and is not
# interchangeable between machines. Keeping it separate is what lets the binary
# packages stay generic, and it also keeps a private key out of an artifact that
# is copied to every node.
function build_config_package() {
    # A config package is the only artifact that carries site data, so it must be
    # built from the site's own configuration. Falling back to the example template
    # is what shipped a loopback configuration to a real cluster: the package
    # installed cleanly, dpkg reported "Installing new version of config file", and
    # the node's node.conf became ENDPOINT_ID=local-endpoint with
    # CHANNEL_ADDRESS=wss://127.0.0.1:53943. Nothing failed at build time, and the
    # only warning was a line about 127.0.0.1 buried in make output.
    #
    # The fallback is therefore opt-in. An unset --config is refused rather than
    # read as "use the example", because the two cases are indistinguishable at the
    # call site and only one of them is safe. --allow-example-config states the
    # intent explicitly, so a local packaging check still works while a release
    # cannot silently ship the template.
    local template="${CONFIG}"
    if [ -z "${template}" ]; then
        if [ -z "${ALLOW_EXAMPLE_CONFIG}" ]; then
            die "--config is required for --role config; a config package carries one site's addresses and TLS identity, and building it from conf/node.${EFFECTIVE_ROLE}.conf.example would install a loopback configuration over the site's real one. Pass --config <site node.conf>, or --allow-example-config for a local packaging check that is not deployed"
        fi
        template="${PROJECT_DIR}/conf/node.${EFFECTIVE_ROLE}.conf.example"
        warn "building the ${EFFECTIVE_ROLE} config package from the example template because --allow-example-config was given; this package must not be installed on a real node"
    fi
    [ -f "${template}" ] || die "missing configuration template ${template}"
    # An explicit --config can still name the example template, or a copy of it, and
    # that path is indistinguishable from a real site file at the call site: the
    # build exits 0 and the package installs a loopback configuration. Measured:
    # `--config conf/node.endpoint.conf.example` exited 0 and produced a package
    # whose node.conf was byte-identical to the template, with only a warning. The
    # check is therefore on the content, not only on the path, so a renamed copy is
    # refused too. --allow-example-config remains the one way to say "I meant this".
    if [ -z "${ALLOW_EXAMPLE_CONFIG}" ]; then
        local example="${PROJECT_DIR}/conf/node.${EFFECTIVE_ROLE}.conf.example"
        if [ "${template}" = "${example}" ]; then
            die "--config names the example template ${example}; a config package built from it installs a loopback configuration over the site's real one. Pass the site's own node.conf, or --allow-example-config for a local packaging check that is not deployed"
        fi
        if [ -f "${example}" ] && cmp -s "${template}" "${example}"; then
            die "--config ${template} is byte-identical to the example template ${example}; a config package built from it installs a loopback configuration over the site's real one. Pass the site's own node.conf, or --allow-example-config for a local packaging check that is not deployed"
        fi
    fi
    warn_placeholders "${template}"
    # The configuration file decides which role the launcher starts, because
    # agent-clusterctl reads ROLE from it and nothing else. A config package built
    # for one role from a file that declares another therefore installs a
    # configuration that starts the wrong process: the launcher obeys the file, so
    # a server config package carrying ROLE=endpoint restarts the Endpoint with the
    # Server's paths and fails on the first Server-only key. That defect reached a
    # node once, because --config-role and the file's own ROLE were never compared
    # and every other check passed. Comparing them here is the only place that can
    # refuse the combination before it becomes an installable package.
    local declared_role
    declared_role=$(sed -n 's/^[[:space:]]*ROLE=//p' "${template}" | tail -n 1 | tr -d "\"' \t")
    [ -n "${declared_role}" ] ||
        die "${template} declares no ROLE; a config package must name the role it starts"
    [ "${declared_role}" = "${EFFECTIVE_ROLE}" ] ||
        die "${template} declares ROLE=${declared_role} but the package is built for ${EFFECTIVE_ROLE}; the launcher reads ROLE from this file, so the package would start the wrong process"
    resolve_tls

    write_role_config "${template}"
    add_file "${CA}" "${OPT_DIR}/certs/${EFFECTIVE_ROLE}/ca.pem" 0644
    add_file "${CERT}" "${OPT_DIR}/certs/${EFFECTIVE_ROLE}/node.pem" 0644
    add_file "${KEY}" "${OPT_DIR}/certs/${EFFECTIVE_ROLE}/node-key.pem" 0600
    # The endpoint configuration names conf/command-allowlist.conf, which is a real
    # file beside the controller. Without it the Endpoint refuses to start, because
    # a missing allowlist is a configuration error rather than an implicit
    # unrestricted policy.
    if [ "${EFFECTIVE_ROLE}" = "endpoint" ]; then
        add_file "${PROJECT_DIR}/conf/command-allowlist.conf.example" \
            "${OPT_DIR}/conf/${EFFECTIVE_ROLE}/command-allowlist.conf" 0640
        # The CLI env file is written from node.conf, so the hook belongs to the
        # package that installs node.conf rather than to the binary package.
        add_file "${SCRIPT_DIR}/deb/postinst.endpoint" "/DEBIAN/postinst" 0755
    fi
    add_config_layout_dirs
    add_copyright

    # Two config packages install the same certificate paths, so they cannot
    # coexist on one machine. Declaring the conflict turns a dpkg file clash into
    # an explicit refusal. The conflict names the unsuffixed virtual package,
    # because every site-suffixed config package provides it, so one entry covers
    # every site without naming any of them.
    if [ "${EFFECTIVE_ROLE}" = "endpoint" ]; then
        write_control "$(version_range agent-cluster-node), bash (>= 4.0), coreutils" \
            "${CONFIG_PACKAGE_BASE}" \
            "Agent Cluster endpoint configuration and TLS identity for site ${SITE}"
    else
        write_control "$(version_range agent-cluster-node), bash (>= 4.0), coreutils" \
            "${CONFIG_PACKAGE_BASE}" \
            "Agent Cluster server configuration and TLS identity for site ${SITE}"
    fi
}

# Builds the optional Provider CLI package.
#
# The payload path is fixed, so a new build replaces the executable an Adapter
# runs instead of adding a directory beside it. The Provider's own identity is
# recorded in manifest.json beside the binary, and the postinst compares the
# installed bytes and the reported identity against that manifest, because a fixed
# path alone never proves which build is installed.
#
# This package is deliberately independent of every other package. The Endpoint
# package neither depends on nor recommends any Provider, so a node can run with
# zero Adapters and a Provider can be installed, upgraded or removed without
# touching the Endpoint. The Mock Provider is never packaged: it exists only to
# prove the protocol in tests.
function build_provider_package() {
    local module_dir="${PROJECT_DIR}/providers/${PROVIDER_TYPE}"
    [ -d "${module_dir}" ] || die "missing Provider module ${module_dir}"
    # The payload path is fixed rather than versioned. A versioned directory made
    # "installed" different from "activated", but it also wrote the version into
    # every site configuration, so each Provider release required a configuration
    # package rebuild, and a forgotten rewrite left a healthy Endpoint running the
    # previous binary with no error. dpkg also removed the previous directory on
    # upgrade, so the rollback the versioned layout promised was never available.
    # The accepted consequence is that installing this package replaces the bytes
    # an Adapter runs, and a rollback is a reinstall of the previous package.
    local payload_dir="${OPT_DIR}/providers/${PROVIDER_TYPE}"
    local binary="${payload_dir}/agent-cluster-provider-${PROVIDER_TYPE}"
    local manifest="${payload_dir}/manifest.json"

    # The Provider is a separate Go module, so it is built from its own directory
    # rather than through the root module. The caches are pinned under .tmp so a
    # package build never writes outside the workspace.
    local go_cache="${PROJECT_DIR}/.tmp/go-cache"
    local go_tmp="${PROJECT_DIR}/.tmp/go-tmp"
    mkdir -p "${go_cache}" "${go_tmp}" || die "cannot create the Go cache directories"

    # The Provider reports the release version the package carries, injected here
    # rather than maintained as a literal in the source. Two literals would drift:
    # the source constant is edited by hand while the package version comes from
    # --version, and nothing would compare them. `-X` only works on a var, which
    # is why providerVersion is declared as one; on a const it is a silent no-op
    # that exits 0 and leaves the literal in place.
    #
    # VERSION rather than FULL_VERSION: the Debian revision belongs to the
    # package, not to the Provider's own identity, and the manifest already
    # records the two separately.
    #
    # The commit, tree state and build date are injected too, because the Provider
    # answers -v with the same nine-field contract every other binary in the product
    # uses. A Provider that reported only its version would be the one component an
    # inspection script could not read, and the operator diagnosing a deployment is
    # exactly the person who needs the commit.
    local provider_commit
    provider_commit=$(cd "${PROJECT_DIR}" && git rev-parse HEAD 2>/dev/null) || provider_commit="unknown"
    ( cd "${module_dir}" && CGO_ENABLED=0 GOCACHE="${go_cache}" GOTMPDIR="${go_tmp}" \
        go build -trimpath -ldflags "-s -w -X main.providerVersion=$(binary_version) -X main.providerCommit=${provider_commit} -X main.providerTreeState=${TREE_STATE} -X main.providerBuildDate=${BUILD_TIME}" \
        -o "${PKG_ROOT}${binary}" ./src ) ||
        die "static build failed for the ${PROVIDER_TYPE} Provider"
    chmod 0755 "${PKG_ROOT}${binary}" || die "cannot set mode on ${binary}"

    # The identity is read from the binary that was just built, so the manifest
    # cannot describe a different build than the one shipped.
    local describe_request='{"protocol":"agent-cluster-adapter","major":1,"minor":0,"request_id":"package-identity","function":"describe","adapter_id":"package-identity","deadline_at_ms":9999999999999,"budget":{"max_stdout_bytes":1048576,"max_stderr_bytes":65536,"max_records":10000},"payload":{}}'
    local describe_response
    describe_response=$(printf '%s' "${describe_request}" | "${PKG_ROOT}${binary}") ||
        die "the ${PROVIDER_TYPE} Provider did not answer describe"
    local provider_version descriptor_revision
    provider_version=$(printf '%s' "${describe_response}" | sed -n 's/.*"provider_version":"\([^"]*\)".*/\1/p')
    descriptor_revision=$(printf '%s' "${describe_response}" | sed -n 's/.*"descriptor_revision":"\([^"]*\)".*/\1/p')
    [ -n "${provider_version}" ] || die "the ${PROVIDER_TYPE} Provider reported no provider_version"
    [ -n "${descriptor_revision}" ] || die "the ${PROVIDER_TYPE} Provider reported no descriptor_revision"
    local digest
    digest=$(sha256sum "${PKG_ROOT}${binary}" | cut -d' ' -f1)

    mkdir -p "$(dirname "${PKG_ROOT}${manifest}")" || die "cannot create ${manifest}"
    {
        echo "{"
        echo "  \"provider_type\": \"${PROVIDER_TYPE}\","
        echo "  \"provider_version\": \"${provider_version}\","
        echo "  \"descriptor_revision\": \"${descriptor_revision}\","
        echo "  \"protocol\": \"agent-cluster-adapter\","
        echo "  \"protocol_major\": 1,"
        echo "  \"protocol_minimum_minor\": 0,"
        echo "  \"protocol_maximum_minor\": 0,"
        echo "  \"package_version\": \"${FULL_VERSION}\","
        echo "  \"sha256\": \"${digest}\""
        echo "}"
    } >"${PKG_ROOT}${manifest}" || die "cannot write ${manifest}"
    chmod 0644 "${PKG_ROOT}${manifest}"

    # The postinst carries the Provider type and the package version, because it
    # verifies the version this package installed and never guesses it.
    add_file "${SCRIPT_DIR}/deb/postinst.provider" "/DEBIAN/postinst" 0755
    sed -i "s/@PROVIDER_TYPE@/${PROVIDER_TYPE}/g; s/@PACKAGE_VERSION@/${FULL_VERSION}/g" \
        "${PKG_ROOT}/DEBIAN/postinst" || die "cannot specialise the postinst"

    add_copyright

    # No dependency on the Endpoint package and none on the node controller: a
    # Provider CLI is a standalone executable the Endpoint invokes, so installing
    # it must not pull in a role.
    write_control "bash (>= 4.0), coreutils" "" \
        "Agent Cluster ${PROVIDER_TYPE} Provider CLI"
}

case "${ROLE}" in
    node) build_node_package ;;
    server | endpoint) build_role_package ;;
    config) build_config_package ;;
    provider) build_provider_package ;;
esac

# --root-owner-group makes every entry root:root, so the package does not depend
# on the build account and needs no fakeroot.
dpkg-deb --root-owner-group --build "${PKG_ROOT}" "${DEB_PATH}" >/dev/null ||
    die "dpkg-deb failed for ${PACKAGE}"

echo "package ready: ${DEB_PATH}"
echo "  package : ${PACKAGE}"
echo "  version : ${CONTROL_VERSION}"
echo "  arch    : ${ARCH}"
echo "  size    : $(du -k "${DEB_PATH}" | cut -f1) KiB"
