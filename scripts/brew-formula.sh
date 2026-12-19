#!/bin/sh
# Prints the Homebrew formula for one release to standard output.
#
#   scripts/brew-formula.sh v0.8.0 dist/checksums.txt > Formula/cheesedb.rb
#
# The checksums file is the one scripts/package-release.sh wrote. Only a
# plain release tag (v0.8.0) is accepted, never one with a suffix such as
# -rc1, so a test build never reaches the tap. It stops if any of the four
# archives has no checksum, so a half-built release cannot make a formula.
set -eu

if [ $# -ne 2 ]; then
  echo "usage: scripts/brew-formula.sh <tag, such as v0.8.0> <checksums.txt>" >&2
  exit 1
fi
tag=$1
sums=$2

# The whole tag must be vX.Y.Z on ONE line. (grep -x alone checks each line,
# so a tag with a line break in it is refused separately.) The tag ends up
# inside Ruby code, so nothing else may get through.
if [ "$(printf '%s' "$tag" | wc -l | tr -d ' ')" != 0 ] ||
   ! printf '%s\n' "$tag" | grep -qxE 'v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?'; then
  echo "not a release tag (expected the form v0.8.0)" >&2
  exit 1
fi
case "$tag" in
  *-*) echo "$tag has a suffix: only plain releases go to Homebrew" >&2; exit 1 ;;
esac
version=${tag#v}

sum() {
  s=$(awk -v f="cheesedb_${version}_$1.tar.gz" '$2 == f { print $1 }' "$sums")
  # Exactly one line of exactly 64 hex digits: the value goes into Ruby code.
  if [ "$(printf '%s' "$s" | wc -l | tr -d ' ')" != 0 ] ||
     ! printf '%s\n' "$s" | grep -qxE '[0-9a-f]{64}'; then
    echo "missing or bad checksum for cheesedb_${version}_$1.tar.gz in $sums" >&2
    exit 1
  fi
  printf '%s' "$s"
}

darwin_arm64=$(sum darwin_arm64)
darwin_amd64=$(sum darwin_amd64)
linux_arm64=$(sum linux_arm64)
linux_amd64=$(sum linux_amd64)
base="https://github.com/govinargo-labs/cheesedb/releases/download/$tag"

cat <<EOF
class Cheesedb < Formula
  desc "Database engine purpose-built for AI memory"
  homepage "https://cheesedb.dev"
  license "Apache-2.0"

  on_macos do
    on_arm do
      url "$base/cheesedb_${version}_darwin_arm64.tar.gz"
      sha256 "$darwin_arm64"
    end
    on_intel do
      url "$base/cheesedb_${version}_darwin_amd64.tar.gz"
      sha256 "$darwin_amd64"
    end
  end

  on_linux do
    on_arm do
      url "$base/cheesedb_${version}_linux_arm64.tar.gz"
      sha256 "$linux_arm64"
    end
    on_intel do
      url "$base/cheesedb_${version}_linux_amd64.tar.gz"
      sha256 "$linux_amd64"
    end
  end

  def install
    bin.install "cheesedb"
  end

  # Everything the server keeps lives in var/cheesedb (kept on uninstall):
  #   store/       the memories
  #   tls/         its self-signed certificate (tls.crt is what clients trust)
  #   admin.key    the admin token's hash (all the server keeps of it)
  #   admin-token  the admin token itself, mode 0600, for the UI on this
  #                machine; the server prints it only once, so it is kept here
  def post_install
    dir = var/"cheesedb"
    dir.mkpath
    dir.chmod 0700
    key = dir/"admin.key"
    return if key.exist?

    # No key means a fresh start: an old token file belongs to a key that is
    # gone, and would stop the new token from being saved.
    (dir/"admin-token").unlink if (dir/"admin-token").exist?
    out = Utils.safe_popen_read(bin/"cheesedb", "serve", "--admin-key", key, "--init")
    begin
      token = out.lines.last.strip
      File.open(dir/"admin-token", File::WRONLY | File::CREAT | File::EXCL, 0600) { |f| f.puts token }
    rescue StandardError
      # Without its token the key is useless, and its presence would stop
      # the next install from trying again.
      key.unlink if key.exist?
      raise
    end
  end

  service do
    run [opt_bin/"cheesedb", "serve",
         "--dir", var/"cheesedb/store",
         "--tls-auto", var/"cheesedb/tls",
         "--admin-key", var/"cheesedb/admin.key"]
    keep_alive true
    log_path var/"log/cheesedb.log"
    error_log_path var/"log/cheesedb.log"
  end

  def caveats
    <<~EOS
      Start the server (https://localhost:7700, this machine only):
        brew services start cheesedb
      Its data, certificate and admin token are in #{var}/cheesedb.
    EOS
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/cheesedb version")
  end
end
EOF
