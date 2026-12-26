# trugw: small registration form for an iframe, personal connector by mail

## Context

Today `https://try.trustant.ai` shows how to add a generic connector; the user then meets an OAuth page asking for
name, email and password, and everything is removed after one day. New flow: a small form, embedded in trustant.ai, asks
**only the email**, creates the account while showing progress, and sends a mail with a button that adds a **personal
connector** to Claude. No user name, password or sign-in. Accounts are removed only by hand, after contacting the users.

## Before release (yours)

**`https://nuvolaris.io/privacy` returns 404 today.** The form links to it, so it must be online before deployment.

## Flow

**1. The form (`/`)**, small, for an iframe:

> **Try Building Full-Stack in Claude**
> Email [______________]
> ☐ I have read and accept the [terms of use]
> ☐ I have read and accept the [privacy policy]
> [ Create ]

- Both boxes are required, also checked by the server. The links (`/terms` and the Nuvolaris page) open in a new full
  window (`target="_blank" rel="noopener"`).
- Same look as trustant.ai: the gateway pages already use its colours, font and buttons (`pages/layout.html`); this page
  gets a compact layout without logo, card margins or page scroll, for 320 px width and 360 px height, error message included.

**2. Create** creates the account at once. The form is replaced, in the same space, by a **progress bar** that follows
the real steps: account, app, mail sent (about half a minute). A failure shows its message and the form again.

**3. At the end**: "Check your email to add Trustant to Claude."

**4. The mail**:

> Your Trustant app is ready.
> 1. **[ Click here to add Trustant to Claude ]** and confirm in Claude
> 2. In a new chat, ask: **Show Trustant app**
> 3. Then build what you want
>
> If the button does not work, add a custom connector named Trustant with this address: `https://try.trustant.ai/mcp/<key>`
>
> *This account is for testing only. It can be removed at any time without notice and must not be used for illegal
> purposes. Terms of use: https://try.trustant.ai/terms*

- The button opens Claude's own connector dialog, name and address filled in (the link `handleHome` builds today, with the
  personal address). It connects without a sign-in page.
- Registering again with the same email sends the same mail again: same app, same address.

## Terms page (`/terms`)

A normal full page: test use only; no harm, hacking or illegal purposes; may be removed at any time without notice,
generally within one week; we may contact you.

## Names

- From the part of the email before the @: lowercase, letters and digits, starting with a letter, padded with `app` to the
  6 characters minimum as today, cut at 16. If taken, append the first free of 1, 2, 3, 4…
- Taken means: an existing `whisksusers` object, an account being created, or a reserved name. If OpenServerless still
  answers 409, the next number is tried. `used_names` is dropped.

## Removal by hand

```
kubectl -n openserverless delete whisksuser <name>
```

- The gateway lists `whisksusers` every minute. When an active account's object is missing in **two successive successful
  lists**, it deletes the pod and volume, cleans the leftovers, then drops the account: address dead, name and email free.
  API errors never count as missing; accounts being created are skipped.
- **Leftovers**: deleting the object leaves the user's functions, activations and a deleted-user mark in CouchDB, and
  OpenServerless then refuses the name. This implements the cleaner planned in spec 311 §1a: `trugw cleaner`, same image,
  own deployment in `openserverless`, holding the CouchDB credentials, with the single operation "clean `<name>`". It
  refuses if the user still exists; a NetworkPolicy lets only the gateway call it. Failures are retried each minute.
- The registration notice to `MAIL_NOTIFY` contains name, email, app address and the removal command.

## Changes

- **`pages.go`, `pages/`**: new `home` (form, progress, end) and `terms`; `signin`, `wait`, `activate`, `forgot`, `reset`
  and the ChatGPT/Claude steps go. Progress is polled with a random registration id, not the user name. No cookies, which
  browsers block in iframes. The form page allows framing by `https://trustant.ai` and `https://www.trustant.ai`
  (`frame-ancestors`, setting `FRAME_ANCESTORS`); every other page still refuses it.
- **`oauth.go`**, its routes and metadata are removed, with passwords and sessions.
- **`main.go`, `pods.go`**: `/mcp/{key}` finds the account and proxies as today. An unknown key, and `/mcp` alone, answer
  404 with "register at …", never 401, which would start a sign-in in the client.
- **`accounts.go`, `store.go`**: registration, name choice, removal watch. `Account` gains `Key` (256 random bits) and the
  time the terms were accepted; it loses `Password` and `Removal`. Old accounts are not migrated (there are no user pods
  on the server now). The limits per address and per hour stay.
- **`mail.go`**: the mail above, with the look of the mails the website sends (`cloudflare/shop/mail.js` in `trustant/website`:
  dark header with the logo, orange line, white 600 px card, pill button, warm boxes), and the notice.
- **`cluster.go`, `k8s/gateway.yaml`**: list users (`list` added to the role), cleaner deployment, secret and policy.
- **`k8s/proxy.yaml`**: `access_log off` for the gateway host, since nginx logs full URLs by default.
- **`main/hosted.go`, `main/mcpserver.go`**: `TRUSTANT_REMOVAL` goes; the texts say it is a test service that may be
  removed at any time. **`cmd/trumcp`** masks the key when it prints a cloud URL.
- **`util/setup-gateway.sh`**: cleaner credentials, no `LIFETIME`.
- **Docs**: `spec/311-trugw-gateway.md`, `AGENTS.md`, and the new `spec/<n>-gateway-registration.md`.

The iframe tag itself goes in the trustant.ai website, which is another repository and is not part of this issue:

```html
<iframe src="https://try.trustant.ai/" title="Try Building Full-Stack in Claude" style="border:0;width:100%;max-width:26rem;height:360px"></iframe>
```

If it gets a `sandbox` attribute it needs `allow-scripts allow-forms allow-same-origin allow-popups
allow-popups-to-escape-sandbox`.

## Consequences to accept

- **False emails use resources.** The account is created before the email is proven real, and nothing is removed
  automatically. The limits (3 per address and 20 in total per hour) and `MAX_ACCOUNTS` (100) contain it. When full, the
  form says so and `MAIL_NOTIFY` gets one mail.
- **The address is the credential.** Whoever has it, or the mail, controls the app. It is stored readable in the gateway's
  private volume, like the pod tokens, so it can be sent again. It is never logged. Removing the user stops it.
- **A repeated email finishes at once**, so the form reveals that it is already registered.
- **ChatGPT is no longer explained**; its users can still add the address given in the mail.

## Issue and branch

New issue and `issue-<n>` from `main`, where all previous work is merged.

## Verification

- `go test ./...` in `cmd/trugw`: whole flow with the fake cluster; both boxes; framing allowed only for the form; progress
  and failure; mail content; same address on a second request; names (`bob`, taken → 1, 2, 3; 409 → next); two
  simultaneous registrations; unknown key → 404; removal after two lists, not after an API error or during creation;
  cleaner refuses an existing user and never touches `bob2/` when cleaning `bob`; limits; no key in logs.
- `go test ./...` in `main` and in `cmd/trumcp`.
- The form in a real iframe, at phone and desktop width.
- On this server, after your OK to redeploy: register with a real email, add the connector from the mail, "Show Trustant
  app", build something, check the nginx log has no key, delete the `whisksuser`, register again and get the same name with
  no old data.

## Implementation notes

Differences from the plan, and findings:

- **The mail look** was asked for during the implementation. The logo is loaded from `https://trustant.ai/img/`, as in the
  website's mails.
- **A removed name rests 10 minutes** before it is free: OpenWhisk's controller caches functions for some minutes, and a
  new user with the same name could meet the old ones. The address is dead, and the email free, at once.
- **A failed creation** is undone in the same way, so trying again at once with the same email gives the next number.
- **If only the mail fails** the account stays: the form says so, and sending it again mails the same address. At most 3
  repeated mails per hour.
- **Reserved names** are exact names. Until now every name containing `trustant` was refused, which left no name at all for an
  email such as `trustant.fan@…`.
- **Accounts of #311** found in `state.json` get a key instead of being lost: their users register again with the same
  email and receive the address. `used_names` is dropped without cleaning: some of those names belong to somebody else.
  A name OpenServerless still refuses only means the next number.
- The error log of nginx is off too for the gateway host: it shows the address of each failed request.
- The CouchDB databases have the prefix `openserverless_`; the CouchDB secret has a hash in its name, so
  `setup-gateway.sh` reads it from the CouchDB StatefulSet at each run.
- **The published app's link**, asked for during the implementation: large and clickable in the PUBLISH tab, in the publish
  dialog of the web UI, and in the answer of `app_publish` on this server, which has no publish view.
- **"Get the Developer Kit"** (use local AI, build on your desktop machine, publish on your own servers), asked for after the
  implementation: in the mail and on the form's last screen. It opens `https://trustant.ai/?buy=developer`, the website's home page
  with the Local AI Developer Kit dialog open.
- **The website must change with the deployment**: its "Try full-stack in Claude" button adds `https://try.trustant.ai/mcp`, which
  has no key and answers 404 now. It must open the form instead.

Checked: all the tests; the purge, deleted subject and more than 100 documents included, on a real CouchDB 2.3; the form in a
real iframe at 320 and 700 px, its progress, an error and the end; the mail and the terms page in Chromium. Not yet: anything
on the server (deployment, real mail, connection from claude.ai, removal), and the mail in real mail clients.
