#!/usr/bin/env node
// e2e-opencode-driver.mjs — exercises the real adapters/opencode/recall.js
// plugin against a real opencode server and asserts the resulting recall
// server state. Invoked by scripts/e2e-opencode.sh; see that script for the
// topology and the rationale for synthesizing the session.idle delivery.
//
// Usage:
//   node e2e-opencode-driver.mjs <opencode-base-url> <sdk-index-js> <plugin-js> <workdir>
//
// Environment:
//   RECALL_URL    recall server base URL (e.g. http://127.0.0.1:18180)
//   RECALL_TOKEN  API token used both by `recall ingest` (spawned by the
//                 plugin, configured via RECALL_HOME) and by the assertions
//
// PATH must contain the `recall` binary the plugin should pipe to.

import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

const [ocBase, sdkPath, pluginPath, workDir] = process.argv.slice(2);
if (!ocBase || !sdkPath || !pluginPath || !workDir) {
  console.error("usage: driver <opencode-base-url> <sdk-index-js> <plugin-js> <workdir>");
  process.exit(2);
}

function fail(msg) {
  console.error("FAIL: " + msg);
  process.exit(1);
}

const { createOpencodeClient } = await import(resolve(sdkPath));
const client = createOpencodeClient({ baseUrl: ocBase });

// 1. Create a session and a user message. noReply skips the assistant turn,
//    so no LLM call is made (and, empirically, session.idle does not fire —
//    which is why the idle delivery is synthesized below).
const title = `recall-e2e ${new Date().toISOString()}`;
const MARKER = `recall-e2e-marker-${Date.now()}`;

const created = await client.session.create({ body: { title } });
if (created.error || !created.data?.id) fail("session.create: " + JSON.stringify(created.error));
const sid = created.data.id;
console.log("opencode session:", sid);

const prompted = await client.session.prompt({
  path: { id: sid },
  body: { parts: [{ type: "text", text: MARKER }], noReply: true },
});
if (prompted.error) fail("session.prompt: " + JSON.stringify(prompted.error));

// 2. Sanity-check the SDK call form the plugin relies on.
const msgs = await client.session.messages({ path: { id: sid } });
if (msgs.error || !Array.isArray(msgs.data)) fail("session.messages: " + JSON.stringify(msgs.error));
const userMsg = msgs.data.find((m) => m.info?.role === "user");
if (!userMsg || !userMsg.parts?.some((p) => p.type === "text" && p.text === MARKER)) {
  fail("marker message missing from opencode session: " + JSON.stringify(msgs.data));
}

// 3. Drive the real plugin exactly as opencode delivers session.idle.
const { recallUploadPlugin } = await import(pathToFileURL(resolve(pluginPath)).href);
const hooks = await recallUploadPlugin({ client, directory: resolve(workDir) });
if (typeof hooks?.event !== "function") fail("plugin did not return an event hook");
await hooks.event({ event: { type: "session.idle", properties: { sessionID: sid } } });
// Fire again: idle repeats in live opencode, and the plugin must dedupe.
await hooks.event({ event: { type: "session.idle", properties: { sessionID: sid } } });

// 4. Assert the recall server state.
const auth = { Authorization: `Bearer ${process.env.RECALL_TOKEN}` };
const base = process.env.RECALL_URL;

const listRes = await fetch(`${base}/api/v1/sessions?agent=opencode`, { headers: auth });
if (!listRes.ok) fail(`GET sessions: HTTP ${listRes.status}`);
const list = await listRes.json();
const sess = (list.sessions || []).find((s) => s.external_session_id === sid);
if (!sess) fail(`session ${sid} not recorded on recall server (total=${list.total})`);

const detailRes = await fetch(`${base}/api/v1/sessions/${sess.id}`, { headers: auth });
if (!detailRes.ok) fail(`GET session detail: HTTP ${detailRes.status}`);
const detail = await detailRes.json();

const fields = [
  ["agent", sess.agent, "opencode"],
  ["title", sess.title, title],
  ["cwd", sess.cwd, resolve(workDir)],
];
for (const [name, got, want] of fields) {
  if (got !== want) fail(`session.${name}: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);
}

const recorded = detail.messages || [];
if (recorded.length !== 1) {
  fail(`expected exactly 1 recorded message after dedupe, got ${recorded.length}`);
}
const m = recorded[0];
if (m.role !== "user") fail(`message.role: got ${m.role}, want user`);
if (m.content !== MARKER) fail(`message.content: got ${JSON.stringify(m.content)}, want ${JSON.stringify(MARKER)}`);
if (m.seq !== 1) fail(`message.seq: got ${m.seq}, want 1`);
if (typeof m.created_at !== "string" || !/Z$/.test(m.created_at)) {
  fail(`message.created_at: got ${JSON.stringify(m.created_at)}, want ISO-8601 UTC`);
}

console.log("PASS: session recorded (agent/title/cwd correct), message mapped " +
  "(role=user seq=1 content=marker, ISO created_at), idle re-fire deduped");
