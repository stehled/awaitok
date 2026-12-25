import { execFile } from "node:child_process";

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
  envelope: { connection_id: string; type: string; payload: unknown; [key: string]: unknown };
  key: string;
  digest: string;
  execution_id: string;
  result_token: string;
  result_expires: number;
  files_token: string;
  files_expires: number;
}

// Supply original bytes and header pairs before any framework normalization.
export async function verify(trust: Trust, method: string, url: string,
  headers: [string, string][], body: Uint8Array, binary = "awaitok"): Promise<Delivery> {
  if (body.length > 1048576) throw new Error("oversized delivery");
  const request = { method, url, headers, body: Buffer.from(body).toString("base64") };
  return new Promise((resolve, reject) => {
    const fail = () => reject(new Error("delivery rejected"));
    const child = execFile(binary, ["verify-delivery"], { timeout: 5000, maxBuffer: 8 << 20 },
      (error, stdout) => {
        if (error) return fail();
        try { resolve(JSON.parse(stdout)); } catch { fail(); }
      });
    child.stdin!.on("error", fail);
    child.stdin!.end(JSON.stringify({ trust, request }));
  });
}

// The optional message is shown in History. Never include secrets.
export function bearerResult(delivery: Delivery, url: string,
  outcome: "succeeded" | "hard_fail" | "soft_fail", message = ""): Request {
  const target = new URL(url);
  if (!["succeeded", "hard_fail", "soft_fail"].includes(outcome) ||
      !delivery.result_token || !delivery.execution_id ||
      Date.now() >= 1000 * delivery.result_expires ||
      url !== `https://` + target.host + "/v1/results/" + delivery.envelope.connection_id)
    throw new Error("invalid result");
  return new Request(url, { method: "POST", redirect: "error", headers: {
    "Content-Type": "application/json",
    "Authorization": "Bearer " + delivery.result_token,
    "AwaitOK-Execution-ID": delivery.execution_id,
  }, body: JSON.stringify(message ?
    { outcome, message: Array.from(message).slice(0, 1000).join("") } : { outcome }) });
}
