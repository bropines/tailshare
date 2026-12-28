# Install TailShare

**English** · [Русский](install.ru.md)

[Download the latest release](https://github.com/bropines/tailshare/releases/latest). The commands below run the release scripts as your desktop user. You can download and inspect the scripts first. The templates in this repository lack the final version URLs and checksums.

## Windows 10 and 11

The x64 installer and executables are unsigned. SmartScreen may show a warning. Windows on ARM needs x64 emulation.

### Portable ZIP

[Download TailShare Portable x64](https://github.com/bropines/tailshare/releases/latest/download/TailShare-Portable-x64.zip). Extract the complete ZIP into a private, writable local folder and open `tailshare.exe`. The launcher starts `tailshare-ui.exe`. You can also use `.\tailshare.exe --help` in PowerShell.

Keep `TailShare.portable` beside both EXEs. From 0.3.2, keys, pairings, inbox, settings, language and appearance live in the adjacent `Data` folder. Keep it private. Exit from the tray before extracting the next ZIP and preserve `Data`. The shared v0.3.1 profile stays in Windows. Pair your devices again in portable mode.

### Installer

Run `TailShare-Setup-x64.exe` or paste this command into PowerShell.

```powershell
& ([scriptblock]::Create((New-Object Net.WebClient).DownloadString('https://github.com/bropines/tailshare/releases/latest/download/install.ps1')))
```

The installer puts the app in `%LOCALAPPDATA%\Programs\TailShare` and adds a Start menu shortcut. Explorer actions and the desktop shortcut are optional. [Windows Share Target](../windows/share/README.md) installs separately.

PowerShell runs setup silently. Enable **Settings → Start in the tray when I sign in to Windows** in the installed app for optional startup. No administrator access is required. Setup verifies both EXEs before upgrading the original v0.3.1 ZIP. A fresh install uses the adjacent `TailShare Desktop` folder if another copy occupies the default path.

Repeating the one-line command checks both executables, the icon and the legal archive. If they match the release, it exits successfully even while TailShare is running. For an upgrade, finish transfers and choose **Exit** in the tray. PowerShell waits and continues automatically. Use `-Silent` to fail immediately if the client is running, or `-Interactive` to reopen Setup. Remove the installed version under **Settings → Apps → Installed apps**. Your profile, keys and inbox remain.

## Linux and macOS

Run as your desktop user without sudo.

```sh
curl -fsSL --proto '=https' --proto-redir '=https' https://github.com/bropines/tailshare/releases/latest/download/install.sh | sh
```

**Linux x86‑64** requires Python 3, PyGObject, GTK 4.10+ and libadwaita 1.5+. Install [GNOME dependencies](../linux/README.md) with your distribution's package manager. TailShare installs in `~/.local/opt/tailshare` with a CLI link in `~/.local/bin`, an application icon and a Nautilus action. File associations stay unchanged.

If you installed GNOME integration from a different folder, run `/usr/bin/python3 file_manager.py uninstall` in that folder first. Otherwise, setup preserves the existing launchers and rolls back. Updates in the same folder work in place.

**macOS 13+** supports Apple Silicon and Intel. The app installs in `~/Applications/TailShare.app`. Run the CLI from `~/Applications/TailShare.app/Contents/Helpers/tailshare`. The app has an ad hoc signature and lacks Developer ID signing and Apple notarization. Gatekeeper may block it. Keep Gatekeeper enabled.

Close the app and repeat the installation command to update. To remove it, run `sh install.sh uninstall` with a downloaded release script. The installer replaces the entire program directory, so keep personal files outside it. Your profile and inbox remain after removal.

## Verify downloads

Compare the SHA‑256 of your download with `SHA256SUMS.install`. The unsigned manifest helps detect incomplete or corrupted downloads. It cannot authenticate the publisher.

From a folder containing the release scripts and packages, use `& .\install.ps1 -SourceDir . -VerifyOnly` in PowerShell or `sh install.sh verify .` on Linux and macOS. To install locally, use `& .\install.ps1 -SourceDir .` (add `-Interactive` for the wizard) or `sh install.sh install .`.

The installers do not request Tailscale credentials, pair devices or change your MTU or firewall.

## Interface language

TailShare follows the system language by default. Russian locales use Russian, all other locales use English.

| Client | Where to switch |
| --- | --- |
| Windows | [Settings → Language](screens/windows-settings-en.png) |
| GNOME | Network → Language. Reopen the app to apply your choice. |
| macOS | Transfer → Language |
| Browser | Language in the page header. The choice is stored for the current browser origin. A new local port starts with the browser language. |

The browser only stores the language preference. The access token stays in memory. Keep the original URL private and use it to reopen the session.
