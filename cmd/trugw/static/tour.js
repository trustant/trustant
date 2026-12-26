// Copyright 2025-2026 Nuvolaris Inc
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

// The animation of the home page of trustant.ai, "what you can do": screenshots
// with a caption, a highlighted box, an arrow and a label, in four parts. The
// scenes and the player come from static/js/main.js of the website (its specs
// 150-152), the images from its static/img; keep them the same.
(function () {
const claudeBar = (x, w, label, align) => ({ box: [x - w / 2, 88, w, 50], tip: [x, 142], dir: "up", label, align, ms: 1700 });
const trustantApp = (label) => ({ box: [626, 133, 1026, 875], tip: [1139, 178], dir: "none", label });
const TOURS = {
  claude: {
    w: 1610,
    h: 1054,
    src: (n) => `/static/tour/claude-${n}.webp`,
    scenes: [
      ["Build full-stack apps with Claude", [
        { ms: 2500 },
        { box: [940, 86, 670, 54], tip: [1275, 144], dir: "up", label: "The Trustant toolbar, inside Claude", ms: 2800 },
        claudeBar(965, 54, "See your app"),
        claudeBar(1015, 50, "Manage secrets"),
        claudeBar(1063, 46, "Implement the APIs"),
        claudeBar(1111, 50, "Manage the SQL database"),
        claudeBar(1170, 64, "Manage the Redis cache"),
        claudeBar(1251, 88, "Manage the vector database"),
        claudeBar(1325, 54, "The web area, to publish"),
        claudeBar(1380, 54, "The data area, to keep files"),
        claudeBar(1438, 58, "See the code"),
        claudeBar(1519, 70, "Restart", "end"),
        claudeBar(1586, 48, "Publish", "end"),
      ]],
      ["Type \u201cshow\u201d: your app appears in the chat", [
        { box: [1232, 72, 68, 44], tip: [1226, 94], dir: "right", label: "Just type \u201cshow\u201d" },
        { box: [564, 200, 736, 684], tip: [560, 540], dir: "right", label: "The app you are building" },
        { box: [566, 246, 732, 52], tip: [932, 302], dir: "up", label: "Query it, ask questions, build a full-stack app" },
      ]],
      ["A real backend: ask about it, call it", [
        { box: [822, 72, 84, 44], tip: [816, 94], dir: "right", label: "Ask about the APIs" },
        { box: [272, 186, 648, 770], tip: [924, 440], dir: "left", label: "Claude describes every endpoint" },
        { box: [934, 228, 258, 652], tip: [1196, 300], dir: "left", label: "15 deployed API functions" },
        { box: [934, 362, 258, 42], tip: [1196, 383], dir: "left", label: "Pick any API\u2026" },
        { box: [1549, 192, 50, 32], tip: [1574, 228], dir: "up", label: "\u2026and invoke it, as the frontend does", align: "end" },
      ]],
      ["Real SQL tables, real data", [
        { box: [934, 190, 228, 864], tip: [1166, 420], dir: "left", label: "37 SQL tables" },
        { box: [934, 265, 228, 26], tip: [1166, 278], dir: "left", label: "Open a table\u2026" },
        { box: [1163, 311, 447, 27], tip: [1380, 342], dir: "up", label: "\u2026here is the data" },
        { box: [272, 186, 648, 770], tip: [924, 480], dir: "left", label: "Query the database from the chat too" },
      ]],
      ["All the generated code, nothing hidden", [
        { box: [1410, 88, 58, 50], tip: [1439, 142], dir: "up", label: "Open the code" },
        { box: [934, 228, 258, 826], tip: [930, 420], dir: "right", label: "233 files, all yours" },
        { box: [1193, 190, 417, 864], tip: [1189, 620], dir: "right", label: "See exactly what is underneath" },
        { box: [283, 255, 622, 678], tip: [909, 600], dir: "left", label: "The app stays live in the chat" },
      ]],
      ["Publish to your own private server", [
        { box: [817, 145, 80, 50], tip: [857, 199], dir: "up", label: "Open Publish" },
        { box: [312, 392, 73, 34], tip: [390, 409], dir: "left", label: "One click to publish" },
        { box: [304, 720, 190, 42], tip: [498, 741], dir: "left", label: "Live on a server that is yours" },
        { big: "Private AI: your server, your code, your data. Deploy wherever you want.", ms: 5000 },
      ]],
    ],
  },
  // Spec 151: the same app in the Trustant workbench, with a local model.
  trustant: {
    w: 1702,
    h: 1054,
    src: (n) => `/static/tour/trustant-${n}.webp`,
    scenes: [
      ["Code privately with local AI", [
        { ms: 2500 },
        { box: [126, 174, 260, 36], tip: [256, 214], dir: "up", label: "A local model: your prompts stay on your computer", align: "start" },
        { box: [64, 236, 542, 684], tip: [610, 560], dir: "left", label: "The agent plans the work, task by task" },
        { box: [567, 172, 41, 41], tip: [588, 217], dir: "up", label: "Run each task" },
        trustantApp("The app, live next to the chat"),
      ]],
      ["Your secrets stay with you", [
        { box: [56, 216, 566, 176], tip: [340, 396], dir: "up", label: "Development and production variables" },
        { box: [226, 280, 70, 22], tip: [300, 291], dir: "left", label: "Passwords are never shown, never sent to a cloud" },
        trustantApp("The app keeps running while you configure it"),
      ]],
      ["A real backend, on your machine", [
        { box: [50, 256, 258, 654], tip: [312, 420], dir: "left", label: "15 API functions, deployed locally" },
        { box: [50, 736, 258, 42], tip: [312, 757], dir: "left", label: "Pick any API\u2026" },
        { box: [562, 218, 46, 30], tip: [585, 252], dir: "up", label: "\u2026and call it, as the frontend does" },
        trustantApp("These rows come from that backend"),
      ]],
      ["Your data in your own database", [
        { box: [50, 210, 228, 798], tip: [282, 440], dir: "left", label: "Your PostgreSQL tables" },
        { box: [50, 669, 228, 26], tip: [282, 682], dir: "left", label: "Open a table\u2026" },
        { box: [280, 336, 340, 424], tip: [624, 540], dir: "left", label: "\u2026real tables, real rows" },
        trustantApp("The same data, in your own database"),
      ]],
      ["Your files in your own storage", [
        { box: [50, 216, 570, 358], tip: [335, 578], dir: "up", label: "The public static files of the app" },
        { box: [466, 173, 66, 30], tip: [499, 207], dir: "up", label: "Add your own files" },
        trustantApp("Served from your own machine"),
      ]],
      ["All the code is yours, nothing hidden", [
        { box: [88, 205, 196, 803], tip: [288, 480], dir: "left", label: "Every file of the project" },
        { box: [290, 205, 330, 803], tip: [624, 560], dir: "left", label: "Read and edit exactly what the AI wrote" },
        trustantApp("The result, live beside the code"),
        { big: "Local model, local code, local data. Nothing leaves your machine until you publish, on your own servers.", ms: 5000 },
      ]],
    ],
  },
  // Spec 152: one image; its own title is the caption.
  deploy: {
    w: 1671,
    h: 941,
    src: () => "/static/tour/deploy.webp",
    scenes: [
      ["", [
        { ms: 2500 },
        { box: [55, 232, 265, 250], tip: [190, 486], dir: "up", label: "Build with a private local AI\u2026", align: "start" },
        { box: [80, 690, 210, 135], tip: [294, 756], dir: "left", label: "\u2026or a cloud AI, only for code, not data" },
        { box: [415, 235, 485, 325], tip: [656, 564], dir: "up", label: "Build on your PC: a cloud in a box" },
        { box: [415, 585, 528, 318], tip: [680, 581], dir: "down", label: "Everything integrated, all open source" },
        { box: [884, 395, 138, 105], tip: [950, 504], dir: "up", label: "One click to publish" },
        { box: [1038, 388, 612, 120], tip: [1034, 448], dir: "right", label: "A single private server" },
        { box: [1038, 518, 612, 112], tip: [1034, 574], dir: "right", label: "A cluster, when you grow" },
        { box: [1038, 640, 612, 132], tip: [1034, 706], dir: "right", label: "Or a sovereign data center, with local AI" },
        { box: [1045, 800, 600, 85], tip: [1041, 842], dir: "right", label: "Backup and monitoring included" },
        { big: "Deploy on your own servers: the same stack, from your PC to your data center.", ms: 5000 },
      ]],
    ],
  },
  control: {
    w: 1781,
    h: 1002,
    src: () => "/static/tour/control.webp",
    scenes: [
      ["Keep control of your code and data", [
        { ms: 2500 },
        { box: [90, 165, 760, 665], tip: [854, 500], dir: "left", label: "Public AI: someone else\u2019s cloud" },
        { box: [885, 165, 775, 665], tip: [881, 500], dir: "right", label: "Private AI: all of it is yours" },
        { box: [888, 708, 762, 116], tip: [884, 766], dir: "right", label: "It runs on your hardware" },
        { box: [893, 578, 756, 116], tip: [889, 636], dir: "right", label: "With local models" },
        { box: [888, 272, 768, 296], tip: [884, 420], dir: "right", label: "Trustant builds and runs your apps" },
        { box: [950, 166, 512, 96], tip: [946, 214], dir: "right", label: "You keep control of code and data" },
        { big: "Your code. Your data. Your servers. Always under your control.", ms: 5000 },
      ]],
    ],
  },
};
const steps = [];
const starts = {};
Object.entries(TOURS).forEach(([part, t]) => {
  starts[part] = steps.length;
  t.scenes.forEach(([caption, list], i) => list.forEach((step) => steps.push({ ...step, caption, part, w: t.w, h: t.h, src: t.src(i + 1) })));
});
const tour = document.querySelector(".tour");
const $ = (s) => tour.querySelector(s);
const image = $("img"), stage = $(".tour-stage"), box = $(".tour-box"), label = $(".tour-label"), big = $(".tour-big"), caption = $(".tour-caption");
const range = $(".tour-range"), play = $(".tour-play"), parts = tour.querySelectorAll("[data-part]");
const still = matchMedia("(prefers-reduced-motion: reduce)").matches;
let at = 0, timer = 0, playing = false;
range.max = steps.length - 1;
function set(n) {
  at = (n + steps.length) % steps.length;
  const step = steps[at], x = (v) => `${(v / step.w) * 100}%`, y = (v) => `${(v / step.h) * 100}%`;
  if (image.getAttribute("src") !== step.src) image.src = step.src;
  stage.style.aspectRatio = `${step.w} / ${step.h}`;
  parts.forEach((p) => p.setAttribute("aria-pressed", String(p.dataset.part === step.part)));
  caption.textContent = step.caption;
  caption.hidden = !step.caption;
  range.value = at;
  // The closing message dims the whole image: a box of no size at its centre.
  const b = step.box || (step.big ? [step.w / 2, step.h / 2, 0, 0] : null);
  box.classList.toggle("off", !b);
  box.classList.toggle("dim", !step.box);
  if (b) Object.assign(box.style, { left: x(b[0]), top: y(b[1]), width: x(b[2]), height: y(b[3]) });
  stage.dataset.dir = step.tip ? step.dir : "";
  if (step.tip) {
    stage.style.setProperty("--tx", x(step.tip[0]));
    stage.style.setProperty("--ty", y(step.tip[1]));
    label.textContent = step.label;
  }
  label.classList.toggle("end", step.align === "end");
  label.classList.toggle("start", step.align === "start");
  big.textContent = step.big || "";
}
function pause() {
  clearTimeout(timer);
  playing = false;
  play.textContent = "\u25B6\uFE0E";
}
function start() {
  pause();
  if (still) return; // with reduced motion only the scroller moves it
  playing = true;
  play.textContent = "\u2759\u2759";
  const tick = () => (timer = setTimeout(() => { set(at + 1); tick(); }, steps[at].ms || 2600));
  tick();
}
range.addEventListener("input", () => { pause(); set(Number(range.value)); });
$(".tour-prev").addEventListener("click", () => { pause(); set(at - 1); });
$(".tour-next").addEventListener("click", () => { pause(); set(at + 1); });
play.addEventListener("click", () => (playing ? pause() : start()));
parts.forEach((p) => p.addEventListener("click", () => { set(starts[p.dataset.part]); start(); }));
set(0);
start();
addEventListener("load", () => new Set(steps.map((s) => s.src)).forEach((src) => (new Image().src = src)));
})();
