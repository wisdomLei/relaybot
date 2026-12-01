// Plugins page: async saves, drag-and-drop ordering, upload dropzones and
// card navigation to the permission page.
(function () {
  "use strict";

  // console.js defines the shared toast. Resolve it at call time so script
  // order can never turn feedback into a silent no-op.
  function toast(message, isError) {
    if (window.relaybotToast) {
      window.relaybotToast(message, isError);
    }
  }
  var list = document.querySelector("[data-plugin-list]");
  var csrf = document.querySelector("input[name=csrf]");

  function postForm(form, extra) {
    // The server's auth middleware runs ParseForm, which does not read a
    // multipart body. Encode regular form saves as urlencoded so the CSRF
    // field is visible; multipart stays reserved for real file uploads.
    var body = new URLSearchParams();
    new FormData(form).forEach(function (value, key) {
      if (typeof value === "string") {
        body.append(key, value);
      }
    });
    if (extra) {
      Object.keys(extra).forEach(function (key) {
        body.set(key, extra[key]);
      });
    }
    return fetch(form.getAttribute("action"), {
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
    });
  }

  // ------------------------------------------------------------ async forms

  // The status dot is the single source of truth for "colour = state"; update
  // it as soon as the global switch saves instead of waiting for a reload.
  function paintGlobalDot(form) {
    var card = form.closest(".plugin-card");
    var dot = card ? card.querySelector(".status-dot") : null;
    if (!dot) {
      return;
    }
    var selected = form.querySelector("input[name=enabled]:checked");
    var on = !selected || selected.value === "1";
    dot.classList.toggle("on", on);
    dot.classList.toggle("off", !on);
    var label = on ? "全局启用" : "全局停用";
    dot.setAttribute("title", label);
    dot.setAttribute("aria-label", label);
  }

  document.addEventListener("submit", function (event) {
    var form = event.target;
    if (!(form instanceof HTMLFormElement)) {
      return;
    }
    if (event.defaultPrevented) {
      return;
    }
    if (!form.hasAttribute("data-async") || form.hasAttribute("data-upload")) {
      return;
    }
    event.preventDefault();
    var submitter = event.submitter;
    var extra = null;
    if (submitter && submitter.name) {
      extra = {};
      extra[submitter.name] = submitter.value;
    }
    postForm(form, extra)
      .then(function (payload) {
        if (!payload.ok) {
          toast(payload.error || "保存失败", true);
          return;
        }
        toast(payload.message || "已保存");
        if (form.getAttribute("action") && form.getAttribute("action").indexOf("/global") >= 0) {
          paintGlobalDot(form);
        }
        if (form.hasAttribute("data-reload")) {
          window.location.reload();
        }
      })
      .catch(function (error) {
        toast(error.message || "保存失败，请重试", true);
      });
  });

  // Auto-save on change, except the sort box which reorders the whole page.
  document.addEventListener("change", function (event) {
    var field = event.target;
    if (!(field instanceof HTMLElement)) {
      return;
    }
    var form = field.closest("form[data-autosave]");
    if (!form) {
      return;
    }
    if (field.name === "sort_order") {
      postForm(form).then(function (payload) {
        if (!payload.ok) {
          toast(payload.error || "保存失败", true);
          return;
        }
        window.location.reload();
      }).catch(function (error) {
        toast(error.message || "保存失败，请重试", true);
      });
      return;
    }
    form.requestSubmit ? form.requestSubmit() : form.submit();
  });

  // --------------------------------------------------------------- dropzones

  document.querySelectorAll("form[data-upload]").forEach(function (form) {
    var input = form.querySelector("input[type=file]");
    if (!input) {
      return;
    }
    form.addEventListener("click", function (event) {
      if (event.target.closest("button, a, input, label")) {
        return;
      }
      input.click();
    });
    ["dragenter", "dragover"].forEach(function (name) {
      form.addEventListener(name, function (event) {
        event.preventDefault();
        form.classList.add("over");
      });
    });
    ["dragleave", "drop"].forEach(function (name) {
      form.addEventListener(name, function (event) {
        event.preventDefault();
        form.classList.remove("over");
      });
    });
    form.addEventListener("drop", function (event) {
      if (event.dataTransfer && event.dataTransfer.files.length) {
        upload(form, event.dataTransfer.files[0]);
      }
    });
    input.addEventListener("change", function () {
      if (input.files && input.files.length) {
        upload(form, input.files[0]);
      }
    });
    function upload(target, file) {
      var busy = target.classList.contains("busy");
      if (busy) {
        return;
      }
      target.classList.add("busy");
      var body = new FormData(target);
      body.set("file", file, file.name);
      var message = target.querySelector("div");
      var original = message ? message.textContent : "";
      if (message) {
        message.textContent = "正在上传 " + file.name + "…";
      }
      fetch(target.getAttribute("action"), {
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
            throw new Error(text.trim().slice(0, 200) || "上传失败");
          }
          return payload;
        });
      }).then(function (payload) {
        if (!payload.ok) {
          toast(payload.error || "上传失败", true);
          return;
        }
        toast(payload.message || "上传成功");
        window.setTimeout(function () { window.location.reload(); }, 500);
      }).catch(function (error) {
        toast(error.message || "上传失败，请重试", true);
      }).then(function () {
        target.classList.remove("busy");
        if (message) {
          message.textContent = original;
        }
        input.value = "";
      });
    }
  });

  // ------------------------------------------------------------- card links

  document.addEventListener("click", function (event) {
    var card = event.target.closest(".plugin-card");
    if (!card) {
      return;
    }
    if (event.target.closest("a, button, input, select, textarea, label, form, details, summary, .drag-handle")) {
      return;
    }
    if (window.getSelection && String(window.getSelection())) {
      return;
    }
    var link = card.getAttribute("data-card-link");
    if (link) {
      window.location.href = link;
    }
  });

  // ------------------------------------------------------------ drag order

  if (list) {
    var dragging = null;
    list.querySelectorAll(".plugin-card").forEach(function (card) {
      card.addEventListener("dragstart", function (event) {
        dragging = card;
        card.classList.add("dragging");
        if (event.dataTransfer) {
          event.dataTransfer.effectAllowed = "move";
          try { event.dataTransfer.setData("text/plain", card.getAttribute("data-plugin-id")); } catch (error) {}
        }
      });
      card.addEventListener("dragend", function () {
        card.classList.remove("dragging");
        list.querySelectorAll(".drop-target").forEach(function (other) {
          other.classList.remove("drop-target");
        });
        dragging = null;
      });
      card.addEventListener("dragover", function (event) {
        if (!dragging || dragging === card) {
          return;
        }
        event.preventDefault();
        var rect = card.getBoundingClientRect();
        var after = event.clientY > rect.top + rect.height / 2;
        list.insertBefore(dragging, after ? card.nextSibling : card);
      });
    });

    list.addEventListener("drop", function (event) {
      if (!dragging) {
        return;
      }
      event.preventDefault();
      var ids = [];
      list.querySelectorAll(".plugin-card").forEach(function (card) {
        ids.push(card.getAttribute("data-plugin-id"));
      });
      var body = new URLSearchParams();
      if (csrf) {
        body.set("csrf", csrf.value);
      }
      body.set("order", ids.join(","));
      fetch("/plugins/reorder", {
        method: "POST",
        body: body,
        credentials: "same-origin",
        headers: { "Accept": "application/json", "X-Requested-With": "fetch" }
      }).then(function (response) {
        return response.json();
      }).then(function (payload) {
        if (!payload.ok) {
          toast(payload.error || "排序保存失败", true);
          return;
        }
        toast(payload.message || "排序已保存");
        window.setTimeout(function () { window.location.reload(); }, 400);
      }).catch(function () {
        toast("排序保存失败，请重试", true);
      });
    });
  }
})();
