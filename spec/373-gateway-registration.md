# trugw: connect from Claude with an email and an activation code

## Context

Until #311 the user met an OAuth page asking for name, email and password, and everything was removed after one day. Now the
user gives **only the email**, proves it with a **code**, and the app is created while they wait. No user name and no password.
Accounts are removed only by hand, after contacting the users.

(A first version of this issue, live for a few hours, had a form for an iframe and mailed a personal `/mcp/<key>` address. It was
replaced by this one at the user's request.)

## Before release (yours)

The privacy policy is a page of the gateway, `/privacy` (`pages/privacy.html`): the text of the Nuvolaris policy, August 2026, with a section 12 on this
service, January 2027 (#392).

## Flow

**1. `https://try.trustant.ai`** redirects to Claude's own dialog for a new connector, with the name Trustant and the address
`https://try.trustant.ai/mcp` filled in. The website's button "Try full-stack in Claude" does the same and needs no change.

**2. Connect**, in Claude, opens our page (`/oauth/authorize`): a full page with the trustant.ai logo, the form and,
below it, the animation of the website's home page that shows what can be done, in its four parts (build full-stack apps
with Claude, code privately with local AI, deploy on your own servers, keep control of your code and data).

**3. Email**, with the two required boxes, terms of use (`/terms`) and privacy policy, which open in a new window. **Send me the
activation code** mails 6 digits.

**4. The code.** Only when it is right is the app created: a progress bar follows the real steps, account and app (about half a
minute). "Send a new code" and "Change email" are there. If the creation fails, "Try again" needs no new code.

**5. Confirm and return to Claude**: the button ends the sign-in and Claude is connected.

**Coming back** with the same email and a new code finds the same app, with no creation.

The title is "Build for FREE a Full Stack App in Claude". Next to the form (below it on a phone) a card says "Free hosting for 30 days"
and "Get the Developer Kit to keep the app, and more:" (your app is hosted while the subscription is active; you can build multiple
apps at the same time, privately, on your PC; you can use local AI to build your apps; you can publish them on your own server); the
link opens `https://trustant.ai/?buy=developer`. The animation is below both, as wide as the page's column. The logo is centred.
After the four parts of the animation there is a fifth entry, **Pricing**: a link that opens `https://trustant.ai/pricing/` in a
new tab. The page has no price table of its own.

**The mail** has the look of the website's mails, with the code in the subject and in a large box, what to do next (enter
the code, confirm, ask **Show Trustant app** in a new chat, build what you want), the Developer Kit, and:

> **Your app is kept free of charge for 30 days.** Buy the Developer Kit subscription (€99/year) to keep the app and additionally get to:
> build multiple apps on your machine; use local AI to build apps; package your apps to publish them on your own servers.
> Buy it with this same email: your app is kept, and stays published, as long as your subscription is active.
>
> *This account is for testing only, and must not be used for illegal purposes.*

The terms, the Deploy bar (with a link to buy) and the agent's instructions say the same. These are texts only: removing accounts
after 30 days, and keeping those with a subscription, is done by hand.

**The walkthrough.** Claude proposes "I have the Trustant plugin. Please walk me through what it can do.": the MCP instructions
now say near their start, and `app_show` says in its description, to show the Trustant app first.

**The app is ready in seconds**: `trureact` is cloned and installed in the image ([build.md](build.md)), so a new pod only copies
the repository and unpacks the dependencies.

**Deploy**: the last button of the Trustant view puts the app online at `https://<user>.try.trustant.ai` and shows the address as
a large link ([22-mcpserver.md](22-mcpserver.md) §6a). It replaces the text "Drag a tab to the right or bottom edge to dock it".

**When the account is removed the user is told**, at the end of `util/delete-user.sh`. An open Trustant view
covers itself with "You are disconnected", the reason and how to connect again; in the chat, every Trustant tool answers the same
to the agent. This lasts as long as the last access token, one hour at most; then Claude itself asks to connect again. Their
tokens reach nobody's app meanwhile, not even that of a new user with the same name (`cmd/trugw/gone.go`).

## Terms page (`/terms`)

A normal full page. First the text above about the 30 free days and the subscription, then the rules: development, testing and demonstration only; at most 1 GB, over it the app can be suspended and the data in excess removed without notice (text only: nothing measures it); no backups with free hosting; GDPR compliance is up to the user; no harm, hacking or illegal purposes; removed after 30 days without notice, or at any
time if the terms are broken; kept while a Developer Kit subscription (€99/year) bought with the same email is active; we may contact you.

## Names

- From the part of the email before the @: lowercase, letters and digits, starting with a letter, padded with `app` to the
  6 characters minimum as today, cut at 16. If taken, append the first free of 1, 2, 3, 4…
- **One app per email**, whether it comes from Claude or from a customization ([392-custom-request.md](392-custom-request.md)), whose app its owner opens from Claude with the same email. An email is stored and compared in its normal form: lower case, without `+<tag>`, and for Gmail
  (`@googlemail.com` becomes `@gmail.com`) without the dots before the `@`. Accounts stored before are normalised when the
  gateway starts; the `spec.email` of a `WhiskUser` object is normalised when compared. The activation code is mailed to
  the address as typed.
- The email of a known account signs in to its app. When no account is known but a `WhiskUser` object already has that
  email, **no activation code is sent**: the page says "there is already an account with this email", and the log names the
  user. The same check is repeated before the app is created.
- Taken means: an existing `WhiskUser` object, an account being created, or a reserved name. If OpenServerless still
  answers 409, the next number is tried. `used_names` is dropped.

## Removal by hand

```
util/delete-user.sh <name>
```

- The script (#386, [386-delete-user.md](386-delete-user.md)) saves the app's files in `backup/`, then deletes the user, the pod and its volume,
  the leftovers and the account: access refused, email free at once, name free at once. **The gateway removes nobody by
  itself**: a `WhiskUser` deleted with `kubectl` alone leaves everything else, until the script is run.
- **Leftovers**: deleting the object leaves the user's functions, activations and a deleted-user mark in CouchDB, and
  OpenServerless then refuses the name. This implements the cleaner planned in spec 311 §1a: `trugw cleaner`, same image,
  own deployment in `openserverless`, holding the CouchDB credentials, with the single operation "clean `<name>`". It
  refuses if the user still exists; a NetworkPolicy lets only the gateway call it. Failures are retried each minute.
  The gateway calls it to undo a failed creation; the script runs the same operation in the cleaner's pod, `trugw clean <name>`.
- The registration notice to `MAIL_NOTIFY` contains name, email, starter, app address and the removal command.
- When a registration is activated (right code, app created) the gateway also calls the website's notify function (`NOTIFY_URL`,
  default `https://trustant.ai/v1/notify`), which writes email, name, starter and app address to the operators' chat. A failure is only logged.
  The accesses are notified in the same way ([390-access-notification.md](390-access-notification.md)).

## How it works

- **OAuth 2.1** (`oauth.go`), as in #311: metadata, dynamic client registration with signed client ids, PKCE S256, one-use
  codes, rotating refresh tokens, only the callbacks of Claude, ChatGPT and the user's own machine. An access token lasts one hour,
  a refresh token 180 days from its last use. Only hashes of the tokens are stored. Removing a user stops them at once, but for the notice above.
- **A sign-in** (`login`, `accounts.go`) lives in memory under a random id that only its page knows, sent only in request bodies. It
  lasts one hour, its code 15 minutes and 5 tries (the same check as the customizations of #392). It is used once. After a gateway restart the page says to enter the email
  again.
- **Endpoints of the page**: `POST /connect/email`, `/connect/code`, `/connect/progress`, `/connect/confirm`, same origin only: the users'
  published pages are on subdomains. `/connect/confirm` validates the OAuth request again.
- **No page can be framed** (`frame-ancestors 'none'`). The page has no `form-action` in its CSP: browsers would apply it to
  the redirect to Claude too, and block it.
- **The starter** (#382) is in the connector's path (`/mcp/truerp`), so it comes in the OAuth `resource`. `/connect/email` keeps it in the
  sign-in, and a new account in `starter`. Who already has an app from another starter keeps it, and the page says so when it is
  ready, after the code: the answer to an email still reveals nothing.
- **Limits per hour**: 5 codes to one email, 10 per address, 200 in all; then 3 apps created per address and 20 in all, and
  100 accounts. When full, the page says so and `MAIL_NOTIFY` gets one mail.
- **The answer to an email** is the same whether or not it has an account.
- **The animation** (`static/tour.js`, `static/tour/*.webp`) is a copy of the website's player, scenes and images
  (`static/js/main.js`, specs 150-152 of `trustant/website`): a change there must be copied here. With "reduced motion" it moves
  only by hand.
- **Accounts already there** keep their app: their owner connects again with email and code. The personal `/mcp/<key>`
  addresses no longer work.

## Notes

- **A removed name is free at once**, like the email (it rested 10 minutes until #386). `util/delete-user.sh` first
  deletes the functions through OpenWhisk's API, so that the controller does not keep them in its cache.
- **A failed creation** is undone in the same way, so trying again gives the same name.
- **Reserved names** are exact names. Until #311 every name containing `trustant` was refused.
- The CouchDB databases have the prefix `openserverless_`; the CouchDB secret has a hash in its name, so
  `setup-gateway.sh` reads it from the CouchDB StatefulSet at each run.
- **The published app's link** is large and clickable in the PUBLISH tab, in the publish dialog of the web UI, and in the answer
  of `app_publish` on this server, which has no publish view.

## Verification

Checked: all the tests, with the whole flow through the go-sdk's own OAuth client and a fake cluster; the page in Chromium at
1440 and 390 px, wrong code, creation, confirmation and redirect included; the mail in Chromium; the purge on a real CouchDB 2.3.

Not yet checked: this version on the server, the connection from claude.ai (in particular how long Claude waits for the return
from our page), and the mail in real mail clients.
