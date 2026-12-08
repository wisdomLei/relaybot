// Adapter page behaviour: confirmation for lifecycle switches, the adapter id
// re-entry for a destructive uninstall, and the data-disposition wiring.
// The panel's CSP forbids inline scripts and inline event handlers, so
// everything is wired here by data attribute.
//
// Logs are no longer read here: the unified /logs window owns every source and
// the card links to it with ?source=adapter:<id>. This script only ever compares
// the id typed into the confirm box with the id the server rendered.
(function () {
  "use strict";

  function adapterName(form) {
    return form.getAttribute("data-adapter-name") || form.getAttribute("data-uninstall-form") || "";
  }

  function selected(form, name) {
    var input = form.querySelector("input[name='" + name + "']:checked");
    return input ? input.value : "";
  }

  // ---- uninstall forms -----------------------------------------------------
  function syncUninstall(form) {
    var box = form.querySelector("[data-uninstall-confirm]");
    var input = form.querySelector("[data-uninstall-input]");
    var wipe = selected(form, "data") === "delete";
    if (box) {
      box.hidden = !wipe;
    }
    if (input) {
      // The value only travels with the form when the administrator meant it.
      input.disabled = !wipe;
      if (!wipe) {
        input.value = "";
      }
    }
  }

  function uninstallSubmit(form) {
    var disposition = selected(form, "data");
    var input = form.querySelector("[data-uninstall-input]");
    var typed = input ? input.value.trim() : "";
    var id = form.getAttribute("data-uninstall-form") || "";
    var name = adapterName(form);
    var label = name && name !== id ? name + "（" + id + "）" : id;
    if (disposition === "delete" && typed !== id) {
      window.alert("选择了“清除”：请先在输入框里完整输入适配器 ID " + id + " 再提交。");
      if (input) {
        input.focus();
      }
      return false;
    }
    var outcome = {
      keep: "保留：数据目录留在原处",
      archive: "归档：数据目录移到宿主的归档区",
      "delete": "清除：数据目录会被永久删除"
    }[disposition] || disposition;
    return window.confirm(
      "确认卸载适配器 " + label + "？\n\n" +
      "宿主会删除它的安装记录和配置。\n" +
      "适配器数据目录：" + outcome + "。\n" +
      "消息、会话和审计历史不受影响。"
    );
  }

  // ---- wiring --------------------------------------------------------------
  document.addEventListener("submit", function (event) {
    var form = event.target;
    if (!(form instanceof HTMLFormElement)) {
      return;
    }
    if (form.hasAttribute("data-uninstall-form")) {
      if (!uninstallSubmit(form)) {
        event.preventDefault();
      }
      return;
    }
    var message = form.getAttribute("data-confirm");
    if (message && !window.confirm(message)) {
      event.preventDefault();
    }
  });

  document.addEventListener("change", function (event) {
    var form = event.target.closest ? event.target.closest("[data-uninstall-form]") : null;
    if (form) {
      syncUninstall(form);
    }
  });

  Array.prototype.forEach.call(document.querySelectorAll("[data-uninstall-form]"), syncUninstall);
})();
