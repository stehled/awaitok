// Check that payload formats match the Go validator on signed deliveries.
const assert = require("node:assert/strict");
const { verify } = require("../../pkg/typescript");
(async () => {
  for (const [args, valid, name] of JSON.parse(require("node:fs").readFileSync(0))) {
    const accepted = await verify(...args.slice(0, 4), Buffer.from(args[4], "base64")).then(
      () => true,
      () => false,
    );
    assert.equal(accepted, valid, name);
  }
})().catch((e) => {
  console.error(e.message);
  process.exitCode = 1;
});
