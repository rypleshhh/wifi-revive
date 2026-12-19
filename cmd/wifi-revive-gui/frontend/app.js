(function () {
  "use strict";

  const els = {
    pulseTimer: document.getElementById("pulseTimer"),
    statusCard: document.getElementById("statusCard"),
    statusLabel: document.getElementById("statusLabel"),
    statusMessage: document.getElementById("statusMessage"),
    statusMeta: document.getElementById("statusMeta"),
    vpnBadge: document.getElementById("vpnBadge"),
    valSsid: document.getElementById("valSsid"),
    valSignal: document.getElementById("valSignal"),
    valIpv4: document.getElementById("valIpv4"),
    valGateway: document.getElementById("valGateway"),
    valLease: document.getElementById("valLease"),
    valAdapter: document.getElementById("valAdapter"),
    targetSelect: document.getElementById("targetSelect"),
    fixBtn: document.getElementById("fixBtn"),
    ssidsInput: document.getElementById("ssidsInput"),
    profileSelect: document.getElementById("profileSelect"),
    saveSsidsBtn: document.getElementById("saveSsidsBtn"),
    chkAutoFix: document.getElementById("chkAutoFix"),
    chkMinimizeToTray: document.getElementById("chkMinimizeToTray"),
    chkAutoStart: document.getElementById("chkAutoStart"),
    notice: document.getElementById("notice"),
    logsList: document.getElementById("logsList"),
    copyDiagBtn: document.getElementById("copyDiagBtn"),
  };

  let appAPI = null;
  let currentConfig = {
    target_ssids: ["HSE.Student"],
    auto_fix: true,
    minimize_to_tray: true,
    auto_start: false,
  };
  let savedProfiles = [];
  let isFixing = false;
  let noticeTimer = null;
  let ssidsDirty = false;
  let lastTargetOptionsKey = "";
  let lastLogsKey = "";
  let pendingSaves = 0;
  let saveQueue = Promise.resolve();
  let lastPollAt = 0;
  let pollIntervalSec = 2;
  let currentStateName = "";

  function showNotice(text, isError) {
    if (noticeTimer) {
      clearTimeout(noticeTimer);
      noticeTimer = null;
    }
    els.notice.textContent = text;
    els.notice.classList.toggle("is-error", Boolean(isError));
    els.notice.classList.remove("hidden");
    noticeTimer = setTimeout(() => {
      els.notice.classList.add("hidden");
    }, 3500);
  }

  function stateTone(state) {
    if (state === "healthy") return "green";
    if (state === "unhealthy") return "red";
    return "amber";
  }

  function isPulsingState(state) {
    return state === "connecting" || state === "fixing" || state === "waiting_slot";
  }

  function updatePulseTimer() {
    if (!els.pulseTimer) return;
    if (currentStateName === "fixing") {
      els.pulseTimer.textContent = "STATUS: FIXING...";
      return;
    }
    if (!lastPollAt) {
      els.pulseTimer.textContent = "NEXT CHECK: --s";
      return;
    }
    const remMs = lastPollAt + pollIntervalSec * 1000 - Date.now();
    const remSec = Math.max(0, Math.ceil(remMs / 1000));
    els.pulseTimer.textContent = "NEXT CHECK: " + String(remSec).padStart(2, "0") + "s";
  }

  function parseSSIDs(raw) {
    const parts = String(raw || "").split(",");
    const seen = new Set();
    const out = [];
    for (const p of parts) {
      const s = p.trim();
      if (!s || seen.has(s)) continue;
      seen.add(s);
      out.push(s);
    }
    return out;
  }

  function rebuildTargetOptions(targets) {
    const prev = els.targetSelect.value;
    const seen = new Set();
    const list = [];
    for (const s of [...(targets || []), ...savedProfiles]) {
      const trimmed = String(s || "").trim();
      if (!trimmed || seen.has(trimmed)) continue;
      seen.add(trimmed);
      list.push(trimmed);
    }
    if (list.length === 0) {
      list.push("HSE.Student");
    }

    const key = list.join("\u0000");
    if (key === lastTargetOptionsKey) {
      return;
    }
    lastTargetOptionsKey = key;

    els.targetSelect.textContent = "";
    for (const ssid of list) {
      const opt = document.createElement("option");
      opt.value = ssid;
      opt.textContent = ssid;
      els.targetSelect.appendChild(opt);
    }
    if (prev && seen.has(prev)) {
      els.targetSelect.value = prev;
    }
  }

  function rebuildProfileOptions() {
    els.profileSelect.textContent = "";
    const placeholder = document.createElement("option");
    placeholder.value = "";
    placeholder.textContent = savedProfiles.length
      ? "Добавить профиль..."
      : "Профили не найдены";
    els.profileSelect.appendChild(placeholder);

    for (const p of savedProfiles) {
      const opt = document.createElement("option");
      opt.value = p;
      opt.textContent = p;
      els.profileSelect.appendChild(opt);
    }
  }

  function renderLogs(logs) {
    const items = Array.isArray(logs) ? logs : [];
    const key = items
      .map((e) => (e.time || "") + "\t" + (e.level || "") + "\t" + (e.message || ""))
      .join("\n");
    if (key === lastLogsKey && els.logsList.childElementCount > 0) {
      return;
    }
    lastLogsKey = key;

    els.logsList.textContent = "";
    if (items.length === 0) {
      const empty = document.createElement("div");
      empty.className = "log-empty";
      empty.textContent = "[--:--:--] Ожидание событий...";
      els.logsList.appendChild(empty);
      return;
    }
    for (let i = items.length - 1; i >= 0; i--) {
      const entry = items[i];
      const row = document.createElement("div");
      row.className = "log-row";

      const tm = document.createElement("span");
      tm.className = "log-time";
      tm.textContent = entry.time ? "[" + entry.time + "]" : "[--:--:--]";

      const lv = document.createElement("span");
      lv.className = "log-level";
      lv.dataset.level = entry.level || "info";
      lv.textContent = (entry.level || "info").toUpperCase();

      const msg = document.createElement("span");
      msg.className = "log-msg";
      msg.textContent = entry.message || "";

      row.append(tm, lv, msg);
      els.logsList.appendChild(row);
    }
  }

  function renderState(uiState) {
    if (!uiState) return;
    const st = uiState.status || {};
    const cfg = uiState.config || currentConfig;
    currentConfig = cfg;

    currentStateName = st.state || "";
    pollIntervalSec = currentStateName === "waiting_slot" ? 10 : 2;
    lastPollAt = Date.now();
    updatePulseTimer();

    els.statusCard.dataset.tone = stateTone(st.state);
    els.statusCard.classList.toggle("is-pulsing", isPulsingState(st.state));
    els.statusLabel.textContent = st.state_label || "—";
    els.statusMessage.textContent = st.message || "";

    if (st.vpn_active) {
      els.vpnBadge.textContent = st.vpn_name ? "VPN: " + st.vpn_name : "VPN";
      els.vpnBadge.classList.remove("hidden");
    } else {
      els.vpnBadge.classList.add("hidden");
    }

    if (st.fixing && (st.phase || st.attempt > 0)) {
      const parts = [];
      if (st.phase) parts.push("Фаза: " + st.phase);
      if (st.attempt > 0) parts.push("Попытка: " + st.attempt);
      els.statusMeta.textContent = parts.join(" · ");
      els.statusMeta.classList.remove("hidden");
    } else if (st.updated_at) {
      els.statusMeta.textContent = "Обновлено: " + st.updated_at;
      els.statusMeta.classList.remove("hidden");
    } else {
      els.statusMeta.classList.add("hidden");
    }

    els.valSsid.textContent = st.ssid || "—";
    els.valSignal.textContent = st.ssid ? st.signal + "%" : "—";
    els.valIpv4.textContent = st.ipv4 || "—";
    els.valGateway.textContent = st.gateway || "—";
    els.valLease.textContent = st.lease_text || "—";
    els.valAdapter.textContent = st.adapter_name || "—";

    isFixing = Boolean(st.fixing);
    els.fixBtn.textContent = isFixing ? "[ ОСТАНОВИТЬ ]" : "> ПОЧИНИТЬ";
    els.fixBtn.classList.toggle("is-stop", isFixing);

    if (!ssidsDirty) {
      els.ssidsInput.value = (cfg.target_ssids || []).join(", ");
    }
    if (pendingSaves === 0) {
      els.chkAutoFix.checked = Boolean(cfg.auto_fix);
      els.chkMinimizeToTray.checked = Boolean(cfg.minimize_to_tray);
      els.chkAutoStart.checked = Boolean(cfg.auto_start);
    }

    rebuildTargetOptions(cfg.target_ssids);
    renderLogs(uiState.logs);
  }

  function saveConfigPatch(patch, revertFn, okText) {
    pendingSaves += 1;
    const run = async () => {
      const next = Object.assign({}, currentConfig, patch);
      try {
        const saved = await appAPI.SaveConfig(next);
        currentConfig = saved;
        if (okText) showNotice(okText, false);
        return true;
      } catch (err) {
        if (revertFn) revertFn();
        showNotice("Ошибка сохранения: " + err, true);
        return false;
      } finally {
        pendingSaves -= 1;
      }
    };
    const result = saveQueue.then(run, run);
    saveQueue = result.then(() => undefined, () => undefined);
    return result;
  }

  async function waitForWails(timeoutMs) {
    const deadline = Date.now() + timeoutMs;
    while (Date.now() < deadline) {
      if (
        window.go &&
        window.go.main &&
        window.go.main.App &&
        window.runtime &&
        typeof window.runtime.EventsOn === "function"
      ) {
        return window.go.main.App;
      }
      await new Promise((resolve) => setTimeout(resolve, 40));
    }
    return null;
  }

  async function init() {
    appAPI = await waitForWails(5000);
    if (!appAPI) {
      showNotice("Wails runtime не найден", true);
      return;
    }

    window.runtime.EventsOn("wifi:status", renderState);
    setInterval(updatePulseTimer, 250);

    els.fixBtn.addEventListener("click", async () => {
      els.fixBtn.disabled = true;
      try {
        if (isFixing) {
          await appAPI.StopFix();
        } else {
          await appAPI.StartFix(els.targetSelect.value || "");
        }
      } catch (err) {
        showNotice("Ошибка: " + err, true);
      } finally {
        els.fixBtn.disabled = false;
      }
    });

    els.ssidsInput.addEventListener("input", () => {
      ssidsDirty = true;
    });

    els.profileSelect.addEventListener("change", () => {
      const selected = els.profileSelect.value;
      if (!selected) return;
      const list = parseSSIDs(els.ssidsInput.value);
      if (!list.includes(selected)) {
        list.push(selected);
        els.ssidsInput.value = list.join(", ");
        ssidsDirty = true;
      }
      els.profileSelect.value = "";
    });

    els.saveSsidsBtn.addEventListener("click", async () => {
      const list = parseSSIDs(els.ssidsInput.value);
      if (list.length === 0) {
        showNotice("Укажи хотя бы один SSID", true);
        return;
      }
      const ok = await saveConfigPatch({ target_ssids: list }, null, "Список SSID сохранён");
      if (ok) {
        ssidsDirty = false;
        els.ssidsInput.value = (currentConfig.target_ssids || []).join(", ");
        rebuildTargetOptions(currentConfig.target_ssids);
      }
    });

    els.chkAutoFix.addEventListener("change", () => {
      const val = els.chkAutoFix.checked;
      saveConfigPatch(
        { auto_fix: val },
        () => { els.chkAutoFix.checked = !val; },
        null
      );
    });

    els.chkMinimizeToTray.addEventListener("change", () => {
      const val = els.chkMinimizeToTray.checked;
      saveConfigPatch(
        { minimize_to_tray: val },
        () => { els.chkMinimizeToTray.checked = !val; },
        null
      );
    });

    els.chkAutoStart.addEventListener("change", () => {
      const val = els.chkAutoStart.checked;
      saveConfigPatch(
        { auto_start: val },
        () => { els.chkAutoStart.checked = !val; },
        val ? "Автозапуск включён" : "Автозапуск выключен"
      );
    });

    els.copyDiagBtn.addEventListener("click", async () => {
      try {
        await appAPI.CopyDiagnostics();
        showNotice("Диагностика скопирована", false);
      } catch (err) {
        showNotice("Ошибка копирования: " + err, true);
      }
    });

    const [stResult, profResult] = await Promise.allSettled([
      appAPI.GetState(),
      appAPI.GetProfiles(),
    ]);

    if (profResult.status === "fulfilled" && Array.isArray(profResult.value)) {
      savedProfiles = profResult.value;
    }
    rebuildProfileOptions();

    if (stResult.status === "fulfilled") {
      renderState(stResult.value);
    } else {
      showNotice("Не удалось получить статус: " + stResult.reason, true);
    }
  }

  init();
})();
