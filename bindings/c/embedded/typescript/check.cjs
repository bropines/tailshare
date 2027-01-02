"use strict";
const { join } = require("node:path");
const assert = require("node:assert/strict");
const dir = process.argv[2];
const { Engine } = require(join(dir, "engine.js"));
const digest = "bc".repeat(32);
const mock = new Engine({ open() { return {
    call(text) {
        const input = JSON.parse(text);
        assert.equal(input.op, "drive_write");
        assert.equal(input.timeout_ms, 5000);
        return JSON.stringify({ code: "uncertain", data: { sha256: digest } });
    },
}; } }, {});
const writeArgs = ["other", "Docs", "notes", "/fake", "", true, 5000];
assert.equal(mock.driveWriteRaw(...writeArgs).data.sha256, digest);
assert.throws(() => mock.driveWriteWithTimeout(...writeArgs),
              e => e.message === "uncertain" && e.sha256 === digest);

const native = require(join(dir, "native.node"));
const local = { profile: join(dir, "node-tx") };
const bootstrap = new Engine(native, local);
const pin = bootstrap.status().pin;
bootstrap.close();
assert.throws(() => bootstrap.status(), /closed/);
assert.throws(() => bootstrap.sendText("absent", "\uD800"), TypeError);
assert.throws(() => bootstrap.call({ op: "status", n: 1e17 }), RangeError);

const rx = new Engine(native, {
    profile: join(dir, "node-rx"),
    listen: "127.0.0.1:0",
    peers: [{ id: "alice", pin, address: "127.0.0.1:0" }],
});
try {
    const remote = rx.status();
    const tx = new Engine(native, {
        ...local,
        peers: [{ id: "bob", pin: remote.pin, address: remote.address }],
    });
    try {
        assert.equal(tx.capabilities().data.features, 2);
        assert.throws(() => tx.networkPeers(0), /rejected/);
        tx.resourceUpdate("eco");
        assert.throws(() => tx.driveCatalog("bob", 0), /rejected/);
        assert.throws(() => tx.syncStatus(), /rejected/);
        const text = 'hello 🌏\n"добрый день"';
        const job = tx.sendText("bob", text);
        const offer = rx.poll(5000).event;
        assert.equal(offer.type, "offer");
        assert.equal(offer.peer, "alice");
        rx.accept(offer.id);
        assert.equal(rx.poll(5000).event.type, "accepted");
        assert.equal(rx.poll(5000).event.text, text);
        assert.equal(tx.poll(5000).event.id, job.id);
    } finally { tx.close(); }
} finally { rx.close(); }
console.log("TypeScript embedded PASS");

async function review() {
    const engine = new Engine(native, {
        profile: join(dir, "node-ext"),
        host_extensions: [{
            name: "host.inspect", permission: "view.read",
            kind: "provider", description: "Inspect local view",
        }],
    });
    try {
        const reply = engine.callAsync({
            op: "extension_call", name: "host.inspect", text: "{}", allow: true,
        });
        // Only this known local test callback is approved.
        const end = Date.now() + 5000;
        for (;;) {
            const item = engine.callRaw({ op: "extension_pending" });
            if (item.code === "ok") {
                assert.equal(item.data.name, "host.inspect");
                engine.extensionReply(item.id, '{"sample":"ok"}', true);
                assert.equal((await reply).data.sample, "ok");
                break;
            }
            assert.equal(item.code, "pending");
            assert(Date.now() < end);
            await new Promise(resolve => setTimeout(resolve, 10));
        }
        const blocked = engine.callRawAsync({ op: "poll", timeout_ms: 60000 });
        engine.close();
        const code = await blocked.then(r => r.code, e => e.message);
        assert.equal(code, "closed");
    } finally { engine.close(); }
    console.log("TypeScript async host review and close PASS");
}

review().catch(error => { console.error(error); process.exitCode = 1; });
