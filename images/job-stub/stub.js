// The fake CLI of the stub job image (Plumbline spec Section 2.8.3,
// Section 13.1.3). The real wrapper /usr/local/sbin/plumbline-job starts it in
// place of the Renovate CLI.
//
// Mode "job" (/usr/local/sbin/renovate): it records config.json and the
// environment in the debug log, writes the fake report to reportPath,
// optionally writes a repository cache file, and exits with a chosen code.
// The wrapper uploads the log, the report and the cache to the job API.
//
// Mode "validate" (/usr/local/sbin/renovate-config-validator): it prints a
// chosen message and exits with a chosen code (Section 5.16.5).
//
// Design choice: the choices come from the object variables.plumblineStub
// of config.json, the only input that both modes have (a check Pod has no
// env key). variables is a real top-level option of the pinned CLI (name and
// value pairs that only templates read), so the layer passes the structure
// check of Spec 9.5 check 1, which refuses an unknown top-level option and
// does not look inside a plain object option. A test sets it in a layer, for
// example in a repositoryRules entry for one repository. Keys and defaults:
//   exitCode 0, sleepSeconds 0, logLines [] (objects with level and msg),
//   finished true (the line "Repository finished"), result "done",
//   status "activated", writeRepoCache false,
//   printSecrets false (stdout and the debug log get the lines
//   "plumbline-stub token <token of config.json>",
//   "plumbline-stub job api <the Secret key job-token>" and, when the job
//   has a Valkey user (RENOVATE_REDIS_URL, Section 6.3, M2),
//   "plumbline-stub valkey <the password of RENOVATE_REDIS_URL>": ST-16),
//   reportSecrets false (the report gets the member plumblineStub with the
//   token of config.json, each value of its option secrets (KT-03), the
//   Secret key job-token as jobApi and, when the job has a Valkey user, the
//   password of RENOVATE_REDIS_URL as valkey (ST-16)),
//   validateExitCode 0, validateMessage "Config validated successfully",
//   validateSleepSeconds 0 (the mode validate waits this long before it
//   prints the message and exits: a check Pod that stays Running, for the
//   kind tests of the states running and pending and of the adoption).
"use strict";
const fs = require("fs");
const path = require("path");

// The names that the stub records: the I-01 allowlist of the wrapper, the
// five CA names and HOME (Section 5.3.3).
const RECORD_RE = /^(LOG_LEVEL|LOG_FORMAT|LOG_FILE|LOG_FILE_LEVEL|LOG_CONTEXT|RENOVATE_CONFIG_FILE|RENOVATE_REDIS_URL|RENOVATE_X_[A-Z0-9_]+|URL_REPLACE_[0-9]+_(FROM|TO)|OSV_OFFLINE_[A-Z0-9_]+|NODE_OPTIONS|RENOVATE_NODE_OPTIONS|RENOVATE_NODE_ARGS|PIP_INDEX_URL|HTTP_PROXY|HTTPS_PROXY|NO_PROXY|SSL_CERT_FILE|CURL_CA_BUNDLE|GIT_SSL_CAINFO|REQUESTS_CA_BUNDLE|NODE_EXTRA_CA_CERTS|HOME|PLUMBLINE_[A-Z_]+)$/;

const mode = process.argv[2];
const config = JSON.parse(fs.readFileSync(process.env.RENOVATE_CONFIG_FILE, "utf8"));
const stub = Object.assign(
  {
    exitCode: 0,
    sleepSeconds: 0,
    logLines: [],
    finished: true,
    result: "done",
    status: "activated",
    writeRepoCache: false,
    printSecrets: false,
    reportSecrets: false,
    validateExitCode: 0,
    validateMessage: "Config validated successfully",
    validateSleepSeconds: 0,
  },
  (config.variables || {}).plumblineStub || {},
);

if (mode === "validate") {
  // A blocking wait, so that the job mode below never starts. The process
  // has no SIGTERM handler, so a signal still ends it at once.
  if (stub.validateSleepSeconds > 0) {
    Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, stub.validateSleepSeconds * 1000);
  }
  process.stdout.write(stub.validateMessage + "\n");
  process.exit(stub.validateExitCode);
}

const started = Date.now();
const repository = (config.repositories || [])[0] || "";
const logFile = process.env.LOG_FILE;
if (logFile) {
  fs.mkdirSync(path.dirname(logFile), { recursive: true });
}

// One bunyan line as the CLI writes it (renovate/lib/logger).
function line(level, msg, extra) {
  return JSON.stringify(
    Object.assign(
      { name: "renovate", hostname: "plumbline-stub", pid: process.pid, level, logContext: process.env.LOG_CONTEXT || "", repository, msg },
      extra || {},
      { time: new Date().toISOString(), v: 0 },
    ),
  );
}
// log writes to the debug log; stdout gets the lines at info or higher, as
// the CLI with LOG_LEVEL=info.
function log(level, msg, extra) {
  const l = line(level, msg, extra);
  if (logFile) fs.appendFileSync(logFile, l + "\n");
  if (level >= 30) process.stdout.write(l + "\n");
}

const env = {};
for (const [k, v] of Object.entries(process.env)) {
  if (RECORD_RE.test(k)) env[k] = v;
}
// The full record holds secret values. It goes only to the debug log, which
// the wrapper redacts before the upload. stdout gets the names only.
if (logFile) fs.appendFileSync(logFile, line(20, "plumbline-stub input", { config, env }) + "\n");
process.stdout.write(
  line(30, "plumbline-stub input names", { configKeys: Object.keys(config).sort(), envNames: Object.keys(env).sort() }) + "\n",
);

// The job API token (the Secret key job-token) and the password of the
// Valkey user: rediss://plb-job-<jobId>:<password>@<address> (Section 6.3).
function jobAPIToken() {
  return fs.readFileSync(path.join(process.env.PLUMBLINE_JOB_DIR, "job-token"), "utf8").trim();
}
function valkeyPassword() {
  return decodeURIComponent(new URL(process.env.RENOVATE_REDIS_URL).password);
}

// ST-16: a job prints its token, its job API token and its Valkey password
// (M2). The controller redacts the stored chunks, the wrapper the debug log
// (Section 5.11.1).
if (stub.printSecrets) {
  log(30, "plumbline-stub token " + (config.token || ""));
  log(30, "plumbline-stub job api " + jobAPIToken());
  if (process.env.RENOVATE_REDIS_URL) {
    log(30, "plumbline-stub valkey " + valkeyPassword());
  }
}

for (const l of stub.logLines) {
  const { level = 30, msg = "", ...extra } = l;
  log(level, msg, extra);
}

function finish() {
  if (config.reportPath) {
    fs.mkdirSync(path.dirname(config.reportPath), { recursive: true });
    const report = { problems: [], repositories: { [repository]: { problems: [], branches: [], packageFiles: {} } } };
    // KT-03 and ST-16: secret values in the report, which the wrapper
    // redacts before the upload.
    if (stub.reportSecrets) {
      report.plumblineStub = { token: config.token || "", secrets: Object.values(config.secrets || {}), jobApi: jobAPIToken() };
      if (process.env.RENOVATE_REDIS_URL) {
        report.plumblineStub.valkey = valkeyPassword();
      }
    }
    fs.writeFileSync(config.reportPath, JSON.stringify(report));
  }
  if (stub.writeRepoCache && config.cacheDir) {
    const file = path.join(config.cacheDir, "renovate", "repository", config.platform || "github", repository + ".json");
    fs.mkdirSync(path.dirname(file), { recursive: true });
    fs.writeFileSync(
      file,
      JSON.stringify({ revision: 13, repository, fingerprint: "plumbline-stub", payload: String(started), hash: "plumbline-stub" }),
    );
  }
  if (stub.finished) {
    log(30, "Repository finished", { result: stub.result, status: stub.status, exitCode: stub.exitCode, durationMs: Date.now() - started });
  }
  process.exit(stub.exitCode);
}

// The CLI has no SIGTERM handler (Section 5.3.4): the default action ends
// the process with the signal, and the wrapper sees 143.
setTimeout(finish, stub.sleepSeconds * 1000);
