/**
 * TG-6: Chromium must ALWAYS launch routed through the netguard egress
 * sidecar (docs/tg6-browser-protocol.md §5). These tests pin the launch
 * options that make that true.
 */
import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  CHROMIUM_FEATURES,
  CHROMIUM_NO_CRASHPAD,
  chromiumEnv,
  chromiumLaunchOptions,
  DEFAULT_BROWSER_PROXY,
  instanceTagArg,
  settlesWithin,
} from '../src/browser';

test('default launch routes Chromium through the netguard sidecar proxy', () => {
  const saved = process.env.BROWSER_PROXY;
  delete process.env.BROWSER_PROXY;
  try {
    const opts = chromiumLaunchOptions('/usr/bin/chromium');
    assert.equal(opts.headless, true);
    assert.equal(opts.executablePath, '/usr/bin/chromium');
    assert.ok(
      opts.args.includes(`--proxy-server=${DEFAULT_BROWSER_PROXY}`),
      `expected proxy arg, got: ${JSON.stringify(opts.args)}`,
    );
    // Loopback must NOT bypass the guard either.
    assert.ok(opts.args.includes('--proxy-bypass-list=<-loopback>'));
  } finally {
    if (saved !== undefined) process.env.BROWSER_PROXY = saved;
  }
});

test('BROWSER_PROXY env overrides the sidecar URL', () => {
  const opts = chromiumLaunchOptions('/usr/bin/chromium', 'http://127.0.0.1:9999');
  assert.ok(opts.args.includes('--proxy-server=http://127.0.0.1:9999'));
  assert.ok(!opts.args.includes('--proxy-server=http://127.0.0.1:8888'));
});

test("BROWSER_PROXY='none' disables the proxy (dev-only escape hatch)", () => {
  const opts = chromiumLaunchOptions('/usr/bin/chromium', 'none');
  assert.deepEqual(opts.args, [CHROMIUM_NO_CRASHPAD, CHROMIUM_FEATURES]);
});

test('BROWSER_PROXY env var is read when no explicit proxy passed', () => {
  const saved = process.env.BROWSER_PROXY;
  process.env.BROWSER_PROXY = 'http://127.0.0.1:7777';
  try {
    const opts = chromiumLaunchOptions('/usr/bin/chromium');
    assert.ok(opts.args.includes('--proxy-server=http://127.0.0.1:7777'));
  } finally {
    if (saved === undefined) delete process.env.BROWSER_PROXY;
    else process.env.BROWSER_PROXY = saved;
  }
});


// ---------- S-375: Chromium env allowlist ----------

test('S-375: Chromium never inherits the internal token or other service env', () => {
  const base = {
    BROWSER_INTERNAL_TOKEN: 'secret-token',
    NODE_ENV: 'production',
    PORT: '8090',
    POOL_SIZE: '4',
    PATH: '/usr/bin:/bin',
    LANG: 'C.UTF-8',
    HOME: '/tmp',
  } as NodeJS.ProcessEnv;
  const env = chromiumEnv('/tmp/inst-abc', base);
  assert.equal(env.BROWSER_INTERNAL_TOKEN, undefined);
  assert.equal(env.NODE_ENV, undefined);
  assert.equal(env.PORT, undefined);
  assert.equal(env.HOME, '/tmp/inst-abc');
  assert.equal(env.TMPDIR, '/tmp/inst-abc');
  assert.equal(env.PATH, '/usr/bin:/bin');
  assert.equal(env.LANG, 'C.UTF-8');
  assert.deepEqual(Object.keys(env).sort(), ['HOME', 'LANG', 'PATH', 'TMPDIR']);
});

test('S-375: launch options always carry an explicit env (never inherit process.env)', () => {
  const saved = process.env.BROWSER_INTERNAL_TOKEN;
  process.env.BROWSER_INTERNAL_TOKEN = 'secret-token';
  try {
    const opts = chromiumLaunchOptions('/usr/bin/chromium', 'none');
    assert.ok(opts.env, 'env must be set so Playwright does not pass process.env');
    assert.equal(opts.env.BROWSER_INTERNAL_TOKEN, undefined);
    assert.ok(!JSON.stringify(opts).includes('secret-token'));
  } finally {
    if (saved === undefined) delete process.env.BROWSER_INTERNAL_TOKEN;
    else process.env.BROWSER_INTERNAL_TOKEN = saved;
  }
});

// ---------- S-375 step 2: crashpad off, instance tag, bounded close ----------

test('S-375: Chromium launches without crashpad and carries its instance tag', () => {
  const tag = instanceTagArg('/tmp/inst-Xy12ab');
  assert.equal(tag, '--skquad-instance=inst-Xy12ab');
  const opts = chromiumLaunchOptions('/usr/bin/chromium', undefined, chromiumEnv('/tmp/inst-Xy12ab'), tag);
  assert.ok(opts.args.includes('--disable-crashpad-for-testing'));
  assert.ok(opts.args.includes(tag));
  // Without crashpad, the out-of-process network service aborts every
  // request (Chromium 159): the network service must run in-process.
  const features = opts.args.filter((a) => a.startsWith('--enable-features='));
  assert.equal(features.length, 1, 'exactly one --enable-features switch');
  const list = features[0].slice('--enable-features='.length).split(',');
  assert.ok(list.includes('NetworkServiceInProcess2'));
  // Chromium honours only the last --enable-features: Playwright's own
  // features must be repeated, or they turn off.
  assert.ok(list.includes('CDPScreenshotNewSurface'));
  assert.ok(list.includes('SkipListAccountsWithoutGaiaCookies'));
  assert.ok(opts.args.some((a) => a.startsWith('--proxy-server=')), 'proxy still set');
});

test('S-375: settlesWithin reports a hang without waiting for it', async () => {
  assert.equal(await settlesWithin(Promise.resolve(), 50), true);
  assert.equal(await settlesWithin(Promise.reject(new Error('gone')), 50), true, 'a rejection counts as settled');
  const t0 = Date.now();
  assert.equal(await settlesWithin(new Promise(() => undefined), 30), false);
  assert.ok(Date.now() - t0 < 1000);
});
