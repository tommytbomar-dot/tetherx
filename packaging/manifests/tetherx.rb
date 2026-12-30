# Homebrew formula template for TetherX.
# Update the SHA-256 values from SHA256SUMS.txt on each GitHub Release.
class Tetherx < Formula
  desc "Private USB & Wireless Android-to-PC internet bridge with encrypted DNS"
  homepage "https://tommytbomar-dot.github.io/tetherx/"
  version "1.7.0"
  license "Proprietary"

  on_macos do
    if Hardware::CPU.arm?
      url "https://github.com/tommytbomar-dot/tetherx/releases/download/v#{version}/tetherx-macos-arm64"
      sha256 "3a660ea00ff88197641dd7efdb6110c9553a0f5c01de2aa7013ee3f4d10427d7"
    else
      url "https://github.com/tommytbomar-dot/tetherx/releases/download/v#{version}/tetherx-macos-amd64"
      sha256 "9820b16c098f19953611df83e90d11c2438fee20d50d0d83a78e71aee1d811c3"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "https://github.com/tommytbomar-dot/tetherx/releases/download/v#{version}/tetherx-linux-arm64"
      sha256 "4ad499c523688879d4e629b9b4e12751a7978e7d72bde86b6eb8fc5b8f73c706"
    else
      url "https://github.com/tommytbomar-dot/tetherx/releases/download/v#{version}/tetherx-linux-amd64"
      sha256 "7ab41bf220ce8f27ab61cdd07480984b9467a4fd34174df0e9683b03f16f627b"
    end
  end

  def install
    bin_name = Dir.glob("tetherx-*").first || "tetherx"
    bin.install bin_name => "tetherx"
  end

  def caveats
    <<~EOS
      Install Android platform tools (adb) if you plan to connect over USB:
        brew install android-platform-tools
    EOS
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/tetherx version")
  end
end
