"""Interoperate with the Go TLS fixture, including signed downloads."""

import base64
import json
import sys

sys.path.insert(0, "pkg/python")
from awaitok import ExecutorClient, ExecutorError, verify

args, options, malformed = json.load(sys.stdin)
args[-1] = base64.b64decode(args[-1])
delivery = verify(*args)
for bad in malformed:
    bad[-1] = base64.b64decode(bad[-1])
for invalid in (
    *malformed,
    [dict(args[0], account="wrong"), *args[1:]],
    [*args[:3], args[3] + [["Content-Type", "application/json"]], args[4]],
):
    try:
        verify(*invalid)
    except ValueError:
        continue
    raise AssertionError("invalid delivery accepted")

client = ExecutorClient(delivery, **options)
assert client.output_requested("/pdf") and not client.output_requested("/other")
file = delivery["envelope"]["files"][0]
assert client.download(file["id"]) == bytes([0, 10, 255])
for limit in (2, 3):
    if limit == 3:
        file["sha256"] = "0" * 64
    try:
        client.download(file["id"], max_bytes=limit)
    except ExecutorError:
        continue
    raise AssertionError("invalid download accepted")

for _ in range(2):
    assert client.upload_output("/pdf", "file.pdf", "application/pdf", b"PDF!") == file["id"]
client.report_output({"pdf": file["id"]})
client.report("hard_fail", "declined")
for outcome, code in (("soft_fail", 409), ("succeeded", 307)):
    try:
        client.report(outcome)
    except ExecutorError as err:
        assert err.status == code
    else:
        raise AssertionError("unexpected status accepted")
