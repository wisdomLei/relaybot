// Theme: follow the OS by default, with an explicit manual override.
//
// The stylesheet declares its colour tokens with light-dark() and sets
// `color-scheme: light dark` on :root, so with no data-theme attribute on
// <html> the page tracks the operating system's preference on its own --
// including a change made while the page is open, with no script involved.
//
// This script only adds two things on top:
//
//   * a manual override, stored in localStorage and applied as
//     data-theme="light|dark" on <html>. That attribute pins color-scheme, so
//     it wins over the OS. "system" (or no stored value) removes the attribute
//     again and hands control back to the OS.
//   * a button that cycles system -> light -> dark -> system and always says
//     which mode is in force.
//
// It runs in <head>, before the body is parsed, so a stored override is applied
// before first paint and there is no flash of the wrong scheme.
(function () {
  "use strict";

  var KEY = "relaybot-theme";
  var root = document.documentElement;
  var query = window.matchMedia ? window.matchMedia("(prefers-color-scheme: dark)") : null;

  var MODES = ["system", "light", "dark"];
  var LABELS = {
    system: "主题：跟随系统（点击切换为浅色）",
    light: "主题：浅色（点击切换为深色）",
    dark: "主题：深色（点击切换为跟随系统）"
  };

  // stored returns the saved override, or "" for "follow the system". A value
  // written by an older build of this script ("light"/"dark") is still a valid
  // override, so an existing choice survives the upgrade.
  function stored() {
    try {
      var value = localStorage.getItem(KEY);
      return MODES.indexOf(value) >= 0 ? value : "";
    } catch (error) {
      return "";
    }
  }

  function systemTheme() {
    return query && query.matches ? "dark" : "light";
  }

  // effective is what the page actually looks like right now.
  function effective() {
    var mode = stored();
    return mode === "light" || mode === "dark" ? mode : systemTheme();
  }

  // apply writes the override onto <html>. "system" is not a theme: it is the
  // absence of an override, and removing the attribute is what lets the
  // stylesheet follow the OS again.
  function apply(mode) {
    if (mode === "light" || mode === "dark") {
      root.setAttribute("data-theme", mode);
    } else {
      root.removeAttribute("data-theme");
    }
    label();
  }

  function label() {
    var mode = stored() || "system";
    var buttons = document.querySelectorAll("[data-theme-toggle]");
    for (var index = 0; index < buttons.length; index++) {
      buttons[index].setAttribute("data-theme-mode", mode);
      buttons[index].setAttribute("title", LABELS[mode]);
      buttons[index].setAttribute("aria-label", LABELS[mode]);
    }
  }

  function cycle() {
    var next = MODES[(MODES.indexOf(stored() || "system") + 1) % MODES.length];
    try {
      localStorage.setItem(KEY, next);
    } catch (error) {
      // A blocked storage still allows switching for this page load.
    }
    apply(next);
  }

  apply(stored());

  document.addEventListener("click", function (event) {
    var button = event.target.closest("[data-theme-toggle]");
    if (!button) {
      return;
    }
    event.preventDefault();
    cycle();
  });

  document.addEventListener("DOMContentLoaded", label);

  // When the OS preference changes, the stylesheet has already switched on its
  // own. The only thing left to do is repaint the button's icon and label,
  // which describe the effective scheme.
  if (query && query.addEventListener) {
    query.addEventListener("change", label);
  } else if (query && query.addListener) {
    query.addListener(label);
  }
})();
