// Parent-side bridge for a sandboxed plugin workbench. The iframe is an opaque
// origin, so it cannot call the admin RPC itself; every action is posted here
// and replayed with the session's cookie and CSRF header.
(function () {
  "use strict";

  var meta = document.querySelector('meta[name="relaybot-console-rpc"]');
  var csrfMeta = document.querySelector('meta[name="relaybot-console-csrf"]');
  var frame = document.getElementById("plugin-console-frame");
  if (!meta || !csrfMeta || !frame) return;

  var reload = document.getElementById("plugin-console-reload");

  // Serving a new workbench document from the sandboxed frame itself would drop
  // the SameSite=Strict session cookie, so refreshes and same-workbench
  // navigations are replayed here, where the request is same-site again.
  var frameSrc = frame.getAttribute("src") || "";
  var frameHref = frameSrc;
  var framePath = "";
  try { framePath = new URL(frameSrc, window.location.href).pathname; } catch (e) {}

  function workbenchURL(candidate) {
    try {
      var url = new URL(candidate, window.location.href);
      if (url.protocol !== "http:" && url.protocol !== "https:") return "";
      if (url.origin !== window.location.origin) return "";
      if (framePath && url.pathname !== framePath) return "";
      return url.pathname + url.search;
    } catch (e) {
      return "";
    }
  }

  function navigateFrame(target) {
    // Assigning the frame's location from this (same-site) document keeps the
    // session cookie; setting src to the value it already has does not always
    // trigger a navigation, so drive location directly and fall back to src.
    try {
      frame.contentWindow.location.href = target;
    } catch (e) {
      frame.src = target;
    }
  }

  if (reload) {
    reload.addEventListener("click", function () {
      var target = workbenchURL(frameHref) || workbenchURL(frameSrc);
      if (target) navigateFrame(target);
    });
  }

  function reply(source, id, payload) {
    if (!source) return;
    source.postMessage({
      channel: "relaybot-console",
      type: "result",
      id: id,
      ok: !!(payload && payload.ok),
      response: (payload && payload.response) || null,
      error: (payload && payload.error) || ""
    }, "*");
  }

  window.addEventListener("message", function (event) {
    if (event.source !== frame.contentWindow) return;
    var data = event.data;
    if (!data || data.channel !== "relaybot-console") return;
    if (data.type === "location") {
      var current = workbenchURL(data.url);
      if (current) frameHref = current;
      return;
    }
    if (data.type === "reload") {
      var target = workbenchURL(frameHref) || workbenchURL(frameSrc);
      if (target) navigateFrame(target);
      return;
    }
    if (data.type === "navigate") {
      var next = workbenchURL(data.url);
      if (next) {
        frameHref = next;
        navigateFrame(next);
      }
      return;
    }
    if (data.type !== "call") return;
    var request = data.request || {};
    fetch(meta.getAttribute("content"), {
      method: "POST",
      credentials: "same-origin",
      headers: {
        "Content-Type": "application/json",
        "X-CSRF-Token": csrfMeta.getAttribute("content")
      },
      body: JSON.stringify(request)
    }).then(function (response) {
      return response.json().then(function (payload) {
        return { status: response.status, payload: payload };
      }).catch(function () {
        return { status: response.status, payload: { ok: false, error: "宿主返回了无效响应（HTTP " + response.status + "）" } };
      });
    }).then(function (result) {
      reply(event.source, data.id, result.payload);
    }).catch(function () {
      reply(event.source, data.id, { ok: false, error: "无法连接宿主，请刷新页面重试" });
    });
  });
})();
