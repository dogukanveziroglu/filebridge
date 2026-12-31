# For Homebrew. scripts/release.sh fills in the words between the @ signs.
class Filebridge < Formula
  desc "Client for remote storage, with screens in the browser and a command-line"
  homepage "@PAGE@"
  version "@VERSION@"
  license @LICENCE_FOR_RUBY@

  on_macos do
    on_arm do
      url "@FILES@/filebridge-@VERSION@-darwin-arm64.tar.gz"
      sha256 "@SUM_darwin_arm64@"
    end
    on_intel do
      url "@FILES@/filebridge-@VERSION@-darwin-amd64.tar.gz"
      sha256 "@SUM_darwin_amd64@"
    end
  end
  on_linux do
    on_arm do
      url "@FILES@/filebridge-@VERSION@-linux-arm64.tar.gz"
      sha256 "@SUM_linux_arm64@"
    end
    on_intel do
      url "@FILES@/filebridge-@VERSION@-linux-amd64.tar.gz"
      sha256 "@SUM_linux_amd64@"
    end
  end

  def install
    bin.install "bin/filebridge"
    share.install Dir["share/*"]
    doc.install "LICENCES.txt"
  end

  def caveats
    <<~TEXT
      Start filebridge, and open its screens in the browser:
        filebridge ui --start

      After an update, an engine that runs goes on with the version from before.
      Close what programs have open in folders of filebridge, and then:
        filebridge engine stop && filebridge engine start
      On a Mac, a window asks once for the password of your keychain then, because
      filebridge is not signed. Choose "Always Allow".

      Before you uninstall it:
        filebridge engine at-sign-in off
        filebridge engine stop
      Your connections, and what was not sent to a server yet, stay in
        ~/Library/Application Support/filebridge (Linux: ~/.config and ~/.local/state)
    TEXT
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/filebridge version")
    assert_match "github.com/rclone/rclone", shell_output("#{bin}/filebridge licences")
  end
end
