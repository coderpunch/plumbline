// KT-05 "Browser tests of the Web UI" (Spec 13.2; FR-UI-007..012, FR-UI-015;
// M4 Q-12, Q-93, C-18): each screen, Run job, Create/Rebase, the live log
// with a reconnect, the pages without JavaScript, dark mode (also with a
// blocked localStorage), the documentation link, the RBAC filter for the
// roles admin, operator and viewer and for a linked user, the Packages
// screen with its Run action (M5 Q-37), the GitHub mode,
// the sign-out in the modes oidc and gateway with the redirect to the
// identity provider (form-action of Spec 8.7), and no CSP violation and no
// script from another origin on any page. Run by ../kt05_test.go.
import {
  config as C, launch, close, Watch, newContext, step, assert, eq, admin, oidcUser, githubUser,
  signInOIDC, signInGitHub, navWithout, linkGitHub, testids, texts, status, cookieAttrs, cookieNames, safePath,
} from "./lib.mjs";

const ui = new URL(C.uiURL).origin;
const gw = new URL(C.gwURL).origin;
const live = C.repos.live;
const dash = C.repos.dash;
const linked = C.repos.linked;
const repoPath = (r, tail) => `${C.uiURL}/ui/repos/${r}/-/${tail}`;
const adminNav = ["nav-queues", "nav-limits", "nav-api-keys", "nav-sessions", "nav-audit"];

// until polls fn every 250 ms until it returns a true value.
async function until(fn, ms, what) {
  const end = Date.now() + ms;
  for (;;) {
    const v = await fn();
    if (v) return v;
    if (Date.now() > end) throw new Error(`timeout after ${ms} ms: ${what}`);
    await new Promise((r) => setTimeout(r, 250));
  }
}

async function jobIDs(page) {
  return page.$$eval('[data-testid="job-link"]', (els) => els.map((e) => e.textContent.trim()));
}

// csrfPost submits a form POST with the CSRF token of the page from the
// page itself, as a form of the page would (Spec 8.7 "CSRF"), and returns
// the status of the first answer (a redirect is not followed for the
// status). The POST goes through Chromium, because only Chromium maps the
// cluster names (--host-resolver-rules); the request API of Playwright
// resolves them in Node.
async function csrfPost(page, url, form) {
  const token = await page.locator('meta[name="csrf-token"]').getAttribute("content");
  const answer = page.waitForResponse((r) => r.url() === url && r.request().method() === "POST");
  // The new document (the 403 page, or the target of the 303) must load
  // before the next navigation of the step.
  const loaded = page.waitForEvent("load");
  await page.evaluate(({ action, fields }) => {
    const f = document.createElement("form");
    f.method = "post";
    f.action = action;
    for (const [k, v] of Object.entries(fields)) {
      const i = document.createElement("input");
      i.type = "hidden";
      i.name = k;
      i.value = v;
      f.appendChild(i);
    }
    document.body.appendChild(f);
    f.submit();
  }, { action: url, fields: { _csrf: token, ...form } });
  const res = await answer;
  await loaded;
  return res.status();
}

async function navIDs(page) {
  return testids(page, "nav-");
}

await launch();
const w = new Watch();
let page = null;
const shot = () => page;

// 1. Without a session a page request goes to the sign-in page with the
// return path (Spec 8.7 "Order of the UI checks" step 5); the sign-in page
// offers the modes of ui.signInModes and shows the CLI version.
const anon = await newContext(w);
await step("sign-in-page", async () => {
  page = await anon.newPage();
  eq(await status(page, C.uiURL + "/ui/orgs/kt"), 200, "GET /ui/orgs/kt without a session");
  const at = new URL(page.url());
  eq([at.origin, at.pathname, at.searchParams.get("return")], [ui, "/ui/sign-in", "/ui/orgs/kt"], "redirect to the sign-in page");
  eq((await testids(page, "sign-in-")).filter((x) => x !== "sign-in").sort(), ["sign-in-github", "sign-in-oidc"], "sign-in links");
  eq((await texts(page, "cli-version"))[0], C.cliVersion, "CLI version on the sign-in page");
  return { path: new URL(page.url()).pathname };
}, shot);

// 2. Mode oidc with PKCE: the callback returns to the return path (Spec 8.5
// step 6); the session cookie has the attributes of Spec 8.7.
const adminCtx = await newContext(w);
let adminPage = null;
await step("admin-sign-in-oidc", async () => {
  await oidcUser("kt-admin");
  page = adminPage = await adminCtx.newPage();
  await page.goto(C.uiURL + "/ui/sign-in?return=" + encodeURIComponent("/ui/orgs/kt"));
  await Promise.all([page.waitForURL((u) => u.origin === ui && u.pathname === "/ui/orgs/kt"), page.getByTestId("sign-in-oidc").click()]);
  const c = await cookieAttrs(adminCtx, C.uiURL, "__Host-plb_session");
  assert(c, "no __Host-plb_session cookie");
  eq([c.secure, c.httpOnly, c.sameSite, c.path, c.domain.startsWith(".")], [true, true, "Lax", "/", false], "session cookie attributes");
  await page.goto(C.uiURL + "/ui/account");
  eq((await texts(page, "account-role"))[0], "admin", "account role");
  eq((await texts(page, "account-mode"))[0], "oidc", "account mode");
  const reqs = await admin("GET", "/_fake/oidc/requests");
  const auth = reqs.filter((r) => r.Path.endsWith("/authorize")).pop();
  assert(auth && auth.Query.code_challenge_method?.[0] === "S256", "authorization request without PKCE S256");
  return { cookies: await cookieNames(adminCtx, C.uiURL) };
}, shot);

// 3. Each screen answers 200 for an admin, with the full navigation.
await step("screens-admin", async () => {
  page = adminPage;
  const paths = [
    "/ui/", "/ui/orgs/kt", "/ui/orgs/kt/-/report", "/ui/orgs/kt/-/libyears",
    `/ui/repos/${live}/-/libyears`, `/ui/repos/${live}/-/pulls`, `/ui/repos/${live}/-/jobs`, `/ui/repos/${dash}/-/dashboard`,
    "/ui/admin/queues", "/ui/admin/limits", "/ui/admin/api-keys", "/ui/admin/sessions", "/ui/admin/audit",
    "/ui/account", "/ui/about",
  ];
  const bad = [];
  for (const p of paths) {
    const s = await status(page, C.uiURL + p);
    if (s !== 200 || (await page.getByTestId("error-title").count()) > 0) bad.push(`${p}: ${s}`);
  }
  eq(bad, [], "screens that did not answer 200");
  const nav = await navIDs(page);
  for (const id of ["nav-orgs", ...adminNav, "nav-account", "nav-about"]) assert(nav.includes(id), `admin navigation lacks ${id}`);
  return { screens: paths.length };
}, shot);

// 4. Create/Rebase of the dashboard (Spec 8.6 "Dependency Dashboard
// action"): ../kt05_test.go seeds the report with branch names and checks
// checked_branches of the job.
await step("dashboard-create-rebase", async () => {
  page = adminPage;
  await page.goto(repoPath(dash, "dashboard"));
  const boxes = page.locator('[data-testid="branch-checkbox"]:not([disabled])');
  eq(await boxes.count(), C.dashBranches.length, "selectable branches");
  eq(await page.locator('[data-testid="branch-checkbox"][disabled]').count(), 1, "branches without a name");
  const chosen = [];
  for (const i of [0, 1]) {
    await boxes.nth(i).check();
    chosen.push(await boxes.nth(i).getAttribute("value"));
  }
  eq((await texts(page, "selected-count"))[0], "2 branches selected", "selected count");
  await Promise.all([page.waitForURL((u) => u.pathname === `/ui/repos/${dash}/-/dashboard` && u.searchParams.has("result")), page.getByTestId("rebase").click()]);
  assert(await page.getByTestId("flash").isVisible(), "no flash after Create/Rebase");
  return { branches: chosen.sort() };
}, shot);

// 5. Run job (Spec 8.6): Post/Redirect/Get to the job list with a flash and
// the new job.
let jobID = "";
await step("run-job", async () => {
  page = adminPage;
  await page.goto(repoPath(live, "jobs"));
  const before = await jobIDs(page);
  await Promise.all([page.waitForURL((u) => u.pathname === `/ui/repos/${live}/-/jobs` && u.searchParams.has("result")), page.getByTestId("run-job").click()]);
  assert(await page.getByTestId("flash").isVisible(), "no flash after Run job");
  const added = (await jobIDs(page)).filter((id) => !before.includes(id));
  eq(added.length, 1, "new jobs in the list");
  jobID = added[0];
  return { jobId: jobID };
}, shot);

// 6. Live log (Spec 8.6 "Job log viewer and live log", Spec 7.4): lines
// arrive over SSE; after a cut of the connection EventSource connects again
// with Last-Event-ID and no line comes twice; the end event shows the final
// status and the reload link.
await step("live-log", async () => {
  assert(jobID, "no job from run-job");
  page = adminPage;
  const streams = [];
  const onReq = async (r) => {
    if (r.url().includes("/log/stream")) streams.push((await r.allHeaders())["last-event-id"] ?? "");
  };
  page.on("request", onReq);
  try {
    await page.goto(repoPath(live, `jobs/${jobID}`));
    assert(await page.locator("#log[data-stream]").count(), "the job log page has no live stream");
    const line = (n) => page.locator("#log .log-line", { hasText: `kt-ui-live line ${n}` });
    await line(1).first().waitFor({ timeout: 180_000 });
    await line(2).first().waitFor({ timeout: 30_000 });
    const res = await fetch(C.relayCutURL, { method: "POST" });
    eq(res.status, 200, "relay cut");
    await until(() => streams.slice(1).some((h) => h !== ""), 30_000, "a new stream request with Last-Event-ID");
    await page.getByTestId("live-status").waitFor({ state: "visible", timeout: 180_000 });
    const st = (await texts(page, "live-status"))[0];
    assert(/^The job has ended/.test(st), `live status ${st}`);
    assert(await page.getByTestId("live-reload").isVisible(), "no reload link at the end");
    eq([await line(1).count(), await line(2).count()], [1, 1], "marker lines (no line twice)");
    return { streams: streams.length, resumed: streams.filter((h) => h !== "").length };
  } finally {
    page.off("request", onReq);
  }
}, shot);

// 7. Jobs and Job log work without JavaScript (Spec 8.6, C-18): stored lines
// are in the HTML, the live parts stay hidden.
await step("jobs-and-log-without-js", async () => {
  const ctx = await newContext(w, { javaScriptEnabled: false, storageState: await adminCtx.storageState() });
  page = await ctx.newPage();
  eq(await status(page, repoPath(live, "jobs")), 200, "jobs list without JavaScript");
  assert((await jobIDs(page)).includes(jobID), "the job is not in the list");
  eq(await status(page, repoPath(live, `jobs/${jobID}`)), 200, "job log without JavaScript");
  assert((await page.locator("#log .log-line", { hasText: "kt-ui-live line 1" }).count()) >= 1, "no stored log line");
  assert(!(await page.getByTestId("live-status").isVisible()), "live status visible without JavaScript");
  assert(!(await page.getByTestId("theme").isVisible()), "theme control visible without JavaScript");
  const lines = await page.locator("#log .log-line").count();
  await ctx.close();
  return { lines };
}, shot);

// 8. Dark mode (Spec 8.6): the choice is in localStorage plumbline-theme
// and on html[data-theme]; "system" removes the attribute.
await step("dark-mode", async () => {
  page = adminPage;
  await page.goto(C.uiURL + "/ui/");
  await page.getByTestId("theme-toggle").selectOption("dark");
  eq(await page.getAttribute("html", "data-theme"), "dark", "data-theme after the choice");
  eq(await page.evaluate(() => localStorage.getItem("plumbline-theme")), "dark", "stored theme");
  await page.reload();
  eq(await page.getAttribute("html", "data-theme"), "dark", "data-theme after a reload");
  await page.getByTestId("theme-toggle").selectOption("system");
  eq(await page.getAttribute("html", "data-theme"), null, "data-theme for system");
}, shot);

// 9. Dark mode with a blocked localStorage: no script error, the choice
// still applies to the page.
await step("dark-mode-blocked-storage", async () => {
  const ctx = await newContext(w, { storageState: await adminCtx.storageState() });
  await ctx.addInitScript(() => {
    Object.defineProperty(window, "localStorage", { get() { throw new DOMException("blocked", "SecurityError"); } });
  });
  page = await ctx.newPage();
  const errors = [];
  page.on("pageerror", (e) => errors.push(String(e.message).slice(0, 200)));
  eq(await status(page, C.uiURL + "/ui/"), 200, "GET /ui/");
  await page.getByTestId("theme-toggle").selectOption("dark");
  eq(await page.getAttribute("html", "data-theme"), "dark", "data-theme with a blocked localStorage");
  eq(errors, [], "page errors");
  await ctx.close();
}, shot);

// 10. About: the CLI version of each pool from pool_state.renovate_version
// and the documentation link of ui.cliDocsUrlTemplate (Spec 8.6).
await step("docs-link", async () => {
  page = adminPage;
  await page.goto(C.uiURL + "/ui/about");
  for (const [pool, v] of Object.entries(C.pools)) {
    const row = page.getByTestId(`about-pool-${pool}`);
    eq((await row.getByTestId("about-cli-version").innerText()).trim(), v, `CLI version of pool ${pool}`);
    eq(await row.getByTestId("cli-docs-link").getAttribute("href"), `https://github.com/renovatebot/renovate/tree/${v}/docs/usage`, `docs link of pool ${pool}`);
  }
  return { pools: Object.keys(C.pools).length };
}, shot);

// 11. RBAC filter (Spec 8.4, 8.6): operator = org:write@*, no system.
await step("rbac-operator", async () => {
  const ctx = await newContext(w);
  page = await signInOIDC(ctx, "kt-operator");
  await page.goto(C.uiURL + "/ui/account");
  eq((await texts(page, "account-role"))[0], "operator", "account role");
  await navWithout(page, adminNav, "operator");
  eq(await status(page, C.uiURL + "/ui/admin/queues"), 403, "operator on /ui/admin/queues");
  await page.goto(repoPath(live, "jobs"));
  assert(await page.getByTestId("run-job").isVisible(), "operator has no Run job");
  await page.goto(repoPath(dash, "dashboard"));
  assert(await page.getByTestId("rebase").isVisible(), "operator has no Create/Rebase");
  eq(await csrfPost(page, repoPath(live, "jobs/run"), { action: "run" }), 303, "operator POST run");
  await ctx.close();
}, shot);

// 12. Viewer = org:read@* and repo:read@*/*: no action control, and the
// action itself answers 403.
await step("rbac-viewer", async () => {
  const ctx = await newContext(w);
  page = await signInOIDC(ctx, "kt-viewer");
  await page.goto(C.uiURL + "/ui/account");
  eq((await texts(page, "account-role"))[0], "viewer", "account role");
  await page.goto(repoPath(live, "jobs"));
  eq(await page.getByTestId("run-job").count(), 0, "viewer Run job buttons");
  await page.goto(repoPath(dash, "dashboard"));
  eq([await page.getByTestId("rebase").count(), await page.getByTestId("branch-checkbox").count()], [0, 0], "viewer dashboard controls");
  eq(await csrfPost(page, repoPath(live, "jobs/run"), { action: "run" }), 403, "viewer POST run");
  eq(await status(page, C.uiURL + "/ui/admin/audit"), 403, "viewer on /ui/admin/audit");
  await ctx.close();
}, shot);

// 12b. Packages screen (PKG-09, Spec 8.6 Packages row and "Packages run";
// M5 Q-37): the admin has the nav entry, the search form, the packages
// table and the Run form of all organizations; the Run answers 303 with a
// result value; the operator (org:write@*) gets 403 on /ui/packages, has
// no nav entry and runs on /ui/orgs/kt/-/packages; the viewer gets 403 on
// both paths and on the Run. The pages work without JavaScript.
await step("packages", async () => {
  const run = { datasource: "npm", packageName: "kt-no-such-package" };
  const resultOf = (p) => new URL(p.url()).searchParams.get("result");
  const actx = await newContext(w);
  page = await signInOIDC(actx, "kt-admin");
  eq(await status(page, C.uiURL + "/ui/packages"), 200, "admin GET /ui/packages");
  assert((await navIDs(page)).includes("nav-packages"), "admin navigation lacks nav-packages");
  for (const id of ["packages-search", "packages-table", "packages-run-form", "pager"]) {
    eq(await page.getByTestId(id).count(), 1, `admin /ui/packages ${id}`);
  }
  await page.locator("#pkg-name").fill("kt");
  await Promise.all([page.waitForURL((u) => u.pathname === "/ui/packages" && u.searchParams.get("name") === "kt"),
    page.getByTestId("packages-search-submit").click()]);
  eq(await csrfPost(page, C.uiURL + "/ui/packages/jobs", run), 303, "admin POST /ui/packages/jobs");
  const adminResult = resultOf(page);
  assert(["none", "queued"].includes(adminResult), `admin run result ${adminResult}`);
  assert(await page.getByTestId("flash").isVisible(), "no flash after the Packages run");
  await actx.close();

  const octx = await newContext(w);
  page = await signInOIDC(octx, "kt-operator");
  eq(await status(page, C.uiURL + "/ui/packages"), 403, "operator GET /ui/packages");
  eq(await status(page, C.uiURL + "/ui/orgs/kt/-/packages"), 200, "operator GET /ui/orgs/kt/-/packages");
  await navWithout(page, ["nav-packages"], "operator");
  eq(await csrfPost(page, C.uiURL + "/ui/orgs/kt/-/packages/jobs", run), 303, "operator POST org packages run");
  assert(["none", "queued"].includes(resultOf(page)), `operator run result ${resultOf(page)}`);
  await octx.close();

  const vctx = await newContext(w);
  page = await signInOIDC(vctx, "kt-viewer");
  eq(await status(page, C.uiURL + "/ui/orgs/kt/-/packages"), 403, "viewer GET /ui/orgs/kt/-/packages");
  eq(await status(page, C.uiURL + "/ui/packages"), 403, "viewer GET /ui/packages");
  eq(await csrfPost(page, C.uiURL + "/ui/orgs/kt/-/packages/jobs", run), 403, "viewer POST org packages run");
  await vctx.close();
  return { adminResult };
}, shot);

// 13. A user without a role goes to the account page (303); after the
// GitHub account link the user sees only the repositories of the GitHub
// account; unlink ends that access (Spec 8.4, 8.5 "Account link").
await step("rbac-linked", async () => {
  const ctx = await newContext(w);
  page = await signInOIDC(ctx, "kt-nogroup");
  eq(new URL(page.url()).pathname, "/ui/account", "page of a user without a role after the sign-in");
  await page.getByTestId("no-role").waitFor({ state: "visible" });
  await githubUser(C.linker);
  // The link returns to /ui/account?result=linked (Spec 8.5 "Account
  // link"); linkGitHub waits for that URL and for the linked account.
  await linkGitHub(page);
  await page.goto(C.uiURL + "/ui/orgs/kt");
  const repos = await texts(page, "repo-link");
  eq(repos.length, 1, `repositories of the linked user ${JSON.stringify(repos)}`);
  assert(linked.endsWith(repos[0]) || repos[0] === linked, `linked user sees ${repos[0]}`);
  const other = await status(page, repoPath(live, "jobs"));
  assert(other === 403 || other === 404, `linked user on another repository: ${other}`);
  await page.goto(C.uiURL + "/ui/account");
  await Promise.all([
    page.waitForURL((u) => u.origin === ui && u.pathname === "/ui/account" && u.searchParams.get("result") === "unlinked"),
    page.getByTestId("unlink").click(),
  ]);
  await page.goto(C.uiURL + "/ui/account");
  await page.getByTestId("no-role").waitFor({ state: "visible" });
  await ctx.close();
  return { repos };
}, shot);

// 14. Mode github: a user of rbac.systemAllowedUsers gets the system pages.
await step("github-sign-in-admin", async () => {
  const ctx = await newContext(w);
  page = await signInGitHub(ctx, C.githubAdmin);
  await page.goto(C.uiURL + "/ui/account");
  eq((await texts(page, "account-mode"))[0], "github", "account mode");
  const nav = await navIDs(page);
  for (const id of adminNav) assert(nav.includes(id), `system user navigation lacks ${id}`);
  const reqs = await admin("GET", "/_fake/oauth/requests");
  await ctx.close();
  return { oauthRequests: reqs.length };
}, shot);

// 15. Mode github: an org member sees the repositories of the GitHub user
// only, and no system page.
await step("github-sign-in-member", async () => {
  const ctx = await newContext(w);
  page = await signInGitHub(ctx, C.githubMember);
  await navWithout(page, adminNav, "member");
  await page.goto(C.uiURL + "/ui/orgs/kt");
  const repos = await texts(page, "repo-link");
  eq(repos.length, 1, `repositories of the member ${JSON.stringify(repos)}`);
  assert(C.memberRepo.endsWith(repos[0]), `member sees ${repos[0]}`);
  await ctx.close();
  return { repos };
}, shot);

// 16. Sign-out in mode oidc: the POST ends the session and the browser
// follows the redirect to the end_session_endpoint (form-action), then back
// to post_logout_redirect_uri.
await step("sign-out-oidc", async () => {
  page = adminPage;
  await page.goto(C.uiURL + "/ui/");
  const before = (await admin("GET", "/_fake/oidc/logouts")).length;
  const navs = [];
  page.on("request", (r) => r.isNavigationRequest() && navs.push(safePath(r.url())));
  await page.getByTestId("sign-out").click();
  await until(() => navs.includes(C.issuer + "/logout") && new URL(page.url()).origin === ui, 20_000, "redirect over the end_session_endpoint back to the UI");
  const logouts = await admin("GET", "/_fake/oidc/logouts");
  eq(logouts.length, before + 1, "end-session calls");
  const last = logouts[logouts.length - 1];
  eq(last.ClientID, "plumbline", "client_id of the end-session call");
  eq(new URL(last.PostLogoutRedirectURI).origin, ui, "post_logout_redirect_uri origin");
  assert(!(await cookieNames(adminCtx, C.uiURL)).includes("__Host-plb_session"), "session cookie after the sign-out");
  await page.goto(C.uiURL + "/ui/");
  eq(new URL(page.url()).pathname, "/ui/sign-in", "GET /ui/ after the sign-out");
  return { navigations: navs.length };
}, shot);

// 17. Mode gateway (M4 Q-93): the fake gateway signs the user in at the
// test OIDC provider and sends X-Oidc-Id-Token; the release plumbline-gw
// knows no other mode.
const gwCtx = await newContext(w);
let gwPage = null;
await step("gateway-sign-in", async () => {
  await oidcUser("kt-admin");
  page = gwPage = await gwCtx.newPage();
  eq(await status(page, C.gwURL + "/ui/"), 200, "GET /ui/ through the gateway");
  eq(new URL(page.url()).origin, gw, "origin after the gateway sign-in");
  await page.goto(C.gwURL + "/ui/account");
  eq((await texts(page, "account-mode"))[0], "gateway", "account mode");
  eq((await texts(page, "account-role"))[0], "admin", "account role");
}, shot);

// 18. Sign-out in mode gateway: Plumbline ends its session and redirects to
// signOutPath (/oauth2/sign_out); the gateway redirects to the
// end_session_endpoint.
await step("gateway-sign-out", async () => {
  page = gwPage;
  await page.goto(C.gwURL + "/ui/");
  const before = (await admin("GET", "/_fake/gateway")).signOuts;
  await Promise.all([page.waitForURL((u) => u.origin === gw && u.pathname === "/oauth2/signed-out", { timeout: 20_000 }), page.getByTestId("sign-out").click()]);
  assert(await page.locator("#signed-out").isVisible(), "no signed-out page");
  eq((await admin("GET", "/_fake/gateway")).signOuts, before + 1, "gateway sign-outs");
  const last = (await admin("GET", "/_fake/oidc/logouts")).pop();
  eq(last.PostLogoutRedirectURI, C.gwURL + "/oauth2/signed-out", "post_logout_redirect_uri of the gateway");
}, shot);

// 19. ST-06 / Spec 8.7: no CSP violation and no script from another origin
// on any page of the steps above.
await step("csp-clean", async () => {
  eq(w.violations, [], "CSP violations");
  eq(w.foreignScripts, [], "scripts from another origin");
}, null);

await close();
