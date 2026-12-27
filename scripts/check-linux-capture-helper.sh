#!/usr/bin/env bash
set -euo pipefail

# Fails when tailconnect-linux-capture would not load on the oldest
# distributions the Linux packages support (Ubuntu 22.04, Debian 12, Fedora 40).
if [ "$#" -ne 1 ]; then
  echo "Usage: $0 <tailconnect-linux-capture>" >&2
  exit 2
fi
HELPER="$1"
MAX_GLIBC="${MAX_GLIBC:-2.35}"
# Sonames that have kept one ABI across every supported Linux distribution release.
ALLOWED='^(libpipewire-0\.3\.so\.0|libva\.so\.2|libva-drm\.so\.2|libdrm\.so\.2|libc\.so\.6|libm\.so\.6|libgcc_s\.so\.1|libatomic\.so\.1|libpthread\.so\.0|libdl\.so\.2|ld-linux-[a-z0-9-]+\.so\.[0-9])$'

status=0
while read -r lib; do
  if ! [[ "$lib" =~ $ALLOWED ]]; then
    echo "error: $HELPER needs $lib, which is not present under that name on every distribution" >&2
    status=1
  fi
done < <(readelf -d "$HELPER" | sed -n 's/.*(NEEDED).*\[\(.*\)\]/\1/p')

newest="$(readelf --dyn-syms -W "$HELPER" | grep -oE 'GLIBC_[0-9]+\.[0-9]+(\.[0-9]+)?' | sed 's/GLIBC_//' | sort -uV | tail -n 1)"
if [ -n "$newest" ] && [ "$(printf '%s\n%s\n' "$newest" "$MAX_GLIBC" | sort -V | tail -n 1)" != "$MAX_GLIBC" ]; then
  echo "error: $HELPER needs glibc $newest; build it on a release with glibc $MAX_GLIBC or older" >&2
  status=1
fi
[ "$status" -eq 0 ] && echo "==> $HELPER loads with glibc ${newest:-any} and stable system libraries only"
exit "$status"
