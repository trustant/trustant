# Default values for variables: `NAME=?value` in .env.dist

## Context

`.env.dist` can only say which shared variable fills an app's variable. A starter cannot ship a value to start with, so
its first launch stops and asks for every variable; on the gateway, where there is no popup, the app would never be ready.

We add `NAME=?value`: a variable with a default. The Env form gets a **Default** column that writes it, and launching a
starter gives each such variable its default.

## Behaviour

| Line | Meaning |
|---|---|
| `NAME=`, `NAME=OTHER`, `NAME=*__X` | as today: taken from the shared pool |
| `NAME=?value` | not an import: the default is `value` |
| `NAME=?` | optional variable, empty by default: never asked for |

- **Launch** (UI, MCP and gateway): a variable with a default and no development value gets the default as its development
  value, in the app's configuration and so in `.env`. It is not pending and no popup opens.
- A development value already there is never replaced, also when the default changes later.
- **Publishing**: the default does not count as a production value. The publish popup asks, with the default already typed
  in, and it is stored as the production value on confirm. The publish on the gateway does not change: it has no production values.
- **The default is public**: `.env.dist` is committed and pushed. Both forms say so: "Saved in the repository: no passwords."
- A default of the form `${{X}}` is refused in the form, and ignored in a file (the variable is then asked for): a cloned
  starter must not take a shared secret without the user's confirmation.

## Changes

### Server (`main/`)

- `bind.go`
  - `EnvBinding` gets `Default` and `HasDefault`; `parseEnvDistBindings` recognises `?` (the value is all the rest of the line,
    one pair of surrounding quotes removed). `writeEnvDistBindings` writes it back.
  - `resolveOneImport`: with a default, the development value, else the default; never pending.
  - `resolveOneProductionImport`: with a default and no production value, pending with the new field `default` in
    `ImportResolution`; an empty default is not pending. It is not written in `.env.production` before the confirm.
  - New `initEnvDefaults(app)`: stores the defaults of the variables without a development value in `apps.<name>.development`.
  - New `setEnvDistDefaults(app, defaults)`: adds, changes or removes only the `?` lines, keeps every other line and
    the comments, then `commitEnvDist` (`gitignore.go`), as the Import tab does.
  - `saveImportBindings` (Import tab, which rewrites the file): keeps the `?` lines, refuses a name that has one and a pattern that
    starts with `?`. The Import tab does not list variables with a default.
- `launch.go`, `prepareWorkbench`: `initEnvDefaults` before `generateAppEnvFiles`, both on a new checkout and on a reused one. MCP and
  hosted init go through here too.
- `configure.go`: `EnvVar.default_value`; `appEnvConfig` fills it, and does not mark these rows as imported.
  `saveAppEnvVars` writes the defaults and then the values. A row with a default and no development value gets the default;
  a deleted row loses its line in `.env.dist` too. Everything is validated before anything is written.
- `mcpenv.go`: `default_value` in `env_get` and `env_save`. A client that does not send the field leaves the defaults as they are.

An app never launched has no checkout to write to, so there the Default column is read-only (`defaults_editable: false`).

### Forms

- `mcpview-env.html` (Env tab, in the workbench and in the MCP view) and `web/js/envtable.js` with `web/appconfig.html` (Env page):
  the column **Default** before Development. A row is valid with a default only. Imported and fixed rows have none.
- The "missing variables" dialog of `applist.html` uses the same table: the column is optional and stays off there.
- `web/js/bind.js` (`ImportResolver`) and the publish view `mcpview-publish.html`: the field starts with the default.

### Docs

`spec/19-import.md`, `spec/2a-config.md`, `spec/353-env-tab.md`, `spec/22-mcpserver.md`, `spec/4-launch.md`, and `spec/<issue>-env-defaults.md` with this plan.

## Branch

A new issue, with its branch on top of `issue-382` (PR #383, still open).

## Verification

- `cd main && go test ./...`, new tests: parsing and writing back (`?`, `=` and `#` in the value, quotes, comments kept); launch gives
  the default, keeps an existing value and does not stop; `${{X}}` is ignored; production is pending with the default; saving from
  the Env form adds, changes and removes the line and commits it; the Import tab keeps defaults; an unknown or old client loses nothing;
  hosted init of a starter with a `.env.dist`.
- `node --test tests/*.test.mjs`: the Default column in `env-view.test.mjs`, the default typed in the publish popup.
- In the VM: an app from a repository with `GREETING=?hello` starts with no popup and `.env` has it; a new variable with a default
  in the Env tab appears in `.env.dist` and in the last commit; publishing asks for it with `hello` typed in.

## Implementation notes

- As planned, but for the MCP publish view: it has no field for the missing variables, only a message, which now says to set
  the production value in the ENV tab (imported variables are still resolved by publishing once from the Trustant UI).
- `setup_gateway_script_test.go` uses its own list of starters: it depended on what `util/starters.txt` holds.
- Checked with the Go and node tests only. Not checked: the forms in a browser, a launch and a publish on a cluster.
