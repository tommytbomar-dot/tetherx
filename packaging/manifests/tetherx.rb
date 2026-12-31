# Homebrew formula template for TetherX.
# Update the SHA-256 values from SHA256SUMS.txt on each GitHub Release.
class Tetherx < Formula
  desc "Private USB & Wireless Android-to-PC internet bridge with encrypted DNS"
  homepage "https://tommytbomar-dot.github.io/tetherx/"
  version "1.8.0"
  license "Proprietary"

  on_macos do
    if Hardware::CPU.arm?
      url "https://github.com/tommytbomar-dot/tetherx/releases/download/v#{version}/tetherx-macos-arm64"
      sha256 "3e22499e74477e69f3779ff74808ea6cb7ea7b1a9285f2e6b5fc00619e204cd6"
    else
      url "https://github.com/tommytbomar-dot/tetherx/releases/download/v#{version}/tetherx-macos-amd64"
      sha256 "f8efbb1732104c11381c970c27358d59909f236b8598e57dcfcd1e5d0bb031c4"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "https://github.com/tommytbomar-dot/tetherx/releases/download/v#{version}/tetherx-linux-arm64"
      sha256 "b5b57e0d8912aba9a8919464d8e4da89269d032ba1945185897ed420d36538a5"
    else
      url "https://github.com/tommytbomar-dot/tetherx/releases/download/v#{version}/tetherx-linux-amd64"
      sha256 "4552c280100f7536c986e20abd8f32b0ceddd2f7e60f630e1192b63bb1aad6ce"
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
