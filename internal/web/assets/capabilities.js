// Host-service authorization dialog. The server renders one <dialog> in the
// layout whenever a plugin still has undecided capability requests; this script
// only opens it and wires its two buttons. No inline script is used because the
// panel's CSP is default-src 'self'.
(function () {
  "use strict";

  var dialog = document.querySelector("[data-capability-dialog]");
  if (!dialog) {
    return;
  }

  function show() {
    if (typeof dialog.showModal === "function") {
      if (!dialog.open) {
        dialog.showModal();
      }
      return;
    }
    // Without <dialog> support the block is still visible as a plain section.
    dialog.setAttribute("open", "open");
  }

  show();

  // "全部拒绝" turns every switch off; the administrator can still switch some
  // back on before confirming.
  dialog.addEventListener("click", function (event) {
    var button = event.target.closest("[data-capability-deny-all]");
    if (!button) {
      return;
    }
    event.preventDefault();
    dialog.querySelectorAll("input[data-capability-allow]").forEach(function (input) {
      input.checked = false;
    });
  });

  // A pending authorization is a blocking decision: the dialog cannot be
  // dismissed with Escape, because dismissing it would leave the plugin stuck.
  dialog.addEventListener("cancel", function (event) {
    event.preventDefault();
  });
})();
