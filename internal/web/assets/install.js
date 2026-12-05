// Plugin installation: upload a package, read the host's preview of its
// plugin.json, and only then confirm the install. Nothing is uploaded twice:
// the preview returns a short-lived token that the confirm form posts instead
// of the file.
//
// The preview is rendered here rather than by the server because the package
// is only inspected after the upload. Every value the host returned is written
// with textContent, so a manifest string can never become markup.
(function () {
  "use strict";

  var SCOPE_LABELS = { scoped: "仅会话名单", all: "全部渠道" };
  var ACCESS_LABELS = { whitelist: "白名单", blacklist: "黑名单" };

  var root = document.querySelector("[data-install]");
  if (!root) {
    return;
  }
  // The plugin page and the adapter page share this upload/preview/confirm
  // flow; the kind only changes the labels and which preview renderer runs.
  var adapterKind = root.getAttribute("data-install-kind") === "adapter";
  var packageLabel = adapterKind ? "适配器包" : "插件包";
  var manifestLabel = adapterKind ? "适配器清单" : "plugin.json";
  var previewForm = root.querySelector("[data-install-preview]");
  var confirmForm = root.querySelector("[data-install-confirm]");
  var status = root.querySelector("[data-install-status]");
  var errorNode = root.querySelector("[data-install-error]");
  var body = root.querySelector("[data-install-body]");
  var token = root.querySelector("[data-install-token]");
  var ack = root.querySelector("[data-install-ack]");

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

  function setError(message) {
    errorNode.textContent = message || "";
    errorNode.hidden = !message;
  }

  function sizeText(bytes) {
    var value = Number(bytes) || 0;
    if (value < 1024) {
      return value + " B";
    }
    if (value < 1024 * 1024) {
      return (value / 1024).toFixed(1) + " KB";
    }
    return (value / 1024 / 1024).toFixed(1) + " MB";
  }

  function row(table, label, value, mono) {
    var tr = el("tr");
    tr.appendChild(el("th", "narrow", label));
    var td = el("td", mono ? "mono" : null, value);
    tr.appendChild(td);
    table.appendChild(tr);
  }

  function chips(table, label, values, emptyText) {
    var tr = el("tr");
    tr.appendChild(el("th", "narrow", label));
    var td = el("td");
    if (!values || !values.length) {
      td.appendChild(el("span", "muted", emptyText));
    } else {
      var box = el("div", "chips");
      values.forEach(function (value) {
        box.appendChild(el("span", "chip mono", String(value)));
      });
      td.appendChild(box);
    }
    tr.appendChild(td);
    table.appendChild(tr);
  }

  function prettyJSON(raw) {
    if (raw === undefined || raw === null || raw === "") {
      return "";
    }
    try {
      return JSON.stringify(typeof raw === "string" ? JSON.parse(raw) : raw, null, 2);
    } catch (error) {
      return String(raw);
    }
  }

  function limitsText(limits) {
    if (!limits) {
      return "—";
    }
    var parts = [];
    if (limits.timeoutMs) {
      parts.push("超时 " + limits.timeoutMs + " ms");
    }
    if (limits.memoryMb) {
      parts.push("内存 " + limits.memoryMb + " MB");
    }
    if (limits.maxResponseBytes) {
      parts.push("单次响应 " + sizeText(limits.maxResponseBytes));
    }
    return parts.length ? parts.join(" · ") : "—";
  }

  function renderPlugin(preview) {
    body.textContent = "";
    body.appendChild(el("h3", null, "安装预览"));
    var table = el("table");
    row(table, "插件 ID", preview.id || "—", true);
    row(table, "显示名", preview.displayName || "—");
    row(table, "版本", preview.version || "—", true);
    if (preview.runtime === "script") {
      row(table, "运行时", "脚本 · " + String(preview.engine || "js").toUpperCase());
      row(table, "运行限制", limitsText(preview.limits));
      var permissions = preview.runtimePermissions || {};
      chips(table, "网络白名单", permissions.network, "不允许联网");
      row(table, "存储配额", permissions.storage ? "允许使用插件私有存储" : "不允许使用存储");
    } else {
      row(table, "运行时", "原生进程");
    }
    row(table, "入口", preview.entry || "—", true);
    chips(table, "申请的宿主服务", preview.permissions, "没有申请任何宿主服务");
    chips(table, "订阅事件", preview.events, "没有订阅事件");
    var scope = "会话投递：" + (ACCESS_LABELS[preview.accessMode] || preview.accessMode || "黑名单") +
      "；数据读取：" + (SCOPE_LABELS[preview.dataScope] || preview.dataScope || "仅会话名单") +
      "；消息发送：" + (SCOPE_LABELS[preview.sendScope] || preview.sendScope || "仅会话名单");
    row(table, "申请的数据范围", scope);
    row(table, "包大小", sizeText(preview.packageSize));
    row(table, "SHA-256", preview.packageHash || "—", true);
    body.appendChild(table);

    var tools = preview.tools || [];
    body.appendChild(el("h3", null, "工具（" + tools.length + "）"));
    if (tools.length) {
      var toolTable = el("table");
      var head = el("tr");
      head.appendChild(el("th", null, "名称"));
      head.appendChild(el("th", null, "说明"));
      toolTable.appendChild(head);
      tools.forEach(function (tool) {
        var tr = el("tr");
        tr.appendChild(el("td", "mono", tool.name || "—"));
        tr.appendChild(el("td", "muted", tool.description || "—"));
        toolTable.appendChild(tr);
      });
      body.appendChild(toolTable);
    } else {
      body.appendChild(el("p", "muted", "这个插件没有声明工具。"));
    }

    var schema = prettyJSON(preview.settingsSchema);
    if (schema) {
      body.appendChild(el("h3", null, "设置 schema"));
      body.appendChild(el("pre", null, schema));
    } else {
      body.appendChild(el("h3", null, "设置 schema"));
      body.appendChild(el("p", "muted", "这个插件没有声明设置项。"));
    }

    if (preview.expiresAt) {
      body.appendChild(el("p", "hint", "预览有效期至 " + new Date(preview.expiresAt).toLocaleString() + "，过期后需要重新上传。"));
    }
  }

  // Adapter packages carry a platform and a wire protocol instead of host
  // services. Entry and private dependency paths stay package-relative, and the
  // page only states how many private dependencies ride along.
  function renderAdapter(preview) {
    body.textContent = "";
    body.appendChild(el("h3", null, "安装预览"));
    var table = el("table");
    row(table, "适配器 ID", preview.id || "—", true);
    row(table, "显示名", preview.displayName || "—");
    row(table, "版本", preview.version || "—", true);
    var platform = preview.platform || {};
    row(table, "平台", (platform.os || "—") + " / " + (platform.arch || "—"), true);
    row(table, "包协议", preview.protocol || "—", true);
    row(table, "扩展协议", preview.manifestProtocol || "—", true);
    row(table, "开机自启", preview.autostart ? "是" : "否");
    var channels = (preview.channels || []).map(function (channel) {
      return channel.name ? channel.name + "（" + channel.id + "）" : channel.id;
    });
    chips(table, "渠道", channels, "没有声明渠道");
    var dependencies = preview.privateDependencies || [];
    row(table, "私有依赖", dependencies.length
      ? "包内附带 " + dependencies.length + " 个私有依赖，安装时随包解出"
      : "无");
    row(table, "包大小", sizeText(preview.packageSize));
    row(table, "SHA-256", preview.packageHash || "—", true);
    body.appendChild(table);

    if (preview.expiresAt) {
      body.appendChild(el("p", "hint", "预览有效期至 " + new Date(preview.expiresAt).toLocaleString() + "，过期后需要重新上传。"));
    }
  }

  previewForm.addEventListener("submit", function (event) {
    event.preventDefault();
    setError("");
    var input = previewForm.querySelector("input[type=file]");
    if (!input || !input.files || !input.files.length) {
      setError("请先选择" + packageLabel + "（zip）。");
      return;
    }
    status.textContent = "正在读取" + manifestLabel + "…";
    var data = new FormData();
    data.append("csrf", previewForm.querySelector("input[name=csrf]").value);
    data.append("package", input.files[0]);
    fetch(previewForm.getAttribute("action"), {
      method: "POST",
      credentials: "same-origin",
      body: data,
      headers: { Accept: "application/json" }
    }).then(function (response) {
      return response.json().then(function (payload) {
        if (!response.ok) {
          throw new Error(payload && payload.error ? payload.error : ("HTTP " + response.status));
        }
        return payload;
      });
    }).then(function (preview) {
      if (preview && preview.platform) {
        renderAdapter(preview);
      } else {
        renderPlugin(preview);
      }
      token.value = preview.uploadToken || "";
      ack.checked = false;
      confirmForm.hidden = false;
      status.textContent = "";
    }).catch(function (error) {
      status.textContent = "";
      setError("读取预览失败：" + (error && error.message ? error.message : "未知错误"));
    });
  });

  root.querySelector("[data-install-reset]").addEventListener("click", function () {
    confirmForm.hidden = true;
    token.value = "";
    body.textContent = "";
    ack.checked = false;
    previewForm.reset();
    setError("");
  });
})();
