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
import net, { type AddressInfo } from 'node:net';
import { PlaywrightBrowserInstance } from '../src/browser';

const exe = process.env.BROWSER_E2E_EXECUTABLE;

function listen(server: http.Server): Promise<number> {
  return new Promise((resolve) => server.listen(0, '127.0.0.1', () => resolve((server.address() as AddressInfo).port)));
}

/**
 * Minimal forward proxy, recording every request: absolute-form HTTP, and
 * CONNECT tunnels for https.
 */
function forwardProxy(seen: string[]): { server: http.Server; tunnels: Set<net.Socket> } {
  const tunnels = new Set<net.Socket>();
  const server = http.createServer((req, res) => {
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
  server.on('connect', (req: http.IncomingMessage, client: net.Socket, head: Buffer) => {
    seen.push(`CONNECT ${req.url}`);
    const [host, port] = (req.url ?? '').split(':');
    tunnels.add(client);
    const up = net.connect(Number(port), host, () => {
      client.write('HTTP/1.1 200 Connection Established\r\n\r\n');
      if (head.length) up.write(head);
      up.pipe(client);
      client.pipe(up);
    });
    tunnels.add(up);
    up.on('error', () => client.destroy());
    client.on('error', () => up.destroy());
  });
  return { server, tunnels };
}

/** Close a server without waiting on keep-alive or tunnelled sockets. */
function shutdown(server: http.Server, tunnels: Set<net.Socket> = new Set()): Promise<void> {
  for (const sock of tunnels) sock.destroy();
  server.closeAllConnections();
  return new Promise((r) => server.close(() => r()));
}

/** The value of the last occurrence of `--name=` in a command line. */
function lastSwitch(argv: string[], name: string): string | undefined {
  const hits = argv.filter((a) => a.startsWith(`--${name}=`));
  return hits.length ? hits[hits.length - 1].slice(name.length + 3) : undefined;
}

test('S-375: a real Chromium reaches the proxy (http, https CONNECT) and screenshots, with the service launch options', { skip: !exe && 'BROWSER_E2E_EXECUTABLE not set' }, async () => {
  const target = http.createServer((_req, res) => {
    res.writeHead(200, { 'content-type': 'text/html' });
    res.end('<html><head><title>skquad-e2e-ok</title></head><body>ok</body></html>');
  });
  const seen: string[] = [];
  const { server: proxy, tunnels } = forwardProxy(seen);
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

    // The screenshot path (Playwright's CDPScreenshotNewSurface feature).
    const png = await page.screenshot({});
    assert.ok(png.length > 100 && png.subarray(1, 4).toString() === 'PNG', 'screenshot is a PNG');

    // https goes through the proxy as a CONNECT tunnel. The target is a plain
    // TCP listener, so TLS fails after the tunnel opens; what matters is that
    // Chromium reached the proxy (on the cluster, https never did).
    const tls = net.createServer((sock) => sock.destroy());
    const tlsPort = await new Promise<number>((r) => tls.listen(0, '127.0.0.1', () => r((tls.address() as AddressInfo).port)));
    try {
      await page.goto(`https://127.0.0.1:${tlsPort}/`).catch(() => undefined);
      assert.ok(
        seen.includes(`CONNECT 127.0.0.1:${tlsPort}`),
        `https opened a CONNECT tunnel through the proxy (proxy saw: ${JSON.stringify(seen)})`,
      );
    } finally {
      await new Promise((r) => tls.close(() => r(undefined)));
    }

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
    await shutdown(target);
    await shutdown(proxy, tunnels);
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
