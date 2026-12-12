"""Version contract tests for the ac_tool plugin.

These tests execute the Makefile's own guards instead of reading its text. A
grep can only prove that a rule is written down; it cannot notice that the two
sides of a comparison are different kinds of value, which is how a version
defect survives review. Every check below therefore runs a real target and
asserts on its exit status and output.

The plugin has no version of its own: it is part of the Agent Cluster repository
and ships inside the Agent Cluster product. `VERSION` beside the Makefile is a
symlink to the Agent Cluster VERSION file, and the plugin never tags or
releases. The tests below hold that shape in place, including the negative
cases: a regular file, a symlink to the wrong file, and a malformed version must
all fail.
"""

import os
import shutil
import subprocess
import tempfile

import pytest

PLUGIN_HOME = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
MAKEFILE = os.path.join(PLUGIN_HOME, "Makefile")
VERSION_FILE = os.path.join(PLUGIN_HOME, "VERSION")
AC_VERSION_FILE = os.path.abspath(
    os.path.join(PLUGIN_HOME, "..", "..", "topsailai_agent_cluster", "VERSION")
)

def list_debs(output_dir):
    """Return the deb files in an output directory, sorted.

    The builder keeps its staging tree at `<output_dir>/.deb/<package>`, so a
    filter on the `.deb` suffix alone matches that directory too. Requiring a
    regular file keeps the staging tree out of every assertion below.
    """
    if not os.path.isdir(output_dir):
        return []
    return sorted(
        name for name in os.listdir(output_dir)
        if name.endswith(".deb") and os.path.isfile(os.path.join(output_dir, name))
    )


def run_make(*args, env=None):
    """Run one make target and return (exit_code, stdout, stderr).

    `make` is invoked with the plugin home as the working directory, so the
    target under test is the one a caller would run.
    """
    merged = dict(os.environ)
    merged["PATH"] = "/opt/go/bin:/usr/sbin:/sbin:" + merged.get("PATH", "")
    if env:
        merged.update(env)
    proc = subprocess.run(
        ["make", "--no-print-directory"] + list(args),
        cwd=PLUGIN_HOME,
        env=merged,
        capture_output=True,
        text=True,
        timeout=300,
    )
    return proc.returncode, proc.stdout, proc.stderr


def read_version(path):
    """Return the trimmed content of a version file."""
    with open(path, "r") as fp:
        return fp.read().strip()


def test_version_file_is_a_symlink_to_the_agent_cluster_version():
    """The plugin must not carry a second copy of the product version."""
    assert os.path.islink(VERSION_FILE), (
        "VERSION must be a symlink to the Agent Cluster VERSION file, not a "
        "regular file: a copy is a second answer to a question that file "
        "already answers"
    )
    assert os.path.realpath(VERSION_FILE) == os.path.realpath(AC_VERSION_FILE)


def test_version_file_content_matches_the_agent_cluster_version():
    """Reading through the link yields the Agent Cluster product version."""
    assert read_version(VERSION_FILE) == read_version(AC_VERSION_FILE)
    assert read_version(VERSION_FILE) == "0.1.0"


def test_verify_version_accepts_the_real_layout():
    """The guard passes on the committed layout."""
    code, out, err = run_make("verify-version")
    assert code == 0, "verify-version failed: %s%s" % (out, err)
    assert "Version source ok" in out


def test_version_target_prints_the_contract_forms():
    """`make version` reports the development and release forms, derived."""
    code, out, err = run_make("version")
    assert code == 0, "version failed: %s%s" % (out, err)

    base = read_version(AC_VERSION_FILE)
    short_commit = subprocess.run(
        ["git", "-C", PLUGIN_HOME, "rev-parse", "--short", "HEAD"],
        capture_output=True, text=True, check=True,
    ).stdout.strip()
    commit_time = subprocess.run(
        ["git", "-C", PLUGIN_HOME, "show", "-s", "--format=%cd",
         "--date=format:%Y%m%d%H%M%S", "HEAD"],
        capture_output=True, text=True, check=True,
        env=dict(os.environ, TZ="UTC"),
    ).stdout.strip()

    expected_dev = "%s-0.dev%s.%s" % (base, commit_time, short_commit)
    assert "development build : %s" % expected_dev in out
    assert "release build     : %s-1" % base in out


def test_release_refuses_and_names_the_owning_command():
    """This plugin is released with the Agent Cluster, so `release` must refuse."""
    code, out, err = run_make("release")
    assert code != 0, "release must refuse, but it exited 0"
    assert "not released on its own" in err
    assert "src/topsailai_agent_cluster" in err


def test_release_creates_no_tag():
    """A refused release must not leave a tag behind."""
    before = subprocess.run(
        ["git", "-C", PLUGIN_HOME, "tag"], capture_output=True, text=True, check=True,
    ).stdout
    run_make("release")
    after = subprocess.run(
        ["git", "-C", PLUGIN_HOME, "tag"], capture_output=True, text=True, check=True,
    ).stdout
    assert before == after, "release created a tag: %r -> %r" % (before, after)


def test_dry_run_is_safe():
    """`make -n build-deb` must not build, must not tag, and must exit 0."""
    output_dir = os.path.join(PLUGIN_HOME, "build", "output")
    before_tags = subprocess.run(
        ["git", "-C", PLUGIN_HOME, "tag"], capture_output=True, text=True, check=True,
    ).stdout
    before_debs = list_debs(output_dir)

    code, out, err = run_make("-n", "build-deb")
    assert code == 0, "make -n build-deb failed: %s%s" % (out, err)

    after_tags = subprocess.run(
        ["git", "-C", PLUGIN_HOME, "tag"], capture_output=True, text=True, check=True,
    ).stdout
    after_debs = list_debs(output_dir)

    assert before_tags == after_tags, "make -n created a tag"
    assert before_debs == after_debs, "make -n produced a deb"


def test_version_scheme_cannot_be_overridden_on_the_command_line():
    """A caller must not be able to turn a development build into a release."""
    code, out, err = run_make("-n", "build-deb", "VERSION_SCHEME=semver-release")
    assert code == 0, "make -n failed: %s%s" % (out, err)
    assert "-s semver-dev" in out, (
        "VERSION_SCHEME was not locked: the dry run did not pass semver-dev"
    )
    assert "semver-release" not in out


def test_expected_version_cannot_be_overridden_on_the_command_line():
    """The guard must compare against a derived value, not the caller's claim."""
    code, out, err = run_make(
        "-n", "build-deb", "EXPECTED_VERSION=9.9.9-0.dev0.deadbee"
    )
    assert code == 0, "make -n failed: %s%s" % (out, err)
    assert "9.9.9-0.dev0.deadbee" not in out, (
        "EXPECTED_VERSION was not locked: the caller's value reached the guard"
    )


def test_verify_version_source_rejects_a_regular_file():
    """A copy of the version is refused, even when its content is correct."""
    tmp = tempfile.mkdtemp(prefix="ac-tool-version-")
    try:
        copy = os.path.join(tmp, "VERSION")
        shutil.copyfile(AC_VERSION_FILE, copy)
        code, out, err = run_make(
            "verify-version-source",
            "SOURCE_VERSION_FILE=%s" % copy,
            "SOURCE_AC_VERSION_FILE=%s" % AC_VERSION_FILE,
        )
        assert code != 0, "a regular VERSION file was accepted"
        assert "not a symlink" in err
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


def test_verify_version_source_rejects_a_symlink_to_the_wrong_file():
    """A link that resolves elsewhere is refused, even when it exists."""
    tmp = tempfile.mkdtemp(prefix="ac-tool-version-")
    try:
        other = os.path.join(tmp, "OTHER_VERSION")
        with open(other, "w") as fp:
            fp.write("0.1.0\n")
        link = os.path.join(tmp, "VERSION")
        os.symlink(other, link)
        code, out, err = run_make(
            "verify-version-source",
            "SOURCE_VERSION_FILE=%s" % link,
            "SOURCE_AC_VERSION_FILE=%s" % AC_VERSION_FILE,
        )
        assert code != 0, "a symlink to an unrelated file was accepted"
        assert "resolves to" in err
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


def test_verify_version_source_rejects_a_malformed_version():
    """A version that is not 0.x.y is refused."""
    tmp = tempfile.mkdtemp(prefix="ac-tool-version-")
    try:
        bad = os.path.join(tmp, "BAD_VERSION")
        with open(bad, "w") as fp:
            fp.write("0.1.0-1\n")
        link = os.path.join(tmp, "VERSION")
        os.symlink(bad, link)
        code, out, err = run_make(
            "verify-version-source",
            "SOURCE_VERSION_FILE=%s" % link,
            "SOURCE_AC_VERSION_FILE=%s" % bad,
        )
        assert code != 0, "a version carrying a packaging revision was accepted"
        assert "not a 0.x.y product version" in err
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


def test_verify_version_source_rejects_a_missing_file():
    """A missing version source is refused rather than guessed."""
    tmp = tempfile.mkdtemp(prefix="ac-tool-version-")
    try:
        code, out, err = run_make(
            "verify-version-source",
            "SOURCE_VERSION_FILE=%s" % os.path.join(tmp, "VERSION"),
            "SOURCE_AC_VERSION_FILE=%s" % AC_VERSION_FILE,
        )
        assert code != 0, "a missing version file was accepted"
        assert "does not exist" in err
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


def test_verify_deb_version_rejects_a_wrong_artifact():
    """The artifact guard fails when the deb carries a different version.

    A deb is built here rather than mocked, because the guard reads a real
    control field through dpkg-deb. The version is then rewritten in a copy, so
    the guard is proven to compare the artifact against the derived value
    instead of accepting whatever it finds.
    """
    code, out, err = run_make("build-deb")
    if code != 0:
        pytest.skip("cannot build a deb in this environment: %s%s" % (out, err))

    output_dir = os.path.join(PLUGIN_HOME, "build", "output")
    debs = list_debs(output_dir)
    assert debs, "build-deb reported success but produced no deb"
    built = os.path.join(output_dir, debs[0])

    code, out, err = run_make("verify-deb-version", "DEB=%s" % built)
    assert code == 0, "the freshly built deb was rejected: %s%s" % (out, err)
    assert "Version contract satisfied" in out

    tmp = tempfile.mkdtemp(prefix="ac-tool-deb-")
    try:
        forged = os.path.join(tmp, "forged.deb")
        shutil.copyfile(built, forged)
        subprocess.run(
            ["dpkg-deb", "--field", forged, "Version"],
            capture_output=True, text=True, check=True,
        )
        # Rewrite the control field so the artifact claims another version.
        subprocess.run(
            ["bash", "-c",
             "set -e; d=$(mktemp -d); dpkg-deb -R '%s' \"$d\"; "
             "sed -i 's/^Version: .*/Version: 0.1.0-1/' \"$d/DEBIAN/control\"; "
             "dpkg-deb -b \"$d\" '%s' >/dev/null; rm -rf \"$d\"" % (forged, forged)],
            check=True,
        )
        code, out, err = run_make("verify-deb-version", "DEB=%s" % forged)
        assert code != 0, "a deb claiming a release version was accepted"
        assert "does not match the contract" in err
    finally:
        shutil.rmtree(tmp, ignore_errors=True)
