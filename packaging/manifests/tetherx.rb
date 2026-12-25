# Homebrew formula template for TetherX.
# Update the SHA-256 values from SHA256SUMS.txt on each GitHub Release.
class Tetherx < Formula
  desc "Private USB & Wireless Android-to-PC internet bridge with encrypted DNS"
  homepage "https://tommytbomar-dot.github.io/tetherx/"
  version "1.5.1"
  license "Proprietary"

  on_macos do
    if Hardware::CPU.arm?
      url "https://github.com/tommytbomar-dot/tetherx/releases/download/v#{version}/tetherx-macos-arm64"
      sha256 "b1c329eab88dc5b0e944776efb9f3affe70a0d636eee9c883878f095bce7c5d3"
    else
      url "https://github.com/tommytbomar-dot/tetherx/releases/download/v#{version}/tetherx-macos-amd64"
      sha256 "1b52c7f99526b60e0e749a936d8e96a2db370559cc783a9af906f0e2860ae96a"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "https://github.com/tommytbomar-dot/tetherx/releases/download/v#{version}/tetherx-linux-arm64"
      sha256 "f16673a7b4b6190eb449a69e483bbb3fc528bc4824219d119d5029ec72dbb96d"
    else
      url "https://github.com/tommytbomar-dot/tetherx/releases/download/v#{version}/tetherx-linux-amd64"
      sha256 "ddd6cbcc2e0f48a6d85afef357f2850a661de1ab5068f79fb4a245bc38c183fb"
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
