# Web UI: the trustant.ai look (dark terracotta)

## Context
The local UI (`main/web/`) is light paper, azure accent, Work Sans from Google Fonts, with a
light/dark toggle in the workbench only. The trustant.ai website (`website/`, its
`static/css/trustant.css`) is **dark terracotta**: ground `#100c0a`, surface `#1c1512`
(hover `#241b17`), text `#f0e9e4` / `#c2b3a8` / `#a6968b`, accent `#e2703a` (hover `#ef7f49`,
dark ink `#17100c` on it), sage second accent `#8fb996`, rules `#30241f` / `#453630`,
Inter + JetBrains Mono self-hosted, radii 8–16px. Goal: the web UI looks like the site.
Decisions (user): **web UI only** (the `mcpview-*.html` MCP views keep their look),
**dark only** (no light mode, no theme toggle).

## Plan (follows AGENTS.md: issue → branch `issue-<n>` → `spec/<nnn>-website-look.md`)

1. **Fonts, self-hosted.** Copy `website/static/fonts/{InterVariable.woff2,JetBrainsMono-VariableFont_wght.ttf}`
   to `main/web/fonts/` (embedded with `web/`). In `trustant-ui.css` drop the Google Fonts
   `@import`, add two `@font-face`, body `font-family: "Inter Variable", …`, `.nu-code` JetBrains Mono.
   Add Inter and JetBrains Mono (both OFL-1.1) to `legal/deps.manual.txt`, rerun `./legal/deps.sh`.

2. **Tokens.** In `main/web/trustant-ui.css` `:root`, remap every `--nu-*` to the site palette
   (`--nu-paper` ground, `--nu-ink` text, `--nu-muted` tertiary, `--nu-rule` level-2 border,
   `--nu-brand` `#e2703a`, `--nu-brand-soft`/`--nu-accent` orange tints, `--nu-control-*` surface/hover,
   `--nu-signal` sage, `--nu-danger` a red readable on dark e.g. `#ff5c5c`); add `color-scheme: dark`.
   Primary buttons: orange fill with `#17100c` ink. Radii of panels/cards/buttons to the site's
   8/12px. Then sweep the ~182 hard-coded colours in the same file (the `color-mix(... white)`
   panels, white modals, `#fff` backgrounds) onto the tokens.

3. **Dark only in the workbench.** `app.html`: the `<head>` script just sets `data-theme="dark"`
   (no localStorage/cookie read); remove `#themeBtn`, `toggleTheme`, and the light branch of
   `applyTheme` (keep the call that sets the chat iframe `color-scheme`, `?theme=dark`, the
   `trustant-theme` postMessage and `TrustantViewHost.setTheme('dark')`, so the chat and
   browsers keep receiving dark). In the CSS "Workbench theme" block delete
   `html[data-theme="light"]` rules and retune the dark ones from azure/`#222222` to terracotta
   (bars = surface, workspace = ground, accent/active = orange tint, Changes badge sage clean /
   orange changed). Drop the light logo (`.wb-logo-light`); use the white mark
   `trustant-logo-dark.png` on every page (index, applist, login…), or the SVG with
   `filter: invert(1)` as the site does.

4. **Page touch-ups.** Replace the few light-only Tailwind/inline colours that clash on dark:
   `bg-white` (8), `bg-gray-200`, `bg-red-50`, `bg-amber-50`, `text-red-700`, `text-green-700`,
   `text-amber-800`, and the inline hexes in `app.html` (`#f3f4f6`, `#374151`, `#4f46e5`…),
   mostly in `applist.html`, `app.html`, `configure.html`, `index.html`, `web/js/*.js`.
   Terminal (black) and the Code tab's own themes are unchanged.

5. **Tutorial.** Remove the `#themeBtn` step in `web/js/tutorial.js`.

6. **Tests and specs.** Update `main/app_layout_test.go` (theme block: assert dark is fixed,
   no `#themeBtn`, no light selectors; keep chat/browser theme-passing checks). `browse_test.go`
   asserts the *mcpview* pages keep light+dark — unchanged. Rewrite spec/3-app.md "Theme"
   (dark only, terracotta table), note the palette/fonts in spec/1-index.md / 1-applist.md
   where they describe the look; update the AGENTS.md line if it mentions the theme toggle.

## Critical files
`main/web/trustant-ui.css` (bulk), `main/web/app.html`, `main/web/applist.html`,
`main/web/index.html`, `main/web/configure.html`, `main/web/login.html`, `main/web/js/tutorial.js`,
`main/app_layout_test.go`, `legal/deps.manual.txt`, `spec/3-app.md`.
Reference source: `website/static/css/trustant.css`, `website/static/css/index.css`.

## Verification
- `cd main && go test ./...` and `node --test tests/*.test.mjs`.
- In the VM `./run.sh`, open `trustant.<ip>.nip.io:8910`: check splash, applist (modals, license
  modal, Add App catalog), configure, appconfig, login, and a launched app's workbench (rail,
  bars, Code tab, terminal, browsers tab, chat iframe dark) side by side with trustant.ai;
  grep network tab: no requests to fonts.googleapis.com.
- Contrast spot-check: body text and orange buttons ≥ 4.5:1 on the ground.

## Done (deviations from the plan)

- As planned: self-hosted Inter/JetBrains Mono in `main/web/fonts/` (OFL-1.1 in DEPS/LICENSE/NOTICE),
  terracotta `--nu-*` tokens (new: `--nu-surface`, `--nu-text`, `--nu-rule-strong`, `--nu-brand-hover`,
  `--nu-on-brand`, `--nu-warn`), 8px/12px radii, dark-only workbench without `#themeBtn` and its
  tutorial step, light-only Tailwind utilities replaced by token-based arbitrary values, the
  redeploy/clean status pages recoloured, `trustant-logo.svg` inverted by CSS.
- Added: a **Terracotta** Code tab theme, now the default (Basic Light would glare in a dark UI).
- Added: the two font files are public in `auth.go` `publicAuthPath`, so the login page gets them.
- Added: `deps.sh` regeneration also picked up DEPS/NOTICE drift already on `main` (Go module
  versions, simple-icons).
- Not done here: a browser check — no headless browser on the build host; contrast was checked
  numerically (all text/accent pairs ≥ 5.7:1).
