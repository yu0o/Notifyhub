(() => {
  const $ = (id) => document.getElementById(id);
  const statusText = { pending: "待转发", forwarded: "已转发", skipped: "已跳过", failed: "失败" };
  let csrf = "";
  let appState = null;
  let currentPage = "overview";
  let messageList = [];
  let currentOffset = 0;
  const pageSize = 20;
  let currentTotal = 0;
  let activeMessage = null;
  let rawVisible = false;
  let ipPollTimer = null;
  let searchTimer = null;
  let toastTimer = null;

  function toast(message, isError = false) {
    const el = $("toast");
    if (!el) return;
    el.textContent = message;
    el.classList.toggle("error", isError);
    el.classList.add("show");
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => el.classList.remove("show"), 2600);
  }

  async function api(path, options = {}) {
    const method = (options.method || "GET").toUpperCase();
    const headers = Object.assign({}, options.headers || {});
    if (options.body !== undefined) headers["Content-Type"] = "application/json";
    if (method !== "GET" && csrf) headers["X-CSRF"] = csrf;
    const res = await fetch(path, {
      method,
      credentials: "same-origin",
      headers,
      body: options.body === undefined ? undefined : JSON.stringify(options.body),
    });
    if (res.status === 401) {
      window.location.replace("/login");
      throw new Error("登录已失效");
    }
    let data = {};
    const text = await res.text();
    if (text) {
      try { data = JSON.parse(text); } catch (_) { data = { error: text }; }
    }
    if (!res.ok) {
      throw new Error(data.error || ("请求失败 " + res.status));
    }
    return data;
  }

  function fmtTime(value) {
    if (!value) return "—";
    const d = new Date(value);
    if (Number.isNaN(d.getTime())) return value;
    const pad = (n) => String(n).padStart(2, "0");
    return d.getFullYear() + "-" + pad(d.getMonth() + 1) + "-" + pad(d.getDate()) +
      " " + pad(d.getHours()) + ":" + pad(d.getMinutes()) + ":" + pad(d.getSeconds());
  }

  function shortSnippet(body) {
    return (body || "").replace(/\r/g, "").replace(/\n+/g, " · ").replace(/\s+/g, " ").trim();
  }

  function badgeFor(status) {
    const el = document.createElement("span");
    el.className = "badge " + (status || "skipped");
    el.textContent = statusText[status] || "未知";
    return el;
  }

  function messageRow(msg, compact = false) {
    const row = document.createElement("button");
    row.type = "button";
    row.className = "message-row";
    row.dataset.id = msg.id;

    const dot = document.createElement("span");
    dot.className = "message-dot " + (msg.status || "skipped");

    const main = document.createElement("span");
    main.className = "message-main";
    const title = document.createElement("span");
    title.className = "message-title";
    title.textContent = msg.subject || "(无标题)";
    main.appendChild(title);
    const snippet = document.createElement("span");
    snippet.className = "message-snippet";
    snippet.textContent = shortSnippet(msg.body) || "（空消息）";
    main.appendChild(snippet);

    const meta = document.createElement("span");
    meta.className = "message-meta";
    const time = document.createElement("span");
    time.className = "message-time";
    time.textContent = fmtTime(msg.received_at);
    meta.appendChild(time);
    meta.appendChild(badgeFor(msg.status));

    row.append(dot, main, meta);
    if (compact) row.classList.add("compact-row");
    return row;
  }

  function renderRows(container, list, compact = false) {
    if (!container) return;
    container.replaceChildren();
    if (!list.length) {
      const empty = document.createElement("div");
      empty.className = "list-empty";
      empty.textContent = compact ? "还没有收到消息。" : "没有符合条件的消息。";
      container.appendChild(empty);
      return;
    }
    list.forEach((msg) => container.appendChild(messageRow(msg, compact)));
  }

  function applyStats(stats) {
    stats = stats || {};
    $("stat-today").textContent = stats.today ?? 0;
    $("stat-pending").textContent = stats.pending ?? 0;
    $("stat-forwarded").textContent = stats.forwarded ?? 0;
    $("stat-failed").textContent = stats.failed ?? 0;
    const nav = $("nav-pending");
    const count = Number(stats.pending || 0);
    nav.textContent = count > 99 ? "99+" : String(count);
    nav.classList.toggle("hidden", count < 1);
  }

  function smtpReady(st) {
    return Boolean(st && st.host && st.from && st.to);
  }

  function fillSettings(st) {
    if (!st) return;
    const s = st.smtp || {};
    $("smtp-host").value = s.host || "";
    $("smtp-port").value = s.port || 587;
    $("smtp-auth").value = s.auth || "plain";
    $("smtp-username").value = s.username || "";
    $("smtp-from").value = s.from || "";
    $("smtp-to").value = s.to || "";
    $("smtp-password").value = "";
    $("smtp-password").placeholder = s.password_set ? "已设置，留空保持不变" : "邮箱授权码或 SMTP 密码";
    $("auto-forward").checked = Boolean(st.settings && st.settings.auto_forward);
    $("retention-days").value = (st.settings && st.settings.retention_days) || 30;
    $("webhook-token").value = st.webhook_token || "";
    $("real-ip-header").value = (st.settings && st.settings.real_ip_header) || "auto";
    const dbg = st.ip_debug || {};
    $("ip-debug-at").textContent = dbg.at ? "有数据" : "暂无";
    $("ip-debug-at").className = "badge " + (dbg.at ? "ok" : "idle");
    $("ip-debug-source").textContent = dbg.source_ip || "—";
    $("ip-debug-matched").textContent = dbg.matched_header || "—";
    $("ip-debug-custom").textContent = dbg.custom_header || "auto";
    $("ip-debug-headers").textContent = dbg.headers || "暂无诊断数据";
    renderTemplates(st.templates || {});
    $("account-name").textContent = st.username || "admin";
    const badge = $("smtp-badge");
    const ready = smtpReady(s);
    badge.textContent = ready ? "已配置" : "未配置";
    badge.className = "badge " + (ready ? "ok" : "idle");
    $("test-mail").disabled = !ready;
  }

  function prettyRaw(raw) {
    if (!raw) return "（无原始数据）";
    try {
      return JSON.stringify(JSON.parse(raw), null, 2);
    } catch (_) {
      return raw;
    }
  }

  function setRawVisible(visible) {
    rawVisible = Boolean(visible);
    $("drawer-raw-wrap").classList.toggle("hidden", !rawVisible);
    $("toggle-raw").textContent = rawVisible ? "收起原始 JSON" : "查看原始 JSON";
  }

  function renderTemplates(templates) {
    const builtins = $("template-builtins");
    builtins.textContent = "";
    (templates.builtins || []).forEach((tpl) => {
      const chip = document.createElement("span");
      chip.className = "template-chip";
      const name = document.createElement("strong");
      name.textContent = tpl.name || tpl.id;
      chip.appendChild(name);
      if (tpl.description) {
        const desc = document.createElement("em");
        desc.textContent = tpl.description;
        chip.appendChild(desc);
      }
      builtins.appendChild(chip);
    });

    const list = $("template-custom-list");
    list.textContent = "";
    const custom = templates.custom || [];
    $("template-count").textContent = custom.length + " / 30";
    if (!custom.length) {
      const empty = document.createElement("div");
      empty.className = "template-empty";
      empty.textContent = "还没有自定义模板。下面添加一个，用来匹配你自己的 Webhook 格式。";
      list.appendChild(empty);
      return;
    }
    custom.forEach((tpl) => {
      const item = document.createElement("div");
      item.className = "template-item";
      const main = document.createElement("div");
      main.className = "template-item-main";
      const name = document.createElement("span");
      name.className = "template-item-name";
      name.textContent = tpl.name || "未命名模板";
      main.appendChild(name);
      const rule = document.createElement("span");
      rule.className = "template-item-rule";
      rule.textContent = "匹配 " + (tpl.match_key || "—") + (tpl.match_value ? " = " + tpl.match_value : "（字段存在即可）");
      main.appendChild(rule);
      item.appendChild(main);
      const del = document.createElement("button");
      del.type = "button";
      del.className = "btn btn-ghost btn-sm";
      del.textContent = "删除";
      del.dataset.templateId = tpl.id;
      item.appendChild(del);
      list.appendChild(item);
    });
  }

  async function saveTemplate(event) {
    event.preventDefault();
    const payload = {
      name: $("template-name").value.trim(),
      match_key: $("template-match-key").value.trim(),
      match_value: $("template-match-value").value.trim(),
      title: $("template-title").value.trim(),
      body: $("template-body").value.trim(),
    };
    try {
      await api("/api/templates", { method: "POST", body: payload });
      toast("自定义模板已添加");
      $("template-form").reset();
      await loadState({ fillSettings: true, silent: true });
    } catch (err) {
      toast(err.message, true);
    }
  }

  async function deleteTemplate(id) {
    if (!window.confirm("删除这个自定义模板？")) return;
    try {
      await api("/api/templates/" + encodeURIComponent(id), { method: "DELETE" });
      toast("模板已删除");
      await loadState({ fillSettings: true, silent: true });
    } catch (err) {
      toast(err.message, true);
    }
  }

  function updateStateView(st, options = {}) {
    appState = st;
    $("hook-url").textContent = st.webhook_token
      ? window.location.origin + "/hook/" + st.webhook_token
      : "请先生成 Token";
    applyStats(st.stats || {});
    $("last-error").textContent = st.last_error || "";
    $("last-error-box").classList.toggle("hidden", !st.last_error);
    if (options.fillSettings !== false) fillSettings(st);
    if (activeMessage) updateDrawerButtons();
  }

  async function loadState(options = {}) {
    try {
      const data = await api("/api/state");
      csrf = data.csrf || csrf;
      updateStateView(data, options);
      return data;
    } catch (err) {
      if (!options.silent) toast(err.message, true);
      return null;
    }
  }

  function showPage(page, push = true) {
    const valid = ["overview", "messages", "settings"];
    if (!valid.includes(page)) page = "overview";
    currentPage = page;
    valid.forEach((name) => {
      const section = $("page-" + name);
      section.classList.toggle("hidden", name !== page);
    });
    document.querySelectorAll(".nav-item").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.page === page);
    });
    if (push) history.replaceState(null, "", "#" + page);
    if (page === "messages") loadMessages(true);
    if (page === "overview") loadRecent();
  }

  async function loadRecent() {
    try {
      const data = await api("/api/messages?limit=6&offset=0");
      renderRows($("recent-list"), data.messages || [], true);
    } catch (err) {
      toast(err.message, true);
    }
  }

  function buildMessageQuery() {
    const params = new URLSearchParams();
    params.set("limit", String(pageSize));
    params.set("offset", String(currentOffset));
    const q = $("msg-search").value.trim();
    const status = $("msg-status").value;
    if (q) params.set("q", q);
    if (status) params.set("status", status);
    return params.toString();
  }

  async function loadMessages(reset = false) {
    if (reset) currentOffset = 0;
    try {
      const data = await api("/api/messages?" + buildMessageQuery());
      messageList = data.messages || [];
      currentTotal = Number(data.total || 0);
      renderRows($("message-list"), messageList);
      $("message-empty").classList.toggle("hidden", messageList.length > 0);
      $("msg-count").textContent = "共 " + currentTotal + " 条";
      const pages = Math.max(1, Math.ceil(currentTotal / pageSize));
      const page = Math.floor(currentOffset / pageSize) + 1;
      $("page-label").textContent = page + " / " + pages;
      $("prev-page").disabled = currentOffset <= 0;
      $("next-page").disabled = currentOffset + pageSize >= currentTotal;
    } catch (err) {
      toast(err.message, true);
    }
  }

  async function openMessage(id) {
    try {
      const msg = await api("/api/messages/" + id);
      activeMessage = msg;
      $("drawer-status").textContent = statusText[msg.status] || "未知";
      $("drawer-status").className = "badge " + (msg.status || "skipped");
      $("drawer-subject").textContent = msg.subject || "(无标题)";
      $("drawer-time").textContent = fmtTime(msg.received_at);
      $("drawer-ip").textContent = msg.source_ip || "—";
      renderMessageIP(msg);
      $("drawer-to").textContent = msg.email_to || (appState && appState.smtp && appState.smtp.to) || "未配置";
      $("drawer-template").textContent = msg.template_name || "通用";
      $("drawer-id").textContent = "#" + msg.id;
      $("drawer-body").textContent = msg.body || "（空消息）";
      $("drawer-raw").textContent = prettyRaw(msg.raw_body);
      setRawVisible(false);
      $("drawer-error").textContent = msg.error || "";
      $("drawer-error").classList.toggle("hidden", !msg.error);
      updateDrawerButtons();
      const drawer = $("message-drawer");
      drawer.classList.remove("hidden");
      drawer.setAttribute("aria-hidden", "false");
      document.body.style.overflow = "hidden";
      $("drawer-close").focus();
      scheduleIPRefresh(id);
    } catch (err) {
      toast(err.message, true);
    }
  }

  function renderMessageIP(msg) {
    const pending = !msg.ip_resolved_at;
    $("drawer-location").textContent = msg.ip_location || (pending ? "解析中…" : (msg.ip_error ? "查询失败" : "未解析"));
    $("drawer-location").title = msg.ip_error || "";
    $("drawer-isp").textContent = msg.ip_isp || "—";
  }

  function scheduleIPRefresh(id, attempt = 0) {
    clearTimeout(ipPollTimer);
    if (attempt > 6) return;
    ipPollTimer = setTimeout(async () => {
      if (!activeMessage || activeMessage.id !== Number(id) || $("message-drawer").classList.contains("hidden")) return;
      try {
        const fresh = await api("/api/messages/" + id);
        if (!activeMessage || activeMessage.id !== Number(id)) return;
        activeMessage.ip_location = fresh.ip_location;
        activeMessage.ip_isp = fresh.ip_isp;
        activeMessage.ip_resolved_at = fresh.ip_resolved_at;
        activeMessage.ip_error = fresh.ip_error;
        renderMessageIP(fresh);
        if (!fresh.ip_resolved_at) scheduleIPRefresh(id, attempt + 1);
      } catch (err) {
        scheduleIPRefresh(id, attempt + 1);
      }
    }, 1800);
  }

  function updateDrawerButtons() {
    if (!activeMessage) return;
    const ready = smtpReady(appState && appState.smtp);
    const forward = $("drawer-forward");
    forward.disabled = !ready;
    forward.textContent = ready ? "转发邮件" : "先配置 SMTP";
    $("drawer-skip").disabled = activeMessage.status === "skipped";
  }

  function closeDrawer() {
    $("message-drawer").classList.add("hidden");
    $("message-drawer").setAttribute("aria-hidden", "true");
    document.body.style.overflow = "";
    clearTimeout(ipPollTimer);
    activeMessage = null;
  }

  async function messageAction(action) {
    if (!activeMessage) return;
    const id = activeMessage.id;
    if (action === "delete") {
      if (!window.confirm("删除这条消息？删除后不可恢复。")) return;
    }
    try {
      await api("/api/messages/" + id + (action === "delete" ? "" : "/" + action), {
        method: action === "delete" ? "DELETE" : "POST",
      });
      const labels = { forward: "已加入发送队列", skip: "已标记为跳过", delete: "已删除" };
      toast(labels[action] || "操作完成");
      closeDrawer();
      await loadState({ fillSettings: currentPage !== "settings", silent: true });
      if (currentPage === "messages") await loadMessages(false);
      if (currentPage === "overview") await loadRecent();
    } catch (err) {
      toast(err.message, true);
    }
  }

  async function saveSettings(event) {
    event.preventDefault();
    const btn = $("save-settings");
    const token = $("webhook-token").value.trim();
    if (!/^[A-Za-z0-9_-]{8,64}$/.test(token)) {
      toast("Token 需为 8–64 位字母、数字、下划线或短横线", true);
      $("webhook-token").focus();
      return;
    }
    const payload = {
      webhook_token: token,
      auto_forward: $("auto-forward").checked,
      retention_days: Number($("retention-days").value) || 30,
      real_ip_header: $("real-ip-header").value.trim() || "auto",
      smtp: {
        host: $("smtp-host").value.trim(),
        port: Number($("smtp-port").value) || 587,
        username: $("smtp-username").value.trim(),
        password: $("smtp-password").value,
        from: $("smtp-from").value.trim(),
        to: $("smtp-to").value.trim(),
        auth: $("smtp-auth").value,
      },
    };
    btn.disabled = true;
    const oldText = btn.textContent;
    btn.textContent = "保存中…";
    try {
      await api("/api/settings", { method: "POST", body: payload });
      toast("设置已保存");
      await loadState({ fillSettings: true });
    } catch (err) {
      toast(err.message, true);
    } finally {
      btn.disabled = false;
      btn.textContent = oldText;
    }
  }

  async function testMail() {
    const btn = $("test-mail");
    btn.disabled = true;
    const oldText = btn.textContent;
    btn.textContent = "发送中…";
    try {
      await api("/api/test-mail", { method: "POST" });
      toast("测试邮件已发送，请查收");
    } catch (err) {
      toast(err.message, true);
    } finally {
      btn.disabled = false;
      btn.textContent = oldText;
    }
  }

  async function changePassword(event) {
    event.preventDefault();
    const oldPw = $("old-password").value;
    const newPw = $("new-password").value;
    if (newPw.length < 8) {
      toast("新密码至少 8 位", true);
      return;
    }
    const btn = event.currentTarget.querySelector("button[type=submit]");
    btn.disabled = true;
    try {
      const data = await api("/api/password", {
        method: "POST",
        body: { old_password: oldPw, new_password: newPw },
      });
      if (data.csrf) csrf = data.csrf;
      $("old-password").value = "";
      $("new-password").value = "";
      toast("密码已更新，其他会话已退出");
    } catch (err) {
      toast(err.message, true);
    } finally {
      btn.disabled = false;
    }
  }

  async function copyHook() {
    const value = $("hook-url").textContent.trim();
    if (!value || value === "加载中…") return;
    try {
      await navigator.clipboard.writeText(value);
      toast("Webhook 地址已复制");
    } catch (_) {
      const temp = document.createElement("textarea");
      temp.value = value;
      document.body.appendChild(temp);
      temp.select();
      document.execCommand("copy");
      temp.remove();
      toast("Webhook 地址已复制");
    }
  }

  function bind() {
    document.querySelectorAll(".nav-item").forEach((btn) => {
      btn.addEventListener("click", () => showPage(btn.dataset.page));
    });
    document.querySelectorAll("[data-goto]").forEach((btn) => {
      btn.addEventListener("click", () => showPage(btn.dataset.goto));
    });

    $("copy-hook").addEventListener("click", copyHook);
    $("logout").addEventListener("click", async () => {
      try {
        await api("/api/logout", { method: "POST" });
      } catch (_) {}
      window.location.replace("/login");
    });

    $("settings-form").addEventListener("submit", saveSettings);
    $("template-form").addEventListener("submit", saveTemplate);
    $("template-custom-list").addEventListener("click", (event) => {
      const btn = event.target.closest("[data-template-id]");
      if (btn) deleteTemplate(btn.dataset.templateId);
    });
    $("toggle-raw").addEventListener("click", () => setRawVisible(!rawVisible));
    $("copy-raw").addEventListener("click", async () => {
      const text = $("drawer-raw").textContent || "";
      try {
        await navigator.clipboard.writeText(text);
        toast("原始数据已复制");
      } catch (_) {
        const temp = document.createElement("textarea");
        temp.value = text;
        document.body.appendChild(temp);
        temp.select();
        document.execCommand("copy");
        temp.remove();
        toast("原始数据已复制");
      }
    });
    $("password-form").addEventListener("submit", changePassword);
    $("test-mail").addEventListener("click", testMail);
    $("gen-token").addEventListener("click", () => {
      const chars = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789";
      const bytes = new Uint8Array(24);
      crypto.getRandomValues(bytes);
      let out = "";
      bytes.forEach((b) => { out += chars[b % chars.length]; });
      $("webhook-token").value = out;
      toast("已生成新 Token，记得保存");
    });

    $("msg-refresh").addEventListener("click", () => loadMessages(false));
    $("prev-page").addEventListener("click", () => {
      currentOffset = Math.max(0, currentOffset - pageSize);
      loadMessages(false);
    });
    $("next-page").addEventListener("click", () => {
      if (currentOffset + pageSize < currentTotal) {
        currentOffset += pageSize;
        loadMessages(false);
      }
    });
    $("msg-status").addEventListener("change", () => loadMessages(true));
    $("msg-search").addEventListener("input", () => {
      clearTimeout(searchTimer);
      searchTimer = setTimeout(() => loadMessages(true), 320);
    });

    ["message-list", "recent-list"].forEach((id) => {
      $(id).addEventListener("click", (event) => {
        const row = event.target.closest(".message-row");
        if (row) openMessage(row.dataset.id);
      });
    });

    $("drawer-close").addEventListener("click", closeDrawer);
    $("drawer-mask").addEventListener("click", closeDrawer);
    $("drawer-forward").addEventListener("click", () => messageAction("forward"));
    $("drawer-skip").addEventListener("click", () => messageAction("skip"));
    $("drawer-delete").addEventListener("click", () => messageAction("delete"));
    document.addEventListener("keydown", (event) => {
      if (event.key === "Escape" && activeMessage) closeDrawer();
    });
  }

  async function init() {
    bind();
    const st = await loadState({ fillSettings: true });
    if (!st) return;
    const hash = window.location.hash.replace("#", "");
    showPage(["overview", "messages", "settings"].includes(hash) ? hash : "overview", false);
    setInterval(() => {
      if (!document.hidden) loadState({ silent: true, fillSettings: currentPage !== "settings" });
    }, 15000);
  }

  document.addEventListener("DOMContentLoaded", init);
})();
