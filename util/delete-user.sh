#!/bin/bash
# Copyright 2025-2026 Nuvolaris Inc
#
# This program is free software: you can redistribute it and/or modify
# it under the terms of the GNU Affero General Public License as published
# by the Free Software Foundation, either version 3 of the License, or
# (at your option) any later version.
#
# This program is distributed in the hope that it will be useful,
# but WITHOUT ANY WARRANTY; without even the implied warranty of
# MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
# GNU Affero General Public License for more details.
#
# You should have received a copy of the GNU Affero General Public License
# along with this program.  If not, see <https://www.gnu.org/licenses/>.


# delete-user.sh — back up the app of a user of the public MCP gateway (trugw),
# then remove the user and all that is left of it, so that it can be created
# again. Run it on the gateway server. See spec/386-delete-user.md. The gateway
# removes nobody by itself.

set -euo pipefail
cd "$(dirname "$0")/.." # repo root

usage() {
  cat <<'USAGE'
Usage: ./util/delete-user.sh [<name> [-y]]

  <name>  back up the app in backup/users/<name>-<timestamp>.tar.gz, then remove the user
  -y      do not ask for confirmation
  -h      show this help

Without a name it lists the users, with their age, and those already removed that
left something behind. The backup has the files of the app, not its
data (PostgreSQL, Redis, Milvus, buckets), which is deleted.
USAGE
}

name="" yes=false
for arg in "$@"; do
  case "$arg" in
    -y) yes=true ;;
    -h|--help) usage; exit 0 ;;
    -*) usage >&2; exit 1 ;;
    *) [[ -z "$name" ]] || { usage >&2; exit 1; }; name="$arg" ;;
  esac
done

fail() { echo "ERROR: $*" >&2; exit 1; }
kube() { sudo k3s kubectl "$@"; }
users() { kube -n trustant-users "$@"; }
ops() { kube -n openserverless "$@"; }
# An API that fails is an error, never a missing object.
found() { local out; out="$("$@" --ignore-not-found -o name)" || fail "cannot read the cluster"; [[ -n "$out" ]]; }

postgres() { # <query>
  local pods
  pods="$(ops get pods -l app=openserverless-postgres,replicationRole=primary -o name)" && [[ -n "$pods" ]] || return 1
  # shellcheck disable=SC2016 # expanded in the pod
  ops exec "${pods%%$'\n'*}" -- sh -c 'PGPASSWORD="$POSTGRES_PASSWORD" psql -U postgres -Atc "$1"' sh "$1"
}

# The namespaces with documents in CouchDB, as "<name> <what>": read in its own
# pod, where the credentials are.
couchdb_names() {
  # shellcheck disable=SC2016 # expanded in the pod
  ops exec statefulset/couchdb -- sh -c '
    get() { curl -sfg -u "$COUCHDB_USER:$COUCHDB_PASSWORD" "http://localhost:5984/openserverless_$1"; }
    for db in whisks activations; do
      from=a
      # One document for each namespace: "0" follows "/", so the next one starts there.
      while :; do
        row="$(get "$db/_all_docs?limit=1&startkey=%22$from%22")" || exit 1
        id="$(printf %s "$row" | tr -d "\n" | sed -n "s/.*\"id\":\"\([^\"]*\)\".*/\1/p")"
        case "$id" in */*) ;; "") break ;; *) from="${id}0"; continue ;; esac
        [ $db = whisks ] && echo "${id%%/*} functions" || echo "${id%%/*} activations"
        from="${id%%/*}0"
      done
    done
    marks="$(get subjects/_changes)" || exit 1
    printf "%s\n" "$marks" | sed -n "s/.*\"id\":\"\([^\"]*\)\".*\"deleted\":true.*/\1 reserved-name/p"'
}

# The accounts of the gateway, as "<name> <state>". Its image has no shell: the
# file is read on the server's disk.
accounts() {
  local pv dir
  pv="$(kube -n trustant-gateway get pvc trugw -o 'jsonpath={.spec.volumeName}')" && [[ -n "$pv" ]] || return 1
  dir="$(kube get pv "$pv" -o 'jsonpath={.spec.local.path}{.spec.hostPath.path}')" && [[ -n "$dir" ]] || return 1
  sudo cat "$dir/state.json" | jq -r '.accounts // {} | .[] | "\(.name) \(.state)"'
}

age() { # <timestamp>
  local s=$(($(date +%s) - $(date -d "$1" +%s)))
  if ((s >= 86400)); then echo "$((s / 86400))d $((s % 86400 / 3600))h"
  elif ((s >= 3600)); then echo "$((s / 3600))h $((s % 3600 / 60))m"
  else echo "$((s / 60))m"; fi
}

list_users() {
  local live pods objects known couch databases n t what
  live="$(ops get whisksusers -o json | jq -r '.items[].metadata | "\(.name) \(.creationTimestamp)"')" || fail "cannot list the users"
  objects="$(users get deployments,pvc,services,secrets -l app=trustant-user -o json)" || fail "cannot list the containers"
  pods="$(jq -r '.items[] | select(.kind == "Deployment") | "\(.metadata.labels["trustant.ai/user"]) \(if .spec.replicas == 0 then "asleep" else "running" end)"' <<<"$objects")"
  known="$(accounts)" || fail "cannot read the accounts of the gateway"
  couch="$(couchdb_names)" || fail "cannot read CouchDB"
  databases="$(postgres "select regexp_replace(datname, '_ferretdb\$', '') || ' database' from pg_database where not datistemplate")" \
    || fail "cannot list the databases"

  printf '%-20s  %-20s  %-9s  %s\n' USER CREATED AGE CONTAINER
  while read -r n t; do
    [[ -n "$n" ]] || continue
    what="$(awk -v n="$n" '$1 == n {print $2}' <<<"$pods")"
    printf '%-20s  %-20s  %-9s  %s\n' "$n" "$t" "$(age "$t")" "${what:-none}"
  done < <(sort -k2 <<<"$live")

  # An account in the removing state is still being removed by the gateway.
  what="$(
    {
      jq -r '.items[] | "\(.metadata.labels["trustant.ai/user"]) \({Deployment: "container", PersistentVolumeClaim: "volume"}[.kind] // (.kind | ascii_downcase))"' <<<"$objects"
      awk '$2 == "active" {print $1, "account"}' <<<"$known"
      echo "$couch"
      echo "$databases"
    } | awk -v live="$(awk '{print $1}' <<<"$live" | xargs)" '
      BEGIN { split(live, l, " "); for (i in l) skip[l[i]] = 1
              split("trustant trustable truacp stream streamer openserverless nuvolaris postgres", l, " "); for (i in l) skip[l[i]] = 1 }
      $1 ~ /^[a-z][a-z0-9]+$/ && length($1) >= 6 && length($1) <= 20 && !($1 in skip) && !seen[$0]++ { w[$1] = w[$1] (w[$1] ? ", " : "") $2 }
      END { for (n in w) printf "%-20s  %s\n", n, w[n] }' | sort
  )"
  echo
  if [[ -z "$what" ]]; then
    echo "No removed user left anything behind."
  else
    echo "Removed, but with leftovers (util/delete-user.sh <name> removes them):"
    echo "$what"
  fi
}

if [[ -z "$name" ]]; then
  list_users
  exit
fi
[[ "$name" =~ ^[a-z][a-z0-9]{5,19}$ ]] || fail "'$name' is not a user name"

# An older trugw would start a second gateway instead of running the commands below.
for d in trustant-gateway/trugw openserverless/trugw-cleaner; do
  v="$(kube -n "${d%/*}" get deployment "${d#*/}" -o 'jsonpath={.metadata.annotations.trustant\.ai/delete-user}')" \
    || fail "no gateway on this server (util/setup-gateway.sh installs it)"
  [[ "$v" == 1 ]] || fail "the gateway is an older version: run util/setup-gateway.sh first. Nothing was changed"
  kube -n "${d%/*}" rollout status deployment "${d#*/}" --timeout=60s >/dev/null || fail "${d#*/} is not running. Nothing was changed"
done

app="u-$name"
deployment=false volume=false user=false saved=false
if found users get deployment "$app"; then deployment=true; fi
if found users get pvc "$app"; then volume=true; fi
if found ops get whisksusers "$name"; then user=true; fi
if compgen -G "backup/users/$name-[0-9]*.tar.gz" >/dev/null; then saved=true; fi

backup=false
if $volume; then
  backup=true
elif ! $saved && ! $deployment && $user; then
  fail "$name has no app on this gateway: it is not one of its users. Nothing was changed"
fi

$user || echo "The OpenServerless user $name is already gone: only its leftovers are removed."
echo "This removes the user $name: account, app, database, Redis, Milvus, buckets and published page."
if $backup; then echo "The files of the app are saved first in backup/users/. Its data is not."
else echo "There are no files left to back up."; fi
if ! $yes; then
  read -r -p "Type $name to go on: " answer || true
  [[ "${answer:-}" == "$name" ]] || fail "not confirmed. Nothing was changed"
fi

# Both write the archive to stdout, and end with 3 when the user has no app.
from_container() {
  users exec "deployment/$app" -- sh -c '
    cd /home/trustant || exit 1
    repo="workspace/workspace/$1" checkout="workbench/$1" n=0
    # The repository may still be on its way in a pod that has just started.
    while [ ! -f "$repo/HEAD" ]; do
      n=$((n + 1))
      if [ $n -gt 30 ]; then [ -e "$repo" ] || [ -e "$checkout" ] || exit 3; echo "no repository $repo" >&2; exit 1; fi
      sleep 2
    done
    [ -d "$checkout" ] || checkout=
    exec tar -cz --exclude=node_modules -f - "$repo" $checkout' sh "$name"
}

# For a volume whose container is gone or does not start.
from_volume() {
  local pv dir dirs=()
  pv="$(users get pvc "$app" -o 'jsonpath={.spec.volumeName}')" && [[ -n "$pv" ]] || return 1
  dir="$(kube get pv "$pv" -o 'jsonpath={.spec.local.path}{.spec.hostPath.path}')" && [[ -n "$dir" ]] || return 1
  sudo test -d "$dir" || { echo "no directory $dir" >&2; return 1; }
  for d in "workspace/workspace/$name" "workbench/$name"; do
    if sudo test -d "$dir/$d"; then dirs+=("$d"); fi
  done
  [[ ${#dirs[@]} -gt 0 ]] || return 3
  sudo tar -cz --exclude=node_modules -C "$dir" -f - "${dirs[@]}"
}

if $backup; then
  from=from_volume
  if $deployment; then
    if [[ "$(users get deployment "$app" -o 'jsonpath={.spec.replicas}')" == 0 ]]; then
      echo "Starting $app, which is asleep..."
      users scale deployment "$app" --replicas=1 >/dev/null
    fi
    if users rollout status deployment "$app" --timeout=180s >/dev/null; then from=from_container
    else echo "$app does not start: reading its volume."; fi
  fi
  umask 077
  # backup can be a link to a disk where only root can write.
  mkdir -p backup/users 2>/dev/null || sudo install -d -m 700 -o "$(id -u)" -g "$(id -g)" backup/users \
    || fail "cannot create backup/users. Nothing was deleted"
  file="backup/users/$name-$(date +%Y%m%d-%H%M%S).tar.gz"
  trap 'rm -f "$file.part" "$file.list"' EXIT
  echo "Backing up in $file..."
  status=0
  $from >"$file.part" || status=$?
  if [[ $status == 3 ]]; then
    echo "The user has no app: nothing to back up."
    backup=false
  elif [[ $status != 0 ]]; then
    fail "the backup failed. Nothing was deleted"
  fi
fi
if $backup; then
  # kubectl exec can cut the stream and still succeed.
  gzip -t "$file.part" || fail "the backup is damaged. Nothing was deleted"
  tar -tzf "$file.part" >"$file.list" || fail "the backup is damaged. Nothing was deleted"
  grep -qx "workspace/workspace/$name/HEAD" "$file.list" || fail "the backup has no repository. Nothing was deleted"
  mv "$file.part" "$file"
  echo "Saved $file ($(du -h "$file" | cut -f1))"
fi

# Deletes what the user has in OpenWhisk through its API, so that the controller
# also forgets its cached copies: a new user with the same name finds nothing.
delete_functions() {
  local ip auth kind list path status
  ip="$(ops get service controller -o 'jsonpath={.spec.clusterIP}:{.spec.ports[0].port}')" && [[ "$ip" == ?*:?* ]] || return 1
  auth="$(ops get whisksusers "$name" -o 'jsonpath={.spec.auth}')" && [[ -n "$auth" ]] || return 1
  # The credentials go to curl on stdin, never on its command line.
  whisk() { curl -sS -g -m 60 -K - -w '\n%{http_code}' "$@" <<<"user = \"$auth\""; }
  for kind in rules triggers actions packages; do
    # 200 is the most a list can have: again until it is empty.
    for _ in {1..50}; do
      list="$(whisk "http://$ip/api/v1/namespaces/_/$kind?limit=200")" || return 1
      status="${list##*$'\n'}"
      if [[ "$status" == 401 ]]; then echo "OpenWhisk does not know $name: no functions to delete."; return 0; fi
      [[ "$status" == 200 ]] || { echo "listing the $kind: HTTP $status" >&2; return 1; }
      # An action in a package has the namespace "<name>/<package>".
      list="$(jq -r '.[] | ((.namespace | split("/")[1:]) + [.name]) | map(@uri) | join("/")' <<<"${list%$'\n'*}")" || return 1
      [[ -n "$list" ]] || continue 2
      while read -r path; do
        status="$(whisk -o /dev/null -X DELETE "http://$ip/api/v1/namespaces/_/$kind/$path")" || return 1
        status="${status##*$'\n'}"
        [[ "$status" == 200 || "$status" == 404 ]] || { echo "deleting $kind/$path: HTTP $status" >&2; return 1; }
        echo "  $kind/$path"
      done <<<"$list"
    done
    echo "the $kind are still there" >&2
    return 1
  done
}

again="Run util/delete-user.sh $name again to go on"
if $user; then
  echo "Removing the functions..."
  delete_functions || fail "the functions were not removed. $again"
fi
echo "Removing the OpenServerless user and its data..."
ops delete whisksusers "$name" --ignore-not-found --timeout=300s || fail "the user was not removed. $again"
echo "Removing the container and its volume..."
users delete deployment "$app" --ignore-not-found --cascade=foreground --timeout=180s || fail "the container was not removed. $again"
users delete service,secret,pvc "$app" --ignore-not-found --timeout=180s || fail "the volume was not removed. $again"
echo "Removing the leftovers in CouchDB..."
ops exec deployment/trugw-cleaner -- /trugw clean "$name" || fail "CouchDB was not cleaned. $again"
echo "Removing the account..."
kube -n trustant-gateway exec deployment/trugw -- /trugw forget "$name" || fail "the account was not removed. $again"

unchecked="$name was removed, but the final check failed"
left="$(users get deployments,pods,services,secrets,pvc -l "trustant.ai/user=$name" -o name)" || fail "$unchecked"
others="$(ops get whisksusers,ingresses -o name)" || fail "$unchecked"
left+=" $(grep -E "/$name(-|\$)" <<<"$others" || true)"
left+=" $(postgres "select 'database ' || datname from pg_database where datname in ('$name', '${name}_ferretdb')")" || fail "$unchecked"
left="$(xargs <<<"$left")"
[[ -z "$left" ]] || fail "still there: $left"
echo "$name was removed. The email and the name can be used again now."
