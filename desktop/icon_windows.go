package main

// Explorer, Send To and the recipient submenu all use the first icon of
// tailshare.exe. Keep the generated resources in source control so offline
// builds need no Windows SDK or resource compiler. After changing the ICO,
// run "go generate icon_windows.go" from desktop.
//go:generate go run github.com/akavel/rsrc@v0.10.2 -arch amd64 -ico ../installer/TailShare.ico -o icon_windows_amd64.syso
//go:generate go run github.com/akavel/rsrc@v0.10.2 -arch arm64 -ico ../installer/TailShare.ico -o icon_windows_arm64.syso
