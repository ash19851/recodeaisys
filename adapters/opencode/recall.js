// recall.js — recordaisys uploader plugin for opencode.
//
// Install:
//   cp adapters/opencode/recall.js ~/.config/opencode/plugins/recall.js
//   (then restart opencode)  — or just run `recall install`
//
// Prerequisites:
//   - `recall` binary reachable via PATH
//   - ~/.recall/config.toml with server + token configured
//     (see adapters/README.md)
//
// Behavior (verified against @opencode-ai/sdk 1.18.18, hey-api style):
//   - listens for the session.idle event
//   - pulls the full message list via client.session.messages({ path: { id } })
//     and unwraps the { data, error } result
//   - maps it to the recall ingest JSON (agent="opencode"; seq is the
//     1-based part index, external_message_id is the stable part id — the
//     server uses it to update messages whose content changes in place,
//     e.g. a tool part migrating from input to output)
//   - pipes the JSON to `recall ingest` over stdin
//   - all failures are silent: recording must never disturb the agent

import { spawn } from "node:child_process";

const AGENT = "opencode";

// sessionID → signature of the last successful upload; idle fires often, so
// skip runs whose mapped messages are unchanged. The signature covers
// content, not just part count: state transitions (pending tool → input →
// output) keep the part count but must re-send, or the server would never
// see the tool result.
const lastSignature = new Map();

export const recallUploadPlugin = async ({ client, directory }) => {
  return {
    event: async ({ event }) => {
      try {
        if (event.type !== "session.idle") return;
        const sessionID = event.properties?.sessionID;
        if (!sessionID || !client?.session?.messages) return;

        const res = await client.session.messages({ path: { id: sessionID } });
        if (res.error || !Array.isArray(res.data)) return;
        const messages = res.data;
        if (messages.length === 0) return;

        const mapped = toIngestMessages(messages);
        const signature = JSON.stringify(mapped);
        if (lastSignature.get(sessionID) === signature) return;

        let title = "";
        try {
          const info = await client.session.get({ path: { id: sessionID } });
          if (!info.error && info.data) title = String(info.data.title ?? "");
        } catch {
          // title is optional; keep going without it
        }

        const payload = {
          agent: AGENT,
          external_session_id: sessionID,
          title,
          cwd: directory ?? "",
          messages: mapped,
        };

        await runRecallIngest(payload);
        lastSignature.set(sessionID, signature);
      } catch {
        // silent by design
      }
    },
  };
};

// Flatten opencode's [{ info, parts: [...] }] into recall messages.
// Verified shapes (opencode 1.18.18):
//   info: { id, role: "user"|"assistant", time: { created: unixMs }, ... }
//   part: { type: "text", text } | { type: "tool", tool, state: { status,
//          input, output? } } | other part types (skipped)
// seq is assigned by loop position across all parts; external_message_id is
// the part id, which stays stable while the part content evolves.
function toIngestMessages(messages) {
  const out = [];
  let seq = 0;
  for (const m of messages) {
    const info = m.info ?? {};
    const createdAt = isoTime(info.time?.created);
    if (!Array.isArray(m.parts)) continue;
    for (const p of m.parts) {
      const msg = partToMessage(p, info.role, createdAt);
      if (!msg) continue;
      msg.seq = ++seq;
      out.push(msg);
    }
  }
  return out;
}

function partToMessage(p, infoRole, createdAt) {
  if (!p || typeof p !== "object") return null;
  const extID = typeof p.id === "string" && p.id !== "" ? p.id : null;

  if (p.type === "text" && p.text != null) {
    const role = infoRole === "user" || infoRole === "assistant" || infoRole === "system"
      ? infoRole
      : null;
    if (!role || String(p.text) === "") return null;
    return { role, content: String(p.text), created_at: createdAt, external_message_id: extID };
  }

  // Tool parts: state.input exists while running, output once completed.
  // Record both stages — verbatim transcription of call and result.
  if (p.type === "tool") {
    const name = typeof p.tool === "string" ? p.tool : "tool";
    if (p.state?.output != null) {
      return { role: "tool_result", tool_name: name, content: safeString(p.state.output), created_at: createdAt, external_message_id: extID };
    }
    if (p.state?.input != null) {
      return { role: "tool_call", tool_name: name, content: safeString(p.state.input), created_at: createdAt, external_message_id: extID };
    }
    return null;
  }

  return null;
}

function isoTime(unixMs) {
  if (typeof unixMs !== "number" || !isFinite(unixMs)) return "";
  return new Date(unixMs).toISOString();
}

function safeString(v) {
  if (typeof v === "string") return v;
  try {
    return JSON.stringify(v) ?? "";
  } catch {
    return "";
  }
}

function runRecallIngest(payload) {
  return new Promise((resolve) => {
    let child;
    try {
      child = spawn("recall", ["ingest"], { stdio: ["pipe", "ignore", "ignore"] });
    } catch {
      resolve();
      return;
    }
    child.on("error", () => resolve());
    child.on("close", () => resolve());
    child.stdin.on("error", () => {});
    child.stdin.end(JSON.stringify(payload));
  });
}
