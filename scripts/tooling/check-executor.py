"""Interoperate with the Go TLS fixture, including signed downloads."""

import base64
import io
import json
import sys
from pathlib import Path
from tempfile import TemporaryDirectory

sys.path.insert(0, "pkg/python")
import awaitok as sdk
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

environ = {
    "REQUEST_METHOD": "POST",
    "wsgi.url_scheme": "http",
    "SCRIPT_NAME": "",
    "PATH_INFO": "/hooks",
    "QUERY_STRING": "",
    "HTTP_HOST": "executor.example",
    "CONTENT_LENGTH": str(len(args[4])),
}
for name, value in args[3]:
    name = name.upper().replace("-", "_")
    environ[name if name == "CONTENT_TYPE" else "HTTP_" + name] = value
for change in (
    {},
    {"HTTP_HOST": "other.example"},
    {"PATH_INFO": "/other"},
    {"QUERY_STRING": "a=1"},
    {"REQUEST_METHOD": "PUT"},
    {"CONTENT_LENGTH": ""},
    {"CONTENT_LENGTH": "-1"},
    {"CONTENT_LENGTH": str(sdk.MAX_ENVELOPE_BYTES + 1)},
    {"HTTP_AUTHORIZATION": "Bearer unexpected"},
    {"HTTP_SIGNATURE": ""},
):
    try:
        got = sdk.verify_request(args[0], {**environ, **change, "wsgi.input": io.BytesIO(args[4])})
    except ValueError as err:
        assert change and str(err) == "delivery rejected"
    else:
        assert not change and got == delivery
# Every verifier fails with ValueError, including for missing headers.
for check in (
    lambda: sdk.verify_envelope(*args[:3], [], args[4]),
    lambda: sdk.verify_download(args[0], "GET", args[2], []),
):
    try:
        check()
    except ValueError:
        continue
    raise AssertionError("unsigned request accepted")

client = ExecutorClient(delivery, **options)
assert client.output_requested("/pdf") and not client.output_requested("/other")
file = delivery["envelope"]["files"][0]
assert client.download(file["id"]) == bytes([0, 10, 255])
sink = io.BytesIO()
client.download_to(file["id"], sink)
assert sink.getvalue() == bytes([0, 10, 255])
assert sdk.valid_outcome("failed") and not sdk.valid_outcome("unknown")
assert sdk.result_message(" a\x00b ") == "ab"
assert sdk.result_message("x" * 1001) == "x" * 999 + "…"
assert not sdk.safe_key_header("X-Forwarded-Api-Key")
assert sdk.verify_envelope(*args) == delivery
try:
    verify(dict(args[0], key_windows={}), *args[1:])
except ValueError:
    pass
else:
    raise AssertionError("missing key window accepted")
for req in (
    client.new_result_request("failed"),
    client.new_output_request({"pdf": file["id"]}),
    client.new_upload_request("/pdf", "file.pdf", "application/pdf", 4),
):
    assert req["method"] == "POST" and req["url"] == options["result_url"]
    if "signer" in options:
        sdk.verify_envelope(
            dict(args[0], target=req["url"]), "POST", req["url"], req["headers"].items(), req["body"]
        )
    else:
        assert req["headers"]["authorization"] == "Bearer " + delivery["result_token"]

if "signer" in options:
    signer = options["signer"]
    sdk.validate_signer(signer)
    for method in ("HEAD", "GET"):
        headers = sdk.sign_download(
            signer, args[2], delivery["files_token"], method=method, byte_range="bytes=0-1"
        )
        nonce, expires = sdk.verify_download(args[0], method, args[2], headers.items())
        assert len(nonce) == 32 and expires > 0
    with TemporaryDirectory() as tmp:
        secret = Path(tmp) / "secret"
        secret.write_bytes(b"fixture\r\n")
        for mode, header in [("api_key", "X-Notes-Api-Key"), ("bearer", "")]:
            cred = sdk.Credential(mode, header=header, secret_file=secret)
            cred.validate()
            pin = cred.pin()
            envelope = dict(delivery["envelope"], auth_mode=mode, auth_header=header)
            req = sdk.new_delivery_request(
                signer,
                args[2],
                delivery["key"],
                json.dumps(envelope).encode(),
                files={"token": delivery["files_token"], "expires": delivery["files_expires"]},
                execution_id=delivery["execution_id"],
            )
            pairs = cred.apply(req["headers"].items())
            assert pin.matches(pairs) and not pin.matches(pairs + pairs)
            assert (
                verify(dict(args[0], credential=pin), "POST", args[2], pairs, req["body"])["envelope"]
                == envelope
            )

with TemporaryDirectory() as tmp:
    target = Path(tmp) / "invoice.pdf"
    client.download_file(file["id"], target)
    assert target.read_bytes() == bytes([0, 10, 255])
    original = file["sha256"]
    file["sha256"] = "0" * 64
    target.write_bytes(b"keep")
    try:
        client.download_file(file["id"], target)
    except ExecutorError:
        assert target.read_bytes() == b"keep" and list(target.parent.iterdir()) == [target]
    else:
        raise AssertionError("corrupt file published")
    file["sha256"] = original
for limit in (2, 3):
    if limit == 3:
        file["sha256"] = "0" * 64
    try:
        client.download(file["id"], max_bytes=limit)
    except ExecutorError:
        continue
    raise AssertionError("invalid download accepted")

with TemporaryDirectory() as tmp:
    path = Path(tmp) / "file.pdf"
    content = b"PDF!" * 65537
    path.write_bytes(content)
    for size in (len(content) - 1, len(content) + 1):
        try:
            client.upload_output("/pdf", "file.pdf", "application/pdf", io.BytesIO(content), size=size)
        except ExecutorError:
            continue
        raise AssertionError("wrong upload size accepted")
    profile = options.get("signer", {}).get("profile")
    if profile == "ed25519":
        assert (
            client.upload_output(
                "/pdf", "file.pdf", "application/pdf", io.BytesIO(content), size=len(content)
            )
            == file["id"]
        )
    elif profile == "hybrid":
        assert client.upload_output("/pdf", "file.pdf", "application/pdf", content) == file["id"]
    assert client.upload_file("/pdf", path, "application/pdf") == file["id"]
    untouched = io.BytesIO(content)
    assert (
        client.upload_output("/pdf", "file.pdf", "application/pdf", untouched, size=len(content))
        == file["id"]
    )
    assert untouched.tell() == 0
client.report_output({"pdf": file["id"]}, "issued")
client.report("hard_fail", "declined")
for outcome, code in (("soft_fail", 409), ("succeeded", 307)):
    try:
        client.report(outcome)
    except ExecutorError as err:
        assert err.status == code
    else:
        raise AssertionError("unexpected status accepted")
