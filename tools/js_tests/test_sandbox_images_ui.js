const assert = require("assert");
const fs = require("fs");
const path = require("path");

const repoRoot = path.resolve(__dirname, "../..");
const html = fs.readFileSync(path.join(repoRoot, "internal/web/static/index.html"), "utf8");
const clusterJs = fs.readFileSync(path.join(repoRoot, "internal/web/static/js/modules/cluster.js"), "utf8");

assert.ok(html.includes('id="card-sandbox-images"'), "index.html must include sandbox images card");
assert.ok(html.includes('id="input-sandbox-image-file"'), "index.html must include file upload input");
assert.ok(html.includes('id="table-sandbox-images"'), "index.html must include sandbox images table");
assert.ok(html.includes('id="sandbox-images-nodes"'), "index.html must include per-node running Docker summary strip");
assert.ok(html.includes("<th>运行中 Docker</th>"), "index.html #table-nodes must include running Docker count column");
assert.ok(html.includes("app.loadSandboxImages()"), "index.html must bind loadSandboxImages");
assert.ok(html.includes("app.handleUploadSandboxImage(event)"), "index.html must bind handleUploadSandboxImage");

for (const fn of [
  "async loadSandboxImages()",
  "async handleUploadSandboxImage(event)",
  "async deploySandboxImage(id)",
  "async setDefaultSandboxImage(id)",
  "async deleteSandboxImage(id, label)",
]) {
  assert.ok(clusterJs.includes(fn), `cluster.js must define ${fn}`);
}
assert.ok(clusterJs.includes('"/api/sandbox/images"'), "cluster.js must call /api/sandbox/images");
assert.ok(clusterJs.includes("this.loadSandboxImages()"), "loadNodes must trigger loadSandboxImages");
assert.ok(clusterJs.includes("active_containers"), "cluster.js must display active_containers count");
assert.ok(clusterJs.includes("运行中 Docker 容器"), "cluster.js must show cluster total running Docker count");

console.log("test_sandbox_images_ui passed");
