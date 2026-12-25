"""Regression checks for the manual release gate. No network or Docker needed."""
import os
from pathlib import Path
import subprocess
import sys


def check(allowed, **overrides):
    inputs = dict(VERSION="", RELEASE="false", PUBLISH="false", LATEST="false",
                  PRE="false", GITHUB_REF="refs/heads/main", GITHUB_SHA="a" * 40,
                  GITHUB_REPOSITORY="stehled/awaitok")
    result = subprocess.run(
        [sys.executable, Path(__file__).with_name("release-plan.py")],
        env={**os.environ, **inputs, **overrides}, text=True, capture_output=True,
    )
    if (result.returncode == 0) != allowed:
        raise AssertionError((overrides, result.stdout, result.stderr))
    return dict(line.split("=", 1) for line in result.stdout.splitlines())


assert check(True, GITHUB_REF="refs/heads/test")["version"] == "sha-aaaaaaaaaaaa"
# A push to main has no workflow inputs apart from the forced publish.
pushed = check(True, RELEASE="", PUBLISH="true", LATEST="", PRE="")
assert pushed["version"] == pushed["sha_tag"] == "sha-aaaaaaaaaaaa"
assert pushed["image"] == "ghcr.io/stehled/awaitok"
assert check(True, VERSION="0.1.0", RELEASE="true", LATEST="true")["series"] == "0.1"
assert check(True, VERSION="0.1.0-rc.1", PRE="true", PUBLISH="true")["series"] == ""
check(False, VERSION="0.1.0-rc.1", PRE="true", PUBLISH="true", LATEST="true")
check(False, GITHUB_REF="refs/heads/test", PUBLISH="true")
check(False, GITHUB_REF="refs/tags/main", RELEASE="true", VERSION="0.1.0")
check(False, RELEASE="true")
check(False, LATEST="true")
for version in ["latest", "v0.1.0", "1.02.3", "0.1.0-rc.1", "1.2.3\nseries=latest"]:
    check(False, VERSION=version)
