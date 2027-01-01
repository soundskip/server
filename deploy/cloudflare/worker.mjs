const FORMAT = "soundskip-distribution-v1";
const HEX = /^[0-9a-f]{64}$/;
const SNAPSHOT = /^([1-9][0-9]*)-([0-9a-f]{64})$/;
const MAX_METADATA = 8 << 20;
const MAX_DOCUMENT = 1 << 20;
const MAX_ENTRIES = 10_000;
const MAX_TOTAL = 256 << 20;
const MAX_POINTER_TTL = 30;
const MAX_PLAYBACK_RESULTS = 64;
const MAX_PLAYBACK_BYTES = 4 << 20;
const MAX_WRITE = MAX_DOCUMENT + 4096;
const MAX_WRITE_RESPONSE = 64 << 10;
const IO_TIMEOUT_MS = 10_000;
const WRITE_PATHS = new Set([
  "/v1/community/credentials",
  "/v1/community/observations",
  "/v1/community/votes",
  "/v1/community/reports",
]);

class Failure extends Error {
  constructor(status, message) {
    super(message);
    this.status = status;
  }
}

function unavailable() {
  throw new Failure(503, "publication unavailable");
}

function exactFields(object, fields) {
  if (!object || Array.isArray(object) || typeof object !== "object" ||
      Object.keys(object).length !== fields.length ||
      fields.some((field) => !Object.hasOwn(object, field))) unavailable();
}

function integer(value, minimum, maximum) {
  return Number.isSafeInteger(value) && value >= minimum && value <= maximum;
}

function splitSnapshot(value) {
  if (typeof value !== "string") unavailable();
  const match = SNAPSHOT.exec(value);
  if (!match || !integer(Number(match[1]), 1, Number.MAX_SAFE_INTEGER)) unavailable();
  return { revision: Number(match[1]), digest: match[2] };
}

// Duplicate JSON keys must fail before JSON.parse can discard them.
function strictJSON(bytes) {
  const text = new TextDecoder("utf-8", { fatal: true }).decode(bytes);
  let position = 0;
  const string = /"(?:[^"\\\u0000-\u001f]|\\(?:["\\/bfnrt]|u[0-9a-fA-F]{4}))*"/y;
  const primitive = /(?:true|false|null|-?(?:0|[1-9][0-9]*))/y;
  function whitespace() {
    while (/[\t\r\n ]/.test(text[position] ?? "x")) position++;
  }
  function token(pattern) {
    pattern.lastIndex = position;
    const match = pattern.exec(text);
    if (!match) unavailable();
    position = pattern.lastIndex;
    return match[0];
  }
  function value(depth) {
    if (depth > 16) unavailable();
    whitespace();
    if (text[position] === '"') {
      token(string);
    } else if (text[position] === "{" || text[position] === "[") {
      const object = text[position++] === "{";
      const close = object ? "}" : "]";
      const keys = new Set();
      let count = 0;
      whitespace();
      if (text[position] !== close) {
        for (;;) {
          if (++count > MAX_ENTRIES) unavailable();
          whitespace();
          if (object) {
            const key = JSON.parse(token(string));
            if (keys.has(key)) unavailable();
            keys.add(key);
            whitespace();
            if (text[position++] !== ":") unavailable();
          }
          value(depth + 1);
          whitespace();
          if (text[position] !== ",") break;
          position++;
        }
      }
      if (text[position++] !== close) unavailable();
    } else {
      token(primitive);
    }
    whitespace();
  }
  value(0);
  if (position !== text.length) unavailable();
  return JSON.parse(text);
}

function validatePointer(pointer) {
  exactFields(pointer, ["format", "revision", "snapshot", "manifestSha256", "manifestSize"]);
  const snapshot = splitSnapshot(pointer.snapshot);
  if (pointer.format !== FORMAT || pointer.revision !== snapshot.revision ||
      pointer.manifestSha256 !== snapshot.digest ||
      !integer(pointer.manifestSize, 1, MAX_METADATA)) unavailable();
  return pointer;
}

function validateEntries(entries) {
  if (!Array.isArray(entries) || entries.length > MAX_ENTRIES) unavailable();
  let previous = "";
  let total = 0;
  for (const entry of entries) {
    exactFields(entry, ["episodeKey", "sha256", "size"]);
    if (typeof entry.episodeKey !== "string" || !HEX.test(entry.episodeKey) ||
        typeof entry.sha256 !== "string" || !HEX.test(entry.sha256) ||
        entry.episodeKey <= previous || !integer(entry.size, 1, MAX_DOCUMENT)) unavailable();
    total += entry.size;
    if (total > MAX_TOTAL) unavailable();
    previous = entry.episodeKey;
  }
}

function validateManifest(manifest, pointer) {
  exactFields(manifest, ["format", "revision", "parent", "entries", "changesSha256", "changesSize"]);
  if (manifest.format !== FORMAT || manifest.revision !== pointer.revision ||
      typeof manifest.changesSha256 !== "string" || !HEX.test(manifest.changesSha256) ||
      !integer(manifest.changesSize, 1, MAX_METADATA)) unavailable();
  if (manifest.revision === 1) {
    if (manifest.parent !== "") unavailable();
  } else if (splitSnapshot(manifest.parent).revision !== manifest.revision - 1) unavailable();
  validateEntries(manifest.entries);
  return manifest;
}

function validateChanges(changes, manifest) {
  exactFields(changes, ["format", "revision", "parent", "upserts", "deletes"]);
  if (changes.format !== FORMAT || changes.revision !== manifest.revision ||
      changes.parent !== manifest.parent || !Array.isArray(changes.deletes) ||
      changes.deletes.length > MAX_ENTRIES) unavailable();
  validateEntries(changes.upserts);
  const entries = new Map(manifest.entries.map((entry) => [entry.episodeKey, entry]));
  for (const upsert of changes.upserts) {
    const entry = entries.get(upsert.episodeKey);
    if (!entry || entry.sha256 !== upsert.sha256 || entry.size !== upsert.size) unavailable();
  }
  let previous = "";
  for (const key of changes.deletes) {
    if (typeof key !== "string" || !HEX.test(key) || key <= previous || entries.has(key)) unavailable();
    previous = key;
  }
  if (manifest.revision === 1 &&
      (changes.deletes.length !== 0 || changes.upserts.length !== manifest.entries.length)) unavailable();
}

async function sha256(bytes) {
  const hash = new Uint8Array(await crypto.subtle.digest("SHA-256", bytes));
  return Array.from(hash, (byte) => byte.toString(16).padStart(2, "0")).join("");
}

async function verify(bytes, digest, size) {
  if (bytes.length !== size || await sha256(bytes) !== digest) unavailable();
}

function cancel(stream) {
  void stream?.cancel().catch(() => {});
}

async function boundedBody(stream, maximum, status = 503, timeoutStatus = 503) {
  if (!stream) return new Uint8Array();
  const reader = stream.getReader();
  let timedOut = false;
  const timer = setTimeout(() => {
    timedOut = true;
    void reader.cancel().catch(() => {});
  }, IO_TIMEOUT_MS);
  const chunks = [];
  let length = 0;
  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (timedOut) throw new Failure(timeoutStatus, "upstream unavailable");
      if (done) break;
      length += value.byteLength;
      if (length > maximum) throw new Failure(status, status === 413 ? "request too large" : "upstream unavailable");
      chunks.push(value);
    }
  } catch (error) {
    void reader.cancel().catch(() => {});
    throw error;
  } finally {
    clearTimeout(timer);
    reader.releaseLock();
  }
  const bytes = new Uint8Array(length);
  let offset = 0;
  for (const chunk of chunks) {
    bytes.set(chunk, offset);
    offset += chunk.byteLength;
  }
  return bytes;
}

async function withTimeout(operation, status = 503) {
  let timer;
  try {
    return await Promise.race([
      operation(),
      new Promise((_, reject) => {
        timer = setTimeout(() => reject(new Failure(status, "upstream unavailable")), IO_TIMEOUT_MS);
      }),
    ]);
  } finally {
    clearTimeout(timer);
  }
}

async function readObject(storage, key, maximum, missingStatus = 503) {
  return withTimeout(async () => {
    const object = await storage.bucket.get(storage.prefix ? `${storage.prefix}/${key}` : key);
    if (!object) throw new Failure(missingStatus, missingStatus === 404 ? "not found" : "publication unavailable");
    if (!integer(object.size, 1, maximum)) {
      cancel(object.body);
      unavailable();
    }
    const bytes = await boundedBody(object.body, maximum);
    if (bytes.length !== object.size) unavailable();
    return bytes;
  });
}

function objectPrefix(env) {
  const prefix = env.OBJECT_PREFIX === undefined ? "" : env.OBJECT_PREFIX;
  if (typeof prefix !== "string" || prefix.length > 512 ||
      (prefix !== "" && prefix.split("/").some((segment) => !segment || /[^A-Za-z0-9_-]/.test(segment)))) unavailable();
  return prefix;
}

function pointerTTL(env) {
  const value = env.POINTER_TTL_SECONDS ?? String(MAX_POINTER_TTL);
  if (typeof value !== "string" || !/^(?:0|[1-9][0-9]*)$/.test(value) ||
      !integer(Number(value), 0, MAX_POINTER_TTL)) unavailable();
  return Number(value) * 1000;
}

function route(url) {
  const match = /^https?:\/\/[^/?#\\]+(\/[^?#\\]*)$/.exec(url);
  if (!match || match[1].length > 256 || match[1].includes("%")) return null;
  const path = match[1];
  if (path === "/current.json") return { kind: "pointer" };
  if (WRITE_PATHS.has(path)) return { kind: "write", path };
  let parts = /^\/v1\/episodes\/([0-9a-f]{64})\/segments$/.exec(path);
  if (parts) return { kind: "playback", key: parts[1] };
  parts = /^\/snapshots\/([1-9][0-9]*-[0-9a-f]{64})\/(manifest\.json|changes\.json|documents\/([0-9a-f]{64})\.json)$/.exec(path);
  if (!parts || !Number.isSafeInteger(Number(parts[1].split("-")[0]))) return null;
  const snapshot = splitSnapshot(parts[1]);
  return { kind: "artifact", snapshot: parts[1], ...snapshot, artifact: parts[2], key: parts[3] };
}

function jsonResponse(bytes, immutable = false) {
  return new Response(bytes, {
    headers: {
      "Content-Type": "application/json",
      "Content-Length": String(bytes.length),
      "X-Content-Type-Options": "nosniff",
      // HTTP caching of the pointer would add a second TTL after the isolate's TTL.
      "Cache-Control": immutable ? "public, max-age=31536000, immutable" : "no-store",
    },
  });
}

function errorResponse(status, message, allow) {
  const headers = { "Cache-Control": "no-store", "Content-Type": "text/plain; charset=utf-8", "X-Content-Type-Options": "nosniff" };
  if (allow) headers.Allow = allow;
  return new Response(`${message}\n`, { status, headers });
}

function trustedOrigin(value) {
  if (typeof value !== "string") throw new Failure(503, "write forwarding unavailable");
  const url = new URL(value);
  if (url.protocol !== "https:" || url.username || url.password || url.pathname !== "/" ||
      url.search || url.hash || (value !== url.origin && value !== `${url.origin}/`)) {
    throw new Failure(503, "write forwarding unavailable");
  }
  return url.origin;
}

async function forwardWrite(request, env, path, fetchOrigin) {
  const origin = trustedOrigin(env.WRITE_ORIGIN);
  const contentType = request.headers.get("Content-Type") ?? "";
  if (!/^application\/json(?:;\s*charset=utf-8)?$/i.test(contentType) || request.headers.has("Content-Encoding")) {
    throw new Failure(415, "application/json required");
  }
  const length = request.headers.get("Content-Length");
  if (length !== null && (!/^[0-9]+$/.test(length) || Number(length) > MAX_WRITE)) {
    throw new Failure(413, "request too large");
  }
  const body = await boundedBody(request.body, MAX_WRITE, 413, 408);
  if (body.length === 0) throw new Failure(400, "request body required");
  // Build a new request so caller-controlled proxy headers and platform secrets stay out.
  const headers = new Headers({ "Content-Type": contentType, "Cache-Control": "no-store" });
  for (const name of ["Authorization", "Accept"]) {
    const value = request.headers.get(name);
    if (value !== null) headers.set(name, value);
  }
  return withTimeout(async () => {
    let upstream;
    try {
      upstream = await fetchOrigin(`${origin}${path}`, {
        method: "POST", headers, body, redirect: "manual", signal: AbortSignal.timeout(IO_TIMEOUT_MS),
      });
    } catch {
      throw new Failure(502, "write origin unavailable");
    }
    if (upstream.status < 200 || (upstream.status >= 300 && upstream.status < 400)) {
      cancel(upstream.body);
      throw new Failure(502, "write origin unavailable");
    }
    const bytes = await boundedBody(upstream.body, MAX_WRITE_RESPONSE, 502, 502);
    return new Response(upstream.status === 204 || upstream.status === 205 ? null : bytes, {
      status: upstream.status,
      headers: {
        "Content-Type": "application/json", "Cache-Control": "no-store", "X-Content-Type-Options": "nosniff",
      },
    });
  }, 502);
}

export function createWorker({ now = Date.now, fetchOrigin = (...args) => fetch(...args) } = {}) {
  const states = new WeakMap();
  const playbackResults = new Set();
  let playbackBytes = 0;

  function matchesResult(result, storage, pointer, key) {
    return result.bucket === storage.bucket && result.prefix === storage.prefix &&
      result.snapshot === pointer.snapshot && result.key === key;
  }

  function cachedPlayback(storage, pointer, key) {
    for (const result of playbackResults) {
      if (!matchesResult(result, storage, pointer, key)) continue;
      // A fresh pointer must still agree with the manifest size verified on the miss.
      if (result.manifestSize !== pointer.manifestSize) unavailable();
      playbackResults.delete(result);
      playbackResults.add(result);
      return result.bytes;
    }
    return null;
  }

  function rememberPlayback(storage, pointer, key, bytes) {
    for (const result of playbackResults) {
      if (matchesResult(result, storage, pointer, key)) {
        playbackResults.delete(result);
        playbackBytes -= result.bytes.length;
      }
    }
    while (playbackResults.size >= MAX_PLAYBACK_RESULTS || playbackBytes + bytes.length > MAX_PLAYBACK_BYTES) {
      const oldest = playbackResults.values().next().value;
      playbackResults.delete(oldest);
      playbackBytes -= oldest.bytes.length;
    }
    playbackResults.add({ ...storage, snapshot: pointer.snapshot, manifestSize: pointer.manifestSize, key, bytes });
    playbackBytes += bytes.length;
  }

  async function pinPointer(storage, ttl) {
    // Bucket bindings may contain independent publications under different prefixes.
    let namespaces = states.get(storage.bucket);
    if (!namespaces) {
      namespaces = new Map();
      states.set(storage.bucket, namespaces);
    }
    let state = namespaces.get(storage.prefix);
    if (!state) {
      state = { cached: null, highWater: null };
      namespaces.set(storage.prefix, state);
    }
    const startedAt = now();
    const cached = state.cached;
    if (ttl > 0 && cached && startedAt >= cached.startedAt &&
        startedAt < cached.startedAt + Math.min(ttl, cached.ttl)) {
      return { ...cached, ttl: Math.min(ttl, cached.ttl) };
    }
    state.cached = null;
    const bytes = await readObject(storage, "current.json", MAX_METADATA);
    const pointer = validatePointer(strictJSON(bytes));
    if (state.highWater && (pointer.revision < state.highWater.revision ||
        (pointer.revision === state.highWater.revision && pointer.snapshot !== state.highWater.snapshot))) unavailable();
    state.highWater = pointer;
    // Anchor freshness to the R2 read start; cache hits must not extend withdrawal latency.
    const pin = { pointer, bytes, startedAt, ttl };
    assertFresh(pin);
    if (ttl > 0 && (!state.cached || state.cached.startedAt <= startedAt)) state.cached = pin;
    return pin;
  }

  function assertFresh(pin) {
    const age = now() - pin.startedAt;
    if (age < 0 || age >= (pin.ttl || MAX_POINTER_TTL * 1000)) unavailable();
  }

  async function manifestFor(storage, pointer, missingStatus = 503) {
    const bytes = await readObject(storage, `snapshots/${pointer.snapshot}/manifest.json`, MAX_METADATA, missingStatus);
    await verify(bytes, pointer.manifestSha256, pointer.manifestSize ?? bytes.length);
    const manifest = validateManifest(strictJSON(bytes), pointer);
    return { bytes, manifest };
  }

  async function documentFor(storage, snapshot, manifest, key) {
    const entry = manifest.entries.find((entry) => entry.episodeKey === key);
    if (!entry) throw new Failure(404, "not found");
    const bytes = await readObject(storage, `snapshots/${snapshot}/documents/${key}.json`, entry.size);
    await verify(bytes, entry.sha256, entry.size);
    return bytes;
  }

  async function handle(request, env) {
    const target = route(request.url);
    if (!target || (target.kind === "write" && env.ENABLE_WRITE_FORWARDING !== "true")) {
      return errorResponse(404, "not found");
    }
    const write = target.kind === "write";
    if (write ? request.method !== "POST" : !["GET", "HEAD"].includes(request.method)) {
      return errorResponse(405, "method not allowed", write ? "POST" : "GET, HEAD");
    }
    if (write) return forwardWrite(request, env, target.path, fetchOrigin);
    const bucket = env.PUBLICATIONS;
    if (!bucket || typeof bucket.get !== "function") unavailable();
    const storage = { bucket, prefix: objectPrefix(env) };
    if (target.kind === "artifact") {
      const pointer = { snapshot: target.snapshot, revision: target.revision, manifestSha256: target.digest };
      const { bytes, manifest } = await manifestFor(storage, pointer, 404);
      if (target.artifact === "manifest.json") return jsonResponse(bytes, true);
      if (target.key) return jsonResponse(await documentFor(storage, target.snapshot, manifest, target.key), true);
      const changes = await readObject(storage, `snapshots/${target.snapshot}/changes.json`, manifest.changesSize);
      await verify(changes, manifest.changesSha256, manifest.changesSize);
      validateChanges(strictJSON(changes), manifest);
      return jsonResponse(changes, true);
    }
    // Pin one snapshot per request; never fall back to an older generation on an error.
    const pin = await pinPointer(storage, pointerTTL(env));
    if (target.kind === "pointer") return jsonResponse(pin.bytes);
    const { pointer } = pin;
    const cached = cachedPlayback(storage, pointer, target.key);
    if (cached) {
      assertFresh(pin);
      return jsonResponse(cached);
    }
    const { manifest } = await manifestFor(storage, pointer);
    assertFresh(pin);
    const bytes = await documentFor(storage, pointer.snapshot, manifest, target.key);
    assertFresh(pin);
    rememberPlayback(storage, pointer, target.key, bytes);
    return jsonResponse(bytes);
  }

  return {
    async fetch(request, env) {
      let response;
      try {
        response = await handle(request, env);
      } catch (error) {
        response = errorResponse(error instanceof Failure ? error.status : 503,
          error instanceof Failure ? error.message : "service unavailable");
      }
      if (request.method === "HEAD") return new Response(null, { status: response.status, headers: response.headers });
      return response;
    },
  };
}

export default createWorker();
