// Unified log viewer. One window shows the host log and every installed
// adapter/plugin runner log; GET /api/logs/tail takes a `source` parameter
// ("host", "adapter:<id>", "plugin:<id>") and returns the same line shape for
// all of them, so the filters and the renderer are shared.
//
// Two instances live on a page: the full-page view on /logs (with a source
// picker) and the quick drawer the layout offers on every page (host log).
// Each is initialised independently from its own [data-logger] root; a global
// querySelector would make the page view steal the drawer's controls.
(function () {
  "use strict";

  function install(root, lazy) {
    var view = root.querySelector("[data-log-view]");
    if (!view) {
      return null;
    }
    var sourceSelect = root.querySelector("[data-log-source]");
    var levelSelect = root.querySelector("[data-log-level]");
    var searchInput = root.querySelector("[data-log-search]");
    var refreshButton = root.querySelector("[data-log-refresh]");
    var moreButton = root.querySelector("[data-log-more]");
    var countLabel = root.querySelector("[data-log-count]");
    var followBox = root.querySelector("[data-log-follow]");

    var lines = [];
    var nextBefore = 0;
    var hasMore = false;
    var loading = false;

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

    function matches(entry) {
      var level = levelSelect ? levelSelect.value : "";
      if (level && String(entry.level).toUpperCase() !== level) {
        return false;
      }
      var keyword = searchInput ? searchInput.value.trim().toLowerCase() : "";
      if (!keyword) {
        return true;
      }
      if (String(entry.message || "").toLowerCase().indexOf(keyword) >= 0) {
        return true;
      }
      if (String(entry.component || "").toLowerCase().indexOf(keyword) >= 0) {
        return true;
      }
      if (sourceOf(entry).toLowerCase().indexOf(keyword) >= 0) {
        return true;
      }
      var fields = entry.fields || {};
      var keys = Object.keys(fields);
      for (var index = 0; index < keys.length; index++) {
        if (keys[index].toLowerCase().indexOf(keyword) >= 0 ||
            String(fields[keys[index]]).toLowerCase().indexOf(keyword) >= 0) {
          return true;
        }
      }
      return false;
    }

    function buildLine(entry) {
      var row = document.createElement("div");
      row.className = "log-line";

      var time = document.createElement("span");
      time.className = "lt";
      time.textContent = shortTime(entry.time);
      row.appendChild(time);

      var level = document.createElement("span");
      var levelName = String(entry.level || "").toUpperCase();
      level.className = "lv " + levelName;
      level.textContent = levelName;
      row.appendChild(level);

      var source = document.createElement("span");
      source.className = "src source-" + sourceOf(entry).split(":")[0];
      source.textContent = sourceOf(entry).replace(/^host$/, "宿主");
      row.appendChild(source);

      var component = document.createElement("span");
      component.className = "comp";
      component.textContent = entry.component || "";
      row.appendChild(component);

      var message = document.createElement("span");
      message.className = "msg";
      message.textContent = entry.message || "";
      var fields = entry.fields || {};
      Object.keys(fields).sort().forEach(function (key) {
        var attribute = document.createElement("span");
        attribute.className = "attrs";
        attribute.textContent = key + "=" + fields[key];
        message.appendChild(attribute);
      });
      row.appendChild(message);
      return row;
    }

    function render() {
      var visible = lines.filter(matches);
      view.textContent = "";
      if (!visible.length) {
        var empty = document.createElement("div");
        empty.className = "log-empty";
        empty.textContent = lines.length ? "没有匹配当前筛选条件的行。" : "还没有日志。";
        view.appendChild(empty);
      } else {
        visible.forEach(function (entry) {
          view.appendChild(buildLine(entry));
        });
      }
      if (countLabel) {
        countLabel.textContent = visible.length + " / " + lines.length + " 行";
      }
      if (moreButton) {
        moreButton.hidden = !hasMore;
        moreButton.classList.remove("loading");
      }
    }

    function currentSource() {
      return sourceSelect ? sourceSelect.value || "host" : "host";
    }

    function fetchPage(before, append) {
      if (loading) {
        return;
      }
      loading = true;
      if (moreButton) {
        moreButton.classList.add("loading");
      }
      var url = "/api/logs/tail?lines=200&source=" + encodeURIComponent(currentSource());
      if (before > 0) {
        url += "&before=" + before;
      }
      fetch(url, {
        credentials: "same-origin",
        headers: { "Accept": "application/json" }
      }).then(function (response) {
        return response.json();
      }).then(function (payload) {
        var fetched = payload.lines || [];
        if (append) {
          lines = fetched.concat(lines);
        } else {
          lines = fetched;
        }
        nextBefore = payload.next_before || 0;
        hasMore = Boolean(payload.has_more) && nextBefore > 0;
        render();
        if (!append && followBox && followBox.checked) {
          view.scrollTop = view.scrollHeight;
        }
      }).catch(function () {
        // A failed read leaves the already-loaded lines in place.
      }).then(function () {
        loading = false;
      });
    }

    if (levelSelect) {
      levelSelect.addEventListener("change", render);
    }
    if (searchInput) {
      searchInput.addEventListener("input", render);
    }
    if (sourceSelect) {
      sourceSelect.addEventListener("change", function () {
        lines = [];
        nextBefore = 0;
        hasMore = false;
        fetchPage(0, false);
      });
    }
    if (refreshButton) {
      refreshButton.addEventListener("click", function () {
        fetchPage(0, false);
      });
    }
    if (moreButton) {
      moreButton.addEventListener("click", function () {
        if (hasMore && nextBefore > 0) {
          fetchPage(nextBefore, true);
        }
      });
    }
    if (followBox) {
      followBox.addEventListener("change", function () {
        if (followBox.checked) {
          view.scrollTop = view.scrollHeight;
        }
      });
    }

    if (!lazy) {
      fetchPage(0, false);
    }
    return { load: function () { fetchPage(0, false); } };
  }

  Array.prototype.forEach.call(document.querySelectorAll("[data-logger]"), function (root) {
    var isDrawer = root.hasAttribute("data-log-sheet");
    var viewer = install(root, isDrawer);
    if (isDrawer && viewer) {
      root._logViewer = viewer;
    }
  });

  // ---- quick drawer -------------------------------------------------------
  var sheet = document.querySelector("[data-log-sheet]");
  if (!sheet) {
    return;
  }
  var opener = document.querySelector("[data-log-open]");
  var closer = sheet.querySelector("[data-log-close]");

  function openDrawer() {
    sheet.classList.add("open");
    sheet.setAttribute("aria-hidden", "false");
    if (opener) {
      opener.hidden = true;
    }
    if (sheet._logViewer) {
      sheet._logViewer.load();
    }
  }

  function closeDrawer() {
    sheet.classList.remove("open");
    sheet.setAttribute("aria-hidden", "true");
    if (opener) {
      opener.hidden = false;
    }
  }

  if (opener) {
    opener.addEventListener("click", openDrawer);
  }
  if (closer) {
    closer.addEventListener("click", closeDrawer);
  }
  document.addEventListener("keydown", function (event) {
    if (event.key === "Escape" && sheet.classList.contains("open")) {
      closeDrawer();
    }
  });
})();
