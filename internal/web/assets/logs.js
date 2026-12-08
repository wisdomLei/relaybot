// Unified log viewer with one tab per source.
//
// GET /api/logs/tail?source=host|adapter:<id>|plugin:<id> returns the same line
// shape for every source. The layout puts a bottom sheet behind the fixed
// "运行日志" button on every authenticated page; /logs renders the same tabs
// inline. Each [data-logger] root is independent: it owns its tabs, its loaded
// pages and its filter state, so the page view never steals the sheet's data.
//
// The sheet follows the wxbot skeleton: a fixed fab opens a bottom sheet, the
// toolbar filters the active tab, scrolling to the top loads older pages, and
// Escape or the close button hides it. Clicks are delegated from the document
// so a re-rendered page can never leave the button without a handler.
(function () {
  "use strict";

  var PAGE_SIZE = 200;

  function shortTime(value) {
    if (!value) {
      return "";
    }
    var parsed = new Date(value);
    if (isNaN(parsed.getTime())) {
      return value;
    }
    var pad = function (number) {
      return number < 10 ? "0" + number : String(number);
    };
    return pad(parsed.getMonth() + 1) + "-" + pad(parsed.getDate()) + " " +
      pad(parsed.getHours()) + ":" + pad(parsed.getMinutes()) + ":" + pad(parsed.getSeconds());
  }

  function sourceOf(entry) {
    return String(entry.source || "host");
  }

  function element(className, text) {
    var node = document.createElement("span");
    node.className = className;
    if (text !== undefined && text !== null) {
      node.textContent = String(text);
    }
    return node;
  }

  function install(root, lazy) {
    var view = root.querySelector("[data-log-view]");
    if (!view) {
      return null;
    }
    var levelSelect = root.querySelector("[data-log-level]");
    var searchInput = root.querySelector("[data-log-search]");
    var refreshButton = root.querySelector("[data-log-refresh]");
    var countLabel = root.querySelector("[data-log-count]");
    var followBox = root.querySelector("[data-log-follow]");
    var tabs = Array.prototype.slice.call(root.querySelectorAll("[data-log-tab]"));

    var defaultSource = root.getAttribute("data-log-default-source") || "";
    if (!hasTab(defaultSource)) {
      defaultSource = tabs.length ? tabs[0].getAttribute("data-log-tab") : "host";
    }

    var state = {
      source: defaultSource,
      entries: [],
      nextBefore: 0,
      hasMore: false,
      loadingOlder: false,
      controller: null,
      generation: 0
    };

    function hasTab(source) {
      for (var index = 0; index < tabs.length; index++) {
        if (tabs[index].getAttribute("data-log-tab") === source) {
          return true;
        }
      }
      return false;
    }

    function selectTab(source) {
      state.source = source;
      for (var index = 0; index < tabs.length; index++) {
        var tab = tabs[index];
        tab.setAttribute("aria-selected",
          tab.getAttribute("data-log-tab") === source ? "true" : "false");
      }
    }

    function nearBottom() {
      return view.scrollHeight - view.scrollTop - view.clientHeight < 48;
    }

    function matches(entry) {
      var level = levelSelect ? levelSelect.value : "";
      if (level && String(entry.level).toUpperCase() !== level) {
        return false;
      }
      var keyword = searchInput ? searchInput.value.trim().toLowerCase() : "";
      if (!keyword) {
        return true;
      }
      var fields = entry.fields || {};
      var parts = [
        entry.time, entry.level, entry.message, entry.component, sourceOf(entry)
      ];
      Object.keys(fields).forEach(function (key) {
        parts.push(key + "=" + fields[key]);
      });
      return parts.join(" ").toLowerCase().indexOf(keyword) >= 0;
    }

    function buildLine(entry) {
      var row = document.createElement("div");
      row.className = "log-line";
      row.setAttribute("data-level", entry.level || "");
      row.appendChild(element("lt", shortTime(entry.time)));

      var levelName = String(entry.level || "").toUpperCase();
      row.appendChild(element("lv " + levelName, levelName));

      var source = sourceOf(entry);
      var sourceNode = element("src source-" + source.split(":")[0],
        source.replace(/^host$/, "宿主"));
      row.appendChild(sourceNode);

      row.appendChild(element("comp", entry.component || ""));

      var message = element("msg", entry.message || "");
      var fields = entry.fields || {};
      Object.keys(fields).sort().forEach(function (key) {
        message.appendChild(element("attrs", key + "=" + fields[key]));
      });
      row.appendChild(message);
      return row;
    }

    function moreRow() {
      var row = document.createElement("div");
      row.className = "log-more" + (state.loadingOlder ? " loading" : "");
      if (state.loadingOlder) {
        row.textContent = "↑ 正在加载更早的日志…";
      } else if (state.hasMore) {
        row.textContent = "↑ 向上滚动加载更早的日志";
        row.addEventListener("click", loadOlder);
      } else {
        row.textContent = "── 已到日志开头 ──";
      }
      return row;
    }

    function paint() {
      var stick = nearBottom();
      view.textContent = "";
      if (state.entries.length) {
        view.appendChild(moreRow());
      }
      var shown = 0;
      var fragment = document.createDocumentFragment();
      state.entries.forEach(function (entry) {
        if (!matches(entry)) {
          return;
        }
        shown++;
        fragment.appendChild(buildLine(entry));
      });
      if (shown === 0) {
        var empty = document.createElement("div");
        empty.className = "log-empty";
        empty.textContent = state.entries.length
          ? "没有符合当前级别或搜索条件的日志。"
          : "这个来源还没有日志。";
        view.appendChild(empty);
      } else {
        view.appendChild(fragment);
      }
      if (countLabel) {
        var filtered = levelSelect && levelSelect.value ||
          searchInput && searchInput.value.trim();
        if (filtered) {
          countLabel.textContent = "显示 " + shown + " / " + state.entries.length + " 行";
        } else {
          countLabel.textContent = state.entries.length + " 行" +
            (state.hasMore ? " · 顶部加载更早" : " · 已到开头");
        }
      }
      if (stick) {
        view.scrollTop = view.scrollHeight;
      }
    }

    function clear() {
      state.generation++;
      if (state.controller) {
        state.controller.abort();
        state.controller = null;
      }
      state.entries = [];
      state.nextBefore = 0;
      state.hasMore = false;
      state.loadingOlder = false;
      view.textContent = "";
      if (countLabel) {
        countLabel.textContent = "";
      }
    }

    function request(url) {
      if (state.controller) {
        state.controller.abort();
      }
      state.controller = new AbortController();
      return fetch(url, {
        credentials: "same-origin",
        headers: { "Accept": "application/json" },
        signal: state.controller.signal
      }).then(function (response) {
        if (!response.ok) {
          throw new Error("HTTP " + response.status);
        }
        return response.json();
      });
    }

    function showError(error) {
      state.entries = [];
      state.nextBefore = 0;
      state.hasMore = false;
      view.textContent = "";
      var empty = document.createElement("div");
      empty.className = "log-empty log-error";
      empty.textContent = "运行日志暂时无法读取（" + error.message + "）。";
      view.appendChild(empty);
      if (countLabel) {
        countLabel.textContent = "";
      }
    }

    function loadLatest() {
      var generation = state.generation;
      state.entries = [];
      state.nextBefore = 0;
      state.hasMore = true;
      state.loadingOlder = false;
      view.textContent = "";
      var loading = document.createElement("div");
      loading.className = "log-empty";
      loading.textContent = "正在读取最新日志…";
      view.appendChild(loading);
      if (countLabel) {
        countLabel.textContent = "正在加载…";
      }
      var source = state.source;
      request("/api/logs/tail?lines=" + PAGE_SIZE + "&source=" + encodeURIComponent(source))
        .then(function (payload) {
          if (generation !== state.generation) {
            return;
          }
          state.entries = Array.isArray(payload.lines) ? payload.lines : [];
          state.nextBefore = Number(payload.next_before) || 0;
          state.hasMore = Boolean(payload.has_more) && state.nextBefore > 0;
          paint();
          view.scrollTop = view.scrollHeight;
        })
        .catch(function (error) {
          if (generation !== state.generation || error.name === "AbortError") {
            return;
          }
          showError(error);
        });
    }

    function loadOlder() {
      if (state.loadingOlder || !state.hasMore || state.nextBefore <= 0) {
        return;
      }
      var generation = state.generation;
      state.loadingOlder = true;
      var beforeHeight = view.scrollHeight;
      var beforeTop = view.scrollTop;
      paint();
      request("/api/logs/tail?lines=" + PAGE_SIZE +
          "&source=" + encodeURIComponent(state.source) +
          "&before=" + encodeURIComponent(String(state.nextBefore)))
        .then(function (payload) {
          if (generation !== state.generation) {
            return;
          }
          var incoming = Array.isArray(payload.lines) ? payload.lines : [];
          state.entries = incoming.concat(state.entries);
          state.nextBefore = Number(payload.next_before) || 0;
          state.hasMore = Boolean(payload.has_more) && state.nextBefore > 0;
          state.loadingOlder = false;
          paint();
          view.scrollTop = view.scrollHeight - beforeHeight + beforeTop;
        })
        .catch(function (error) {
          if (generation !== state.generation || error.name === "AbortError") {
            return;
          }
          state.loadingOlder = false;
          paint();
        });
    }

    // install-time wiring ---------------------------------------------------
    if (levelSelect) {
      levelSelect.addEventListener("change", paint);
    }
    if (searchInput) {
      searchInput.addEventListener("input", paint);
    }
    if (refreshButton) {
      refreshButton.addEventListener("click", loadLatest);
    }
    if (followBox) {
      followBox.addEventListener("change", function () {
        if (followBox.checked) {
          view.scrollTop = view.scrollHeight;
        }
      });
    }
    root.addEventListener("click", function (event) {
      var tab = event.target && event.target.closest
        ? event.target.closest("[data-log-tab]")
        : null;
      if (!tab || !root.contains(tab)) {
        return;
      }
      event.preventDefault();
      var source = tab.getAttribute("data-log-tab");
      if (source === state.source) {
        return;
      }
      selectTab(source);
      loadLatest();
    });
    view.addEventListener("scroll", function () {
      if (state.loadingOlder || !state.hasMore) {
        return;
      }
      if (view.scrollHeight <= view.clientHeight + 8) {
        return;
      }
      if (view.scrollTop <= 32) {
        loadOlder();
      }
    }, { passive: true });

    selectTab(state.source);
    if (!lazy) {
      loadLatest();
    }
    return {
      load: loadLatest,
      clear: clear,
      openSource: function (source) {
        if (source && hasTab(source)) {
          selectTab(source);
        }
        loadLatest();
      }
    };
  }

  // Every root is independent. The sheet is lazy: it loads only when opened.
  Array.prototype.forEach.call(document.querySelectorAll("[data-logger]"), function (root) {
    var viewer = install(root, root.hasAttribute("data-log-sheet"));
    if (viewer) {
      root._logViewer = viewer;
    }
  });

  // ---- bottom sheet -------------------------------------------------------
  var sheet = document.querySelector("[data-log-sheet]");
  var fab = document.querySelector("[data-log-open]");
  if (!sheet) {
    return;
  }
  var viewer = sheet._logViewer;

  function openSheet(source) {
    var wasOpen = sheet.classList.contains("open");
    sheet.classList.add("open");
    sheet.setAttribute("aria-hidden", "false");
    if (fab) {
      fab.classList.add("hidden");
    }
    if (!viewer) {
      return;
    }
    if (source) {
      viewer.openSource(source);
    } else if (!wasOpen) {
      viewer.load();
    }
  }

  function closeSheet() {
    if (!sheet.classList.contains("open")) {
      return;
    }
    sheet.classList.remove("open");
    sheet.setAttribute("aria-hidden", "true");
    if (fab) {
      fab.classList.remove("hidden");
    }
    if (viewer) {
      viewer.clear();
    }
  }

  // Delegated so the fab keeps working even if another script replaces markup
  // or a reload happens while the handler is attached.
  document.addEventListener("click", function (event) {
    var target = event.target;
    if (!target || !target.closest) {
      return;
    }
    var closer = target.closest("[data-log-close]");
    if (closer) {
      event.preventDefault();
      closeSheet();
      return;
    }
    var sourceLink = target.closest("[data-log-open-source]");
    if (sourceLink) {
      event.preventDefault();
      openSheet(sourceLink.getAttribute("data-log-open-source"));
      return;
    }
    var opener = target.closest("[data-log-open]");
    if (opener) {
      event.preventDefault();
      openSheet();
    }
  });

  document.addEventListener("keydown", function (event) {
    if (event.key === "Escape" && sheet.classList.contains("open")) {
      closeSheet();
    }
  });

  // A card link may point at /logs?source=... when JavaScript is unavailable.
  // With JavaScript the sheet opens directly on that tab, which is the main
  // interaction asked for by the panel design.
  window.relaybotOpenLog = openSheet;
})();
