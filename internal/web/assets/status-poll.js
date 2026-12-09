// Status polling for the overview, adapter and plugin pages. Every 5 seconds
// GET /api/status is read and the page's status areas are patched in place.
// Polling pauses while the document is hidden and resumes when it is visible
// again. A failed request is retried on the next tick; nothing is surfaced.
//
// The adapter and plugin pages compare the set of online processes, and each
// process's registered/starting state, against the markers the server rendered.
// A process that appears (just started), disappears, or finishes registering
// changes the page's structure, so the server is asked to render the page again
// instead of patching rows that do not exist yet. This is what makes a process
// started from the panel show up without a manual refresh.
//
// The overview keeps patching its tables and counters; a structural change
// there also reloads.
(function () {
  "use strict";

  var INTERVAL_MS = 5000;
  var region = document.querySelector("[data-status-region]");
  if (!region) {
    return;
  }

  var channelCounter = document.querySelector("[data-status-channels]");
  var pluginCounter = document.querySelector("[data-status-plugins]");
  var uptimeCell = document.querySelector("[data-status-uptime]");
  var channelTable = document.querySelector("[data-status-channels-table]");
  var pluginTable = document.querySelector("[data-status-plugins-table]");
  var channelBlocks = document.querySelectorAll("[data-channel-id]");
  var processKind = region.getAttribute("data-status-processes") || "";

  var initialPending = null;
  var initialProcessKey = null;

  function text(node, value) {
    if (node && node.textContent !== value) {
      node.textContent = value;
    }
  }

  function pad(number) {
    return number < 10 ? "0" + number : String(number);
  }

  function localTime(value) {
    if (!value) {
      return "—";
    }
    var parsed = new Date(value);
    if (isNaN(parsed.getTime())) {
      return "—";
    }
    return parsed.getFullYear() + "-" + pad(parsed.getMonth() + 1) + "-" + pad(parsed.getDate()) +
      " " + pad(parsed.getHours()) + ":" + pad(parsed.getMinutes()) + ":" + pad(parsed.getSeconds());
  }

  // pendingKey identifies the plugins still waiting for a decision. Only a
  // change in this set justifies a full reload.
  function pendingKey(plugins) {
    var pending = [];
    (plugins || []).forEach(function (plugin) {
      var count = Number(plugin.pendingPermissions || 0);
      if (count > 0) {
        pending.push(String(plugin.id || "") + ":" + count);
      }
    });
    return pending.sort().join("|");
  }

  // processKey lists the online processes and whether each has registered.
  // "starting" is a live runner process that has not spoken the extension
  // protocol yet; "registered" is a full session. The DOM and the payload use
  // the same spelling so they can be compared directly.
  function processKey(processes) {
    var parts = [];
    (processes || []).forEach(function (process) {
      var id = String(process.id || "");
      if (!id) {
        return;
      }
      parts.push(id + ":" + (process.registered ? "registered" : "starting"));
    });
    return parts.sort().join("|");
  }

  function domProcessKey(kind) {
    var selector = kind === "plugin" ? "[data-plugin-online]" : "[data-process-online]";
    var attr = kind === "plugin" ? "data-plugin-state" : "data-process-state";
    var parts = [];
    Array.prototype.forEach.call(document.querySelectorAll(selector), function (node) {
      var id = node.getAttribute("data-plugin-id") || node.getAttribute("data-process-id") || "";
      if (id) {
        parts.push(id + ":" + (node.getAttribute(attr) || "starting"));
      }
    });
    return parts.sort().join("|");
  }

  function payloadProcessKey(payload, kind) {
    return processKey(kind === "plugin" ? payload.plugins : payload.adapterProcesses);
  }

  function channelRows(payload) {
    var rows = [];
    (payload.adapterProcesses || []).forEach(function (process) {
      (process.channels || []).forEach(function (channel) {
        rows.push({ process: process, channel: channel });
      });
    });
    return rows;
  }

  function paintBadge(badge, channel) {
    var state = String(channel.state || "");
    var label = channel.stateLabel || "未知";
    badge.className = "badge " + (state === "online" ? "ok" : state === "" ? "muted" : "warn");
    var dot = document.createElement("span");
    dot.className = "dot";
    badge.textContent = "";
    badge.appendChild(dot);
    badge.appendChild(document.createTextNode(label));
  }

  function patchStateBadge(cell, channel) {
    var badge = cell.querySelector(".badge");
    if (!badge) {
      return;
    }
    paintBadge(badge, channel);
    var reason = cell.querySelector(".muted");
    if (reason) {
      reason.textContent = channel.reason || "";
      reason.hidden = !channel.reason;
    }
  }

  // patchDashboardRow updates one row of the overview channel table:
  // 适配器 / 渠道 / 机器人账号 / 状态 / 自. The row must be a real table row;
  // the adapter page's channel blocks carry the same data-channel-id attribute
  // but are cards, and guessing the layout from the child count used to rewrite
  // their owner form.
  function patchDashboardRow(row, process, channel) {
    if (!row || row.tagName !== "TR") {
      return;
    }
    var cells = row.children;
    if (!cells[0] || !cells[2] || !cells[3] || !cells[4]) {
      return;
    }
    text(cells[0].querySelector(".muted.mono"), (process && process.id) || "");
    text(cells[2], channel.account || "—");
    patchStateBadge(cells[3], channel);
    text(cells[4], localTime(channel.since));
  }

  // patchChannelBlock updates only the state badge in an adapter card's channel
  // header. Everything else in the block (owner and mode forms, panel foot,
  // login panel) belongs to the user and is never patched.
  function patchChannelBlock(block, channel) {
    var badge = block.querySelector(".channel-head .badge");
    if (!badge) {
      return;
    }
    paintBadge(badge, channel);
  }

  function patchChannelTable(payload) {
    if (!channelTable) {
      return;
    }
    var rows = channelTable.querySelectorAll("tr[data-channel-id]");
    var byID = {};
    channelRows(payload).forEach(function (entry) {
      byID[entry.channel.id] = entry;
    });
    var seen = {};
    for (var index = 0; index < rows.length; index++) {
      var row = rows[index];
      var id = row.getAttribute("data-channel-id");
      seen[id] = true;
      var entry = byID[id];
      if (!entry) {
        continue;
      }
      patchDashboardRow(row, entry.process, entry.channel);
    }
    // A channel that appeared or disappeared cannot be patched row by row.
    var known = Object.keys(byID).length;
    if (known !== rows.length) {
      reload();
      return;
    }
    for (var key in byID) {
      if (!seen[key]) {
        reload();
        return;
      }
    }
  }

  function patchChannelBlocks(payload) {
    if (!channelBlocks.length) {
      return;
    }
    var byID = {};
    channelRows(payload).forEach(function (entry) {
      byID[entry.channel.id] = entry.channel;
    });
    for (var index = 0; index < channelBlocks.length; index++) {
      var block = channelBlocks[index];
      var channel = byID[block.getAttribute("data-channel-id")];
      if (channel) {
        patchChannelBlock(block, channel);
      }
    }
  }

  function patchPluginTable(payload) {
    if (!pluginTable) {
      return;
    }
    var plugins = payload.plugins || [];
    var rows = pluginTable.querySelectorAll("tr[data-plugin-id]");
    if (plugins.length !== rows.length) {
      // The plugin list is structural; let the server render it again.
      reload();
      return;
    }
    var byID = {};
    plugins.forEach(function (plugin) {
      byID[plugin.id] = plugin;
    });
    for (var index = 0; index < rows.length; index++) {
      var row = rows[index];
      var plugin = byID[row.getAttribute("data-plugin-id")];
      if (!plugin) {
        reload();
        return;
      }
      var cells = row.children;
      text(cells[1], plugin.trigger || (plugin.observers ? "观察者" : "—"));
      text(cells[2].querySelector(".chip"), plugin.accessLabel || plugin.accessMode || "");
      text(cells[3], String((plugin.tools || []).length));
      text(cells[4], localTime(plugin.since));
    }
  }

  function patchCounters(payload) {
    var counts = payload.counts || {};
    if (channelCounter) {
      text(channelCounter, (counts.channelsOnline || 0) + " / " + (counts.channels || 0));
    }
    if (pluginCounter) {
      text(pluginCounter, String(counts.plugins || 0));
    }
    var host = payload.host || {};
    if (uptimeCell) {
      text(uptimeCell, host.uptime || "—");
    }
  }

  // A structural change needs the server to render the page again, but a
  // reload in the middle of editing throws away whatever the administrator was
  // typing. While a control inside the status region is focused and still
  // dirty, the reload is deferred to the next tick instead; a structural change
  // is rare, so waiting a few seconds costs nothing and losing a half-written
  // setting costs a lot.
  function editing() {
    var active = document.activeElement;
    if (!active || !region.contains(active)) {
      return false;
    }
    if (!/^(INPUT|TEXTAREA|SELECT)$/.test(active.tagName)) {
      return false;
    }
    if (active.type === "checkbox" || active.type === "radio") {
      return false;
    }
    var current = active.value;
    var initial = active.defaultValue !== undefined ? active.defaultValue : current;
    return current !== initial;
  }

  var reloadDeferred = false;

  function reload() {
    if (editing()) {
      reloadDeferred = true;
      return;
    }
    reloadDeferred = false;
    window.location.reload();
  }

  function apply(payload) {
    var pending = pendingKey(payload.plugins);
    if (initialPending === null) {
      initialPending = pending;
    } else if (pending !== initialPending) {
      reload();
      return;
    }
    if (processKind) {
      var key = payloadProcessKey(payload, processKind);
      if (initialProcessKey === null) {
        initialProcessKey = domProcessKey(processKind);
      }
      if (key !== initialProcessKey) {
        reload();
        return;
      }
    }
    patchCounters(payload);
    patchChannelTable(payload);
    patchChannelBlocks(payload);
    patchPluginTable(payload);
  }

  function poll() {
    if (document.visibilityState !== "visible") {
      return;
    }
    fetch("/api/status", {
      credentials: "same-origin",
      headers: { "Accept": "application/json" }
    }).then(function (response) {
      if (!response.ok) {
        throw new Error("status " + response.status);
      }
      return response.json();
    }).then(apply).catch(function () {
      // Stay silent and try again on the next tick.
    });
  }

  window.setInterval(poll, INTERVAL_MS);
  document.addEventListener("visibilitychange", function () {
    if (document.visibilityState === "visible") {
      poll();
    }
  });
  // The next tick re-detects the same structural change on its own, so a
  // deferred reload is never lost. Leaving the field is the earlier, more
  // responsive moment to honour it: the text is already committed or abandoned.
  document.addEventListener("focusout", function () {
    if (!reloadDeferred) {
      return;
    }
    window.setTimeout(function () {
      if (reloadDeferred && !editing()) {
        reload();
      }
    }, 0);
  });
})();
