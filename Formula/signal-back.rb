# Homebrew-Formel im eigenen Repo. Einrichten:
#   brew tap genovate-gmbh/signal-back https://github.com/GENOVATE-GmbH/signal-back
#   brew install signal-back
# Bei einer neuen Version `tag:` im selben Commit anheben wie `version` in main.go und CHANGELOG.md.
class SignalBack < Formula
  desc "Entschlüsselt Signal-Backups (Android) nach SQLite, CSV, JSON, XML"
  homepage "https://github.com/GENOVATE-GmbH/signal-back"
  url "https://github.com/GENOVATE-GmbH/signal-back.git", tag: "v0.3.1"
  license "AGPL-3.0-only"
  head "https://github.com/GENOVATE-GmbH/signal-back.git", branch: "main"

  depends_on "go" => :build

  def install
    system "go", "build", *std_go_args(ldflags: "-s -w")
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/signal-back --version")
  end
end
