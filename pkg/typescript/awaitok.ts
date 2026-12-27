import {
  createHash,
  createPrivateKey,
  createPublicKey,
  randomBytes,
  sign,
  verify as verifyBytes,
} from "node:crypto";
import { readFileSync } from "node:fs";
import { request as http } from "node:http";
import { request as https } from "node:https";
import { join } from "node:path";
import type { ValidateFunction } from "ajv";
import Ajv from "ajv/dist/2020";
import addFormats from "ajv-formats";
import { visit } from "jsonc-parser";

export interface Trust {
  target: string;
  profile: "ml-dsa-44" | "ed25519" | "hybrid";
  connection: string;
  account: string;
  results: "none" | "bearer" | "signature";
  contract: string;
  mldsa?: Record<string, string>;
  ed25519?: Record<string, string>;
  files?: boolean;
}

export interface Delivery {
  envelope: {
    connection_id: string;
    type: string;
    payload: unknown;
    requested_outputs?: string[];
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
export function bearerResult(
  delivery: Delivery,
  url: string,
  outcome: "succeeded" | "hard_fail" | "soft_fail",
  message = "",
): Request {
  const target = new URL(url);
  if (
    !["succeeded", "hard_fail", "soft_fail"].includes(outcome) ||
    !delivery.result_token ||
    !delivery.execution_id ||
    Date.now() >= 1000 * delivery.result_expires ||
    url !== `https://` + target.host + "/v1/results/" + delivery.envelope.connection_id
  )
    throw new Error("invalid result");
  return new Request(url, {
    method: "POST",
    redirect: "error",
    headers: {
      "Content-Type": "application/json",
      Authorization: "Bearer " + delivery.result_token,
      "AwaitOK-Execution-ID": delivery.execution_id,
    },
    body: JSON.stringify(
      message ? { outcome, message: Array.from(message).slice(0, 1000).join("") } : { outcome },
    ),
  });
}

export interface ExecutorOptions {
  result_url?: string;
  files_origin?: string;
  signer?: {
    profile: Trust["profile"];
    ml_dsa_44_key_id?: string;
    ml_dsa_44_key_file?: string;
    ed25519_key_id?: string;
    ed25519_key_file?: string;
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
type Signer = NonNullable<ExecutorOptions["signer"]>;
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

function decode(text: string) {
  const data = Buffer.from(text, "base64");
  check(data.toString("base64") === text);
  return data;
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

function validator() {
  return addFormats(new Ajv({ strict: false, ownProperties: true }));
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

function verifyFields(t: Trust, fields: Fields, h: Fields) {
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
    const m =
      /^;created=(\d{1,15});expires=(\d{1,15});keyid="([a-zA-Z0-9._-]{1,128})";alg="(ml-dsa-44|ed25519)"$/.exec(
        params.slice(covered(fields).length),
      );
    check(m && m[4] === alg && +m[1] + 60 === +m[2] && +m[1] <= now() && now() < +m[2] && !ids.has(m[3]));
    ids.add(m[3]);
    const keys = ed ? t.ed25519 : t.mldsa;
    check(keys && Object.hasOwn(keys, m[3]));
    const key = createPublicKey({ key: der(ed, false, decode(keys[m[3]])), format: "der", type: "spki" });
    check(verifyBytes(null, base(fields, params), key, decode(sig.slice(label.length + 1, -1))));
  });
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
    check(method === "POST" && url && url === t.target && body.length <= 1048576);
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
    function grant(name: string, pattern: RegExp): [string, number] {
      const token = "awaitok-" + name + "-token",
        expiry = "awaitok-" + name + "-expires";
      if (!(token in h || expiry in h)) return ["", 0];
      const exp = Number(h[expiry]);
      check(
        pattern.test(h[token]) &&
          Number.isSafeInteger(exp) &&
          String(exp) === h[expiry] &&
          now() < exp &&
          exp <= now() + 86400,
      );
      fields[token] = h[token];
      fields[expiry] = h[expiry];
      return [h[token], exp];
    }
    const [files_token, files_expires] = grant("files", /^akd_[A-Za-z0-9_-]{43}$/);
    const execution_id = h["awaitok-execution-id"] ?? "";
    if ("awaitok-execution-id" in h) {
      check(/^ake_[A-Za-z0-9_-]{43}$/.test(execution_id));
      fields["awaitok-execution-id"] = execution_id;
    }
    const [result_token, result_expires] = grant("result", /^akr_[A-Za-z0-9_-]{43}$/);
    check(
      ["none", "bearer", "signature"].includes(t.results) &&
        !!execution_id === (t.results !== "none") &&
        !!result_token === (t.results === "bearer"),
    );
    verifyFields(t, fields, h);
    const e = parse(body),
      contract = decode(t.contract);
    check(
      e.destination === url &&
        typeof e.action_id === "string" &&
        uuid.test(e.action_id) &&
        Number.isSafeInteger(e.revision) &&
        e.revision > 0 &&
        key === e.action_id + "." + e.revision &&
        e.signature_profile === t.profile &&
        e.auth_mode === "signature" &&
        t.connection &&
        e.connection_id === t.connection &&
        (e.external_account_id === undefined
          ? !t.account
          : e.external_account_id === t.account && t.account.trim()),
    );
    const files = e.files === undefined ? [] : e.files;
    check(Array.isArray(files) && !!files.length === !!files_token && (!files_token || t.files === true));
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
    validatePayload(contract, e);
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

function signed(config: Signer, fields: Fields) {
  const created = now(),
    inputs: string[] = [],
    signatures: string[] = [];
  const extra = fields["@method"] === "GET" ? ';nonce="' + randomBytes(24).toString("base64url") + '"' : "";
  let previous: Buffer | undefined, previousID: string | undefined;
  algorithms(config.profile).forEach((alg, i) => {
    const ed = alg === "ed25519",
      id = ed ? config.ed25519_key_id : config.ml_dsa_44_key_id;
    const path = ed ? config.ed25519_key_file : config.ml_dsa_44_key_file;
    check(id && /^[a-zA-Z0-9._-]{1,128}$/.test(id) && id !== previousID && path);
    const bytes = readFileSync(path),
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

function request(
  op: string,
  method: string,
  url: string,
  headers: Fields,
  body: Uint8Array | undefined,
  codes: number[],
  limit = 0,
): Promise<Buffer> {
  const send = url.startsWith("https:") ? https : http;
  return new Promise((resolve, reject) => {
    const fail = () => reject(new ExecutorError(op));
    const req = send(
      url,
      { method, headers, signal: AbortSignal.timeout(method === "POST" ? 15000 : 300000) },
      (res) => {
        if (!codes.includes(res.statusCode!)) {
          reject(new ExecutorError(op, res.statusCode));
          res.destroy();
          return;
        }
        if (!limit) {
          resolve(Buffer.alloc(0));
          res.destroy();
          return;
        }
        let size = 0;
        const chunks: Buffer[] = [];
        res.on("error", fail);
        res.on("data", (chunk: Buffer) => {
          size += chunk.length;
          if (size > limit) {
            fail();
            res.destroy();
            return;
          }
          chunks.push(chunk);
        });
        res.on("end", () => resolve(Buffer.concat(chunks)));
      },
    );
    req.on("error", fail);
    req.end(body);
  });
}

export class ExecutorClient {
  constructor(
    private readonly delivery: Delivery,
    private readonly options: ExecutorOptions,
  ) {}

  outputRequested(path: string): boolean {
    return this.delivery.envelope.requested_outputs?.includes(path) ?? false;
  }

  private async post(payload: Record<string, unknown>, reserve = false) {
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
      check(
        /^akr_[A-Za-z0-9_-]{43}$/.test(d.result_token) &&
          d.result_expires > now() &&
          d.result_expires <= now() + 86400,
      );
      headers.authorization = "Bearer " + d.result_token;
      headers["awaitok-execution-id"] = d.execution_id;
    } else {
      headers["content-digest"] = digest(body);
      headers["idempotency-key"] = d.key;
      headers["awaitok-execution-id"] = d.execution_id;
      Object.assign(headers, signed(signer, { "@method": "POST", "@target-uri": url, ...headers }));
    }
    if (reserve) return parse(await request("reservation", "POST", url, headers, body, [201], 16384));
    await request("result", "POST", url, headers, body, [200, 201]);
  }

  async report(outcome: "succeeded" | "soft_fail" | "hard_fail", message = ""): Promise<void> {
    check(["succeeded", "soft_fail", "hard_fail"].includes(outcome));
    const chars = Array.from(message.replace(/[\x00-\x08\x0b-\x1f\x7f-\x9f]/g, "").trim());
    const note = chars.length > 1000 ? chars.slice(0, 999).join("") + "…" : chars.join("");
    await this.post(note ? { outcome, message: note } : { outcome });
  }

  async reportOutput(output: Record<string, unknown>): Promise<void> {
    check(output && typeof output === "object" && !Array.isArray(output));
    await this.post({ outcome: "succeeded", output });
  }

  async uploadOutput(
    path: string,
    filename: string,
    contentType: string,
    data: Uint8Array,
  ): Promise<string> {
    const files = this.options.files_origin;
    check(files && data.byteLength);
    origin(files);
    const reply = await this.post(
      { upload: { path, filename, content_type: contentType, size: data.byteLength } },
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
      "upload",
      "PUT",
      url,
      {
        Authorization: "Bearer " + grant.token,
        "Content-Type": contentType,
        "If-None-Match": "*",
        "Content-Length": String(data.byteLength),
      },
      data,
      [201],
    );
    return id;
  }

  async download(fileID: string, maxBytes = 64 << 20): Promise<Buffer> {
    const d = this.delivery,
      e = d.envelope,
      { files_origin: files, signer } = this.options;
    check(files);
    origin(files, "", true);
    const f = e.files?.find((item) => item.id === fileID);
    if (!f || !(f.size > 0 && f.size <= maxBytes)) throw new ExecutorError("download");
    check(
      /^akd_[A-Za-z0-9_-]{43}$/.test(d.files_token) &&
        d.files_expires > now() &&
        d.files_expires <= now() + 86400,
    );
    const url = files + "/v1/actions/" + e.action_id + "/revisions/" + e.revision + "/files/" + fileID;
    const headers = { authorization: "Bearer " + d.files_token };
    if (signer !== undefined)
      Object.assign(headers, signed(signer, { "@method": "GET", "@target-uri": url, ...headers }));
    const data = await request("download", "GET", url, headers, undefined, [200], f.size);
    if (data.length !== f.size || hash(data).digest("hex") !== f.sha256)
      throw new ExecutorError("download");
    return data;
  }
}
