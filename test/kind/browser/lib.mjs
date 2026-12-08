// Shared parts of the browser suites KT-05 and ST-06 (Spec 13.2; M4 Q-12,
// Q-93, Q-94). The Go wrappers (../kt05_test.go, ../st06_test.go) run a
// suite as `node <suite>.mjs <config.json>` and read one JSON line per step
// from stdout: {"step", "ok", "error", "data"}. A step never prints a token,
// a cookie value or a secret: data holds only names, paths, statuses and
// counts.
//
// Design choice: the browser reaches the in-cluster names of the test
// cluster (the fake OIDC issuer, the fake GitHub web flow, the fake gateway
// and the HTTPS listener of plumbline-api) through Chromium's
// --host-resolver-rules: each name maps to a loopback address (127.0.0.1,
// or 127.0.0.2 for the cuttable relay of the live log step), and kind maps the host
// port to a NodePort with the same number as the Service port, so a URL is
// the same inside and outside the cluster (test/kind/README.md, "Web UI").
import { readFileSync, mkdirSync } from "node:fs";
import { join } from "node:path";
import { chromium } from "playwright";

export const config = JSON.parse(readFileSync(process.argv[2], "utf8"));

let browser;

// launch starts Chromium with the host mapping of the config.
export async function launch() {
  const rules = config.hosts.map((h) => `MAP ${h.host} ${h.ip}`).join(", ");
  browser = await chromium.launch({ args: rules ? [`--host-resolver-rules=${rules}`] : [] });
  return browser;
}

export async function close() {
  if (browser) await browser.close();
}

// Watch records, for one browser context, the CSP violations (the
// securitypolicyviolation event and the console messages of Chromium) and
// every script that a page loads from another origin than the page
// (Spec 8.7 "Content Security Policy"; ST-06 "no script from another
// origin").
export class Watch {
  constructor() {
    this.violations = [];
    this.foreignScripts = [];
  }

  async attach(ctx) {
    await ctx.exposeBinding("__ktViolation", (_src, v) => this.violations.push(v));
    await ctx.addInitScript(() => {
      document.addEventListener("securitypolicyviolation", (e) => {
        // eslint-disable-next-line no-undef
        __ktViolation({ directive: e.violatedDirective, blocked: e.blockedURI, page: location.pathname });
      });
    });
    ctx.on("page", (p) => this.page(p));
    for (const p of ctx.pages()) this.page(p);
  }

  page(p) {
    p.on("console", (m) => {
      if (/Content Security Policy/i.test(m.text())) {
        this.violations.push({ console: m.text().slice(0, 300), page: safePath(p.url()) });
      }
    });
    p.on("request", (r) => {
      if (r.resourceType() !== "script") return;
      const frame = r.frame();
      const pageURL = frame ? frame.url() : p.url();
      if (origin(r.url()) !== origin(pageURL)) {
        this.foreignScripts.push({ script: safeURL(r.url()), page: safePath(pageURL) });
      }
    });
  }
}

// newContext opens a browser context that accepts the certificates of the
// test CA (Chromium does not read NODE_EXTRA_CA_CERTS) and is watched by w.
export async function newContext(w, opts = {}) {
  const ctx = await browser.newContext({ ignoreHTTPSErrors: true, ...opts });
  if (w) await w.attach(ctx);
  return ctx;
}

function origin(u) {
  try {
    return new URL(u).origin;
  } catch {
    return "";
  }
}

// safePath keeps the origin and path of a URL: a query can hold a code, a
// state or a token hint.
export function safePath(u) {
  try {
    const x = new URL(u);
    return x.origin + x.pathname;
  } catch {
    return "";
  }
}

const safeURL = safePath;

// step runs fn and prints its result line. A failure saves a screenshot of
// page (when given) under config.shots.
export async function step(name, fn, page) {
  const line = { step: name, ok: true, error: "", data: null };
  try {
    line.data = (await fn()) ?? null;
  } catch (e) {
    line.ok = false;
    // The call log of a Playwright error lists the request headers: never
    // print a cookie, a token or an Authorization value.
    line.error = String(e && e.message ? e.message : e)
      .replace(/((?:set-)?cookie|authorization|x-oidc-id-token)(\s*[:=])[^\n]*/gi, "$1$2 [hidden]")
      .slice(0, 2000);
    const p = typeof page === "function" ? page() : page;
    if (p && config.shots) {
      try {
        mkdirSync(config.shots, { recursive: true });
        await p.screenshot({ path: join(config.shots, `${name}.png`), fullPage: true });
      } catch {
        // the page may be closed
      }
    }
  }
  process.stdout.write(JSON.stringify(line) + "\n");
  return line.ok;
}

export function assert(cond, msg) {
  if (!cond) throw new Error(msg);
}

export function eq(got, want, what) {
  if (JSON.stringify(got) !== JSON.stringify(want)) {
    throw new Error(`${what}: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);
  }
}

// admin calls an admin route of the fakes (test/kind/fakes/ui.go) over the
// NodePort of the fake GitHub API.
export async function admin(method, path, body) {
  const res = await fetch(config.fakesURL + path, {
    method,
    headers: body === undefined ? {} : { "content-type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (res.status >= 300) throw new Error(`${method} ${path}: ${res.status}`);
  const t = await res.text();
  return t === "" ? null : JSON.parse(t);
}

// oidcUser sets the user of the next authorization at the fake OIDC
// provider (config.users holds the claims by name).
export async function oidcUser(name) {
  const c = config.users[name];
  assert(c, `no OIDC user ${name} in the config`);
  await admin("POST", "/_fake/oidc/user", c);
}

// githubUser sets the user of the next authorization at the fake GitHub
// OAuth web flow.
export async function githubUser(login) {
  await admin("POST", `/_fake/oauth/signin?login=${encodeURIComponent(login)}`);
}

// signedIn waits until a page of the UI shows the signed-in layout: the
// URL has left /ui/sign-in, and the Account entry of the navigation, which
// every signed-in page has (Spec 8.6 rules), is visible. A Playwright wait
// for a URL returns at once when the current URL already matches, and a
// click returns when the navigation commits, before the page is parsed;
// so neither alone shows that the page is ready to check.
async function signedIn(page, click) {
  const ui = new URL(config.uiURL).origin;
  await Promise.all([
    page.waitForURL((u) => u.origin === ui && u.pathname.startsWith("/ui/") && u.pathname !== "/ui/sign-in"),
    click(),
  ]);
  await page.getByTestId("nav-account").waitFor({ state: "visible" });
  return page;
}

// signInOIDC signs ctx in with the OIDC mode as the fake user name and
// returns the page on /ui/ (or where the UI sends the user), with the
// signed-in layout loaded.
export async function signInOIDC(ctx, name) {
  await oidcUser(name);
  const page = await ctx.newPage();
  await page.goto(config.uiURL + "/ui/sign-in");
  return signedIn(page, () => page.getByTestId("sign-in-oidc").click());
}

// signInGitHub signs ctx in with the GitHub mode as login.
export async function signInGitHub(ctx, login) {
  await githubUser(login);
  const page = await ctx.newPage();
  await page.goto(config.uiURL + "/ui/sign-in");
  return signedIn(page, () => page.getByTestId("sign-in-github").click());
}

// navWithout checks that the navigation of page has none of ids and
// returns its entries. It first requires the Account entry, which every
// signed-in page has (Spec 8.6 rules), so the check cannot pass on a page
// that has no navigation or is not parsed yet. who names the user in the
// error.
export async function navWithout(page, ids, who, opts = {}) {
  await page.getByTestId("nav-account").waitFor({ state: "visible", timeout: opts.timeout ?? 10_000 });
  const nav = await testids(page, "nav-");
  assert(nav.includes("nav-account"), `${who} navigation has no nav-account entry: ${JSON.stringify(nav)}`);
  for (const id of ids) assert(!nav.includes(id), `${who} navigation has ${id}`);
  return nav;
}

// linkGitHub clicks the GitHub account link of the Account page and waits
// for its result: the link returns to /ui/account?result=linked (Spec 8.5
// "Account link"; internal/ui/account.go), and the page then shows the
// linked account. The wait names the result, so it cannot match the URL
// of the Account page before the click.
export async function linkGitHub(page, opts = {}) {
  const ui = new URL(config.uiURL).origin;
  const timeout = opts.timeout ?? 30_000;
  await Promise.all([
    page.waitForURL((u) => u.origin === ui && u.pathname === "/ui/account" && u.searchParams.get("result") === "linked", { timeout }),
    page.getByTestId("link-github").click({ timeout }),
  ]);
  await page.getByTestId("github-linked").waitFor({ state: "visible", timeout });
}

// testids returns the data-testid values of the elements that match the
// prefix, in page order.
export async function testids(page, prefix) {
  return page.$$eval(`[data-testid^="${prefix}"]`, (els) => els.map((e) => e.getAttribute("data-testid")));
}

// texts returns the trimmed texts of the elements with the testid.
export async function texts(page, id) {
  return page.getByTestId(id).allInnerTexts().then((a) => a.map((s) => s.trim()));
}

// status loads path in page and returns the HTTP status.
export async function status(page, url) {
  const res = await page.goto(url);
  return res ? res.status() : 0;
}

// cookieNames returns the names of the cookies of ctx for url; never the
// values.
export async function cookieNames(ctx, url) {
  return (await ctx.cookies(url)).map((c) => c.name).sort();
}

// cookieAttrs returns the attributes of the named cookie (no value).
export async function cookieAttrs(ctx, url, name) {
  const c = (await ctx.cookies(url)).find((x) => x.name === name);
  if (!c) return null;
  return { name: c.name, path: c.path, secure: c.secure, httpOnly: c.httpOnly, sameSite: c.sameSite, domain: c.domain, session: c.expires === -1 };
}
