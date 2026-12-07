// Save without a full page reload.
//
// Every state-changing form on the adapter, plugin and access pages posts to a
// host endpoint that answers 303 See Other back to the referring page with
// ?msg= / ?err= in the query. Letting the browser follow that redirect
// re-renders the whole document, which throws away the scroll position, every
// open <details>, and anything half-typed in another form.
//
// This script keeps the same endpoints, the same request bodies and the same
// server-side redirect; only the browser side changes. The form is posted with
// fetch(), which follows the 303 itself without navigating, so the page is
// never torn down. The final response URL carries the host's own ?msg= / ?err=
// and is surfaced as a toast plus an inline hint next to the button, and the
// few display regions the templates marked with data-live-region are swapped
// from the freshly rendered HTML, so the host stays the single source of truth.
//
// If this script never runs, the form submits normally and the server-rendered
// flash still reports the outcome.
//
// Nothing here writes host-supplied text as markup: every value goes through
// textContent, and the replacement regions are moved node by node.
(function () {
  "use strict";

  var TOAST_MS = 3600;
  var HINT_MS = 4500;

  // ---- toast ---------------------------------------------------------------

  var toastNode = null;
  var toastTimer = 0;

  function ensureToast() {
    if (toastNode && document.body.contains(toastNode)) {
      return toastNode;
    }
    toastNode = document.querySelector("[data-toast]");
    if (!toastNode) {
      toastNode = document.createElement("div");
      toastNode.className = "toast";
      toastNode.setAttribute("data-toast", "");
      document.body.appendChild(toastNode);
    }
    toastNode.setAttribute("role", "status");
    toastNode.setAttribute("aria-live", "polite");
    return toastNode;
  }

  function toast(message, isError) {
    if (!message) {
      return;
    }
    // textContent below replaces the whole toast, which also drops any undo
    // button a previous message attached — an undo belongs to the change it
    // undoes, not to whatever follows.
    var node = ensureToast();
    node.textContent = message;
    node.classList.toggle("error", Boolean(isError));
    node.classList.add("show");
    window.clearTimeout(toastTimer);
    toastTimer = window.setTimeout(function () {
      node.classList.remove("show");
    }, TOAST_MS);
  }

  // data.js already calls this name on the data page, where nothing ever
  // defined it, so every query outcome there was silently dropped. Defining it
  // here makes that call work and gives the rest of the console one toast.
  window.relaybotToast = toast;

  // relaybotToastAttach appends a labelled action button to the current toast.
  // It is the escape hatch the undo window uses (settle.js): the toast itself
  // knows nothing about undo, it only hosts a button with the caller's label
  // and click handler. A click on the action keeps the toast up so the next
  // result replaces it.
  window.relaybotToastAttach = function (label, onClick) {
    var node = ensureToast();
    var actions = node.querySelector("[data-toast-actions]");
    if (!actions) {
      actions = document.createElement("span");
      actions.className = "toast-actions";
      actions.setAttribute("data-toast-actions", "");
      node.appendChild(actions);
    } else {
      actions.textContent = "";
    }
    var button = document.createElement("button");
    button.type = "button";
    button.className = "toast-undo";
    button.textContent = label;
    button.addEventListener("click", function (event) {
      event.stopPropagation();
      if (onClick) {
        onClick();
      }
    });
    actions.appendChild(button);
    return button;
  };

  // ---- inline hint ---------------------------------------------------------

  function setHint(form, message, isError) {
    var node = form.querySelector("[data-save-hint]");
    if (!node) {
      return;
    }
    node.textContent = message || "";
    node.classList.toggle("err", Boolean(isError));
    node.classList.toggle("ok", Boolean(message) && !isError);
    window.clearTimeout(node._hintTimer);
    if (message) {
      node._hintTimer = window.setTimeout(function () {
        node.textContent = "";
        node.classList.remove("err", "ok");
      }, HINT_MS);
    }
  }

  function busy(form, on) {
    var buttons = form.querySelectorAll("button[type=submit], button:not([type])");
    Array.prototype.forEach.call(buttons, function (button) {
      if (on) {
        if (!button.disabled) {
          button.setAttribute("data-save-busy", "1");
          button.disabled = true;
        }
      } else if (button.getAttribute("data-save-busy") === "1") {
        button.removeAttribute("data-save-busy");
        button.disabled = false;
      }
    });
    if (on) {
      form.setAttribute("aria-busy", "true");
    } else {
      form.removeAttribute("aria-busy");
    }
  }

  // ---- live regions --------------------------------------------------------

  function regionSelector(node) {
    var name = node.getAttribute("data-live-region");
    var key = node.getAttribute("data-live-key");
    var selector = '[data-live-region="' + name + '"]';
    if (key) {
      selector += '[data-live-key="' + key.replace(/"/g, '\\"') + '"]';
    }
    return selector;
  }

  // A replaced region may itself contain a <details> the administrator opened.
  // The fresh HTML always renders them closed, so the open state is carried
  // across by position.
  function adoptDetails(oldNode, newNode) {
    var before = oldNode.querySelectorAll("details");
    var after = newNode.querySelectorAll("details");
    for (var index = 0; index < after.length && index < before.length; index++) {
      if (before[index].open) {
        after[index].open = true;
      }
    }
  }

  // swapRegions replaces every marked region in the live document with the same
  // region from the freshly rendered page. A region the fresh page no longer
  // has is left alone: the change was structural, and the forms that cause that
  // are not intercepted in the first place.
  function swapRegions(html) {
    var fresh;
    try {
      fresh = new DOMParser().parseFromString(html, "text/html");
    } catch (error) {
      return 0;
    }
    var swapped = 0;
    var regions = document.querySelectorAll("[data-live-region]");
    Array.prototype.forEach.call(regions, function (current) {
      var next = fresh.querySelector(regionSelector(current));
      if (!next) {
        return;
      }
      adoptDetails(current, next);
      current.replaceWith(next);
      swapped++;
    });
    return swapped;
  }

  // ---- submit --------------------------------------------------------------

  // ownsSubmit reports whether another script already handles this form, or
  // whether its result changes the page's structure rather than a value.
  function ownsSubmit(form) {
    if (form.hasAttribute("data-live-off")) {
      return true;
    }
    if (form.hasAttribute("data-install-preview") || form.hasAttribute("data-install-confirm")) {
      return true;
    }
    if (form.closest("[data-capability-dialog]")) {
      return true;
    }
    return false;
  }

  // Registered on DOMContentLoaded, after every deferred page script has run,
  // so this listener is the last one on the document: a page script that
  // refuses a submission (a cancelled confirm dialog, a client-side settings
  // error) has already called preventDefault by the time this runs.
  function wire() {
    document.addEventListener("submit", onSubmit);
  }

  function onSubmit(event) {
    var form = event.target;
    if (!(form instanceof HTMLFormElement) || event.defaultPrevented) {
      return;
    }
    if (ownsSubmit(form)) {
      return;
    }
    var method = (form.getAttribute("method") || "get").toLowerCase();
    if (method !== "post" || form.hasAttribute("enctype")) {
      return;
    }
    event.preventDefault();

    var body = new URLSearchParams(new FormData(form));
    busy(form, true);
    setHint(form, "保存中…", false);

    fetch(form.getAttribute("action") || window.location.pathname, {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/x-www-form-urlencoded; charset=UTF-8" },
      // Following the redirect inside fetch keeps the host's contract intact
      // (303 to the referring page with ?msg=/?err=) without navigating: the
      // document, its scroll position and every open <details> stay as they are.
      redirect: "follow",
      body: body.toString()
    }).then(function (response) {
      return response.text().then(function (html) {
        return { ok: response.ok, status: response.status, url: response.url, html: html };
      });
    }).then(function (result) {
      if (!result.ok) {
        throw new Error("HTTP " + result.status);
      }
      var outcome = { message: "", error: "" };
      try {
        var parsed = new URL(result.url, window.location.href);
        outcome.message = parsed.searchParams.get("msg") || "";
        outcome.error = parsed.searchParams.get("err") || "";
      } catch (error) {
        // An unparseable URL cannot be surfaced; the generic message below
        // still tells the administrator the request went through.
      }
      swapRegions(result.html);
      var text = outcome.error || outcome.message || "已保存";
      setHint(form, text, Boolean(outcome.error));
      toast(text, Boolean(outcome.error));
      // Settle-on-change listens for this to open its undo window: the form
      // reference lets it find which radio group moved and re-post the value
      // that body carried before. Carried on the same document dispatch as the
      // submit so listeners run in script-order.
      document.dispatchEvent(new CustomEvent("relaybot:save", {
        bubbles: true,
        detail: {
          form: form,
          ok: !outcome.error,
          message: outcome.message,
          error: outcome.error
        }
      }));
    }).catch(function (error) {
      var text = "保存失败：" + (error && error.message ? error.message : "网络错误");
      setHint(form, text, true);
      toast(text, true);
    }).then(function () {
      busy(form, false);
    });
  }

  // ---- server-rendered flash ----------------------------------------------

  // A page that arrived with a flash in the query (a followed redirect from a
  // non-intercepted form, or a shared link) reports it once as a toast and
  // drops the query, so a later refresh does not repeat the message.
  function consumeFlash() {
    var flash = document.querySelector(".flash");
    var query = new URLSearchParams(window.location.search);
    var message = query.get("msg") || "";
    var problem = query.get("err") || "";
    if (!message && !problem && flash) {
      message = (flash.textContent || "").trim();
      problem = flash.classList.contains("error") ? message : "";
      message = problem ? "" : message;
    }
    if (message || problem) {
      toast(problem || message, Boolean(problem));
    }
    if (query.has("msg") || query.has("err")) {
      query.delete("msg");
      query.delete("err");
      var rest = query.toString();
      window.history.replaceState(null, "", window.location.pathname + (rest ? "?" + rest : ""));
    }
  }

  function start() {
    wire();
    consumeFlash();
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", start);
  } else {
    start();
  }
})();
