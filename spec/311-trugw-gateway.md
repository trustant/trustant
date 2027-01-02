# trugw, the Trustant gateway: public multi-user MCP server over HTTPS

**Registration, sign-in, removal and the mails were reworked in issue #373: [373-gateway-registration.md](373-gateway-registration.md) describes them.** There is no
password or automatic removal any more. This file describes the rest.

## Context

Today `trumcp` is a stdio bridge on the user's own machine, talking to their own
Trustant VM. We want `https://try.trustant.ai` to be a public server: anyone adds
it to Claude as a connector, registers, gets an app made from `trureact`, and
builds it from their own Claude with nothing to install.

The obstacle: `main/mcp*.go` serves **one app**, with one global `ops` login
(`~/.ops`), one init and one set of proxied MCP servers. Public users also run
their own code on the server (`npm install`, `vite build`).

**Decisions taken with the user**

- One k3s pod per user. A new program, `trugw` (`cmd/trugw/`, own Dockerfile), is the
  gateway in front of the pods. `trumcp` stays the stdio bridge it is today.
- App files live on the server, edited through the existing MCP tools.
- The user proves the email with the code mailed to it, and only then the app is created (#373).
- Mail goes through Fastmail, with an API token. Nobody is in Cc; `info@trustant.ai`
  gets a separate notice of each registration.
- Applications are for testing only. They are removed by hand, after contacting the users (#373).
- The cluster is the Trustant Serverless one (`truserverless`, domain `miniops.me`). It is
  published with the proxy that the `trulicense` command of that package sets up
  (`sciabarracom/easylife`, `trulicense/proxy.go`), plus the Let's Encrypt certificate.
- `util/setup-gateway.sh <domain> <fastmail-token> <sender>` builds both images, loads them in k3s and installs
  everything, including the certificate renewal.

## What the user sees

1. `https://try.trustant.ai` opens Claude with the connector filled in. **Connect** opens our page: email, activation code,
   creation of the app, return to Claude: [373-gateway-registration.md](373-gateway-registration.md).
   `https://try.trustant.ai/?<starter>` does the same with another starter for the new app
   ([382-gateway-starters.md](382-gateway-starters.md)).
2. `app_show`, file editing and function deploys work on that user's one app; there is
   no app list.
3. `app_publish` puts the frontend, until then visible only through `app_show`, online at
   `https://<user>.try.trustant.ai`.

**Look.** Every page wears the trustant.ai look (the website's "Terracotta theme"):
dark only, ground `#100c0a`, cards `#1c1512`, text `#f0e9e4`/`#c2b3a8`, the burnt
orange `#e2703a` for buttons (dark ink `#17100c` on it), links and the active tab,
Inter, 8–16px radii. The terms page starts with the Trustant logo (`logo-trustant.png`,
inverted as on the website), linking to `https://trustant.ai`. The logo and
`InterVariable.woff2` are embedded in `trugw` (`cmd/trugw/static/`, with the Inter
OFL licence) and served at `/static/` (no directory listing); the page CSP allows
`font-src 'self'`. No remote font service.

## Architecture

```
Claude --HTTPS :443--> Traefik: Ingress for <domain> and *.<domain>, with the certificate
                         '--> nginx proxy (as trulicense-proxy)
                                |- try.trustant.ai          --> trugw
                                |    |- /                        opens Claude's connector dialog (/terms: terms of use, /privacy: privacy policy)
                                |    |- /oauth/*, /connect/*     sign-in: email, code, creation
                                |    |- /mcp, /mcp/<starter>      token -> user -> that user's pod /mcp
                                |    |- /custom                   a customized mobifatt from an email and a description (#392)
                                |    '- creates users, pods, volumes; sends mail
                                |- s3.try.trustant.ai       --> SeaweedFS, Host unchanged (S3 signs it)
                                |- trustant. truacp. vite.  --> 404, never forwarded
                                '- <user>.try.trustant.ai   --> Traefik, as <user>.miniops.me
user pod = the Trustant image in hosted mode, one app, own ~/.ops, own volume
```

TLS ends at Traefik, which keeps ports 80 and 443; behind it everything is HTTP inside
the cluster.

### 1. Gateway: `cmd/trugw/` (new Go module, like `cmd/trumcp/`)

Standard library plus the go-sdk (`auth`, `oauthex`), at the version pinned in `main/go.mod`.
`cmd/trugw/Dockerfile` builds a small image of its own, holding only the binary: users are
created over HTTP (below), so it needs neither the `ops` CLI nor an admin kubeconfig.

- **Sign-in (OAuth), accounts, names and the removal**: [373-gateway-registration.md](373-gateway-registration.md). One JSON file on the gateway's volume, written
  atomically, single replica.
- **User name** = app name = OpenServerless user: `^[a-z][a-z0-9]{5,19}$`.
- **Creation**: `POST /system/api/v1/users`, the OpenServerless provisioning API that
  `trulicense` enables, with a random password that nobody sees. It
  answers before the user is ready, so the gateway waits for it; then Secret, volume and pod. A failure undoes what was
  created and is shown on the page.
- **`/mcp`**: streaming reverse proxy. It sends the pod's own token, never the user's,
  and starts a sleeping pod and waits for it. Pods idle for 30 minutes stop; the volume stays.
  A pod counts as started only when it answers through its Service: Kubernetes reports it
  ready some seconds before the network policy lets the gateway in.
- **Mail**: Fastmail's JMAP API over HTTPS (`https://api.fastmail.com/jmap/session`), with
  `net/http` only: an API token does not work for SMTP. Settings: `FASTMAIL_TOKEN`, `MAIL_FROM`,
  `MAIL_NOTIFY` (default `info@trustant.ai`).
  - **To the user**, from `MAIL_FROM`, no Cc: the activation code, see [373-gateway-registration.md](373-gateway-registration.md).
  - **To `MAIL_NOTIFY`**, one mail per registration: user name, email, time, app address and the command that removes
    it. Never the code. If it fails it is logged, and the registration goes on.
  - The token is a secret: never logged, never in a user pod.

### 1a. A removed user's name can be used again

Done in #373 with `trugw cleaner`: [373-gateway-registration.md](373-gateway-registration.md).

### 1b. The tool `disable` and the log

The gateway adds the tool `disable` to those of the user's pod: it turns the cloud tools off for the connection, when
the user has Trustant Desktop too. `util/log-gateway.sh` follows the log and shows when it happens. See
[379-cloud-disable.md](379-cloud-disable.md).

### 1c. Customizations: `/custom`

An app changed by Pi from a description, without Claude, and mailed to the person: [392-custom-request.md](392-custom-request.md).
It adds to the gateway a second, internal port, 8082 (Service `trugw`, never behind the proxy), and short-lived pods, `app=trustant-custom`, in
`trustant-users`.

### 2. Hosted mode in the Trustant server (`main/`, `TRUSTANT_HOSTED=1`)

- Only `/mcp` and `/api/v1/init` are served: no UI, no terminal, no other `/api`.
- The app, its starter (`TRUSTANT_HOSTED_STARTER`, `trustable-ai/trureact` when missing) and its
  OpenServerless password come from the pod's Secret. The pod has
  **no kubeconfig**, so `handleRepo` (`repo.go`) and `ensureAppAccount` (`launch.go`)
  skip `kubeget`/`adduser`. The clone step is factored out of `handleRepo` and reused.
- Both workspace **and workbench** are on the volume: in the normal image the
  workbench is wiped at restart, which would lose unsaved work when a pod sleeps.
- Tools left out: `apps_list` and the other app tools, Git push, and the publish **view**
  with its tools (`license_set`, `publish_provision`, `publish_run`, ...). Kept:
  `app_show`, `app_env`, `app_api`, `app_code`, `app_status`, `app_save`, `app_publish` (below),
  `publish_status`, files, actions, data browsers, proxied servers.
- The app is shown in the tabbed workbench view (`ui://trustant/workbench.html`, #322),
  **without its PUBLISH tab**: `view_page` refuses that page and the MCP instructions do not
  name it.
- The MCP instructions and `app_status` say that the app is for testing and can be removed at any time.
- The MCP instructions drop `apps_list` and the license text, and say that `app_publish`
  makes the app public.
- `miniops.me` resolves to `127.0.0.1` inside pods, so the pod gets host aliases sending
  `miniops.me`, `<user>.miniops.me`, `s3.` and `stream.` to Traefik.
- Links shown to the user use the public name (`https://<user>.try.trustant.ai`).
- `mcpNotReady` waits at most 200 s instead of 10 minutes: Claude cuts calls at 240 s.
- **All tools are listed from the first second.** Codex ignores `list_changed`: it keeps the list
  it reads when it connects, which is right after sign-up, about two minutes before the app's own
  MCP servers (`openserverless__*`, `postgres__*`, ...) are up. A new pod has no tool cache, and an
  idle pod loses it, because it is not on the volume. So:
  - the binary embeds that catalog (`main/mcptools.json`, tool metadata only), and in hosted mode
    the stub tools come from it, overridden by what the live servers last exposed;
  - in hosted mode a stub that is called waits for init and for its server, at most 200 s in all,
    then forwards the call. It answers with an error only when the server failed or the time is over;
  - the MCP instructions and `openserverless-instructions.md` name the action tools in full
    (`openserverless__action_new`, `openserverless__action_add_postgresql`, ...);
  - tests: a fresh hosted server lists `openserverless__action_new` before init ends; a stub call
    waits and is forwarded; the catalog has every tool of `main/mcp/spec.md`.

**Publish.** `app_publish` puts the frontend at `https://<user>.try.trustant.ai`, on the
user's own OpenServerless space. The functions are already live there, because each one is
deployed when written.

- There is no license, host or password to ask for, so it takes no arguments, opens no
  view. The call itself publishes, waits for the end and returns the URL of the published
  app, `{app, state: "done", url}`, or the error. Its `message` asks the agent to show the link as a large clickable heading.
- It runs `ops ide deploy` in the app's folder, as the app's user: functions, frontend
  build, upload to the web bucket. It does not use `/api/publish/remote`, so the license
  check does not apply on this server.
- It reuses the background job `mcpPublishJob` (`mcppublish.go`) and `runOps`/`asMCPApp`
  (`mcpdeploy.go`). `asMCPApp` refuses to run during a publish job, so its login and
  locking part is split out for the job to call.
- `ops ide deploy` ignores the exit code of the frontend build and uploads the old files.
  The job reads `build process exited with code N` from the output and fails when N is not 0.
- Only when a publish takes more than 200 s (Claude cuts calls at 240 s) it answers
  `state: "running"`; the publish goes on, and `publish_status` returns the same URL at the end.

### 2a. Apps with a real backend, and no endless loader

Found with Codex on 2026-12-20: asked for a to-do list, it wrote only frontend files, with the tasks in
`localStorage` and `packages/` empty. No instruction forbids it. The APP tab is a sandboxed frame without
`allow-same-origin`, where touching `localStorage` throws: React unmounted the page, nothing was drawn and the tab
stayed on "App initializing…". Reproduced in Chromium with the app's bundle.

1. **Instructions: every app uses backend functions.** Stated in the MCP instructions (`mcpBody` in
   `mcpserver.go`, because an agent may not open the resources), `openserverless-instructions.md`,
   `app-agents.md` and `openserverless-contract.md`:
   - An app that keeps data is full stack: create the API functions first (public `v1` actions, with
     `openserverless__action_new`), then the frontend that calls them with `fetch("/api/my/v1/<name>")`.
   - **PostgreSQL instead of the browser's database** (IndexedDB, WebSQL): everything the user creates or
     edits (tasks, notes, orders) goes in tables created by a `setup` action, connected with
     `openserverless__action_add_postgresql`.
   - **Redis instead of `localStorage` and `sessionStorage`**: preferences, drafts, cached values, sessions,
     read and written by a function connected with `openserverless__action_add_redis`.
   - The browser keeps only the opaque login token, as the authentication rules already say. Data belonging to
     one user needs a login: without it, every visitor shares the same rows and keys.
   - Exception: the user explicitly asks for an app without a backend.
2. **Check.** Frontend code that uses `localStorage`, `sessionStorage` or `indexedDB` for anything but the login
   token is reported, naming the file and what to use instead: an error in `check_trustant_frontend.sh` and in
   `react_validate`, and a warning in the result of `app_show`, which agents without a shell always call.
3. **No crash.** When the browser blocks `localStorage` or `sessionStorage`, `mcpapp-shim.js` puts an in-memory
   one in its place, for libraries that use it. It is lost when the tab reloads. Where storage works, and in the
   published app, nothing changes.
4. **Errors are visible.** An app that fails before drawing anything shows its error in the APP tab instead of the
   loader. The shim (`mcpapp-shim.js`) writes it in the page, so it also works after a live reload and in flat mode,
   and `mcpview-workbench.html` is unchanged: Reload is the button of the tab bar.
5. **Tests.** The rules are in all four texts; the check on the to-do app above, on a token-only app and on a full
   stack app; the shim with storage blocked and working; an app that throws at start. By hand: ask Codex for a
   to-do list on a new app, and see functions, a table and the app drawn.
6. **Rollout (not done yet, by choice of the user, who tests from scratch).** `util/build.sh --k3s`; new user pods
   take the new image, existing ones when restarted on it. Apps already built get no backend by
   themselves: the user asks the agent to move their data to PostgreSQL.

### 3. Isolation

- The gateway lives in `trustant-gateway`, the user pods in `trustant-users`, so the
  gateway's secrets are out of reach of its own role on the user pods. User pods are non-root, no service account
  token, no privilege escalation, CPU and memory limits (1 CPU, 2 GB by default).
- NetworkPolicy: in, only from the gateway; out, only DNS, the apihost, the
  OpenServerless data services (5432, 6379, 19530, 9000) and the internet. Not the Kubernetes
  API, other user pods, private addresses or the node's own public address.
- The **throwaway pods** of the customizations (#392) have a policy of their own, `custom-pods`: in, nothing; out, only port 8082 of the gateway, where they find the
  AI and the npm registry. No internet, no DNS, no service of the cluster, no volume and no Secret.
- The gateway never runs user code and has no admin credentials: the provisioning token,
  plus a narrow role to manage the objects in `trustant-users` and to list and delete
  OpenServerless users (the provisioning API cannot delete). The CouchDB credentials are only in `trugw cleaner`.
- **The Trustant UI is not installed on this server.** It needs its own installation
  (`ops truinst trustant deploy`), which nothing here runs: the only Trustant pods are the
  users' ones, in hosted mode, which serve MCP and no UI or terminal.

### 4. Abuse limits

Nothing is created before the email is proven, but emails are cheap, so:

- at most 5 codes mailed per hour to one person, 10 per address and 200 in total;
- at most 3 apps created per hour per address and 20 in total, and 100 accounts (configurable);
- at most 20 pods running at once (configurable); beyond that a clear "try later";
- nothing is removed automatically: when the 100 accounts are taken the page says so, and `MAIL_NOTIFY` gets one mail.

### 5. Images: `util/build.sh --k3s`

A new mode that builds the Trustant image for the host architecture and loads it into
the local k3s, ready to use.

- It does **not** deploy the normal UI, write `opsroot.json`, touch git tags or commit,
  all of which `--build` does.
- It works with Docker and nerdctl, reusing `image/runtime.sh` and the existing import
  step, and records the tag it built for `setup-gateway.sh`.
- Loaded images are pinned in containerd. They exist in no registry, so if k3s removed
  them to free disk space, sleeping users could not start again.

### 6. Installation: `util/setup-gateway.sh <domain> [<fastmail-token> <sender>]`

Run on the k3s server, for example
`util/setup-gateway.sh try.trustant.ai <fastmail-token> noreply@trustant.ai`. It can be
run again at any time.

The token and the sender are saved in `/etc/trustant/gateway.env` (root, mode 0600), so later
runs need only the domain; giving them again replaces them. When they are neither given nor
saved, the script asks for them, without showing the token; without a terminal it stops.

The cluster comes first, with `./start.sh -i`: it installs the `truserverless` package,
`trumcp` and the tools this script needs (jq, Go, Docker, Node), waits for the cluster and ends (see [start.md](start.md)). The help of `setup-gateway.sh` recommends it, and
so do its errors when k3s or OpenServerless is missing.

1. **Check**: k3s and OpenServerless are running; `/etc/letsencrypt/live/<domain>/` exists (otherwise it
   says to run `util/setup-ssl.sh`); Fastmail accepts the token, the token can
   write and send mail, and the sender is one of the account's identities (checked before
   saving, with the token passed to `curl` through stdin); the Trustant UI is not
   installed (a safety check: if someone did install it, port 443 would expose it).
2. **Build and load both images**: Trustant with `util/build.sh --k3s`, and `trugw` from
   `cmd/trugw/Dockerfile`. `--skip-build` reuses the images already loaded.
3. **Secrets**: the Let's Encrypt certificate as a TLS secret, the Fastmail settings, and the
   provisioning token `openserverless-user-provisioning-token`. An existing token is
   reused, never replaced: `trulicense` may have given it to someone.
4. **Gateway**: applies `cmd/trugw/k8s/gateway.yaml` (namespaces `trustant-gateway` and
   `trustant-users`, Deployment, volume, RBAC, NetworkPolicy).
   - Traefik gets `externalTrafficPolicy: Local` through a `HelmChartConfig`: otherwise every
     caller has the cluster's address and the limit per address cannot work (the gateway then
     applies the global limits only). A `HelmChartConfig` of somebody else is left alone, with
     a warning.
   - Other settings (`MAIL_NOTIFY`, `IDLE`, `MAX_ACCOUNTS`, `MAX_PODS`,
     `SIGNUPS_PER_ADDRESS`, `SIGNUPS_PER_HOUR`, `POD_CPU`, `POD_MEMORY`, and the `CUSTOM_*` of #392) can be added by hand to
     `/etc/trustant/gateway.env`; a new run applies them.
   - The AI of the customizations is in `ANTHROPIC_BASE_URL`, `ANTHROPIC_MODEL` and `ANTHROPIC_API_KEY` of `main/.env`: checked with one small call, then stored in the gateway's Secret.
     Without it the installation goes on and `/custom` answers 503.
5. **Proxy**: applies `cmd/trugw/k8s/proxy.yaml`, modelled on `trulicense/proxy.go`: the
   same nginx settings (websockets, 1 GB bodies, no buffering, 600 s timeouts), Service and
   Traefik Ingress for `<domain>` and `*.<domain>`. The differences are the `tls` section
   with the certificate, `<domain>` going to `trugw` instead of `miniops.me`, and the 404s.
   - It has its own name, so it can live next to `trulicense-proxy`. If `trulicense` already
     publishes the same domain the script stops, because the two would conflict.
   - **Firewall**: the package has none without the Trustant UI, so the script installs one
     as a k3s drop-in, in the style of `blockports.conf` in `easylife`. It drops
     only the cluster's own ports (80, 6443, 10250, the node ports 30000-32767 and VXLAN,
     8472/udp) from outside, on IPv4 and IPv6, also after a restart. The node ports expose
     CouchDB, Redis and the registry. Only new connections are dropped: answers to the pods'
     own connections may use those port numbers. Another LoadBalancer service (such as
     `apihost-proxy` on 8080) is not closed, and the script warns about it. **SSH is never touched**, whatever port it uses, and 443 stays open.
     The cluster is administered over SSH. The firewall goes in **before**
     the proxy, and a failure stops the installation.
6. **Renewal**: installs `/usr/local/sbin/trustant-renew-cert` and a daily line in root's
   crontab. The job runs `certbot renew`; when the certificate has changed it updates the
   TLS secret and restarts the gateway and the proxy. When it has not, it restarts
   nothing, because a restart cuts the users' MCP sessions.
   - The script is a root-owned copy, so root never runs a file from the checkout.
   - It replaces the crontab line that `util/setup-ssl.sh` installed.

**`util/setup-ssl.sh` no longer touches the crontab.** It only creates the DNS entries
and the first certificate; its tests and `spec/309-setup-ssl.md` change with it.

Manifests stay in this repo, so `oplugins-truinst` is not touched or pushed.

## Order of work

One issue and one branch, a commit for each step:

1. Checks on a real cluster, before writing code: an app reached over HTTPS through
   the proxy; the provisioning API answering; the firewall closing the
   cluster ports while SSH and 443 stay open; `ops ide login` and deploy from a pod
   without kubeconfig, including the upload to the web bucket; the published page opening at
   `https://<user>.<domain>` with `/api/my` working; NetworkPolicy enforced. A surprise here updates this plan.
2. Hosted mode in `main/`.
3. Gateway: OAuth and accounts, then pods and proxy, then home page and mail.
4. `build.sh --k3s`, the `trugw` image, manifests, `setup-gateway.sh`, renewal job, and
   the crontab removed from `setup-ssl.sh`.
5. Specs: this file, `spec/22-mcpserver.md`, `spec/build.md`, `spec/309-setup-ssl.md`,
   `AGENTS.md`.

## Out of scope

Publishing to another server and Git push from hosted accounts, more than one app per user, an admin
page, CAPTCHA, more than one server node. The default k3s storage does not enforce
volume size, so disk use must be watched.

## Verification

(As first built; #373 replaced the parts on passwords, activation and removal: [373-gateway-registration.md](373-gateway-registration.md).)

- Go tests (`cmd/trugw`, `main`): the full OAuth flow with the SDK's own client;
  PKCE, redirect and refresh-reuse failures; name proposal and simultaneous sign-ups;
  no token before activation; token of user A never reaches pod B; undo on failure;
  removal after 24 hours, activated or not, with retry, and the same email
  registering again; hosted tool list (no `apps_list`, no publish view tools) and refused routes; the hosted
  workbench view has every tab but PUBLISH; hosted
  `app_publish` asks for no license, and a failed build is a failed publish; the normal
  mode's tools are unchanged. Cluster and Fastmail are faked;
  no mail has a Cc; the activation mail has the one-day notice and the trustant.ai link; one
  registration sends one notice, with no link in it.
- Script tests, in the style of `main/setup_ssl_script_test.go`: `build.sh --k3s` leaves
  git and `opsroot.json` alone; `setup-gateway.sh` stops at each failed check,
  never prints the token and reuses the saved one; the renewal
  job restarts nothing when the certificate is unchanged.
- The existing `trumcp` and `main` tests still pass.
- From outside: SSH and 443 open, 80, 6443, 10250 and 30000-32767 closed, also after a reboot;
  `trustant.try.trustant.ai` gives 404, and
  `<user>.try.trustant.ai` has a valid certificate.
- On the cluster, with two accounts: from A's pod, B's pod, the Kubernetes API and
  the gateway's files are unreachable; a sleeping pod wakes with unsaved files intact.
- End to end on `try.trustant.ai`: home page, Add to Claude, sign-up, mail, activation,
  then "change the title and show the app" in claude.ai; the same from Claude Code.
  Then "publish": the new title is at `https://<user>.try.trustant.ai` in a browser with no session.
- Needed from the user for this: access to the server, a Fastmail API token with the
  Email and Email submission permissions, and the sender address.

## Implementation notes

Deviations and findings, all included in the text above:

- The gateway has its own namespace, `trustant-gateway`; the firewall also closes the node
  ports and VXLAN; Traefik gets `externalTrafficPolicy: Local`.
- OAuth client ids are signed and stateless: registrations use no storage.
- Rebased on the tabbed workbench view (#322), which came after this plan: hosted mode hides
  its PUBLISH tab. Not yet checked on the cluster.
- The ENV tab (#353), which also came later, is kept in hosted mode: a save redeploys the
  functions. `app_publish` deploys with the development values; the production ones are not used.
- `app_version`, which an open app view polls, neither wakes a pod nor keeps it awake.
- User pods get the DNS search domain `openserverless.svc.cluster.local` (the Redis URL has the
  bare service name).
- `FASTMAIL_SESSION` overrides the Fastmail address, for tests with a fake server.
- A running user pod takes 0.6 to 0.9 GB: on a 16 GB server set `MAX_PODS=10` in
  `/etc/trustant/gateway.env`.

Checked on the cluster, without a public address and with a fake Fastmail: sign-up, mails,
activation, tokens, function deploy, `app_show`, `app_publish` and the published page, a failed
build, isolation of the pods, sleep and wake with unsaved files, removal. Still to check:
`setup-gateway.sh` itself, HTTPS, the firewall from outside and after a reboot, real mail, and
the connection from claude.ai.
- Found with Codex on 2026-12-20: it connected 87 s before the init of a new pod ended and kept a tool list
  without `openserverless__action_new`. Fixed with the embedded catalog and the waiting stubs (§2).
  Pods created before an image with the fix is installed keep the old behavior.
- The ChatGPT animation was checked without a browser: its script against a stub page, and each step's
  window and spot drawn from the screenshot's pixels. `trugw` embeds its static files by name
  (`pages.go`): a new one must be added there.
