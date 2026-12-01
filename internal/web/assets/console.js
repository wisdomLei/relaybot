// Shared console behaviour: toast feedback, confirm forms and the floating
// runtime log sheet. Everything is rendered with textContent so plugin output
// can never become HTML.
(function () {
  "use strict";

  // ---------------------------------------------------------------- toast

  var toastEl = null;
  var toastTimer = 0;

  function toast(message, isError) {
    if (!message) {
      return;
    }
    if (!toastEl) {
      toastEl = document.createElement("div");
      toastEl.className = "toast";
      toastEl.setAttribute("role", "status");
      document.body.appendChild(toastEl);
    }
    toastEl.textContent = message;
    toastEl.classList.toggle("error", !!isError);
    toastEl.classList.add("show");
    window.clearTimeout(toastTimer);
    toastTimer = window.setTimeout(function () {
      toastEl.classList.remove("show");
    }, 3200);
  }

  window.relaybotToast = toast;

  // ------------------------------------------------------------- confirm

  document.addEventListener("submit", function (event) {
    var form = event.target;
    if (!(form instanceof HTMLFormElement)) {
      return;
    }
    var question = form.getAttribute("data-confirm");
    if (!question) {
      return;
    }
    if (!window.confirm(question)) {
      // Stop the capture listener too: page scripts listen on document in the
      // bubble phase and would otherwise submit after the user cancelled.
      event.preventDefault();
      event.stopPropagation();
    }
  }, true);

  // ----------------------------------------------------------- comboboxes

  // A searchable picker is one text input with a dropdown, not a select plus a
  // separate filter box. The original <select> stays in the DOM (renamed to a
  // hidden field) so the form still submits without JavaScript.
  function enhanceCombo(select) {
    select.setAttribute("data-combo-ready", "1");
    var options = [];
    var placeholder = "";
    for (var index = 0; index < select.options.length; index++) {
      var option = select.options[index];
      if (option.value === "") {
        if (!placeholder) {
          placeholder = option.textContent.trim();
        }
        continue;
      }
      options.push({
        value: option.value,
        label: option.textContent.trim(),
        search: (option.getAttribute("data-search") || "").toLowerCase()
      });
    }

    var field = document.createElement("input");
    field.type = "hidden";
    field.name = select.name;
    field.value = select.value;
    select.removeAttribute("name");

    var wrap = document.createElement("div");
    wrap.className = "combo";

    var input = document.createElement("input");
    input.type = "text";
    input.className = "combo-input";
    input.autocomplete = "off";
    input.spellcheck = false;
    input.placeholder = select.getAttribute("data-placeholder") || placeholder || "输入以筛选…";
    input.setAttribute("role", "combobox");
    input.setAttribute("aria-autocomplete", "list");
    input.setAttribute("aria-expanded", "false");

    var menu = document.createElement("div");
    menu.className = "combo-menu";
    menu.setAttribute("role", "listbox");
    menu.hidden = true;

    select.parentNode.insertBefore(wrap, select);
    wrap.appendChild(select);
    wrap.appendChild(field);
    wrap.appendChild(input);
    wrap.appendChild(menu);

    var filtered = [];
    var active = -1;

    function findOption(value) {
      for (var index = 0; index < options.length; index++) {
        if (options[index].value === value) {
          return options[index];
        }
      }
      return null;
    }

    // Raw text is only accepted where a raw ID (or a free name) makes sense,
    // so a half-typed display name can never become a bogus member or group.
    function freeAllowed(value) {
      var kind = select.getAttribute("data-free");
      if (kind === "false") {
        return false;
      }
      if (kind === "group") {
        return /^[^\s]+@chatroom$/i.test(value);
      }
      if (kind === "wxid") {
        return /^(wxid_[A-Za-z0-9_-]+|[A-Za-z][A-Za-z0-9_.-]{2,})$/i.test(value);
      }
      return true;
    }

    function syncInput() {
      var current = findOption(field.value);
      input.value = current ? current.label : field.value;
    }

    function paint() {
      var query = input.value.trim().toLowerCase();
      var tokens = query ? query.split(/\s+/) : [];
      filtered = [];
      for (var index = 0; index < options.length; index++) {
        var option = options[index];
        var haystack = (option.label + " " + option.value + " " + option.search).toLowerCase();
        var matched = true;
        for (var token = 0; token < tokens.length; token++) {
          if (haystack.indexOf(tokens[token]) === -1) {
            matched = false;
            break;
          }
        }
        if (matched) {
          filtered.push(option);
        }
      }

      while (menu.firstChild) {
        menu.removeChild(menu.firstChild);
      }
      if (filtered.length === 0) {
        var empty = document.createElement("div");
        empty.className = "combo-empty";
        empty.textContent = freeAllowed(input.value.trim())
          ? "回车使用 “" + input.value.trim() + "”"
          : "没有匹配项";
        menu.appendChild(empty);
        active = -1;
        return;
      }
      for (var itemIndex = 0; itemIndex < filtered.length; itemIndex++) {
        var item = document.createElement("div");
        item.className = "combo-option";
        item.setAttribute("role", "option");
        item.setAttribute("aria-selected", filtered[itemIndex].value === field.value ? "true" : "false");
        item.textContent = filtered[itemIndex].label;
        item.addEventListener("mousedown", pickHandler(filtered[itemIndex]));
        menu.appendChild(item);
      }
      active = 0;
      highlight();
    }

    function pickHandler(option) {
      return function (event) {
        event.preventDefault();
        pick(option);
      };
    }

    function highlight() {
      var items = menu.querySelectorAll(".combo-option");
      for (var index = 0; index < items.length; index++) {
        items[index].classList.toggle("active", index === active);
      }
    }

    function openMenu() {
      paint();
      menu.hidden = false;
      input.setAttribute("aria-expanded", "true");
    }

    function closeMenu() {
      menu.hidden = true;
      input.setAttribute("aria-expanded", "false");
    }

    function commit(value) {
      var changed = field.value !== value;
      field.value = value;
      syncInput();
      closeMenu();
      if (changed) {
        select.dispatchEvent(new Event("change", { bubbles: true }));
      }
    }

    function pick(option) {
      commit(option.value);
    }

    function commitTyped() {
      var text = input.value.trim();
      if (!text) {
        commit("");
        return;
      }
      for (var index = 0; index < options.length; index++) {
        if (options[index].label.toLowerCase() === text.toLowerCase() ||
            options[index].value.toLowerCase() === text.toLowerCase()) {
          commit(options[index].value);
          return;
        }
      }
      if (freeAllowed(text)) {
        commit(text);
        return;
      }
      syncInput();
      closeMenu();
    }

    input.addEventListener("focus", function () {
      input.select();
      openMenu();
    });
    input.addEventListener("blur", function () {
      commitTyped();
      closeMenu();
    });
    input.addEventListener("input", openMenu);
    input.addEventListener("keydown", function (event) {
      if (event.key === "ArrowDown") {
        if (menu.hidden) {
          openMenu();
        } else {
          active = Math.min(active + 1, filtered.length - 1);
          highlight();
        }
        event.preventDefault();
      } else if (event.key === "ArrowUp") {
        active = Math.max(active - 1, 0);
        highlight();
        event.preventDefault();
      } else if (event.key === "Enter") {
        event.preventDefault();
        if (!menu.hidden && active >= 0 && filtered[active]) {
          pick(filtered[active]);
        } else {
          commitTyped();
        }
      } else if (event.key === "Escape") {
        syncInput();
        closeMenu();
        event.preventDefault();
      } else if (event.key === "Tab") {
        commitTyped();
      }
    });

    syncInput();
  }

  function enhanceCombos(scope) {
    var root = scope || document;
    var selects = root.querySelectorAll("select[data-combo]:not([data-combo-ready])");
    for (var index = 0; index < selects.length; index++) {
      enhanceCombo(selects[index]);
    }
  }

  window.relaybotEnhanceCombos = enhanceCombos;
  enhanceCombos(document);

  // --------------------------------------------------------- terminal log

  var sheet = document.querySelector("[data-log-sheet]");
  var fab = document.querySelector("[data-log-open]");
  if (!sheet || !fab) {
    return;
  }
  var view = sheet.querySelector("[data-log-view]");
  var levelSelect = sheet.querySelector("[data-log-level]");
  var searchInput = sheet.querySelector("[data-log-search]");
  var countEl = sheet.querySelector("[data-log-count]");
  var closeButton = sheet.querySelector("[data-log-close]");

  var PAGE_SIZE = 200;
  var entries = [];
  var nextBefore = 0;
  var hasMore = false;
  var loadingOlder = false;
  var controller = null;
  var generation = 0;

  function el(className, text) {
    var node = document.createElement("span");
    node.className = className;
    if (text !== undefined && text !== null) {
      node.textContent = String(text);
    }
    return node;
  }

  function shortTime(value) {
    var text = String(value || "");
    var found = text.match(/[T ](\d{2}:\d{2}:\d{2})/);
    return found ? found[1] : text;
  }

  function matches(line, level, query) {
    var lineLevel = String(line.level || "").toUpperCase();
    if (level && lineLevel !== level) {
      return false;
    }
    if (!query) {
      return true;
    }
    var parts = [line.time, line.level, line.message, line.component];
    var fields = line.fields || {};
    Object.keys(fields).forEach(function (key) {
      parts.push(key + "=" + fields[key]);
    });
    return parts.join(" ").toLowerCase().indexOf(query) >= 0;
  }

  function nearBottom() {
    if (!view) {
      return true;
    }
    return view.scrollHeight - view.scrollTop - view.clientHeight < 48;
  }

  function setCount(text) {
    if (countEl) {
      countEl.textContent = text || "";
    }
  }

  function updateCount(shown) {
    var level = levelSelect ? levelSelect.value : "";
    var query = searchInput ? searchInput.value.trim() : "";
    if (level || query) {
      setCount("显示 " + shown + " / " + entries.length + " 条");
      return;
    }
    setCount(entries.length + " 条" + (hasMore ? " · 顶部加载更早" : " · 已到开头"));
  }

  function moreRow() {
    var row = document.createElement("div");
    row.className = "log-more" + (loadingOlder ? " loading" : "");
    if (loadingOlder) {
      row.textContent = "↑ 正在加载更早的日志…";
    } else if (hasMore) {
      row.textContent = "↑ 向上滚动加载更早的日志";
      row.addEventListener("click", loadOlder);
    } else {
      row.textContent = "── 已到日志开头 ──";
    }
    return row;
  }

  function paint() {
    var stick = nearBottom();
    var level = levelSelect ? levelSelect.value : "";
    var query = searchInput ? searchInput.value.trim().toLowerCase() : "";
    view.textContent = "";
    if (entries.length) {
      view.appendChild(moreRow());
    }
    var fragment = document.createDocumentFragment();
    var shown = 0;
    entries.forEach(function (line) {
      if (!matches(line, level, query)) {
        return;
      }
      shown++;
      var row = document.createElement("div");
      row.className = "log-line";
      row.setAttribute("data-level", line.level || "");
      row.appendChild(el("lt", shortTime(line.time)));
      row.appendChild(el("lv " + String(line.level || "").toUpperCase(), line.level || ""));
      row.appendChild(el("src", line.component || ""));
      var message = el("msg", line.message || "");
      if (line.fields && Object.keys(line.fields).length) {
        var attrs = el("attrs", "");
        Object.keys(line.fields).forEach(function (key) {
          attrs.appendChild(el("", key + "=" + line.fields[key]));
        });
        message.appendChild(attrs);
      }
      row.appendChild(message);
      fragment.appendChild(row);
    });
    if (shown === 0) {
      var empty = document.createElement("div");
      empty.className = "log-empty";
      empty.textContent = entries.length
        ? "没有符合当前级别或搜索条件的日志。"
        : "暂无运行日志。宿主启动后写入 logs/relaybot.log。";
      view.appendChild(empty);
    } else {
      view.appendChild(fragment);
    }
    updateCount(shown);
    if (stick) {
      view.scrollTop = view.scrollHeight;
    }
  }

  function request(url) {
    if (controller) {
      controller.abort();
    }
    controller = new AbortController();
    return fetch(url, {
      credentials: "same-origin",
      headers: { "Accept": "application/json" },
      signal: controller.signal
    }).then(function (response) {
      if (!response.ok) {
        throw new Error("HTTP " + response.status);
      }
      return response.json();
    });
  }

  function showError(error) {
    entries = [];
    nextBefore = 0;
    hasMore = false;
    view.textContent = "";
    var empty = document.createElement("div");
    empty.className = "log-empty log-error";
    empty.textContent = "运行日志暂时无法读取（" + error.message + "）。";
    view.appendChild(empty);
    setCount("");
  }

  function loadLatest() {
    var gen = generation;
    entries = [];
    nextBefore = 0;
    hasMore = true;
    loadingOlder = false;
    view.textContent = "";
    var loading = document.createElement("div");
    loading.className = "log-empty";
    loading.textContent = "正在读取最新日志…";
    view.appendChild(loading);
    setCount("正在加载…");
    request("/api/logs/tail?lines=" + PAGE_SIZE).then(function (payload) {
      if (gen !== generation || !sheet.classList.contains("open")) {
        return;
      }
      entries = Array.isArray(payload.lines) ? payload.lines : [];
      nextBefore = Number(payload.next_before) || 0;
      hasMore = Boolean(payload.has_more) && nextBefore > 0;
      paint();
      view.scrollTop = view.scrollHeight;
    }).catch(function (error) {
      if (gen !== generation || error.name === "AbortError") {
        return;
      }
      showError(error);
    });
  }

  function loadOlder() {
    if (loadingOlder || !hasMore || nextBefore <= 0 || !sheet.classList.contains("open")) {
      return;
    }
    var gen = generation;
    loadingOlder = true;
    var beforeHeight = view.scrollHeight;
    var beforeTop = view.scrollTop;
    setCount("正在加载更早的日志…");
    request("/api/logs/tail?lines=" + PAGE_SIZE + "&before=" + encodeURIComponent(String(nextBefore)))
      .then(function (payload) {
        if (gen !== generation || !sheet.classList.contains("open")) {
          return;
        }
        var incoming = Array.isArray(payload.lines) ? payload.lines : [];
        entries = incoming.concat(entries);
        nextBefore = Number(payload.next_before) || 0;
        hasMore = Boolean(payload.has_more) && nextBefore > 0;
        loadingOlder = false;
        paint();
        view.scrollTop = view.scrollHeight - beforeHeight + beforeTop;
      }).catch(function (error) {
        if (gen !== generation || error.name === "AbortError") {
          return;
        }
        loadingOlder = false;
        updateCount(0);
        toast("加载更早的日志失败", true);
      });
  }

  function open() {
    if (sheet.classList.contains("open")) {
      return;
    }
    generation++;
    sheet.classList.add("open");
    sheet.setAttribute("aria-hidden", "false");
    fab.classList.add("hidden");
    loadLatest();
  }

  function close() {
    if (!sheet.classList.contains("open")) {
      return;
    }
    generation++;
    if (controller) {
      controller.abort();
      controller = null;
    }
    loadingOlder = false;
    entries = [];
    nextBefore = 0;
    hasMore = false;
    sheet.classList.remove("open");
    sheet.setAttribute("aria-hidden", "true");
    fab.classList.remove("hidden");
    view.textContent = "";
    setCount("");
  }

  fab.addEventListener("click", open);
  if (closeButton) {
    closeButton.addEventListener("click", close);
  }
  if (levelSelect) {
    levelSelect.addEventListener("change", paint);
  }
  if (searchInput) {
    searchInput.addEventListener("input", paint);
  }
  view.addEventListener("scroll", function () {
    if (loadingOlder || !hasMore || !sheet.classList.contains("open")) {
      return;
    }
    if (view.scrollHeight <= view.clientHeight + 8) {
      return;
    }
    if (view.scrollTop <= 32) {
      loadOlder();
    }
  }, { passive: true });
  document.addEventListener("keydown", function (event) {
    if (event.key === "Escape" && sheet.classList.contains("open")) {
      close();
    }
  });
})();