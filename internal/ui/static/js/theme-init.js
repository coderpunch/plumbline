"use strict";
// The theme of the page before the first paint (Spec 8.6 "Dark and light
// mode", EE-189). The layout loads this file as a classic script in the
// page head, so it blocks the paint until the theme is set. It reads the
// choice of the toggle from the local storage key plumbline-theme. Without
// local storage, or with the value system, the page follows the browser
// setting prefers-color-scheme and shows no error.
try {
    const theme = window.localStorage.getItem("plumbline-theme");
    if (theme === "light" || theme === "dark") {
        document.documentElement.setAttribute("data-theme", theme);
    }
}
catch {
    // No local storage: the theme stays system.
}
