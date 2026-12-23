# Issue #343: Plan / Design / Build modes, with a Designs tab

## Context

The issue asks for a selector on the chat line, before the text box:

- **Plan** only writes the plan of the application.
- **Design** makes designs, shown in a Designs tab.
- **Build** implements the app, from designs selected in that tab, a Figma link, or images.

Today the chat has no modes and sends text only (`send()` in `main/acp/web/ChatApp.tsx`).

**Why not in Figma.** Only clients in Figma's catalog can draw through its MCP
server, and its REST API cannot draw. A Trustant plugin for Figma was built and
tried; it did not work for the user, needs the desktop app and a manual setup,
and was removed (it is in the history of this branch, commit `1aa7dfb`). The
designs are shown in Trustant instead. Reading a Figma link in Build stays.

## Decisions

- The selector appears for **managed Pi only**: the restrictions are enforced in Pi's Trustant extension, which Hermes and custom agents do not load.
- Default is **Build**, which behaves as today. The choice is remembered per app in the browser.
- Template (notebook) steps and the first-launch bootstrap always run in Build. `!command` is unchanged.
- Plans go to `plans/<slug>.md` and designs to `design/<id>/design.json`. Both are normal app files, saved in git.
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

## Phase 3: Design mode and the Designs tab

A **page** is `design/<id>/design.json`; the **designs** on it are its screens.

1. **Design tool**, `trustant_design_save` in `extensions/trustant-runtime.ts`:
   adds or replaces the given screens of a page, one per call, so that a long
   answer cannot lose them all; `removeScreens` drops some. Every save is a new
   revision. Errors name the bad field. When the model stops at its output
   limit, the chat says whether anything was saved. Fields given one level off
   (a `gap` beside its `layout`) are moved, not refused. With Thinking at its
   default, Design asks a model known to think for low thinking, or it drafts
   whole screens there and saves nothing; a chosen level is respected.
2. **`GET /api/designs/<app>`** (new `main/designs.go`, session required): every
   page with its designs, newest first. `ETag` / `If-None-Match`, since the tab
   asks every 3 seconds while it is shown.
3. **Designs tab** (`web/app.html`, new `web/js/designs-tab.js`), after Code:
   - Each page is a section with its designs as thumbnails, drawn from the
     format by the browser. Designs appear while Design mode saves them.
   - Clicking one opens it large: previous and next, fit or full size, and the
     `linkTo` links work.
   - A checkbox on each design and on each page. **Use in Build** opens the
     chat, selects Build, and attaches the selection.
4. **Chat** (`main/acp`): `+` lists the pages with a checkbox for each design.
   A page attached again replaces its earlier attachment. After Design saves, a
   card offers **View designs** and **Add to context**.
5. **Safety.** A `design.json` can come from a pulled repository: files are
   opened with `os.Root` and links are not followed; the renderer uses only
   checked numbers, colours and names, text as text, and svg as an image, which
   cannot run scripts or load anything.

## Specs and process

- `util/ghlogin.sh` is **missing** from this checkout. `gh` can read the repo, but check it can write before starting.
- Issue #343 already exists: keep the original request in its body and add this plan below. Write the same plan to `spec/343-figma-modes.md`.
- Update `spec/pi.md`, `spec/trustant-pi-runtime.md`, `spec/2a-config.md`, `spec/authentication.md`, `main/acp/SPEC.md`, and the table in `AGENTS.md`.
- PRs for `main/acp` and the top level, with the comment listing them and `close #343`. No push to plugin repositories.

## Verification

- **`main/acp`** (vitest): the policy table per mode, including `bash`, symlinks, `..` and unknown tools; mode fixed during a turn; templates always Build; attachment limits; link parsing; token never in output; design validation.
- **`main`** (`go test ./...`): token file mode and redaction; `input` in the Pi models; designs listing, path traversal and links, `ETag`.
- **In the VM** (`./run.sh`, on the FQDN), with a real model:
  1. Plan: ask for an app. Only `plans/*.md` changes in `git status`.
  2. Build: attach an image, then a Figma link, and check the result resembles them. Repeat with a model without vision.
  3. Design: ask for two pages of designs, view them large in the Designs tab, then select some in Build and implement them.
  4. Hermes: no selector, chat works as before.
  5. Check the composer in light and dark themes and at narrow width.

## Implementation status

All three phases are implemented. Notes:

- Attachments are for messages in the chat line only. Running an ad-hoc step
  again uses Build and its text, without the attachments.
- Designs are attached as text (the format below), so they also work with models
  that do not accept images.
- The "In the VM" checks with Hermes and with a real Figma token and link are
  still to be done by hand.

### Design format

`design/<id>/design.json`: `{version: 1, id, name, revision, updatedAt,
screens}`. `designProblem` in `main/acp/extensions/trustant-runtime.ts` is the
definition and `main/web/js/designs-tab.js` draws it: change them together.
Limits: 9 designs on a page, 1500 nodes, 16 levels, 1 MB. A `layout` is a
flexbox; a design taller than its `height` is shown whole.

### Messages between the chat and the app page

| Message | From | Does |
|---|---|---|
| `{type: "trustant-open-designs", page}` | chat | Shows the Designs tab at that page |
| `{type: "trustant-use-designs", selection: [{page, designs: [id]}]}` | app page | Selects Build and attaches the designs |

Each side accepts them only from the other's window.
