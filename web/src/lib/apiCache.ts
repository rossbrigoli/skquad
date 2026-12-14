// S-427: a small in-memory cache for useApi GETs.
//
// Pages fetch their data on mount, so every client-side navigation started
// from an empty page and waited for the API again, even for data loaded a
// moment earlier (the dashboard, the squad list). With this cache a page
// shows the last answer for a path at once and refreshes it in the
// background (stale-while-revalidate). Two readers of one path at the same
// time share one request.
//
// Keys carry the signed-in identity, so one user's answers are never
// served to another after a sign-out or a token change. The cache lives
// only in this tab's memory and is bounded.

const MAX_ENTRIES = 200;

type Entry = { data: unknown; seq: number };

const entries = new Map<string, Entry>();
const inflight = new Map<string, Promise<unknown>>();
let nextSeq = 0;

export function apiCacheKey(identity: string, path: string): string {
  return `${identity}\u0000${path}`;
}

// readApiCache returns the cached answer for key, or undefined.
export function readApiCache<T>(key: string): T | undefined {
  const entry = entries.get(key);
  return entry === undefined ? undefined : (entry.data as T);
}

function write(key: string, data: unknown, seq: number) {
  const current = entries.get(key);
  // A slower, older request must not overwrite a newer answer.
  if (current && current.seq > seq) return;
  entries.delete(key);
  entries.set(key, { data, seq });
  if (entries.size > MAX_ENTRIES) {
    const oldest = entries.keys().next().value;
    if (oldest !== undefined) entries.delete(oldest);
  }
}

// fetchShared runs fetcher for key and caches its answer. Without force, a
// caller joins a request for the same key that is already in flight. With
// force (an explicit refresh, usually right after a write) it always starts
// a new request, so it never receives an answer read before the write.
export function fetchShared<T>(key: string, fetcher: () => Promise<T>, force = false): Promise<T> {
  if (!force) {
    const pending = inflight.get(key);
    if (pending) return pending as Promise<T>;
  }
  const seq = ++nextSeq;
  const request = fetcher().then((data) => {
    write(key, data, seq);
    return data;
  });
  inflight.set(key, request);
  const settle = () => {
    if (inflight.get(key) === request) inflight.delete(key);
  };
  request.then(settle, settle);
  return request;
}

// clearApiCache empties the cache (tests; a full sign-out reloads anyway).
export function clearApiCache() {
  entries.clear();
  inflight.clear();
}
