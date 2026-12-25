# Python and TypeScript executor SDKs

The [Python module](../pkg/python/awaitok.py) and [Node.js TypeScript module](../pkg/typescript/awaitok.ts)
start `awaitok verify-delivery` locally for each request. Install the matching
Go binary on the executor host, preferably at an absolute path. Both modules
use the Go verifier for ML-DSA-44, Ed25519 and hybrid signatures. Allow for
subprocess startup and limit concurrent requests. For high throughput use
the [Go package](writing-executors.md).

## Trust configuration

Construct trust from local settings only. Load the contract and raw public
keys as standard Base64. Use both key maps for hybrid mode. The URL passed
as the third argument must reflect the actual received host, request path
and query on a trusted listener. Preserve duplicate headers, the original
method and the original body bytes. Reject oversized requests before
buffering them. Do not expose the CLI input format as an HTTP endpoint.

```python
from base64 import b64encode
from pathlib import Path
from awaitok import verify, bearer_result

def encoded(path):
    return b64encode(Path(path).read_bytes()).decode("ascii")

trust = dict(
    target="https://notes.example.org/hooks/notes",
    profile="ml-dsa-44", connection="personal", account="acct-personal",
    mldsa={"primary": encoded("primary.pub")},
    contract=encoded("note.create.json"), results="bearer", files=False,
)
delivery = verify(trust, method, received_url, header_pairs, body_bytes,
                  binary="/usr/local/bin/awaitok")
# After durable receipt, acknowledgment and successful execution
request = bearer_result(delivery, "https://results.example.org/v1/results/personal",
                        "succeeded")
# requests.post(**request) sends the callback.
```

```ts
import { readFileSync } from "node:fs";
import { verify, bearerResult } from "./awaitok.js";

const delivery = await verify({
  target: "https://notes.example.org/hooks/notes",
  profile: "ml-dsa-44", connection: "personal", account: "acct-personal",
  mldsa: { primary: readFileSync("primary.pub").toString("base64") },
  contract: readFileSync("note.create.json").toString("base64"),
  results: "bearer", files: false,
}, method, receivedURL, headerPairs, bodyBytes, "/usr/local/bin/awaitok");
// After durable receipt, acknowledgment and successful execution
const request = bearerResult(delivery,
  "https://results.example.org/v1/results/personal", "succeeded");
// fetch(request) sends the callback.
```

Pass a fourth argument to explain a failure to reviewers, for example
`bearer_result(delivery, url, "hard_fail", "Card declined")`. See
[result messages](webhook.md#explain-a-result).

Set `account` to the empty string for a binding with no external ID. Both
SDKs require signature-only inbound authentication (`auth.mode=signature`).
The separate `results` setting accepts `none`, `bearer` or `signature`.
The helpers build bearer callbacks. Use Go for signing result requests
and file downloads. Enabling `files` accepts a signed manifest. Verify the
size and digest of each downloaded file before use.

## Handling a verified job

The verifier checks the local profile, target, key IDs, signatures, digest,
account, action type, contract pin and payload schema. Fail closed on any
exception. Use the returned `key`, `digest` and `execution_id` for
[durable deduplication](writing-executors.md#deduplicate-when-reporting-execution-results).
The result includes sensitive grants. Never log the IPC stream or entire
delivery object. Preserve the original body for exact numbers and byte
comparisons. JavaScript numbers have limited integer precision.

Return HTTP 200 or 201 once receipt is durable. Only then report an
[execution result](webhook.md#execution-results) to a pinned local URL.
Check the callback response and reconcile any uncertain outcome.
