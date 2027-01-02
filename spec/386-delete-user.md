# util/delete-user.sh: back up a gateway user's app, then remove the user

## Context

Today a user of try.trustant.ai is removed with `kubectl delete whisksusers <name>`; within two minutes the gateway notices and
deletes pod, volume and CouchDB leftovers. The app's files are lost, and nobody is asked. Wanted: the gateway removes nothing by itself; a script saves
the app first, then removes the user and every leftover, so that the user can be created again.

## Behaviour

`util/delete-user.sh <name> [-y]`, on the gateway server. Without a name it only lists:

- **the users**: name, creation time, age, and whether the container is running or asleep;
- **the removed users that left something behind**, and what: container, volume, account of the gateway, functions, activations or
  reserved name in CouchDB, PostgreSQL database. An account the gateway is still removing is not one. If one of the
  sources cannot be read the script fails, so that "nothing left" is never a guess. When they were removed is not recorded anywhere.

The list works with an older gateway too. With a name:

1. **Checks**: the name is valid, it is a user of this gateway (or what is left of one), and the running gateway has the new commands
   (otherwise it stops before touching anything and says to run `setup-gateway.sh`). It shows what will be deleted and asks to type the name (`-y` skips).
2. **Backup**: starts the pod if it is asleep (replicas 1, waits for it), then `tar` through `kubectl exec` into
   `backup/users/<name>-<timestamp>.tar.gz`: the app's git repository (`workspace/workspace/<name>`) and its checkout
   (`workbench/<name>`, unsaved changes and `.env` included, `node_modules` excluded). Written as `.part`, checked (`gzip -t`, repository
   present), then renamed; mode 600, folder 700 (created with sudo when `backup` is a link to a disk of root), `/backup` (a folder or a link to another disk) in `.gitignore`. **If the backup fails, nothing is deleted.**
3. **Removal**, in this order: the functions (rules, triggers, actions, packages), one by one through the API of OpenWhisk with the credentials of the user, so that the controller also drops its cached copies; the `WhiskUser` (the operator removes PostgreSQL, FerretDB, Redis, Milvus, buckets and routes; the script waits);
   deployment, service, secret and volume `u-<name>`; the CouchDB leftovers; the gateway's account.
4. **Final check**: lists anything left with that name, and exits with an error if there is something.

If it stops half way, running it again continues: missing objects are skipped, and the backup already made is kept.

**The user may already be gone** (deleted with `kubectl`): the script removes whatever is left, wherever it is. The app is still saved first when
its volume is there; when the container is gone or does not start, the volume is read on the server's disk. With no volume, or no app in it, there is nothing to
back up and the removal goes on.

- **The email and the name are free at once.** Until now a name rested 10 minutes, because OpenWhisk's controller caches the
  functions for some minutes. Now they are deleted first, through its API, which also empties the cache. Only a user already deleted
  by other means (`kubectl`) can leave old functions in the cache for some minutes.
- **The backup holds the app's files, not its data**: the rows in PostgreSQL, the Redis keys, the Milvus vectors and the bucket files are deleted.

## Changes

- `util/delete-user.sh`: new, in the style of `util/log-gateway.sh`. `util/deluser.sh` (the dev VM's) stays as it is.
- `cmd/trugw` (its image has no shell, so the script calls the binary with `kubectl exec`):
  - `main.go`, `accounts.go`: the periodic `watch` is removed. A user deleted with `kubectl` alone is no longer cleaned up.
    `cleanup`/`remove` stay: they undo failed creations and go on with a removal that failed. One `remove` runs at a time, so a late one cannot delete a new user with the same name.
  - `trugw clean <name>`, in the cleaner's pod: the existing `cleaner.clean` with its checks (valid name, user gone). The CouchDB
    credentials stay in that pod.
  - `trugw forget <name>`, in the gateway's pod: asks the running gateway, on a listener on `127.0.0.1:8081` only, to put the account in
    `removing` (`store.setState`). It refuses while the `WhiskUser` exists. The user's agent is told that the account was removed, as today.
  - `mail.go`: the operator mails give `util/delete-user.sh <name>` as the removal command.
- `spec/373-gateway-registration.md` ("Removal by hand"), `spec/311-trugw-gateway.md`, `AGENTS.md`, and `spec/<issue>-delete-user.md` with this plan.

## Branch

A new issue, with its branch on top of `issue-384` (PR #385, still open).

## As built

- The script knows that the gateway has the new commands from the annotation `trustant.ai/delete-user` on the deployments `trugw` and
  `trugw-cleaner` (`k8s/gateway.yaml`). It cannot try them: an older `trugw` ignores its arguments and would start a second gateway. The new one
  refuses a command it does not know.
- An existing `WhiskUser` that has no app on the gateway is refused: it is not one of its users.
- The final check covers the cluster objects and the PostgreSQL databases; Redis, Milvus and the buckets are left to the operator.
- Checked: Go tests (`trugw`, and the script on a fake cluster, `main/delete_user_script_test.go`); the `tar` command in the real image.
- Not checked yet: a real removal on the server, which needs the new gateway installed.

## Verification

- `cd cmd/trugw && go test ./...`: a missing `WhiskUser` alone removes nothing; `forget` refuses an existing user, blocks access, frees the email and the
  name at once, and reports a removal that failed; the internal listener is not reachable from the public handler; `clean` refuses an existing user.
- `cd main && go test ./...`: the script run with a fake `kubectl`: order of the steps, nothing deleted when the backup fails or the
  confirmation is wrong, second run after an interruption.
- On this server, after `setup-gateway.sh` (it puts the branch live, so only when you say so): create a test user, delete it with the script, open the archive, check that CouchDB
  and the cluster hold nothing, and register again at once. No existing user is touched.
