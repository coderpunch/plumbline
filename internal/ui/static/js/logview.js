// The log viewer of the job log page (Spec 8.6 "Job log viewer and live
// log", EE-187): "Collapse all" and "Expand all" for the <details> elements
// of the extended JSON context of the lines. The buttons are hidden in the
// page, because they need this module; the module shows them. The level
// filter and the pages are server links and work without JavaScript.
const tools = document.getElementById("log-tools");
const log = document.getElementById("log");
function setOpen(open) {
    if (log === null) {
        return;
    }
    for (const el of Array.from(log.querySelectorAll("details"))) {
        if (el instanceof HTMLDetailsElement) {
            el.open = open;
        }
    }
}
if (tools !== null && log !== null) {
    document.getElementById("log-collapse")?.addEventListener("click", () => setOpen(false));
    document.getElementById("log-expand")?.addEventListener("click", () => setOpen(true));
    tools.hidden = false;
}
export {};
