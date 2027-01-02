# TailShare licensing

**English** · [Русский](LICENSING.ru.md) · [License grant](LICENSE) · [Notices](NOTICE)

Select the row for the files you use. Each component has one applicable project license. Third-party terms are preserved separately.

| What you use | Terms | What to include |
| --- | --- | --- |
| Go module root package, `internal/`, `acl/`, `lan/`, `apple/`, `examples/`, `go.mod` and `SDK.md` | [BSD-3-Clause](LICENSES/BSD-3-Clause.txt) | Complete BSD text, including copyright, conditions and disclaimer |
| Daemon library (`daemon/`), IPC (`ipc/`, `transport/local/`), LocalSend (`transport/localsend/`), Multipath (`transport/routes/`), tsnet (`transport/tsnet/`), C IPC and embedded engine ABIs and bindings (`bindings/c/`) | [BSD-3-Clause](LICENSES/BSD-3-Clause.txt) | Complete BSD text and [local transport notices](transport/local/NOTICE) for linked dependencies |
| Extensions API (`extensions/`), agent integration (`agent/`), MCP server (`mcp/`) and stdio adapter (`cmd/tailshare-mcp/`) | [BSD-3-Clause](LICENSES/BSD-3-Clause.txt) | Complete BSD text and [local transport notices](transport/local/NOTICE) for linked dependencies |
| QUIC adapter (`transport/quic/`), desktop CLI, web app, GNOME, macOS, Windows, shell extensions, installers and other original project files outside the SDK | [AGPL-3.0-only](LICENSES/AGPL-3.0-only.txt) | Applicable notices, license and Corresponding Source when distributing binaries |
| Third-party code and assets | [Component terms](THIRD_PARTY.md) | Applicable license texts, notices, attribution and any additional required material |

## Embedding the SDK

The [grant](LICENSE) covers the SDK already shipped in these versions. The tags remain unchanged. Preserve this grant alongside the BSD text in your build records because those archives predate the license files.

| Version | SDK source revision |
| --- | --- |
| v0.3.0 | [f0e7099993579f9ddd610fb47fbc622c13411543](https://github.com/bropines/tailshare/tree/f0e7099993579f9ddd610fb47fbc622c13411543) |
| v0.3.1 | [e6a22d5e1861c90081b918bea2daf3dcd9937068](https://github.com/bropines/tailshare/tree/e6a22d5e1861c90081b918bea2daf3dcd9937068) |
| v0.3.2 | [030cdeaa07e9709008b2a45a18aaf19db660ca64](https://github.com/bropines/tailshare/tree/030cdeaa07e9709008b2a45a18aaf19db660ca64) |

An independent application may embed and modify the BSD SDK, including in commercial software, without adopting the client license. Retain the full BSD notice in source redistributions and reproduce it in binary documentation or other accompanying materials. Do not imply endorsement. The Go runtime has its own license.

For **TailSocks and F-Droid**, pin the SDK revision, include the unabridged [BSD text](LICENSES/BSD-3-Clause.txt) in offline APK notices and preserve it in source packages. Record the component as `github.com/bropines/tailshare` with its exact version and SPDX identifier `BSD-3-Clause`. Check the APK contains the text after resource shrinking. The host's metadata and eligibility depend on its complete dependency set and build. Import only the SDK for this arrangement. The nested `desktop` module, including its web assets, is a separate application.

## Shipping the applications

Use the [AGPL version 3 text](LICENSES/AGPL-3.0-only.txt). Preserve copyright and warranty notices. Mark changes with their dates. Retain appropriate legal notices in interactive interfaces where required. When distributing the covered work, follow sections 4–6 for the applicable format and section 10 for downstream rights.

For downloads, put a conspicuous, no-extra-charge link to the **exact Corresponding Source** beside each binary. Include build and installation scripts, interface definitions, changes, relevant dependencies and any required Installation Information. Check a fresh build from the published source. A default branch link cannot identify a past binary. Retain the SDK license and [third-party notices](THIRD_PARTY.md) in the distribution.

If a modified program supports remote interaction over a network, prominently offer those users a free network download of that version's Corresponding Source under section 13. A fork must serve or link its own matching source. Preserve the local web UI's access controls. Never publish user profiles, credentials or signing keys with source.

This guide summarizes [BSD-3-Clause](https://opensource.org/license/bsd-3-clause) and [AGPL-3.0](https://opensource.org/license/agpl-3.0). The [grant](LICENSE) and license texts govern. Earlier application binaries are outside the express historical SDK permission.
