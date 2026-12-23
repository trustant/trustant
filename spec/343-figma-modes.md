# Issue #343: Plan / Design / Build modes, with Figma prototypes

## Context

The issue asks for a selector on the chat line, before the text box:

- **Plan** only writes the plan of the application.
- **Design** makes a prototype in Figma.
- **Build** implements the app, from Figma prototypes made in the session, a Figma link, or images.

Today the chat has no modes and sends text only (`send()` in `main/acp/web/ChatApp.tsx`).

**Figma constraint.** Only clients in Figma's catalog can use its remote MCP server, and the REST API cannot create blank files or draw. Decision: ship a **Trustant Figma plugin** that draws what the agent designs.

**Difference from the issue:** the user opens a new Figma file and runs the plugin there; Trustant cannot create the file.

## Decisions

- The selector appears for **managed Pi only**: the restrictions are enforced in Pi's Trustant extension, which Hermes and custom agents do not load.
- Default is **Build**, which behaves as today. The choice is remembered per app in the browser.
- Template (notebook) steps and the first-launch bootstrap always run in Build. `!command` is unchanged.
- Plans go to `plans/<slug>.md` and prototypes to `design/<id>/`. Both are normal app files, saved in git.
- One issue, one branch (`issue-343` here and in `main/acp`), three phases, each testable alone.

## Phase 1: selector and Plan mode (`main/acp`)

1. **UI**, `web/ChatApp.tsx`, `web/styles.css`: a `HeaderSelect` as first element of `footer.composer`, disabled while a turn runs. Preference helpers go in `web/session-config.ts`, next to the Thinking ones.
2. **Transport**, `web/transport.ts`, `server/protocol.ts`, `server/routes.ts`: optional `mode` on `POST /api/session/prompt`; missing means `build`, unknown is refused.
3. **Host**, `server/session-host.ts`: write the mode to a private state file before the prompt, as `setPiThinking` does (atomic rename), and pass its path to Pi as `TRUSTANT_MODE_FILE`. Refuse a prompt with a different mode while another is open.
4. **Enforcement**, `extensions/trustant-runtime.ts`:
   - Read the mode in `before_agent_start`, keep it for the whole turn, and add a mode section to the system prompt.
   - New `managedModeBlockReason()`, called first in the `tool_call` hook. It is an allowlist, so unknown tools are blocked.

| Mode | Allowed |
|---|---|
| Plan | `read`/`grep`/`find`/`ls`, runtime status, MCP discovery (no MCP calls), `write`/`edit` of `plans/*.md` |
| Design | Same reads, `trustant_design_save` (phase 3) |
| Build | As today |

   - `bash` is blocked in Plan and Design. Path checks resolve symlinks and `..`. The existing secret-file checks still apply.
   - A missing state file means Build; an unreadable or invalid one blocks changes.
5. Build's prompt section tells Pi to follow the relevant `plans/*.md` when the user refers to a plan.

## Phase 2: Build with images and Figma links

1. **Attachments UI** (`web/ChatApp.tsx`, new `web/AttachmentPicker.tsx`): in Build, a `+` button beside the selector with **Image** (also paste and drop), **Figma link** and **Session prototype** (enabled in phase 3). Attachments show as removable chips and thumbnails, in the sent turn too.
   - Limits as in `src/ui/InputArea.tsx`: 10 attachments, 5 MB per image; PNG, JPEG, WebP, GIF. Also cap the request size in `server/index.ts` `readBody`.
   - `pi-acp` already forwards ACP `image` blocks, so it needs no change.
   - Pinning a turn as a template step keeps its text only; the UI says so.
2. **Vision models** (`main/configure.go`): `buildPiModels` never declares image input. Add optional `vision` to `ModelLimits`, filled from Ollama's reported capabilities or the provider catalog, with a checkbox in `web/configure.html` for the rest. Emit `"input": ["text","image"]` when true. Without vision, the UI refuses images with a clear message; Figma content is sent as text only.
3. **Figma token** (`main/configure.go`, `web/configure.html`): a personal access token with `file_content:read`, stored like the notebook GitHub token (`updateNotebookGitHubToken`): 0600, write-only in the UI, set/clear, never in the workbench.
   - TruACP gets only the file path, strips it from the agent's environment, and adds the token to its redaction list. The extension blocks reading the file.
4. **Link import** (new `main/acp/server/figma.ts`, `POST /api/figma/import`):
   - Accept only `https://www.figma.com/(design|file|proto)/<key>` with an optional `node-id`. Call only `api.figma.com`; download renders over HTTPS with size and time limits, without the token.
   - Read `/v1/files/:key/nodes` and `/v1/images/:key`. With no `node-id`, list the top-level frames to choose from.
   - Reduce nodes to layout, text, colours, fonts and component names, with a size cap, and attach that text plus the PNG. Mark it as untrusted design data, not instructions.
   - Clear messages for: no token, no access, rate limit, file too large.

## Phase 3: Design mode and the Figma plugin

**Start with a spike.** From Figma desktop, check that a development plugin can call Trustant over plain `http` at `trustant.miniops.me`, on ports 80 and 8910. Browsers may block this as mixed content or local network access. If blocked, use the plugin's file import/export (step 4) as the main path and update the plan.

1. **Design tool** (`extensions/trustant-runtime.ts`): `trustant_design_save` validates and writes `design/<id>/design.json`. The format is small and versioned: screens, auto-layout frames, text, rectangles, ellipses, inline SVG, colours, and click links between screens. Limit nodes and size; errors name the bad field so the agent can fix it. Saving an existing id makes a new revision.
2. **Bridge** (new `main/figma.go`, routes in `main/main.go`):
   - `GET /api/figma/plugin.zip` (session required): the plugin, with this server's origin in the manifest's `allowedDomains`.
   - `POST /api/figma/pair` (session required): one-time code, 10 minutes, for one app.
   - `/api/v1/figma/{pair,designs,result}` for the plugin: exchange the code for a bearer token limited to that app's designs, list and fetch designs, send back results. Add these to `publicAuthPath` in `main/auth.go`, since they carry their own auth. They answer CORS `*` without cookies (the plugin's origin is `null`), limit pairing attempts, and check paths and sizes.
3. **Plugin** (new `main/figma-plugin/`: `manifest.json`, `code.js`, `ui.html`; plain JS, embedded in the binary): pair, choose a design, draw it on a new page, add the prototype links, export one PNG per screen, and send back the PNGs and node ids. A redraw makes a new page and never edits the user's work.
4. **Offline path:** the plugin can also open a `design.json` and export a result file that the user attaches in Build.
5. **Result:** saved as `design/<id>/result.json` and `design/<id>/<screen>.png`.
6. **UI:** after a save, the chat shows a card with "Open in Figma" (`https://www.figma.com/design/new`), "Get plugin", the pairing code and the state (waiting / drawn). In Build, **Session prototype** lists the designs of the current session first, then the app's others, and attaches `design.json` plus the PNGs. It works before drawing too, without PNGs.
   - TruACP reads `design/` directly. The app page (`web/app.html`) handles pairing and download, called by `postMessage` with an origin check, because those routes need its session.

## Specs and process

- `util/ghlogin.sh` is **missing** from this checkout. `gh` can read the repo, but check it can write before starting.
- Issue #343 already exists: keep the original request in its body and add this plan below. Write the same plan to `spec/343-figma-modes.md`.
- Update `spec/pi.md`, `spec/trustant-pi-runtime.md`, `spec/2a-config.md`, `spec/authentication.md`, `main/acp/SPEC.md`, and the table in `AGENTS.md`. Add `figma-plugin` to `exclude_dir` in `main/.air.toml`.
- PRs for `main/acp` and the top level, with the comment listing them and `close #343`. No push to plugin repositories.

## Verification

- **`main/acp`** (vitest): the policy table per mode, including `bash`, symlinks, `..` and unknown tools; mode fixed during a turn; templates always Build; attachment limits; link parsing; token never in output; design validation.
- **`main`** (`go test ./...`): token file mode and redaction; `input` in the Pi models; pairing expiry, single use and app isolation; CORS; path traversal; manifest origin.
- **In the VM** (`./run.sh`, on the FQDN), with a real model:
  1. Plan: ask for an app. Only `plans/*.md` changes in `git status`.
  2. Build: attach an image, then a Figma link, and check the result resembles them. Repeat with a model without vision.
  3. Design: ask for a two-screen prototype, draw it from Figma desktop, click through it, then select it in Build and implement it.
  4. Hermes: no selector, chat works as before.
  5. Check the composer in light and dark themes and at narrow width.

## Limits

- Importing the plugin manifest needs the **Figma desktop app**. Publishing it to Figma Community is outside this issue.
- Official Figma MCP support, with automatic file creation, could follow if Figma accepts Trustant in its catalog.

## Implementation status

Phases 1, 2 and 3 are implemented. Differences from the plan above:

- **The spike was not run**: it needs the Figma desktop app. Both ways are
  shipped, the connection code and the file, so the plugin works either way.
  Drawing is tested against a stand-in for the Figma API, not in Figma.
- **Session prototype** lists all the app's prototypes, newest first. It does
  not separate the current session's from the others.
- A prototype is drawn on the current page when that page is empty, or when
  Figma allows no more pages (Starter files have three); then it goes to the
  right of the existing work. Otherwise it gets a new page.
- Attachments are for messages in the chat line only. Running an ad-hoc step
  again uses Build and its text, without the attachments.
- The "In the VM" checks with a real model, Hermes, and a real Figma token and
  link are still to be done by hand.

### Changes after the first use

- **Screens are saved one at a time.** Asked for the whole prototype in one
  call, a real model drafted it in its reasoning, hit its output limit twice and
  saved nothing. `trustant_design_save` now adds or replaces the given screens;
  `removeScreens` drops some; a link may name a screen saved later. All saves of
  a turn are one revision, marked `draft` until the turn ends.
- **The output limit is reported in the chat** in Design, saying whether any
  screen was saved. ACP reports that stop as a normal end.
- **The plugin draws by itself.** While its window is open and connected it
  looks every 3 seconds and draws the newest prototype once, when it is complete
  and not drawn. It remembers its connection (`figma.clientStorage`); a server
  restart still needs a new code.
- **The link goes to the chat** as a message, and to `url` in `result.json`,
  where the agent finds it when asked. It needs `figma.fileKey`
  (`enablePrivatePluginApi`); when Figma does not give it, the plugin asks for
  the link of the file.
- **Add to context** on the card attaches the prototype, drawn or not, and
  selects Build.

### Prototype format

`design/<id>/design.json`: `{version: 1, id, name, revision, draft?,
updatedAt, screens}`. `designProblem` in `main/acp/extensions/trustant-runtime.ts` is the
definition, and `main/figma-plugin/code.js` draws it: change them together.
Limits: 9 screens, 1500 nodes, 16 levels, 1 MB. `result.json` holds the drawn
`revision`; a prototype counts as drawn only when it equals the design's.

### Plugin API

| Route | Access | Does |
|---|---|---|
| `POST /api/figma/pair` `{name}` | session | One-time code for one app, 10 minutes; a new code replaces the old one |
| `GET /api/figma/plugin.zip` | session | The plugin, allowed to call only the origin it was downloaded from |
| `POST /api/v1/figma/pair` `{code}` | code | Bearer token for that app, 12 hours; 429 after 10 wrong codes in 10 minutes |
| `GET /api/v1/figma/designs[?id=]` | token | The app's prototypes with `drawn` and `draft`, or one `design.json`; 409 for a draft |
| `POST /api/v1/figma/result?id=` | token | `{revision, fileKey?, screens: [{id, nodeId, png}]}`; 409 when the prototype changed meanwhile or is a draft |

Codes and tokens are in memory: a server restart asks for a new code. The
`/api/v1/` routes answer CORS `*` without credentials, since a plugin's origin
is `null`. Files are opened with `os.Root`, and links are
replaced, never followed.
