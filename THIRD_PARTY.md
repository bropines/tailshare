# Third-party notices

[Project licenses](LICENSING.md) · [Attribution](NOTICE) · [Release procedure](docs/release.md)

The SDK root package, LAN adapter and examples use the Go standard library. The host chooses its own network integration. Applications compiled with Go also ship parts of the Go runtime. Include the Go toolchain's applicable copyright and license files. Check the exact toolchain used for each binary.

The REUSE entry for the notices ZIP covers only TailShare’s own compilation and index. Individual documents retain their authors’ terms.

## Desktop build inventory
The optional QUIC adapter in `transport/quic` is part of the AGPL desktop code. It uses quic-go v0.64.0 (MIT). The root SDK has no dependency on this module.

- [Go modules](docs/dependencies/go-modules.txt) lists external modules in the default Linux amd64, macOS amd64/arm64 and Windows amd64 Go application dependency graph. See [go.mod](desktop/go.mod) and [go.sum](desktop/go.sum). The local SDK uses BSD-3-Clause.
- [Windows Rust crates](docs/dependencies/rust-windows.txt) records package versions and declared license expressions for the locked MinGW build, including build tools. Keep [Cargo.lock](rust-ui/Cargo.lock) with the source. Check the licenses selected for dual-licensed crates and retain all required notices for combined expressions.
- The [notices archive](third_party/THIRD-PARTY-NOTICES.zip) includes the Windows notification dependencies. Its Rust list covers the normal graph. The additional build dependencies in this snapshot are `autocfg`, `cfg_aliases`, `gl_generator`, `khronos_api`, `version_check` and `xml-rs`. Review generator outputs and any redistributed build dependencies for their own notices. Use the actual source for each new version.
- Retain the egui family notices and the licenses for fonts bundled by epaint, including OFL, Ubuntu Font Licence and the icon/font notices. Preserve Unicode data notices. The Windows UI also reads system fonts locally. Do not copy Windows fonts into release archives.
- Glossa's Windows design informed the palette and window behaviour. See its [MIT notice](third_party/Glossa.txt) and [source](https://github.com/bropines/glossa). TailShare's own Windows client uses the project application license.
- Tailscale, GTK, libadwaita, platform frameworks, PowerShell and packaging tools have independent terms. Review what ships, including installer engines, bundled native libraries, icons, extensions and static runtime objects. A dependency graph alone cannot establish what a binary embeds.

## Refreshing an inventory

From a clean checkout with Go, Cargo, the Windows GNU target and dependencies available, run `python3 installer/check_licenses.py`. Use `--write` to refresh both inventories, inspect the diff and review changed terms. Pass `--archive path/to/THIRD-PARTY-NOTICES.zip` to check the release notice index and file coverage. These checks do not determine license compatibility or verify that each notice is sufficient.

For each release include the full applicable texts, copyright lines, required NOTICE files, font and generated-data notices, and third-party modifications. Keep corresponding dependency source available with the release where required. Preserve the archive when redistributing a client. A release manifest records checksums, not permission to use a component.

The separate Linux tools have independent Go modules. See [FUSE notices](fuse/NOTICE) and [relay notices](relay/NOTICE). The desktop application links the local AGPL relay client package and includes its external dependencies in the Go inventory and notices archive. The SDK remains independent of both tools.

## Local IPC

Desktop builds use Microsoft go-winio v0.6.2 on Windows and select golang.org/x/sys v0.51.0 across the desktop module. Both are included in the notices archive. The standalone [local adapter](transport/local) uses Microsoft go-winio v0.6.2 and golang.org/x/sys v0.32.0. Their [notices](transport/local/NOTICE) also apply to builds of the [C IPC client](bindings/c) and [MCP stdio adapter](cmd/tailshare-mcp) that link this adapter. Neither dependency is required to import the root SDK.

## Optional Full SDK and standalone tsnet CLI

Use the [Full packaging instructions](transport/tsnet/README.md#full-release-archive).
The Full archive has its own `notices/go/modules.txt` derived from both Go binaries,
with module license texts under `notices/go/<module>@<version>/`. This includes
`tailscale.com`. Keep that directory with the Full binaries when redistributing them.
