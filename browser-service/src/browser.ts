/**
 * Browser abstraction (TG-6 §4).
 *
 * `BrowserInstance` is the seam between the service and a real Chromium process.
 * - `PlaywrightBrowserInstance` wraps playwright-core (headless chromium).
 *   Browsers are NOT downloaded at build/CI time: the executable path comes from
 *   env BROWSER_EXECUTABLE (default 'chromium').
 * - `FakeBrowserInstance` is a deterministic in-memory double used by tests.
 *   Fake pages fire registered route handlers on navigation so the
 *   Context.route(doublestar-all) enforcement path is exercised without Chromium.
 */

import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { killInstanceTree } from './reaper';

// ---------- minimal handle types (framework-agnostic) ----------

export interface RouteRequestInfo {
  /** Absolute URL of the request (top-level, subresource, fetch/XHR, WebSocket). */
  url: string;
  /** Playwright resource type: 'document' | 'script' | 'stylesheet' | 'image' | 'fetch' | 'xhr' | 'websocket' | ... */
  resourceType: string;
}

export interface RouteController {
  abort(): Promise<void>;
  continue(): Promise<void>;
}

export type RouteHandler = (req: RouteRequestInfo, ctrl: RouteController) => Promise<void>;

export interface BrowserPageHandle {
  goto(url: string): Promise<{ title: string }>;
  click(selector: string): Promise<void>;
  fill(selector: string, text: string, submit?: boolean): Promise<void>;
  screenshot(opts: { fullPage?: boolean }): Promise<Buffer>;
  /** Visible body text of the page. */
  visibleText(): Promise<string>;
  close(): Promise<void>;
}

export interface BrowserContextHandle {
  /** Register a route handler (used with the doublestar-all pattern for the security core). */
  route(pattern: string, handler: RouteHandler): Promise<void>;
  newPage(): Promise<BrowserPageHandle>;
  close(): Promise<void>;
}

export interface BrowserInstance {
  readonly id: string;
  launch(): Promise<void>;
  newContext(): Promise<BrowserContextHandle>;
  /** Convenience: create a page inside an existing context. */
  newPage(ctx: BrowserContextHandle): Promise<BrowserPageHandle>;
  close(): Promise<void>;
  isAlive(): boolean;
}

// ---------- playwright-core implementation ----------

/**
 * SECURITY-CORE: Chromium launch options for the quarantine zone.
 *
 * All browser egress MUST flow through the netguard forward proxy
 * (the shared browser-proxy Deployment, docs/tg6-browser-protocol.md §5). The pod's NetworkPolicy
 * denies direct egress, but the proxy arg is what makes Chromium USE the
 * guard (IP pinning, private-space denial, port allowlist). Without it,
 * Chromium would attempt direct connections that only the coarse netpol
 * stops — defense-in-depth requires both.
 *
 * Env BROWSER_PROXY is the proxy URL; the chart and the operator always set
 * it to the shared proxy Service. The loopback default is for local runs
 * (nothing listens there in the cluster: fail closed). Setting it to
 * the literal string 'none' disables the proxy — DEV ONLY, never in the
 * quarantine deployment.
 */
export const DEFAULT_BROWSER_PROXY = 'http://127.0.0.1:8888';

/**
 * S-375: Chromium must not inherit the service's environment. Playwright
 * passes process.env to the browser by default, which put
 * BROWSER_INTERNAL_TOKEN into every Chromium process's environ: one
 * renderer exploit away. Only these variables are passed through; HOME and
 * TMPDIR point at the instance's own directory.
 */
export const CHROMIUM_ENV_ALLOWLIST = [
  'PATH',
  'LANG',
  'LANGUAGE',
  'LC_ALL',
  'TZ',
  'FONTCONFIG_PATH',
  'FONTCONFIG_FILE',
] as const;

export function chromiumEnv(
  instanceDir: string,
  base: NodeJS.ProcessEnv = process.env,
): Record<string, string> {
  const env: Record<string, string> = { HOME: instanceDir, TMPDIR: instanceDir };
  for (const key of CHROMIUM_ENV_ALLOWLIST) {
    const v = base[key];
    if (v !== undefined) env[key] = v;
  }
  return env;
}

/**
 * S-375: no crashpad handler. It double-forks to PID 1, so with it running
 * the reaper (reaper.ts) could not treat every child of PID 1 as an orphan.
 * Crash reporting is off anyway.
 */
export const CHROMIUM_NO_CRASHPAD = '--disable-crashpad-for-testing';

/**
 * S-375: Playwright's own --enable-features list (playwright-core
 * chromiumSwitches.ts, 1.65). Chromium honours only the LAST
 * --enable-features switch, and Playwright puts its own before ours, so
 * CHROMIUM_FEATURES must repeat this list or these features silently turn
 * off. Re-check on every Playwright upgrade; the real-Chromium test
 * (test/chromium-e2e.test.ts) fails if Chromium's command line enables a
 * feature that ours drops.
 */
export const PLAYWRIGHT_ENABLED_FEATURES = ['CDPScreenshotNewSurface', 'SkipListAccountsWithoutGaiaCookies'] as const;

/**
 * S-375: run Chromium's network service inside the browser process.
 * With CHROMIUM_NO_CRASHPAD, Chromium 159's out-of-process network service
 * fails every request with net::ERR_ABORTED before it reaches the proxy, so
 * nothing loads. This was found on the k3s test cluster after #427 shipped
 * (browser-service 0.1.484). Chromium runs without its sandbox, so a
 * separate network-service process was never a boundary and nothing is
 * lost. (The feature without the "2" does not fix it on 159.)
 *
 * NetworkServiceInProcess2 is a Chromium feature flag, not a stable switch:
 * Chromium can rename or remove it, as it did NetworkServiceInProcess. The
 * real-Chromium test (test/chromium-e2e.test.ts) is the canary: on every
 * Chromium or Playwright bump it fails if pages stop reaching the proxy.
 */
export const CHROMIUM_FEATURES = `--enable-features=${[...PLAYWRIGHT_ENABLED_FEATURES, 'NetworkServiceInProcess2'].join(',')}`;

/** S-375: the argument that marks an instance's browser process (see close()). */
export function instanceTagArg(instanceDir: string): string {
  return `--skquad-instance=${path.basename(instanceDir)}`;
}

/** How long a browser or context gets to close before it is killed. */
export const CLOSE_TIMEOUT_MS = 5_000;

/** How long a Chromium launch may take (Playwright's default is 180 s). */
export const LAUNCH_TIMEOUT_MS = 30_000;

/** `p`, or a rejection with Error(`${what}_timeout`) after `ms`. */
export function within<T>(p: Promise<T>, ms: number, what: string): Promise<T> {
  return new Promise<T>((resolve, reject) => {
    const t = setTimeout(() => reject(new Error(`${what}_timeout`)), ms);
    p.then(
      (v) => {
        clearTimeout(t);
        resolve(v);
      },
      (e: unknown) => {
        clearTimeout(t);
        reject(e instanceof Error ? e : new Error(String(e)));
      },
    );
  });
}

/** Resolve true if `p` settles within `ms`, false otherwise. Never rejects. */
export function settlesWithin(p: Promise<unknown>, ms: number): Promise<boolean> {
  return new Promise((resolve) => {
    const t = setTimeout(() => resolve(false), ms);
    p.then(
      () => {
        clearTimeout(t);
        resolve(true);
      },
      () => {
        clearTimeout(t);
        resolve(true);
      },
    );
  });
}

export function chromiumLaunchOptions(
  executablePath: string,
  proxyUrl: string | undefined = process.env.BROWSER_PROXY,
  env: Record<string, string> = chromiumEnv(os.tmpdir()),
  tagArg?: string,
): {
  headless: true;
  executablePath: string;
  args: string[];
  env: Record<string, string>;
  timeout: number;
} {
  const args: string[] = [CHROMIUM_NO_CRASHPAD, CHROMIUM_FEATURES];
  if (tagArg) args.push(tagArg);
  const proxy = proxyUrl ?? DEFAULT_BROWSER_PROXY;
  if (proxy !== 'none') {
    args.push(`--proxy-server=${proxy}`);
    // No bypasses: even localhost targets must traverse the guard (it denies them).
    args.push('--proxy-bypass-list=<-loopback>');
  }
  return { headless: true, executablePath, args, env, timeout: LAUNCH_TIMEOUT_MS };
}

/**
 * S-375: each Chromium instance gets its own HOME/TMPDIR, so nothing one
 * instance writes there (NSS db, fontconfig cache, crash dumps) is read by
 * a later instance. The directory is removed when the instance closes or
 * its browser disconnects (crash, OOM kill).
 */
export function instanceRoot(): string {
  return process.env.BROWSER_INSTANCE_ROOT || os.tmpdir();
}

export function removeInstanceDir(dir: string | null): void {
  if (!dir) return;
  try {
    fs.rmSync(dir, { recursive: true, force: true });
  } catch {
    // best effort: a leftover dir is wiped with the pod's emptyDir
  }
}

/* eslint-disable @typescript-eslint/no-explicit-any */
export class PlaywrightBrowserInstance implements BrowserInstance {
  readonly id: string;
  private browser: import('playwright-core').Browser | null = null;
  private readonly executablePath: string;
  private instanceDir: string | null = null;
  private tagArg: string | null = null;
  /** Overridable for tests. */
  closeTimeoutMs = CLOSE_TIMEOUT_MS;

  constructor(id: string, executablePath?: string) {
    this.id = id;
    this.executablePath = executablePath ?? process.env.BROWSER_EXECUTABLE ?? 'chromium';
  }

  // NOTE: launch() always routes Chromium through the netguard egress
  // proxy (see chromiumLaunchOptions). Never add direct egress here.

  async launch(): Promise<void> {
    const { chromium } = await import('playwright-core');
    const root = instanceRoot();
    let dir: string;
    try {
      dir = fs.mkdtempSync(path.join(root, 'inst-'));
    } catch (err) {
      const why = (err as Error)?.message ?? String(err);
      const src = process.env.BROWSER_INSTANCE_ROOT ? 'BROWSER_INSTANCE_ROOT' : 'the OS temp dir';
      throw new Error(`cannot create a Chromium instance dir under ${root} (${src}): ${why}`);
    }
    this.instanceDir = dir;
    const tagArg = instanceTagArg(dir);
    this.tagArg = tagArg;
    try {
      this.browser = await chromium.launch(
        chromiumLaunchOptions(this.executablePath, undefined, chromiumEnv(dir), tagArg),
      );
    } catch (err) {
      this.instanceDir = null;
      // A launch that timed out may have left a browser running.
      killInstanceTree(tagArg);
      removeInstanceDir(dir);
      throw err;
    }
    this.browser.on('disconnected', () => {
      this.browser = null;
      // Crash or kill: wipe the instance's files too, not only on close().
      // On a normal close() this also fires, so the dir may be removed twice;
      // removeInstanceDir uses force: true, so the second call is a no-op.
      if (this.instanceDir === dir) this.instanceDir = null;
      removeInstanceDir(dir);
    });
  }

  async newContext(): Promise<BrowserContextHandle> {
    if (!this.browser) throw new Error('browser not launched');
    const ctx = await this.browser.newContext({
      // Session isolation: no persistence (§4).
      storageState: undefined,
      // S-375: Playwright accepts downloads by default and stores them in a
      // shared /tmp/playwright-artifacts-* dir, readable by every process of
      // the same uid. No tool exposes downloads, so refuse them.
      acceptDownloads: false,
    });
    return new PlaywrightContextHandle(ctx);
  }

  async newPage(ctx: BrowserContextHandle): Promise<BrowserPageHandle> {
    return ctx.newPage();
  }

  /**
   * Close the browser. If it does not close within closeTimeoutMs (it hangs,
   * or a renderer stopped it with SIGSTOP), its whole process tree is killed,
   * found by the instance's tag argument, so a stuck instance never keeps
   * its processes or its pool slot.
   */
  async close(): Promise<void> {
    if (this.browser) {
      const b = this.browser;
      this.browser = null;
      const closed = await settlesWithin(b.close(), this.closeTimeoutMs);
      if (!closed && this.tagArg) {
        const killed = killInstanceTree(this.tagArg);
        // eslint-disable-next-line no-console
        console.warn(
          JSON.stringify({ level: 'warn', msg: 'browser_close_timeout_killed', instance: this.id, killed }),
        );
      }
    }
    const dir = this.instanceDir;
    this.instanceDir = null;
    removeInstanceDir(dir);
  }

  isAlive(): boolean {
    return this.browser !== null && this.browser.isConnected();
  }
}

class PlaywrightContextHandle implements BrowserContextHandle {
  constructor(private readonly ctx: import('playwright-core').BrowserContext) {}

  async route(pattern: string, handler: RouteHandler): Promise<void> {
    await this.ctx.route(pattern, async (route: any) => {
      const req = route.request();
      const ctrl: RouteController = {
        abort: () => route.abort().catch(() => undefined),
        continue: () => route.continue().catch(() => undefined),
      };
      await handler({ url: req.url(), resourceType: req.resourceType() }, ctrl);
    });
  }

  async newPage(): Promise<BrowserPageHandle> {
    const page = await this.ctx.newPage();
    return new PlaywrightPageHandle(page);
  }

  async close(): Promise<void> {
    await this.ctx.close().catch(() => undefined);
  }
}

class PlaywrightPageHandle implements BrowserPageHandle {
  constructor(private readonly page: import('playwright-core').Page) {}

  async goto(url: string): Promise<{ title: string }> {
    await this.page.goto(url, { waitUntil: 'domcontentloaded' });
    const title = (await this.page.title().catch(() => '')) ?? '';
    return { title };
  }

  async click(selector: string): Promise<void> {
    await this.page.click(selector);
  }

  async fill(selector: string, text: string, submit?: boolean): Promise<void> {
    await this.page.fill(selector, text);
    if (submit) {
      await this.page.press(selector, 'Enter');
    }
  }

  async screenshot(opts: { fullPage?: boolean }): Promise<Buffer> {
    const buf = await this.page.screenshot({ fullPage: !!opts.fullPage, type: 'png' });
    return Buffer.from(buf);
  }

  async visibleText(): Promise<string> {
    const t = await this.page.evaluate('document.body.innerText');
    return typeof t === 'string' ? t : String(t ?? '');
  }

  async close(): Promise<void> {
    await this.page.close().catch(() => undefined);
  }
}

// ---------- fake implementation for tests ----------

export class RouteAbortedError extends Error {
  readonly aborted = true;
  constructor(public readonly url: string) {
    super(`navigation aborted by route handler: ${url}`);
    this.name = 'RouteAbortedError';
  }
}

export class FakePage implements BrowserPageHandle {
  closed = false;
  clicks: string[] = [];
  typed: Array<{ selector: string; text: string; submit?: boolean }> = [];
  constructor(
    private readonly ctx: FakeContext,
    public screenshotSize: number = 1024,
    public text: string = 'fake visible page text',
  ) {}

  async goto(url: string): Promise<{ title: string }> {
    // Fire the context's route handlers exactly like Chromium would for a
    // top-level navigation. gotoVia simulates a server-side redirect: the
    // route sees the final URL, so a redirect into a denied host aborts
    // mid-navigation. If any handler aborts, navigation fails with
    // net::ERR_FAILED — like Chromium.
    const routedUrl = this.ctx.gotoVia ?? url;
    const result = await this.ctx.fireRoute({ url: routedUrl, resourceType: 'document' });
    if (result === 'aborted') throw new Error(`page.goto: net::ERR_FAILED at ${routedUrl}`);
    // S-383 test hook: simulate an infrastructure failure (proxy down, DNS
    // dead, broken network service) after routing, as Chromium would hit it.
    if (this.ctx.gotoError) throw new Error(`page.goto: ${this.ctx.gotoError} at ${url}`);
    return { title: `Fake: ${url}` };
  }

  async click(selector: string): Promise<void> {
    this.clicks.push(selector);
  }

  async fill(selector: string, text: string, submit?: boolean): Promise<void> {
    this.typed.push({ selector, text, submit });
  }

  async screenshot(opts: { fullPage?: boolean }): Promise<Buffer> {
    // fullPage screenshots are larger than viewport-only ones, like reality.
    const size = opts.fullPage ? this.screenshotSize * 4 : this.screenshotSize;
    return Buffer.alloc(size, 0x51);
  }

  async visibleText(): Promise<string> {
    return this.text;
  }

  async close(): Promise<void> {
    this.closed = true;
  }
}

export class FakeContext implements BrowserContextHandle {
  closed = false;
  pages: FakePage[] = [];
  routeHandlers: RouteHandler[] = [];
  /** S-383: when set, FakePage.goto throws it (see FakeOptions.gotoError). */
  gotoError?: string;
  /** S-383: route URL during goto (see FakeOptions.gotoVia). */
  gotoVia?: string;
  /** How many requests were allowed vs aborted (observable in tests). */
  allowedCount = 0;
  abortedCount = 0;

  constructor(public readonly ownerInstanceId: string) {}

  async route(pattern: string, handler: RouteHandler): Promise<void> {
    if (pattern !== '**/*') throw new Error(`unexpected route pattern: ${pattern}`);
    this.routeHandlers.push(handler);
  }

  async newPage(): Promise<BrowserPageHandle> {
    const p = new FakePage(this);
    this.pages.push(p);
    return p;
  }

  /** Test helper: run all registered route handlers for a synthetic request. */
  async fireRoute(req: RouteRequestInfo): Promise<'aborted' | 'continued'> {
    let result: string = 'continued';
    for (const h of this.routeHandlers) {
      const ctrl: RouteController = {
        abort: async () => {
          result = 'aborted';
          this.abortedCount++;
        },
        continue: async () => {
          this.allowedCount++;
        },
      };
      await h(req, ctrl);
      if (result === 'aborted') break;
    }
    if (this.routeHandlers.length === 0) this.allowedCount++;
    return result as 'aborted' | 'continued';
  }

  async close(): Promise<void> {
    this.closed = true;
  }
}

export interface FakeOptions {
  screenshotSize?: number;
  text?: string;
  /** S-383: when set, goto() throws this message (simulated infra failure). */
  gotoError?: string;
  /** S-383: URL the route handler sees during goto (simulated redirect target). */
  gotoVia?: string;
}

export class FakeBrowserInstance implements BrowserInstance {
  readonly id: string;
  launched = false;
  closed = false;
  contexts: FakeContext[] = [];
  screenshotSize: number;
  text: string;
  gotoError?: string;
  gotoVia?: string;

  constructor(id: string, opts: FakeOptions = {}) {
    this.id = id;
    this.screenshotSize = opts.screenshotSize ?? 1024;
    this.text = opts.text ?? 'fake visible page text';
    this.gotoError = opts.gotoError;
    this.gotoVia = opts.gotoVia;
  }

  async launch(): Promise<void> {
    this.launched = true;
  }

  async newContext(): Promise<BrowserContextHandle> {
    if (!this.launched || this.closed) throw new Error('instance not usable');
    const ctx = new FakeContext(this.id);
    ctx.gotoError = this.gotoError;
    ctx.gotoVia = this.gotoVia;
    this.contexts.push(ctx);
    return ctx;
  }

  async newPage(ctx: BrowserContextHandle): Promise<BrowserPageHandle> {
    return ctx.newPage();
  }

  async close(): Promise<void> {
    this.closed = true;
  }

  isAlive(): boolean {
    return this.launched && !this.closed;
  }

  /** Test helper: simulate a Chromium crash. */
  crash(): void {
    this.closed = true;
  }
}
