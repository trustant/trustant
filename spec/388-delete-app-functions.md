# Deleting an app leaves its functions, and a new app with the same name gets them (#388)

## What happens

Deleting an app does not delete its deployed functions. If an app with the same name is created later, the old functions are in it, although they are not in its code.

Steps to reproduce:

1. Create an app, for example `myapptest`, and launch it.
2. Add a function that is not in the starter, for example `v1/old`, and let it deploy.
3. Delete the app from the app list.
4. Create a new app, again named `myapptest`, from the same starter, and launch it.
5. Open `http://myapptest.miniops.me/api/my/v1/old`, or run `ops action list`.

Expected: the new app has only the functions of its starter.

Actual: `v1/old` is still there. It is listed with the functions of the new app, and it can be called if it is public.

The buckets and the databases of the old app are deleted correctly. Only the functions stay, with the parameters they were deployed with.

Found with a truagent app: an agent of the deleted app came back as a tab in the new one. Reproduced also without the UI, with `ops admin adduser`, a function, `ops admin deleteuser` and `ops admin adduser` again. Trustant v1.1.0, local VM on macOS.

## Why

- `handleDeleteRepo` only runs `ops admin deleteuser` ([`main/repo.go:691`](https://github.com/trustant/trustant/blob/44e7cde1b2602e3d0f28143185c8dd2be500b3dd/main/repo.go#L691)).
- That deletes the account, the buckets, the databases and the ingresses, but not the functions, which stay in CouchDB under the name of the app. A new account with the same name finds them there.
- The gateway already handles this with `trugw cleaner` ([`cmd/trugw/cleaner.go`](https://github.com/trustant/trustant/blob/44e7cde1b2602e3d0f28143185c8dd2be500b3dd/cmd/trugw/cleaner.go#L17-L22)). Trustant itself has nothing similar.

## Fix

- `DELETE /api/repo`: before `ops admin deleteuser`, delete the functions and the packages of the app through the API, with the key of its own account (`whiskuser/<name>`, `.spec.auth`), so that it does not depend on which app is logged in.
- Not `ops ide undeploy`: it needs the workbench of the app, which can be missing.
- If a function cannot be deleted, log it and continue, as it is done now for the account.
- `spec/2-repo.md`: add the step to `DELETE /api/repo`.
- A test that the functions are deleted before the account.

Apps deleted before this fix still have their functions in CouchDB. To decide: should creating an app also remove what it finds under its name?

## Done

- `deleteUserFunctions` (`main/repo.go`) deletes the functions, then the packages, with the key of the user.
- It is called by `deleteWhiskUser` (`main/mcpapps.go`), now used by `DELETE /api/repo` too. So a leftover `mcpapp` user, removed when `mcpapp` is created again (#331), also loses its functions.
- Tests: `main/repo_delete_test.go`.

Not done: functions of apps deleted before this fix stay in CouchDB, and still appear in a new app with the same name.
