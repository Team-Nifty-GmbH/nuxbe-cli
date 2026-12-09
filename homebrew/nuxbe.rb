# Template for Team-Nifty-GmbH/homebrew-tap Formula/nuxbe.rb. The release
# workflow fills the @...@ placeholders and commits it to the tap. Change
# anything else here, never in the tap.
class Nuxbe < Formula
  desc "Command line for nuxbe / Flux ERP instances"
  homepage "https://github.com/Team-Nifty-GmbH/nuxbe-cli"
  version "@VERSION@"
  license "MIT"

  base = "https://github.com/Team-Nifty-GmbH/nuxbe-cli/releases/download/v@VERSION@/nuxbe_@VERSION@"
  on_macos do
    on_arm do
      url "#{base}_darwin_arm64.tar.gz"
      sha256 "@SHA_DARWIN_ARM64@"
    end
    on_intel do
      url "#{base}_darwin_amd64.tar.gz"
      sha256 "@SHA_DARWIN_AMD64@"
    end
  end
  on_linux do
    on_arm do
      url "#{base}_linux_arm64.tar.gz"
      sha256 "@SHA_LINUX_ARM64@"
    end
    on_intel do
      url "#{base}_linux_amd64.tar.gz"
      sha256 "@SHA_LINUX_AMD64@"
    end
  end

  def install
    bin.install "nuxbe"
    generate_completions_from_executable(bin/"nuxbe", "completion")
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/nuxbe --version")
  end
end
