"""Generate typed embedded request methods. Run with --check to detect drift."""
from pathlib import Path
import argparse
import re

BASE = Path(__file__).resolve().parent

# Only these methods have pre-existing special return values in Python, Rust and C#.
LEGACY = """
status
poll timeout_ms
send_text peer text
send_link peer text
send_file peer path
accept id
reject id
cancel id
discard id
"""

OPERATIONS = """
capabilities
network_status
network_peers offset
network_login hostname control_url allow_custom_control
activity
storage
resources
resource_update preset
resource_thermal name
resource_pressure name allow
resource_trim
peer_capabilities peer
doctor peer samples
probe peer
check_delivery peer id
partials offset
partial_clear
partial_discard id
outbox_list offset
outbox_next
outbox_enqueue peer path name priority due
outbox_pause id
outbox_remove id
outbox_reconcile id
outbox_run id
outbox_retry id due
batch_items id offset
accept_selection id indices
accept_basis id path
send_batch peer items selectable
send_bundle peer items parts
send_wifi peer text
send_stream peer path name mime
stream_read id
send_snapshot peer path name mime version
send_prehashed peer path name mime
routes peer
route_update peer name available metered
extension_list
extension_revoke
extension_pending
extension_reply id text allow
extension_publish name text
extension_call name text allow
drive_catalog peer offset
drive_cas_stats peer
drive_cas_verify peer
drive_cas_clear peer
drive_cas_prime peer path
drive_cas_export peer id path
drive_cas_fetch peer id
drive_cas_read peer id offset length
drive_read peer id offset length offline
drive_fetch peer id
drive_repair peer id path
drive_set_limit quota
drive_purge_revoked peer
drive_publish peer path ttl_seconds times
drive_stop
drive_grant peer share path quota ttl_seconds resume
drive_revoke
drive_write peer share name path previous resume
drive_discard peer share name path previous
drive_pin peer id name
drive_pins peer offset
drive_clear peer
drive_usage
drive_prompt id offset
drive_decide id allow
sync_run id
sync_pause id
sync_resume id
sync_retry id
sync_arm id
sync_backups id offset
sync_delete id name
sync_status
sync_partials id offset
sync_clear id
"""

# String, integer, flag, selection, files, metadata.
TYPES = {
    "python": ("str", "int", "bool", "list[int]", "list[Item]", "list[Part]"),
    "rust": ("&str", "i64", "bool", "&[u32]", "&[Item]", "&[Part]"),
    "dotnet": ("string", "long", "bool", "int[]", "Item[]", "Part[]"),
    "kotlin": ("String", "Long", "Boolean", "List<Int>", "List<Item>", "List<Part>"),
    "swift": ("String", "Int64", "Bool", "[Int]", "[Item]", "[Part]"),
    "typescript": ("string", "number", "boolean", "readonly number[]",
                   "readonly Item[]", "readonly Part[]"),
    "cpp": ("std::string_view", "std::int64_t", "bool", "const std::vector<int>&",
            "const std::vector<Item>&", "const std::vector<Part>&"),
}

FILES = {
    "python": "python/tailshare_engine.py", "rust": "rust/src/lib.rs",
    "dotnet": "dotnet/Engine.cs", "kotlin": "kotlin/TailShare.kt",
    "swift": "swift/TailShare.swift", "cpp": "cpp/tailshare.hpp",
    "typescript": "typescript/engine.ts",
}


def type_index(arg):
    if arg in "offset length ttl_seconds quota priority due samples timeout_ms".split():
        return 1
    if arg in "allow selectable available metered offline resume times allow_custom_control".split():
        return 2
    return {"indices": 3, "items": 4, "parts": 5}.get(arg, 0)


def camel(name):
    head, *rest = name.split("_")
    return head + "".join(word.title() for word in rest)


# These commands use the Drive data context. Publications and grants use a
# separate TTL. Consent and stop operations bypass the data gate entirely.
UNTIMED = {"drive_grant", "drive_publish", "drive_revoke", "drive_stop",
           "drive_prompt", "drive_decide"}


def variants(lang, op, args):
    yield method(lang, op, args)
    if op.startswith("drive_") and op not in UNTIMED:
        timed = args + ["timeout_ms"]
        yield method(lang, op, timed, "_with_timeout")
        # C++ and Kotlin already return the full wire reply for every code.
        if op == "drive_write" and lang not in ("cpp", "kotlin"):
            yield method(lang, op, timed, "_raw")


def method(lang, op, args, suffix_name=""):
    kind = {"send_text": "text", "send_link": "link", "send_file": "file"}.get(op)
    fields = {"op": '"send"' if kind else f'"{op}"'}
    if kind:
        fields["kind"] = f'"{kind}"'
    name = op + suffix_name
    if lang not in ("cpp", "python", "rust"):
        name = camel(name)
    call = "call"
    if suffix_name == "_raw":
        call = "call_raw" if lang in ("python", "rust") else "callRaw"
    declarations = []
    for arg in args:
        typ = TYPES[lang][type_index(arg)]
        local = arg if lang in ("cpp", "python", "rust") else camel(arg)
        declarations.append(f"{typ} {local}" if lang in ("cpp", "dotnet")
                            else f"{local}: {typ}")
        expr = local
        if arg in ("items", "parts"):
            if lang == "rust":
                expr += ".iter().map(|row| row.json()).collect::<Vec<_>>()"
            if lang == "swift":
                expr += ".map { $0.json }"
        fields[arg] = expr
    params = ", ".join(declarations)
    suffix = f", {params}" if params else ""
    if lang == "python":
        kwargs = "".join(f", {key}={value}" for key, value in fields.items() if key != "op")
        return f'    def {name}(self{suffix}) -> dict:\n        return self.{call}({fields["op"]}{kwargs})\n'
    if lang == "rust":
        data = ", ".join(f'"{key}": {value}' for key, value in fields.items())
        return (f"    pub fn {name}(&self{suffix}) -> Result<Value> {{\n"
                f"        self.{call}(&json!({{{data}}}))\n    }}")
    if lang == "dotnet":
        name = name[0].upper() + name[1:]
        data = ", ".join(k if v == k else f"{k} = {v}" for k, v in fields.items())
        return f"    public JsonElement {name}({params}) =>\n        {call[0].upper() + call[1:]}(new {{ {data} }});"
    if lang == "typescript":
        data = ", ".join(k if v == k else f"{k}: {v}" for k, v in fields.items())
        return f"    {name}({params}): Reply {{\n        return this.{call}({{ {data} }});\n    }}"
    if lang == "swift":
        data = ", ".join(f'"{key}": {value}' for key, value in fields.items())
        return (f"    public func {name}({params}) throws -> [String: Any] {{\n"
                f"        try {call}([{data}])\n    }}")
    if lang == "kotlin":
        data = ", ".join(f'"{key}" to {value}' for key, value in fields.items())
        return f"    fun {name}({params}): String =\n        request({data})"
    if lang == "cpp":
        data = ", ".join(f'{{"{key}", json({value})}}' for key, value in fields.items())
        return (f"    std::string {name}({params}) const {{\n"
                f"        return call(object({{{data}}}));\n    }}")
    raise AssertionError(lang)


def check_dispatch():
    # A generated method must use a real opcode. Also fail on additions to
    # the C dispatch table that lack any generated language method.
    expected = {line.split()[0] for line in (LEGACY + OPERATIONS).splitlines() if line}
    expected -= {"send_text", "send_link", "send_file"}
    expected.add("send")
    source = "\n".join((BASE / file).read_text() for file in (
        "commands.go", "controls.go", "drive.go", "sync.go", "extensions.go", "queue.go",
    ))
    cases = re.findall(r'(?m)^\s*case ("[a-z_]+"(?:, "[a-z_]+")*):', source)
    implemented = set(re.findall(r'"([a-z_]+)"', " ".join(cases)))
    implemented.update(re.findall(r'(?:\.Op|\bop) == "([a-z_]+)"', source))
    # The same files also switch on transfer kinds. Restrict additional
    # command discovery to known operation namespaces.
    missing = expected - implemented
    extra = {op for op in implemented - expected if "_" in op}
    if missing or extra:
        raise SystemExit(f"Review dispatch: missing={sorted(missing)}, extra={sorted(extra)}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", action="store_true")
    args = parser.parse_args()
    if args.check:
        check_dispatch()
    drift = []
    for lang, file in FILES.items():
        marker = "    " + ("# " if lang == "python" else "// ")
        start = marker + "BEGIN generated by generate.py\n"
        stop = marker + "END generated by generate.py"
        path = BASE / file
        src = path.read_text()
        front, tail = src.split(start)
        _, back = tail.split(stop)
        operations = OPERATIONS
        if lang not in ("python", "rust", "dotnet"):
            operations = LEGACY + OPERATIONS
        methods = [m for line in operations.splitlines() if line
                   for m in variants(lang, *split_op(line))]
        new = front + start + "\n".join(methods) + "\n" + stop + back
        if src != new:
            if args.check:
                drift.append(file)
            else:
                path.write_text(new)
    if drift:
        raise SystemExit("Stale generated bindings: " + ", ".join(drift))


def split_op(line):
    op, *args = line.split()
    return op, args


if __name__ == "__main__":
    main()
