// Light/dark switch. Runs in <head> so the stored theme applies before paint.
// The button is icon-only; CSS shows a moon in light mode and a sun in dark.
(function () {
  "use strict";

  var KEY = "relaybot-theme";
  var root = document.documentElement;

  function stored() {
    try {
      var value = localStorage.getItem(KEY);
      return value === "light" || value === "dark" ? value : "";
    } catch (error) {
      return "";
    }
  }

  function systemTheme() {
    return window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches
      ? "dark"
      : "light";
  }

  function effective() {
    return stored() || systemTheme();
  }

  function apply(theme) {
    root.setAttribute("data-theme", theme === "dark" ? "dark" : "light");
    label();
  }

  function label() {
    var dark = effective() === "dark";
    var buttons = document.querySelectorAll("[data-theme-toggle]");
    for (var index = 0; index < buttons.length; index++) {
      buttons[index].setAttribute("title", dark ? "切换到浅色" : "切换到深色");
      buttons[index].setAttribute("aria-label", dark ? "切换到浅色模式" : "切换到深色模式");
    }
  }

  function toggle() {
    var next = effective() === "dark" ? "light" : "dark";
    try {
      localStorage.setItem(KEY, next);
    } catch (error) {
      // A blocked storage still allows switching for this page load.
    }
    apply(next);
  }

  apply(effective());

  document.addEventListener("click", function (event) {
    var button = event.target.closest("[data-theme-toggle]");
    if (!button) {
      return;
    }
    event.preventDefault();
    toggle();
  });

  document.addEventListener("DOMContentLoaded", label);
})();
