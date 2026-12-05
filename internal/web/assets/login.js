// Unified channel login panel: expands the form the adapter declared, polls the
// host for the flow state and reloads the page once a login succeeds so the
// channel status reflects the new account state.
(function () {
  "use strict";

  var POLL_MS = 2000;
  var panels = document.querySelectorAll("[data-login]");
  if (!panels.length) {
    return;
  }

  function show(panel, name) {
    var targets = panel.querySelectorAll("[data-login-panel]");
    for (var i = 0; i < targets.length; i++) {
      var target = targets[i];
      target.hidden = target.getAttribute("data-login-panel") !== name;
    }
    panel.setAttribute("data-open", name || "");
  }

  function text(node, value) {
    if (node) {
      node.textContent = value || "";
    }
  }

  function paintCountdown(panel) {
    var node = panel.querySelector("[data-login-countdown]");
    if (!node) {
      return;
    }
    var raw = node.getAttribute("data-expires");
    if (!raw) {
      node.textContent = "";
      return;
    }
    var expires = Number(raw);
    if (!isFinite(expires)) {
      node.textContent = "";
      return;
    }
    var left = Math.round((expires - Date.now()) / 1000);
    if (left <= 0) {
      node.textContent = "二维码已过期，请刷新";
      return;
    }
    node.textContent = "二维码将在 " + left + " 秒后过期";
  }

  // safeQR accepts only an image data URL. The host forwards whatever the
  // adapter returned, so the browser is the last place to keep a non-image
  // value from being assigned to img.src.
  function safeQR(value) {
    return typeof value === "string" && /^data:image\/(png|jpeg|gif|webp|bmp|svg\+xml);base64,[A-Za-z0-9+/=]+$/.test(value);
  }

  function paintQR(image, value) {
    if (!image) {
      return;
    }
    if (safeQR(value)) {
      image.setAttribute("src", value);
      image.setAttribute("data-qr", value);
      return;
    }
    image.removeAttribute("src");
    image.removeAttribute("data-qr");
  }

  function apply(panel, state) {
    // The QR data URL arrives in data-qr (or from the poll) and is only ever
    // assigned to img.src; a data: image needs no network request.
    paintQR(panel.querySelector("[data-login-qr]"), state.qrDataUrl);
    text(panel.querySelector("[data-login-status]"), state.label);
    text(panel.querySelector("[data-login-reason]"), state.reason);
    text(panel.querySelector("[data-login-password-status]"), state.label);
    var countdown = panel.querySelector("[data-login-countdown]");
    if (countdown) {
      // A zero time.Time serializes as year 1; treat it as "no expiry".
      var expires = state.expiresAt && state.expiresAt.indexOf("0001-") !== 0 ? state.expiresAt : "";
      if (expires) {
        countdown.setAttribute("data-expires", String(Date.parse(expires)));
      } else {
        countdown.removeAttribute("data-expires");
      }
      paintCountdown(panel);
    }
    var previous = panel.getAttribute("data-state") || "";
    panel.setAttribute("data-state", state.status || "");
    // A finished login changes the channel status the server rendered; reload so
    // the adapter's account.status shows up without a manual refresh.
    if (state.status === "success" && previous !== "success") {
      window.location.reload();
    }
  }

  function poll(panel) {
    var channel = panel.getAttribute("data-channel");
    if (!channel) {
      return;
    }
    fetch("/channels/" + encodeURIComponent(channel) + "/login/state", {
      credentials: "same-origin",
      headers: { Accept: "application/json" },
    })
      .then(function (response) {
        return response.ok ? response.json() : null;
      })
      .then(function (state) {
        if (state) {
          apply(panel, state);
        }
      })
      .catch(function () {
        // A transient failure is fine: the next tick retries.
      });
  }

  Array.prototype.forEach.call(panels, function (panel) {
    var state = panel.getAttribute("data-state") || "";
    // The server rendered the QR data URL into data-qr; paint it once so the
    // image is visible before the first poll answers.
    var image = panel.querySelector("[data-login-qr]");
    var initialQR = image ? image.getAttribute("data-qr") : "";
    if (image && initialQR) {
      paintQR(image, initialQR);
    }
    // Reopen the form that was in use before the redirect.
    if (state) {
      show(panel, panel.querySelector("[data-login-panel='qr']") ? "qr" : "password");
    }
    panel.addEventListener("click", function (event) {
      var button = event.target.closest("[data-login-toggle]");
      if (!button || !panel.contains(button)) {
        return;
      }
      var name = button.getAttribute("data-login-toggle");
      var open = panel.getAttribute("data-open") === name;
      show(panel, open ? "" : name);
    });
    paintCountdown(panel);
    window.setInterval(function () {
      paintCountdown(panel);
    }, 1000);
    window.setInterval(function () {
      poll(panel);
    }, POLL_MS);
  });
})();
