// The selection of the Dependency Dashboard screen (Spec 8.6 "Dependency
// Dashboard action", EE-188): "Select all" and "Select none" for each list,
// the count of the selected branches, and the Create/Rebase button
// disabled while nothing is selected. The form is a native POST with the
// field _csrf; the module only helps the selection, so the screen works
// without it. It changes no HTML: it sets properties and text only
// (Spec 8.7).
const form = document.getElementById("dashboard-form");
const button = document.getElementById("rebase");
const count = document.getElementById("selected-count");
function boxes(list) {
    if (!(form instanceof HTMLFormElement)) {
        return [];
    }
    const out = [];
    for (const el of Array.from(form.querySelectorAll("input[type=checkbox][name=branch]"))) {
        if (el instanceof HTMLInputElement && !el.disabled && (list === undefined || el.dataset.list === list)) {
            out.push(el);
        }
    }
    return out;
}
function update() {
    const n = boxes().filter((b) => b.checked).length;
    if (count !== null) {
        count.textContent = n === 1 ? "1 branch selected" : `${n} branches selected`;
        count.hidden = false;
    }
    if (button instanceof HTMLButtonElement) {
        button.disabled = n === 0;
    }
}
function setAll(list, checked) {
    for (const b of boxes(list)) {
        b.checked = checked;
    }
    update();
}
if (form instanceof HTMLFormElement) {
    form.addEventListener("change", update);
    for (const el of Array.from(form.querySelectorAll("[data-select]"))) {
        if (el instanceof HTMLElement) {
            el.hidden = false;
        }
    }
    for (const el of Array.from(form.querySelectorAll("button[data-select-all]"))) {
        if (el instanceof HTMLButtonElement) {
            el.addEventListener("click", () => setAll(el.dataset.selectAll ?? "", true));
        }
    }
    for (const el of Array.from(form.querySelectorAll("button[data-select-none]"))) {
        if (el instanceof HTMLButtonElement) {
            el.addEventListener("click", () => setAll(el.dataset.selectNone ?? "", false));
        }
    }
    update();
}
export {};
