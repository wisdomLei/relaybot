// Inline image preview on the message page. Clicking a thumbnail or its button
// expands the full-size image in place; nothing navigates away from the list.
(function () {
  "use strict";

  document.addEventListener("click", function (event) {
    var trigger = event.target.closest("[data-media-toggle]");
    if (!trigger) {
      return;
    }
    event.preventDefault();
    var id = trigger.getAttribute("data-media-toggle");
    var panels = document.querySelectorAll("[data-media-full]");
    for (var index = 0; index < panels.length; index++) {
      var panel = panels[index];
      if (panel.getAttribute("data-media-full") !== id) {
        continue;
      }
      panel.hidden = !panel.hidden;
      // A hidden image has no layout, so scroll only after it is shown.
      if (!panel.hidden && typeof panel.scrollIntoView === "function") {
        panel.scrollIntoView({ block: "nearest" });
      }
    }
  });
})();
