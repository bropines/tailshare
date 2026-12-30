<!-- SPDX-License-Identifier: BSD-3-Clause -->
# TailShare Drive for Files and Finder

Optional SDK adapter for an existing signed host. One user-approved, immutable Drive catalog per [replicated File Provider domain](https://developer.apple.com/documentation/fileprovider/nsfileproviderreplicatedextension). Target iOS/iPadOS 16+ or macOS 12+, Swift 5 language mode with a recent Xcode. The Go client uses the installed Tailscale route and the TailShare SDK directly. No listener, extra VPN, Taildrop, discovery, or public endpoint.

## Build and embed

1. Build a static archive per target architecture from the repository root. Example for physical iOS arm64 and native macOS respectively.

   ```sh
   mkdir -p dist/apple
   SDK=$(xcrun --sdk iphoneos --show-sdk-path)
   FLAGS="-isysroot $SDK -arch arm64 -miphoneos-version-min=16.0"
   GOOS=ios GOARCH=arm64 CGO_ENABLED=1 CC="$(xcrun --sdk iphoneos --find clang)" \
     CGO_CFLAGS="$FLAGS" CGO_LDFLAGS="$FLAGS" \
     go build -buildmode=c-archive -o dist/apple/drive-ios.a ./apple/bridge
   CGO_ENABLED=1 go build -buildmode=c-archive -o dist/apple/drive-mac.a ./apple/bridge
   ```

   Use the simulator SDK and simulator target triple for simulator slices. Link only one Go runtime per executable. Hosts already embedding Go should merge the bridge exports into their existing archive.
2. Add a replicated File Provider extension in Xcode. Use the template's domain support and enumerator settings, principal class `$(PRODUCT_MODULE_NAME).TailShareProvider`. Embed and sign the extension. Grant both targets the same private App Group. Set the extension Info.plist string `TailShareAppGroup` to that identifier. Enable outgoing network connections in both macOS sandboxes.
3. Link the matching archive, Security, CoreFoundation and FileProvider in both targets. Import `apple/Bridge.h` from each Objective-C bridging header. Include `Sources/Drive.swift` in both targets, `Sources/Host.swift` in the app and `Sources/Provider.swift` in the extension. Link UniformTypeIdentifiers in the extension. Do not include generated cgo headers alongside Bridge.h.

## Host contract

Use a dedicated TailShare identity PEM created by the SDK in the private App Group. Protect it with mode 0600, iOS complete protection and backup exclusion. The publisher must pin this identity and explicitly authorize the reader via `PublishDrive`. Resolve the chosen stable peer to its current numeric Tailscale address using trusted host state. Check the lowercase certificate SHA-256 pin out of band. Never derive the pin, identity path or approval from discovery or from a received link.

After permission to contact this peer, preview on a worker thread. Supply a positive byte limit per file and a short Unix expiry no later than the approved access window.

```swift
let connection = Connection(peer: peerID, address: tailIP, pin: verifiedPin,
    identity: privatePEM.path, approved: true, limit: 1 << 30,
    expires: Int64(Date().timeIntervalSince1970) + 900)
let grant = try Bridge.preview(connection, progress: Progress(totalUnitCount: 1))
```

Show the peer, paths, sizes and expiry. Explain that Files or Finder can read and retain any listed file automatically. Only on confirmation call `try await DriveHost.mount(grant, group: groupID, displayName: label)` and track the returned domain. On expiry, sign-out, profile change, unpairing or removal call `try await DriveHost.unmount(domain, group: groupID)`. Reconcile domains on app launch. Always create a new domain for a new snapshot. Never replace a live grant. Local metadata comes from that private snapshot. Each download rechecks the exact catalog entry over pinned mTLS, verifies chunk digests and final SHA-256 via SDK Fetch, and checks the grant again before handing a unique staged file to the OS. An explicit unmount removes the grant first. An in-flight transfer can continue until cancellation or deadline. OS materialized copies and exports can outlive revocation.

This version downloads whole files on demand, one at a time per provider instance, with a 30-minute request ceiling. It has no writes, range hydration, background refresh or remote wipe. Network, pin and stale-source failures appear as unavailable content.

## Verification

Run `apple/test.sh` with Go, cgo and swiftc. It tests local mTLS, pin rejection, stale data cleanup, revocation, Swift catalog validation and C linkage. Linux parses the Apple sources. On macOS the script also type-checks against the installed SDK. Before shipping, build and sign both targets in Xcode, register a test domain, inspect nested folders and identical files at separate paths, compare a downloaded digest, try a rename, cancel a fetch, revoke the publication and confirm that a fresh download fails. Remove the test domain.
