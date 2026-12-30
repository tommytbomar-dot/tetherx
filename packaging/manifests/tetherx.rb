# Homebrew formula template for TetherX.
# Update the SHA-256 values from SHA256SUMS.txt on each GitHub Release.
class Tetherx < Formula
  desc "Private USB & Wireless Android-to-PC internet bridge with encrypted DNS"
  homepage "https://tommytbomar-dot.github.io/tetherx/"
  version "1.6.0"
  license "Proprietary"

  on_macos do
    if Hardware::CPU.arm?
      url "https://github.com/tommytbomar-dot/tetherx/releases/download/v#{version}/tetherx-macos-arm64"
      sha256 "d13dad6c75c73dad47c24376d7474d265e908c68b3ebbed56d53b18feb468721"
    else
      url "https://github.com/tommytbomar-dot/tetherx/releases/download/v#{version}/tetherx-macos-amd64"
      sha256 "370c39b9c34c5148640aef0dfe7daf020e0433f561ed6f1b0fc04fa7b69f4e7e"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "https://github.com/tommytbomar-dot/tetherx/releases/download/v#{version}/tetherx-linux-arm64"
      sha256 "13b45dfd698f6698920804f3dadc4cf8abb6f3a52a83d5baac87348b4a69c723"
    else
      url "https://github.com/tommytbomar-dot/tetherx/releases/download/v#{version}/tetherx-linux-amd64"
      sha256 "fb23d325516e5b806e1bc1e6e62ecddfc658fba1b1e0ae6a94523ddb5d346408"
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
