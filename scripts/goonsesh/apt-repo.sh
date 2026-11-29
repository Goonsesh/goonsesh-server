#!/usr/bin/env bash
# goonsesh's package source for Linux: the folder a web server hands out so that `apt` — and with it
# a computer's automatic updates — finds newer versions of Goonsesh Server by itself. The .deb
# brings the source's address and public key along (package-linux.sh, APT_URL).
#
#   scripts/goonsesh/apt-repo.sh new-key          once: the key the source is signed with
#   scripts/goonsesh/apt-repo.sh build [deb ...]  dist/apt/ from these packages (default: the newest
#                                                 production package in dist/linux)
#   scripts/goonsesh/apt-repo.sh publish          dist/apt/ goes to the storage behind the address
#                                                 in scripts/goonsesh/linux/apt-url — from then on
#                                                 every computer installs what it holds
#
# The address is a name of goonsesh's own (packages.goonsesh.com) in front of a Bunny storage zone:
# every package carries it for good, so whoever stores the files can change, the name cannot.
# `publish` sends the packages first and the signed index last, and nothing is ever taken away: a
# computer that read the index a minute ago still finds what it names. The lists are also stored
# under their own checksum (by-hash), so an index and a list of two different moments never meet.
# Only the index itself (dists/stable/InRelease) must not be cached for long by what serves it.
#
# What `publish` needs is in GOONSESH_SIGNING_HOME/bunny-storage.env, three lines, never in this
# repository (the storage zone's "FTP & API access" page has them):
#   BUNNY_STORAGE_HOST=storage.bunnycdn.com     # the zone's hostname
#   BUNNY_STORAGE_ZONE=goonsesh-packages        # its name
#   BUNNY_STORAGE_KEY=…                         # its password (not the read-only one)
#
# THE KEY. Whoever holds it can put a program on every computer that runs Goonsesh Server — a
# computer installs what this key signed and nothing else, wherever it was downloaded from. So it
# is NOT in this repository and not on a web server: it lives in GOONSESH_SIGNING_HOME (default
# ~/.goonsesh-signing) on the machine that publishes, and wants a copy somewhere safe. Its public
# half is scripts/goonsesh/linux/goonsesh-server.gpg, which every package carries; without the
# private half no newer version can ever be offered to the computers that have that one.
#
# Environment:
#   GOONSESH_SIGNING_HOME  where the private key is kept (default ~/.goonsesh-signing)
#   APT_OUT                the folder to write, or to publish (default dist/apt)
#   APT_PUBLISH_BASE       for trying `publish` out: another server than https://$BUNNY_STORAGE_HOST
#
# Runs anywhere Docker runs, inside Ubuntu 22.04 like the package build.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"
SIGNING_HOME="${GOONSESH_SIGNING_HOME:-$HOME/.goonsesh-signing}"
SECRET="apt-signing-key.asc"
KEYRING="scripts/goonsesh/linux/goonsesh-server.gpg"
OUT="${APT_OUT:-dist/apt}"

if [ "${1:-}" != "--in-container" ]; then
  COMMAND="${1:-}"
  case "$COMMAND" in
    new-key)
      [ ! -e "$SIGNING_HOME/$SECRET" ] || { echo "there is a key already: $SIGNING_HOME/$SECRET — a new one would cut off every computer that trusts it" >&2; exit 1; }
      mkdir -p "$SIGNING_HOME" && chmod 700 "$SIGNING_HOME"
      ;;
    build)
      [ -s "$SIGNING_HOME/$SECRET" ] || { echo "no key in $SIGNING_HOME — run: scripts/goonsesh/apt-repo.sh new-key" >&2; exit 1; }
      shift
      if [ "$#" -eq 0 ]; then
        NEWEST="$(ls -t dist/linux/goonsesh-server_*_amd64.deb 2>/dev/null | grep -v -e '~preview' -e '~sim' | head -1 || true)"
        [ -n "$NEWEST" ] || { echo "no package in dist/linux — run scripts/goonsesh/package-linux.sh" >&2; exit 1; }
        set -- "$NEWEST"
      fi
      for deb in "$@"; do
        [ -f "$deb" ] || { echo "no such package: $deb" >&2; exit 1; }
        case "$deb" in dist/*) ;; *) echo "packages are taken from dist/: $deb" >&2; exit 1 ;; esac
      done
      ;;
    publish)
      CONF="$SIGNING_HOME/bunny-storage.env"
      [ -s "$CONF" ] || { echo "no $CONF — see the top of this script" >&2; exit 1; }
      # shellcheck disable=SC1090
      source "$CONF"
      [ -n "${BUNNY_STORAGE_HOST:-}" ] && [ -n "${BUNNY_STORAGE_ZONE:-}" ] && [ -n "${BUNNY_STORAGE_KEY:-}" ] \
        || { echo "$CONF must say BUNNY_STORAGE_HOST, BUNNY_STORAGE_ZONE and BUNNY_STORAGE_KEY" >&2; exit 1; }
      INDEX="dists/stable/InRelease"
      [ -s "$OUT/$INDEX" ] || { echo "nothing to publish in $OUT — run: scripts/goonsesh/apt-repo.sh build" >&2; exit 1; }
      PUBLIC="$(tr -d '[:space:]' < scripts/goonsesh/linux/apt-url)"
      BASE="${APT_PUBLISH_BASE:-https://$BUNNY_STORAGE_HOST}/$BUNNY_STORAGE_ZONE/${PUBLIC##*/}"
      put() {
        # The password goes to curl in a file of its own, not on its command line (which `ps` shows).
        curl -fsS --retry 3 -o /dev/null -K <(printf 'header = "AccessKey: %s"\n' "$BUNNY_STORAGE_KEY") \
          -H "Content-Type: application/octet-stream" -T "$OUT/$1" "$BASE/$1" \
          || { echo "could not store $1 — nothing was announced, the old index still stands" >&2; exit 1; }
        echo "   $1"
      }
      echo "== to $BASE"
      # What an index names before the index: packages, the lists under their checksum, the lists,
      # the signature apart, and last the one file every computer reads first.
      (cd "$OUT" && find pool -type f | sort) | while read -r file; do put "$file"; done
      (cd "$OUT" && find dists -type f -path '*/by-hash/*' | sort) | while read -r file; do put "$file"; done
      (cd "$OUT" && find dists -type f ! -path '*/by-hash/*' ! -name InRelease ! -name Release ! -name Release.gpg | sort) | while read -r file; do put "$file"; done
      put dists/stable/Release.gpg
      put dists/stable/Release
      put "$INDEX"
      if curl -fsS --max-time 20 "$PUBLIC/$INDEX" 2>/dev/null | cmp -s - "$OUT/$INDEX"; then
        echo "== live: $PUBLIC hands out this index"
      else
        echo "== stored, but $PUBLIC does not hand out this index (yet): its cache, or the name is not set up"
      fi
      exit 0
      ;;
    *) sed -n '2,15p' "$0" >&2; exit 1 ;;
  esac
  exec docker run --rm --platform linux/amd64 \
    -e APT_OUT="$OUT" \
    -v "$ROOT":/src -w /src -v "$SIGNING_HOME":/signing \
    -v goonsesh-linux-apt:/var/cache/apt/archives \
    ubuntu:22.04 scripts/goonsesh/apt-repo.sh --in-container "$COMMAND" "$@"
fi

# ---- inside Ubuntu 22.04 ----
shift
COMMAND="$1"
shift
export DEBIAN_FRONTEND=noninteractive
rm -f /etc/apt/apt.conf.d/docker-clean
apt-get update -qq
apt-get install -y -qq --no-install-recommends gnupg apt-utils >/dev/null
# The key ring is the container's own, gone with it: the key itself stays one file in /signing.
export GNUPGHOME="$(mktemp -d)"
chmod 700 "$GNUPGHOME"
OWNER="$(stat -c %u:%g /src)"

if [ "$COMMAND" = "new-key" ]; then
  gpg --batch --quiet --passphrase '' --quick-generate-key "Goonsesh Server packages <hello@goonsesh.com>" ed25519 sign never
  (umask 077 && gpg --batch --armor --export-secret-keys > "/signing/$SECRET")
  gpg --batch --export > "$KEYRING"
  chown "$OWNER" "$KEYRING" "/signing/$SECRET"
  echo "== the key (keep $SECRET safe, and a copy of it somewhere else):"
  gpg --batch --list-keys --keyid-format long
  exit 0
fi

gpg --batch --quiet --import "/signing/$SECRET"
# What signs must be what the packages carry: a source signed by another key is refused by every computer.
SIGNER="$(gpg --batch --with-colons --list-secret-keys | awk -F: '$1 == "fpr" { print $10; exit }')"
CARRIED="$(gpg --batch --with-colons --show-keys "$KEYRING" | awk -F: '$1 == "fpr" { print $10; exit }')"
[ -n "$SIGNER" ] && [ "$SIGNER" = "$CARRIED" ] || { echo "the key in /signing ($SIGNER) is not the one in $KEYRING ($CARRIED)" >&2; exit 1; }

rm -rf "$OUT"
mkdir -p "$OUT/pool/main" "$OUT/dists/stable/main/binary-amd64"
cp "$@" "$OUT/pool/main/"
(
  cd "$OUT"
  apt-ftparchive --arch amd64 packages pool/main > dists/stable/main/binary-amd64/Packages
  gzip -9 -k dists/stable/main/binary-amd64/Packages
  apt-ftparchive \
    -o APT::FTPArchive::Release::Origin="Goonsesh" \
    -o APT::FTPArchive::Release::Label="Goonsesh Server" \
    -o APT::FTPArchive::Release::Suite="stable" \
    -o APT::FTPArchive::Release::Codename="stable" \
    -o APT::FTPArchive::Release::Architectures="amd64" \
    -o APT::FTPArchive::Release::Components="main" \
    -o APT::FTPArchive::Release::Description="Goonsesh Server" \
    -o APT::FTPArchive::Release::Acquire-By-Hash="yes" \
    release dists/stable > Release.new
  mv Release.new dists/stable/Release
  # The lists once more under their checksum, after the index was written (it does not list them).
  # apt asks for the strongest checksum the index names (SHA512); SHA256 is there for an older one.
  for sum in SHA256:sha256sum SHA512:sha512sum; do
    mkdir -p "dists/stable/main/binary-amd64/by-hash/${sum%%:*}"
    for list in Packages Packages.gz; do
      cp "dists/stable/main/binary-amd64/$list" \
        "dists/stable/main/binary-amd64/by-hash/${sum%%:*}/$("${sum##*:}" "dists/stable/main/binary-amd64/$list" | cut -d' ' -f1)"
    done
  done
  gpg --batch --yes --local-user "$SIGNER" --clearsign -o dists/stable/InRelease dists/stable/Release
  gpg --batch --yes --local-user "$SIGNER" --armor --detach-sign -o dists/stable/Release.gpg dists/stable/Release
)
chown -R "$OWNER" "$OUT"
echo "== $OUT holds:"
grep -E '^(Package|Version):' "$OUT/dists/stable/main/binary-amd64/Packages" | paste - -
