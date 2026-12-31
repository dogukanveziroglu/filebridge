@MISSING@

| System | How |
|---|---|
| Debian, Ubuntu | `sudo apt install ./filebridge-@VERSION@-linux-amd64.deb` (or `arm64`) |
| Fedora | `sudo dnf install ./filebridge-@VERSION@-linux-amd64.rpm` (or `arm64`) |
| openSUSE | `sudo zypper install --allow-unsigned-rpm ./filebridge-@VERSION@-linux-amd64.rpm` (or `arm64`) |
| macOS | `filebridge.rb` for Homebrew, or the archive for `darwin` |
| Windows | `scoop install filebridge.json`, or the ZIP for `windows` |
| other Linux | the archive for `linux`: put `bin` and `share` into `~/.local` |

`filebridge ui --start` starts it. `sha256sum -c --ignore-missing SHA256SUMS` checks what you have downloaded.
