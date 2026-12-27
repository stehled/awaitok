const assert = require("node:assert/strict");
const sdk = require("../../pkg/typescript");
const { ExecutorClient, ExecutorError, verify } = sdk;
const { Readable, Writable } = require("node:stream");
const fs = require("node:fs");
const http = require("node:http");
const path = require("node:path");
const [args, options, invalid] = JSON.parse(require("node:fs").readFileSync(0));
// Send real requests so header pairs, path, host and body come from Node.
async function checkRequests(args, body, delivery) {
  const server = http.createServer(async (req, res) => {
    try {
      assert.deepEqual(await sdk.verifyRequest(args[0], req), delivery);
      res.writeHead(201).end();
    } catch (e) {
      res.writeHead(e.message === "delivery rejected" ? 401 : 500, { Connection: "close" }).end();
    }
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const send = ({ path = "/hooks", method = "POST", host = "executor.example", extra = {}, data = body }) =>
    new Promise((resolve, reject) => {
      const headers = { ...Object.fromEntries(args[3]), Host: host, ...extra };
      const req = http.request({ port: server.address().port, host: "127.0.0.1", path, method, headers });
      req.on("response", (res) => resolve(res.resume().statusCode)).on("error", reject);
      req.end(data);
    });
  try {
    assert.equal(await send({}), 201);
    for (const bad of [
      { path: "/other" },
      { path: "/hooks?a=1" },
      { host: "other.example" },
      { method: "PUT" },
      { extra: { Authorization: "Bearer unexpected" } },
      { extra: { Signature: ["a", "b"] } },
      { data: Buffer.alloc(sdk.MAX_ENVELOPE_BYTES + 1) },
    ])
      assert.equal(await send(bad), 401, JSON.stringify(Object.keys(bad)));
  } finally {
    server.closeAllConnections();
    server.close();
  }
}
async function check() {
  const body = Buffer.from(args.pop(), "base64");
  const delivery = await verify(...args, body);
  await assert.rejects(
    verify(...args.slice(0, 3), [...args[3], ["Content-Type", "application/json"]], body),
  );
  await assert.rejects(verify({ ...args[0], account: "wrong" }, ...args.slice(1), body));
  for (const bad of invalid) {
    const bytes = Buffer.from(bad.pop(), "base64");
    await assert.rejects(verify(...bad, bytes));
  }
  await checkRequests(args, body, delivery);
  const client = new ExecutorClient(delivery, options);
  assert(client.outputRequested("/pdf"));
  assert(!client.outputRequested("/unused"));
  const file = delivery.envelope.files[0];
  assert.deepEqual(await client.download(file.id), Buffer.from([0, 10, 255]));
  await assert.rejects(client.download(file.id, 2), ExecutorError);
  const chunks = [];
  await client.downloadTo(
    file.id,
    new Writable({
      write(chunk, _encoding, done) {
        chunks.push(chunk);
        done();
      },
    }),
  );
  assert.deepEqual(Buffer.concat(chunks), Buffer.from([0, 10, 255]));
  assert(sdk.validOutcome("failed") && !sdk.validOutcome("unknown"));
  assert.equal(sdk.resultMessage(" a\0b "), "ab");
  assert.equal(sdk.resultMessage("x".repeat(1001)), "x".repeat(999) + "…");
  assert(!sdk.safeKeyHeader("X-Forwarded-Api-Key"));
  assert.deepEqual(sdk.verifyEnvelope(...args, body), delivery);
  await assert.rejects(verify({ ...args[0], key_windows: {} }, ...args.slice(1), body));
  for (const req of [
    client.newResultRequest("failed"),
    client.newOutputRequest({ pdf: file.id }),
    client.newUploadRequest({
      path: "/pdf",
      filename: "file.pdf",
      content_type: "application/pdf",
      size: 4,
    }),
  ]) {
    assert.equal(req.method, "POST");
    assert.equal(req.url, options.result_url);
    if (options.signer)
      sdk.verifyEnvelope(
        { ...args[0], target: req.url },
        "POST",
        req.url,
        Object.entries(req.headers),
        req.body,
      );
    else assert.equal(req.headers.authorization, "Bearer " + delivery.result_token);
  }
  if (options.signer) {
    sdk.validateSigner(options.signer);
    for (const method of ["HEAD", "GET"]) {
      const h = sdk.signDownload(options.signer, args[2], delivery.files_token, method, "bytes=0-1");
      const proof = sdk.verifyDownload(args[0], method, args[2], Object.entries(h));
      assert(proof.nonce.length === 32 && proof.expires > 0);
    }
    const secret = path.join(path.dirname(options.signer.ed25519_key_file), "fixture");
    fs.writeFileSync(secret, "fixture\r\n");
    for (const [mode, header] of [
      ["api_key", "X-Notes-Api-Key"],
      ["bearer", ""],
    ]) {
      const cred = new sdk.Credential(mode, { header, secret_file: secret });
      cred.validate();
      const pin = cred.pin();
      const envelope = { ...delivery.envelope, auth_mode: mode, auth_header: header };
      const req = sdk.newDeliveryRequest(
        options.signer,
        args[2],
        delivery.key,
        Buffer.from(JSON.stringify(envelope)),
        {
          files: { token: delivery.files_token, expires: delivery.files_expires },
          execution_id: delivery.execution_id,
        },
      );
      const pairs = cred.apply(Object.entries(req.headers));
      assert(pin.matches(pairs) && !pin.matches([...pairs, ...pairs]));
      assert.deepEqual(
        (await verify({ ...args[0], credential: pin }, "POST", args[2], pairs, req.body)).envelope,
        envelope,
      );
    }
  }
  const target = path.join(path.dirname(process.env.NODE_EXTRA_CA_CERTS), "output.pdf");
  await client.downloadFile(file.id, target);
  assert.deepEqual(fs.readFileSync(target), Buffer.from([0, 10, 255]));
  fs.writeFileSync(target, "keep");
  const original = file.sha256;
  file.sha256 = "0".repeat(64);
  await assert.rejects(client.download(file.id), ExecutorError);
  await assert.rejects(client.downloadFile(file.id, target), ExecutorError);
  assert.equal(fs.readFileSync(target, "utf8"), "keep");
  assert(!fs.readdirSync(path.dirname(target)).some((name) => name.startsWith(".awaitok-")));
  file.sha256 = original;
  const source = path.join(path.dirname(process.env.NODE_EXTRA_CA_CERTS), "file.pdf");
  const content = Buffer.from("PDF!".repeat(65537));
  fs.writeFileSync(source, content);
  for (const size of [content.length - 1, content.length + 1])
    await assert.rejects(
      client.uploadOutput("/pdf", "file.pdf", "application/pdf", Readable.from([content]), size),
      ExecutorError,
    );
  // One chunk of exactly the wrong size must not complete before the next arrives.
  await assert.rejects(
    client.uploadOutput(
      "/pdf",
      "file.pdf",
      "application/pdf",
      Readable.from([content.subarray(0, 4), content.subarray(4)]),
      4,
    ),
    ExecutorError,
  );
  if (options.signer?.profile === "ed25519") {
    assert.equal(
      await client.uploadOutput(
        "/pdf",
        "file.pdf",
        "application/pdf",
        Readable.from([content.subarray(0, 2), content.subarray(2)]),
        content.length,
      ),
      file.id,
    );
  } else if (options.signer?.profile === "hybrid") {
    assert.equal(await client.uploadOutput("/pdf", "file.pdf", "application/pdf", content), file.id);
  }
  const id = await client.uploadFile("/pdf", source, "application/pdf");
  const unused = new Readable({
    read() {
      throw Error("ready reservation consumed stream");
    },
  });
  assert.equal(
    await client.uploadOutput("/pdf", "file.pdf", "application/pdf", unused, content.length),
    id,
  );
  await assert.rejects(client.report("succeeded"), (e) => e.status === 307);
  assert.equal(id, file.id);
  await client.reportOutput({ pdf: id }, "issued");
  await client.report("hard_fail", "declined");
  await assert.rejects(client.report("soft_fail"), (e) => e instanceof ExecutorError && e.status === 409);
}
check().catch((e) => {
  console.error(e.message);
  process.exitCode = 1;
});
