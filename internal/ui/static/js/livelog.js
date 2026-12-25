// The live log of the job log page (Spec 8.6 "Job log viewer and live
// log", Spec 7.4): the page shows the stored lines of the active job; this
// module opens the stream of the page from the start with EventSource and
// removes the stored lines when the stream is open, before its first
// event. Each event log holds one JSON log line; the module inserts it as
// text nodes only, never as HTML (Spec 8.7). After a close of the server
// (4 minutes) EventSource connects again with Last-Event-ID. At the event
// end the module closes the stream and shows the final status and a reload
// link; it does not reload by itself, because the log of record can still
// be in the upload (Spec 8.6). When the stream cannot start or stops for
// good (a 503 too-many-streams at the cap, 401 after the session ended,
// 404; EventSource does not retry an answer other than 200), the stored
// lines stay and the module says that the live log is not available, with
// the reload link.
const levelNames = [
    [60, "fatal"],
    [50, "error"],
    [40, "warn"],
    [30, "info"],
    [20, "debug"],
    [10, "trace"],
];
// The members of a CLI line that are not its extended context (bunyan).
const bunyanMembers = new Set(["name", "hostname", "pid", "level", "time", "msg", "v"]);
function levelName(level) {
    if (typeof level !== "number") {
        return "";
    }
    for (const [n, name] of levelNames) {
        if (level >= n) {
            return name;
        }
    }
    return "";
}
function text(parent, s) {
    parent.appendChild(document.createTextNode(s));
}
// head appends the time, the level and the message of a line.
function head(parent, rec, level, raw) {
    if (typeof rec.time === "string") {
        const t = document.createElement("time");
        t.dateTime = rec.time;
        text(t, rec.time);
        parent.appendChild(t);
        text(parent, " ");
    }
    if (level !== "") {
        const b = document.createElement("span");
        b.className = "badge";
        text(b, level);
        parent.appendChild(b);
        text(parent, " ");
    }
    text(parent, typeof rec.msg === "string" ? rec.msg : raw);
}
function lineElement(raw) {
    const div = document.createElement("div");
    div.className = "log-line";
    let rec;
    try {
        const v = JSON.parse(raw);
        if (v === null || typeof v !== "object" || Array.isArray(v)) {
            text(div, raw);
            return div;
        }
        rec = v;
    }
    catch {
        text(div, raw);
        return div;
    }
    const level = levelName(rec.level);
    if (level !== "") {
        div.classList.add("lvl-" + level);
    }
    const context = {};
    let members = 0;
    for (const [k, v] of Object.entries(rec)) {
        if (!bunyanMembers.has(k)) {
            context[k] = v;
            members++;
        }
    }
    if (members === 0) {
        head(div, rec, level, raw);
        return div;
    }
    const details = document.createElement("details");
    const summary = document.createElement("summary");
    head(summary, rec, level, raw);
    details.appendChild(summary);
    const pre = document.createElement("pre");
    text(pre, JSON.stringify(context, null, 2));
    details.appendChild(pre);
    div.appendChild(details);
    return div;
}
const log = document.getElementById("log");
const url = log?.dataset.stream;
const status = document.getElementById("live-status");
const reload = document.getElementById("live-reload");
// showStatus shows the status text and the reload link.
function showStatus(message) {
    if (status !== null) {
        status.textContent = message;
        status.hidden = false;
    }
    if (reload !== null) {
        reload.hidden = false;
    }
}
if (log !== null && url !== undefined && url !== "" && typeof EventSource === "function") {
    const source = new EventSource(url);
    // The stream starts at the beginning of the log: the first open replaces
    // the stored lines. A reconnect with Last-Event-ID keeps the lines.
    let opened = false;
    source.addEventListener("open", () => {
        if (!opened) {
            opened = true;
            log.replaceChildren();
        }
    });
    source.addEventListener("error", () => {
        if (source.readyState === EventSource.CLOSED) {
            showStatus("The live log is not available. Reload the page.");
        }
    });
    source.addEventListener("log", (ev) => {
        if (typeof ev.data === "string") {
            log.appendChild(lineElement(ev.data));
        }
    });
    source.addEventListener("end", (ev) => {
        source.close();
        let final = "";
        try {
            const v = JSON.parse(typeof ev.data === "string" ? ev.data : "");
            if (v !== null && typeof v === "object" && typeof v.status === "string") {
                final = v.status;
            }
        }
        catch {
            final = "";
        }
        showStatus(final === "" ? "The job has ended." : "The job has ended with the status " + final + ".");
    });
}
export {};
