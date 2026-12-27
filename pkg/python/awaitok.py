"""AwaitOK executor SDK. Never log delivery grants or private keys."""

import base64
import hashlib
import http.client
import io
import ipaddress
import json
import math
import os
import re
import secrets
import time
import unicodedata
from functools import partial, wraps
from pathlib import Path
from tempfile import TemporaryDirectory
from urllib.parse import unquote_to_bytes, urlsplit

from cryptography.hazmat.primitives.asymmetric import ed25519, mldsa
from jsonschema import Draft202012Validator, FormatChecker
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


def _rejects(check):
    """Fail closed with one exception type and no detail about the delivery."""

    @wraps(check)
    def wrapped(*args, **kwargs):
        try:
            return check(*args, **kwargs)
        except Exception:
            raise ValueError("delivery rejected") from None

    return wrapped


def encode_file(path):
    """Read a public key or contract as the standard Base64 used in trust settings."""
    return _b64(Path(path).read_bytes())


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


# Formats follow the validator that AwaitOK runs before approval, so an executor
# never rejects an approved value. testdata/contracts/formats.json pins them.
_FORMATS = FormatChecker(())
_TWO = r"([0-9]{2}|\+[0-9]|-0)"


def _format(name):
    return _FORMATS.checks(name, raises=ValueError)


@_format("uuid")
def _is_uuid(s):
    return not isinstance(s, str) or bool(re.fullmatch(r"[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}", s))


@_format("date")
def _is_date(s):
    if not isinstance(s, str):
        return True
    m = re.fullmatch(r"([0-9]{4})-([0-9]{2})-([0-9]{2})", s)
    if not m:
        return False
    year, month, day = map(int, m.groups())
    leap = year % 4 == 0 and (year % 100 != 0 or year % 400 == 0)
    days = (31, 29 if leap else 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31)
    return 1 <= month <= 12 and 1 <= day <= days[month - 1]


@_format("time")
def _is_time(s):
    if not isinstance(s, str):
        return True
    m = re.fullmatch(rf"{_TWO}:{_TWO}:{_TWO}(?:\.[0-9]+)?(?:[zZ]|([+-]){_TWO}:{_TWO})", s)
    if not m:
        return False
    h, minute, sec = (int(m[i]) for i in (1, 2, 3))
    zh, zm = int(m[5] or 0), int(m[6] or 0)
    if h > 23 or minute > 59 or sec > 60 or zh > 23 or zm > 59:
        return False
    utc = h * 60 + minute + (-1 if m[4] == "+" else 1) * (zh * 60 + zm)
    return sec < 60 or utc % 1440 == 1439 and utc < 1440


@_format("date-time")
def _is_date_time(s):
    return not isinstance(s, str) or s[10:11] in ("t", "T") and _is_date(s[:10]) and _is_time(s[11:])


def _is_ipv6(s):
    try:
        return "%" not in s and bool(ipaddress.IPv6Address(s))
    except ValueError:
        return False


@_format("email")
def _is_email(s):
    if not isinstance(s, str):
        return True
    local, at, domain = s.rpartition("@")
    if not at or len(s.encode()) > 254 or len(local.encode()) > 64:
        return False
    if not re.fullmatch(r'"[^"\\]*"', local) and (
        not re.fullmatch(r"[a-zA-Z0-9.!#$%&'*+\-/=?^_`{|}~]*", local)
        or local.startswith(".")
        or local.endswith(".")
        or ".." in local
    ):
        return False
    if domain.startswith("[") and domain.endswith("]"):
        domain = domain[1:-1]
        if domain.startswith("IPv6:"):
            return _is_ipv6(domain[5:])
        octet = r"(?:25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])"
        return bool(re.fullmatch(rf"{octet}(?:\.{octet}){{3}}", domain))
    domain = domain.removesuffix(".")
    label = r"[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?"
    return len(domain) <= 253 and bool(re.fullmatch(rf"{label}(?:\.{label})*", domain))


@_format("uri")
def _is_uri(s):
    if not isinstance(s, str):
        return True
    rest, _, fragment = s.partition("#")
    m = re.fullmatch(r"[a-zA-Z][a-zA-Z0-9+.-]*:([^?]*)(?:\?.*)?", rest, re.DOTALL)
    bad_escape = re.compile(r"%(?![0-9a-fA-F]{2})")
    if not m or re.search(r"[\x00-\x1f\x7f]", rest) or bad_escape.search(fragment):
        return False
    path = m[1]
    if not path.startswith("/"):
        return True
    if path.startswith("//"):
        authority, slash, path = path[2:].partition("/")
        user, at, host = authority.rpartition("@")
        if at and (not re.fullmatch(r"[a-zA-Z0-9\-._:~!$&'()*+,;=%@]*", user) or bad_escape.search(user)):
            return False
        ip = re.fullmatch(r"\[([^\[\]]*)\](?::[0-9]*)?", host)
        if ip:
            if not _is_ipv6(ip[1]):
                return False
        elif not re.fullmatch(r"(?:[^\x00-\x7f]|[a-zA-Z0-9\-_.~!$&'()*+,;=<>\"\]]|%[89a-fA-F][0-9a-fA-F])*(?::[0-9]*)?", host):
            return False
    return not bad_escape.search(path)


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


def _token(token, prefix, expires, clock=time.time):
    now = int(clock())
    _check(
        re.fullmatch(prefix + r"[A-Za-z0-9_-]{43}", token)
        and type(expires) is int
        and now < expires <= now + 86400
    )


MAX_ENVELOPE_BYTES = 1 << 20
MAX_RESULT_MESSAGE = 1000
ED25519, ML_DSA_44, HYBRID = "ed25519", "ml-dsa-44", "hybrid"


def valid_outcome(value):
    return value in ("succeeded", "failed", "soft_fail", "hard_fail")


def result_message(message):
    # A lone surrogate, as in an undecodable filename, must not cost the result.
    message = message.encode("utf-16", "surrogatepass").decode("utf-16", "replace")
    note = "".join(c for c in message if c in "\n\t" or unicodedata.category(c) != "Cc").strip()
    return note[: MAX_RESULT_MESSAGE - 1] + "…" if len(note) > MAX_RESULT_MESSAGE else note


_KEY_HEADER = re.compile(r"x-(?:[a-z0-9-]+-)?api-key", re.ASCII | re.IGNORECASE)


def safe_key_header(name):
    return bool(_KEY_HEADER.fullmatch(name)) and not name.lower().startswith("x-forwarded-")


class CredentialCheck:
    """Pin only the expected header and its digest."""

    def __init__(self, mode, name, value):
        self.mode, self.header = mode, name.lower()
        self._digest = hashlib.sha256(value.encode()).digest()

    def matches(self, headers):
        actual = [
            (k.lower(), v)
            for k, v in headers
            if k.lower() == "authorization" or _KEY_HEADER.fullmatch(k)
        ]
        if not self.header:
            return not actual
        return (
            len(actual) == 1
            and actual[0][0] == self.header
            and secrets.compare_digest(self._digest, hashlib.sha256(actual[0][1].encode()).digest())
        )


class Credential:
    def __init__(self, mode="signature", *, header="", secret_file=""):
        self.mode, self.header, self.secret_file = mode, header, secret_file

    def _read(self):
        if self.mode == "signature":
            _check(not self.header and not self.secret_file)
            return "", ""
        bearer = self.mode == "bearer" and not self.header
        _check(bearer or self.mode == "api_key" and safe_key_header(self.header))
        path = Path(self.secret_file)
        _check(path.is_absolute())
        with path.open("rb") as source:
            raw = source.read(4099)
        raw = raw[:-2] if raw.endswith(b"\r\n") else raw.removesuffix(b"\n")
        _check(re.fullmatch(rb"[!-~]{1,4096}", raw))
        value = raw.decode("ascii")
        return ("Authorization", "Bearer " + value) if bearer else (self.header, value)

    def validate(self):
        self._read()

    def pin(self):
        return CredentialCheck(self.mode, *self._read())

    def apply(self, headers):
        """Return new header pairs and refuse pre-existing credentials."""
        pairs = list(headers)
        _check(CredentialCheck("signature", "", "").matches(pairs))
        name, value = self._read()
        if name:
            pairs.append((name, value))
        return pairs


def _fields_for_download(method, url, headers):
    target = urlsplit(url)
    _check(
        method in ("GET", "HEAD")
        and target.hostname
        and target.username is None
        and target.scheme in ("https", "http")
        and "?" not in url
        and "#" not in url
    )
    auth = headers["authorization"]
    _check(re.fullmatch(r"Bearer akd_[a-zA-Z0-9_-]{43}", auth))
    fields = {"@method": method, "@target-uri": url, "authorization": auth}
    if "range" in headers:
        value = headers["range"]
        _check(value and value.strip() == value and "\n" not in value and "\r" not in value)
        fields["range"] = value
    return fields


def sign_download(signer, url, token, *, method="GET", byte_range=None):
    headers = {"authorization": "Bearer " + token}
    if byte_range is not None:
        headers["range"] = byte_range
    headers.update(_sign(signer, _fields_for_download(method, url, headers)))
    return headers


@_rejects
def verify_download(trust, method, url, headers):
    """Return nonce and expiry. Enforce grant validity and nonce uniqueness separately."""
    _check(url == trust["target"])
    h = {}
    for k, v in headers:
        k = k.lower()
        if k in ("authorization", "range", "signature", "signature-input"):
            _check(k not in h)
            h[k] = v
    return _verify_fields(trust, _fields_for_download(method, url, h), h, download=True)


def validate_signer(signer):
    for _ in _signing_keys(signer):
        pass


def new_delivery_request(signer, url, key, body, *, files=None, execution_id="", result=None):
    """Build any signed delivery, from a plain POST to a delivery with both grants."""
    _check(isinstance(body, bytes) and key and not re.search(r"[\r\n]", key + url))
    headers = {
        "content-type": "application/json",
        "content-digest": _digest(body),
        "idempotency-key": key,
    }
    if files is not None:
        _token(files["token"], "akd_", files["expires"])
        headers.update(
            {"awaitok-files-token": files["token"], "awaitok-files-expires": str(files["expires"])}
        )
    if execution_id:
        _check(re.fullmatch(r"ake_[A-Za-z0-9_-]{43}", execution_id))
        headers["awaitok-execution-id"] = execution_id
    if result is not None:
        _check(execution_id)
        _token(result["token"], "akr_", result["expires"])
        headers.update(
            {"awaitok-result-token": result["token"], "awaitok-result-expires": str(result["expires"])}
        )
    headers.update(_sign(signer, {"@method": "POST", "@target-uri": url, **headers}))
    return {"method": "POST", "url": url, "headers": headers, "body": body}


def _chunks(source, size):
    while size:
        data = source.read(min(size, 65536))
        _check(isinstance(data, bytes) and 0 < len(data) <= min(size, 65536))
        size -= len(data)
        # Hold back the last bytes, so a source with a wrong size never completes.
        _check(size or not source.read(1))
        yield data


def _verify_fields(trust, fields, headers, download=False):
    proof = None
    inputs = headers["signature-input"].split(", ")
    sigs = headers["signature"].split(", ")
    algs = _ALGS[trust["profile"]]
    _check(len(inputs) == len(sigs) == len(algs))
    previous = None
    now = int(trust.get("now", time.time)())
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
        if download:
            pattern += r';nonce="([A-Za-z0-9_-]{32})"'
        match = re.fullmatch(pattern, params)
        _check(match)
        created, expires, kid = match.groups()[:3]
        if download:
            current = (match.group(4), int(expires))
            _check(proof is None or proof == current)
            proof = current
        if trust.get("key_windows") is not None:
            window = trust["key_windows"][kid]
            _check(
                int(created) >= window.get("not_before", 0)
                and (not window.get("not_after") or now < window["not_after"])
            )
        _check(int(created) <= now < int(expires) == int(created) + 60 and kid != previous)
        previous = kid
        if alg == "ed25519":
            key = ed25519.Ed25519PublicKey.from_public_bytes(_decode(trust["ed25519"][kid]))
        else:
            key = mldsa.MLDSA44PublicKey.from_public_bytes(_decode(trust["mldsa"][kid]))
        key.verify(_decode(sigs[i][len(label) + 1 : -1]), _base(fields, params))

    return proof


@_rejects
def verify(trust, method, url, headers, body, *, binary=None):
    """Verify raw body and header pairs. The legacy binary option is ignored."""
    pairs = list(headers)
    delivery = verify_envelope(trust, method, url, pairs, body)
    e = delivery["envelope"]
    credential = trust.get("credential", Credential().pin())
    _check(
        credential.matches(pairs)
        and e["auth_mode"] == credential.mode
        and e.get("auth_header", "").lower() == (credential.header if credential.mode == "api_key" else "")
    )
    _check(
        (bool(delivery["execution_id"]), bool(delivery["result_token"]))
        == {"none": (False, False), "signature": (True, False), "bearer": (True, True)}[trust["results"]]
    )
    _check(not delivery["files_token"] or trust.get("files") is True)
    _check(
        e["signature_profile"] == trust["profile"]
        and trust["connection"]
        and e["connection_id"] == trust["connection"]
        and e.get("external_account_id", "") == trust.get("account", "")
    )
    contract = _decode(trust["contract"])
    _check(e["contract_sha256"] == hashlib.sha256(contract).hexdigest())
    spec = _json(contract)
    _CONTRACT.validate(spec)
    _check(e["type"] == spec["type"])
    Draft202012Validator(spec["inputSchema"], registry=Registry(), format_checker=_FORMATS).validate(
        e["payload"]
    )
    return delivery


@_rejects
def verify_request(trust, environ):
    """Verify a WSGI request, including Flask and Django environments.

    Read the body here first: the original bytes must still be unread. The
    received host, path and query must match the pinned target.
    """
    target = urlsplit(trust["target"])
    path = (environ.get("SCRIPT_NAME", "") + environ.get("PATH_INFO", "")) or "/"
    _check(
        environ["HTTP_HOST"] == target.netloc
        and path.encode("latin-1") == unquote_to_bytes(target.path or "/")
        and environ.get("QUERY_STRING", "") == target.query
        and (environ["wsgi.url_scheme"] != "https" or target.scheme == "https")
    )
    size = int(environ["CONTENT_LENGTH"])
    _check(0 < size <= MAX_ENVELOPE_BYTES)
    headers = [(k[5:].replace("_", "-"), v) for k, v in environ.items() if k.startswith("HTTP_")]
    headers.append(("Content-Type", environ["CONTENT_TYPE"]))
    body = environ["wsgi.input"].read(size)
    return verify(trust, environ["REQUEST_METHOD"], trust["target"], headers, body)


@_rejects
def verify_envelope(t, method, url, headers, body):
    """Verify wire signatures only. Use verify for executor authorization."""
    _check(method == "POST" and url and url == t["target"] and len(body) <= MAX_ENVELOPE_BYTES)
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
        _token(h[token], prefix, expires, t.get("now", time.time))
        fields[token], fields[expiry] = h[token], h[expiry]
        return h[token], expires

    files, files_exp = grant("files", "akd_")
    execution = h.get("awaitok-execution-id", "")
    if "awaitok-execution-id" in h:
        _check(re.fullmatch(r"ake_[A-Za-z0-9_-]{43}", execution))
        fields["awaitok-execution-id"] = execution
    result, result_exp = grant("result", "akr_")
    _check(not result or execution)
    _verify_fields(t, fields, h)
    e = _json(body)
    _check(
        e["destination"] == url
        and re.fullmatch(_UUID, e["action_id"])
        and type(e["revision"]) is int
        and 0 < e["revision"] <= 2**63 - 1
        and key == f"{e['action_id']}.{e['revision']}"
        and ("external_account_id" not in e or e["external_account_id"].strip())
    )
    manifest = e.get("files", [])
    _check(isinstance(manifest, list) and bool(manifest) == bool(files))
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


def _signing_keys(config):
    ids, seeds = set(), set()
    for alg in _ALGS[config["profile"]]:
        prefix = alg.replace("-", "_")
        kid = config[prefix + "_key_id"]
        key_bytes = config.get(prefix + "_key")
        key_file = config.get(prefix + "_key_file")
        _check((key_bytes is None) != (key_file is None))
        raw = Path(key_file).read_bytes() if key_file is not None else key_bytes
        _check(isinstance(raw, bytes))
        _check(re.fullmatch(_ID, kid) and kid not in ids and raw[:32] not in seeds)
        ids.add(kid)
        seeds.add(raw[:32])
        if alg == "ed25519":
            key = ed25519.Ed25519PrivateKey.from_private_bytes(raw[:32])
            _check(key.public_key().public_bytes_raw() == raw[32:])
        else:
            key = mldsa.MLDSA44PrivateKey.from_seed_bytes(raw)
        yield alg, kid, key


def _sign(config, fields):
    now = int(time.time())
    extra = f';nonce="{secrets.token_urlsafe(24)}"' if fields["@method"] in ("GET", "HEAD") else ""
    inputs, signatures = [], []
    for i, (alg, kid, key) in enumerate(_signing_keys(config), 1):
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
        not valid_outcome(outcome)
        or not delivery["result_token"]
        or not delivery["execution_id"]
        or time.time() >= delivery["result_expires"]
        or not target.hostname
        or target.username is not None
        or url != f"https://{target.netloc}/v1/results/{connection}"
    ):
        raise ValueError("invalid result")
    result = {"outcome": outcome}
    if note := result_message(message):
        result["message"] = note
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


def _connect(target, timeout):
    connection = http.client.HTTPSConnection if target.scheme == "https" else http.client.HTTPConnection
    return connection(target.hostname, target.port, timeout=timeout)


def _request(
    transport, operation, method, url, headers, body, codes, limit=0, destination=None, expected=None
):
    target = urlsplit(url)
    conn = transport(target, 15 if method == "POST" else 300)
    try:
        conn.request(method, target.path, body, headers)
        res = conn.getresponse()
        if res.status not in codes:
            raise ExecutorError(operation, res.status)
        if destination is not None:
            digest = hashlib.sha256()
            remaining = limit
            while remaining:
                chunk = res.read(min(remaining, 65536))
                if not chunk or destination.write(chunk) != len(chunk):
                    raise ExecutorError(operation)
                remaining -= len(chunk)
                digest.update(chunk)
            if res.read(1) or digest.hexdigest() != expected:
                raise ExecutorError(operation)
            return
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

    def __init__(self, delivery, *, result_url="", files_origin="", signer=None, transport=_connect):
        self._send = partial(_request, transport)
        self._delivery, self._result, self._files, self._signer = (
            delivery,
            result_url,
            files_origin,
            signer,
        )

    def output_requested(self, path):
        return path in self._delivery["envelope"].get("requested_outputs", [])

    def _prepare(self, payload):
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
            return new_delivery_request(
                self._signer, url, d["key"], body, execution_id=d["execution_id"]
            )
        return {"method": "POST", "url": url, "body": body, "headers": headers}

    def new_result_request(self, outcome, message=""):
        _check(valid_outcome(outcome))
        note = result_message(message)
        return self._prepare({"outcome": outcome, "message": note} if note else {"outcome": outcome})

    def new_output_request(self, output, message=""):
        _check(isinstance(output, dict))
        note = result_message(message)
        payload = {"outcome": "succeeded", "output": output}
        return self._prepare({**payload, "message": note} if note else payload)

    def new_upload_request(self, path, filename, content_type, size):
        _check(type(size) is int and size > 0)
        return self._prepare(
            {"upload": {"path": path, "filename": filename, "content_type": content_type, "size": size}}
        )

    def report(self, outcome, message=""):
        self._send("result", codes=(200, 201), **self.new_result_request(outcome, message))

    def report_output(self, output, message=""):
        self._send("result", codes=(200, 201), **self.new_output_request(output, message))

    def upload_file(self, path, source, content_type, *, filename=None):
        """Upload a local file without buffering it. Only use trusted local paths."""
        source = Path(source)
        with source.open("rb") as stream:
            return self.upload_output(
                path,
                filename or source.name,
                content_type,
                stream,
                size=os.fstat(stream.fileno()).st_size,
            )

    def upload_output(self, path, filename, content_type, data, *, size=None):
        _origin(self._files, local=True)
        if isinstance(data, bytes):
            _check(size is None or size == len(data))
            size = len(data)
        else:
            _check(callable(getattr(data, "read", None)))
            data = _chunks(data, size)
        request = self.new_upload_request(path, filename, content_type, size)
        reply = _json(self._send("reservation", codes=(201,), limit=16384, **request))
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
        self._send(
            "upload",
            "PUT",
            url,
            {
                "Authorization": "Bearer " + grant["token"],
                "Content-Type": content_type,
                "If-None-Match": "*",
                "Content-Length": str(size),
            },
            data,
            (201,),
        )
        return file_id

    def download(self, file_id, *, max_bytes=64 << 20):
        destination = io.BytesIO()
        self.download_to(file_id, destination, max_bytes=max_bytes)
        return destination.getvalue()

    def download_file(self, file_id, target, *, max_bytes=1 << 40):
        """Atomically replace a trusted local path only after verification."""
        target = Path(target)
        with TemporaryDirectory(dir=target.parent) as tmp:
            staging = Path(tmp) / "content"
            with staging.open("xb") as stream:
                staging.chmod(0o600)
                self.download_to(file_id, stream, max_bytes=max_bytes)
            os.replace(staging, target)

    def download_to(self, file_id, destination, *, max_bytes=1 << 40):
        """Use staging storage. Discard all written bytes if this raises."""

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
            headers = sign_download(self._signer, url, d["files_token"])
        self._send("download", "GET", url, headers, None, (200,), f["size"], destination, f["sha256"])
