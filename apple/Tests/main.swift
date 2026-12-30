// SPDX-License-Identifier: BSD-3-Clause
import Foundation

func file(_ name: String) -> Entry { Entry(id: "same", name: name, size: 12, dir: false) }
let tree = try Tree([file("dir/a"), file("dir/b"), Entry(id: "", name: "dir", size: 0, dir: true)])
precondition(tree.nodes.count == 3 && tree.nodes["ts-2"]?.parent == "ts-0")
for rows in [[file("../x")], [file("a"),file("a/x")], [file("x"),file("X")],
             [file("é/a"),file("e\u{301}/b")], [file("/x")], [file("a/b"),file("a")]] {
    precondition((try? Tree(rows)) == nil)
}
let untrusted = Connection(peer: "peer", address: "127.0.0.1", pin: "", identity: "/missing",
                           approved: true, limit: 32, expires: 4102444800)
precondition((try? Bridge.preview(untrusted, progress: Progress(totalUnitCount: 1))) == nil)
print("Tree and C bridge checks passed")
