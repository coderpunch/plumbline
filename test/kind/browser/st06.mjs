// ST-06 "UI session", browser part (Spec 13.2, Spec 8.7; M4 Q-94): the
// cookies that a real browser gets have HttpOnly, Secure and SameSite=Lax;
// a form POST without the CSRF token and a form POST from another site get
// 403; each page has the Content-Security-Policy of Spec 8.7 and loads no
// script from another origin, in the modes oidc and gateway. The HTTP part
// (4 methods x /ui and /oauth, headers) is in ../st06_test.go. Run by
// ../st06_test.go.
import { config as C, launch, close, Watch, newContext, step, assert, eq, oidcUser, status } from "./lib.mjs";

const ui = new URL(C.uiURL).origin;
const gw = new URL(C.gwURL).origin;
const evil = "https://evil.kt.test";

// setCookies records the attributes (never the values) of each Set-Cookie
// of the responses of page from origin.
function setCookies(page, origin) {
  const seen = [];
  page.on("response", async (r) => {
    if (new URL(r.url()).origin !== origin) return;
    for (const h of await r.headersArray()) {
      if (h.name.toLowerCase() !== "set-cookie") continue;
      for (const line of h.value.split("\n")) {
        const [nv, ...attrs] = line.split(";").map((s) => s.trim());
        const name = nv.slice(0, nv.indexOf("="));
        const a = {};
        for (const x of attrs) {
          const [k, v] = x.split("=");
          a[k.toLowerCase()] = v === undefined ? true : v;
        }
        seen.push({ name, cleared: nv.endsWith("=") || a["max-age"] === "0", attrs: a });
      }
    }
  });
  return seen;
}

function checkCookie(c) {
  const a = c.attrs;
  assert(a.secure === true && a.httponly === true && String(a.samesite).toLowerCase() === "lax" && a.path === "/" && a.domain === undefined,
    `${c.name} attributes ${JSON.stringify(a)}`);
}

const screens = ["/ui/", "/ui/orgs/kt", "/ui/orgs/kt/-/report", `/ui/repos/${C.repos.live}/-/jobs`, `/ui/repos/${C.repos.dash}/-/dashboard`, "/ui/admin/queues", "/ui/account", "/ui/about"];

// visit loads each screen under base and checks the CSP header.
async function visit(page, base, csp) {
  const bad = [];
  for (const p of screens) {
    const res = await page.goto(base + p);
    const got = res ? res.headers()["content-security-policy"] : "";
    if (!res || res.status() !== 200) bad.push(`${p}: status ${res ? res.status() : 0}`);
    else if (got !== csp) bad.push(`${p}: CSP ${got}`);
  }
  eq(bad, [], "screens");
}

await launch();
const w = new Watch();
let page = null;
const shot = () => page;

// 1. The cookies of a sign-in in mode oidc (Spec 8.7 "Cookies").
const ctx = await newContext(w);
await step("cookie-attributes", async () => {
  page = await ctx.newPage();
  const seen = setCookies(page, ui);
  await oidcUser("kt-admin");
  await page.goto(C.uiURL + "/ui/sign-in");
  await Promise.all([page.waitForURL((u) => u.origin === ui && u.pathname === "/ui/"), page.getByTestId("sign-in-oidc").click()]);
  const set = seen.filter((c) => !c.cleared);
  for (const c of set) checkCookie(c);
  const auth = set.find((c) => c.name === "__Host-plb_auth");
  assert(auth, "no __Host-plb_auth cookie at the start of the sign-in");
  eq(auth.attrs["max-age"], "600", "Max-Age of __Host-plb_auth");
  assert(set.some((c) => c.name === "__Host-plb_session"), "no __Host-plb_session cookie");
  return seen.map((c) => ({ name: c.name, cleared: c.cleared, attrs: c.attrs }));
}, shot);

// 2. A form POST of the page without the CSRF field gets 403; the session
// stays.
await step("csrf-form-without-token", async () => {
  await page.goto(C.uiURL + "/ui/account");
  await page.evaluate(() => document.querySelectorAll('form[data-testid="sign-out-form"] input[name="_csrf"]').forEach((e) => e.remove()));
  const [res] = await Promise.all([page.waitForResponse((r) => r.url() === C.uiURL + "/ui/sign-out"), page.getByTestId("sign-out").click()]);
  eq(res.status(), 403, "POST /ui/sign-out without _csrf");
  eq(await status(page, C.uiURL + "/ui/"), 200, "GET /ui/ after the refused POST");
}, shot);

// 3. A form POST from another site with a valid token gets 403
// (Sec-Fetch-Site and Origin of Spec 8.7); the session stays.
await step("cross-site-form", async () => {
  await page.goto(C.uiURL + "/ui/");
  const token = await page.locator('meta[name="csrf-token"]').getAttribute("content");
  await ctx.route(evil + "/**", (r) => r.fulfill({
    contentType: "text/html",
    body: `<form id="f" method="post" action="${C.uiURL}/ui/sign-out"><input type="hidden" name="_csrf" value="${token}"></form>`,
  }));
  const other = await ctx.newPage();
  await other.goto(evil + "/");
  const [res] = await Promise.all([other.waitForResponse((r) => r.url() === C.uiURL + "/ui/sign-out"), other.evaluate(() => document.getElementById("f").submit())]);
  eq(res.status(), 403, "cross-site POST /ui/sign-out");
  await other.close();
  eq(await status(page, C.uiURL + "/ui/"), 200, "GET /ui/ after the cross-site POST");
}, shot);

// 4. Each screen in mode oidc has the CSP of Spec 8.7.
await step("csp-oidc", async () => {
  await visit(page, C.uiURL, C.csp.ui);
}, shot);

// 5. The same in mode gateway, with the end_session origin of the gateway
// discovery in form-action.
await step("csp-gateway", async () => {
  const g = await newContext(w);
  await oidcUser("kt-admin");
  page = await g.newPage();
  eq(await status(page, C.gwURL + "/ui/"), 200, "GET /ui/ through the gateway");
  eq(new URL(page.url()).origin, gw, "origin");
  await visit(page, C.gwURL, C.csp.gw);
}, shot);

// 6. No CSP violation and no script from another origin.
await step("no-foreign-script", async () => {
  eq(w.violations, [], "CSP violations");
  eq(w.foreignScripts, [], "scripts from another origin");
}, null);

await close();
