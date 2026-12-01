// Injected into every plugin workbench document before the plugin fragment.
// It exposes relaybotConsole.call(request) and forwards results back by id.
(function () {
  "use strict";

  var pending = {};
  var sequence = 0;
  var standalone = window.parent === window;

  if (standalone) {
    var banner = document.createElement("div");
    banner.setAttribute("role", "alert");
    banner.textContent = "请从 RelayBot 插件控制台打开这个工作台；单独打开时无法执行操作。";
    banner.style.cssText = "margin:0;padding:10px 14px;font:13px system-ui,sans-serif;background:#fef3c7;color:#92400e;border-bottom:1px solid #fcd34d;";
    document.body.insertBefore(banner, document.body.firstChild);
  }

  function settle(id, ok, response, error) {
    var entry = pending[id];
    if (!entry) return;
    delete pending[id];
    if (ok) entry.resolve(response || {});
    else entry.reject(new Error(error || "操作失败"));
  }

  window.relaybotConsole = {
    call: function (request) {
      return new Promise(function (resolve, reject) {
        if (standalone) {
          reject(new Error("请从 RelayBot 插件控制台打开工作台"));
          return;
        }
        var id = "r" + (++sequence);
        pending[id] = { resolve: resolve, reject: reject };
        window.parent.postMessage({
          channel: "relaybot-console",
          type: "call",
          id: id,
          request: request || {}
        }, "*");
      });
    },
    // Reload through the parent: a navigation started inside this sandboxed
    // document is cross-site, so the SameSite=Strict session cookie is not sent
    // and the request would land on the login page.
    reload: function () {
      if (standalone) {
        window.location.reload();
        return;
      }
      window.parent.postMessage({ channel: "relaybot-console", type: "reload" }, "*");
    },
    // Navigate to another page of this same workbench through the parent for
    // the same cookie reason. Relative URLs are resolved against this one.
    navigate: function (target) {
      if (standalone) {
        window.location.href = target;
        return;
      }
      window.parent.postMessage({
        channel: "relaybot-console", type: "navigate", url: String(target)
      }, "*");
    }
  };

  // Keep the parent's copy of the workbench URL current so its refresh uses the
  // page the admin is actually looking at.
  if (!standalone) {
    window.parent.postMessage({
      channel: "relaybot-console", type: "location", url: window.location.href
    }, "*");
  }

  // Same-workbench links (pager, breadcrumbs) must be navigated by the parent
  // as well; intercept them before the sandboxed document starts a request.
  document.addEventListener("click", function (event) {
    if (standalone) return;
    var node = event.target;
    var link = node && node.closest ? node.closest("a[href]") : null;
    if (!link) return;
    var href = link.getAttribute("href") || "";
    if (!href || href.charAt(0) === "#") return;
    var url;
    try { url = new URL(href, window.location.href); } catch (e) { return; }
    if (url.protocol !== "http:" && url.protocol !== "https:") return;
    if (url.pathname !== window.location.pathname) return;
    event.preventDefault();
    window.relaybotConsole.navigate(url.href);
  }, true);

  window.addEventListener("message", function (event) {
    if (event.source !== window.parent) return;
    var data = event.data;
    if (!data || data.channel !== "relaybot-console" || data.type !== "result") return;
    settle(data.id, data.ok, data.response, data.error);
  });
})();
