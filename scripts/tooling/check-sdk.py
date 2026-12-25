"""Exercise both SDKs with fresh signed deliveries and rejection probes."""
import base64
import json
import subprocess
import sys
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

sys.path.insert(0, "pkg/python")
import awaitok

cli = "dist/toolkit/awaitok"
contract = "examples/config/note.create.json"
keys = json.loads(Path("testdata/signatures/hybrid/vectors.json").read_text())["keys"]


class Receiver(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        body = self.rfile.read(int(self.headers["Content-Length"]))
        args = [self.server.trust, self.command, "http://" + self.headers["Host"] + self.path,
                list(self.headers.raw_items())]
        try:
            result = awaitok.verify(*args, body, binary=cli)
        except ValueError:
            result = None
        check = subprocess.run(["node", "scripts/tooling/check-sdk.cjs"], input=json.dumps(
            [args, base64.b64encode(body).decode(), result]).encode(), check=False)
        status = 401
        if result:
            key = result["key"]
            status = 200 if key in self.server.receipts else 201
            if self.server.receipts.setdefault(key, result["digest"]) != result["digest"]:
                status = 409
        self.send_response(500 if check.returncode else status)
        self.end_headers()


with HTTPServer(("127.0.0.1", 0), Receiver) as server:
    threading.Thread(target=server.serve_forever, daemon=True).start()
    target = f"http://127.0.0.1:{server.server_port}/job"
    for profile in ("ml-dsa-44", "ed25519", "hybrid"):
        server.receipts = {}
        server.trust = dict(target=target, profile=profile, account="", connection="local",
                            contract=base64.b64encode(Path(contract).read_bytes()).decode(),
                            results="none", ed25519={"test-ed": keys["test-ed"]},
                            mldsa={"test-ml": keys["test-ml"]})
        subprocess.run([cli, "test-executor", "--profile", profile, "--url", target,
                        "--contract", contract, "--payload", "examples/local/note.json"], check=True)
        assert len(server.receipts) == 1
    server.shutdown()

example = dict(envelope={"connection_id": "local"}, result_token="fixture",
               execution_id="fixture", result_expires=4102444800)
url = "https://results.example.org/v1/results/local"
assert awaitok.bearer_result(example, url, "hard_fail")["allow_redirects"] is False
assert awaitok.bearer_result(example, url, "succeeded")["json"] == {"outcome": "succeeded"}
note = awaitok.bearer_result(example, url, "hard_fail", "é" * 2000)["json"]
assert note == {"outcome": "hard_fail", "message": "é" * 1000}
for bad in (url + "/other", url.replace("https:", "http:")):
    try:
        awaitok.bearer_result(example, bad, "succeeded")
    except ValueError:
        continue
    raise AssertionError("invalid result URL accepted")
