// Plugin tool invocation for the panel's plugin page. One <details> per
// declared tool carries its inputSchema in a data attribute. A flat object
// schema (string/number/integer/boolean properties) gets a small form; anything
// nested or composed keeps a JSON editor with a browser-side parse check.
//
// Submitting posts {"arguments": …} to the existing admin endpoint
// POST /api/plugins/{id}/tools/{name}/invoke with the session cookie,
// same-origin, and X-CSRF-Token. Argument values are only sent to that endpoint:
// they are never logged or written anywhere else on the page.
(function () {
  "use strict";

  var MAX_BODY = 1 << 20;

  // ERROR_HINTS mirrors the seven codes in docs/plugin-contract.md §11.2.1.
  var ERROR_HINTS = {
    invalid_request: "请求格式或宿主配置有问题；稍后重试，持续出现请查看宿主日志。",
    plugin_not_found: "宿主没有这个插件的安装记录，也没有本次运行内的注册；刷新页面确认插件 ID。",
    plugin_offline: "插件当前不在线：先在插件页启动它，再回来调用。",
    tool_not_found: "插件没有声明这个工具，可能在线版本与页面不一致；刷新页面后重试。",
    invalid_args: "参数没有通过 inputSchema 校验：按字段提示补齐必填项或修正类型。",
    timeout: "调用超过 30 秒被宿主中止；检查插件是否卡住。",
    plugin_error: "插件执行工具时出错；查看下面的 message 和插件日志。"
  };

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

  function requiredSet(schema) {
    var set = {};
    if (schema && Array.isArray(schema.required)) {
      schema.required.forEach(function (name) {
        set[name] = true;
      });
    }
    return set;
  }

  // isFlat reports whether the top level is an object of scalar properties.
  // Nested objects, arrays, $ref and composition keywords go to the JSON editor.
  function isFlat(schema) {
    if (!schema || typeof schema !== "object") {
      return false;
    }
    if (schema.$ref || schema.allOf || schema.anyOf || schema.oneOf || schema.not) {
      return false;
    }
    var type = typeOf(schema);
    if (type && type !== "object") {
      return false;
    }
    var entries = properties(schema);
    if (!entries.length) {
      return false;
    }
    return entries.every(function (entry) {
      if (!entry.schema || typeof entry.schema !== "object") {
        return false;
      }
      if (entry.schema.$ref || entry.schema.allOf || entry.schema.anyOf || entry.schema.oneOf) {
        return false;
      }
      var kind = typeOf(entry.schema);
      return kind === "string" || kind === "number" || kind === "integer" || kind === "boolean";
    });
  }

  function summaryText(schema) {
    var entries = properties(schema);
    if (!entries.length) {
      return "未声明参数 · JSON 编辑";
    }
    var required = requiredSet(schema);
    var parts = entries.map(function (entry) {
      return entry.name + ":" + (typeOf(entry.schema) || "?") + (required[entry.name] ? " *" : "");
    });
    return parts.join(" · ") + (isFlat(schema) ? " · 表单" : " · JSON 编辑");
  }

  // ---- editors -------------------------------------------------------------

  function buildForm(schema, idPrefix) {
    var form = el("div");
    var required = requiredSet(schema);
    var controls = [];
    // Ids have to be unique per page, and several tools (each with its own
    // editor) can declare an argument of the same name.
    var serial = 0;

    properties(schema).forEach(function (entry) {
      var kind = typeOf(entry.schema);
      var name = entry.name + (required[entry.name] ? " *" : "");
      var id = idPrefix + "-arg-" + (serial++);
      // A boolean argument is a switch, so it carries its own label and the
      // field wrapper becomes a div: a label inside a label is invalid.
      var field = el(kind === "boolean" ? "div" : "label", "field");
      field.appendChild(el(kind === "boolean" ? "label" : "span",
        kind === "boolean" ? "field-label" : null, name));
      if (kind === "boolean") {
        field.lastChild.setAttribute("for", id);
      }

      var control;
      if (kind === "boolean") {
        control = el("input");
        control.type = "checkbox";
        control.id = id;
        // role=switch makes a screen reader announce on/off rather than
        // "checked"; the value is still read from control.checked below.
        control.setAttribute("role", "switch");
        control.className = "switch-input";
        if (entry.schema.default === true) {
          control.checked = true;
        }
      } else if (kind === "number" || kind === "integer") {
        control = el("input");
        control.type = "number";
        control.step = kind === "integer" ? "1" : "any";
        if (typeof entry.schema.minimum === "number") {
          control.min = String(entry.schema.minimum);
        }
        if (typeof entry.schema.maximum === "number") {
          control.max = String(entry.schema.maximum);
        }
        if (typeof entry.schema.default === "number") {
          control.value = String(entry.schema.default);
        }
      } else {
        control = el("input");
        control.type = "text";
        if (typeof entry.schema.maxLength === "number" && entry.schema.maxLength > 0) {
          control.maxLength = Math.min(entry.schema.maxLength, 4096);
        }
        if (typeof entry.schema.default === "string") {
          control.value = entry.schema.default;
        }
      }
      control.setAttribute("data-tool-field", entry.name);
      if (kind === "boolean") {
        // The track and thumb are the visual switch; the checkbox stays the
        // control the form reads. aria-hidden so a screen reader hears only
        // the labelled checkbox.
        var track = el("span", "switch-track");
        track.setAttribute("aria-hidden", "true");
        track.appendChild(el("span", "switch-thumb"));
        var wrap = el("label", "switch");
        wrap.appendChild(control);
        wrap.appendChild(track);
        field.appendChild(wrap);
      } else {
        field.appendChild(control);
      }
      if (typeof entry.schema.description === "string" && entry.schema.description) {
        field.appendChild(el("span", "hint", entry.schema.description));
      }
      form.appendChild(field);
      controls.push({ name: entry.name, kind: kind, control: control });
    });

    return {
      element: form,
      read: function () {
        var args = {};
        controls.forEach(function (entry) {
          if (entry.kind === "boolean") {
            args[entry.name] = entry.control.checked;
            return;
          }
          var raw = entry.control.value;
          if (raw.trim() === "") {
            if (required[entry.name]) {
              throw new Error(entry.name + " 是必填项");
            }
            return;
          }
          if (entry.kind === "number" || entry.kind === "integer") {
            var value = Number(raw);
            if (!isFinite(value)) {
              throw new Error(entry.name + " 需要数字");
            }
            args[entry.name] = value;
            return;
          }
          args[entry.name] = raw;
        });
        return args;
      }
    };
  }

  function buildJSON(schema) {
    var wrap = el("div");
    var area = el("textarea", "tool-json");
    area.value = "{}";
    area.setAttribute("spellcheck", "false");
    area.setAttribute("aria-label", "工具参数 JSON");
    wrap.appendChild(area);
    wrap.appendChild(el("p", "hint", "这个 schema 无法用基本控件表达（嵌套或组合类型），请按 JSON 对象填写参数。"));

    return {
      element: wrap,
      read: function () {
        var text = area.value.trim();
        if (!text) {
          return {};
        }
        var value;
        try {
          value = JSON.parse(text);
        } catch (error) {
          throw new Error("JSON 解析失败：" + error.message);
        }
        if (value === null || typeof value !== "object" || Array.isArray(value)) {
          throw new Error("参数必须是 JSON 对象");
        }
        var required = requiredSet(schema);
        Object.keys(required).forEach(function (name) {
          if (!(name in value)) {
            throw new Error(name + " 是必填项");
          }
        });
        return value;
      }
    };
  }

  // ---- output --------------------------------------------------------------

  function pretty(value) {
    if (typeof value === "string") {
      var parsed = parseJSON(value);
      return parsed === null ? value : JSON.stringify(parsed, null, 2);
    }
    try {
      return JSON.stringify(value, null, 2);
    } catch (error) {
      return String(value);
    }
  }

  function setStatus(block, text, failed) {
    var status = block.querySelector("[data-tool-status]");
    if (!status) {
      return;
    }
    status.textContent = text || "";
    status.className = failed ? "hint err" : "hint";
  }

  function clearOutput(block) {
    var output = block.querySelector("[data-tool-output]");
    var pre = block.querySelector("[data-tool-result]");
    var hint = block.querySelector("[data-tool-error]");
    if (pre) {
      pre.textContent = "";
    }
    if (hint) {
      hint.textContent = "";
      hint.hidden = true;
    }
    if (output) {
      output.hidden = true;
    }
  }

  function renderResult(block, result) {
    var output = block.querySelector("[data-tool-output]");
    var title = block.querySelector("[data-tool-output-title]");
    var pre = block.querySelector("[data-tool-result]");
    var hint = block.querySelector("[data-tool-error]");

    var lines = [];
    (result.content || []).forEach(function (segment) {
      if (!segment) {
        return;
      }
      if (segment.type === "text" && segment.text) {
        lines.push(segment.text);
      } else if (segment.type === "media" && segment.media) {
        lines.push("[媒体 " + (segment.media.mime || "未知类型") + "]");
      } else {
        lines.push("[" + (segment.type || "segment") + "]");
      }
    });
    var parts = [];
    if (lines.length) {
      parts.push(lines.join("\n"));
    }
    if (result.structured !== undefined && result.structured !== null) {
      parts.push("structured:\n" + pretty(result.structured));
    }
    pre.textContent = parts.length ? parts.join("\n\n") : "（工具返回了空结果）";
    title.textContent = "结果";
    hint.textContent = "";
    hint.hidden = true;
    output.hidden = false;
    setStatus(block, "调用成功", false);
  }

  function renderError(block, error) {
    var output = block.querySelector("[data-tool-output]");
    var title = block.querySelector("[data-tool-output-title]");
    var pre = block.querySelector("[data-tool-result]");
    var hint = block.querySelector("[data-tool-error]");
    var code = (error && error.code) || "plugin_error";
    var message = (error && error.message) || "";

    title.textContent = "调用失败 · " + code;
    pre.textContent = message || "（宿主没有返回错误信息）";
    hint.textContent = ERROR_HINTS[code] || "未知错误码；查看宿主日志。";
    hint.hidden = false;
    output.hidden = false;
    setStatus(block, "调用失败：" + code, true);
  }

  // ---- invoke --------------------------------------------------------------

  function invoke(block) {
    var editor = block._editor;
    if (!editor) {
      return;
    }
    var args;
    try {
      args = editor.read();
    } catch (error) {
      setStatus(block, error.message, true);
      return;
    }
    var body = JSON.stringify({ arguments: args });
    if (body.length > MAX_BODY) {
      setStatus(block, "参数超过 1 MiB 上限", true);
      return;
    }
    var csrfInput = document.querySelector("[data-tool-csrf]");
    var csrf = csrfInput ? csrfInput.value : "";
    if (!csrf) {
      setStatus(block, "页面缺少 CSRF 令牌，请刷新后重试", true);
      return;
    }

    var button = block.querySelector("[data-tool-run]");
    button.disabled = true;
    clearOutput(block);
    setStatus(block, "调用中…", false);

    var url = "/api/plugins/" + encodeURIComponent(block.getAttribute("data-tool-plugin")) +
      "/tools/" + encodeURIComponent(block.getAttribute("data-tool-name")) + "/invoke";
    fetch(url, {
      method: "POST",
      credentials: "same-origin",
      headers: {
        "Content-Type": "application/json",
        Accept: "application/json",
        "X-CSRF-Token": csrf
      },
      body: body
    }).then(function (response) {
      return response.text().then(function (text) {
        return { status: response.status, data: parseJSON(text) };
      });
    }).then(function (result) {
      if (result.data && result.data.ok && result.data.result) {
        renderResult(block, result.data.result);
      } else if (result.data && result.data.error) {
        renderError(block, result.data.error);
      } else {
        renderError(block, { code: "plugin_error", message: "HTTP " + result.status });
      }
    }).catch(function (error) {
      renderError(block, {
        code: "plugin_error",
        message: "网络错误：" + (error && error.message ? error.message : "未知错误")
      });
    }).then(function () {
      button.disabled = false;
    });
  }

  // ---- wiring --------------------------------------------------------------

  Array.prototype.forEach.call(document.querySelectorAll("details.tool-invoke"), function (block, index) {
    var schema = parseJSON(block.getAttribute("data-tool-schema"));
    var host = block.querySelector("[data-tool-editor]");
    var reset = block.querySelector("[data-tool-reset]");
    // Scoped by block index: plugin id and tool name come from the page and
    // are not guaranteed to be safe in an id, and two tools may share an
    // argument name.
    var idPrefix = "tool-" + index;

    function mount() {
      host.textContent = "";
      block._editor = isFlat(schema) ? buildForm(schema, idPrefix) : buildJSON(schema);
      host.appendChild(block._editor.element);
    }

    mount();
    var summary = block.querySelector("[data-tool-summary]");
    if (summary) {
      summary.textContent = summaryText(schema);
    }
    if (reset) {
      reset.hidden = false;
      reset.addEventListener("click", function () {
        mount();
        clearOutput(block);
        setStatus(block, "", false);
      });
    }
    block.querySelector("[data-tool-run]").addEventListener("click", function () {
      invoke(block);
    });
  });
})();
