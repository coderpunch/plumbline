// Self test of the shared helpers of lib.mjs (Spec 13.2 KT-05 and ST-06):
// the sign-in helpers return only on the signed-in layout, the negative
// navigation check cannot pass on a page without a navigation, and the
// GitHub account link waits for its own result (Spec 8.5 "Account link":
// the link returns to /ui/account?result=linked). A Playwright wait for a
// URL returns at once when the page already shows a matching URL, so a
// helper that waits for a URL that the page had before the click checks
// nothing. The test runs against a local server that answers each final
// page slowly: the page commits at once, but its body comes 1.5 s later.
// Run by ../browser_test.go (TestBrowserHelpers) as
// `node selftest.mjs <config.json>`; the config needs only "shots".
import { createServer } from "node:http";
import {
  config, launch, close, newContext, step, assert, eq, signInOIDC, signInGitHub, navWithout, linkGitHub,
} from "./lib.mjs";

const slowMs = 1500;
const adminNav = ["nav-queues", "nav-limits", "nav-api-keys", "nav-sessions", "nav-audit"];

const head = '<!doctype html><html lang="en"><head><meta charset="utf-8"><title>t</title></head><body>';
const nav = (ids) => `<nav data-testid="nav"><ul>${ids.map((id) => `<li><a href="/ui/" data-testid="nav-${id}">${id}</a></li>`).join("")}</ul></nav>`;

// page answers 200 with head at once and the rest of the body after delay
// ms (0: all at once).
function page(res, body, delay = 0) {
  res.writeHead(200, { "content-type": "text/html; charset=utf-8", "cache-control": "no-store" });
  if (delay === 0) {
    res.end(head + body + "</body></html>");
    return;
  }
  res.write(head + "<p>loading</p>" + " ".repeat(2048));
  setTimeout(() => res.end(body + "</body></html>"), delay);
}

function redirect(res, to) {
  res.writeHead(302, { location: to, "cache-control": "no-store" });
  res.end();
}

const server = createServer((req, res) => {
  const u = new URL(req.url, "http://x");
  switch (u.pathname) {
    case "/_fake/oidc/user":
    case "/_fake/oauth/signin":
      res.writeHead(204);
      res.end();
      return;
    case "/ui/sign-in":
      page(res, '<a href="/oidc/authorize" data-testid="sign-in-oidc">OIDC</a><a href="/gh/authorize" data-testid="sign-in-github">GitHub</a>');
      return;
    case "/oidc/authorize":
    case "/gh/authorize":
      redirect(res, "/ui/callback");
      return;
    case "/ui/callback":
      redirect(res, "/ui/");
      return;
    case "/ui/":
      page(res, nav(["orgs", "account", "about"]) + "<h1>Organizations</h1>", slowMs);
      return;
    case "/ui/admin":
      page(res, nav(["orgs", "queues", "account", "about"]));
      return;
    case "/ui/bare":
      page(res, "<h1>No navigation</h1>");
      return;
    case "/gh/link":
      redirect(res, u.searchParams.get("plain") ? "/ui/account" : "/ui/account?result=linked");
      return;
    case "/ui/account":
      if (u.searchParams.get("result") === "linked") {
        page(res, nav(["account"]) + '<p data-testid="flash">The GitHub account is linked.</p><p data-testid="github-linked">linked</p>', slowMs);
        return;
      }
      page(res, nav(["account"]) + `<a href="/gh/link${u.searchParams.get("variant") === "plain" ? "?plain=1" : ""}" data-testid="link-github">Link</a>`);
      return;
    default:
      res.writeHead(404);
      res.end();
  }
});
await new Promise((r) => server.listen(0, "127.0.0.1", r));
const base = `http://127.0.0.1:${server.address().port}`;
config.uiURL = base;
config.fakesURL = base;
config.users = { u: { sub: "u" } };
config.hosts = [];

await launch();
const ctx = await newContext(null);
let current = null;
const shot = () => current;

// rejects returns the message of the error of p, or "" when p resolves.
async function rejects(p) {
  try {
    await p;
    return "";
  } catch (e) {
    return String(e && e.message ? e.message : e);
  }
}

await step("sign-in-oidc-waits-for-layout", async () => {
  current = await signInOIDC(ctx, "u");
  eq(new URL(current.url()).pathname, "/ui/", "path after the sign-in");
  eq(await current.$$eval('[data-testid^="nav-"]', (els) => els.map((e) => e.getAttribute("data-testid"))), ["nav-orgs", "nav-account", "nav-about"], "navigation right after signInOIDC");
  await current.close();
}, shot);

await step("sign-in-github-waits-for-layout", async () => {
  current = await signInGitHub(ctx, "u");
  eq(new URL(current.url()).pathname, "/ui/", "path after the sign-in");
  eq(await current.$$eval('[data-testid^="nav-"]', (els) => els.map((e) => e.getAttribute("data-testid"))), ["nav-orgs", "nav-account", "nav-about"], "navigation right after signInGitHub");
  await current.close();
}, shot);

await step("nav-without-checks-a-navigation", async () => {
  current = await ctx.newPage();
  await current.goto(base + "/ui/bare");
  const empty = await rejects(navWithout(current, adminNav, "member", { timeout: 2000 }));
  assert(empty !== "", "navWithout passed on a page without a navigation");
  await current.goto(base + "/ui/admin");
  eq(await rejects(navWithout(current, adminNav, "member", { timeout: 2000 })), "member navigation has nav-queues", "navWithout on an admin navigation");
  await current.goto(base + "/ui/");
  eq(await navWithout(current, adminNav, "member", { timeout: 5000 }), ["nav-orgs", "nav-account", "nav-about"], "navWithout on a member navigation");
  await current.close();
}, shot);

await step("link-github-waits-for-the-result", async () => {
  current = await ctx.newPage();
  await current.goto(base + "/ui/account");
  await linkGitHub(current);
  const at = new URL(current.url());
  eq([at.pathname, at.searchParams.get("result")], ["/ui/account", "linked"], "URL after the link");
  assert(await current.getByTestId("github-linked").isVisible(), "github-linked is not visible after linkGitHub");
  await current.close();
}, shot);

await step("link-github-refuses-another-return", async () => {
  current = await ctx.newPage();
  await current.goto(base + "/ui/account?variant=plain");
  assert((await rejects(linkGitHub(current, { timeout: 3000 }))) !== "", "linkGitHub passed although the link did not return with result=linked");
  await current.close();
}, shot);

await close();
server.close();
