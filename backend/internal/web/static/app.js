// Debian Storage Appliance - Modern Go + HTMX + Alpine.js Architecture
console.log("Debian Storage Appliance: Go + HTMX + Alpine.js initialized.");

(function () {
  // Prevent HTMX settle phase (Oe) from stripping Alpine-managed `style` (x-show) and `class` (:class) on swapped elements with IDs.
  if (window.htmx && window.htmx.config) {
    window.htmx.config.attributesToSettle = [];
  }
  var lastActionSwap = {};
  window.currentTab = window.currentTab || "dashboard";

  var TAB_CONTAINER_MAP = {
    dashboard: { id: "system-metrics-container", event: "nasRefresh" },
    disks: { id: "disks-container", event: "nasRefresh" },
    pools: { id: "pools-container", event: "nasRefresh" },
    datasets: { id: "datasets-container", event: "nasRefresh" },
    shares: { id: "shares-container", event: "nasRefresh" },
    users: { id: "users-container", event: "nasRefresh" },
    protection: { id: "snapshots-container", event: "nasRefresh" },
    services: { id: "services-container", event: "nasRefresh" },
    reporting: { id: "reporting-container", event: "nasRefresh" },
    system: { id: "network-container", event: "nasRefresh" }
  };

  function dispatchLocalRefresh(el, eventName) {
    if (!el) return;
    delete lastActionSwap[el.id];
    el.dataset.nasManualRefresh = String(Date.now());
    el.dispatchEvent(new CustomEvent(eventName || "nasRefresh", { bubbles: false }));
  }

  window.nasEnsureSelectValue = function (selectEl, currentVal, onChange) {
    if (!selectEl || !selectEl.options) return;
    if (!currentVal) return;
    var hasCurrent = false;
    for (var i = 0; i < selectEl.options.length; i++) {
      var opt = selectEl.options[i];
      if (!opt.disabled && opt.value === currentVal) {
        hasCurrent = true;
        break;
      }
    }
    if (!hasCurrent && currentVal) {
      var newOpt = document.createElement("option");
      newOpt.value = currentVal;
      newOpt.text = currentVal;
      newOpt.selected = true;
      selectEl.appendChild(newOpt);
    }
    selectEl.value = currentVal;
    if (typeof onChange === "function") onChange(currentVal);
  };

  window.nasTriggerHasError = function (xhr) {
    if (!xhr || typeof xhr.getResponseHeader !== "function") {
      return { hasError: false, message: "" };
    }
    var raw = xhr.getResponseHeader("HX-Trigger");
    if (!raw) {
      return { hasError: false, message: "" };
    }
    try {
      var parsed = JSON.parse(raw);
      var toast = parsed.showToast || parsed["show-toast"];
      if (toast && toast.type === "error") {
        return { hasError: true, message: toast.message || "Operation failed" };
      }
    } catch (e) {}
    return { hasError: false, message: "" };
  };

  window.nasSyncSharePathMode = function (pathValue) {
    var path = (pathValue || "").trim();
    if (!path) {
      return false;
    }
    var select = document.getElementById("share-dataset-select");
    if (!select || !select.options) {
      return false;
    }
    for (var i = 0; i < select.options.length; i++) {
      if (select.options[i].value === path) {
        return false;
      }
    }
    return true;
  };

  window.NAS_DASH_TILES = {
    cpu_chart:   { label: "CPU History (RRD)",      desc: "Utilization breakdown over time" },
    cpu_gauge:   { label: "CPU Utilization",         desc: "Live donut, model & cores/threads" },
    load_avg:    { label: "Load Average",           desc: "System load (1 / 5 / 15 minutes)" },
    memory:      { label: "Memory & ARC",           desc: "RAM usage & OpenZFS ARC cache" },
    filesystems: { label: "ZFS Filesystems",        desc: "Pools, datasets, used & free space" },
    disk_io:     { label: "Disk I/O (Read / Write)", desc: "Live throughput graph & per-disk R/W rates" },
    smart:       { label: "S.M.A.R.T. Drives",      desc: "Quick overview of physical disks" },
    network:     { label: "Network & Throughput",   desc: "Interfaces, IP & live traffic graph" },
    services:    { label: "System Services",        desc: "SSH, SMB/CIFS & OpenZFS status" },
    uptime:      { label: "System Uptime",          desc: "Current uptime duration" },
    system_time: { label: "OS & Kernel",            desc: "Debian version & running kernel" },
    updates:     { label: "System Updates",         desc: "GitHub update status & quick link" }
  };

  window.NAS_DASH_COLORS = [
    { id: "blue",    hex: "#008be5", label: "Blue" },
    { id: "emerald", hex: "#10b981", label: "Green" },
    { id: "amber",   hex: "#f59e0b", label: "Amber" },
    { id: "purple",  hex: "#a855f7", label: "Purple" },
    { id: "rose",    hex: "#f43f5e", label: "Red" },
    { id: "slate",   hex: "#64748b", label: "Slate" }
  ];

  window.nasDefaultDashLayout = function () {
    return {
      mode: "columns",
      column_count: 3,
      columns: [
        ["cpu_chart", "cpu_gauge", "filesystems"],
        ["load_avg", "memory", "services", "system_time", "updates"],
        ["uptime", "network", "disk_io", "smart"],
        []
      ],
      sections: [
        { id: "sec-perf",    title: "System & Performance", color: "blue",    columns: 3, tiles: ["cpu_chart", "cpu_gauge", "load_avg", "memory"] },
        { id: "sec-storage", title: "Storage & Disks",      color: "emerald", columns: 2, tiles: ["filesystems", "disk_io", "smart"] },
        { id: "sec-network", title: "Network & Services",   color: "purple",  columns: 2, tiles: ["network", "services"] },
        { id: "sec-host",    title: "Host & Maintenance",   color: "amber",   columns: 3, tiles: ["uptime", "system_time", "updates"] }
      ],
      hidden: []
    };
  };

  window.nasCloneObj = function (v) {
    return JSON.parse(JSON.stringify(v));
  };

  window.nasParseDashLayout = function (rawJson) {
    if (!rawJson) {
      return window.nasDefaultDashLayout();
    }
    try {
      var parsed = typeof rawJson === "string" ? JSON.parse(rawJson) : rawJson;
      if (!parsed || typeof parsed !== "object") {
        return window.nasDefaultDashLayout();
      }
      var def = window.nasDefaultDashLayout();
      var cols = Array.isArray(parsed.columns) ? parsed.columns.slice(0, 4) : def.columns;
      while (cols.length < 4) {
        cols.push([]);
      }
      var cc = Number(parsed.column_count) || 3;
      if (cc < 1 || cc > 4) cc = 3;
      return {
        mode: parsed.mode === "sections" ? "sections" : "columns",
        column_count: cc,
        columns: cols,
        sections: Array.isArray(parsed.sections) && parsed.sections.length > 0 ? parsed.sections : def.sections,
        hidden: Array.isArray(parsed.hidden) ? parsed.hidden : []
      };
    } catch (e) {
      return window.nasDefaultDashLayout();
    }
  };

  window.nasDashMoveTileInList = function (list, tileId, delta) {
    var idx = list.indexOf(tileId);
    if (idx < 0) return;
    var next = idx + delta;
    if (next < 0 || next >= list.length) return;
    list.splice(idx, 1);
    list.splice(next, 0, tileId);
  };

  window.nasDashRelocateTile = function (containers, targetIdx, tileId, beforeTileId) {
    for (var i = 0; i < containers.length; i++) {
      var arr = containers[i];
      var pos = arr.indexOf(tileId);
      if (pos !== -1) {
        arr.splice(pos, 1);
      }
    }
    var dest = containers[targetIdx];
    if (!dest) return;
    if (beforeTileId) {
      var bIdx = dest.indexOf(beforeTileId);
      if (bIdx !== -1) {
        dest.splice(bIdx, 0, tileId);
        return;
      }
    }
    dest.push(tileId);
  };

  window.nasSaveDashLayoutAPI = function (payload) {
    return fetch("/api/v1/system/dashboard-layout", {
      method: "POST",
      headers: { "Content-Type": "application/json", "Accept": "application/json" },
      body: JSON.stringify(payload)
    }).then(function (resp) {
      if (!resp.ok) {
        throw new Error("HTTP " + resp.status);
      }
      return resp.json();
    });
  };

  window.nasCanBackgroundPoll = function (containerEl) {
    if (document.hidden || !containerEl || window.dashEditMode) {
      return false;
    }
    var modals = document.querySelectorAll(".modal-backdrop");
    for (var i = 0; i < modals.length; i++) {
      if (window.getComputedStyle(modals[i]).display !== "none") {
        return false;
      }
    }
    var menus = containerEl.querySelectorAll("[data-nas-row-menu='true']");
    for (var j = 0; j < menus.length; j++) {
      if (window.getComputedStyle(menus[j]).display !== "none") {
        return false;
      }
    }
    var active = document.activeElement;
    if (active && containerEl.contains(active)) {
      var tag = (active.tagName || "").toUpperCase();
      if (tag === "INPUT" || tag === "SELECT" || tag === "TEXTAREA") {
        return false;
      }
    }
    return true;
  };

  window.nasRefreshTab = function (tabName) {
    if (tabName) {
      window.currentTab = tabName;
    }
    var target = TAB_CONTAINER_MAP[tabName];
    if (target && window.htmx) {
      var el = document.getElementById(target.id);
      if (el) {
        dispatchLocalRefresh(el, target.event);
      }
    }
    if (tabName === "protection" && window.htmx) {
      var tasks = document.getElementById("snapshot-tasks-container");
      var cloud = document.getElementById("cloudsync-container");
      if (tasks) {
        dispatchLocalRefresh(tasks, "nasRefresh");
      }
      if (cloud) {
        dispatchLocalRefresh(cloud, "nasRefresh");
      }
    }
    if (tabName === "system" && window.htmx) {
      var arcStrip = document.getElementById("arc-telemetry-strip");
      if (arcStrip) {
        dispatchLocalRefresh(arcStrip, "nasRefresh");
      }
    }
  };

  // Deduplicate immediate self-triggered partial GETs right after an action response already updated the same container.
  document.addEventListener("htmx:beforeRequest", function (event) {
    var detail = event.detail;
    if (!detail || !detail.requestConfig || detail.requestConfig.verb !== "get") {
      return;
    }
    var elt = detail.elt;
    if (!elt || !elt.id) {
      return;
    }
    var reqPath = detail.requestConfig.path || "";
    if (reqPath.indexOf("/ui/partials/") !== 0) {
      return;
    }
    if (detail.xhr) {
      detail.xhr._nasReqStartedAt = Date.now();
    }
    var trig = detail.requestConfig.triggeringEvent;
    var hxTrig = (elt.getAttribute && elt.getAttribute("hx-trigger")) || "";
    var hasManualRefresh = Boolean(elt.dataset && elt.dataset.nasManualRefresh);
    // In HTMX, `every Ns` interval polls have `triggeringEvent === undefined`.
    var isPeriodicPoll = (!trig && !hasManualRefresh && hxTrig.indexOf("every ") !== -1) ||
                         (trig && trig.type && trig.type.indexOf("every") === 0);
    if (isPeriodicPoll) {
      if (!window.nasCanBackgroundPoll(elt)) {
        event.preventDefault();
      }
      return;
    }
    if (elt.dataset && elt.dataset.nasManualRefresh) {
      var manualAge = Date.now() - Number(elt.dataset.nasManualRefresh);
      delete elt.dataset.nasManualRefresh;
      if (manualAge < 500) {
        return;
      }
    }
    var swappedAt = lastActionSwap[elt.id];
    if (swappedAt && Date.now() - swappedAt < 450) {
      event.preventDefault();
    }
  });

  // Drop stale GET partial responses that were in flight before a newer mutation swapped the same container.
  document.addEventListener("htmx:beforeSwap", function (event) {
    var detail = event.detail;
    if (!detail || !detail.requestConfig || detail.requestConfig.verb !== "get") {
      return;
    }
    var target = detail.target;
    var reqStarted = detail.xhr && detail.xhr._nasReqStartedAt;
    if (target && target.id && reqStarted && lastActionSwap[target.id] && reqStarted < lastActionSwap[target.id]) {
      detail.shouldSwap = false;
    }
  });

  document.addEventListener("htmx:beforeOnLoad", function (event) {
    var detail = event.detail;
    if (!detail || !detail.requestConfig || detail.requestConfig.verb === "get") {
      return;
    }
    var target = detail.target;
    if (target && target.id && detail.xhr && detail.xhr.status >= 200 && detail.xhr.status < 300) {
      lastActionSwap[target.id] = Date.now();
    }
  });

  document.addEventListener("htmx:afterSwap", function (event) {
    var detail = event.detail;
    if (!detail) {
      return;
    }
    var target = detail.target;
    if (target && target.id && detail.requestConfig && detail.requestConfig.verb !== "get") {
      lastActionSwap[target.id] = Date.now();
    }
  });

  // Ensure both HTMX and Alpine.js initialize newly swapped/morphed live DOM elements
  document.addEventListener("htmx:afterSettle", function (event) {
    var target = (event.target && event.target !== document && event.target !== document.body && event.target.isConnected)
      ? event.target
      : (event.detail && event.detail.target);
    if (!target || !target.isConnected) {
      return;
    }
    if (window.htmx && typeof window.htmx.process === "function") {
      try {
        window.htmx.process(target);
      } catch (e) {}
    }
    if (window.Alpine && typeof window.Alpine.initTree === "function") {
      try {
        window.Alpine.initTree(target);
      } catch (e) {}
    }
  });

  document.addEventListener("visibilitychange", function () {
    if (document.hidden || !document.body) {
      return;
    }
    try {
      var stack = document.body._x_dataStack;
      var currentTab = stack && stack[0] ? stack[0].currentTab : "";
      if (currentTab && typeof window.nasRefreshTab === "function") {
        window.nasRefreshTab(currentTab);
      }
    } catch (e) {}
  });

  document.addEventListener("htmx:responseError", function () {
    window.dispatchEvent(new CustomEvent("show-toast", {
      detail: { message: "Request failed. Please check NAS connection.", type: "error" }
    }));
  });

  document.addEventListener("htmx:sendError", function () {
    window.dispatchEvent(new CustomEvent("show-toast", {
      detail: { message: "Network error reaching NAS backend.", type: "error" }
    }));
  });

  // Automatic session logout after 3 hours
  var SESSION_TIMEOUT_MS = 3 * 60 * 60 * 1000;
  setTimeout(function () {
    window.location.href = "/logout?reason=timeout";
  }, SESSION_TIMEOUT_MS);
})();
