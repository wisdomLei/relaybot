// Read-only data viewer: schema browsing, fuzzy autocomplete and SQL results.
(function () {
  "use strict";

  var textarea = document.querySelector("[data-sql]");
  var suggestBox = document.querySelector("[data-suggest]");
  var runButton = document.querySelector("[data-sql-run]");
  var meta = document.querySelector("[data-result-meta]");
  var wrap = document.querySelector("[data-result-wrap]");
  var table = document.querySelector("[data-result-table]");
  var empty = document.querySelector("[data-result-empty]");
  var csrf = document.querySelector("[data-csrf]");
  if (!textarea || !runButton) {
    return;
  }

  function toast(message, isError) {
    if (window.relaybotToast) {
      window.relaybotToast(message, isError);
    }
  }

  // ------------------------------------------------------------- schema index

  var suggestions = [];
  var seen = {};
  document.querySelectorAll(".schema-table").forEach(function (entry) {
    var tableName = entry.getAttribute("data-table") || "";
    if (tableName && !seen["t:" + tableName]) {
      seen["t:" + tableName] = true;
      suggestions.push({ text: tableName, type: "table" });
    }
    entry.querySelectorAll(".schema-col").forEach(function (column) {
      var name = column.getAttribute("data-column") || "";
      var key = "c:" + name;
      if (name && !seen[key]) {
        seen[key] = true;
        suggestions.push({ text: name, type: "column" });
      }
    });
  });

  var filtered = [];
  var active = -1;

  function currentWord() {
    var start = textarea.selectionStart || 0;
    var before = textarea.value.slice(0, start);
    var match = before.match(/[A-Za-z0-9_.]*$/);
    var word = match ? match[0] : "";
    return { word: word, start: start - word.length };
  }

  function paintSuggest() {
    var current = currentWord();
    var query = current.word.toLowerCase();
    if (!query) {
      hideSuggest();
      return;
    }
    filtered = suggestions.filter(function (item) {
      return item.text.toLowerCase().indexOf(query) >= 0;
    }).sort(function (a, b) {
      var ap = a.text.toLowerCase().indexOf(query) === 0 ? 0 : 1;
      var bp = b.text.toLowerCase().indexOf(query) === 0 ? 0 : 1;
      return ap - bp || a.text.length - b.text.length;
    }).slice(0, 14);

    while (suggestBox.firstChild) {
      suggestBox.removeChild(suggestBox.firstChild);
    }
    if (!filtered.length) {
      hideSuggest();
      return;
    }
    filtered.forEach(function (item, index) {
      var row = document.createElement("div");
      row.className = "suggest-item";
      row.setAttribute("data-index", String(index));
      var label = document.createElement("span");
      label.textContent = item.text;
      var kind = document.createElement("span");
      kind.className = "stype";
      kind.textContent = item.type === "table" ? "表" : "字段";
      row.appendChild(label);
      row.appendChild(kind);
      row.addEventListener("mousedown", function (event) {
        event.preventDefault();
        insert(item.text);
      });
      suggestBox.appendChild(row);
    });
    active = 0;
    highlightSuggest();
    suggestBox.hidden = false;
  }

  function highlightSuggest() {
    var rows = suggestBox.querySelectorAll(".suggest-item");
    for (var index = 0; index < rows.length; index++) {
      rows[index].classList.toggle("active", index === active);
    }
  }

  function hideSuggest() {
    suggestBox.hidden = true;
    suggestBox.textContent = "";
    active = -1;
  }

  function insert(text) {
    var current = currentWord();
    var start = current.start;
    var end = textarea.selectionStart || 0;
    var value = textarea.value;
    textarea.value = value.slice(0, start) + text + value.slice(end);
    var caret = start + text.length;
    textarea.focus();
    textarea.setSelectionRange(caret, caret);
    hideSuggest();
  }

  textarea.addEventListener("input", paintSuggest);
  textarea.addEventListener("focus", paintSuggest);
  textarea.addEventListener("blur", function () {
    window.setTimeout(hideSuggest, 120);
  });
  textarea.addEventListener("keydown", function (event) {
    if (event.key === "ArrowDown" && !suggestBox.hidden) {
      active = Math.min(active + 1, filtered.length - 1);
      highlightSuggest();
      event.preventDefault();
    } else if (event.key === "ArrowUp" && !suggestBox.hidden) {
      active = Math.max(active - 1, 0);
      highlightSuggest();
      event.preventDefault();
    } else if (event.key === "Enter" && !suggestBox.hidden && active >= 0 && filtered[active]) {
      insert(filtered[active].text);
      event.preventDefault();
    } else if (event.key === "Escape") {
      hideSuggest();
    } else if (event.key === "Enter" && (event.ctrlKey || event.metaKey)) {
      run();
      event.preventDefault();
    }
  });

  // ------------------------------------------------ schema click & filtering

  document.querySelectorAll(".schema-table .tname").forEach(function (name) {
    name.addEventListener("click", function (event) {
      event.preventDefault();
      event.stopPropagation();
      insert(name.textContent.trim());
    });
  });
  document.querySelectorAll(".schema-col").forEach(function (column) {
    column.addEventListener("click", function () {
      insert(column.getAttribute("data-column") || "");
    });
  });

  var filter = document.querySelector("[data-schema-filter]");
  if (filter) {
    filter.addEventListener("input", function () {
      var query = filter.value.trim().toLowerCase();
      document.querySelectorAll(".schema-table").forEach(function (entry) {
        var text = entry.textContent.toLowerCase();
        entry.style.display = !query || text.indexOf(query) >= 0 ? "" : "none";
      });
    });
  }

  // ------------------------------------------------------------------ query

  function cell(text, isNull) {
    var td = document.createElement("td");
    if (isNull) {
      var span = document.createElement("span");
      span.className = "null";
      span.textContent = "NULL";
      td.appendChild(span);
    } else {
      td.textContent = text;
    }
    return td;
  }

  function render(payload) {
    if (!payload.ok) {
      toast(payload.error || "查询失败", true);
      meta.textContent = payload.error || "查询失败";
      return;
    }
    var rows = payload.rows || [];
    var columns = payload.columns || [];
    meta.textContent = rows.length + " 行 · " + (payload.elapsed_ms || 0) + " ms" +
      (payload.truncated ? " · 结果已截断至 500 行" : "");
    if (!columns.length) {
      wrap.style.display = "none";
      empty.style.display = "";
      empty.textContent = "语句已执行，没有返回结果集。";
      return;
    }
    table.textContent = "";
    var head = document.createElement("thead");
    var headRow = document.createElement("tr");
    columns.forEach(function (column) {
      var th = document.createElement("th");
      th.textContent = column;
      headRow.appendChild(th);
    });
    head.appendChild(headRow);
    table.appendChild(head);
    var body = document.createElement("tbody");
    rows.forEach(function (row) {
      var tr = document.createElement("tr");
      row.forEach(function (value) {
        tr.appendChild(cell(value, value === "NULL"));
      });
      body.appendChild(tr);
    });
    if (!rows.length) {
      var tr = document.createElement("tr");
      var td = document.createElement("td");
      td.colSpan = columns.length;
      td.className = "empty";
      td.textContent = "查询成功，但没有匹配的行。";
      tr.appendChild(td);
      body.appendChild(tr);
    }
    table.appendChild(body);
    wrap.style.display = "";
    empty.style.display = "none";
  }

  function run() {
    var sql = textarea.value.trim();
    if (!sql) {
      toast("请输入 SQL", true);
      return;
    }
    hideSuggest();
    meta.textContent = "执行中…";
    var body = new URLSearchParams();
    body.set("sql", sql);
    if (csrf) {
      body.set("csrf", csrf.value);
    }
    fetch("/data/query", {
      method: "POST",
      body: body,
      credentials: "same-origin",
      headers: { "Accept": "application/json", "X-Requested-With": "fetch" }
    }).then(function (response) {
      return response.json();
    }).then(render).catch(function () {
      toast("查询失败，请重试", true);
      meta.textContent = "查询失败";
    });
  }

  runButton.addEventListener("click", run);

  // Preset buttons fill the editor and run it, so a shortcut is one click.
  document.querySelectorAll("[data-sql-preset]").forEach(function (button) {
    button.addEventListener("click", function () {
      var sql = button.getAttribute("data-sql-preset") || "";
      if (!sql) {
        return;
      }
      textarea.value = sql;
      run();
    });
  });

  textarea.focus();
})();
