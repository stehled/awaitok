"""AwaitOK executor SDK. Never log delivery grants or private keys."""

import base64
import hashlib
import http.client
import json
import math
import re
import secrets
import time
import unicodedata
from pathlib import Path
from urllib.parse import urlsplit

from cryptography.exceptions import InvalidSignature
from cryptography.hazmat.primitives.asymmetric import ed25519, mldsa
from jsonschema import Draft202012Validator, FormatChecker, ValidationError
from referencing import Registry

_ALGS = {"ed25519": ("ed25519",), "ml-dsa-44": ("ml-dsa-44",), "hybrid": ("ml-dsa-44", "ed25519")}
_UUID = r"[a-f0-9]{8}-(?:[a-f0-9]{4}-){3}[a-f0-9]{12}"
_ID = r"[a-zA-Z0-9._-]{1,128}"
_CONTRACT = Draft202012Validator(
    json.loads((Path(__file__).resolve().parents[1] / "schema/contract-v1.json").read_text())
)


def _check(ok):
    if not ok:
        raise ValueError("invalid AwaitOK data")


def _json(raw):
    def number(text):
        n = float(text)
        _check(math.isfinite(n))
        return n

    def unique(pairs):
        obj = dict(pairs)
        _check(len(obj) == len(pairs))
        return obj

    return json.loads(
        raw.decode("utf8"),
        object_pairs_hook=unique,
        parse_float=number,
        parse_constant=lambda _: _check(False),
    )


def _b64(data):
    return base64.b64encode(data).decode("ascii")


def _decode(text):
    raw = base64.b64decode(text, validate=True)
    _check(_b64(raw) == text)
    return raw


def _digest(body):
    return "sha-256=:" + _b64(hashlib.sha256(body).digest()) + ":"


def _covered(fields):
    return "(" + " ".join(f'"{name}"' for name in fields) + ")"


def _base(fields, params):
    return "\n".join(f'"{k}": {v}' for k, v in {**fields, "@signature-params": params}.items()).encode()


def _token(token, prefix, expires):
    _check(
        re.fullmatch(prefix + r"[A-Za-z0-9_-]{43}", token)
        and type(expires) is int
        and int(time.time()) < expires <= int(time.time()) + 86400
    )


def _verify_fields(trust, fields, headers):
    inputs = headers["signature-input"].split(", ")
    sigs = headers["signature"].split(", ")
    algs = _ALGS[trust["profile"]]
    _check(len(inputs) == len(sigs) == len(algs))
    previous = None
    now = int(time.time())
    for i, alg in enumerate(algs):
        label = f"sig{i + 1}="
        _check(inputs[i].startswith(label) and sigs[i].startswith(label + ":") and sigs[i].endswith(":"))
        params = inputs[i][len(label) :]
        pattern = (
            re.escape(_covered(fields))
            + r';created=([0-9]{1,15});expires=([0-9]{1,15});keyid="('
            + _ID
            + ')";alg="'
            + alg
            + '"'
        )
        match = re.fullmatch(pattern, params)
        _check(match)
        created, expires, kid = match.groups()
        _check(int(created) <= now < int(expires) == int(created) + 60 and kid != previous)
        previous = kid
        if alg == "ed25519":
            key = ed25519.Ed25519PublicKey.from_public_bytes(_decode(trust["ed25519"][kid]))
        else:
            key = mldsa.MLDSA44PublicKey.from_public_bytes(_decode(trust["mldsa"][kid]))
        key.verify(_decode(sigs[i][len(label) + 1 : -1]), _base(fields, params))


def verify(trust, method, url, headers, body, *, binary=None):
    """Verify raw body and header pairs. The legacy binary option is ignored."""
    try:
        return _verify(trust, method, url, headers, body)
    except (
        ValueError,
        KeyError,
        TypeError,
        AttributeError,
        RecursionError,
        InvalidSignature,
        ValidationError,
    ):
        raise ValueError("delivery rejected") from None


def _verify(t, method, url, headers, body):
    _check(method == "POST" and url and url == t["target"] and len(body) <= 1048576)
    h = {}
    for name, value in headers:
        name = name.lower()
        if name.startswith("awaitok-") or name in (
            "signature",
            "signature-input",
            "content-type",
            "content-digest",
            "idempotency-key",
        ):
            _check(name not in h)
            h[name] = value
    _check(h["content-type"] == "application/json" and h["content-digest"] == _digest(body))
    key = h["idempotency-key"]
    fields = {
        "@method": method,
        "@target-uri": url,
        "content-type": h["content-type"],
        "content-digest": h["content-digest"],
        "idempotency-key": key,
    }

    def grant(name, prefix):
        token, expiry = f"awaitok-{name}-token", f"awaitok-{name}-expires"
        if token not in h and expiry not in h:
            return "", 0
        expires = int(h[expiry])
        _check(str(expires) == h[expiry])
        _token(h[token], prefix, expires)
        fields[token], fields[expiry] = h[token], h[expiry]
        return h[token], expires

    files, files_exp = grant("files", "akd_")
    execution = h.get("awaitok-execution-id", "")
    if "awaitok-execution-id" in h:
        _check(re.fullmatch(r"ake_[A-Za-z0-9_-]{43}", execution))
        fields["awaitok-execution-id"] = execution
    result, result_exp = grant("result", "akr_")
    _check(
        (bool(execution), bool(result))
        == {"none": (False, False), "signature": (True, False), "bearer": (True, True)}[t["results"]]
    )
    _verify_fields(t, fields, h)
    e = _json(body)
    contract = _decode(t["contract"])
    _check(
        e["destination"] == url
        and re.fullmatch(_UUID, e["action_id"])
        and type(e["revision"]) is int
        and 0 < e["revision"] <= 2**63 - 1
        and key == f"{e['action_id']}.{e['revision']}"
        and e["signature_profile"] == t["profile"]
        and e["auth_mode"] == "signature"
        and t["connection"]
        and e["connection_id"] == t["connection"]
        and e.get("external_account_id", "") == t.get("account", "")
        and ("external_account_id" not in e or e["external_account_id"].strip())
        and e["contract_sha256"] == hashlib.sha256(contract).hexdigest()
    )
    manifest = e.get("files", [])
    _check(
        isinstance(manifest, list)
        and bool(manifest) == bool(files)
        and (not files or t.get("files") is True)
    )
    seen = set()
    for f in manifest:
        _check(
            re.fullmatch(_UUID, f["id"])
            and f["id"] not in seen
            and re.fullmatch("[0-9a-f]{64}", f["sha256"])
            and type(f["size"]) is int
            and 0 < f["size"] <= 1 << 40
            and isinstance(f["filename"], str)
            and f["filename"]
            and isinstance(f["content_type"], str)
            and f["content_type"]
        )
        seen.add(f["id"])
    paths = e.get("requested_outputs", [])
    _check(isinstance(paths, list) and all(isinstance(p, str) for p in paths))
    spec = _json(contract)
    _CONTRACT.validate(spec)
    _check(e["type"] == spec["type"])
    Draft202012Validator(
        spec["inputSchema"], registry=Registry(), format_checker=FormatChecker()
    ).validate(e["payload"])
    return {
        "envelope": e,
        "key": key,
        "digest": h["content-digest"],
        "execution_id": execution,
        "result_token": result,
        "result_expires": result_exp,
        "files_token": files,
        "files_expires": files_exp,
    }


def _sign(config, fields):
    now = int(time.time())
    extra = f';nonce="{secrets.token_urlsafe(24)}"' if fields["@method"] == "GET" else ""
    inputs, signatures, ids, seeds = [], [], set(), set()
    for i, alg in enumerate(_ALGS[config["profile"]], 1):
        prefix = alg.replace("-", "_")
        kid = config[prefix + "_key_id"]
        raw = Path(config[prefix + "_key_file"]).read_bytes()
        _check(re.fullmatch(_ID, kid) and kid not in ids and raw[:32] not in seeds)
        ids.add(kid)
        seeds.add(raw[:32])
        if alg == "ed25519":
            key = ed25519.Ed25519PrivateKey.from_private_bytes(raw[:32])
            _check(key.public_key().public_bytes_raw() == raw[32:])
        else:
            key = mldsa.MLDSA44PrivateKey.from_seed_bytes(raw)
        params = f'{_covered(fields)};created={now};expires={now + 60};keyid="{kid}";alg="{alg}"{extra}'
        inputs.append(f"sig{i}={params}")
        signatures.append(f"sig{i}=:{_b64(key.sign(_base(fields, params)))}:")
    return {"Signature-Input": ", ".join(inputs), "Signature": ", ".join(signatures)}


def bearer_result(delivery, url, outcome, message=""):
    """Build keyword arguments for an HTTP POST with redirects disabled.

    The optional message is shown in History. Never include secrets.
    """
    target = urlsplit(url)
    connection = delivery["envelope"]["connection_id"]
    if (
        outcome not in ("succeeded", "hard_fail", "soft_fail")
        or not delivery["result_token"]
        or not delivery["execution_id"]
        or time.time() >= delivery["result_expires"]
        or not target.hostname
        or target.username is not None
        or url != f"https://{target.netloc}/v1/results/{connection}"
    ):
        raise ValueError("invalid result")
    result = {"outcome": outcome}
    if message:
        result["message"] = message[:1000]
    return {
        "url": url,
        "headers": {
            "Authorization": "Bearer " + delivery["result_token"],
            "AwaitOK-Execution-ID": delivery["execution_id"],
            "Content-Type": "application/json",
        },
        "json": result,
        "allow_redirects": False,
        "timeout": 5,
    }


class ExecutorError(Exception):
    """A transfer or callback failed. A missing status means the outcome is uncertain."""

    def __init__(self, operation, status=None):
        self.status = status
        super().__init__(f"{operation} failed" + (f" (HTTP {status})" if status else ""))


def _request(operation, method, url, headers, body, codes, limit=0):
    target = urlsplit(url)
    connection = http.client.HTTPSConnection if target.scheme == "https" else http.client.HTTPConnection
    conn = connection(target.hostname, target.port, timeout=15 if method == "POST" else 300)
    try:
        conn.request(method, target.path, body, headers)
        res = conn.getresponse()
        if res.status not in codes:
            raise ExecutorError(operation, res.status)
        if not limit:
            return b""
        data = res.read(limit + 1)
        if len(data) > limit:
            raise ExecutorError(operation)
        return data
    except (OSError, http.client.HTTPException, ValueError):
        raise ExecutorError(operation) from None
    finally:
        conn.close()


def _origin(url, suffix="", local=False):
    target = urlsplit(url)
    _check(
        target.hostname
        and target.username is None
        and "\\" not in url
        and url == f"{target.scheme}://{target.netloc}{suffix}"
        and (
            target.scheme == "https"
            or local
            and target.scheme == "http"
            and target.hostname in ("127.0.0.1", "::1")
        )
    )


class ExecutorClient:
    """Bind one verified delivery to independent local settings."""

    def __init__(self, delivery, *, result_url="", files_origin="", signer=None):
        self._delivery, self._result, self._files, self._signer = (
            delivery,
            result_url,
            files_origin,
            signer,
        )

    def output_requested(self, path):
        return path in self._delivery["envelope"].get("requested_outputs", [])

    def _post(self, payload, reserve=False):
        d, url = self._delivery, self._result
        e = d["envelope"]
        _origin(url, "/v1/results/" + e["connection_id"])
        _check(re.fullmatch(r"ake_[A-Za-z0-9_-]{43}", d["execution_id"]))
        headers = {"content-type": "application/json"}
        if self._signer is not None:
            _check(not d.get("result_token") and e["config_sha256"])
            payload = dict(
                type="awaitok.result.v1",
                payload=payload,
                destination=url,
                **{k: e[k] for k in ("action_id", "revision", "connection_id", "config_sha256")},
            )
        body = json.dumps(payload, allow_nan=False, ensure_ascii=False, separators=(",", ":")).encode()
        _check(len(body) <= 16384)
        if self._signer is None:
            _token(d["result_token"], "akr_", d["result_expires"])
            headers["authorization"] = "Bearer " + d["result_token"]
            headers["awaitok-execution-id"] = d["execution_id"]
        else:
            headers.update(
                {
                    "content-digest": _digest(body),
                    "idempotency-key": d["key"],
                    "awaitok-execution-id": d["execution_id"],
                }
            )
            headers.update(_sign(self._signer, {"@method": "POST", "@target-uri": url, **headers}))
        if reserve:
            return _json(_request("reservation", "POST", url, headers, body, (201,), 16384))
        _request("result", "POST", url, headers, body, (200, 201))

    def report(self, outcome, message=""):
        _check(outcome in ("succeeded", "soft_fail", "hard_fail"))
        note = "".join(c for c in message if c in "\n\t" or unicodedata.category(c) != "Cc").strip()
        self._post(
            dict(
                outcome=outcome,
                **({"message": note[:999] + "…" if len(note) > 1000 else note} if note else {}),
            )
        )

    def report_output(self, output):
        _check(isinstance(output, dict))
        self._post({"outcome": "succeeded", "output": output})

    def upload_output(self, path, filename, content_type, data):
        _origin(self._files)
        _check(isinstance(data, bytes) and data)
        reply = self._post(
            {
                "upload": {
                    "path": path,
                    "filename": filename,
                    "content_type": content_type,
                    "size": len(data),
                }
            },
            reserve=True,
        )
        file_id = reply["file_id"]
        _check(re.fullmatch(_UUID, file_id))
        if reply["status"] == "ready":
            return file_id
        grant = reply["upload"]
        url = f"{self._files}/v1/uploads/{file_id}/content"
        _check(
            reply["status"] == "pending_upload"
            and grant["method"] == "PUT"
            and grant["url"] == url
            and grant["expires_at"] > time.time()
            and re.fullmatch(r"aku_[A-Za-z0-9_-]{43}", grant["token"])
        )
        _request(
            "upload",
            "PUT",
            url,
            {
                "Authorization": "Bearer " + grant["token"],
                "Content-Type": content_type,
                "If-None-Match": "*",
            },
            data,
            (201,),
        )
        return file_id

    def download(self, file_id, *, max_bytes=64 << 20):
        _origin(self._files, local=True)
        d = self._delivery
        e = d["envelope"]
        f = next((f for f in e.get("files", []) if f["id"] == file_id), None)
        if not f or not 0 < f["size"] <= max_bytes:
            raise ExecutorError("download")
        _token(d["files_token"], "akd_", d["files_expires"])
        url = f"{self._files}/v1/actions/{e['action_id']}/revisions/{e['revision']}/files/{file_id}"
        headers = {"authorization": "Bearer " + d["files_token"]}
        if self._signer is not None:
            headers.update(_sign(self._signer, {"@method": "GET", "@target-uri": url, **headers}))
        data = _request("download", "GET", url, headers, None, (200,), f["size"])
        if len(data) != f["size"] or hashlib.sha256(data).hexdigest() != f["sha256"]:
            raise ExecutorError("download")
        return data
