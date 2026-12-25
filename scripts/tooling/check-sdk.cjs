const { verify, bearerResult } = require("../../dist/toolkit/awaitok.js");
const assert = require("node:assert/strict");
const [args, body, expected] = JSON.parse(require("node:fs").readFileSync(0));
const sample = { envelope: { connection_id: "local" }, result_token: "fixture",
  execution_id: "fixture", result_expires: 4102444800 };
const url = "https://results.example.org/v1/results/local";
assert.equal(bearerResult(sample, url, "soft_fail").redirect, "error");
Promise.all([bearerResult(sample, url, "succeeded").json(),
  bearerResult(sample, url, "hard_fail", "😀".repeat(2000)).json()]).then(([plain, noted]) => {
  assert.deepEqual(plain, { outcome: "succeeded" });
  assert.deepEqual(noted, { outcome: "hard_fail", message: "😀".repeat(1000) });
}).catch(error => { console.error(error.message); process.exitCode = 1; });
assert.throws(() => bearerResult(sample, url + "/other", "succeeded"));
assert.throws(() => bearerResult(sample, url.replace("https:", "http:"), "succeeded"));
const checked = verify(...args, Buffer.from(body, "base64"), "dist/toolkit/awaitok");
checked.then(result => assert.deepEqual(result, expected),
  () => assert.equal(expected, null)).catch(error => {
    console.error(error.message);
    process.exitCode = 1;
  });
