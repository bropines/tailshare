// The trusted native host owns the TLS credentials, the C handle and all
// memory crossing the FFI boundary. No socket or web endpoint is opened here.
export interface Transport {
  call(request: string, timeoutMs: number): Promise<{ status: number; line?: string }>;
  close(): void | Promise<void>;
}
export type Open = (signal: AbortSignal) => Promise<Transport>;
export type Job = Readonly<{
  Handle: string;
  Peer?: string;
  Kind?: string;
  State: string;
  Code: string;
  Done: number;
  Total: number;
  BytesPerSecond: number;
  Window: number;
  Retries: number;
}>;
export type Runtime = Readonly<{
  online: boolean;
  running: boolean;
  drive: boolean;
  workers: number;
  workerCeiling: number;
  transport: string;
  maxStreams: number;
  bytesPerSecond: number;
  configRevision: number;
}>;
export type View = Readonly<{
  epoch?: string;
  revision: number;
  state?: Runtime;
  jobs: readonly Job[];
}>;
export type Action =
  | "drive"
  | "limits"
  | "transport"
  | "accept"
  | "reject"
  | "enqueue"
  | "cancel"
  | "pause"
  | "retry"
  | "reconcile";

export class IPCError extends Error {
  readonly code: string;
  constructor(code: string) {
    super(code);
    this.name = "IPCError";
    this.code = code;
  }
}

type ObjectValue = Record<string, unknown>;
const token = /^[a-zA-Z0-9_-]{1,64}$/;
const hex = /^[a-f0-9]{32}$/;
const encoder = new TextEncoder();
const actions = new Set([
  "drive",
  "limits",
  "transport",
  "accept",
  "reject",
  "enqueue",
  "cancel",
  "pause",
  "retry",
  "reconcile",
]);

function check(value: unknown): asserts value {
  if (!value) throw new IPCError("protocol");
}
function object(v: unknown): ObjectValue {
  check(v !== null && typeof v === "object" && !Array.isArray(v));
  return v as ObjectValue;
}
function integer(v: unknown, max = Number.MAX_SAFE_INTEGER): number {
  check(typeof v === "number" && Number.isSafeInteger(v) && v >= 0 && v <= max);
  return v;
}
function label(v: unknown, empty = false): string {
  check(typeof v === "string" && ((empty && v === "") || token.test(v)));
  return v;
}
function job(v: unknown): Job {
  const x = object(v);
  const total = integer(x.Total);
  return Object.freeze({
    Handle: label(x.Handle),
    State: label(x.State),
    Code: label(x.Code, true),
    ...(x.Peer === undefined ? {} : { Peer: label(x.Peer) }),
    ...(x.Kind === undefined ? {} : { Kind: label(x.Kind) }),
    Total: total,
    Done: integer(x.Done, total),
    BytesPerSecond: integer(x.BytesPerSecond),
    Window: integer(x.Window),
    Retries: integer(x.Retries),
  });
}
function runtime(v: unknown): Runtime {
  const x = object(v);
  const workerCeiling = integer(x.workerCeiling, 32);
  const workers = integer(x.workers, workerCeiling);
  check(
    workers &&
      typeof x.drive === "boolean" &&
      typeof x.online === "boolean" &&
      typeof x.running === "boolean",
  );
  return Object.freeze({
    workers,
    workerCeiling,
    drive: x.drive,
    online: x.online,
    running: x.running,
    transport: label(x.transport, true),
    maxStreams: integer(x.maxStreams, 32),
    bytesPerSecond: integer(x.bytesPerSecond, 2 ** 40),
    configRevision: integer(x.configRevision),
  });
}

function view(revision: number, rows: Map<string, Job>, epoch?: string, state?: Runtime): View {
  const jobs = [...rows.values()].sort((a, b) =>
    a.Handle < b.Handle ? -1 : a.Handle > b.Handle ? 1 : 0,
  );
  return Object.freeze({ revision, jobs: Object.freeze(jobs), ...(epoch ? { epoch, state } : {}) });
}

function delta(previous: View, result: ObjectValue): View {
  check(
    result.epoch === previous.epoch &&
      Array.isArray(result.changes) &&
      result.changes.length > 0 &&
      result.changes.length <= 6,
  );
  const revision = integer(result.revision);
  check(revision === previous.revision + result.changes.length);
  const rows = new Map(previous.jobs.map((j) => [j.Handle, j]));
  let state = previous.state;
  for (const raw of result.changes) {
    const x = object(raw);
    check(["job", "remove", "state"].filter((k) => x[k] !== undefined).length === 1);
    if (x.job !== undefined) {
      const row = job(x.job);
      rows.set(row.Handle, row);
      check(rows.size <= 512);
    } else if (x.remove !== undefined) {
      rows.delete(label(x.remove));
    } else state = runtime(x.state);
  }
  return view(revision, rows, previous.epoch, state);
}

// Native failures are distinct from a valid daemon reply with code "timeout".
// Only a read interrupted in transit may reconnect automatically.
class Interrupted extends IPCError {}

async function request(t: Transport, args: ObjectValue, timeoutMs = 35000): Promise<ObjectValue> {
  const { status, line } = await t.call(JSON.stringify(args), timeoutMs);
  if (status === 2 || status === 4 || status === 5) throw new Interrupted("disconnected");
  if (status !== 0) throw new IPCError(status === 3 ? "auth" : status === 6 ? "busy" : "native");
  check(
    typeof line === "string" &&
      line.length <= 4096 &&
      encoder.encode(line).length <= 4096 &&
      line.endsWith("\n") &&
      !/[\r\n\0]/.test(line.slice(0, -1)),
  );
  let reply: unknown;
  try {
    reply = JSON.parse(line);
  } catch {
    throw new IPCError("protocol");
  }
  const r = object(reply);
  check(r.v === 1 && integer(r.id) > 0);
  const code = label(r.code);
  if (code !== "ok") throw new IPCError(code);
  return object(r.result);
}

interface Session {
  transport: Transport;
  methods: Set<string>;
  state: boolean;
  once: boolean;
}

async function snapshot(t: Transport, state: boolean, first?: ObjectValue): Promise<View> {
  const method = state ? "state.snapshot" : "jobs.snapshot";
  let p = first ?? (await request(t, { method }));
  const revision = integer(p.revision);
  const epoch = state ? label(p.epoch) : undefined;
  if (state) check(epoch && hex.test(epoch));
  const configuration = state ? runtime(p.state) : undefined;
  const rows = new Map<string, Job>();
  for (;;) {
    check(p.revision === revision && (!state || p.epoch === epoch));
    check(Array.isArray(p.items) && p.items.length <= (state ? 6 : 8));
    for (const raw of p.items) {
      const x = job(raw);
      check(!rows.has(x.Handle) && rows.size < 512);
      rows.set(x.Handle, x);
    }
    if (p.next === undefined) return view(revision, rows, epoch, configuration);
    check(p.items.length && integer(p.next, 511) === rows.size);
    p = await request(t, { method, epoch, revision, offset: rows.size });
  }
}

// One instance per profile, server and authenticated principal. Discard it
// on role, key or profile change. It keeps only one committed view in RAM.
export class TailShareClient {
  #open: Open;
  #stop = new AbortController();
  #transport?: Transport;
  #session?: Session;
  #last?: View;
  #reading = false;

  constructor(open: Open) {
    this.#open = open;
  }

  async #disconnect(): Promise<void> {
    const transport = this.#transport;
    this.#transport = undefined;
    this.#session = undefined;
    await transport?.close();
  }

  async close(): Promise<void> {
    this.#stop.abort();
    this.#last = undefined;
    await this.#disconnect();
  }

  async #connect(): Promise<View | undefined> {
    const transport = await this.#open(this.#stop.signal);
    if (this.#stop.signal.aborted) {
      await transport.close();
      throw new IPCError("closed");
    }
    this.#transport = transport;
    const first = await request(transport, { method: "jobs.snapshot" });
    let methods = new Set<string>();
    let once = false;
    // v1 daemons close the connection on any unknown method.
    if (first.sessionInfo === true) {
      const info = await request(transport, { method: "session.info" });
      check(
        info.version === 1 &&
          Array.isArray(info.methods) &&
          info.methods.every((m) => typeof m === "string"),
      );
      if (info.role === "control") {
        methods = new Set(info.methods);
        once = info.idempotentEnqueue === true;
      }
    }
    const state = methods.has("state.snapshot") && methods.has("state.watch");
    if (this.#stop.signal.aborted) throw new IPCError("closed");
    this.#session = { transport, methods, state, once };
    if (state && this.#last?.epoch) return undefined;
    return snapshot(transport, state, state ? undefined : first);
  }

  async #read(): Promise<View> {
    if (!this.#session) {
      const initial = await this.#connect();
      if (initial) return initial;
    }
    const session = this.#session;
    const cursor = this.#last;
    if (!session || !cursor) throw new IPCError("closed");
    const { state, transport } = session;
    for (;;) {
      if (this.#stop.signal.aborted) throw new IPCError("closed");
      try {
        const batch = await request(transport, {
          method: state ? "state.watch" : "jobs.watch",
          epoch: cursor.epoch,
          revision: cursor.revision,
        });
        if (state) return delta(cursor, batch);
        integer(batch.revision);
      } catch (e) {
        if (!(e instanceof IPCError)) throw e;
        if (e.code === "timeout") continue;
        if (e.code !== "expired") throw e;
      }
      return snapshot(transport, state);
    }
  }

  // First call loads a snapshot. Later calls wait for a change and return
  // a complete immutable view. Exactly one read can be pending.
  async next(): Promise<View> {
    if (this.#stop.signal.aborted) throw new IPCError("closed");
    if (this.#reading) throw new IPCError("busy");
    this.#reading = true;
    try {
      for (let attempt = 0; ; attempt++) {
        try {
          const result = await this.#read();
          if (this.#stop.signal.aborted) throw new IPCError("closed");
          this.#last = result;
          return result;
        } catch (e) {
          await this.#disconnect();
          if (this.#stop.signal.aborted) throw new IPCError("closed");
          if (e instanceof Interrupted && attempt === 0) continue;
          if (!(e instanceof Interrupted)) this.#last = undefined;
          throw e;
        }
      }
    } finally {
      this.#reading = false;
    }
  }

  // This executes once. An ambiguous timeout needs reconciliation in the host.
  async action(
    verb: Action,
    peer: string,
    handle: string,
    operation?: string,
  ): Promise<Readonly<{ handle?: string; count?: number }>> {
    const s = this.#session;
    const method = "host." + verb;
    if (!s || !this.#last || !actions.has(verb) || !s.methods.has(method))
      throw new IPCError("rejected");
    label(peer);
    label(handle);
    if (operation !== undefined) check(verb === "enqueue" && s.once && hex.test(operation));
    const result = await request(s.transport, { method, peer, handle, operation }, 86400000);
    return Object.freeze({
      ...(result.handle === undefined ? {} : { handle: label(result.handle) }),
      ...(result.count === undefined ? {} : { count: integer(result.count) }),
    });
  }
}
