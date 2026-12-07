// Status polling for the overview, adapter and plugin pages. Every 10 seconds
// GET /api/status is read and the page's status areas are patched in place.
// Polling pauses while the document is hidden and resumes when it is visible
// again. A failed request is retried on the next tick; nothing is surfaced.
//
// One exception: when the set of plugins still waiting for a host-service
// decision changes, the page reloads, so a newly registered plugin's approval
// dialog appears without a manual refresh.
(function () {
  "use strict";

  var INTERVAL_MS = 10000;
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

  var initialPending = null;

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

  function setClass(node, name, enabled) {
    if (node) {
      node.classList.toggle(name, Boolean(enabled));
    }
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

  function channelRows(payload) {
    var rows = [];
    (payload.adapterProcesses || []).forEach(function (process) {
      (process.channels || []).forEach(function (channel) {
        rows.push({ process: process, channel: channel });
      });
    });
    return rows;
  }

  function patchChannelCells(row, channel) {
    var cells = row.children;
    // Overview table: 适配器 / 渠道 / 机器人账号 / 状态 / 自.
    if (cells.length >= 5) {
      text(cells[2], channel.account || "—");
      patchStateBadge(cells[3], channel);
      text(cells[4], localTime(channel.since));
      return;
    }
    // Adapter card channel block: head badge plus a key/value list.
    var badge = row.querySelector(".channel-head .badge");
    if (badge) {
      paintBadge(badge, channel);
    }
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
      text(row.children[0].querySelector(".muted.mono"), entry.process.id || "");
      patchChannelCells(row, entry.channel);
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
        patchChannelCells(block, channel);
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

  // The plugins page renders one card per online session and moves stopped
  // plugins to the offline install list, so an online/offline change alters
  // the page's structure (badges, tool forms, offline card with 启动). Patch
  // nothing row by row there: when the set of online plugin IDs changes, let
  // the server render the page again. While the set stays the same the page is
  // left alone, so a half-typed tool argument or setting survives polling.
  function patchPluginCards(payload) {
    if (!document.querySelector("[data-plugin-online], [data-plugin-empty]")) {
      return;
    }
    var cards = document.querySelectorAll("[data-plugin-online]");
    var plugins = payload.plugins || [];
    var online = {};
    plugins.forEach(function (plugin) {
      online[String(plugin.id || "")] = true;
    });
    var changed = cards.length !== plugins.length;
    for (var index = 0; !changed && index < cards.length; index++) {
      if (!online[cards[index].getAttribute("data-plugin-id")]) {
        changed = true;
      }
    }
    if (changed) {
      reload();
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
    patchCounters(payload);
    patchChannelTable(payload);
    patchChannelBlocks(payload);
    patchPluginTable(payload);
    patchPluginCards(payload);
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
