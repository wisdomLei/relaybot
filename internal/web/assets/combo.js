// Searchable picker for <select data-combo>. The panel's message filters list
// up to 500 conversations and senders as plain options, which is unusable
// without typing. This replaces each marked select with a text input plus a
// filtered menu while keeping the select as the data source.
//
// The server accepts either a raw ID or a display name for these filters
// (store.messageWhere matches the ID exactly or the title with LIKE), so with
// data-free="true" whatever is typed is submitted as-is when it matches no
// option. Without data-free only a real option value is submitted.
//
// Values are rendered with textContent; option labels come from the host but
// are still treated as text, never as markup.
(function () {
  "use strict";

  var MAX_RENDERED = 200;

  function setup(select) {
    if (select.getAttribute("data-combo-ready") === "1") {
      return;
    }
    select.setAttribute("data-combo-ready", "1");

    var free = select.getAttribute("data-free") === "true";
    var placeholder = select.getAttribute("data-placeholder") || "请选择或输入";

    var options = [];
    Array.prototype.forEach.call(select.options, function (option) {
      if (!option.value) {
        return;
      }
      options.push({
        value: option.value,
        label: option.text,
        search: (option.getAttribute("data-search") || option.text).toLowerCase(),
        selected: option.selected
      });
    });

    var wrap = document.createElement("div");
    wrap.className = "combo";
    select.parentNode.insertBefore(wrap, select);
    wrap.appendChild(select);

    var input = document.createElement("input");
    input.type = "text";
    input.className = "combo-input";
    input.autocomplete = "off";
    input.placeholder = placeholder;
    input.setAttribute("role", "combobox");
    input.setAttribute("aria-autocomplete", "list");
    input.setAttribute("aria-expanded", "false");
    wrap.appendChild(input);

    var menu = document.createElement("div");
    menu.className = "combo-menu";
    menu.setAttribute("role", "listbox");
    menu.hidden = true;
    wrap.appendChild(menu);

    // The select stops submitting and a hidden field carries the resolved
    // value, so a typed name or ID travels exactly like a picked option.
    var hidden = document.createElement("input");
    hidden.type = "hidden";
    hidden.name = select.name;
    select.removeAttribute("name");
    select.setAttribute("aria-hidden", "true");
    wrap.appendChild(hidden);

    var current = null;
    options.forEach(function (option) {
      if (option.selected) {
        current = option;
      }
    });
    hidden.value = current ? current.value : "";
    input.value = current ? current.label : "";

    // A free-text filter has no matching option, so the server's active value
    // arrives in data-value. Show it and keep it submitted on the next query.
    var raw = select.getAttribute("data-value") || "";
    if (!current && raw && free) {
      hidden.value = raw;
      input.value = raw;
    }

    var active = -1;
    var filtered = [];

    function close() {
      menu.hidden = true;
      input.setAttribute("aria-expanded", "false");
      active = -1;
    }

    function choose(option) {
      current = option;
      hidden.value = option.value;
      input.value = option.label;
      close();
    }

    function render() {
      var text = input.value.trim().toLowerCase();
      // Focusing a filled picker shows the full list instead of filtering it
      // down to the label that happens to be there.
      var query = options.some(function (option) {
        return option.label.toLowerCase() === text;
      }) ? "" : text;
      filtered = options.filter(function (option) {
        return !query || option.search.indexOf(query) !== -1;
      });

      menu.textContent = "";
      active = -1;
      var shown = filtered.slice(0, MAX_RENDERED);
      shown.forEach(function (option, index) {
        var node = document.createElement("div");
        node.className = "combo-option";
        node.textContent = option.label;
        node.setAttribute("role", "option");
        if (option.selected) {
          node.setAttribute("aria-selected", "true");
        }
        node.addEventListener("mousedown", function (event) {
          // Keep the input focused so blur does not close before the pick.
          event.preventDefault();
          choose(option);
        });
        node.addEventListener("mousemove", function () {
          Array.prototype.forEach.call(menu.children, function (child) {
            child.classList.remove("active");
          });
          node.classList.add("active");
          active = index;
        });
        menu.appendChild(node);
      });

      if (!shown.length) {
        var empty = document.createElement("div");
        empty.className = "combo-empty";
        empty.textContent = free ? "没有匹配项；提交时按输入内容筛选" : "没有匹配项";
        menu.appendChild(empty);
      } else if (filtered.length > shown.length) {
        var more = document.createElement("div");
        more.className = "combo-empty";
        more.textContent = "还有 " + (filtered.length - shown.length) + " 项，继续输入以缩小范围";
        menu.appendChild(more);
      }
      menu.hidden = false;
      input.setAttribute("aria-expanded", "true");
    }

    function move(delta) {
      var nodes = menu.querySelectorAll(".combo-option");
      if (!nodes.length) {
        return;
      }
      active = (active + delta + nodes.length) % nodes.length;
      Array.prototype.forEach.call(nodes, function (node, index) {
        node.classList.toggle("active", index === active);
      });
      nodes[active].scrollIntoView({ block: "nearest" });
    }

    input.addEventListener("focus", render);
    input.addEventListener("input", render);
    input.addEventListener("keydown", function (event) {
      if (event.key === "ArrowDown") {
        event.preventDefault();
        if (menu.hidden) {
          render();
        } else {
          move(1);
        }
        return;
      }
      if (event.key === "ArrowUp") {
        event.preventDefault();
        if (menu.hidden) {
          render();
        } else {
          move(-1);
        }
        return;
      }
      if (event.key === "Enter") {
        if (!menu.hidden && active >= 0 && filtered[active]) {
          event.preventDefault();
          choose(filtered[active]);
          return;
        }
        close();
        return;
      }
      if (event.key === "Escape") {
        close();
      }
    });
    input.addEventListener("blur", function () {
      window.setTimeout(close, 120);
    });
    document.addEventListener("click", function (event) {
      if (!wrap.contains(event.target)) {
        close();
      }
    });

    // Resolve what was typed into the value that is submitted: an exact option
    // value or label wins; otherwise free text passes through when allowed.
    function resolve() {
      var text = input.value.trim();
      if (!text) {
        hidden.value = "";
        return;
      }
      for (var index = 0; index < options.length; index++) {
        if (options[index].value === text || options[index].label === text) {
          hidden.value = options[index].value;
          return;
        }
      }
      hidden.value = free ? text : "";
    }

    if (select.form) {
      select.form.addEventListener("submit", resolve);
    } else {
      input.addEventListener("change", resolve);
    }
  }

  Array.prototype.forEach.call(document.querySelectorAll("select[data-combo]"), setup);
})();
