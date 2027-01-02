# Gateway: choose the starter from the link (try.trustant.ai/?truerp)

## Context

`https://try.trustant.ai` opens Claude's dialog with the connector `https://try.trustant.ai/mcp`, and the user's
pod always makes its app from `trustable-ai/trureact`. We want links that start from another starter:
`https://try.trustant.ai/?truerp` must give an app made from `trustable-ai/truerp`, as fast as trureact does.

Decisions:

- `util/starters.txt` lists the starters, one name per line, each being `trustable-ai/<name>`. The first is the
  default: `trureact`, so a plain `try.trustant.ai` behaves as today. Now: `trureact`, `trufatt` (`truerp`, in the examples below, was replaced).
- An unknown name in the home page link gives the default.
- One app per email stays. Whoever already has an app keeps it, and the connect page says so.

## How the starter travels

| Step | trureact (default) | truerp |
|---|---|---|
| Link | `/` or `/?trureact` | `/?truerp` |
| Connector URL | `/mcp` | `/mcp/truerp` |
| OAuth `resource` | `<base>/mcp` | `<base>/mcp/truerp` |
| Pod setting | `TRUSTANT_HOSTED_STARTER=trustable-ai/trureact` | `=trustable-ai/truerp` |

The starter is in the **path** of the connector, not in a query (`/mcp?starter=truerp`): the path is part of the
OAuth resource that the client sends to the connect page, the only place where we learn it before creating the app.
Clients may treat a query differently. A client that sends no `resource` gets the default.

## Changes

### 1. Gateway (`cmd/trugw/`)

- `main.go`: `Config.Starters` from the env `STARTERS` (comma separated, names `^[a-z][a-z0-9-]*$`, default `trureact`,
  an invalid list is fatal). For each starter register `/mcp/<name>` and its
  `/.well-known/oauth-protected-resource/mcp/<name>`, with its own `Resource` and `ResourceMetadataURL`, plus
  `/.well-known/oauth-authorization-server/mcp/<name>`. `/mcp` stays as it is. All go to the same `handleMCP`,
  which already rewrites the path to `/mcp` for the pod (`pods.go`). Any other `/mcp/...` stays a 404.
- `pages.go`: `GET /{$}` takes the first query key that is a listed starter (others, such as `utm_source`, are
  ignored) and `claudeLink(starter)` makes the connector URL.
- `oauth.go`: `validResource` also accepts `<base>/mcp/<listed name>`; new `starterOf(resource)`. The page's
  hidden `resource` field already carries it and is validated again at each step.
- `pages/connect.html`: the email form also sends `resource`; `handleEmail` validates it and passes the starter to
  `startLogin`.
- `accounts.go`, `store.go`: `login.starter`; `register` sets the new `Account.Starter` (`json:"starter,omitempty"`,
  empty in old accounts = `trureact`). A retry after a failed creation keeps the starter.
- Existing app: when the login ends on an account that was already there with another starter, `/connect/progress`
  answers with a message and the page shows it above the Confirm button: "You already have an app, made from
  trureact: it is the one that opens." It is shown only after the code is proven, so it reveals nothing about an email.
- `cluster.go`: `TRUSTANT_HOSTED_STARTER` in the pod's Secret.
- `mail.go`, `notify.go`: the starter in the registration notices to the operators.

### 2. Hosted mode (`main/`)

- `hosted.go`: `hostedConfig.Starter` from `TRUSTANT_HOSTED_STARTER`; missing = `mcpDefaultStarter` (pods made before
  this), not matching `repoPattern` = fatal. `createHostedApp` clones that starter, from its copy in the image or
  else from GitHub, and sets its public `origin`.
- `starterseed.go`: the image has one directory per starter, `/opt/trustant/starters/<name>/`.
  `unpackStarterModules` uses the one whose `package.json` and `package-lock.json` are the same as the app's.
- `mcpapps.go`: the "creating ... from ..." progress text names the real starter in hosted mode.
- Trustant Desktop does not change: its default stays `trureact`.

### 3. Image (`image/`, `util/`)

- `image/image.sh`: reads `../util/starters.txt` (blank lines and `#` comments skipped), resolves each commit with
  `git ls-remote`, and passes `STARTERS="trureact=<sha> truerp=<sha>"` in place of `TRUREACT_REF`. A name without a
  repository stops the build.
- `image/Dockerfile`: the starter layer loops over `STARTERS` and does for each what it does now for trureact. About
  70 MB more for each starter.
- `util/setup-gateway.sh` and `cmd/trugw/k8s/gateway.yaml`: `STARTERS` env of the gateway, from `util/starters.txt`.
- Commit `util/starters.txt` (now untracked).

A starter added to the list needs a full `setup-gateway.sh`. With `--skip-build` it works too, but its apps are
cloned from GitHub and run `npm install` (about two minutes).

### 4. Docs

`spec/311-trugw-gateway.md`, `spec/373-gateway-registration.md`, `spec/build.md`, `AGENTS.md` (`util/starters.txt` and
the link), and `spec/<issue>-gateway-starters.md` with this plan.

## Branch

A new issue, with its branch on top of `issue-367` (PR #381, still open), which changes the same `image/Dockerfile` and
`image/image.sh`.

## Verification

- `cd cmd/trugw && go test ./...`, new tests: the home page with `?truerp`, an unknown name and `?utm_source=x`; the 401
  of `/mcp/truerp` and its metadata; `/mcp/unknown` is 404; a full sign-in with the resource `/mcp/truerp` creates the
  account and the pod with truerp; an existing trureact account keeps its app and gets the message; no `resource` gives
  the default; an old `state.json` without `starter` loads.
- `cd main && go test ./...`: hosted config with, without and with a bad starter; clone and dependencies from the right
  directory (extends `starterseed_test.go`); Dockerfile and `image.sh` content; `setup_gateway_script_test.go` for `STARTERS`.
- Build the image, then check in it that both `/opt/trustant/starters/*/node_modules.tgz` exist.
- On the gateway server, after `setup-gateway.sh`: open `https://try.trustant.ai/?truerp` with a new email in Claude and
  check that the app is truerp, ready in about the same time as trureact, and that no `npm install` is in the pod's log.
  Then the plain link with another new email gives trureact. Claude's real dialog with a `/mcp/<name>` address can only
  be checked here.

## Implementation notes

- Done as planned, stacked on `issue-367`.
- The message about an existing app is computed when the page asks for the progress of a finished sign-in, by comparing the
  starter of the link with the one of the account. So it also shows when two pages with different starters create one app.
- `hotfix.sh` does not add the starters to an older image: see [build.md](build.md).
- Checked: all the Go and node tests; the starter layer alone, built over the current image as the user `trustant` (both
  starters present, truerp cloned from the image, its dependencies unpacked in 2.3 s).
- Not checked yet: the full image, and the real sign-in from Claude with `/mcp/truerp` on the gateway server.
