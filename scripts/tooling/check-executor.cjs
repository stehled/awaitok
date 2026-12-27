const assert = require("node:assert/strict");
const { ExecutorClient, ExecutorError, verify } = require("../../pkg/typescript");
const [args, options, invalid] = JSON.parse(require("node:fs").readFileSync(0));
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
  const client = new ExecutorClient(delivery, options);
  assert(client.outputRequested("/pdf"));
  assert(!client.outputRequested("/unused"));
  const file = delivery.envelope.files[0];
  assert.deepEqual(await client.download(file.id), Buffer.from([0, 10, 255]));
  await assert.rejects(client.download(file.id, 2), ExecutorError);
  const original = file.sha256;
  file.sha256 = "0".repeat(64);
  await assert.rejects(client.download(file.id), ExecutorError);
  file.sha256 = original;
  const send = () => client.uploadOutput("/pdf", "file.pdf", "application/pdf", Buffer.from("PDF!"));
  const id = await send();
  assert.equal(await send(), id);
  await assert.rejects(client.report("succeeded"), (e) => e.status === 307);
  assert.equal(id, file.id);
  await client.reportOutput({ pdf: id });
  await client.report("hard_fail", "declined");
  await assert.rejects(client.report("soft_fail"), (e) => e instanceof ExecutorError && e.status === 409);
}
check().catch((e) => {
  console.error(e.message);
  process.exitCode = 1;
});
