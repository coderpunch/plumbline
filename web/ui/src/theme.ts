// The theme toggle of the layout (Spec 8.6 "Dark and light mode", EE-189):
// the three values light, dark and system. The browser local storage keeps
// the choice under the key plumbline-theme; theme-init.ts reads it before
// the first paint. The toggle is hidden in the page, because it needs this
// module; the module shows it. If local storage is not available, the
// choice lasts for the page only and the UI shows no error.

type Theme = "light" | "dark" | "system";

const storageKey = "plumbline-theme";

function asTheme(v: string | null): Theme {
  return v === "light" || v === "dark" ? v : "system";
}

function readTheme(): Theme {
  try {
    return asTheme(window.localStorage.getItem(storageKey));
  } catch {
    return "system";
  }
}

function storeTheme(t: Theme): void {
  try {
    window.localStorage.setItem(storageKey, t);
  } catch {
    // No local storage: no error (Spec 8.6).
  }
}

function applyTheme(t: Theme): void {
  const root = document.documentElement;
  if (t === "system") {
    root.removeAttribute("data-theme");
  } else {
    root.setAttribute("data-theme", t);
  }
}

const box = document.getElementById("theme");
const select = document.getElementById("theme-select");
if (box !== null && select instanceof HTMLSelectElement) {
  select.value = readTheme();
  select.addEventListener("change", () => {
    const t = asTheme(select.value);
    storeTheme(t);
    applyTheme(t);
  });
  box.hidden = false;
}

export {};
