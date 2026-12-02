#!/usr/bin/env bash
# `choco` stand-in for GoReleaser on the Linux release runner (see release.yml).
#
# pack and every other subcommand run the real choco.exe under mono and keep
# their exit code.
#
# push is done with curl. Debian's mono has no BTLS, so choco.exe fails the TLS
# handshake with push.chocolatey.org ("The SSL connection could not be
# established") and every push since 1.50.4 was lost. The push never fails the
# release: the result goes to /tmp/choco-push.{log,rc}, which the "Report
# Chocolatey push result" step prints (GoReleaser hides this script's output).
set -u

CHOCO_EXE="${CHOCO_EXE:-$HOME/chocolatey/choco.exe}"

if [ "${1:-}" != "push" ]; then
  exec mono "$CHOCO_EXE" "$@"
fi
shift

file=""
source_url="https://push.chocolatey.org/"
key=""
while [ $# -gt 0 ]; do
  case "$1" in
    --source|-s) source_url="${2:-}"; shift 2 || shift ;;
    --source=*) source_url="${1#*=}"; shift ;;
    --api-key|--apikey|-k) key="${2:-}"; shift 2 || shift ;;
    --api-key=*|--apikey=*) key="${1#*=}"; shift ;;
    -*) shift ;;
    *) file="$1"; shift ;;
  esac
done

log=/tmp/choco-push.log
rcfile=/tmp/choco-push.rc
body=/tmp/choco-push.body
rm -f "$log" "$rcfile" "$body"

if [ ! -f "$file" ]; then
  echo "choco-shim: no .nupkg file in the push arguments (file='$file')" > "$log"
  echo 1 > "$rcfile"
  exit 0
fi

{
  echo "Pushing $(basename "$file") to $source_url"
  code=$(curl -sS --max-time 300 -o "$body" -w '%{http_code}' \
    -X PUT "${source_url%/}/api/v2/package/" \
    -H "X-NuGet-ApiKey: $key" \
    -F "package=@${file};type=application/octet-stream") || code=000
  echo "HTTP $code"
  cat "$body" 2>/dev/null
  echo
  case "$code" in
    2??) echo 0 > "$rcfile" ;;
    *) echo 1 > "$rcfile" ;;
  esac
} > "$log" 2>&1
exit 0
