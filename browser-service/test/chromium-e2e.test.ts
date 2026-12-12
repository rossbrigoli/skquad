/**
 * S-375: a real Chromium, launched exactly as the service launches it
 * (PlaywrightBrowserInstance + chromiumLaunchOptions), must load a page
 * through the egress proxy.
 *
 * Unit tests only pin the launch arguments. A flag that breaks Chromium's
 * network stack passes them: --disable-crashpad-for-testing (#427) made
 * every request fail with net::ERR_ABORTED before it reached the proxy,
 * and it was found only on the k3s test cluster. This test needs no
 * network: the target and a minimal forward proxy both listen on loopback,
 * and --proxy-bypass-list=<-loopback> sends loopback through the proxy.
 *
 * Runs only when BROWSER_E2E_EXECUTABLE names a Chromium binary (CI
 * installs one; see .github/workflows/ci.yml). Skipped otherwise.
 */
import { test } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import type { AddressInfo } from 'node:net';
import { PlaywrightBrowserInstance } from '../src/browser';

const exe = process.env.BROWSER_E2E_EXECUTABLE;

function listen(server: http.Server): Promise<number> {
  return new Promise((resolve) => server.listen(0, '127.0.0.1', () => resolve((server.address() as AddressInfo).port)));
}

/** Minimal HTTP forward proxy (absolute-form GET only), counting requests. */
function forwardProxy(seen: string[]): http.Server {
  return http.createServer((req, res) => {
    seen.push(`${req.method} ${req.url}`);
    let target: URL;
    try {
      target = new URL(req.url ?? '');
    } catch {
      res.writeHead(400).end();
      return;
    }
    const up = http.request(
      { host: target.hostname, port: target.port, path: target.pathname + target.search, method: req.method, headers: req.headers },
      (upRes) => {
        res.writeHead(upRes.statusCode ?? 502, upRes.headers);
        upRes.pipe(res);
      },
    );
    up.on('error', () => res.writeHead(502).end());
    req.pipe(up);
  });
}

/** The value of the last occurrence of `--name=` in a command line. */
function lastSwitch(argv: string[], name: string): string | undefined {
  const hits = argv.filter((a) => a.startsWith(`--${name}=`));
  return hits.length ? hits[hits.length - 1].slice(name.length + 3) : undefined;
}

test('S-375: a real Chromium loads a page through the proxy with the service launch options', { skip: !exe && 'BROWSER_E2E_EXECUTABLE not set' }, async () => {
  const target = http.createServer((_req, res) => {
    res.writeHead(200, { 'content-type': 'text/html' });
    res.end('<html><head><title>skquad-e2e-ok</title></head><body>ok</body></html>');
  });
  const seen: string[] = [];
  const proxy = forwardProxy(seen);
  const targetPort = await listen(target);
  const proxyPort = await listen(proxy);

  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'bsvc-e2e-'));
  const saved = { proxy: process.env.BROWSER_PROXY, root: process.env.BROWSER_INSTANCE_ROOT };
  process.env.BROWSER_PROXY = `http://127.0.0.1:${proxyPort}`;
  process.env.BROWSER_INSTANCE_ROOT = root;
  const instance = new PlaywrightBrowserInstance('e2e', exe);
  try {
    await instance.launch();
    const ctx = await instance.newContext();
    const page = await ctx.newPage();
    const url = `http://127.0.0.1:${targetPort}/`;
    const res = await page.goto(url);
    assert.equal(res?.title, 'skquad-e2e-ok', 'page loaded');
    assert.ok(
      seen.some((l) => l.startsWith('GET ') && l.includes(`127.0.0.1:${targetPort}`)),
      `the request went through the proxy (proxy saw: ${JSON.stringify(seen)})`,
    );

    // Chromium honours only the last --enable-features switch. Every feature
    // an earlier switch enables (Playwright's own) must survive in the last.
    const pid = findBrowserPid('--skquad-instance=' + path.basename(fs.readdirSync(root)[0] ?? ''));
    if (process.platform === 'linux') assert.ok(pid !== undefined, 'found the browser process by its instance tag');
    if (pid !== undefined) {
      const argv = fs.readFileSync(`/proc/${pid}/cmdline`, 'utf8').split('\0');
      const all = argv.filter((a) => a.startsWith('--enable-features=')).flatMap((a) => a.slice(18).split(','));
      const last = new Set((lastSwitch(argv, 'enable-features') ?? '').split(','));
      const dropped = all.filter((f) => f && !last.has(f));
      assert.deepEqual(dropped, [], 'features enabled by an earlier --enable-features are dropped by ours');
    }
  } finally {
    await instance.close();
    await new Promise((r) => target.close(r));
    await new Promise((r) => proxy.close(r));
    fs.rmSync(root, { recursive: true, force: true });
    restore('BROWSER_PROXY', saved.proxy);
    restore('BROWSER_INSTANCE_ROOT', saved.root);
  }
});

function restore(key: string, value: string | undefined): void {
  if (value === undefined) delete process.env[key];
  else process.env[key] = value;
}

/** The browser process (the one carrying the instance tag and no --type=). */
function findBrowserPid(tag: string): number | undefined {
  if (process.platform !== 'linux') return undefined;
  for (const d of fs.readdirSync('/proc')) {
    if (!/^\d+$/.test(d)) continue;
    try {
      const argv = fs.readFileSync(`/proc/${d}/cmdline`, 'utf8').split('\0');
      if (argv.includes(tag) && !argv.some((a) => a.startsWith('--type='))) return Number(d);
    } catch {
      // gone, or not readable
    }
  }
  return undefined;
}
