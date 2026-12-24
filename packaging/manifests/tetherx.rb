# Homebrew formula template for TetherX.
# Update the SHA-256 values from SHA256SUMS.txt on each GitHub Release.
class Tetherx < Formula
  desc "Private USB & Wireless Android-to-PC internet bridge with encrypted DNS"
  homepage "https://tommytbomar-dot.github.io/tetherx/"
  version "1.5.0"
  license "Proprietary"

  on_macos do
    if Hardware::CPU.arm?
      url "https://github.com/tommytbomar-dot/tetherx/releases/download/v#{version}/tetherx-macos-arm64"
      sha256 "209e1dc430911d1974dd34460ba0edec6c1d4c1e937d336ddb2bcb6bd6c3b57a"
    else
      url "https://github.com/tommytbomar-dot/tetherx/releases/download/v#{version}/tetherx-macos-amd64"
      sha256 "399d4eec3589617619d90d5dd599fbc0f80fd0aa426f6c4b06a42a9762507274"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "https://github.com/tommytbomar-dot/tetherx/releases/download/v#{version}/tetherx-linux-arm64"
      sha256 "6c7aaf1212c5b37ae05e9e718358fa031993803dc21231c399b629c28f8410b4"
    else
      url "https://github.com/tommytbomar-dot/tetherx/releases/download/v#{version}/tetherx-linux-amd64"
      sha256 "1f161a6a12f1039ddda2e1760ba61ae69ed585b8aa3f46b4045798b576440380"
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
