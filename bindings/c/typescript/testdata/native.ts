import { spawn } from "node:child_process";
import { once } from "node:events";
import { createInterface } from "node:readline";
import assert from "node:assert/strict";
import { TailShareClient } from "../client.ts";

const [host, path, pin] = process.argv.slice(2);
const client = new TailShareClient(async () => {
  const child = spawn(host, [path, pin], { stdio: ["pipe", "pipe", "inherit", 3] });
  const exit = once(child, "exit");
  const lines = createInterface({ input: child.stdout! })[Symbol.asyncIterator]();
  return {
    async call(json) {
      child.stdin!.write(json + "\n");
      const r = await lines.next();
      assert.equal(r.done, false);
      return { status: 0, line: r.value + "\n" };
    },
    async close() {
      child.stdin!.end();
      const [code] = await exit;
      assert.equal(code, 0);
    },
  };
});
try {
  const initial = await client.next();
  assert.equal(initial.state?.drive, false);
  assert.equal(initial.state?.online, false);
  await client.action("drive", "phone", "share");
  const changed = await client.next();
  assert.equal(changed.state?.drive, true);
  assert.equal(changed.revision, initial.revision + 1);
  assert.equal(changed.epoch, initial.epoch);
  await assert.rejects(client.action("drive", "phone", "share"), { code: "rejected" });
} finally {
  await client.close();
}
