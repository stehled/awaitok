import {
  createHash,
  createPrivateKey,
  createPublicKey,
  randomBytes,
  timingSafeEqual,
  sign,
  verify as verifyBytes,
} from "node:crypto";
import { open, rename, unlink } from "node:fs/promises";
import { Readable, Writable, Transform } from "node:stream";
import { pipeline } from "node:stream/promises";
import { readFileSync, openSync, readSync, closeSync } from "node:fs";
import { isIPv4, isIPv6 } from "node:net";
import { request as http, type IncomingMessage } from "node:http";
import { request as https } from "node:https";
import { join, isAbsolute, basename, dirname } from "node:path";
import type { ValidateFunction } from "ajv";
import Ajv from "ajv/dist/2020";
import { visit } from "jsonc-parser";

export interface Verifier {
  now?: () => number;
  target: string;
  profile: "ml-dsa-44" | "ed25519" | "hybrid";
  mldsa?: Record<string, string>;
  ed25519?: Record<string, string>;
  key_windows?: Record<string, { not_before?: number; not_after?: number }>;
}
export interface Trust extends Verifier {
  credential?: CredentialCheck;
  connection: string;
  account: string;
  results: "none" | "bearer" | "signature";
  contract: string;
  files?: boolean;
}

export interface Delivery {
  envelope: {
    connection_id: string;
    type: string;
    payload: unknown;
    requested_outputs?: string[];
    preset_fields?: string[];
    files?: { id: string; filename: string; content_type: string; size: number; sha256: string }[];
    [key: string]: unknown;
  };
  key: string;
  digest: string;
  execution_id: string;
  result_token: string;
  result_expires: number;
  files_token: string;
  files_expires: number;
}

// The optional message is shown in History. Never include secrets.
export function bearerResult(delivery: Delivery, url: string, outcome: Outcome, message = ""): Request {
  const target = new URL(url);
  if (
    !validOutcome(outcome) ||
    !delivery.result_token ||
    !delivery.execution_id ||
    Date.now() >= 1000 * delivery.result_expires ||
    url !== `https://` + target.host + "/v1/results/" + delivery.envelope.connection_id
  )
    throw new Error("invalid result");
  const note = resultMessage(message);
  return new Request(url, {
    method: "POST",
    redirect: "error",
    headers: {
      "Content-Type": "application/json",
      Authorization: "Bearer " + delivery.result_token,
      "AwaitOK-Execution-ID": delivery.execution_id,
    },
    body: JSON.stringify(note ? { outcome, message: note } : { outcome }),
  });
}

export interface ExecutorOptions {
  transport?: typeof http | typeof https;
  result_url?: string;
  files_origin?: string;
  signer?: {
    profile: Trust["profile"];
    ml_dsa_44_key_id?: string;
    ml_dsa_44_key_file?: string;
    ed25519_key_id?: string;
    ed25519_key_file?: string;
    ed25519_key?: Uint8Array;
    ml_dsa_44_key?: Uint8Array;
  };
}

export class ExecutorError extends Error {
  constructor(
    operation: string,
    readonly status?: number,
  ) {
    super(operation + " failed" + (status ? " (HTTP " + status + ")" : ""));
  }
}

type Fields = Record<string, string>;
export type Signer = NonNullable<ExecutorOptions["signer"]>;
const uuid = /^[a-f0-9]{8}-(?:[a-f0-9]{4}-){3}[a-f0-9]{12}$/;
const now = () => Math.floor(Date.now() / 1000);
const hash = (bytes: Uint8Array) => createHash("sha256").update(bytes);
const digest = (bytes: Uint8Array) => "sha-256=:" + hash(bytes).digest("base64") + ":";
const covered = (fields: Fields) =>
  "(" +
  Object.keys(fields)
    .map((k) => '"' + k + '"')
    .join(" ") +
  ")";
const base = (fields: Fields, params: string) =>
  Buffer.from(
    Object.entries({ ...fields, "@signature-params": params })
      .map(([k, v]) => '"' + k + '": ' + v)
      .join("\n"),
  );

function check(ok: unknown): asserts ok {
  if (!ok) throw new Error("invalid AwaitOK data");
}

// Grants expire within a day. The prefix separates their purposes.
function checkGrant(prefix: "akd" | "akr", token: string, expires: number, at = now()) {
  check(
    new RegExp(`^${prefix}_[A-Za-z0-9_-]{43}$`).test(token) &&
      Number.isSafeInteger(expires) &&
      at < expires &&
      expires <= at + 86400,
  );
}

function decode(text: string) {
  const data = Buffer.from(text, "base64");
  check(data.toString("base64") === text);
  return data;
}

// Read a public key or contract as the standard Base64 used in trust settings.
export function encodeFile(path: string): string {
  return readFileSync(path).toString("base64");
}

function parse(raw: Uint8Array) {
  const text = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(raw);
  const stack: Set<string>[] = [];
  visit(text, {
    onObjectBegin() {
      stack.push(new Set());
    },
    onObjectProperty(name) {
      const keys = stack[stack.length - 1];
      check(!keys.has(name));
      keys.add(name);
    },
    onObjectEnd() {
      stack.pop();
    },
  });
  return JSON.parse(text, (_, value) => {
    if (typeof value === "number")
      check(Number.isFinite(value) && Math.abs(value) <= Number.MAX_SAFE_INTEGER);
    return value;
  });
}

// Formats follow the validator that AwaitOK runs before approval, so an executor
// never rejects an approved value. testdata/contracts/formats.json pins them.
const two = "(\\d{2}|\\+\\d|-0)";
const timePattern = new RegExp(
  `^${two}:${two}:${two}(?:\\.\\d+)?(?:[zZ]|([+-])${two}:${two})$`,
);
function isDate(s: string) {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(s);
  if (!m) return false;
  const [year, month, day] = m.slice(1).map(Number);
  const leap = year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0);
  const days = [31, leap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31];
  return month >= 1 && month <= 12 && day >= 1 && day <= days[month - 1];
}
function isTime(s: string) {
  const m = timePattern.exec(s);
  if (!m) return false;
  const [h, min, sec, zh, zm] = [m[1], m[2], m[3], m[5] ?? 0, m[6] ?? 0].map(Number);
  if (h > 23 || min > 59 || sec > 60 || zh > 23 || zm > 59) return false;
  const utc = h * 60 + min + (m[4] === "+" ? -1 : 1) * (zh * 60 + zm);
  return sec < 60 || utc === 1439 || utc === -1;
}
function isEmail(s: string) {
  const at = s.lastIndexOf("@"),
    local = s.slice(0, at);
  let domain = s.slice(at + 1);
  if (at < 0 || Buffer.byteLength(s) > 254 || Buffer.byteLength(local) > 64) return false;
  if (
    !/^"[^"\\]*"$/.test(local) &&
    (!/^[a-zA-Z0-9.!#$%&'*+\-/=?^_`{|}~]*$/.test(local) || /^\.|\.$|\.\./.test(local))
  )
    return false;
  if (domain.startsWith("[") && domain.endsWith("]")) {
    domain = domain.slice(1, -1);
    return domain.startsWith("IPv6:") ? isPlainIPv6(domain.slice(5)) : isIPv4(domain);
  }
  domain = domain.replace(/\.$/, "");
  return (
    domain.length <= 253 &&
    domain.split(".").every((l) => /^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$/.test(l))
  );
}
const isPlainIPv6 = (s: string) => !s.includes("%") && isIPv6(s);
function isURI(s: string) {
  const badEscape = /%(?![0-9a-fA-F]{2})/;
  const m = /^[a-zA-Z][a-zA-Z0-9+.-]*:([^?#]*)(?:\?[^#]*)?(?:#([^]*))?$/.exec(s);
  if (!m || /[\x00-\x1f\x7f]/.test(s.split("#", 1)[0]) || badEscape.test(m[2] ?? "")) return false;
  let path = m[1];
  if (!path.startsWith("/")) return true;
  if (path.startsWith("//")) {
    const [, authority, rest] = /^\/\/([^/]*)([^]*)$/.exec(path)!;
    const at = authority.lastIndexOf("@"),
      user = authority.slice(0, Math.max(at, 0)),
      host = authority.slice(at + 1);
    if (!/^[a-zA-Z0-9\-._:~!$&'()*+,;=%@]*$/.test(user) || badEscape.test(user)) return false;
    const ip = /^\[([^[\]]*)\](?::\d*)?$/.exec(host);
    if (ip) {
      if (!isPlainIPv6(ip[1])) return false;
    } else if (
      !/^(?:[^\x00-\x7f]|[a-zA-Z0-9\-_.~!$&'()*+,;=<>"\]]|%[89a-fA-F][0-9a-fA-F])*(?::\d*)?$/.test(host)
    )
      return false;
    path = rest;
  }
  return !badEscape.test(path);
}
const formats = {
  uuid: /^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$/,
  date: isDate,
  time: isTime,
  "date-time": (s: string) => /^[tT]$/.test(s.charAt(10)) && isDate(s.slice(0, 10)) && isTime(s.slice(11)),
  email: isEmail,
  uri: isURI,
};

function validator() {
  return new Ajv({ strict: false, ownProperties: true, formats });
}
const contractValid = validator().compile<{ type: string; inputSchema: object }>(
  parse(readFileSync(join(__dirname, "../schema/contract-v1.json"))),
);

// Cache compiled validators by locally pinned contract, never by webhook payload.
const schemas = new Map<string, { type: string; validate: ValidateFunction }>();
function validatePayload(contract: Buffer, envelope: Delivery["envelope"]) {
  const pin = hash(contract).digest("hex");
  check(envelope.contract_sha256 === pin);
  let schema = schemas.get(pin);
  if (!schema) {
    const spec = parse(contract);
    check(contractValid(spec));
    schema = { type: spec.type, validate: validator().compile(spec.inputSchema) };
    if (schemas.size >= 32) schemas.clear();
    schemas.set(pin, schema);
  }
  check(envelope.type === schema.type && schema.validate(envelope.payload));
}

function algorithms(profile: Trust["profile"]) {
  check(["ml-dsa-44", "ed25519", "hybrid"].includes(profile));
  return profile === "hybrid" ? ["ml-dsa-44", "ed25519"] : [profile];
}

// DER headers for standard SPKI public keys and PKCS#8 private seeds.
function der(ed: boolean, secret: boolean, raw: Buffer) {
  check(raw.length === (secret || ed ? 32 : 1312));
  const prefix = secret
    ? ed
      ? "302e020100300506032b657004220420"
      : "3034020100300b060960864801650304031104228020"
    : ed
      ? "302a300506032b6570032100"
      : "30820532300b06096086480165030403110382052100";
  return Buffer.concat([Buffer.from(prefix, "hex"), raw]);
}

export const MAX_ENVELOPE_BYTES = 1 << 20;
export const MAX_RESULT_MESSAGE = 1000;
export const ED25519 = "ed25519",
  ML_DSA_44 = "ml-dsa-44",
  HYBRID = "hybrid";
export type Outcome = "succeeded" | "failed" | "soft_fail" | "hard_fail";
export type HeaderPairs = [string, string][];
export interface PreparedRequest {
  method: "POST";
  url: string;
  headers: Fields;
  body: Buffer;
}
export interface Access {
  token: string;
  expires: number;
}
export interface DeliveryOptions {
  files?: Access;
  execution_id?: string;
  result?: Access;
}
export type OutputUpload = { path: string; filename: string; content_type: string; size: number };

export function validOutcome(s: string): s is Outcome {
  return ["succeeded", "failed", "soft_fail", "hard_fail"].includes(s);
}
export function resultMessage(message: string) {
  const chars = Array.from(message.replace(/[\x00-\x08\x0b-\x1f\x7f-\x9f]/g, "").trim());
  return chars.length > MAX_RESULT_MESSAGE
    ? chars.slice(0, MAX_RESULT_MESSAGE - 1).join("") + "…"
    : chars.join("");
}

const apiKey = /^x-(?:[a-z0-9-]+-)?api-key$/i;
export function safeKeyHeader(name: string) {
  return apiKey.test(name) && !name.toLowerCase().startsWith("x-forwarded-");
}

export class CredentialCheck {
  private readonly digest: Buffer;
  constructor(
    readonly mode: string,
    readonly header: string,
    value: string,
  ) {
    this.digest = hash(Buffer.from(value)).digest();
  }
  matches(headers: HeaderPairs): boolean {
    const actual = headers.filter(([k]) => k.toLowerCase() === "authorization" || apiKey.test(k));
    if (!this.header) return !actual.length;
    return (
      actual.length === 1 &&
      actual[0][0].toLowerCase() === this.header.toLowerCase() &&
      timingSafeEqual(this.digest, hash(Buffer.from(actual[0][1])).digest())
    );
  }
}

export class Credential {
  constructor(
    readonly mode: "signature" | "api_key" | "bearer" = "signature",
    readonly options: { header?: string; secret_file?: string } = {},
  ) {}
  private read(): [string, string] {
    const { header = "", secret_file = "" } = this.options;
    if (this.mode === "signature") {
      check(!header && !secret_file);
      return ["", ""];
    }
    const bearer = this.mode === "bearer" && !header;
    check((bearer || (this.mode === "api_key" && safeKeyHeader(header))) && isAbsolute(secret_file));
    const fd = openSync(secret_file, "r");
    try {
      const b = Buffer.alloc(4099);
      let size = 0;
      while (size < b.length) {
        const n = readSync(fd, b, size, b.length - size, null);
        if (!n) break;
        size += n;
      }
      const value = b.toString("latin1", 0, size).replace(/\r?\n$/, "");
      check(/^[!-~]{1,4096}$/.test(value));
      return bearer ? ["Authorization", "Bearer " + value] : [header, value];
    } finally {
      closeSync(fd);
    }
  }
  validate() {
    this.read();
  }
  pin() {
    return new CredentialCheck(this.mode, ...this.read());
  }
  apply(headers: HeaderPairs): HeaderPairs {
    check(new Credential().pin().matches(headers));
    const pair = this.read();
    return pair[0] ? [...headers, pair] : [...headers];
  }
}

function downloadFields(method: string, url: string, h: Fields): Fields {
  const u = new URL(url);
  check(
    ["GET", "HEAD"].includes(method) &&
      ["https:", "http:"].includes(u.protocol) &&
      !u.username &&
      !u.password &&
      !/[?#]/.test(url),
  );
  check(/^Bearer akd_[a-zA-Z0-9_-]{43}$/.test(h.authorization));
  const fields: Fields = { "@method": method, "@target-uri": url, authorization: h.authorization };
  if ("range" in h) {
    check(h.range && h.range.trim() === h.range && !/[\r\n]/.test(h.range));
    fields.range = h.range;
  }
  return fields;
}
export function signDownload(
  signer: Signer,
  url: string,
  token: string,
  method = "GET",
  byteRange?: string,
): Fields {
  const headers: Fields = { authorization: "Bearer " + token };
  if (byteRange !== undefined) headers.range = byteRange;
  return { ...headers, ...signed(signer, downloadFields(method, url, headers)) };
}
// The caller must independently verify the grant and consume the nonce.
export function verifyDownload(t: Verifier, method: string, url: string, headers: HeaderPairs) {
  check(url === t.target);
  const h: Fields = Object.create(null);
  for (const [name, value] of headers) {
    const k = name.toLowerCase();
    if (["authorization", "range", "signature", "signature-input"].includes(k)) {
      check(!(k in h) && !/[\r\n]/.test(value));
      h[k] = value;
    }
  }
  return verifyFields(t, downloadFields(method, url, h), h, true)!;
}

export function newDeliveryRequest(
  signer: Signer,
  url: string,
  key: string,
  body: Uint8Array,
  opts: DeliveryOptions = {},
): PreparedRequest {
  check(key && !/[\r\n]/.test(url + key));
  const headers: Fields = {
    "content-type": "application/json",
    "content-digest": digest(body),
    "idempotency-key": key,
  };
  function grant(name: string, access: Access, prefix: "akd" | "akr") {
    checkGrant(prefix, access.token, access.expires);
    headers["awaitok-" + name + "-token"] = access.token;
    headers["awaitok-" + name + "-expires"] = String(access.expires);
  }
  if (opts.files) grant("files", opts.files, "akd");
  if (opts.execution_id) {
    check(/^ake_[A-Za-z0-9_-]{43}$/.test(opts.execution_id));
    headers["awaitok-execution-id"] = opts.execution_id;
  }
  if (opts.result) {
    check(opts.execution_id);
    grant("result", opts.result, "akr");
  }
  Object.assign(headers, signed(signer, { "@method": "POST", "@target-uri": url, ...headers }));
  return { method: "POST", url, headers, body: Buffer.from(body) };
}

function verifyFields(t: Verifier, fields: Fields, h: Fields, download = false) {
  const timestamp = (t.now ?? now)();
  let proof: { nonce: string; expires: number } | undefined;
  const inputs = h["signature-input"].split(", "),
    signatures = h.signature.split(", ");
  const algs = algorithms(t.profile);
  check(algs.length === inputs.length && algs.length === signatures.length);
  const ids = new Set<string>();
  algs.forEach((alg, i) => {
    const label = "sig" + (i + 1) + "=",
      ed = alg === "ed25519";
    const params = inputs[i].slice(label.length),
      sig = signatures[i];
    check(
      inputs[i].startsWith(label + covered(fields)) && sig.startsWith(label + ":") && sig.endsWith(":"),
    );
    const suffix = params.slice(covered(fields).length);
    const nonce = download ? /;nonce="([A-Za-z0-9_-]{32})"$/.exec(suffix) : null;
    check(!download || nonce);
    const m =
      /^;created=(\d{1,15});expires=(\d{1,15});keyid="([a-zA-Z0-9._-]{1,128})";alg="(ml-dsa-44|ed25519)"$/.exec(
        nonce ? suffix.slice(0, nonce.index) : suffix,
      );
    check(
      m &&
        m[4] === alg &&
        +m[1] + 60 === +m[2] &&
        +m[1] <= timestamp &&
        timestamp < +m[2] &&
        !ids.has(m[3]),
    );
    if (nonce) {
      check(!proof || (proof.nonce === nonce[1] && proof.expires === +m[2]));
      proof = { nonce: nonce[1], expires: +m[2] };
    }
    if (t.key_windows !== undefined) {
      check(Object.hasOwn(t.key_windows, m[3]));
      const w = t.key_windows[m[3]];
      check((!w.not_before || +m[1] >= w.not_before) && (!w.not_after || timestamp < w.not_after));
    }
    ids.add(m[3]);
    const keys = ed ? t.ed25519 : t.mldsa;
    check(keys && Object.hasOwn(keys, m[3]));
    const key = createPublicKey({ key: der(ed, false, decode(keys[m[3]])), format: "der", type: "spki" });
    check(verifyBytes(null, base(fields, params), key, decode(sig.slice(label.length + 1, -1))));
  });
  return proof;
}

// Preserve original bytes and duplicate headers. The legacy binary option is ignored.
export async function verify(
  t: Trust,
  method: string,
  url: string,
  headers: [string, string][],
  body: Uint8Array,
  _binary?: string,
): Promise<Delivery> {
  try {
    const d = verifyEnvelope(t, method, url, headers, body),
      e = d.envelope;
    const credential = t.credential ?? new Credential().pin();
    check(
      credential.matches(headers) &&
        e.auth_mode === credential.mode &&
        (e.auth_header === undefined ? "" : String(e.auth_header).toLowerCase()) ===
          (credential.mode === "api_key" ? credential.header.toLowerCase() : ""),
    );
    check(
      ["none", "bearer", "signature"].includes(t.results) &&
        !!d.execution_id === (t.results !== "none") &&
        !!d.result_token === (t.results === "bearer") &&
        (!d.files_token || t.files === true),
    );
    check(
      e.signature_profile === t.profile &&
        t.connection &&
        e.connection_id === t.connection &&
        (e.external_account_id ?? "") === (t.account ?? ""),
    );
    validatePayload(decode(t.contract), e);
    return d;
  } catch {
    throw new Error("delivery rejected");
  }
}

// Verify a Node or Express request. Call this before any body parser: the
// original bytes must still be unread. The received host, path and query must
// match the pinned target.
export async function verifyRequest(t: Trust, req: IncomingMessage): Promise<Delivery> {
  try {
    const target = new URL(t.target);
    // Express rewrites url inside mounted routers and keeps the original here.
    const path = (req as { originalUrl?: string }).originalUrl ?? req.url;
    check(
      req.headers.host === target.host &&
        path === target.pathname + target.search &&
        (!("encrypted" in req.socket) || target.protocol === "https:"),
    );
    const headers: HeaderPairs = [];
    for (let i = 0; i < req.rawHeaders.length; i += 2)
      headers.push([req.rawHeaders[i], req.rawHeaders[i + 1]]);
    const chunks: Buffer[] = [];
    let size = 0;
    // Keep the socket open so the caller can still answer a rejected request.
    for await (const chunk of req.iterator({ destroyOnReturn: false })) {
      size += chunk.length;
      check(size <= MAX_ENVELOPE_BYTES);
      chunks.push(chunk);
    }
    return await verify(t, req.method ?? "", t.target, headers, Buffer.concat(chunks));
  } catch {
    throw new Error("delivery rejected");
  }
}

// Wire verification only. Use verify for executor authorization.
export function verifyEnvelope(
  t: Verifier,
  method: string,
  url: string,
  headers: HeaderPairs,
  body: Uint8Array,
): Delivery {
  try {
    check(method === "POST" && url && url === t.target && body.length <= MAX_ENVELOPE_BYTES);
    const h: Fields = Object.create(null);
    for (const [k, v] of headers) {
      const name = k.toLowerCase();
      if (
        name.startsWith("awaitok-") ||
        ["signature", "signature-input", "content-type", "content-digest", "idempotency-key"].includes(name)
      ) {
        check(!(name in h) && !/[\r\n]/.test(v));
        h[name] = v;
      }
    }
    const key = h["idempotency-key"];
    check(h["content-type"] === "application/json" && digest(body) === h["content-digest"]);
    const fields: Fields = {
      "@method": method,
      "@target-uri": url,
      "content-type": h["content-type"],
      "content-digest": h["content-digest"],
      "idempotency-key": key,
    };
    const timestamp = (t.now ?? now)();
    function grant(name: string, prefix: "akd" | "akr"): [string, number] {
      const token = "awaitok-" + name + "-token",
        expiry = "awaitok-" + name + "-expires";
      if (!(token in h || expiry in h)) return ["", 0];
      const exp = Number(h[expiry]);
      check(String(exp) === h[expiry]);
      checkGrant(prefix, h[token], exp, timestamp);
      fields[token] = h[token];
      fields[expiry] = h[expiry];
      return [h[token], exp];
    }
    const [files_token, files_expires] = grant("files", "akd");
    const execution_id = h["awaitok-execution-id"] ?? "";
    if ("awaitok-execution-id" in h) {
      check(/^ake_[A-Za-z0-9_-]{43}$/.test(execution_id));
      fields["awaitok-execution-id"] = execution_id;
    }
    const [result_token, result_expires] = grant("result", "akr");
    check(!result_token || execution_id);
    verifyFields(t, fields, h);
    const e = parse(body);
    check(
      e.destination === url &&
        typeof e.action_id === "string" &&
        uuid.test(e.action_id) &&
        Number.isSafeInteger(e.revision) &&
        e.revision > 0 &&
        key === e.action_id + "." + e.revision &&
        (e.external_account_id === undefined ||
          (typeof e.external_account_id === "string" && e.external_account_id.trim())),
    );
    const files = e.files === undefined ? [] : e.files;
    check(Array.isArray(files) && !!files.length === !!files_token);
    const seen = new Set<string>();
    for (const f of files) {
      check(
        typeof f.id === "string" &&
          uuid.test(f.id) &&
          !seen.has(f.id) &&
          typeof f.sha256 === "string" &&
          /^[a-f0-9]{64}$/.test(f.sha256) &&
          Number.isSafeInteger(f.size) &&
          f.size > 0 &&
          f.size <= 2 ** 40 &&
          typeof f.filename === "string" &&
          f.filename &&
          typeof f.content_type === "string" &&
          f.content_type,
      );
      seen.add(f.id);
    }
    check(
      e.requested_outputs === undefined ||
        (Array.isArray(e.requested_outputs) &&
          e.requested_outputs.every((p: unknown) => typeof p === "string")),
    );

    return {
      envelope: e,
      key,
      digest: h["content-digest"],
      execution_id,
      result_token,
      result_expires,
      files_token,
      files_expires,
    };
  } catch {
    throw new Error("delivery rejected");
  }
}

function signingKeys(config: Signer) {
  let previous: Buffer | undefined, previousID: string | undefined;
  return algorithms(config.profile).map((alg) => {
    const ed = alg === "ed25519",
      id = ed ? config.ed25519_key_id : config.ml_dsa_44_key_id;
    const path = ed ? config.ed25519_key_file : config.ml_dsa_44_key_file;
    check(id && /^[a-zA-Z0-9._-]{1,128}$/.test(id) && id !== previousID);
    const raw = ed ? config.ed25519_key : config.ml_dsa_44_key;
    check((raw === undefined) !== (path === undefined));
    const bytes = raw === undefined ? readFileSync(path!) : Buffer.from(raw),
      seed = bytes.subarray(0, 32);
    check(bytes.length === (ed ? 64 : 32) && !previous?.equals(seed));
    previous = seed;
    previousID = id;
    const key = createPrivateKey({ key: der(ed, true, seed), format: "der", type: "pkcs8" });
    if (ed)
      check(
        createPublicKey(key)
          .export({ format: "der", type: "spki" })
          .equals(der(true, false, bytes.subarray(32))),
      );
    return { alg, id, key };
  });
}
export function validateSigner(config: Signer) {
  signingKeys(config);
}
function signed(config: Signer, fields: Fields) {
  const created = now(),
    inputs: string[] = [],
    signatures: string[] = [];
  const extra =
    fields["@method"] === "POST" ? "" : ';nonce="' + randomBytes(24).toString("base64url") + '"';
  signingKeys(config).forEach(({ alg, id, key }, i) => {
    const params =
      covered(fields) +
      ";created=" +
      created +
      ";expires=" +
      (created + 60) +
      ';keyid="' +
      id +
      '";alg="' +
      alg +
      '"' +
      extra;
    const label = "sig" + (i + 1) + "=";
    inputs.push(label + params);
    signatures.push(label + ":" + sign(null, base(fields, params), key).toString("base64") + ":");
  });
  return { "Signature-Input": inputs.join(", "), Signature: signatures.join(", ") };
}

function origin(url: string, suffix = "", local = false) {
  const u = new URL(url);
  check(
    !u.username &&
      !u.password &&
      url === u.origin + suffix &&
      (u.protocol === "https:" ||
        (local && u.protocol === "http:" && ["127.0.0.1", "[::1]"].includes(u.hostname))),
  );
}

// Enforce the declared length even when the source has no Content-Length.
// Hold back the last chunk, so a source with a wrong size never completes.
function exactSize(op: string, size: number, sha?: string) {
  let remaining = size;
  let held: Buffer | undefined;
  const digest = sha === undefined ? undefined : createHash("sha256");
  return new Transform({
    transform(chunk: Buffer, _encoding, done) {
      remaining -= chunk.length;
      if (remaining < 0) return done(new ExecutorError(op));
      digest?.update(chunk);
      const ready = held;
      held = chunk;
      done(null, ready);
    },
    flush(done) {
      if (remaining !== 0 || (digest && digest.digest("hex") !== sha)) return done(new ExecutorError(op));
      done(null, held);
    },
  });
}

async function request(
  transport: ExecutorOptions["transport"],
  op: string,
  method: string,
  url: string,
  headers: Fields,
  body: Uint8Array | Readable | undefined,
  codes: number[],
  limit = 0,
  destination?: Writable,
  sha?: string,
): Promise<Buffer> {
  const send = transport ?? (url.startsWith("https:") ? https : http);
  const signal = AbortSignal.timeout(method === "POST" ? 15000 : 300000);
  const req = send(url, { method, headers, signal });
  const response = new Promise<IncomingMessage>((resolve, reject) => {
    req.once("response", (res) => {
      if (!codes.includes(res.statusCode!)) {
        reject(new ExecutorError(op, res.statusCode));
        res.destroy();
      } else resolve(res);
    });
    req.on("error", () => reject(new ExecutorError(op)));
  });
  try {
    const sent =
      body instanceof Readable
        ? pipeline(body, exactSize(op, Number(headers["Content-Length"])), req)
        : req.end(body);
    const [res] = await Promise.all([response, sent]);
    if (destination) {
      await pipeline(res, exactSize(op, limit, sha), destination);
      return Buffer.alloc(0);
    }
    if (!limit) {
      res.destroy();
      return Buffer.alloc(0);
    }
    let size = 0;
    const chunks: Buffer[] = [];
    for await (const chunk of res) {
      size += chunk.length;
      if (size > limit) throw new ExecutorError(op);
      chunks.push(chunk);
    }
    return Buffer.concat(chunks);
  } catch (err) {
    req.destroy();
    if (err instanceof ExecutorError) throw err;
    throw new ExecutorError(op);
  }
}

export class ExecutorClient {
  constructor(
    private readonly delivery: Delivery,
    private readonly options: ExecutorOptions,
  ) {}

  outputRequested(path: string): boolean {
    return this.delivery.envelope.requested_outputs?.includes(path) ?? false;
  }

  private prepare(payload: Record<string, unknown>): PreparedRequest {
    const d = this.delivery,
      e = d.envelope,
      { result_url: url, signer } = this.options;
    check(url && /^ake_[A-Za-z0-9_-]{43}$/.test(d.execution_id));
    origin(url, "/v1/results/" + e.connection_id);
    const headers: Fields = { "content-type": "application/json" };
    if (signer !== undefined) {
      check(!d.result_token && e.config_sha256);
      payload = {
        type: "awaitok.result.v1",
        payload,
        destination: url,
        action_id: e.action_id,
        revision: e.revision,
        connection_id: e.connection_id,
        config_sha256: e.config_sha256,
      };
    }
    const body = Buffer.from(
      JSON.stringify(payload, (_, v) => {
        check(typeof v !== "number" || (Number.isFinite(v) && Math.abs(v) <= Number.MAX_SAFE_INTEGER));
        return v;
      }),
    );
    check(body.length <= 16384);
    if (signer === undefined) {
      checkGrant("akr", d.result_token, d.result_expires);
      headers.authorization = "Bearer " + d.result_token;
      headers["awaitok-execution-id"] = d.execution_id;
    } else {
      return newDeliveryRequest(signer, url, d.key, body, { execution_id: d.execution_id });
    }
    return { method: "POST", url, headers, body };
  }

  newResultRequest(outcome: Outcome, message = "") {
    check(validOutcome(outcome));
    const note = resultMessage(message);
    return this.prepare(note ? { outcome, message: note } : { outcome });
  }

  newOutputRequest(output: Record<string, unknown>, message = "") {
    check(output && typeof output === "object" && !Array.isArray(output));
    const note = resultMessage(message);
    return this.prepare({ outcome: "succeeded", output, ...(note && { message: note }) });
  }

  newUploadRequest(upload: OutputUpload) {
    check(Number.isSafeInteger(upload.size) && upload.size > 0);
    return this.prepare({ upload });
  }

  private async post({ method, url, headers, body }: PreparedRequest, reserve = false) {
    if (reserve)
      return parse(
        await request(this.options.transport, "reservation", method, url, headers, body, [201], 16384),
      );
    await request(this.options.transport, "result", method, url, headers, body, [200, 201]);
  }

  async report(outcome: Outcome, message = ""): Promise<void> {
    await this.post(this.newResultRequest(outcome, message));
  }
  async reportOutput(output: Record<string, unknown>, message = ""): Promise<void> {
    await this.post(this.newOutputRequest(output, message));
  }

  async uploadFile(
    path: string,
    source: string,
    contentType: string,
    filename = basename(source),
  ): Promise<string> {
    const file = await open(source, "r");
    try {
      const info = await file.stat();
      check(info.isFile());
      const stream = file.createReadStream({ autoClose: false });
      try {
        return await this.uploadOutput(path, filename, contentType, stream, info.size);
      } finally {
        stream.destroy();
      }
    } finally {
      await file.close();
    }
  }

  async uploadOutput(
    path: string,
    filename: string,
    contentType: string,
    data: Uint8Array | Readable,
    size?: number,
  ): Promise<string> {
    const files = this.options.files_origin;
    check(files);
    origin(files, "", true);
    if (data instanceof Uint8Array) {
      check(size === undefined || size === data.byteLength);
      size = data.byteLength;
    }
    check(size !== undefined);
    const reply = await this.post(
      this.newUploadRequest({ path, filename, content_type: contentType, size }),
      true,
    );
    const id = reply.file_id,
      grant = reply.upload;
    check(typeof id === "string" && uuid.test(id));
    if (reply.status === "ready") return id;
    const url = files + "/v1/uploads/" + id + "/content";
    check(
      reply.status === "pending_upload" &&
        grant.method === "PUT" &&
        grant.url === url &&
        /^aku_[A-Za-z0-9_-]{43}$/.test(grant.token) &&
        Number.isSafeInteger(grant.expires_at) &&
        grant.expires_at > now(),
    );
    await request(
      this.options.transport,
      "upload",
      "PUT",
      url,
      {
        Authorization: "Bearer " + grant.token,
        "Content-Type": contentType,
        "If-None-Match": "*",
        "Content-Length": String(size),
      },
      data,
      [201],
    );
    return id;
  }

  async download(fileID: string, maxBytes = 64 << 20): Promise<Buffer> {
    const chunks: Buffer[] = [];
    await this.downloadTo(
      fileID,
      new Writable({
        write(chunk, _encoding, done) {
          chunks.push(chunk);
          done();
        },
      }),
      maxBytes,
    );
    return Buffer.concat(chunks);
  }

  // Replace only after a complete, verified download to a sibling file.
  async downloadFile(fileID: string, target: string, maxBytes = 2 ** 40): Promise<void> {
    const staging = join(dirname(target), ".awaitok-" + randomBytes(16).toString("hex"));
    const file = await open(staging, "wx", 0o600);
    try {
      const stream = file.createWriteStream();
      try {
        await this.downloadTo(fileID, stream, maxBytes);
      } finally {
        stream.destroy();
        await file.close();
      }
      await rename(staging, target);
    } catch (error) {
      await unlink(staging);
      throw error;
    }
  }

  // Use staging storage. Discard its contents if verification fails.
  async downloadTo(fileID: string, destination: Writable, maxBytes = 2 ** 40): Promise<void> {
    const d = this.delivery,
      e = d.envelope,
      { files_origin: files, signer } = this.options;
    check(files);
    origin(files, "", true);
    const f = e.files?.find((item) => item.id === fileID);
    if (!f || !(f.size > 0 && f.size <= maxBytes)) throw new ExecutorError("download");
    checkGrant("akd", d.files_token, d.files_expires);
    const url = files + "/v1/actions/" + e.action_id + "/revisions/" + e.revision + "/files/" + fileID;
    const headers =
      signer === undefined
        ? { authorization: "Bearer " + d.files_token }
        : signDownload(signer, url, d.files_token);
    await request(
      this.options.transport,
      "download",
      "GET",
      url,
      headers,
      undefined,
      [200],
      f.size,
      destination,
      f.sha256,
    );
  }
}
