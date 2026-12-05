// Thin OpenCode V2 adapter for Ichnora, executed by OpenCode's own runtime.
// It sends ordered, acknowledged batches. Scope, parsing and storage remain
// service responsibilities; native message versions are historical sources.
import { spawn } from "node:child_process";
import { createHash } from "node:crypto";
import { fileURLToPath } from "node:url";

const TIMEOUT_MS = 3000;
const MAX_OUTPUT = 256 * 1024;
const MAX_MESSAGES = 200;
const MAX_MESSAGE_BYTES = 64 * 1024;
const MAX_PAYLOAD_BYTES = 512 * 1024;
const MAX_BATCHES = 4;
// Bound retained data globally and per session. Reserve one queue slot and
// 512 bytes per session for durable omission markers at each cap.
const MAX_PENDING_MESSAGES = 1024;
const MAX_PENDING_BYTES = 2 * 1024 * 1024;
const MAX_PENDING_GAP_BYTES = 512;
const MAX_PENDING_SESSIONS = 16;
const MAX_PENDING_TOTAL_BYTES = 8 * 1024 * 1024;
const MAX_ACKNOWLEDGED_IDS = 2048;

const binary =
  process.env.ICHNORA_BIN ||
  fileURLToPath(new URL("../../../bin/ichnora", import.meta.url));

// Match Go's JSON HTML escaping before measuring the bytes sent to both
// the hook process and the service's one-MiB request envelope.
const encode = (value) =>
  JSON.stringify(value).replace(
    /[<>&\u2028\u2029]/g,
    (c) => `\\u${c.charCodeAt(0).toString(16).padStart(4, "0")}`,
  );
const digest = (value) => createHash("sha256").update(value).digest("hex");
const pendingItemBytes = (item) =>
  Buffer.byteLength(encode(item.value)) +
  Buffer.byteLength(item.key) +
  Buffer.byteLength(item.hash) +
  64;
const appendPendingGap = (queue, global = false) => {
  if (queue.gapPending) {
    const item = queue.gapItem;
    if (!global || item.globalGap) return 0;
    const previousBytes = item.bytes;
    queue.overflowSequence++;
    item.value = {
      ...item.value,
      reason: "OpenCode pending session or global byte limit exceeded",
      sequence: queue.overflowSequence,
      global: true,
    };
    item.hash = digest(encode(item.value));
    item.globalGap = true;
    item.bytes = pendingItemBytes(item);
    const delta = item.bytes - previousBytes;
    queue.bytes += delta;
    return delta;
  }
  queue.overflowSequence++;
  const value = {
    id: "omitted:pending-queue-overflow",
    role: "ichnora_omission",
    reason: global
      ? "OpenCode pending session or global byte limit exceeded"
      : "OpenCode pending queue limit exceeded",
    sequence: queue.overflowSequence,
    ...(global ? { global: true } : {}),
  };
  const key = `id:${digest(value.id)}`;
  const hash = digest(encode(value));
  const item = { key, hash, value, gap: true, globalGap: global };
  item.bytes = pendingItemBytes(item);
  queue.items.push(item);
  queue.bytes += item.bytes;
  queue.gapPending = true;
  queue.gapItem = item;
  return item.bytes;
};

function call(payload, cwd, timeout) {
  return new Promise((resolve) => {
    let out = "";
    let done = false;
    const finish = (value) => {
      if (!done) {
        done = true;
        resolve(value);
      }
    };
    let child;
    try {
      child = spawn(binary, ["hook", "opencode"], {
        cwd,
        stdio: ["pipe", "pipe", "ignore"],
      });
    } catch {
      return finish(null);
    }
    const timer = setTimeout(() => {
      child.kill("SIGKILL");
      finish(null);
    }, timeout);
    child.on("error", () => finish(null));
    child.stdout.setEncoding("utf8");
    child.stdout.on("data", (chunk) => {
      out += chunk;
      if (Buffer.byteLength(out) > MAX_OUTPUT) {
        child.kill("SIGKILL");
        finish(null);
      }
    });
    child.on("close", () => {
      clearTimeout(timer);
      try {
        const response = JSON.parse(out);
        finish(response.ok ? response.result : null);
      } catch {
        finish(null);
      }
    });
    child.stdin.on("error", () => {});
    child.stdin.end(payload);
  });
}

export default {
  id: "ichnora",
  async setup(ctx) {
    const acknowledged = new Map();
    const pendingMessages = new Map();
    const injected = new Set();
    const sessions = new Map();
    const pendingCalls = new Map();
    const sessionOrder = new Map();
    const globalOverflow = { pending: false, sequence: 0, queuedSession: null };
    const directOverflow = Symbol("direct-overflow");
    let pendingBytesTotal = 0;
    let overflowCall = null;

    const loadInfo = async (sessionID) => {
      let value = {};
      try {
        value = (await ctx.session.get({ sessionID })) ?? {};
      } catch {}
      return {
        parentID: value.parentID ?? value.parent_id ?? "",
        directory:
          value.directory ?? value.location?.directory ?? process.cwd(),
        version: value.version ?? "",
      };
    };

    const info = async (sessionID) => {
      if (!sessions.has(sessionID)) sessions.set(sessionID, loadInfo(sessionID));
      return sessions.get(sessionID);
    };

    // Evict only idle sessions with empty queues; acknowledged records remain
    // durable in the service and can be replayed if their local hints are pruned.
    const retainSession = (sessionID) => {
      if (sessionOrder.has(sessionID)) {
        sessionOrder.delete(sessionID);
        sessionOrder.set(sessionID, true);
        return true;
      }
      for (const candidate of sessionOrder.keys()) {
        const queue = pendingMessages.get(candidate);
        if (
          pendingCalls.has(candidate) ||
          queue?.items.length ||
          queue?.bytes > 0
        )
          continue;
        sessions.delete(candidate);
        acknowledged.delete(candidate);
        pendingMessages.delete(candidate);
        injected.delete(candidate);
        sessionOrder.delete(candidate);
        break;
      }
      if (sessionOrder.size >= MAX_PENDING_SESSIONS) return false;
      sessionOrder.set(sessionID, true);
      return true;
    };

    // These identities are retry hints only; service-side source identities
    // dedupe any replay after an old hint is evicted.
    const rememberAcknowledged = (seen, item) => {
      seen.delete(item.key);
      seen.set(item.key, item.hash);
      if (seen.size > MAX_ACKNOWLEDGED_IDS)
        seen.delete(seen.keys().next().value);
    };

    const markGlobalOverflow = () => {
      if (globalOverflow.pending) return;
      globalOverflow.pending = true;
      globalOverflow.sequence++;
    };

    const forwardOverflow = async (event, request, wantContext) => {
      const sessionID = request.sessionID;
      const hasMessages =
        Array.isArray(request.messages) && request.messages.length > 0;
      request = null;
      if (hasMessages) markGlobalOverflow();
      if (overflowCall) {
        if (hasMessages) overflowCall.overflow = true;
        return null;
      }
      const sendGap =
        globalOverflow.pending && globalOverflow.queuedSession === null;
      if (sendGap) globalOverflow.queuedSession = directOverflow;
      const markerSequence = globalOverflow.sequence;
      const state = { overflow: false, promise: null };
      const current = Promise.resolve()
        .then(async () => {
          const deadline = Date.now() + TIMEOUT_MS;
          let metadataTimer;
          const meta = await Promise.race([
            loadInfo(sessionID),
            new Promise((resolve) => {
              metadataTimer = setTimeout(() => resolve(null), TIMEOUT_MS);
            }),
          ]);
          clearTimeout(metadataTimer);
          if (!meta) return null;
          const overflowMarker = {
            id: "omitted:pending-session-overflow",
            role: "ichnora_omission",
            reason: "OpenCode pending session limit exceeded",
            sequence: markerSequence,
            global: true,
          };
          const base = {
            event,
            sessionID,
            parentID: meta.parentID,
            directory: meta.directory,
            version: meta.version,
            want_context: wantContext,
            messages: sendGap ? [overflowMarker] : [],
          };
          const payload = encode(base);
          const remaining = deadline - Date.now();
          if (remaining <= 0 || Buffer.byteLength(payload) > MAX_PAYLOAD_BYTES)
            return null;
          return call(payload, meta.directory, remaining);
        })
        .catch(() => null);
      state.promise = current;
      overflowCall = state;
      try {
        const response = await current;
        if (response?.skipped) {
          if (sendGap) {
            globalOverflow.pending = false;
            globalOverflow.queuedSession = null;
          }
          state.overflow = false;
        } else if (
          sendGap &&
          response &&
          !response.ingestion_paused &&
          response.accepted_messages === 1
        ) {
          globalOverflow.pending = false;
          globalOverflow.queuedSession = null;
        }
        return response;
      } finally {
        if (overflowCall === state) {
          overflowCall = null;
          if (sendGap && globalOverflow.queuedSession === directOverflow)
            globalOverflow.queuedSession = null;
          if (state.overflow) {
            markGlobalOverflow();
            void forwardOverflow(event, { sessionID, messages: [] }, false);
          }
        }
      }
    };

    const enqueueMessages = (sessionID, messages) => {
      let seen = acknowledged.get(sessionID);
      if (!seen) {
        seen = new Map();
        acknowledged.set(sessionID, seen);
      }
      let queue = pendingMessages.get(sessionID);
      if (!queue) {
        queue = {
          items: [],
          bytes: 0,
          gapPending: false,
          gapItem: null,
          overflowSequence: 0,
        };
        pendingMessages.set(sessionID, queue);
      }
      if (globalOverflow.pending && globalOverflow.queuedSession === null) {
        pendingBytesTotal += appendPendingGap(queue, true);
        globalOverflow.queuedSession = sessionID;
      }
      const fresh = queue.items;
      const queued = new Set(fresh.map((item) => `${item.key}:${item.hash}`));
      const currentIdentities = [];
      for (const message of messages) {
        const raw = encode(message ?? null);
        const hash = digest(raw);
        const key =
          typeof message?.id === "string"
            ? `id:${digest(message.id)}`
            : `digest:${hash}`;
        if (currentIdentities.length < MAX_ACKNOWLEDGED_IDS)
          currentIdentities.push({ key, hash });
        const identity = `${key}:${hash}`;
        if (seen.get(key) === hash || queued.has(identity)) continue;
        // Large records get an explicit durable gap marker, never a silent
        // filter. The next ordinary message can still be acknowledged.
        const value =
          Buffer.byteLength(raw) <= MAX_MESSAGE_BYTES
            ? JSON.parse(raw)
            : {
                id: `omitted:${hash}`,
                role: "ichnora_omission",
                omitted_bytes: Buffer.byteLength(raw),
              };
        const item = { key, hash, value };
        item.bytes = pendingItemBytes(item);
        const globalLimitExceeded =
          pendingBytesTotal + item.bytes >
          MAX_PENDING_TOTAL_BYTES -
            MAX_PENDING_SESSIONS * MAX_PENDING_GAP_BYTES;
        if (
          fresh.length >= MAX_PENDING_MESSAGES - 1 ||
          queue.bytes + item.bytes > MAX_PENDING_BYTES - MAX_PENDING_GAP_BYTES ||
          globalLimitExceeded
        ) {
          // The gap remains bounded; dropped versions can be retried from the
          // next native list without retaining their identities here.
          pendingBytesTotal += appendPendingGap(queue, globalLimitExceeded);
          continue;
        }
        fresh.push(item);
        queue.bytes += item.bytes;
        pendingBytesTotal += item.bytes;
        queued.add(identity);
      }
      return currentIdentities;
    };

    const forward = async (event, request, wantContext) => {
      const sessionID = request.sessionID;
      if (typeof sessionID !== "string") return null;
      if (!retainSession(sessionID))
        return forwardOverflow(event, request, wantContext);
      const activeCall = pendingCalls.get(sessionID);
      if (activeCall) {
        if (Array.isArray(request.messages) && request.messages.length > 0) {
          markGlobalOverflow();
          activeCall.overflow = true;
          for (const message of request.messages) {
            if (
              activeCall.overflowIdentities.length >= MAX_ACKNOWLEDGED_IDS
            )
              break;
            const raw = encode(message ?? null);
            const hash = digest(raw);
            const key =
              typeof message?.id === "string"
                ? `id:${digest(message.id)}`
                : `digest:${hash}`;
            activeCall.overflowIdentities.push({ key, hash });
          }
        }
        request = null;
        return activeCall.promise;
      }
      let currentIdentities;
      try {
        currentIdentities = enqueueMessages(
          sessionID,
          Array.isArray(request.messages) ? request.messages : [],
        );
      } catch {
        return null;
      }
      request = null;
      // Serialize each session's callbacks so a late response cannot overwrite
      // acknowledgement of a newer version of the same native message.
      const callState = {
        overflow: false,
        overflowIdentities: [],
        promise: null,
      };
      const current = Promise.resolve()
        .then(async () => {
          const deadline = Date.now() + TIMEOUT_MS;
          let metadataTimer;
          const meta = await Promise.race([
            info(sessionID),
            new Promise((resolve) => {
              metadataTimer = setTimeout(() => resolve(null), TIMEOUT_MS);
            }),
          ]);
          clearTimeout(metadataTimer);
          if (!meta) return null;
          const seen = acknowledged.get(sessionID);
          const queue = pendingMessages.get(sessionID);
          const fresh = queue.items;
          let offset = 0;
          let result = null;
          for (let batchNo = 0; batchNo < MAX_BATCHES; batchNo++) {
            const base = {
              event,
              sessionID,
              parentID: meta.parentID,
              directory: meta.directory,
              version: meta.version,
              want_context: wantContext && batchNo === 0,
              messages: [],
            };
            const batch = [];
            while (
              offset + batch.length < fresh.length &&
              batch.length < MAX_MESSAGES
            ) {
              const candidate = fresh[offset + batch.length];
              base.messages.push(candidate.value);
              if (Buffer.byteLength(encode(base)) > MAX_PAYLOAD_BYTES) {
                base.messages.pop();
                break;
              }
              batch.push(candidate);
            }
            const payload = encode(base);
            const remaining = deadline - Date.now();
            if (
              remaining <= 0 ||
              Buffer.byteLength(payload) > MAX_PAYLOAD_BYTES
            )
              break;
            if (batch.length === 0 && offset < fresh.length) break;
            const response = await call(payload, meta.directory, remaining);
            if (response?.context && !result?.context) result = response;
            else if (!result) result = response;
            if (response?.skipped) {
              const discarded = fresh.splice(0);
              const discardedGlobalGap = discarded.some((item) => item.globalGap);
              for (const item of discarded) rememberAcknowledged(seen, item);
              for (const item of callState.overflowIdentities)
                rememberAcknowledged(seen, item);
              for (const item of currentIdentities)
                rememberAcknowledged(seen, item);
              pendingBytesTotal -= queue.bytes;
              queue.bytes = 0;
              queue.gapPending = false;
              queue.gapItem = null;
              if (
                (discardedGlobalGap &&
                  globalOverflow.queuedSession === sessionID) ||
                (callState.overflow &&
                  globalOverflow.queuedSession === null)
              ) {
                globalOverflow.pending = false;
                globalOverflow.queuedSession = null;
              }
              callState.overflow = false;
              break;
            }
            if (
              !response ||
              response.ingestion_paused ||
              response.accepted_messages !== batch.length
            )
              break;
            for (const item of batch) rememberAcknowledged(seen, item);
            offset += batch.length;
            if (offset === fresh.length) break;
          }
          // Keep the bounded unacknowledged queue across compaction, pause and
          // timeout. Overflowed content is represented by a retryable gap marker.
          const acknowledgedItems = fresh.splice(0, offset);
          for (const item of acknowledgedItems) {
            queue.bytes -= item.bytes;
            pendingBytesTotal -= item.bytes;
            if (item.gap) {
              queue.gapPending = false;
              queue.gapItem = null;
            }
            if (item.globalGap && globalOverflow.queuedSession === sessionID) {
              globalOverflow.pending = false;
              globalOverflow.queuedSession = null;
            }
          }
          return result;
        })
        .catch(() => null);
      callState.promise = current;
      pendingCalls.set(sessionID, callState);
      try {
        return await current;
      } finally {
        if (pendingCalls.get(sessionID) === callState) {
          pendingCalls.delete(sessionID);
          if (callState.overflow) {
            markGlobalOverflow();
            void forward(event, { sessionID, messages: [] }, false);
          }
        }
      }
    };

    const inject = (request, result) => {
      if (!result?.context || !Array.isArray(request.system)) return;
      try {
        request.system.push(result.context);
      } catch {}
    };

    await ctx.session.hook("context", async (request) => {
      const want = !injected.has(request.sessionID);
      const result = await forward("context", request, want);
      if (want && result?.context && sessionOrder.has(request.sessionID))
        injected.add(request.sessionID);
      inject(request, result);
    });
    await ctx.session.hook("compaction", async (request) => {
      inject(request, await forward("compaction", request, true));
    });
  },
};
