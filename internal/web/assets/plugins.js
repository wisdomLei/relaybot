// Plugin page behaviour: confirmation for every destructive or scope-widening
// form, the plugin id re-entry for a destructive uninstall, the read-only
// runner log viewer and the array/object settings editor. The panel's CSP
// forbids inline scripts and inline event handlers, so everything is wired here
// by data attribute.
//
// Nothing here reads plugin-supplied values as code: the log text is written
// with textContent, the id typed into the confirm box is only compared with the
// id the server rendered, and settings values are only ever assigned to
// input.value / textContent.
(function () {
  "use strict";

  var LOG_POLL_MS = 5000;

  function pluginName(form) {
    return form.getAttribute("data-plugin-name") || form.getAttribute("data-uninstall-form") || "";
  }

  function selected(form, name) {
    var input = form.querySelector("input[name='" + name + "']:checked");
    return input ? input.value : "";
  }

  // ---- scope forms ---------------------------------------------------------
  //
  // Each scope box posts scope=scoped|all from its radio group; the separate
  // deny form posts a fixed scope=scoped and has no radio, so a denial never
  // needs script to be safe.
  function scopeSubmit(form) {
    if (selected(form, "scope") !== "all") {
      return true;
    }
    // The two boxes post to different endpoints; the wording has to say which
    // one is being widened.
    var send = form.getAttribute("data-scope-kind") === "send" ||
      /\/access\/send-scope$/.test(form.getAttribute("action") || "");
    return window.confirm(
      "确认把这个插件的" + (send ? "消息发送权限" : "数据读取权限") + "设为“全部渠道”？\n\n" +
      (send
        ? "批准后它可以向所有适配器、所有私聊、所有群聊发送消息和撤回自己发出的消息，不再受会话名单限制。\n"
        : "批准后它可以读取所有适配器、所有私聊、所有群聊的历史消息和媒体，不再受会话名单限制。\n") +
      "宿主会记录每一次跨范围调用。"
    );
  }

  // ---- uninstall forms -----------------------------------------------------
  function syncUninstall(form) {
    var box = form.querySelector("[data-uninstall-confirm]");
    var input = form.querySelector("[data-uninstall-input]");
    var wipe = selected(form, "data") === "delete";
    if (box) {
      box.hidden = !wipe;
    }
    if (input) {
      // The value only travels with the form when the administrator meant it.
      input.disabled = !wipe;
      if (!wipe) {
        input.value = "";
      }
    }
  }

  function uninstallSubmit(form) {
    var disposition = selected(form, "data");
    var input = form.querySelector("[data-uninstall-input]");
    var typed = input ? input.value.trim() : "";
    var id = form.getAttribute("data-uninstall-form") || "";
    var name = pluginName(form);
    var label = name && name !== id ? name + "（" + id + "）" : id;
    if (disposition === "delete" && typed !== id) {
      window.alert("选择了“清除”：请先在输入框里完整输入插件 ID " + id + " 再提交。");
      if (input) {
        input.focus();
      }
      return false;
    }
    var outcome = {
      keep: "保留：数据目录留在原处",
      archive: "归档：数据目录移到宿主的归档区",
      "delete": "清除：数据目录会被永久删除"
    }[disposition] || disposition;
    return window.confirm(
      "确认卸载插件 " + label + "？\n\n" +
      "宿主会删除它的授权、数据权限、会话名单、设置和安装记录。\n" +
      "插件数据目录：" + outcome + "。\n" +
      "消息、会话和审计历史不受影响。"
    );
  }

  // ---- runner log viewer ---------------------------------------------------
  function logPanel(id) {
    return document.querySelector("[data-plugin-log='" + id + "']");
  }

  function loadLog(id) {
    var panel = logPanel(id);
    if (!panel || panel.hidden) {
      return;
    }
    var view = panel.querySelector("[data-plugin-log-view]");
    var status = panel.querySelector("[data-plugin-log-status]");
    var tail = panel.querySelector("[data-plugin-log-tail]");
    var lines = tail ? Number(tail.value) || 200 : 200;
    fetch("/plugins/" + encodeURIComponent(id) + "/logs?tail=" + lines, {
      credentials: "same-origin",
      headers: { Accept: "text/plain" }
    }).then(function (response) {
      if (!response.ok) {
        return response.text().then(function (text) {
          throw new Error(text.trim() || ("HTTP " + response.status));
        });
      }
      return response.text();
    }).then(function (text) {
      // The runner log is plain text from a plugin process: it is only ever
      // placed as a text node, never parsed as markup.
      view.textContent = text.trim() ? text : "（暂无日志）";
      if (status) {
        status.textContent = "已更新";
      }
      if (panel.querySelector("[data-plugin-log-follow]").checked) {
        view.scrollTop = view.scrollHeight;
      }
    }).catch(function (error) {
      if (status) {
        status.textContent = "读取失败：" + (error && error.message ? error.message : "未知错误");
      }
    });
  }

  function toggleLog(id, button) {
    var panel = logPanel(id);
    if (!panel) {
      return;
    }
    panel.hidden = !panel.hidden;
    button.setAttribute("aria-expanded", panel.hidden ? "false" : "true");
    if (!panel.hidden) {
      loadLog(id);
    }
  }

  // ---- wiring --------------------------------------------------------------
  document.addEventListener("submit", function (event) {
    var form = event.target;
    if (!(form instanceof HTMLFormElement)) {
      return;
    }
    if (form.classList.contains("scope-form")) {
      if (!scopeSubmit(form)) {
        event.preventDefault();
      }
      return;
    }
    if (form.hasAttribute("data-uninstall-form")) {
      if (!uninstallSubmit(form)) {
        event.preventDefault();
      }
      return;
    }
    var message = form.getAttribute("data-confirm");
    if (message && !window.confirm(message)) {
      event.preventDefault();
    }
  });

  document.addEventListener("change", function (event) {
    var form = event.target.closest ? event.target.closest("[data-uninstall-form]") : null;
    if (form) {
      syncUninstall(form);
    }
  });

  document.addEventListener("click", function (event) {
    var toggle = event.target.closest("[data-plugin-log-toggle]");
    if (toggle) {
      toggleLog(toggle.getAttribute("data-plugin-log-toggle"), toggle);
      return;
    }
    var refresh = event.target.closest("[data-plugin-log-refresh]");
    if (refresh) {
      loadLog(refresh.getAttribute("data-plugin-log-refresh"));
    }
  });

  Array.prototype.forEach.call(document.querySelectorAll("[data-uninstall-form]"), syncUninstall);

  window.setInterval(function () {
    if (document.visibilityState !== "visible") {
      return;
    }
    Array.prototype.forEach.call(document.querySelectorAll("[data-plugin-log]"), function (panel) {
      if (!panel.hidden && panel.querySelector("[data-plugin-log-follow]").checked) {
        loadLog(panel.getAttribute("data-plugin-log"));
      }
    });
  }, LOG_POLL_MS);


  // ==== settings: arrays and nested objects ============================
  //
  // The server renders every array/object property as a fieldset carrying its
  // own JSON Schema and current value in <script type="application/json">
  // blocks. Controls are built from that schema and, on submit, the whole
  // settings document is serialised into one hidden `settings` field.
  //
  // Field paths use the host validator's notation (a.b[0].c) so a
  // browser-side error reads like the host's answer.

  "use strict";

  var MAX_DEPTH = 8;
  var MAX_ITEMS = 100;

  // parseJSON reads one JSON string out of a data attribute. The server writes
  // the schema and the stored value as attribute text, so the browser has
  // already decoded entities by the time this runs.
  function parseJSON(text) {
    if (!text || !text.trim()) {
      return null;
    }
    try {
      return JSON.parse(text);
    } catch (error) {
      return null;
    }
  }

  function el(tag, className, text) {
    var node = document.createElement(tag);
    if (className) {
      node.className = className;
    }
    if (text !== undefined && text !== null) {
      node.textContent = text;
    }
    return node;
  }

  function typeOf(schema) {
    if (!schema || typeof schema !== "object") {
      return "";
    }
    var type = schema.type;
    if (Array.isArray(type)) {
      for (var i = 0; i < type.length; i++) {
        if (type[i] !== "null") {
          return type[i];
        }
      }
      return "";
    }
    return typeof type === "string" ? type : "";
  }

  function hasEnum(schema) {
    return Boolean(schema && Array.isArray(schema.enum) && schema.enum.length);
  }

  function properties(schema) {
    var source = schema && schema.properties;
    var result = [];
    if (!source || typeof source !== "object") {
      return result;
    }
    Object.keys(source).forEach(function (name) {
      result.push({ name: name, schema: source[name] });
    });
    return result;
  }

  // editable reports whether controls can represent this schema. Anything else
  // (unknown types, $ref, compositions, a secret nested in a structure) keeps
  // the field in the JSON editor instead of silently dropping part of it.
  function editable(schema, depth) {
    if (!schema || typeof schema !== "object" || depth > MAX_DEPTH) {
      return false;
    }
    if (schema.secret === true || schema.format === "password") {
      return false;
    }
    if (schema.$ref || schema.allOf || schema.anyOf || schema.oneOf || schema.not) {
      return false;
    }
    if (hasEnum(schema)) {
      return true;
    }
    switch (typeOf(schema)) {
      case "string":
      case "number":
      case "integer":
      case "boolean":
        return true;
      case "object":
        return properties(schema).every(function (entry) {
          return editable(entry.schema, depth + 1);
        });
      case "array":
        return editable(schema.items, depth + 1);
      default:
        return false;
    }
  }

  function defaultFor(schema) {
    if (!schema || typeof schema !== "object") {
      return "";
    }
    if (schema.default !== undefined) {
      return schema.default;
    }
    switch (typeOf(schema)) {
      case "object":
        return {};
      case "array":
        return [];
      case "boolean":
        return false;
      default:
        return "";
    }
  }

  // ---- scalar controls ------------------------------------------------------

  function readControl(control) {
    var kind = control.getAttribute("data-kind");
    var raw = control.value;
    switch (kind) {
      case "boolean":
        return control.checked;
      case "number":
      case "integer":
        if (raw.trim() === "") {
          return null;
        }
        var parsed = Number(raw);
        if (!isFinite(parsed)) {
          throw new Error("需要填写数字");
        }
        return parsed;
      case "enum":
        if (raw === "") {
          return null;
        }
        try {
          return JSON.parse(raw);
        } catch (error) {
          return raw;
        }
      default:
        return raw;
    }
  }

  function buildControl(schema, value) {
    var control;
    if (hasEnum(schema)) {
      control = el("select");
      control.setAttribute("data-kind", "enum");
      var blank = el("option", null, "（未设置）");
      blank.value = "";
      control.appendChild(blank);
      (schema.enum || []).forEach(function (option) {
        var text = typeof option === "string" ? option : JSON.stringify(option);
        var node = el("option", null, text);
        node.value = text;
        control.appendChild(node);
      });
      var wanted = value === undefined || value === null ? "" : JSON.stringify(value);
      control.value = wanted;
      if (control.value !== wanted) {
        control.value = "";
      }
      return control;
    }
    var type = typeOf(schema);
    switch (type) {
      case "boolean":
        control = el("input");
        control.type = "checkbox";
        control.setAttribute("data-kind", "boolean");
        control.checked = value === true;
        return control;
      case "number":
      case "integer":
        control = el("input");
        control.type = "number";
        control.setAttribute("data-kind", type);
        control.step = type === "integer" ? "1" : "any";
        if (typeof schema.minimum === "number") {
          control.min = String(schema.minimum);
        }
        if (typeof schema.maximum === "number") {
          control.max = String(schema.maximum);
        }
        control.value = typeof value === "number" ? String(value) : "";
        return control;
      case "string":
        control = el("input");
        control.type = "text";
        control.setAttribute("data-kind", "string");
        if (typeof schema.maxLength === "number" && schema.maxLength > 0) {
          control.maxLength = Math.min(schema.maxLength, 512);
        }
        control.value = typeof value === "string" ? value : "";
        return control;
      default:
        return null;
    }
  }

  // ---- node tree ------------------------------------------------------------
  //
  // Every rendered value is a node { element, read, rebuild? }. read() returns
  // the current JSON value and throws with the field path on failure.

  function scalarNode(schema, value, path) {
    var control = buildControl(schema, value);
    if (!control) {
      throw new Error(path + "：这个类型无法用表单控件编辑");
    }
    var label = el("label", "field");
    label.appendChild(el("span", null, path.split(".").pop()));
    label.appendChild(control);
    if (schema && typeof schema.description === "string" && schema.description) {
      label.appendChild(el("span", "hint", schema.description));
    }
    return {
      element: label,
      read: function () {
        try {
          return readControl(control);
        } catch (error) {
          throw new Error(path + "：" + error.message);
        }
      }
    };
  }

  function objectNode(schema, value, path, depth) {
    if (depth > MAX_DEPTH) {
      throw new Error(path + "：嵌套超过 " + MAX_DEPTH + " 层");
    }
    var box = el("fieldset", "nested-object");
    box.appendChild(el("legend", null, path.split(".").pop() || "对象"));
    var source = value && typeof value === "object" && !Array.isArray(value) ? value : {};
    var children = properties(schema).map(function (entry) {
      var child = scalarOrNested(entry.schema, source[entry.name], path + "." + entry.name, depth + 1);
      box.appendChild(child.element);
      return { name: entry.name, node: child };
    });
    return {
      element: box,
      read: function () {
        var result = {};
        children.forEach(function (child) {
          result[child.name] = child.node.read();
        });
        return result;
      }
    };
  }

  function arrayNode(schema, value, path, depth) {
    if (depth > MAX_DEPTH) {
      throw new Error(path + "：嵌套超过 " + MAX_DEPTH + " 层");
    }
    var box = el("div", "nested-array");
    var list = el("div", "array-rows");
    box.appendChild(list);
    var rows = [];

    function addRow(initial) {
      if (rows.length >= MAX_ITEMS) {
        return;
      }
      var index = rows.length;
      var row = el("div", "array-row");
      var node = scalarOrNested(schema.items, initial, path + "[" + index + "]", depth + 1);
      row.appendChild(node.element);
      var remove = el("button", "sm danger", "删除");
      remove.type = "button";
      remove.setAttribute("data-row-remove", "");
      row.appendChild(remove);
      list.appendChild(row);
      rows.push({ row: row, node: node });
    }

    function rebuild(values) {
      list.textContent = "";
      rows = [];
      values.forEach(addRow);
    }

    (Array.isArray(value) ? value : []).forEach(addRow);

    var add = el("button", "sm", "添加一项");
    add.type = "button";
    add.setAttribute("data-row-add", "");
    box.appendChild(add);
    add.addEventListener("click", function () {
      addRow(defaultFor(schema.items));
    });
    box.addEventListener("click", function (event) {
      var remove = event.target.closest("[data-row-remove]");
      if (!remove) {
        return;
      }
      // Read first, then re-render so the remaining rows get correct paths.
      var values;
      try {
        values = rows.map(function (entry) {
          return entry.node.read();
        });
      } catch (error) {
        return;
      }
      var index = rows.findIndex(function (entry) {
        return entry.row.contains(remove);
      });
      if (index < 0) {
        return;
      }
      values.splice(index, 1);
      rebuild(values);
    });

    return {
      element: box,
      read: function () {
        return rows.map(function (entry) {
          return entry.node.read();
        });
      }
    };
  }

  function scalarOrNested(schema, value, path, depth) {
    var type = typeOf(schema);
    if (type === "array") {
      return arrayNode(schema, value, path, depth);
    }
    if (type === "object") {
      return objectNode(schema, value, path, depth);
    }
    if (!type && properties(schema).length) {
      return objectNode(schema, value, path, depth);
    }
    return scalarNode(schema, value, path);
  }

  // ---- fieldset wiring ------------------------------------------------------

  // The schema and the stored value travel in data- attributes on a child div
  // (html/template escapes a JSON <script> body as a JS expression, which is
  // not JSON.parse-able).
  function fieldSchema(field) {
    return parseJSON(schemaText(field));
  }

  function schemaText(field) {
    var holder = field.querySelector("[data-complex-schema]");
    return holder ? holder.getAttribute("data-complex-schema") : null;
  }

  function valueText(field) {
    var holder = field.querySelector("[data-complex-value]");
    return holder ? holder.getAttribute("data-complex-value") : null;
  }

  function setError(field, message) {
    var node = field.querySelector("[data-complex-error]");
    if (!node) {
      return;
    }
    node.textContent = message || "";
    node.hidden = !message;
  }

  function setMode(field, mode) {
    var raw = mode === "raw";
    field.setAttribute("data-mode", mode);
    field.querySelector("[data-complex-rows]").hidden = raw;
    field.querySelector("[data-complex-raw]").hidden = !raw;
    var toggle = field.querySelector("[data-complex-toggle]");
    toggle.setAttribute("aria-pressed", raw ? "true" : "false");
    toggle.textContent = raw ? "表单编辑" : "JSON 编辑";
  }

  function build(field, schema, value) {
    var rows = field.querySelector("[data-complex-rows]");
    rows.textContent = "";
    rows._node = null;
    if (!schema) {
      throw new Error("缺少这个字段的 schema");
    }
    if (!editable(schema, 1)) {
      throw new Error("这个字段的结构无法用表单控件编辑，请使用 JSON 编辑");
    }
    // An object without declared properties would render an empty fieldset
    // with no way to add a key, so it goes straight to the JSON editor.
    if (typeOf(schema) === "object" && properties(schema).length === 0) {
      throw new Error("这个对象没有声明字段，只能用 JSON 编辑");
    }
    var name = field.getAttribute("data-complex-name") || "";
    rows._node = scalarOrNested(schema, value, name, 1);
    rows.appendChild(rows._node.element);
  }

  function currentValue(field) {
    var rows = field.querySelector("[data-complex-rows]");
    if (field.getAttribute("data-mode") === "raw") {
      try {
        return JSON.parse(field.querySelector("[data-complex-textarea]").value);
      } catch (error) {
        throw new Error("JSON 解析失败：" + error.message);
      }
    }
    if (!rows._node) {
      throw new Error("表单尚未生成");
    }
    return rows._node.read();
  }

  function toRaw(field) {
    var value;
    try {
      value = currentValue(field);
    } catch (error) {
      setError(field, error.message);
      return;
    }
    field.querySelector("[data-complex-textarea]").value = JSON.stringify(value, null, 2);
    setError(field, "");
    setMode(field, "raw");
  }

  function toForm(field) {
    var value;
    try {
      value = currentValue(field);
    } catch (error) {
      setError(field, error.message);
      return;
    }
    var kind = field.getAttribute("data-complex-kind");
    if (kind === "array" && !Array.isArray(value)) {
      setError(field, "这个字段需要 JSON 数组");
      return;
    }
    if (kind === "object" && (value === null || typeof value !== "object" || Array.isArray(value))) {
      setError(field, "这个字段需要 JSON 对象");
      return;
    }
    try {
      build(field, fieldSchema(field), value);
    } catch (error) {
      setError(field, error.message);
      return;
    }
    setError(field, "");
    setMode(field, "form");
  }

  function initField(field) {
    var value = parseJSON(valueText(field));
    try {
      build(field, fieldSchema(field), value);
      setMode(field, "form");
      setError(field, "");
    } catch (error) {
      // Fall back to the raw editor rather than hiding the stored value.
      field.querySelector("[data-complex-textarea]").value = JSON.stringify(value, null, 2);
      setMode(field, "raw");
      setError(field, error.message + "（已切换到 JSON 编辑）");
    }
    field.querySelector("[data-complex-toggle]").addEventListener("click", function () {
      if (field.getAttribute("data-mode") === "raw") {
        toForm(field);
      } else {
        toRaw(field);
      }
    });
  }

  function documentFor(form) {
    var fields = form.querySelectorAll("[data-complex]");
    var result = {};
    var ok = true;
    Array.prototype.forEach.call(fields, function (field) {
      if (!ok) {
        return;
      }
      var name = field.getAttribute("data-complex-name");
      try {
        result[name] = currentValue(field);
        setError(field, "");
      } catch (error) {
        setError(field, name + "：" + error.message);
        ok = false;
      }
    });
    return ok ? result : null;
  }

  // flatValues reads the scalar controls into the same document. The host
  // replaces the whole stored document when `settings` is posted, so leaving
  // the scalar fields out would silently drop them.
  function flatValues(form, result) {
    var ok = true;
    Array.prototype.forEach.call(
      form.querySelectorAll("[name^='field.']"),
      function (control) {
        if (!ok || control.disabled) {
          return;
        }
        var name = control.getAttribute("name").slice("field.".length);
        var kind = control.getAttribute("data-field-kind") || "text";
        var value;
        if (kind === "secret") {
          // An empty secret input means "keep what is stored"; the host
          // resolves that from the stored document.
          if (control.value === "") {
            return;
          }
          value = control.value;
        } else if (kind === "boolean") {
          value = control.checked;
        } else if (kind === "enum") {
          // "" is not one of the declared options, so an unset enum is left out
          // of the document and the host keeps what is stored.
          if (control.value === "") {
            return;
          }
          value = control.value;
        } else if (kind === "number" || kind === "integer") {
          // null would fail a number type, so an empty number is left out too.
          if (control.value.trim() === "") {
            return;
          }
          value = Number(control.value);
          if (!isFinite(value)) {
            setFlatError(form, name + "：需要填写数字");
            ok = false;
            return;
          }
        } else {
          // An emptied text field is left out, which removes it from the stored
          // document; this matches what the flat form path does with an empty
          // text input, so the two submission paths behave the same.
          if (control.value === "") {
            return;
          }
          value = control.value;
        }
        result[name] = value;
      }
    );
    return ok;
  }

  function setFlatError(form, message) {
    var node = form.querySelector("[data-settings-error]");
    if (node) {
      node.textContent = message;
      node.hidden = !message;
    }
  }

  Array.prototype.forEach.call(document.querySelectorAll("[data-complex]"), initField);

  Array.prototype.forEach.call(document.querySelectorAll("[data-settings-form]"), function (form) {
    var hidden = form.querySelector("[data-settings-json]");
    if (!hidden) {
      return;
    }
    form.addEventListener("submit", function (event) {
      var document_ = documentFor(form);
      if (document_ === null || !flatValues(form, document_)) {
        // Refuse to post a partial document: the host would validate a
        // half-built object and report a confusing error.
        event.preventDefault();
        return;
      }
      setFlatError(form, "");
      hidden.value = JSON.stringify(document_);
      // The flat inputs already travelled inside the JSON document. Disabling
      // them keeps one value per field and stops a secret from being posted
      // twice; the host reads `settings` first anyway.
      Array.prototype.forEach.call(
        form.querySelectorAll("input[name^='field.'], select[name^='field.'], textarea[name^='field.']"),
        function (control) {
          control.disabled = true;
        }
      );
    });
  });
})();
