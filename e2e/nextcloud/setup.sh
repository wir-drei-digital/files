#!/usr/bin/env bash
# Seeds the e2e Nextcloud (compose.yaml): users daniel, michael and Anna O'Muster, team
# folders Brand (both), Finance (michael only) and Vorlagen (read only), a
# folder of michael's shared to daniel, and one app password per user in
# e2e/nextcloud/.state/ (gitignored). Safe to run again.
set -euo pipefail
cd "$(dirname "$0")"
port="${FILES_E2E_PORT:-8090}"
base="http://127.0.0.1:${port}"
state=.state
mkdir -p "$state"
chmod 700 "$state"

# A login the address has to escape, as LDAP hands them out.
spaced="Anna O'Muster"
enc() { python3 -c 'import sys,urllib.parse; print(urllib.parse.quote(sys.argv[1]))' "$1"; }

occ() { docker compose exec -T -u www-data nextcloud php occ "$@"; }
dc_env() { docker compose exec -T -u www-data -e "OC_PASS=$1" nextcloud php occ "${@:2}"; }

echo "waiting for Nextcloud"
for _ in $(seq 1 120); do
  if curl -fsS "$base/status.php" 2>/dev/null | grep -q '"installed":true'; then break; fi
  sleep 2
done
curl -fsS "$base/status.php" | grep -q '"installed":true'

occ app:disable firstrunwizard >/dev/null 2>&1 || true
occ app:list --output=json | grep -q '"groupfolders"' || occ app:install groupfolders
occ app:enable groupfolders >/dev/null
occ app:enable files_lock >/dev/null 2>&1 || true

for u in daniel michael "$spaced"; do
  pw_file="$state/$u.password"
  [ -s "$pw_file" ] || head -c 24 /dev/urandom | base64 | tr -d '/+=' >"$pw_file"
  pw=$(cat "$pw_file")
  if occ user:info "$u" >/dev/null 2>&1; then
    dc_env "$pw" user:resetpassword --password-from-env "$u" >/dev/null
  else
    dc_env "$pw" user:add --password-from-env --display-name "$u" "$u" >/dev/null
  fi
done
occ group:add e2e-all >/dev/null 2>&1 || true
occ group:add e2e-finance >/dev/null 2>&1 || true
occ group:adduser e2e-all daniel >/dev/null 2>&1 || true
occ group:adduser e2e-all michael >/dev/null 2>&1 || true
occ group:adduser e2e-all "$spaced" >/dev/null 2>&1 || true
occ group:adduser e2e-finance michael >/dev/null 2>&1 || true

folder_id() { occ groupfolders:list --output=json | python3 -c "import json,sys; print(next((str(f['id']) for f in json.load(sys.stdin) if f['mountPoint']=='$1'), ''))"; }
team() { # name group permissions
  id=$(folder_id "$1")
  [ -n "$id" ] || id=$(occ groupfolders:create "$1")
  # shellcheck disable=SC2086
  occ groupfolders:group "$id" "$2" $3 >/dev/null
}
team Brand e2e-all "read write delete share"
team Finance e2e-finance "read write delete share"
team Vorlagen e2e-all "read write delete share"

dav() { # user method path [curl args]
  local u=$1 m=$2 p=$3; shift 3
  curl -sS -o /dev/null -w '%{http_code}' -u "$u:$(cat "$state/$u.password")" -X "$m" "$base/remote.php/dav/files/$u/$p" "$@"
}
dav michael MKCOL "Projekte%20Michael" >/dev/null
dav michael PUT "Projekte%20Michael/Notizen.txt" --data-binary 'Notizen' >/dev/null
dav michael PUT "Vorlagen/Briefvorlage.txt" --data-binary 'Briefvorlage' >/dev/null
dav michael PUT "Finance/Budget%202027.txt" --data-binary 'Budget' >/dev/null
team Vorlagen e2e-all read

shares=$(curl -fsS -u "michael:$(cat "$state/michael.password")" -H 'OCS-APIRequest: true' \
  "$base/ocs/v2.php/apps/files_sharing/api/v1/shares?format=json&path=/Projekte%20Michael")
if ! grep -q '"share_with":"daniel"' <<<"$shares"; then
  curl -fsS -o /dev/null -u "michael:$(cat "$state/michael.password")" -H 'OCS-APIRequest: true' \
    -d path=/Projekte%20Michael -d shareType=0 -d shareWith=daniel -d permissions=31 \
    "$base/ocs/v2.php/apps/files_sharing/api/v1/shares"
fi

for u in daniel michael "$spaced"; do
  ap="$state/$u.apppassword"
  if [ ! -s "$ap" ] || [ "$(curl -s -o /dev/null -w '%{http_code}' -u "$u:$(cat "$ap")" -X PROPFIND "$base/remote.php/dav/files/$(enc "$u")/")" != 207 ]; then
    curl -fsS -u "$u:$(cat "$state/$u.password")" -H 'OCS-APIRequest: true' \
      "$base/ocs/v2.php/core/getapppassword?format=json" |
      python3 -c 'import json,sys; print(json.load(sys.stdin)["ocs"]["data"]["apppassword"])' >"$ap"
  fi
  chmod 600 "$state/$u".*
done
occ security:bruteforce:reset 127.0.0.1 >/dev/null 2>&1 || true
occ security:bruteforce:reset 172.17.0.1 >/dev/null 2>&1 || true
echo "Nextcloud ready at $base (app passwords in e2e/nextcloud/.state/)"
