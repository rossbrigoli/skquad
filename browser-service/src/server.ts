/**
 * HTTP server (TG-6 §1–§4): node:http on :8090.
 *
 * - Control API under /v1/* — internal-token auth (BROWSER_INTERNAL_TOKEN);
 *   missing/wrong → 401.
 * - MCP JSON-RPC 2.0 at POST /mcp — authenticated per-call by the session
 *   token injected in every tool `arguments.session`. Validate the session
 *   BEFORE any browser work.
 *
 * JSON-RPC error codes (pinned): -32000 navigation_failed,
 * -32001 session_invalid, -32002 ceiling_exceeded, -32003 browser_busy.
 */

import http from 'node:http';
import crypto from 'node:crypto';
import net, { AddressInfo } from 'node:net';
import os from 'node:os';
import { BrowserInstance } from './browser';
import { BrowserPool, BrowserBusyError } from './pool';
import { AgentMismatchError, Session, SessionStore } from './sessions';
import { checkRequest } from './enforce';
import { reapAndLog } from './reaper';

export const SERVER_NAME = 'skquad-browser-service';
export const SERVER_VERSION = '0.1.0';
export const MCP_PROTOCOL_VERSION = '2025-03-26';
export const DEFAULT_PORT = 8090;
export const EXTRACT_MAX_BYTES = 200_000; // §3: extract ≤ 200 KB

// ---------- error types ----------

export class HttpError extends Error {
  constructor(
    public readonly status: number,
    public readonly body: unknown,
  ) {
    super(`http ${status}`);
    this.name = 'HttpError';
  }
}

export class McpError extends Error {
  constructor(
    public readonly code: number,
    message: string,
  ) {
    super(message);
    this.name = 'McpError';
  }
}

// ---------- helpers ----------

function timingSafeEqualStr(a: string, b: string): boolean {
  const ab = Buffer.from(a, 'utf8');
  const bb = Buffer.from(b, 'utf8');
  if (ab.length !== bb.length) return false;
  return crypto.timingSafeEqual(ab, bb);
}

function sendJson(res: http.ServerResponse, status: number, body: unknown): void {
  const payload = JSON.stringify(body);
  res.writeHead(status, { 'content-type': 'application/json' });
  res.end(payload);
}

async function readJsonBody(req: http.IncomingMessage): Promise<any> {
  const chunks: Buffer[] = [];
  let total = 0;
  for await (const chunk of req) {
    total += (chunk as Buffer).length;
    if (total > 1_048_576) throw new HttpError(413, { error: 'body_too_large' });
    chunks.push(chunk as Buffer);
  }
  if (chunks.length === 0) return {};
  try {
    return JSON.parse(Buffer.concat(chunks).toString('utf8'));
  } catch {
    throw new HttpError(400, { error: 'invalid_json' });
  }
}

function requireInternal(req: http.IncomingMessage, internalToken: string): void {
  const hdr = req.headers['authorization'];
  if (typeof hdr !== 'string' || !hdr.startsWith('Bearer ')) {
    throw new HttpError(401, { error: 'unauthorized' });
  }
  const got = hdr.slice('Bearer '.length).trim();
  if (!timingSafeEqualStr(got, internalToken)) {
    throw new HttpError(401, { error: 'unauthorized' });
  }
}

// ---------- MCP tool catalog (§3) ----------

const SESSION_PROP = { type: 'string', description: 'Session token injected by the gateway driver.' };

export const TOOLS = [
  {
    name: 'browser.navigate',
    description: 'Navigate the session page to an http(s) URL (subject to the navigation ceiling).',
    inputSchema: {
      type: 'object',
      properties: { session: SESSION_PROP, url: { type: 'string', description: 'http/https URL' } },
      required: ['session', 'url'],
    },
  },
  {
    name: 'browser.click',
    description: 'Click a CSS selector on the current page.',
    inputSchema: {
      type: 'object',
      properties: { session: SESSION_PROP, selector: { type: 'string', description: 'CSS selector' } },
      required: ['session', 'selector'],
    },
  },
  {
    name: 'browser.type',
    description: 'Type text into a CSS selector on the current page.',
    inputSchema: {
      type: 'object',
      properties: {
        session: SESSION_PROP,
        selector: { type: 'string', description: 'CSS selector' },
        text: { type: 'string', description: 'Text to type' },
        submit: { type: 'boolean', description: 'Press Enter after typing' },
      },
      required: ['session', 'selector', 'text'],
    },
  },
  {
    name: 'browser.screenshot',
    description: 'PNG screenshot of the page (capped by max_screenshot_bytes).',
    inputSchema: {
      type: 'object',
      properties: {
        session: SESSION_PROP,
        full_page: { type: 'boolean', description: 'Full-page capture' },
      },
      required: ['session'],
    },
  },
  {
    name: 'browser.extract',
    description: 'Visible body text of the current page (≤ 200 KB, untrusted).',
    inputSchema: {
      type: 'object',
      properties: { session: SESSION_PROP },
      required: ['session'],
    },
  },
  {
    name: 'browser.close_session',
    description: 'Close the session and destroy its browser context.',
    inputSchema: {
      type: 'object',
      properties: { session: SESSION_PROP },
      required: ['session'],
    },
  },
] as const;

// ---------- tool execution ----------

async function ensurePage(session: Session) {
  if (!session.page) {
    session.page = await session.context.newPage();
  }
  return session.page;
}

/**
 * Execute one MCP tool call. `session` token MUST be validated before any
 * browser work. Returns the CallToolResult `text` (JSON string).
 */
export async function executeTool(store: SessionStore, name: string, args: any): Promise<string> {
  // ---- session validation FIRST (before touching any browser) ----
  const token = typeof args?.session === 'string' ? args.session : '';
  const session = token ? store.getByToken(token) : undefined;
  if (!session) throw new McpError(-32001, 'session_invalid');
  store.touch(session);

  const tool = TOOL_HANDLERS.get(name);
  if (!tool) throw new McpError(-32602, `unknown_tool:${name}`);
  return tool(store, session, args);
}

type ToolHandler = (store: SessionStore, session: Session, args: any) => Promise<string>;

/** The session's page, or a tool error when nothing was navigated yet. */
function requirePage(session: Session) {
  const page = session.page;
  if (!page) throw toolError('no page in session; call browser.navigate first');
  return page;
}

async function navigateTool(_store: SessionStore, session: Session, args: any): Promise<string> {
  const url = String(args?.url ?? '');
  // Fail-fast pre-check (defense-in-depth: route handler also enforces).
  const decision = await checkRequest(url, session.policy, {
    topLevel: true,
    pagesUsed: session.pagesUsed,
  });
  if (!decision.allowed) throw new McpError(-32002, `ceiling_exceeded:${decision.reason}`);
  const page = await ensurePage(session);
  let title = '';
  session.policyAborted = false;
  try {
    const nav = await page.goto(url);
    title = nav?.title ?? '';
  } catch (err: any) {
    // S-383: only an abort recorded by the route handler is a policy
    // denial. Every other failure (proxy down, DNS dead, Chromium
    // network service broken) is infrastructure and must NOT masquerade
    // as ceiling_exceeded — the gateway maps -32000 to a plain tool
    // error, keeping policy denials and infra failures distinguishable.
    if (session.policyAborted) {
      throw new McpError(-32002, 'ceiling_exceeded:navigation_aborted');
    }
    const netErr = /net::[A-Z_0-9]+/i.exec(String(err?.message ?? err));
    throw new McpError(-32000, `navigation_failed:${netErr?.[0] ?? 'unknown'}`);
  }
  return JSON.stringify({ url, title, page_index: session.pagesUsed });
}

async function clickTool(_store: SessionStore, session: Session, args: any): Promise<string> {
  const selector = String(args?.selector ?? '');
  if (!selector) throw new McpError(-32602, 'selector_required');
  await requirePage(session).click(selector);
  return JSON.stringify({ clicked: selector });
}

async function typeTool(_store: SessionStore, session: Session, args: any): Promise<string> {
  const selector = String(args?.selector ?? '');
  const text = String(args?.text ?? '');
  const submit = !!args?.submit;
  if (!selector) throw new McpError(-32602, 'selector_required');
  await requirePage(session).fill(selector, text, submit);
  return JSON.stringify({ typed: selector });
}

async function screenshotTool(_store: SessionStore, session: Session, args: any): Promise<string> {
  const page = requirePage(session);
  const cap = session.policy.max_screenshot_bytes;
  let buf = await page.screenshot({ fullPage: !!args?.full_page });
  // §4: over cap → clip to viewport (non-full-page); still over → ceiling.
  if (buf.length > cap && args?.full_page) {
    buf = await page.screenshot({ fullPage: false });
  }
  if (buf.length > cap) {
    throw new McpError(-32002, `ceiling_exceeded:screenshot_${buf.length}_gt_${cap}`);
  }
  return JSON.stringify({
    screenshot_b64: buf.toString('base64'),
    bytes: buf.length,
    mime: 'image/png',
  });
}

async function extractTool(_store: SessionStore, session: Session): Promise<string> {
  let text = await requirePage(session).visibleText();
  if (Buffer.byteLength(text, 'utf8') > EXTRACT_MAX_BYTES) {
    text = Buffer.from(text, 'utf8').subarray(0, EXTRACT_MAX_BYTES).toString('utf8');
  }
  return JSON.stringify({ text });
}

async function closeSessionTool(store: SessionStore, session: Session): Promise<string> {
  const id = session.id;
  await store.closeSession(session);
  return JSON.stringify({ closed: id });
}

const TOOL_HANDLERS = new Map<string, ToolHandler>([
  ['browser.navigate', navigateTool],
  ['browser.click', clickTool],
  ['browser.type', typeTool],
  ['browser.screenshot', screenshotTool],
  ['browser.extract', extractTool],
  ['browser.close_session', closeSessionTool],
]);

/** A tool-level failure (isError:true), not a JSON-RPC protocol error. */
class ToolError extends Error {}
function toolError(msg: string): ToolError {
  return new ToolError(msg);
}

// ---------- MCP dispatch ----------

export async function dispatchMcp(store: SessionStore, msg: any): Promise<{ response: any; status: number }> {
  const id = msg?.id ?? null;

  if (msg?.jsonrpc !== '2.0' || typeof msg?.method !== 'string') {
    return {
      response: { jsonrpc: '2.0', id, error: { code: -32600, message: 'invalid_request' } },
      status: 200,
    };
  }

  // Notifications: acknowledged with 202, no body.
  if (id === null && msg.method.startsWith('notifications/')) {
    return { response: null, status: 202 };
  }

  try {
    switch (msg.method) {
      case 'initialize': {
        return {
          response: {
            jsonrpc: '2.0',
            id,
            result: {
              protocolVersion: MCP_PROTOCOL_VERSION,
              capabilities: { tools: {} },
              serverInfo: { name: SERVER_NAME, version: SERVER_VERSION },
            },
          },
          status: 200,
        };
      }
      case 'tools/list': {
        return { response: { jsonrpc: '2.0', id, result: { tools: TOOLS } }, status: 200 };
      }
      case 'tools/call':
        return { response: await callTool(store, id, msg?.params), status: 200 };
      default:
        return {
          response: { jsonrpc: '2.0', id, error: { code: -32601, message: 'method_not_found' } },
          status: 200,
        };
    }
  } catch (err) {
    return {
      response: { jsonrpc: '2.0', id, error: { code: -32603, message: 'internal_error' } },
      status: 200,
    };
  }
}

/** The JSON-RPC response to one tools/call. */
async function callTool(store: SessionStore, id: unknown, params: any): Promise<any> {
  const name = String(params?.name ?? '');
  const args = params?.arguments ?? {};
  try {
    const text = await executeTool(store, name, args);
    return { jsonrpc: '2.0', id, result: { content: [{ type: 'text', text }], isError: false } };
  } catch (err) {
    return toolCallError(id, err);
  }
}

/**
 * Maps a tools/call failure: protocol errors stay JSON-RPC errors (a busy
 * browser is -32003); tool failures are results with isError:true.
 */
function toolCallError(id: unknown, err: unknown): any {
  if (err instanceof McpError) {
    return { jsonrpc: '2.0', id, error: { code: err.code, message: err.message } };
  }
  if (err instanceof BrowserBusyError) {
    return { jsonrpc: '2.0', id, error: { code: -32003, message: 'browser_busy' } };
  }
  const text = err instanceof ToolError ? err.message : `tool_failed:${String((err as Error)?.message ?? err)}`;
  return { jsonrpc: '2.0', id, result: { content: [{ type: 'text', text }], isError: true } };
}

// ---------- in-pod caller refusal (S-375) ----------

/**
 * The only legitimate caller of the control API and /mcp is the tool
 * gateway, which always connects from another pod. A caller whose source
 * address is one of this pod's own addresses is code running inside the
 * pod, e.g. a compromised Chromium renderer, which must not be able to
 * use a stolen internal token or session token. Without NET_RAW/NET_ADMIN
 * (dropped) an in-pod process can only use a source address the pod's netns
 * owns locally: its interface addresses, loopback, link-local and, with
 * IPV6_FREEBIND, an IPv6 prefix's subnet-router anycast. All of those count
 * as in-pod below. /healthz stays open for probes and debugging.
 */
function normalizePeer(addr: string): string {
  let a = addr.trim().toLowerCase();
  const zone = a.indexOf('%');
  if (zone >= 0) a = a.slice(0, zone);
  if (a.startsWith('::ffff:') && net.isIPv4(a.slice(7))) a = a.slice(7);
  return a;
}

function ipv4ToInt(a: string): number | null {
  if (!net.isIPv4(a)) return null;
  return a.split('.').reduce((acc, o) => ((acc << 8) | Number(o)) >>> 0, 0);
}

function intToIpv4(n: number): string {
  return [24, 16, 8, 0].map((sh) => (n >>> sh) & 0xff).join('.');
}

function ipv6ToBigInt(a: string): bigint | null {
  if (!net.isIPv6(a)) return null;
  let s = a;
  const v4 = /(\d+\.\d+\.\d+\.\d+)$/.exec(s);
  if (v4) {
    const n = ipv4ToInt(v4[1]);
    if (n === null) return null;
    s = s.slice(0, -v4[1].length) + `${(n >>> 16).toString(16)}:${(n & 0xffff).toString(16)}`;
  }
  const dbl = s.indexOf('::');
  const head = (dbl >= 0 ? s.slice(0, dbl) : s).split(':').filter((g) => g !== '');
  const tail = dbl >= 0 ? s.slice(dbl + 2).split(':').filter((g) => g !== '') : [];
  const fill = dbl >= 0 ? 8 - head.length - tail.length : 0;
  if (fill < 0) return null;
  const groups = [...head, ...Array<string>(fill).fill('0'), ...tail];
  if (groups.length !== 8) return null;
  return groups.reduce((acc, g) => (acc << 16n) | BigInt(parseInt(g, 16)), 0n);
}

/**
 * Canonical comparison key for an address: the dotted quad for IPv4
 * (v4-mapped IPv6 folded in), the 128-bit value for IPv6, so every textual
 * form of one address (case, zero runs, embedded IPv4) compares equal.
 */
function peerKey(addr: string): string | null {
  const a = normalizePeer(addr);
  if (net.isIPv4(a)) return a;
  const n = ipv6ToBigInt(a);
  if (n === null) return null;
  // v4-mapped in any spelling (::ffff:7f00:1 as well as ::ffff:127.0.0.1).
  if (n >> 32n === 0xffffn) return intToIpv4(Number(n & 0xffffffffn));
  return `v6:${n.toString(16)}`;
}

/**
 * Every address a connection from inside this pod can carry as its source:
 * each interface address, plus each interface prefix's network address
 * (IPv4 network and broadcast too). With IPv6 forwarding on in the pod's
 * netns the kernel adds a local subnet-router anycast route per prefix
 * (e.g. fd00:: for fd00::9/64), and an unprivileged process can bind it
 * with IPV6_FREEBIND and connect to the pod's own address.
 */
export function localInterfaceAddresses(
  ifaces: NodeJS.Dict<os.NetworkInterfaceInfo[]> = os.networkInterfaces(),
): Set<string> {
  const out = new Set<string>();
  for (const list of Object.values(ifaces)) {
    for (const info of list ?? []) {
      out.add(normalizePeer(info.address));
      const prefixAddrs = info.family === 'IPv4' ? ipv4PrefixAddresses(info) : ipv6PrefixAddresses(info);
      for (const a of prefixAddrs) out.add(a);
    }
  }
  return out;
}

/** An IPv4 interface's network and broadcast addresses. */
function ipv4PrefixAddresses(info: os.NetworkInterfaceInfo): string[] {
  const a = ipv4ToInt(info.address);
  const m = ipv4ToInt(info.netmask);
  if (a === null || m === null) return [];
  return [intToIpv4((a & m) >>> 0), intToIpv4(((a & m) | (~m >>> 0)) >>> 0)];
}

/** An IPv6 interface's prefix network address (the subnet-router anycast). */
function ipv6PrefixAddresses(info: os.NetworkInterfaceInfo): string[] {
  const a = ipv6ToBigInt(normalizePeer(info.address));
  const m = ipv6ToBigInt(normalizePeer(info.netmask));
  if (a === null || m === null) return [];
  const netAddr = a & m;
  const groups: string[] = [];
  for (let i = 7; i >= 0; i--) groups.push(((netAddr >> BigInt(i * 16)) & 0xffffn).toString(16));
  return [groups.join(':')];
}

export function isInPodPeer(
  addr: string | undefined,
  localAddrs: () => Set<string> = localInterfaceAddresses,
): boolean {
  if (!addr) return true; // no peer address: fail closed
  const key = peerKey(addr);
  if (key === null) return true; // unparseable: fail closed
  if (net.isIPv4(key)) {
    if (key.startsWith('127.') || key.startsWith('0.')) return true;
  } else {
    const n = BigInt(`0x${key.slice(3)}`);
    if (n === 0n || n === 1n) return true; // :: and ::1
    // fe80::/10 link-local is only reachable on-link, i.e. from this pod.
    if (n >> 118n === 0x3fan) return true;
  }
  for (const own of localAddrs()) {
    if (peerKey(own) === key) return true;
  }
  return false;
}

/**
 * S-375: a local_caller_denied refusal means something inside the pod tried
 * the API, so it is logged as a structured warning: peer, method and path,
 * never headers or bodies. Rate-limited per window so an in-pod flood can't
 * fill the log; suppressed refusals are counted in the next line.
 */
export class DeniedCallerLog {
  private windowStart = 0;
  private logged = 0;
  private suppressed = 0;

  constructor(
    private readonly perWindow = 10,
    private readonly windowMs = 60_000,
    private readonly sink: (line: string) => void = (l) => console.warn(l), // eslint-disable-line no-console
    private readonly now: () => number = Date.now,
  ) {}

  record(peer: string | undefined, method: string, path: string): void {
    const t = this.now();
    if (t - this.windowStart >= this.windowMs) {
      this.windowStart = t;
      this.logged = 0;
    }
    if (this.logged >= this.perWindow) {
      this.suppressed += 1;
      return;
    }
    this.logged += 1;
    const line: Record<string, unknown> = {
      level: 'warn',
      msg: 'local_caller_denied',
      peer: peer ?? null,
      method,
      path: path.slice(0, 200),
    };
    if (this.suppressed > 0) {
      line.suppressed_since_last = this.suppressed;
      this.suppressed = 0;
    }
    this.sink(JSON.stringify(line));
  }
}

const deniedLog = new DeniedCallerLog();

// ---------- control API + routing ----------

export interface ServerDeps {
  store: SessionStore;
  internalToken: string;
  /** Injectable for tests (which call over loopback). Default isInPodPeer. */
  peerIsInPod?: (addr: string | undefined) => boolean;
}

type Route = (deps: ServerDeps, req: http.IncomingMessage, res: http.ServerResponse) => Promise<void>;

export function createRequestHandler(deps: ServerDeps) {
  return async function handle(req: http.IncomingMessage, res: http.ServerResponse): Promise<void> {
    try {
      const url = new URL(req.url ?? '/', 'http://localhost');
      const path = url.pathname;
      const method = req.method ?? 'GET';

      if (!(path === '/healthz' && method === 'GET')) refuseInPodCaller(deps, req, method, path);

      const route = ROUTES.get(`${method} ${path}`);
      if (route) {
        await route(deps, req, res);
        return;
      }

      const delMatch = /^\/v1\/sessions\/(\w+)$/.exec(path);
      if (delMatch && method === 'DELETE') {
        requireInternal(req, deps.internalToken);
        await deps.store.deleteById(delMatch[1]);
        res.writeHead(204); // always, idempotent
        res.end();
        return;
      }

      throw new HttpError(404, { error: 'not_found' });
    } catch (err) {
      if (err instanceof HttpError) {
        sendJson(res, err.status, err.body);
        return;
      }
      sendJson(res, 500, { error: 'internal_error' });
    }
  };
}

/** S-375: a caller inside this pod (the browser itself) gets 403. */
function refuseInPodCaller(deps: ServerDeps, req: http.IncomingMessage, method: string, path: string): void {
  const inPod = (deps.peerIsInPod ?? isInPodPeer)(req.socket.remoteAddress);
  if (inPod) {
    deniedLog.record(req.socket.remoteAddress, method, path);
    throw new HttpError(403, { error: 'local_caller_denied' });
  }
}

// ---- MCP (session-token auth inside; NOT internal-token) ----
async function mcpRoute(deps: ServerDeps, req: http.IncomingMessage, res: http.ServerResponse): Promise<void> {
  const body = await readJsonBody(req);
  const { response, status } = await dispatchMcp(deps.store, body);
  if (response === null) {
    res.writeHead(status);
    res.end();
    return;
  }
  sendJson(res, status, response);
}

// ---- Control API (internal-token auth) ----
async function openSessionRoute(deps: ServerDeps, req: http.IncomingMessage, res: http.ServerResponse): Promise<void> {
  requireInternal(req, deps.internalToken);
  const body = await readJsonBody(req);
  const { agent_id, task_id, resource_id, policy } = body ?? {};
  if (!agent_id || !task_id || !resource_id) {
    throw new HttpError(400, { error: 'binding_required' });
  }
  try {
    const { session: s, reused } = await deps.store.open({ agent_id, task_id, resource_id }, policy);
    // 201 also for a reused session: the gateway expects 201.
    sendJson(res, 201, {
      session_id: s.id,
      token: s.token,
      expires_at: new Date(s.expiresAt).toISOString(),
      ...(reused ? { reused: true } : {}),
    });
  } catch (err) {
    if (err instanceof BrowserBusyError) {
      throw new HttpError(503, { error: 'browser_busy' });
    }
    if (err instanceof AgentMismatchError) {
      throw new HttpError(403, { error: 'agent_mismatch' });
    }
    throw err;
  }
}

async function listSessionsRoute(deps: ServerDeps, req: http.IncomingMessage, res: http.ServerResponse): Promise<void> {
  requireInternal(req, deps.internalToken);
  const now = Date.now();
  const sessions = deps.store.list().map((s) => ({
    id: s.id,
    agent_id: s.agentId,
    task_id: s.taskId,
    resource_id: s.resourceId,
    pages_used: s.pagesUsed,
    idle_seconds: Math.floor((now - s.lastActivityAt) / 1000),
    expires_at: new Date(s.expiresAt).toISOString(),
  }));
  sendJson(res, 200, { sessions });
}

async function sweeperPassRoute(deps: ServerDeps, req: http.IncomingMessage, res: http.ServerResponse): Promise<void> {
  requireInternal(req, deps.internalToken);
  const reaped = deps.store.sweep();
  sendJson(res, 200, { reaped });
}

async function healthzRoute(_deps: ServerDeps, _req: http.IncomingMessage, res: http.ServerResponse): Promise<void> {
  sendJson(res, 200, { ok: true });
}

/** Exact `METHOD path` routes; DELETE /v1/sessions/:id is matched separately. */
const ROUTES = new Map<string, Route>([
  ['POST /mcp', mcpRoute],
  ['POST /v1/sessions', openSessionRoute],
  ['GET /v1/sessions', listSessionsRoute],
  ['POST /v1/sweeper/pass', sweeperPassRoute],
  ['GET /healthz', healthzRoute],
]);

export function createServer(deps: ServerDeps): http.Server {
  return http.createServer(createRequestHandler(deps));
}

// ---------- composition root ----------

export interface StartOptions {
  port?: number;
  poolSize?: number;
  acquireTimeoutMs?: number;
  internalToken?: string;
  instanceFactory?: { create(id: string): Promise<BrowserInstance> | BrowserInstance };
  /** Tests only: override the in-pod caller check (default isInPodPeer). */
  peerIsInPod?: (addr: string | undefined) => boolean;
  /** Fresh instances kept launched ahead of use (env BROWSER_POOL_WARM, default 0 until S-375 step 3). */
  warm?: number;
  /** S-375 per-agent mode: the only agent this pod serves (env BROWSER_AGENT_ID). */
  agentId?: string;
}

const AGENT_ID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

/** Reads a non-negative integer env var; a bad value is a startup error naming it. */
export function nonNegativeIntEnv(name: string, fallback: number, env: NodeJS.ProcessEnv = process.env): number {
  const raw = env[name];
  if (raw === undefined || raw.trim() === '') return fallback;
  const v = Number(raw.trim());
  if (!Number.isInteger(v) || v < 0) {
    throw new Error(`${name} must be a non-negative integer, got ${JSON.stringify(raw)}`);
  }
  return v;
}

/** Reads BROWSER_AGENT_ID; it must be a lowercase UUID when set. */
export function pinnedAgentIdFromEnv(env: NodeJS.ProcessEnv = process.env): string | undefined {
  const raw = env.BROWSER_AGENT_ID?.trim();
  if (!raw) return undefined;
  if (!AGENT_ID_RE.test(raw)) {
    throw new Error('BROWSER_AGENT_ID must be a lowercase UUID');
  }
  return raw;
}

export async function startServer(opts: StartOptions = {}): Promise<{ server: http.Server; store: SessionStore; pool: BrowserPool; port: number }> {
  const port = opts.port ?? Number(process.env.PORT ?? DEFAULT_PORT);
  const poolSize = opts.poolSize ?? Number(process.env.POOL_SIZE ?? 4);
  const acquireTimeoutMs = opts.acquireTimeoutMs ?? Number(process.env.BROWSER_ACQUIRE_TIMEOUT_MS ?? 30_000);
  const internalToken = opts.internalToken ?? process.env.BROWSER_INTERNAL_TOKEN ?? '';
  if (!internalToken) {
    throw new Error('BROWSER_INTERNAL_TOKEN must be set (refusing to run without auth)');
  }

  const factory =
    opts.instanceFactory ??
    {
      create: async (id: string) => {
        const { PlaywrightBrowserInstance } = await import('./browser.js');
        // S-375: no orphan from an earlier session may outlive into the
        // launch of a new browser.
        reapAndLog();
        const inst = new PlaywrightBrowserInstance(id);
        await inst.launch();
        return inst;
      },
    };

  const warm = opts.warm ?? nonNegativeIntEnv('BROWSER_POOL_WARM', 0);
  const pinnedAgentId = opts.agentId ?? pinnedAgentIdFromEnv();
  const pool = new BrowserPool(poolSize, factory, acquireTimeoutMs, warm);
  // S-375: kill processes a closed instance left behind, after every close,
  // before every launch and once a minute (no-op unless Node runs under tini).
  pool.onInstanceClosed = reapAndLog;
  const reapTimer = setInterval(reapAndLog, 60_000);
  reapTimer.unref?.();
  const store = new SessionStore(pool, { pinnedAgentId });
  if (pinnedAgentId) {
    console.log(JSON.stringify({ event: 'browser_pinned_to_agent', agent_id: pinnedAgentId }));
  }
  store.startSweeper(60_000);

  const server = createServer({ store, internalToken, peerIsInPod: opts.peerIsInPod });
  await new Promise<void>((resolve) => server.listen(port, resolve));
  pool.prewarm();
  const actualPort = (server.address() as AddressInfo).port;
  return { server, store, pool, port: actualPort };
}

/* istanbul ignore next */
if (require.main === module) {
  startServer()
    .then(({ server, store, pool, port }) => {
      // eslint-disable-next-line no-console
      console.log(`${SERVER_NAME} listening on :${port}`);
      // Graceful stop on SIGTERM/SIGINT (tini forwards them): stop taking
      // requests, close every Chromium, exit. Hard exit after 10 s.
      let stopping = false;
      const stop = (sig: string) => {
        if (stopping) return;
        stopping = true;
        // eslint-disable-next-line no-console
        console.log(`${SERVER_NAME} ${sig}: shutting down`);
        setTimeout(() => process.exit(0), 10_000).unref();
        store.stopSweeper();
        server.close();
        pool.drain().finally(() => process.exit(0));
      };
      process.on('SIGTERM', () => stop('SIGTERM'));
      process.on('SIGINT', () => stop('SIGINT'));
    })
    .catch((err) => {
      // eslint-disable-next-line no-console
      console.error('failed to start:', err?.message ?? err);
      process.exit(1);
    });
}
