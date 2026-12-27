cask "tailconnect" do
  arch arm: "arm64", intel: "amd64"

  version "0.1.0"
  sha256 arm:   :no_check,
         intel: :no_check

  url "https://github.com/itsarvinddev/tailconnect/releases/download/v#{version}/tailconnect_v#{version}_darwin_#{arch}.dmg"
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
    "~/Library/Application Support/tailconnect",
    "~/Library/Application Support/tailassist",
    "~/Library/Application Support/TailAssist",
    "~/Library/Caches/TailConnect",
    "~/Library/Caches/TailAssist",
    "~/Library/Logs/TailConnect",
    "~/Library/Logs/TailAssist",
    "~/Library/Preferences/com.tailassist.app.plist",
    "~/Library/Preferences/dev.itsarvind.tailassist.plist",
  ]
end
