// Adapter page behaviour: confirmation for stop/restart, the adapter id
// re-entry for a destructive uninstall, and the read-only runner log viewer.
// The panel's CSP forbids inline scripts and inline event handlers, so
// everything is wired here by data attribute.
//
// Nothing here reads host-supplied values as code: the log text is written with
// textContent, and the id typed into the confirm box is only compared with the
// id the server rendered.
(function () {
  "use strict";

  var LOG_POLL_MS = 5000;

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

  // ---- runner log viewer ---------------------------------------------------
  function logPanel(id) {
    return document.querySelector("[data-adapter-log='" + id + "']");
  }

  function loadLog(id) {
    var panel = logPanel(id);
    if (!panel || panel.hidden) {
      return;
    }
    var view = panel.querySelector("[data-adapter-log-view]");
    var status = panel.querySelector("[data-adapter-log-status]");
    var tail = panel.querySelector("[data-adapter-log-tail]");
    var lines = tail ? Number(tail.value) || 200 : 200;
    fetch("/adapters/" + encodeURIComponent(id) + "/logs?tail=" + lines, {
      credentials: "same-origin",
      headers: { Accept: "text/plain" }
    }).then(function (response) {
      if (!response.ok) {
        return response.text().then(function (text) {
          throw new Error(text.trim() || ("HTTP " + response.status));
        });
      }
      return response.text();
    }).then(function (text) {
      // The runner log is plain text from an adapter process: it is only ever
      // placed as a text node, never parsed as markup.
      view.textContent = text.trim() ? text : "（暂无日志）";
      if (status) {
        status.textContent = "已更新";
      }
      var follow = panel.querySelector("[data-adapter-log-follow]");
      if (follow && follow.checked) {
        view.scrollTop = view.scrollHeight;
      }
    }).catch(function (error) {
      if (status) {
        status.textContent = "读取失败：" + (error && error.message ? error.message : "未知错误");
      }
    });
  }

  function toggleLog(id, button) {
    var panel = logPanel(id);
    if (!panel) {
      return;
    }
    panel.hidden = !panel.hidden;
    button.setAttribute("aria-expanded", panel.hidden ? "false" : "true");
    if (!panel.hidden) {
      loadLog(id);
    }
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

  document.addEventListener("click", function (event) {
    var toggle = event.target.closest("[data-adapter-log-toggle]");
    if (toggle) {
      toggleLog(toggle.getAttribute("data-adapter-log-toggle"), toggle);
      return;
    }
    var refresh = event.target.closest("[data-adapter-log-refresh]");
    if (refresh) {
      loadLog(refresh.getAttribute("data-adapter-log-refresh"));
    }
  });

  Array.prototype.forEach.call(document.querySelectorAll("[data-uninstall-form]"), syncUninstall);

  window.setInterval(function () {
    if (document.visibilityState !== "visible") {
      return;
    }
    Array.prototype.forEach.call(document.querySelectorAll("[data-adapter-log]"), function (panel) {
      var follow = panel.querySelector("[data-adapter-log-follow]");
      if (!panel.hidden && follow && follow.checked) {
        loadLog(panel.getAttribute("data-adapter-log"));
      }
    });
  }, LOG_POLL_MS);
})();
