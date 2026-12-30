import test from "node:test";
import assert from "node:assert/strict";
import { TailShareClient } from "./client.ts";

const epoch = "a".repeat(32);
const state = {
  online: true,
  running: true,
  workers: 1,
  workerCeiling: 2,
  drive: false,
  transport: "tcp",
  maxStreams: 4,
  bytesPerSecond: 0,
  configRevision: 1,
};
function row(Handle: string) {
  return {
    Handle,
    Peer: "phone",
    Kind: "file",
    Code: "",
    State: "running",
    Done: 0,
    Total: 2 ** 40,
    BytesPerSecond: 0,
    Window: 1,
    Retries: 0,
  };
}
const first = { sessionInfo: true, revision: 0, items: [] };
const info = { version: 1, role: "control", methods: ["state.snapshot", "state.watch", "host.drive"] };
const snapshot = { epoch, revision: 9, state, items: [row("a")] };

type Request = Record<string, unknown>;
type Step = [string, unknown];
function script(...sessions: Step[][]) {
  const calls: Request[] = [];
  let closes = 0;
  const client = new TailShareClient(async () => {
    const steps = sessions.shift();
    assert.ok(steps, "unexpected reconnect");
    return {
      async call(json) {
        const input = JSON.parse(json);
        calls.push(input);
        assert.equal(input.id, undefined);
        assert.equal(input.v, undefined);
        const step = steps.shift();
        assert.ok(step);
        assert.equal(input.method, step[0]);
        const out = step[1];
        if (typeof out === "number") return { status: out };
        const payload = typeof out === "string" ? { code: out } : { code: "ok", result: out };
        return { status: 0, line: JSON.stringify({ v: 1, id: calls.length, ...payload }) + "\n" };
      },
      close() {
        closes++;
        assert.equal(steps.length, 0);
      },
    };
  });
  return { client, calls, closes: () => closes };
}
function discovery(): Step[] {
  return [
    ["jobs.snapshot", first],
    ["session.info", info],
  ];
}

test("controller paginates, applies replay after disconnect, resnapshots after process restart", async () => {
  const { client, calls, closes } = script(
    [
      ...discovery(),
      ["state.snapshot", { ...snapshot, next: 1 }],
      ["state.snapshot", { ...snapshot, items: [row("b")] }],
      ["state.watch", 4],
    ],
    [
      ...discovery(),
      ["state.watch", "timeout"],
      [
        "state.watch",
        {
          epoch,
          revision: 12,
          changes: [{ remove: "a" }, { job: row("c") }, { state: { ...state, drive: true } }],
          more: true,
        },
      ],
      ["state.watch", "expired"],
      ["state.snapshot", { ...snapshot, epoch: "b".repeat(32), revision: 0, items: [] }],
    ],
  );
  const initial = await client.next();
  assert.equal(initial.jobs.length, 2);
  assert.deepEqual(calls[3], { method: "state.snapshot", epoch, revision: 9, offset: 1 });
  const resumed = await client.next();
  assert.deepEqual(
    resumed.jobs.map((x) => x.Handle),
    ["b", "c"],
  );
  assert.ok(resumed.state?.drive);
  assert.equal(initial.state?.drive, false);
  assert.deepEqual(calls[4], calls[7]);
  assert.deepEqual(calls[4], calls[8]);
  const restarted = await client.next();
  assert.equal(restarted.revision, 0);
  assert.equal(restarted.jobs.length, 0);
  assert.equal(calls[9].revision, 12);
  await client.close();
  assert.equal(closes(), 2);
});

test("v1 watches snapshots without probing unadvertised methods", async () => {
  const { client } = script([
    ["jobs.snapshot", { revision: 2, items: [] }],
    ["jobs.watch", { revision: 5 }],
    ["jobs.snapshot", { revision: 6, items: [row("x")] }],
  ]);
  assert.equal((await client.next()).revision, 2);
  await assert.rejects(client.action("drive", "phone", "choice"), { code: "rejected" });
  assert.equal((await client.next()).revision, 6);
  await client.close();
});

test("observer cannot exercise controller actions even if malformed inventory advertises them", async () => {
  const { client } = script([
    ["jobs.snapshot", first],
    ["session.info", { ...info, role: "observe" }],
  ]);
  assert.equal((await client.next()).state, undefined);
  await assert.rejects(client.action("drive", "phone", "choice"), { code: "rejected" });
  await client.close();
});

test("disallowed paths, bad keys and ambiguous side effects are never retried", async () => {
  const { client, calls } = script([...discovery(), ["state.snapshot", snapshot], ["host.drive", 5]]);
  await client.next();
  await assert.rejects(client.action("drive", "phone", "../secret"), { code: "protocol" });
  await assert.rejects(client.action("drive", "phone", "choice", epoch), { code: "protocol" });
  await assert.rejects(client.action("drive", "phone", "choice"), { code: "disconnected" });
  assert.equal(calls.length, 4);
  await client.close();
});

test("invalid replay never alters an already returned view", async () => {
  const { client } = script([
    ...discovery(),
    ["state.snapshot", snapshot],
    ["state.watch", { epoch, revision: 11, changes: [{ remove: "a" }, { state, job: row("b") }] }],
  ]);
  const initial = await client.next();
  await assert.rejects(client.next(), { code: "protocol" });
  assert.equal(initial.jobs[0].Handle, "a");
  assert.ok(Object.isFrozen(initial.jobs[0]));
  await client.close();
});

test("authentication failure does not retry and transport retry is bounded", async () => {
  const { client } = script([["jobs.snapshot", 3]]);
  await assert.rejects(client.next(), { code: "auth" });
  const other = script([["jobs.snapshot", 2]], [["jobs.snapshot", 4]]);
  await assert.rejects(other.client.next(), { code: "disconnected" });
  assert.equal(other.closes(), 2);
});

test("close interrupts a pending read and racing readers are rejected", async () => {
  let stop!: () => void;
  const interrupted = new Promise<void>((resolve) => {
    stop = resolve;
  });
  const client = new TailShareClient(async () => ({
    async call() {
      await interrupted;
      return { status: 2 };
    },
    close() {
      stop();
    },
  }));
  const pending = client.next();
  await assert.rejects(client.next(), { code: "busy" });
  await client.close();
  await assert.rejects(pending, { code: "closed" });
  await assert.rejects(client.next(), { code: "closed" });
});
