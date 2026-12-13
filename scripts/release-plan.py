"""Validate workflow inputs before using them in filenames, tags or shell steps."""
import os
import re

env = os.environ
version = env["VERSION"]
release = env["RELEASE"] == "true"
publish = env["PUBLISH"] == "true"
latest = env["LATEST"] == "true"
pre = env["PRE"] == "true"
number = r"(?:0|[1-9][0-9]*)"
identifier = rf"(?:{number}|[0-9]*[A-Za-z-][A-Za-z0-9-]*)"
pattern = rf"({number}\.{number})\.{number}(-{identifier}(?:\.{identifier})*)?"
match = re.fullmatch(pattern, version)

if (publish or release) and env["GITHUB_REF"] != "refs/heads/main":
    raise SystemExit("Publish from main only")
if version and (not match or len(version) > 80):
    raise SystemExit("Use SemVer without a v prefix or +build metadata")
if release and not version:
    raise SystemExit("A GitHub Release requires a version")
if pre != bool(match and match[2]):
    raise SystemExit("Pre-release must match a version like 0.1.0-rc.1")
if latest and (not version or pre or not (publish or release)):
    raise SystemExit("Latest requires a stable published version")
sha = "sha-" + env["GITHUB_SHA"][:12]
print("version=" + (version or sha))
print("sha_tag=" + sha)
print("series=" + (match[1] if match and not pre else ""))
print("image=ghcr.io/" + env["GITHUB_REPOSITORY"].lower())
