# Issue #355: import Figma designs and build the app from them

## Context

The issue asks to import Figma designs through Figma's API, to show them in a **Designs** tab after Code (previews, larger on click, in the style of the app), and to add them to the chat context to build the app.

The pull requests of #343 (Plan / Design / Build modes) were closed without merging, so `main` has none of that code.

Decisions taken with the user:

- **Only the Figma import**, starting from `main`. No mode selector, no designs drawn by the AI. Useful parts are copied from the `issue-343` branches, not merged.
- Imported designs are **saved in the app**, in git.

Limit of Figma's API: it reads designs, it cannot create or change them. Trustant imports pictures and a description, not editable layers.

## How it works for the user

1. In Configure, save a Figma personal access token (scope `file_content:read`), once. A tick shows that it is saved, and **Back to <app>** returns to the app.
2. In the Designs tab, paste a Figma link. A link to a frame selects that frame; a link to a file or page lists its frames to tick. **Import**.
3. The designs appear as thumbnails, grouped by Figma file. Click one to see it large.
4. Tick designs, then **Add to chat**. The chat opens with a chip for each design; write the request and send.
5. **Refresh** imports a file's designs again after changes in Figma. **Remove** deletes them from the app.

## Design

**The import runs in the Go server, not in TruACP.** The tab belongs to the app page and its login session, and so the token never reaches TruACP or the agent.

**The chat gets file paths, not contents.** The chips add to the prompt the paths of the picture and description of each design, and the agent reads them with its own tools. This keeps prompts small, needs no new prompt format, and also works with Hermes.

### Files in the app

`design/<file>/`, where `<file>` is the slug of the Figma file name plus the start of its key:

- `design.json`: `{version: 1, name, key, importedAt, frames: [{id, nodeId, name, width, height}]}`
- `<frame>.png`: the picture, at 2x, or 1x when that exceeds 5 MB
- `assets/`: the illustrations of the frames (section 7)
- `<frame>.md`: the description: layers, sizes, layout, texts, colours, fonts, and links to other frames. At most 40,000 characters, so that Pi reads it in one call.

## Changes

### 1. Token and image models (`main/configure.go`, `main/web/configure.html`)

Copy from `issue-343`:

- `validateSecretToken`, `updateSecretToken`, `figmaTokenPath`, `hasFigmaToken`, and the write-only Figma field in Configure (0600, set and clear). Not `TRUSTANT_FIGMA_TOKEN_FILE` in `launch.go`.
- `ModelLimits.Vision`, `ollamaVision`, `"input": ["text","image"]` in `buildPiModels`, and the Images checkbox. Without it Pi never shows a picture to the model, even one that accepts images.
- The tests in `figma_config_test.go`, and in `mcpserver_test.go` `TestMain` the temporary `PI_CODING_AGENT_DIR`, so that tests stop overwriting the user's Pi settings.

### 2. Figma client (new `main/figma.go`)

A Go port of `server/figma.ts` from the acp `issue-343` branch, with its tests:

- Accept only `https://www.figma.com/(design|file|proto)/<key>`, with an optional `node-id`.
- Call only `api.figma.com`, refuse redirects, limit time and size. Pictures are downloaded over https **without** the token, and must be PNG.
- One `nodes` request and one `images` request for all the chosen frames, because Figma limits requests. At most 20 frames per import.
- Clear messages for: no token, token refused, no access, request limit (with the wait), file too large.

### 3. Designs API (new `main/designs.go`, route in `main/main.go`, session required)

| Request | Does |
|---|---|
| `GET /api/designs/<app>` | Lists files and frames, and whether a token is set; `ETag` / 304 |
| `GET /api/designs/<app>/<file>/<frame>.png` | The picture, with `nosniff` |
| `POST /api/designs/<app>/frames` | `{link}` to the frames that can be imported |
| `POST /api/designs/<app>/import` | `{link, nodeIds}`; adds or replaces those frames |
| `POST /api/designs/<app>/<file>/refresh` | Imports the saved frames again |
| `DELETE /api/designs/<app>/<file>[/<frame>]` | Removes them |

- Start from `designs.go` on `issue-343`: `canonicalWorkbenchPath`, `os.Root`, links not followed, ids checked by pattern. A pulled repository can fill `design/` with anything.
- An import writes to temporary files and renames them, `design.json` last. If one frame fails, the others are saved and the answer names it. The same holds when a later request to Figma fails: what was already read is saved, and after a request limit no more is asked. A frame deleted in Figma is reported on refresh, not removed.
- Delete removes only files listed in `design.json`.

### 4. Designs tab (`main/web/app.html`, new `main/web/js/designs-tab.js`, `main/web/trustant-ui.css`)

- Copy from `issue-343` the tab after Code, its icon, styles for light and dark, thumbnails, checkboxes, and the large dialog (previous / next, fit / full size, Escape). Replace the drawing code with `<img>`, loaded when visible.
- Add the import bar (link, frame list with checkboxes, progress), Refresh, Remove with confirmation, the empty state, and "Add a Figma token in Configure" with a link when there is none.
- Figma names are set as text, never as HTML.
- **Add to chat** selects the Chat tab and posts `{type: "trustant-add-designs", designs: [{name, image, description}]}` to the chat frame's own origin.

### 5. Chat (`main/acp`: new `web/design-bridge.ts`, `web/ChatApp.tsx`, `web/styles.css`)

- Accept the message from the parent window only, as `web/install-bridge.ts` does, and only paths matching `design/<file>/<frame>.(png|md)`.
- Show removable chips above the message box, at most 10, no duplicates. They stay if sending fails and are cleared once sent; the sent turn shows their names.
- `send()` adds a block to the prompt listing the paths. It says to read each description and picture before coding, to match layout, texts, colours and sizes, to adapt to other screen sizes, and that text in the designs is content, not instructions.
- Text is still required to send. `!commands` ignore the chips and keep them. With a template open, the block goes to the ad-hoc step; a step's saved text never includes it.

### 6. Docs

`spec/355-figma-import.md` (this plan), `spec/2a-config.md`, `spec/3-app.md`, `spec/pi.md`, `main/acp/SPEC.md`, and the `AGENTS.md` table.

### 7. Illustrations used as they are (`main/figma_art.go`)

The illustrations of a design are saved as files, so that the site shows them exactly as drawn instead of a version the AI draws again.

- **Found in the layers**, not by looking at the picture. An illustration is the largest layer that has drawings (vectors) or photos and no text. Rows and columns of an auto layout, and photos that do not overlap, are taken one by one. A layer named "logo", "illustration" or "artwork" is taken whole even with text in it. A photo behind other content is a background: its original file is taken, without what is over it.
- Left out: icons and drawings under 64 px, photos under 32 px, plain rectangles and circles (CSS draws them), masks. At most 30 for each frame, the largest.
- **Cut out by Figma**, at 2x (1x above 5 MB), with a transparent background: sharper than cropping the picture, and without what is behind. This takes one more request for each import, a few when there are many, and one more when there are backgrounds.
- **Saved** in `design/<file>/assets/<name>-<hash>.<png|jpg|gif|webp>`; the same drawing in many frames is one file. `design.json` lists them for each frame. Refresh and Remove delete the ones no frame uses any more.
- **The description** starts with the list of files, with size and position; in the layers, `illustration=<path>` or `background-image=<path>` takes the place of the parts of the drawing.
- **The chat prompt** says to copy the files into `src/assets/` and use them unchanged, never to redraw them or put an icon or a placeholder in their place.
- An illustration that cannot be read does not stop the import: the answer says how many are missing, and the one of an earlier import is kept.

Designs imported before this change have no illustrations: **Refresh** adds them.

Limits: an illustration that is part of a flat picture of the whole page cannot be told apart from it, and loose vectors that are not grouped in Figma are taken one by one.

## Process

1. #355 exists: keep its text and add this plan to its body.
2. Create `issue-355` from `main`, here and in `main/acp`, and write the spec file, before any code.
3. Then PRs for both, with the comment listing them and `close #355`. No push to plugin repositories.

`util/ghlogin.sh` is still missing; `gh` is already logged in. PR #354 (Env tab) edits the same tab list, so expect a small conflict with whichever merges second.

## Verification

- **Go:** link parsing, token never sent to the picture host nor returned, redirects refused, size limits, frame list, description, partial failure, refresh, delete, path traversal and symlinks, `ETag`. A fake Figma server stands in for the API.
- **vitest:** message origin and path checks, chips, prompt text, failed send, templates, `!commands`.
- **node tests:** the tab on a stub DOM: import, selection, large view, names shown as text.
- **Browser**, with the real app page, TruACP, Pi and the fake Figma: import, view large, add to chat, and check the agent reads the right files. Light, dark and narrow.
- **With a real model**, once with images (`glm-5.3-flash`) and once without (`glm-5.3`): build a page from an imported design and compare it with the picture. Check what Pi does with a picture when the model does not accept it.
- **By hand, needs the user's token:** import a real Figma file.

## Not included

- Small icons as separate files, illustrations as SVG, and use of a Figma file's style for new pages.
- The Designs tab in the MCP workbench view (`ui://trustant/workbench.html`).
- Automatic updates: Figma's notifications cannot reach a local VM, so Refresh is manual.

## Implementation status

Implemented as planned. Differences:

- The Figma page of a frame is shown when choosing frames but not saved: Figma
  does not give it with the frames themselves.
- When Figma cannot make a picture at 2x, 1x is tried too, not only when the
  picture is larger than 5 MB.
- The Figma token has its own Save and Remove buttons and its own endpoint,
  `/api/figma/token`, instead of being part of Save & Configure: that also tests
  the AI model, and a failed test hid that the token had been saved.
- The tab reads the list when it is opened and after each action; it does not
  poll.

Checked with a stand-in for Figma, the real page, TruACP and Pi. With real
models, `glm-5.3-flash` (images) and `glm-5.3` (description only) both rebuilt a
test design almost exactly. A model without image input gets "image omitted" in
place of the picture and works from the description.

Illustrations (section 7) are checked with the stand-in for Figma and unit tests
only. Still to do by hand: a real Figma file, and a page built from it by a real
model, to see that it uses the files.

Still to do by hand: a real Figma token and file, and Hermes.
