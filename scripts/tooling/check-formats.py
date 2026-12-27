"""Check that payload formats match the Go validator on signed deliveries."""

import base64
import json
import sys

sys.path.insert(0, "pkg/python")
import awaitok

for args, valid, name in json.load(sys.stdin):
    try:
        awaitok.verify(*args[:4], base64.b64decode(args[4]))
        accepted = True
    except ValueError:
        accepted = False
    assert accepted == valid, name

# A lone surrogate must not prevent a report.
assert awaitok.result_message("a\udcffb") == "a\ufffdb"
