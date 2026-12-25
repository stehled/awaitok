"""Local AwaitOK executor bindings. Never log the returned grants."""
import base64
import json
import subprocess
import time
from urllib.parse import urlsplit


def verify(trust, method, url, headers, body, *, binary="awaitok"):
    """Pass the original bytes and header pairs, preserving duplicates."""
    if len(body) > 1048576:
        raise ValueError("oversized delivery")
    request = dict(method=method, url=url, headers=list(headers),
                   body=base64.b64encode(body).decode("ascii"))
    data = json.dumps(dict(trust=trust, request=request)).encode()
    reply = subprocess.run([binary, "verify-delivery"], input=data,
                           stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                           timeout=5, check=False)
    if reply.returncode:
        raise ValueError("delivery rejected")
    return json.loads(reply.stdout)


def bearer_result(delivery, url, outcome, message=""):
    """Build keyword arguments for an HTTP POST with redirects disabled.

    The optional message is shown in History. Never include secrets.
    """
    target = urlsplit(url)
    connection = delivery["envelope"]["connection_id"]
    if (outcome not in ("succeeded", "hard_fail", "soft_fail")
            or not delivery["result_token"] or not delivery["execution_id"]
            or time.time() >= delivery["result_expires"]
            or not target.hostname or target.username is not None
            or url != f"https://{target.netloc}/v1/results/{connection}"):
        raise ValueError("invalid result")
    result = {"outcome": outcome}
    if message:
        result["message"] = message[:1000]
    return dict(url=url, headers={
        "Authorization": "Bearer " + delivery["result_token"],
        "AwaitOK-Execution-ID": delivery["execution_id"],
        "Content-Type": "application/json",
    }, json=result, allow_redirects=False, timeout=5)
