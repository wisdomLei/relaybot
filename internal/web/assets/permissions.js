(function () {
  "use strict";

  var root = document.getElementById("permissions-content");
  if (!root) {
    return;
  }

  function toast(message, isError) {
    if (window.relaybotToast) {
      window.relaybotToast(message, isError);
    }
  }
  var pending = false;

  // ---------------------------------------------------------------- tabs

  function activeTab() {
    return window.location.hash === "#groups" ? "groups" : "plugins";
  }

  function applyTab(name) {
    var tabs = root.querySelectorAll("[data-permission-tab]");
    for (var index = 0; index < tabs.length; index++) {
      tabs[index].classList.toggle("active", tabs[index].getAttribute("data-permission-tab") === name);
    }
    var panels = root.querySelectorAll("[data-permission-panel]");
    for (var panel = 0; panel < panels.length; panel++) {
      panels[panel].classList.toggle("active", panels[panel].getAttribute("data-permission-panel") === name);
    }
  }

  function wireTabs(scope) {
    scope.querySelectorAll("[data-permission-tab]").forEach(function (tab) {
      tab.addEventListener("click", function () {
        var name = tab.getAttribute("data-permission-tab");
        if (window.history && window.history.replaceState) {
          window.history.replaceState(null, "", name === "groups" ? "#groups" : window.location.pathname + window.location.search);
        }
        applyTab(name);
      });
    });
    applyTab(activeTab());
    if (scope.querySelector("[data-permission-tab]")) {
      root.classList.add("tabs-js");
    }
  }

  // --------------------------------------------------------- save & refresh

  function currentPlugin() {
    return root.getAttribute("data-plugin") || "";
  }

  function snapshotState() {
    return { scroll: window.scrollY, tab: activeTab() };
  }

  function restoreState(snapshot) {
    if (!snapshot) {
      return;
    }
    applyTab(snapshot.tab || activeTab());
    window.scrollTo(0, snapshot.scroll);
  }

  function refresh(plugin, snapshot) {
    var url = "/permissions?fragment=1&plugin=" + encodeURIComponent(plugin || currentPlugin());
    return fetch(url, {
      credentials: "same-origin",
      headers: { "Accept": "text/html" }
    }).then(function (response) {
      if (!response.ok) {
        throw new Error("刷新页面失败");
      }
      return response.text();
    }).then(function (html) {
      var holder = document.createElement("div");
      holder.innerHTML = html.trim();
      var next = holder.firstElementChild;
      if (!next) {
        return;
      }
      root.replaceWith(next);
      root = next;
      if (window.relaybotEnhanceCombos) {
        window.relaybotEnhanceCombos(root);
      }
      wireTabs(root);
      restoreState(snapshot);
    });
  }

  function switchPlugin(data) {
    var plugin = data.get("plugin") || "";
    var url = new URL(window.location.href);
    if (plugin) {
      url.searchParams.set("plugin", plugin);
    } else {
      url.searchParams.delete("plugin");
    }
    url.hash = activeTab() === "groups" ? "groups" : "";
    window.history.replaceState(null, "", url.toString());
    refresh(plugin, snapshotState());
  }

  function submitForm(form, submitter) {
    if (pending) {
      return;
    }
    var method = (form.getAttribute("method") || "get").toLowerCase();
    if (method === "get") {
      switchPlugin(new FormData(form));
      return;
    }
    var body = new URLSearchParams(new FormData(form));
    if (submitter && submitter.name) {
      body.set(submitter.name, submitter.value);
    }
    var snapshot = snapshotState();
    pending = true;
    // form.action would resolve to the button named "action" (DOM clobbering),
    // so read the attribute itself.
    var action = form.getAttribute("action") || window.location.href;
    fetch(action, {
      method: "POST",
      body: body,
      credentials: "same-origin",
      headers: { "Accept": "application/json", "X-Requested-With": "fetch" }
    }).then(function (response) {
      return response.text().then(function (text) {
        var payload = null;
        try {
          payload = JSON.parse(text);
        } catch (error) {
          payload = null;
        }
        if (!payload) {
          throw new Error(text.trim().slice(0, 160) || "保存失败");
        }
        return payload;
      });
    }).then(function (payload) {
      if (!payload.ok) {
        toast(payload.error || "保存失败", true);
        return;
      }
      toast(payload.message || "已保存");
      return refresh(payload.plugin || currentPlugin(), snapshot);
    }).catch(function (error) {
      toast(error.message || "保存失败，请重试", true);
    }).then(function () {
      pending = false;
    });
  }

  // ---------------------------------------------------------------- wiring

  document.addEventListener("submit", function (event) {
    var form = event.target;
    if (!(form instanceof HTMLFormElement) || !form.closest("#permissions-content")) {
      return;
    }
    if (event.defaultPrevented) {
      return;
    }
    event.preventDefault();
    var submitter = event.submitter || form.__submitter || null;
    form.__submitter = null;
    submitForm(form, submitter);
  });

  // Segmented radio groups and auto-submit selects save as soon as they change.
  document.addEventListener("change", function (event) {
    var field = event.target;
    if (!(field instanceof HTMLElement) || !field.closest("#permissions-content")) {
      return;
    }
    var form = field.closest("form");
    if (!form) {
      return;
    }
    var auto = field.hasAttribute("data-auto-submit") ||
      (field.type === "radio" && field.closest(".seg") !== null) ||
      field.closest("form[data-autosave]") !== null;
    if (!auto) {
      return;
    }
    if (form.requestSubmit) {
      form.requestSubmit();
    } else {
      submitForm(form, null);
    }
  });

  if (window.relaybotEnhanceCombos) {
    window.relaybotEnhanceCombos(root);
  }
  wireTabs(root);
})();
