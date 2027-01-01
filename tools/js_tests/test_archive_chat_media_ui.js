const assert = require("assert");
const fs = require("fs");
const path = require("path");

const root = path.resolve(__dirname, "../..");
const html = fs.readFileSync(path.join(root, "internal/web/static/index.html"), "utf8");
const archivesJS = fs.readFileSync(path.join(root, "internal/web/static/js/modules/archives.js"), "utf8");

assert(html.includes('id="modal-archive-chat-media"'), "index.html must contain modal-archive-chat-media");
assert(html.includes('id="archive-chat-media-body"'), "index.html must contain archive-chat-media-body");
assert(archivesJS.includes("openArchiveChatMediaModal"), "archives.js must define openArchiveChatMediaModal");
assert(archivesJS.includes("renderArchiveChatMedia"), "archives.js must define renderArchiveChatMedia");
assert(archivesJS.includes("_chat_context/media_manifest.json"), "archives.js must load _chat_context/media_manifest.json");
assert(archivesJS.includes("群聊截图"), "archives.js must expose 群聊截图 entry");

// Behavioral check: execute renderArchiveChatMedia with a minimal mock context and ensure XSS escaping.
const vm = require("vm");
const match = archivesJS.match(/renderArchiveChatMedia\s*\([^)]*\)\s*\{[\s\S]*?\n  \},/);
assert(match, "Could not extract renderArchiveChatMedia method");
const bodyEl = { innerHTML: "" };
const ctx = {
  escape: (s) => String(s || "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;"),
  encodeURIComponent,
  token: "tok",
  formatChatMediaSize: (n) => `${n}B`,
  getEl: () => bodyEl,
};
vm.runInNewContext(`const mod = { escape, token, formatChatMediaSize, ${match[0].replace(/,\s*$/, "")} }; mod.renderArchiveChatMedia(bodyEl, "arc-1", { items: [ { image_id: "img_001", rel_path: "_chat_context/images/img_001.png", sender_name: "<script>alert(1)</script>", context_text: "OSD down", vision_summary: "timeout 5s", size_bytes: 2048 } ] });`, { ...ctx, bodyEl });
assert(bodyEl.innerHTML.includes("img_001"), "rendered HTML must include image_id");
assert(bodyEl.innerHTML.includes("&lt;script&gt;alert(1)&lt;/script&gt;"), "sender_name must be escaped");
assert(!bodyEl.innerHTML.includes("<script>"), "raw script tag must never appear");
assert(bodyEl.innerHTML.includes("timeout 5s"), "vision summary must be rendered");

console.log("archive chat media UI regression checks passed");
