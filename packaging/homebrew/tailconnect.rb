cask "tailconnect" do
  version "0.1.0"
  sha256 :no_check

  url "https://github.com/itsarvinddev/tailconnect-releases/releases/download/v#{version}/tailconnect_v#{version}_darwin_universal.dmg"
  name "TailConnect"
  desc "Private, zero-config remote desktop and support over Tailscale"
  homepage "https://github.com/itsarvinddev/tailconnect"

  livecheck do
    url :url
    strategy :github_latest
  end

  depends_on macos: ">= :ventura"

  app "TailConnect.app"
  binary "#{appdir}/TailConnect.app/Contents/MacOS/tailassist-agent"

  zap trash: [
    "~/Library/Application Support/TailAssist",
    "~/Library/Caches/TailAssist",
    "~/Library/Logs/TailAssist",
    "~/Library/Preferences/com.tailassist.app.plist",
    "~/Library/Preferences/dev.itsarvind.tailassist.plist",
  ]
end
