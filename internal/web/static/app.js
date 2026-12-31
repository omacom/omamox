/* Omamox v1.0 Embedded Web UI
 * Zero external dependencies. Calm, fast, native Omarchy virtualization appliance.
 */
(function () {
  'use strict';

  const ENC = new TextEncoder();

  const SIZE_OPTIONS = [
    { preset: 'small', label: 'Small · 2C / 2G' },
    { preset: 'medium', label: 'Medium · 4C / 4G' },
    { preset: 'large', label: 'Large · 6C / 8G' }
  ];

  const DEFAULT_PRESETS = [
    { name: 'small', vcpus: 2, memory_mb: 2048, disk_gb: 30 },
    { name: 'medium', vcpus: 4, memory_mb: 4096, disk_gb: 50 },
    { name: 'large', vcpus: 6, memory_mb: 8192, disk_gb: 80 }
  ];

  const state = {
    view: 'instances', // instances | vm | settings
    selectedVM: null,
    vmTab: 'terminal', // terminal | screen | settings

    host: null,
    vms: [],
    images: [],
    pullJobs: [],
    dismissedPullIds: new Set(),
    presets: DEFAULT_PRESETS,
    doctor: [],
    doctorBannerDismissed: false,
    sshKey: null,
    tailscale: null,
    authQR: null,
    pool: null,
    recipes: [],
    defaults: {
      isolate_network: false,
      pure_tailscale_ssh: false,
      tailscale_accept_routes: true,
      headless: false,
      default_auto_start: false,
      default_vcpus: 0,
      default_memory_mb: 0,
      default_disk_gb: 0,
      host_mem_reserve_mb: 0,
      host_disk_reserve_gb: 0,
      max_vms: 0,
      snapshot_keep: 0,
      default_cloud_init: ''
    },

    editingTailnetCreds: false,
    pendingOpenNew: false,
    pendingSettingsTarget: null, // 'images' | 'tailnet' | 'ssh' | 'health' | null
    pendingOpenLogs: false,

    gliffCache: Object.create(null),
    snapshotsCache: Object.create(null),
    logsCache: Object.create(null),
    recordingCache: Object.create(null),

    filterQuery: '',
    filterMode: 'all', // all | running | stopped | tiny | full

    // Multi-tab terminals persisted per VM:
    // termStore[vmName] = { initialized, activeId, seq, fontSize, tabs: [...] }
    termStore: Object.create(null),

    // Active VNC session (destroyed on leaving screen tab)
    vnc: {
      vmName: null,
      client: null,
      state: 'disconnected',
      detail: 'Disconnected',
      width: 0,
      height: 0
    },

    auth: {
      required: false,
      authenticated: false,
      locked: false
    },

    eventsWS: null,
    eventsRetryTimer: null,
    eventsRetryMs: 1000,
    eventsConnectedOnce: false,
    dropdownOpen: null
  };

  // ---- Utilities ----
  function esc(str) {
    if (str === null || str === undefined) return '';
    return String(str)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function formatBytes(bytes) {
    if (!bytes || bytes <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    const i = Math.min(units.length - 1, Math.floor(Math.log(bytes) / Math.log(1024)));
    const val = bytes / Math.pow(1024, i);
    return `${val >= 10 || i === 0 ? val.toFixed(0) : val.toFixed(1)} ${units[i]}`;
  }

  function formatCompactBytes(bytes) {
    if (!bytes || bytes <= 0) return '0M';
    const mb = bytes / (1024 * 1024);
    if (mb >= 1024) return `${(mb / 1024).toFixed(1)}G`;
    return `${Math.round(mb)}M`;
  }

  function formatMemoryMB(mb) {
    if (!mb) return '0 MB';
    if (mb >= 1024 && mb % 1024 === 0) return `${mb / 1024} GB`;
    if (mb >= 1024) return `${(mb / 1024).toFixed(1)} GB`;
    return `${mb} MB`;
  }

  function formatRelativeTime(iso) {
    if (!iso) return '—';
    const ts = new Date(iso).getTime();
    if (Number.isNaN(ts)) return '—';
    const diff = Math.max(0, Math.floor((Date.now() - ts) / 1000));
    if (diff < 60) return `${diff}s`;
    if (diff < 3600) return `${Math.floor(diff / 60)}m`;
    if (diff < 86400) return `${Math.floor(diff / 3600)}h ${Math.floor((diff % 3600) / 60)}m`;
    return `${Math.floor(diff / 86400)}d`;
  }

  function formatTimestamp(iso) {
    if (!iso) return '—';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return iso;
    return d.toLocaleString(undefined, {
      month: 'short',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit'
    });
  }

  function vmMode(vm) {
    if (!vm) return 'tiny';
    if (vm.mode === 'full') return 'full';
    if (vm.mode === 'tiny') return 'tiny';
    return vm.tiny_mode === false ? 'full' : 'tiny';
  }

  function formatCompactMemMB(mb) {
    if (!mb) return '0M';
    if (mb >= 1024) return mb % 1024 === 0 ? `${mb / 1024}G` : `${(mb / 1024).toFixed(1)}G`;
    return `${mb}M`;
  }

  function parseNonNegInt(raw) {
    const trimmed = String(raw === undefined || raw === null ? '' : raw).trim();
    if (!trimmed) return 0;
    const n = Number.parseInt(trimmed, 10);
    return Number.isFinite(n) && n > 0 ? n : 0;
  }

  function hasHostSizingDefaults(defs) {
    return Boolean(defs && ((defs.default_vcpus || 0) > 0 || (defs.default_memory_mb || 0) > 0 || (defs.default_disk_gb || 0) > 0));
  }

  function hostSizingDefaultInfo(defs) {
    const fallback = state.presets.find((p) => p.name === 'small') || { vcpus: 2, memory_mb: 2048, disk_gb: 30 };
    const vcpus = (defs && defs.default_vcpus > 0) ? defs.default_vcpus : fallback.vcpus;
    const memoryMB = (defs && defs.default_memory_mb > 0) ? defs.default_memory_mb : fallback.memory_mb;
    const diskGB = (defs && defs.default_disk_gb > 0) ? defs.default_disk_gb : fallback.disk_gb;
    return {
      label: `Host default · ${vcpus}C / ${formatCompactMemMB(memoryMB)}`,
      title: `Host default: ${vcpus} vCPU · ${formatMemoryMB(memoryMB)} · ${diskGB} GB disk`
    };
  }

  function vmSSHCommand(vm) {
    return vm && vm.name ? `ssh omamox-${vm.name}` : '';
  }

  function vmReachableAddr(vm) {
    if (!vm) return '';
    const ts = vmTailscaleTarget(vm);
    if (ts) return ts;
    if (vm.network_mode === 'bridge' && Array.isArray(vm.guest_ips)) {
      const ip = vm.guest_ips.find((addr) => addr && !String(addr).startsWith('10.0.2.'));
      if (ip) return ip;
    }
    return '';
  }

  function vmStorageInfo(vm) {
    if (!vm) return { primary: '—', secondary: '', title: '' };
    if (vm.ephemeral) {
      return {
        primary: 'Ephemeral',
        secondary: 'Deletes on stop',
        title: 'Ephemeral scratch instance — auto-deletes when stopped'
      };
    }
    if (!vm.image && vm.iso && (vm.disk_actual_bytes || 0) < 50 * 1024 * 1024) {
      return {
        primary: 'Live ISO',
        secondary: vm.iso,
        title: `Live ISO (${vm.iso}) — changes are not persisted until installed to disk`
      };
    }
    const used = vm.disk_actual_bytes ? `${formatBytes(vm.disk_actual_bytes)} used` : '';
    return {
      primary: `Persistent · ${vm.disk_gb}G`,
      secondary: used,
      title: used ? `Persistent disk: ${used} of ${vm.disk_gb} GB` : `Persistent ${vm.disk_gb} GB disk`
    };
  }

  function vmTailscaleTarget(vm) {
    if (!vm) return '';
    return (vm.tailscale_dns || vm.tailscale_ip || '').trim();
  }

  function vmTailscaleGliffCmd(vm, gInfo) {
    if (gInfo && gInfo.tailscale_command) return gInfo.tailscale_command;
    const target = vmTailscaleTarget(vm);
    if (!target) return '';
    return `gliff ${(vm && vm.username) || 'omarchy'}@${target}`;
  }

  function formatVMCompute(vm) {
    if (!vm) return '—';
    const isRunning = vm.state === 'running';
    const hasRSS = typeof vm.mem_rss_bytes === 'number' && vm.mem_rss_bytes > 0;
    const hasCPU = typeof vm.cpu_percent === 'number' && vm.cpu_percent > 0;
    if (isRunning && hasRSS) {
      return `${formatCompactBytes(vm.mem_rss_bytes)} RSS · ${(vm.cpu_percent || 0).toFixed(1)}%`;
    }
    if (isRunning && hasCPU) {
      return `${vm.vcpus}C · ${formatMemoryMB(vm.memory_mb)} · ${vm.cpu_percent.toFixed(1)}%`;
    }
    return `${vm.vcpus}C · ${formatMemoryMB(vm.memory_mb)}`;
  }

  function defaultBaseImage() {
    if (state.pool && state.pool.image) {
      const match = state.images.find((i) => i.kind !== 'iso' && i.name === state.pool.image);
      if (match) return match;
    }
    return (
      state.images.find((i) => i.kind !== 'iso' && i.tiny_ready) ||
      state.images.find((i) => i.kind !== 'iso') ||
      null
    );
  }

  function nextSuggestedVMName(prefix = 'tiny') {
    const existing = new Set(state.vms.map((v) => String(v.name || '').toLowerCase()));
    for (let i = 1; i <= 999; i++) {
      const candidate = `${prefix}-${i}`;
      if (!existing.has(candidate)) return candidate;
    }
    return `${prefix}-${Date.now().toString(36).slice(-4)}`;
  }

  function deriveShareTag(hostPath) {
    const cleaned = String(hostPath || '').trim().replace(/\/+$/, '');
    const base = cleaned.split('/').pop() || 'share';
    const slug = base.toLowerCase().replace(/[^a-z0-9_-]/g, '').replace(/^[-_]+/, '');
    return slug || 'share';
  }

  function renderSafeQRSVG(svgStr) {
    if (!svgStr || typeof svgStr !== 'string') return '';
    try {
      const doc = new DOMParser().parseFromString(svgStr, 'image/svg+xml');
      const root = doc.documentElement;
      if (!root || root.nodeName.toLowerCase() !== 'svg' || doc.querySelector('parsererror')) {
        return '';
      }
      root.querySelectorAll('script, foreignObject, iframe, object, embed').forEach((n) => n.remove());
      root.querySelectorAll('*').forEach((el) => {
        for (const attr of Array.from(el.attributes)) {
          if (/^on/i.test(attr.name) || /javascript:/i.test(attr.value)) {
            el.removeAttribute(attr.name);
          }
        }
      });
      return new XMLSerializer().serializeToString(root);
    } catch (_) {
      return '';
    }
  }

  function parseHashUnlock() {
    const h = location.hash || '';
    if (!h.startsWith('#unlock=')) return null;
    const params = new URLSearchParams(h.slice(1));
    const token = (params.get('unlock') || '').trim();
    if (!token) return null;
    const next = (params.get('next') || '').trim().replace(/^#/, '');
    return { token, next };
  }

  function defaultSnapshotName(date = new Date()) {
    const pad = (n) => String(n).padStart(2, '0');
    return `snap-${date.getFullYear()}${pad(date.getMonth() + 1)}${pad(date.getDate())}-${pad(date.getHours())}${pad(date.getMinutes())}${pad(date.getSeconds())}`;
  }

  function wsURL(path) {
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    return `${proto}//${location.host}${path}`;
  }

  async function api(method, path, body, reqOpts = {}) {
    const opts = {
      method,
      credentials: 'same-origin',
      headers: { Accept: 'application/json' }
    };
    if (body !== undefined) {
      opts.headers['Content-Type'] = 'application/json';
      opts.body = JSON.stringify(body);
    } else if (method === 'POST' || method === 'PATCH' || method === 'PUT') {
      opts.headers['Content-Type'] = 'application/json';
    }
    const res = await fetch(path, opts);
    const text = await res.text();
    let json = null;
    try {
      json = text ? JSON.parse(text) : null;
    } catch (_) {
      json = null;
    }
    if (res.status === 401 && !reqOpts.skipAuthLock) {
      enterLockedState('Session expired or authentication required.');
    }
    if (!res.ok) {
      const msg = (json && (json.error || json.message)) || text || `HTTP ${res.status}`;
      const err = new Error(msg);
      err.status = res.status;
      throw err;
    }
    return json;
  }

  function copyToClipboard(text, label = 'Copied to clipboard') {
    if (!text) return;
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(
        () => toast(label, 'success'),
        () => fallbackCopy(text, label)
      );
    } else {
      fallbackCopy(text, label);
    }
  }

  function fallbackCopy(text, label) {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.style.position = 'fixed';
    ta.style.opacity = '0';
    document.body.appendChild(ta);
    ta.select();
    try {
      document.execCommand('copy');
      toast(label, 'success');
    } catch (_) {
      toast('Copy failed — select and copy manually', 'warn');
    }
    ta.remove();
  }

  // ---- Toasts ----
  function toast(message, kind = 'info', duration = 3400) {
    const root = document.getElementById('toast-root');
    if (!root) return;
    const el = document.createElement('div');
    el.className = `toast ${kind}`;
    el.innerHTML = `<span>${esc(message)}</span>`;
    root.appendChild(el);
    setTimeout(() => {
      el.style.opacity = '0';
      el.style.transition = 'opacity 0.2s';
      setTimeout(() => el.remove(), 220);
    }, duration);
  }

  // ---- Dropdowns ----
  function closeDropdown() {
    const root = document.getElementById('dropdown-root');
    if (root) root.innerHTML = '';
    state.dropdownOpen = null;
  }

  function openDropdownMenu(anchorEl, html, onAction, extraClass = '') {
    if (state.dropdownOpen === anchorEl) {
      closeDropdown();
      return;
    }
    closeDropdown();
    state.dropdownOpen = anchorEl;

    const root = document.getElementById('dropdown-root');
    const rect = anchorEl.getBoundingClientRect();
    const menu = document.createElement('div');
    menu.className = extraClass ? `dropdown-menu ${extraClass}` : 'dropdown-menu';
    menu.innerHTML = html;

    root.appendChild(menu);
    const mw = menu.offsetWidth;
    const mh = menu.offsetHeight;
    const left = Math.min(window.innerWidth - mw - 12, Math.max(12, rect.right - mw));
    let top = rect.bottom + 6;
    if (top + mh > window.innerHeight - 12) {
      top = Math.max(12, rect.top - mh - 6);
    }
    menu.style.left = `${left}px`;
    menu.style.top = `${top}px`;

    menu.addEventListener('click', (e) => {
      const btn = e.target.closest('[data-act]');
      if (!btn) return;
      const act = btn.dataset.act;
      closeDropdown();
      onAction(act);
    });
  }

  function openGliffDropdown(anchorEl, vmName) {
    const vm = getVM(vmName);
    const tsGliffCmd = vmTailscaleGliffCmd(vm, state.gliffCache[vmName]);

    openDropdownMenu(
      anchorEl,
      `
        <button type="button" class="dropdown-item" data-act="gliff-normal">
          <div>
            <strong>Control Desktop</strong>
            <span class="sub">Stream native desktop via Gliff</span>
          </div>
          <span class="badge badge-cyan">1-click</span>
        </button>
        <button type="button" class="dropdown-item" data-act="gliff-headless">
          <div>
            <strong>Control Headless</strong>
            <span class="sub">Private virtual display via Gliff</span>
          </div>
        </button>
        <div class="dropdown-sep"></div>
        <button type="button" class="dropdown-item" data-act="copy-gliff">
          <div>
            <strong>Copy Gliff Command</strong>
            <span class="sub mono">gliff omamox-${esc(vmName)}</span>
          </div>
        </button>
        ${tsGliffCmd ? `
          <button type="button" class="dropdown-item" data-act="copy-ts-gliff">
            <div>
              <strong>Copy Tailnet Command</strong>
              <span class="sub mono">${esc(tsGliffCmd)}</span>
            </div>
            <span class="badge badge-tailnet">Tailnet</span>
          </button>
        ` : ''}
        <button type="button" class="dropdown-item" data-act="copy-ssh">
          <div>
            <strong>Copy SSH Command</strong>
            <span class="sub mono">ssh omamox-${esc(vmName)}</span>
          </div>
        </button>
      `,
      async (act) => {
        if (act === 'gliff-normal') {
          await launchGliff(vmName, false);
        } else if (act === 'gliff-headless') {
          await launchGliff(vmName, true);
        } else if (act === 'copy-gliff') {
          const info = await fetchGliffInfo(vmName);
          copyToClipboard((info && info.command) || `gliff omamox-${vmName}`, 'Gliff command copied');
        } else if (act === 'copy-ts-gliff') {
          const info = await fetchGliffInfo(vmName);
          const cmd = vmTailscaleGliffCmd(getVM(vmName), info);
          if (cmd) copyToClipboard(cmd, 'Tailnet Gliff command copied');
        } else if (act === 'copy-ssh') {
          const info = await fetchGliffInfo(vmName);
          copyToClipboard((info && info.ssh_command) || `ssh omamox-${vmName}`, 'SSH command copied');
        }
      }
    );
  }

  function confirmForceStop(vmName) {
    openConfirmModal({
      title: `Force stop "${vmName}"?`,
      message: 'Immediately terminates QEMU like pulling the power cord. Unsaved guest data may be lost.',
      confirmText: 'Force stop',
      danger: true,
      onConfirm: () => vmPowerAction(vmName, 'stop', '?force=true')
    });
  }

  function openVMMoreDropdown(anchorEl, vmName) {
    const vm = getVM(vmName);
    const canForceStop = vm && (vm.state === 'running' || vm.state === 'paused' || vm.state === 'starting' || vm.state === 'stopping');
    openDropdownMenu(
      anchorEl,
      `
        <button type="button" class="dropdown-item" data-act="seal">
          <div>
            <strong>Save as Template</strong>
            <span class="sub">Seal disk into a reusable base image</span>
          </div>
        </button>
        ${canForceStop ? `
          <button type="button" class="dropdown-item dropdown-item-danger" data-act="force-stop">
            <div>
              <strong>Force stop</strong>
              <span class="sub">Immediately power off QEMU</span>
            </div>
          </button>
        ` : ''}
      `,
      (act) => {
        if (act === 'seal') openSealModal(vmName);
        else if (act === 'force-stop') confirmForceStop(vmName);
      },
      'dropdown-compact'
    );
  }

  function toggleRow({ name, id, title, desc, badgeHTML = '', checked = false, disabled = false }) {
    return `
      <label class="toggle-row">
        <span class="toggle-text">
          <span class="toggle-title"><span>${esc(title)}</span>${badgeHTML}</span>
          ${desc ? `<span class="toggle-desc">${esc(desc)}</span>` : ''}
        </span>
        <span class="switch">
          <input type="checkbox"${id ? ` id="${esc(id)}"` : ''} name="${esc(name)}"${checked ? ' checked' : ''}${disabled ? ' disabled' : ''}>
          <span class="switch-slider"></span>
        </span>
      </label>
    `;
  }

  async function withBusyButton(btn, busyLabel, fn, errPrefix = '') {
    const restoreLabel = typeof btn._idleLabel === 'function' ? btn._idleLabel : () => btn.dataset.idleLabel || btn.textContent;
    btn.dataset.idleLabel = btn.textContent;
    btn.disabled = true;
    btn.textContent = busyLabel;
    try {
      await fn();
    } catch (err) {
      toast(errPrefix ? `${errPrefix}: ${err.message}` : err.message, 'error');
      btn.disabled = false;
      btn.textContent = restoreLabel();
    }
  }

  function upsertVM(vm) {
    if (!vm || !vm.name) return;
    const idx = state.vms.findIndex((v) => v.name === vm.name);
    if (idx >= 0) state.vms[idx] = vm;
    else state.vms.push(vm);
  }

  function renderIfActiveTab(vmName, tab) {
    if (state.view === 'vm' && state.selectedVM === vmName && state.vmTab === tab) {
      renderVMTabBody();
    }
  }

  function syncAfterVMChange(vm, prevState = null) {
    renderSidebar();
    const stateChanged = prevState !== null && vm && prevState !== vm.state;
    if (state.view === 'instances') {
      if (document.getElementById('vm-grid-wrap') && state.vms.length > 0) patchInstancesGrid();
      else renderWorkspace();
    } else if (vm && state.view === 'vm' && state.selectedVM === vm.name) {
      if (stateChanged || !document.getElementById('vm-topbar-metric')) {
        renderTopbar();
      } else {
        const metricEl = document.getElementById('vm-topbar-metric');
        if (metricEl) metricEl.textContent = formatVMCompute(vm);
      }
      if (state.vmTab === 'settings' && stateChanged) {
        const form = document.getElementById('cfg-edit-form');
        const snapInput = document.getElementById('snap-name-input');
        const logsOpen = document.getElementById('vm-logs-details')?.open;
        const busy = (form && (form.contains(document.activeElement) || form.dataset.dirty === 'true')) ||
          (snapInput && (document.activeElement === snapInput || snapInput.value.trim() !== '')) ||
          logsOpen;
        if (!busy) renderVMTabBody();
      } else if (state.vmTab === 'screen') {
        patchScreenOverlay(vm);
      }
    } else if (stateChanged) {
      renderTopbar();
    }
  }

  // ---- Data Loading ----
  async function loadAll() {
    const results = await Promise.allSettled([
      api('GET', '/api/v1/host'),
      api('GET', '/api/v1/vms'),
      api('GET', '/api/v1/images'),
      api('GET', '/api/v1/presets'),
      api('GET', '/api/v1/ssh-key'),
      api('GET', '/api/v1/doctor'),
      api('GET', '/api/v1/tailscale'),
      api('GET', '/api/v1/pool'),
      api('GET', '/api/v1/images/pulls'),
      api('GET', '/api/v1/recipes'),
      api('GET', '/api/v1/defaults')
    ]);
    if (state.auth.locked) return;
    if (results[0].status === 'fulfilled' && results[0].value) state.host = results[0].value;
    if (results[1].status === 'fulfilled' && Array.isArray(results[1].value)) state.vms = results[1].value;
    if (results[2].status === 'fulfilled' && Array.isArray(results[2].value)) state.images = results[2].value;
    if (results[3].status === 'fulfilled' && Array.isArray(results[3].value) && results[3].value.length) {
      state.presets = results[3].value;
    }
    if (results[4].status === 'fulfilled' && results[4].value) state.sshKey = results[4].value;
    if (results[5].status === 'fulfilled' && Array.isArray(results[5].value)) state.doctor = results[5].value;
    if (results[6].status === 'fulfilled' && results[6].value) state.tailscale = results[6].value;
    if (results[7].status === 'fulfilled' && results[7].value) state.pool = results[7].value;
    if (results[8].status === 'fulfilled' && Array.isArray(results[8].value)) state.pullJobs = results[8].value;
    if (results[9].status === 'fulfilled' && Array.isArray(results[9].value)) state.recipes = results[9].value;
    if (results[10].status === 'fulfilled' && results[10].value) state.defaults = results[10].value;

    renderSidebar();
    renderTopbar();
    renderWorkspace();

    if (state.pendingOpenNew) {
      state.pendingOpenNew = false;
      openNewVMModal();
    }
  }

  async function refreshVMs(rerender = true) {
    try {
      const vms = await api('GET', '/api/v1/vms');
      if (Array.isArray(vms)) state.vms = vms;
    } catch (_) {}
    if (rerender) {
      renderSidebar();
      renderTopbar();
      if (state.view === 'instances') renderWorkspace();
      else if (state.view === 'vm' && state.vmTab === 'settings') renderVMTabBody();
    }
  }

  async function refreshImages() {
    const results = await Promise.allSettled([
      api('GET', '/api/v1/images'),
      api('GET', '/api/v1/images/pulls')
    ]);
    if (results[0].status === 'fulfilled' && Array.isArray(results[0].value)) state.images = results[0].value;
    if (results[1].status === 'fulfilled' && Array.isArray(results[1].value)) state.pullJobs = results[1].value;
    if (state.view === 'settings') renderWorkspace();
    else if (state.view === 'instances' && state.vms.length === 0) renderWorkspace();
  }

  function upsertPullJob(job) {
    if (!job) return;
    const key = job.id || job.name;
    if (!key) return;
    state.dismissedPullIds.delete(key);
    const idx = state.pullJobs.findIndex((j) => (j.id || j.name) === key);
    const prevStatus = idx >= 0 ? state.pullJobs[idx].status : null;
    if (idx >= 0) state.pullJobs[idx] = job;
    else state.pullJobs.unshift(job);

    if (prevStatus !== 'done' && job.status === 'done') {
      toast(`Downloaded "${job.name}"`, 'success');
      refreshImages();
    } else if (prevStatus !== 'canceled' && job.status === 'canceled') {
      toast(`Canceled download "${job.name}"`, 'info');
    } else if (prevStatus !== 'error' && job.status === 'error') {
      toast(`Pull "${job.name}" failed: ${job.error || 'unknown error'}`, 'error', 5000);
    }
    patchPullJobsUI();
  }

  async function fetchAuthQR() {
    const data = await api('GET', '/api/v1/auth/qr');
    state.authQR = data;
    return data;
  }

  async function refreshDoctor() {
    try {
      const checks = await api('GET', '/api/v1/doctor');
      if (Array.isArray(checks)) state.doctor = checks;
    } catch (_) {}
    if (state.view === 'settings') renderWorkspace();
    else if (state.view === 'instances') renderWorkspace();
  }

  async function refreshTailscale() {
    try {
      const ts = await api('GET', '/api/v1/tailscale');
      if (ts) state.tailscale = ts;
    } catch (_) {}
    if (state.view === 'settings') {
      const form = document.getElementById('ts-config-form');
      const busy = form && (form.contains(document.activeElement) || form.dataset.dirty === 'true');
      if (!busy) renderWorkspace();
    }
  }

  async function refreshSSHKeys() {
    try {
      const info = await api('GET', '/api/v1/ssh-key');
      if (info) state.sshKey = info;
    } catch (_) {}
    if (state.view === 'settings') {
      const form = document.getElementById('ssh-key-add-form');
      const busy = form && (form.contains(document.activeElement) || form.dataset.dirty === 'true');
      if (!busy) renderWorkspace();
    }
  }

  async function refreshPool() {
    try {
      const p = await api('GET', '/api/v1/pool');
      if (p) {
        state.pool = p;
        renderSidebarHostMeter();
        patchStandbyUI();
      }
    } catch (_) {}
    return state.pool;
  }

  async function refreshRecipes() {
    try {
      const list = await api('GET', '/api/v1/recipes');
      if (Array.isArray(list)) state.recipes = list;
    } catch (_) {}
  }

  async function refreshDefaults() {
    try {
      const defs = await api('GET', '/api/v1/defaults');
      if (defs) {
        state.defaults = defs;
        if (state.view === 'settings') {
          const form = document.getElementById('defaults-config-form');
          const busy = form && (form.contains(document.activeElement) || form.dataset.dirty === 'true');
          if (!busy) renderWorkspace();
        }
      }
    } catch (_) {}
  }

  async function fetchRecordingStatus(vmName) {
    try {
      const st = await api('GET', `/api/v1/vms/${encodeURIComponent(vmName)}/record`);
      if (st) {
        state.recordingCache[vmName] = st;
        if (state.view === 'vm' && state.selectedVM === vmName) renderTopbar();
      }
    } catch (_) {}
  }

  async function fetchGliffInfo(vmName) {
    try {
      const info = await api('GET', `/api/v1/vms/${encodeURIComponent(vmName)}/gliff`);
      state.gliffCache[vmName] = info;
      return info;
    } catch (_) {
      return state.gliffCache[vmName] || null;
    }
  }

  async function fetchSnapshots(vmName) {
    try {
      const snaps = await api('GET', `/api/v1/vms/${encodeURIComponent(vmName)}/snapshots`);
      state.snapshotsCache[vmName] = Array.isArray(snaps) ? snaps : [];
      return state.snapshotsCache[vmName];
    } catch (err) {
      toast(`Failed to list snapshots: ${err.message}`, 'error');
      return state.snapshotsCache[vmName] || [];
    }
  }

  async function fetchLogs(vmName) {
    try {
      const res = await api('GET', `/api/v1/vms/${encodeURIComponent(vmName)}/logs`);
      state.logsCache[vmName] = (res && res.logs) || '';
      return state.logsCache[vmName];
    } catch (err) {
      state.logsCache[vmName] = `Error loading logs: ${err.message}`;
      return state.logsCache[vmName];
    }
  }

  function getVM(name) {
    return state.vms.find((v) => v.name === name) || null;
  }

  // ---- Auth / Unlock Overlay ----
  function syncLockButton() {
    const btn = document.getElementById('sidebar-lock-btn');
    if (btn) {
      btn.classList.toggle('hidden', !(state.auth.required && state.auth.authenticated));
    }
  }

  function showAuthOverlay(errMsg = '') {
    state.auth.locked = true;
    const overlay = document.getElementById('auth-overlay');
    const errEl = document.getElementById('auth-error');
    const input = document.getElementById('auth-token-input');
    if (errEl) {
      errEl.textContent = errMsg;
      errEl.classList.toggle('hidden', !errMsg);
    }
    if (overlay) overlay.classList.remove('hidden');
    if (input) {
      input.focus();
      input.select();
    }
  }

  function hideAuthOverlay() {
    state.auth.locked = false;
    const overlay = document.getElementById('auth-overlay');
    const errEl = document.getElementById('auth-error');
    const input = document.getElementById('auth-token-input');
    if (overlay) overlay.classList.add('hidden');
    if (errEl) {
      errEl.textContent = '';
      errEl.classList.add('hidden');
    }
    if (input) {
      input.value = '';
      input.type = 'password';
    }
    const eye = document.getElementById('auth-token-eye');
    if (eye) eye.textContent = 'Show';
  }

  function closeAllTermSockets() {
    for (const vmName of Object.keys(state.termStore)) {
      const store = state.termStore[vmName];
      if (!store || !Array.isArray(store.tabs)) continue;
      for (const tab of store.tabs) {
        if (tab.ws) {
          const ws = tab.ws;
          tab.ws = null;
          tab.status = 'disconnected';
          try { ws.close(); } catch (_) {}
        }
      }
    }
  }

  function enterLockedState(errMsg = '') {
    state.auth.required = true;
    state.auth.authenticated = false;
    state.auth.locked = true;
    state.eventsConnectedOnce = false;
    disconnectEventsWS();
    teardownVNC();
    closeAllTermSockets();
    closeModal();
    closeDropdown();
    setSidebarOpen(false);
    syncLockButton();
    showAuthOverlay(errMsg);
  }

  async function logoutSession() {
    try {
      await api('POST', '/api/v1/auth/logout', undefined, { skipAuthLock: true });
    } catch (_) {}
    enterLockedState();
  }

  function bindPasswordToggle(inputEl, btnEl) {
    if (!inputEl || !btnEl) return;
    btnEl.addEventListener('click', () => {
      const showing = inputEl.type === 'text';
      inputEl.type = showing ? 'password' : 'text';
      btnEl.textContent = showing ? 'Show' : 'Hide';
    });
  }

  function bindAuthUI() {
    const form = document.getElementById('auth-unlock-form');
    const input = document.getElementById('auth-token-input');
    const eyeBtn = document.getElementById('auth-token-eye');
    const errEl = document.getElementById('auth-error');
    const unlockBtn = document.getElementById('auth-unlock-btn');
    const lockBtn = document.getElementById('sidebar-lock-btn');

    bindPasswordToggle(input, eyeBtn);

    if (form && input && unlockBtn) {
      form.addEventListener('submit', async (e) => {
        e.preventDefault();
        const token = input.value.trim();
        if (!token) return;
        if (errEl) {
          errEl.textContent = '';
          errEl.classList.add('hidden');
        }
        unlockBtn.disabled = true;
        unlockBtn.textContent = 'Unlocking...';
        try {
          await api('POST', '/api/v1/auth/login', { token }, { skipAuthLock: true });
          state.auth.authenticated = true;
          state.auth.locked = false;
          hideAuthOverlay();
          syncLockButton();
          startApp();
        } catch (err) {
          const msg = err.status === 401
            ? 'Invalid API token. Run "omamox token" on the host and try again.'
            : (err.message || 'Unlock failed');
          if (errEl) {
            errEl.textContent = msg;
            errEl.classList.remove('hidden');
          }
          input.focus();
          input.select();
        } finally {
          unlockBtn.disabled = false;
          unlockBtn.textContent = 'Unlock';
        }
      });
    }

    if (lockBtn) {
      lockBtn.addEventListener('click', () => logoutSession());
    }
  }

  function startApp() {
    loadAll().then(() => {
      if (state.auth.locked) return;
      loadViewData();
      connectEventsWS();
    });
  }

  // ---- Live Event WebSocket ----
  function disconnectEventsWS() {
    if (state.eventsRetryTimer !== null) {
      clearTimeout(state.eventsRetryTimer);
      state.eventsRetryTimer = null;
    }
    if (state.eventsWS) {
      const ws = state.eventsWS;
      state.eventsWS = null;
      try { ws.close(); } catch (_) {}
    }
    const dot = document.getElementById('events-ws-dot');
    if (dot) {
      dot.className = 'ws-dot';
      dot.title = state.auth.locked ? 'Locked' : 'Event stream disconnected';
    }
  }

  function connectEventsWS() {
    if (state.auth.locked) return;
    disconnectEventsWS();

    const dot = document.getElementById('events-ws-dot');
    if (dot) dot.className = 'ws-dot reconnecting';

    const ws = new WebSocket(wsURL('/api/v1/ws/events'));
    state.eventsWS = ws;

    ws.onopen = () => {
      if (state.eventsWS !== ws || state.auth.locked) return;
      state.eventsRetryMs = 1000;
      if (dot) {
        dot.className = 'ws-dot online';
        dot.title = 'Live event stream connected';
      }
      if (state.eventsConnectedOnce) {
        refreshVMs(true);
        refreshImages();
        refreshPool();
        loadViewData();
      }
      state.eventsConnectedOnce = true;
    };

    ws.onmessage = (ev) => {
      if (state.eventsWS !== ws || state.auth.locked) return;
      let msg;
      try {
        msg = JSON.parse(ev.data);
      } catch (_) {
        return;
      }
      if (!msg || !msg.type) return;

      if (msg.type === 'host.stats' && msg.payload) {
        state.host = msg.payload;
        renderSidebarHostMeter();
        return;
      }

      if (msg.type === 'vm.updated' && msg.payload && msg.payload.name) {
        if (msg.payload.pool_standby) return;
        const prev = getVM(msg.payload.name);
        const prevState = prev ? prev.state : null;
        upsertVM(msg.payload);
        syncAfterVMChange(msg.payload, prevState);
        return;
      }

      if (msg.type === 'vm.deleted') {
        const deletedName = msg.vm || (msg.payload && msg.payload.name);
        if (deletedName) {
          destroyAllTermSessions(deletedName);
          state.vms = state.vms.filter((v) => v.name !== deletedName);
          if (state.view === 'vm' && state.selectedVM === deletedName) {
            navigate('instances');
          } else {
            renderSidebar();
            if (state.view === 'instances') renderWorkspace();
          }
        }
        return;
      }

      if (msg.type === 'image.updated' || msg.type === 'image.deleted') {
        refreshImages();
        return;
      }

      if (msg.type === 'image.pull' && msg.payload) {
        upsertPullJob(msg.payload);
        return;
      }

      if (msg.type === 'tailscale.updated' && msg.payload) {
        state.tailscale = msg.payload;
        state.authQR = null;
        if (state.view === 'settings') {
          const form = document.getElementById('ts-config-form');
          const busy = form && (form.contains(document.activeElement) || form.dataset.dirty === 'true');
          if (!busy) renderWorkspace();
        }
        return;
      }

      if (msg.type === 'sshkeys.updated' && msg.payload) {
        state.sshKey = msg.payload;
        if (state.view === 'settings') {
          const form = document.getElementById('ssh-key-add-form');
          const busy = form && (form.contains(document.activeElement) || form.dataset.dirty === 'true');
          if (!busy) renderWorkspace();
        }
        return;
      }

      if (msg.type === 'pool.updated' && msg.payload) {
        state.pool = msg.payload;
        renderSidebarHostMeter();
        patchStandbyUI();
        return;
      }

      if (msg.type === 'defaults.updated' && msg.payload) {
        state.defaults = msg.payload;
        if (state.view === 'settings') {
          const form = document.getElementById('defaults-config-form');
          const busy = form && (form.contains(document.activeElement) || form.dataset.dirty === 'true');
          if (!busy) renderWorkspace();
        } else if (state.view === 'vm' && state.selectedVM && state.vmTab === 'settings') {
          const form = document.getElementById('cfg-edit-form');
          const snapInput = document.getElementById('snap-name-input');
          const busy = (form && (form.contains(document.activeElement) || form.dataset.dirty === 'true')) ||
            (snapInput && (document.activeElement === snapInput || snapInput.value.trim() !== ''));
          if (!busy) renderVMTabBody();
        }
        return;
      }

      if (msg.type === 'recipe.updated' || msg.type === 'recipe.deleted') {
        refreshRecipes();
        return;
      }

      if (msg.type === 'recording.updated' && msg.payload) {
        const vmName = msg.vm || msg.payload.vm;
        if (vmName) {
          state.recordingCache[vmName] = msg.payload;
          if (state.view === 'vm' && state.selectedVM === vmName) renderTopbar();
        }
      }
    };

    ws.onclose = () => {
      if (state.eventsWS !== ws || state.auth.locked) return;
      state.eventsWS = null;
      if (dot) {
        dot.className = 'ws-dot reconnecting';
        dot.title = 'Reconnecting to event stream...';
      }
      state.eventsRetryTimer = setTimeout(() => {
        state.eventsRetryTimer = null;
        connectEventsWS();
      }, state.eventsRetryMs);
      state.eventsRetryMs = Math.min(8000, Math.floor(state.eventsRetryMs * 1.5));
    };
  }

  // ---- Mobile Sidebar Drawer & Dynamic Viewport ----
  function setSidebarOpen(open) {
    const app = document.getElementById('app');
    if (!app) return;
    const next = !!open;
    app.classList.toggle('sidebar-open', next);
    const btn = document.getElementById('mobile-menu-btn');
    if (btn) btn.setAttribute('aria-expanded', next ? 'true' : 'false');
  }

  function toggleSidebar() {
    const app = document.getElementById('app');
    setSidebarOpen(!(app && app.classList.contains('sidebar-open')));
  }

  function mobileMenuButtonHTML() {
    const open = document.getElementById('app')?.classList.contains('sidebar-open');
    return `
      <button type="button" class="mobile-menu-btn" id="mobile-menu-btn" aria-label="Open navigation" aria-expanded="${open ? 'true' : 'false'}" title="Menu">
        <svg viewBox="0 0 20 20" width="18" height="18" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round">
          <path d="M3 5.5h14M3 10h14M3 14.5h14"/>
        </svg>
      </button>
    `;
  }

  function setupDynamicViewport() {
    if (!window.visualViewport) return;
    let rafId = null;
    const syncViewportHeight = () => {
      rafId = null;
      const vv = window.visualViewport;
      if (!vv) return;
      document.documentElement.style.setProperty('--app-height', `${Math.round(vv.height)}px`);
      if (state.view === 'vm' && state.selectedVM && state.vmTab === 'terminal') {
        const active = getActiveTermTab(state.selectedVM);
        if (active && active.term) active.term.fit();
      }
    };
    const schedule = () => {
      if (rafId === null) rafId = requestAnimationFrame(syncViewportHeight);
    };
    window.visualViewport.addEventListener('resize', schedule);
    window.addEventListener('orientationchange', schedule);
    syncViewportHeight();
  }

  // ---- Navigation & Routing ----
  function normalizeVMTab(tab) {
    if (tab === 'desktop' || tab === 'screen') return 'screen';
    if (tab === 'snapshots' || tab === 'config' || tab === 'logs' || tab === 'settings') return 'settings';
    return 'terminal';
  }

  function navigate(view, vmName = null, vmTab = null, pushHash = true, opts = {}) {
    setSidebarOpen(false);
    closeDropdown();
    if (state.view === 'vm' && (view !== 'vm' || vmName !== state.selectedVM || (vmTab && normalizeVMTab(vmTab) !== state.vmTab))) {
      teardownVNC();
    }

    state.view = view;
    if (opts.settingsTarget) state.pendingSettingsTarget = opts.settingsTarget;
    if (view === 'vm' && vmName) {
      state.selectedVM = vmName;
      const vm = getVM(vmName);
      state.vmTab = vmTab ? normalizeVMTab(vmTab) : (vm && vm.state === 'running' ? 'terminal' : 'settings');
      if (vmTab === 'logs') state.pendingOpenLogs = true;
    } else {
      state.selectedVM = null;
    }

    if (pushHash) {
      const hash =
        view === 'vm' && state.selectedVM
          ? `#vm/${encodeURIComponent(state.selectedVM)}/${state.vmTab}`
          : `#${view}`;
      if (location.hash !== hash) history.replaceState(null, '', hash);
    }

    renderSidebar();
    renderTopbar();
    renderWorkspace();
    loadViewData();
  }

  function loadViewData() {
    if (state.view === 'vm' && state.selectedVM) {
      const targetVM = state.selectedVM;
      fetchRecordingStatus(targetVM);
      if (state.vmTab === 'settings') {
        fetchSnapshots(targetVM).then(() => renderIfActiveTab(targetVM, 'settings'));
        fetchGliffInfo(targetVM);
      } else if (state.vmTab === 'screen') {
        fetchGliffInfo(targetVM);
      }
    } else if (state.view === 'settings') {
      refreshImages();
      refreshTailscale();
      refreshSSHKeys();
      refreshPool();
      refreshDefaults();
      refreshDoctor();
    }
  }

  function applyRoute(rawInput, { allowRedirectHash = true } = {}) {
    const raw = String(rawInput || '').trim().replace(/^#/, '').replace(/^\//, '');
    if (!raw || raw === 'instances') {
      state.view = 'instances';
      state.selectedVM = null;
      return;
    }

    if (raw === 'new') {
      state.view = 'instances';
      state.selectedVM = null;
      state.pendingOpenNew = true;
      if (allowRedirectHash) history.replaceState(null, '', '#instances');
      return;
    }

    if (raw.startsWith('vm=')) {
      const qs = new URLSearchParams(raw);
      const name = qs.get('vm');
      const rawTab = qs.get('tab') || 'terminal';
      if (name) {
        state.view = 'vm';
        state.selectedVM = name;
        state.vmTab = normalizeVMTab(rawTab);
        if (rawTab === 'logs') state.pendingOpenLogs = true;
        return;
      }
    }

    const parts = raw.split('/').filter(Boolean);
    if (parts[0] === 'vm' && parts[1]) {
      const name = decodeURIComponent(parts[1]);
      const rawTab = parts[2] || 'terminal';
      state.view = 'vm';
      state.selectedVM = name;
      state.vmTab = normalizeVMTab(rawTab);
      if (rawTab === 'logs') state.pendingOpenLogs = true;
      return;
    }

    // Backwards-compatible legacy hash routes -> #settings (and scroll to the matching card)
    const legacySettingsMap = {
      settings: null,
      images: 'images',
      tailnet: 'tailnet',
      'ssh-key': 'ssh',
      'ssh-keys': 'ssh',
      doctor: 'health'
    };
    if (Object.prototype.hasOwnProperty.call(legacySettingsMap, parts[0])) {
      state.view = 'settings';
      state.selectedVM = null;
      state.pendingSettingsTarget = legacySettingsMap[parts[0]];
      if (allowRedirectHash && parts[0] !== 'settings') {
        history.replaceState(null, '', '#settings');
      }
      return;
    }

    state.view = 'instances';
    state.selectedVM = null;
  }

  function applyInitialRoute() {
    const raw = (location.hash.replace(/^#/, '') || location.pathname.replace(/^\//, '')).trim();
    applyRoute(raw);
  }

  // ---- 1-Click Scratch Tiny ----
  async function launchScratchTiny(triggerBtn) {
    const baseImg = defaultBaseImage();
    if (!baseImg) {
      toast('Pull or import a base image first in Settings', 'info', 4000);
      navigate('settings', null, null, true, { settingsTarget: 'images' });
      return;
    }

    const run = async () => {
      const t0 = performance.now();
      const created = await api('POST', '/api/v1/vms', {
        ephemeral: true,
        mode: 'tiny',
        preset: 'small',
        image: baseImg.name,
        start_now: true
      });
      const ms = Math.max(1, Math.round(performance.now() - t0));
      upsertVM(created);
      if (created.claimed_from_pool) {
        toast(`⚡ Claimed ${created.name} from warm standby in ${ms}ms`, 'success');
      } else {
        toast(`Launched scratch ${created.name} in ${ms}ms`, 'success');
      }
      navigate('vm', created.name, 'terminal');
      refreshVMs(false);
    };

    if (triggerBtn) await withBusyButton(triggerBtn, '⚡ Launching...', run, 'Scratch Tiny failed');
    else {
      try { await run(); } catch (err) { toast(`Scratch Tiny failed: ${err.message}`, 'error'); }
    }
  }

  // ---- VM Power & Gliff Actions ----
  async function vmPowerAction(vmName, action, query = '') {
    try {
      const prev = getVM(vmName);
      const prevState = prev ? prev.state : null;
      const res = await api('POST', `/api/v1/vms/${encodeURIComponent(vmName)}/${action}${query}`);
      upsertVM(res);
      const verb = {
        start: 'Started',
        stop: query.includes('force=true') ? 'Force stopped' : 'Stopping',
        restart: 'Restarted',
        resume: 'Resumed'
      }[action] || 'Updated';
      toast(`${verb} ${vmName}`, 'success');
      syncAfterVMChange(getVM(vmName), prevState);
    } catch (err) {
      toast(`${action} failed: ${err.message}`, 'error');
    }
  }

  async function launchGliff(vmName, headless = false) {
    try {
      const info = await api('POST', `/api/v1/vms/${encodeURIComponent(vmName)}/gliff`, { headless });
      state.gliffCache[vmName] = info;
      if (info && info.launched) {
        toast(`Launched Control${headless ? ' (Headless)' : ''} for ${vmName} via Gliff`, 'success');
      } else {
        const cmd = headless ? info?.headless_command : info?.command;
        toast(`Gliff binary not detected locally — command copied: ${cmd || `gliff omamox-${vmName}`}`, 'warn', 5000);
        if (cmd) copyToClipboard(cmd, 'Gliff command copied');
      }
    } catch (err) {
      toast(`Control launch failed: ${err.message}`, 'error');
    }
  }

  // ---- Sidebar & Topbar Rendering ----
  function renderSidebar() {
    document.querySelectorAll('.nav-item').forEach((btn) => {
      btn.classList.toggle('active', btn.dataset.view === state.view);
    });

    const settingsBtn = document.getElementById('sidebar-settings-btn');
    if (settingsBtn) settingsBtn.classList.toggle('active', state.view === 'settings');

    const running = state.vms.filter((v) => v.state === 'running').length;
    const vmCountEl = document.getElementById('nav-count-vms');
    if (vmCountEl) vmCountEl.textContent = `${running}/${state.vms.length}`;

    const listEl = document.getElementById('sidebar-vm-list');
    if (listEl) {
      if (state.vms.length === 0) {
        listEl.innerHTML = `<div class="sidebar-empty">No instances yet</div>`;
      } else {
        const sorted = [...state.vms].sort((a, b) => {
          const ar = a.state === 'running' ? 0 : 1;
          const br = b.state === 'running' ? 0 : 1;
          if (ar !== br) return ar - br;
          return a.name.localeCompare(b.name);
        });
        listEl.innerHTML = sorted
          .map((vm) => {
            const m = vmMode(vm);
            const active = state.view === 'vm' && state.selectedVM === vm.name;
            return `
              <button type="button" class="sidebar-vm-item ${active ? 'active' : ''}" data-open-vm="${esc(vm.name)}">
                <span class="status-dot ${esc(vm.state || 'stopped')}"></span>
                <span class="sidebar-vm-name">${esc(vm.name)}</span>
                ${vm.headless ? '<span class="micro-tag headless" title="Headless VM (no virtual display / VNC)">H</span>' : ''}
                ${vm.ephemeral ? '<span class="micro-tag scratch" title="Disposable scratch VM">S</span>' : ''}
                <span class="sidebar-vm-mode">${m === 'tiny' ? 'Tiny' : 'Full'}</span>
              </button>
            `;
          })
          .join('');
      }
    }

    renderSidebarHostMeter();
  }

  function renderSidebarHostMeter() {
    const h = state.host;
    const textEl = document.getElementById('host-meter-text');
    if (textEl && h) {
      const usedGB = (h.mem_used_bytes || 0) / (1024 * 1024 * 1024);
      const totalGB = (h.mem_total_bytes || 0) / (1024 * 1024 * 1024);
      const usedStr = usedGB >= 10 ? usedGB.toFixed(0) : usedGB.toFixed(1);
      const totalStr = totalGB >= 10 ? Math.round(totalGB) : totalGB.toFixed(1);
      textEl.textContent = `RAM ${usedStr} / ${totalStr} GB · ${formatBytes(h.disk_free_bytes)} free`;
      textEl.title = `${h.hostname || 'host'} · ${h.cpu_cores || '—'} cores · load ${typeof h.load_avg_1 === 'number' ? h.load_avg_1.toFixed(2) : '—'}`;
    }

    const warmPill = document.getElementById('sidebar-warm-pill');
    const warmLabel = document.getElementById('sidebar-warm-label');
    if (warmPill && warmLabel) {
      const p = state.pool;
      if (p && p.target > 0) {
        const ready = p.ready || 0;
        const isWarm = ready > 0;
        warmPill.classList.remove('hidden');
        warmPill.classList.toggle('warming', !isWarm);
        const dot = warmPill.querySelector('.status-dot');
        if (dot) dot.className = `status-dot ${isWarm ? 'running' : 'starting'}`;
        warmLabel.textContent = isWarm ? `${ready} Warm` : 'Warming...';
      } else {
        warmPill.classList.add('hidden');
      }
    }
  }

  function renderTopbar() {
    const left = document.getElementById('topbar-left');
    const right = document.getElementById('topbar-right');
    if (!left || !right) return;
    const menuBtn = mobileMenuButtonHTML();

    if (state.view === 'vm' && state.selectedVM) {
      const vm = getVM(state.selectedVM);
      if (!vm) {
        left.innerHTML = `${menuBtn}<button type="button" class="btn btn-ghost btn-sm topbar-back-btn" id="btn-back-instances" aria-label="Back to Instances">←</button><h1 class="page-title mono">${esc(state.selectedVM)}</h1>`;
        right.innerHTML = '';
        return;
      }
      const m = vmMode(vm);
      const isRunning = vm.state === 'running';
      const isPaused = vm.state === 'paused';
      const isStopping = vm.state === 'stopping';
      const isStarting = vm.state === 'starting';
      const isStopped = vm.state === 'stopped' || vm.state === 'error';

      left.innerHTML = `
        ${menuBtn}
        <button type="button" class="btn btn-ghost btn-sm topbar-back-btn" id="btn-back-instances" title="All Instances" aria-label="All Instances">←</button>
        <span class="status-dot ${esc(vm.state)}"></span>
        <h1 class="page-title mono">${esc(vm.name)}</h1>
        <span class="badge badge-${esc(vm.state)}">${esc(vm.state)}</span>
        <span class="badge ${m === 'tiny' ? 'badge-tiny' : 'badge-full'}">${m === 'tiny' ? 'TINY' : 'FULL'}</span>
        ${vm.headless ? '<span class="badge badge-headless" title="Headless VM — no virtual display or VNC (-vga none)">Headless</span>' : ''}
        ${vm.ephemeral ? '<span class="badge badge-scratch" title="Disposable scratch VM — auto-deletes when stopped">SCRATCH</span>' : ''}
        <span class="topbar-live-metric mono hide-mobile" id="vm-topbar-metric" title="Host QEMU RSS memory &amp; CPU (${vm.vcpus} vCPU · ${formatMemoryMB(vm.memory_mb)} allocated)">${esc(formatVMCompute(vm))}</span>
      `;

      const rec = state.recordingCache[vm.name];
      const isRecording = Boolean(rec && rec.active);

      right.innerHTML = `
        ${isRunning ? `
          <button type="button" class="btn btn-gliff btn-sm" data-gliff-menu="${esc(vm.name)}" title="Stream native desktop via Gliff">Control ▾</button>
          ${!vm.headless || isRecording ? `
            <button type="button" class="btn ${isRecording ? 'btn-danger btn-recording-active' : ''} btn-sm" data-vm-record-toggle="${esc(vm.name)}" title="${isRecording ? 'Stop video recording' : 'Record VM display to MP4'}">
              <span class="rec-dot ${isRecording ? 'pulsing' : ''}"></span>${isRecording ? 'Stop Rec' : 'Record'}
            </button>
          ` : ''}
          ${!vm.headless ? `<button type="button" class="btn btn-sm" data-vm-screenshot="${esc(vm.name)}" title="Download live PNG screenshot">Screenshot</button>` : ''}
          <button type="button" class="btn btn-sm" data-vm-act="restart" data-vm="${esc(vm.name)}" title="Reboot guest">Restart</button>
          <button type="button" class="btn btn-warn btn-sm" data-vm-act="stop" data-vm="${esc(vm.name)}" title="Graceful shutdown">Stop</button>
          <button type="button" class="btn btn-ghost btn-sm btn-icon-more" data-vm-more-menu="${esc(vm.name)}" aria-label="More VM actions" title="More VM actions">⋯</button>
        ` : ''}
        ${isStarting || isStopping ? `
          <button type="button" class="btn btn-danger btn-sm" data-vm-act="force-stop" data-vm="${esc(vm.name)}" title="Immediately power off QEMU">Force stop</button>
        ` : ''}
        ${isPaused ? `
          <button type="button" class="btn btn-success btn-sm" data-vm-act="resume" data-vm="${esc(vm.name)}">Resume</button>
          <button type="button" class="btn btn-ghost btn-sm btn-icon-more" data-vm-more-menu="${esc(vm.name)}" aria-label="More VM actions" title="More VM actions">⋯</button>
        ` : ''}
        ${isStopped ? `
          <button type="button" class="btn btn-success btn-sm" data-vm-act="start" data-vm="${esc(vm.name)}">▶ Start</button>
          <button type="button" class="btn btn-ghost btn-sm btn-icon-more" data-vm-more-menu="${esc(vm.name)}" aria-label="More VM actions" title="More VM actions">⋯</button>
        ` : ''}
      `;
      return;
    }

    if (state.view === 'settings') {
      left.innerHTML = `${menuBtn}<h1 class="page-title">Settings</h1>`;
      right.innerHTML = '';
      return;
    }

    left.innerHTML = `${menuBtn}<h1 class="page-title">Instances</h1>`;
    right.innerHTML = `
      <button type="button" class="btn btn-quick btn-sm" id="btn-scratch-tiny" data-action="scratch-tiny" title="Launch a disposable Tiny VM and open Terminal immediately">⚡ Scratch Tiny</button>
      <button type="button" class="btn btn-primary btn-sm" id="btn-new-instance" data-action="new-vm">
        <span>+ New</span>
        <kbd class="kbd">n</kbd>
      </button>
    `;
  }

  // ---- Workspace Router ----
  function renderWorkspace() {
    const ws = document.getElementById('workspace');
    if (!ws) return;

    ws.classList.toggle('workspace-fixed', state.view === 'vm');

    if (state.view === 'instances') renderInstancesView(ws);
    else if (state.view === 'vm') renderVMWorkspace(ws);
    else if (state.view === 'settings') renderSettingsView(ws);
  }

  // ---- Dismissible Doctor Banner (Instances ONLY when !ok) ----
  function renderDoctorBannerHTML() {
    if (state.doctorBannerDismissed) return '';
    const failing = (state.doctor || []).filter((c) => !c.ok);
    if (failing.length === 0) return '';
    const first = failing[0];
    const summary = failing.length === 1
      ? `${first.name}: ${first.detail}`
      : `${failing.length} host checks need attention: ${failing.map((c) => c.name).join(', ')}`;
    return `
      <div class="doctor-banner" id="doctor-fix-banner" role="status">
        <div class="doctor-banner-left">
          <span class="status-dot warn"></span>
          <div class="doctor-banner-text">
            <strong>Host check warning</strong>
            <span class="mono">${esc(summary)}</span>
          </div>
        </div>
        <div class="doctor-banner-actions">
          ${first.fix_hint ? `<button type="button" class="btn btn-xs" id="doctor-banner-copy" data-copy-fix="${esc(first.fix_hint)}">Copy Fix</button>` : ''}
          <button type="button" class="btn btn-xs" id="doctor-banner-details">Details</button>
          <button type="button" class="btn btn-ghost btn-xs" id="doctor-banner-dismiss" aria-label="Dismiss warning" title="Dismiss">✕</button>
        </div>
      </div>
    `;
  }

  function bindDoctorBanner(ws) {
    ws.querySelector('#doctor-banner-copy')?.addEventListener('click', (e) => {
      copyToClipboard(e.currentTarget.dataset.copyFix, 'Fix command copied');
    });
    ws.querySelector('#doctor-banner-details')?.addEventListener('click', () => {
      navigate('settings', null, null, true, { settingsTarget: 'health' });
    });
    ws.querySelector('#doctor-banner-dismiss')?.addEventListener('click', () => {
      state.doctorBannerDismissed = true;
      ws.querySelector('#doctor-fix-banner')?.remove();
    });
  }

  // ---- View 1: Instances ----
  function renderInstancesView(ws) {
    const bannerHTML = renderDoctorBannerHTML();

    if (state.vms.length === 0) {
      const hasBase = Boolean(defaultBaseImage());
      ws.innerHTML = `
        ${bannerHTML}
        <div id="pull-jobs-wrap">${renderPullJobsHTML()}</div>
        <section class="empty-onboarding">
          <div class="onboarding-hero">
            <h2>Ready to launch your first Omarchy instance</h2>
            <p>Spin up lightweight <strong>Omarchy Tiny</strong> (lean headless) or <strong>Full Omarchy</strong> desktop VMs with automatic SSH keys, passwordless auto-login, live snapshots, and 1-click Control via Gliff.</p>
          </div>
          <div class="onboarding-steps">
            <div class="onboarding-step">
              <span class="step-num">Step 01 · Image</span>
              <h3>Pull or Import an Omarchy Cloud Image</h3>
              <p>Pull the pre-built <strong>Omarchy Cloud</strong> base image (<code class="mono">cloud-init</code> + <code class="mono">vkms</code> + <code class="mono">gliff</code>), pull an Omarchy VM/ISO URL, or import a local <code class="mono">.qcow2</code>/<code class="mono">.raw</code>/<code class="mono">.raw.zst</code>.</p>
              <div class="panel-actions">
                <button type="button" class="btn btn-quick btn-sm" data-action="pull-omarchy-cloud">⬇ Pull Omarchy Cloud</button>
                <button type="button" class="btn btn-sm" data-action="pull-image-url">Pull URL</button>
                <button type="button" class="btn btn-sm" data-action="import-image">Import Local</button>
              </div>
            </div>
            <div class="onboarding-step">
              <span class="step-num">Step 02 · Launch</span>
              <h3>Start a Tiny or Full Instance</h3>
              <p>Press <kbd class="kbd">n</kbd> then <kbd class="kbd">Enter</kbd> to launch in seconds, or spin up a disposable Scratch Tiny.</p>
              <div class="panel-actions">
                ${hasBase ? '<button type="button" class="btn btn-quick btn-sm" data-action="scratch-tiny">⚡ Scratch Tiny</button>' : ''}
                <button type="button" class="btn btn-primary btn-sm" data-action="new-vm">+ New</button>
                <button type="button" class="btn btn-sm" data-action="import-vm">Import Archive</button>
              </div>
            </div>
          </div>
        </section>
      `;
      bindDoctorBanner(ws);
      bindPullJobsEvents(ws);
      return;
    }

    const filtered = filteredVMs();

    ws.innerHTML = `
      ${bannerHTML}
      <div class="toolbar-row">
        <div class="search-wrap">
          <svg class="search-icon" viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.8">
            <circle cx="7" cy="7" r="4.8"/><path d="M10.8 10.8L14 14"/>
          </svg>
          <input class="search-input" id="vm-filter-input" type="text" placeholder="Filter instances..." value="${esc(state.filterQuery)}">
          <kbd class="kbd search-kbd">/</kbd>
        </div>
        <div class="toolbar-actions-right">
          <div class="pill-group" id="vm-filter-pills">
            ${['all', 'running', 'stopped', 'tiny', 'full']
              .map((f) => `<button type="button" class="pill-btn ${state.filterMode === f ? 'active' : ''}" data-filter="${f}">${f[0].toUpperCase() + f.slice(1)}</button>`)
              .join('')}
          </div>
          <button type="button" class="btn btn-sm" data-action="import-vm" title="Import a portable .tar.gz VM archive">Import</button>
        </div>
      </div>

      <div id="vm-grid-wrap">
        ${renderInstancesGridInner(filtered)}
      </div>
    `;

    bindDoctorBanner(ws);

    const input = ws.querySelector('#vm-filter-input');
    if (input) {
      input.addEventListener('input', (e) => {
        state.filterQuery = e.target.value;
        patchInstancesGrid();
      });
    }
    ws.querySelectorAll('[data-filter]').forEach((btn) => {
      btn.addEventListener('click', () => {
        state.filterMode = btn.dataset.filter;
        ws.querySelectorAll('[data-filter]').forEach((b) => b.classList.toggle('active', b === btn));
        patchInstancesGrid();
      });
    });
  }

  function filteredVMs() {
    const q = state.filterQuery.trim().toLowerCase();
    return state.vms.filter((vm) => {
      if (q && !vm.name.toLowerCase().includes(q) && !(vm.notes || '').toLowerCase().includes(q)) return false;
      if (state.filterMode === 'running' && vm.state !== 'running') return false;
      if (state.filterMode === 'stopped' && vm.state !== 'stopped') return false;
      if (state.filterMode === 'tiny' && vmMode(vm) !== 'tiny') return false;
      if (state.filterMode === 'full' && vmMode(vm) !== 'full') return false;
      return true;
    });
  }

  function renderInstancesGridInner(filtered) {
    if (filtered.length === 0) {
      return `<div class="panel" style="align-items:center;padding:30px;color:var(--text-secondary)">No instances match your filter.</div>`;
    }
    return `<section class="vm-grid">${filtered.map(renderVMCard).join('')}</section>`;
  }

  function patchInstancesGrid() {
    const wrap = document.getElementById('vm-grid-wrap');
    if (!wrap) return;
    wrap.innerHTML = renderInstancesGridInner(filteredVMs());
  }

  function renderVMCard(vm) {
    const m = vmMode(vm);
    const isRunning = vm.state === 'running';
    const isPaused = vm.state === 'paused';
    const hasRSS = isRunning && typeof vm.mem_rss_bytes === 'number' && vm.mem_rss_bytes > 0;
    const hasCPU = isRunning && typeof vm.cpu_percent === 'number' && vm.cpu_percent > 0;
    const computeLabel = hasRSS ? 'Host RAM' : 'Compute';
    const computeVal = hasRSS
      ? `${formatCompactBytes(vm.mem_rss_bytes)} / ${formatCompactMemMB(vm.memory_mb)}`
      : `${vm.vcpus}C · ${formatMemoryMB(vm.memory_mb)}`;
    const computeSub = hasRSS
      ? `${(vm.cpu_percent || 0).toFixed(1)}% CPU · ${vm.vcpus} vCPU`
      : (hasCPU ? `${vm.cpu_percent.toFixed(1)}% CPU` : '');
    const computeTitle = hasRSS
      ? `Host QEMU RSS: ${formatCompactBytes(vm.mem_rss_bytes)} of ${formatMemoryMB(vm.memory_mb)} allocated · ${vm.vcpus} vCPU`
      : `${vm.vcpus} vCPU · ${formatMemoryMB(vm.memory_mb)}`;

    const storage = vmStorageInfo(vm);
    const sshCmd = vmSSHCommand(vm);
    const reachableAddr = vmReachableAddr(vm);

    return `
      <article class="vm-card">
        <div class="vm-card-head">
          <div class="vm-title-wrap" data-open-vm="${esc(vm.name)}">
            <span class="status-dot ${esc(vm.state || 'stopped')}"></span>
            <span class="vm-name">${esc(vm.name)}</span>
          </div>
          <div class="vm-badges">
            ${vm.ephemeral ? '<span class="badge badge-scratch" title="Disposable scratch VM — auto-deletes when stopped">SCRATCH</span>' : ''}
            ${vm.headless ? '<span class="badge badge-headless" title="Headless VM — no virtual display or VNC (-vga none)">Headless</span>' : ''}
            ${vm.tailscale_ip ? `<span class="badge badge-tailnet" title="${esc(vm.tailscale_dns || vm.tailscale_ip)}">Tailnet</span>` : ''}
            <span class="badge ${m === 'tiny' ? 'badge-tiny' : 'badge-full'}">${m === 'tiny' ? 'TINY' : 'FULL'}</span>
            <span class="badge badge-${esc(vm.state || 'stopped')}">${esc(vm.state || 'stopped')}</span>
          </div>
        </div>

        <div class="vm-specs">
          <div class="spec-cell spec-cell-compute">
            <span class="spec-k">${computeLabel}</span>
            <span class="spec-v" title="${esc(computeTitle)}">${esc(computeVal)}</span>
            ${computeSub ? `<span class="spec-sub">${esc(computeSub)}</span>` : ''}
          </div>
          <div class="spec-cell">
            <span class="spec-k">Storage</span>
            <span class="spec-v" title="${esc(storage.title)}">${esc(storage.primary)}</span>
            ${storage.secondary ? `<span class="spec-sub" title="${esc(storage.title)}">${esc(storage.secondary)}</span>` : ''}
          </div>
          <div class="spec-cell">
            <span class="spec-k">Connect</span>
            <span class="spec-v">
              <button type="button" class="copy-inline mono" data-copy-text="${esc(sshCmd)}" data-copy-label="SSH command copied" title="Click to copy: ${esc(sshCmd)}">${esc(sshCmd)}</button>
            </span>
            ${reachableAddr ? `<span class="spec-sub"><button type="button" class="copy-inline mono" data-copy-text="${esc(reachableAddr)}" data-copy-label="Address copied" title="Click to copy: ${esc(reachableAddr)}">${esc(reachableAddr)}</button></span>` : ''}
          </div>
        </div>

        <div class="vm-meta-row">
          <span class="mono" style="color:var(--text-secondary)">
            ${esc(vm.username || 'omarchy')} · ${esc(vm.image || (vm.iso ? vm.iso : 'blank disk'))}
          </span>
          <span class="mono" style="color:var(--text-muted)">
            ${isRunning && vm.started_at ? `up ${formatRelativeTime(vm.started_at)}` : (vm.preset || 'custom')}
          </span>
        </div>

        ${vm.last_error ? `<div class="vm-error-banner">${esc(vm.last_error)}</div>` : ''}

        <div class="vm-card-actions">
          <div class="vm-card-actions-left">
            ${isRunning ? `
              <button type="button" class="btn btn-primary btn-sm" data-open-vm="${esc(vm.name)}" data-open-tab="terminal">&gt;_ Terminal</button>
              <button type="button" class="btn btn-gliff btn-sm" data-gliff-menu="${esc(vm.name)}" title="Stream native desktop via Gliff">Control ▾</button>
            ` : isPaused ? `
              <button type="button" class="btn btn-success btn-sm" data-vm-act="resume" data-vm="${esc(vm.name)}">▶ Resume</button>
              <button type="button" class="btn btn-sm" data-open-vm="${esc(vm.name)}" data-open-tab="settings">Settings</button>
            ` : `
              <button type="button" class="btn btn-success btn-sm" data-vm-act="start" data-vm="${esc(vm.name)}">▶ Start</button>
              <button type="button" class="btn btn-ghost btn-sm" data-open-vm="${esc(vm.name)}" data-open-tab="settings">Settings</button>
            `}
          </div>
          <div class="vm-card-actions-right">
            ${isRunning ? `
              <button type="button" class="btn btn-ghost btn-sm" data-open-vm="${esc(vm.name)}" data-open-tab="screen">Screen</button>
              <button type="button" class="btn btn-ghost btn-sm" data-vm-act="stop" data-vm="${esc(vm.name)}">Stop</button>
            ` : ''}
          </div>
        </div>
      </article>
    `;
  }

  // ---- View 2: VM Workspace (3 Tabs: Terminal | Screen | Settings) ----
  function renderVMWorkspace(ws) {
    const vm = getVM(state.selectedVM);
    if (!vm) {
      ws.innerHTML = `<div class="panel">Instance <code class="mono">${esc(state.selectedVM)}</code> not found.</div>`;
      return;
    }

    const tabs = [
      { id: 'terminal', label: 'Terminal' },
      { id: 'screen', label: 'Screen' },
      { id: 'settings', label: 'Settings' }
    ];
    const sshCmd = vmSSHCommand(vm);
    const reachableAddr = vmReachableAddr(vm);

    ws.innerHTML = `
      <div class="vm-workspace">
        <div class="vm-subnav">
          <div class="tab-bar">
            ${tabs
              .map((t) => `<button type="button" class="tab-btn ${state.vmTab === t.id ? 'active' : ''}" data-vm-tab="${t.id}">${t.label}</button>`)
              .join('')}
          </div>
          <div class="vm-subnav-addr mono">
            <button type="button" class="copy-inline mono" data-copy-text="${esc(sshCmd)}" data-copy-label="SSH command copied" title="Click to copy: ${esc(sshCmd)}">${esc(sshCmd)}</button>
            ${reachableAddr ? `<span class="vm-subnav-sep">·</span><button type="button" class="copy-inline mono" data-copy-text="${esc(reachableAddr)}" data-copy-label="Address copied" title="Click to copy: ${esc(reachableAddr)}">${esc(reachableAddr)}</button>` : ''}
          </div>
        </div>
        <div class="vm-tab-body ${state.vmTab === 'terminal' || state.vmTab === 'screen' ? 'no-scroll' : ''}" id="vm-tab-body"></div>
      </div>
    `;

    ws.querySelectorAll('[data-vm-tab]').forEach((btn) => {
      btn.addEventListener('click', () => navigate('vm', vm.name, btn.dataset.vmTab));
    });

    renderVMTabBody();
  }

  function renderVMTabBody() {
    const body = document.getElementById('vm-tab-body');
    const vm = getVM(state.selectedVM);
    if (!body || !vm) return;

    if (state.vmTab === 'terminal') renderTerminalTab(body, vm);
    else if (state.vmTab === 'screen') renderScreenTab(body, vm);
    else renderVMSettingsTab(body, vm);
  }

  // ---- VM Tab 1: Terminal (ONE clean slim header bar!) ----
  function getTermStore(vmName) {
    if (!state.termStore[vmName]) {
      state.termStore[vmName] = {
        initialized: false,
        activeId: null,
        seq: 0,
        fontSize: window.innerWidth <= 768 ? 12 : 13.5,
        tabs: []
      };
    }
    return state.termStore[vmName];
  }

  function createTermTab(vmName, mode = 'ssh') {
    const store = getTermStore(vmName);
    store.initialized = true;
    store.seq++;
    const id = `t-${vmName}-${store.seq}`;
    const hostEl = document.createElement('div');
    hostEl.className = 'term-canvas-host';

    const tab = {
      id,
      vmName,
      mode,
      title: mode === 'ssh' ? `SSH #${store.seq}` : `Serial #${store.seq}`,
      status: 'disconnected',
      cols: 100,
      rows: 30,
      ws: null,
      term: null,
      hostEl
    };

    const term = new window.OmamoxTerminal(hostEl, {
      fontSize: store.fontSize,
      allowOsc52: false,
      onData: (data) => {
        if (tab.ws && tab.ws.readyState === WebSocket.OPEN) {
          tab.ws.send(ENC.encode(data));
        }
      },
      onResize: (cols, rows) => {
        tab.cols = cols;
        tab.rows = rows;
        if (tab.ws && tab.ws.readyState === WebSocket.OPEN) {
          tab.ws.send(JSON.stringify({ type: 'resize', cols, rows }));
        }
      },
      onTitle: (title) => {
        if (title && title.trim()) {
          tab.dynamicTitle = title.trim().slice(0, 24);
          renderTermTabsList(vmName);
        }
      },
      onCopy: () => {
        toast('Copied selection', 'success', 1500);
      },
      onModifierChange: ({ ctrl }) => {
        const ctrlBtn = document.getElementById('term-softkey-ctrl');
        if (ctrlBtn) {
          ctrlBtn.classList.toggle('active', !!ctrl);
          ctrlBtn.setAttribute('aria-pressed', ctrl ? 'true' : 'false');
        }
      }
    });

    tab.term = term;
    store.tabs.push(tab);
    store.activeId = id;
    connectTermTab(tab);
    return tab;
  }

  function connectTermTab(tab, opts = {}) {
    if (tab.ws) {
      const oldWs = tab.ws;
      tab.ws = null;
      try { oldWs.close(); } catch (_) {}
    }

    let clearReconnectBanner = !!opts.reconnect;
    if (tab.term) {
      tab.term.reset();
      if (clearReconnectBanner) {
        tab.term.writeln('\x1b[38;2;122;162;247m● Reconnecting...\x1b[0m');
      }
    }

    const vm = getVM(tab.vmName);
    tab.status = 'connecting';
    renderTermTabsList(tab.vmName);

    if (vm && vm.state !== 'running' && vm.state !== 'starting') {
      tab.status = 'disconnected';
      tab.term.writeln(`\x1b[38;2;224;175;104m● Instance "${tab.vmName}" is currently ${vm.state}.\x1b[0m`);
      tab.term.writeln('\x1b[38;2;137;147;184m  Start the instance, then click Reconnect.\x1b[0m');
      renderTermTabsList(tab.vmName);
      return;
    }

    const url = wsURL(
      `/api/v1/vms/${encodeURIComponent(tab.vmName)}/ws/terminal?mode=${encodeURIComponent(tab.mode)}&cols=${tab.cols}&rows=${tab.rows}`
    );
    const ws = new WebSocket(url);
    ws.binaryType = 'arraybuffer';
    tab.ws = ws;

    const flushReconnectBanner = (showReconnected) => {
      if (!clearReconnectBanner || !tab.term) return;
      clearReconnectBanner = false;
      tab.term.reset();
      if (showReconnected) {
        tab.term.writeln('\x1b[38;2;158;206;106m● Reconnected\x1b[0m');
      }
    };

    const markReady = () => {
      tab.status = 'connected';
      if (tab.mode === 'serial') flushReconnectBanner(true);
      renderTermTabsList(tab.vmName);
      if (window.innerWidth > 768 && state.selectedVM === tab.vmName && state.vmTab === 'terminal') {
        tab.term.focus();
      }
    };

    ws.onopen = () => {
      if (tab.ws !== ws) return;
      ws.send(JSON.stringify({ type: 'resize', cols: tab.cols, rows: tab.rows }));
      if (tab.mode === 'serial') {
        markReady();
      } else {
        tab.status = 'connecting';
        renderTermTabsList(tab.vmName);
      }
    };

    ws.onmessage = (ev) => {
      if (tab.ws !== ws) return;
      if (ev.data instanceof ArrayBuffer) {
        flushReconnectBanner(false);
        tab.term.write(new Uint8Array(ev.data));
      } else if (typeof ev.data === 'string') {
        if (ev.data.startsWith('{')) {
          try {
            const ctrl = JSON.parse(ev.data);
            if (ctrl && ctrl.type === 'ready') {
              markReady();
              return;
            }
          } catch (_) {}
        }
        flushReconnectBanner(false);
        tab.term.write(ev.data);
      }
    };

    ws.onerror = () => {
      if (tab.ws !== ws) return;
      tab.status = 'error';
      renderTermTabsList(tab.vmName);
    };

    ws.onclose = () => {
      if (tab.ws !== ws) return;
      tab.ws = null;
      tab.status = 'disconnected';
      tab.term.writeln('\r\n\x1b[38;2;247;118;142m● Connection closed.\x1b[0m \x1b[38;2;137;147;184mClick Reconnect, or use Serial Rescue if SSH is unreachable.\x1b[0m');
      renderTermTabsList(tab.vmName);
    };
  }

  function closeTermTab(vmName, tabId) {
    const store = getTermStore(vmName);
    const idx = store.tabs.findIndex((t) => t.id === tabId);
    if (idx < 0) return;
    const [tab] = store.tabs.splice(idx, 1);
    if (tab.ws) {
      const ws = tab.ws;
      tab.ws = null;
      try { ws.close(); } catch (_) {}
    }
    if (tab.term) tab.term.destroy();
    if (store.activeId === tabId) {
      store.activeId = store.tabs.length > 0 ? store.tabs[Math.max(0, idx - 1)].id : null;
    }
    if (state.view === 'vm' && state.selectedVM === vmName && state.vmTab === 'terminal') {
      mountActiveTermTab(vmName);
    }
  }

  function destroyAllTermSessions(vmName) {
    const store = state.termStore[vmName];
    if (store) {
      for (const tab of store.tabs) {
        if (tab.ws) {
          const ws = tab.ws;
          tab.ws = null;
          try { ws.close(); } catch (_) {}
        }
        if (tab.term) tab.term.destroy();
      }
      delete state.termStore[vmName];
    }
    delete state.gliffCache[vmName];
    delete state.snapshotsCache[vmName];
    delete state.logsCache[vmName];
  }

  function getActiveTermTab(vmName) {
    const store = getTermStore(vmName);
    return store.tabs.find((t) => t.id === store.activeId) || store.tabs[0] || null;
  }

  function renderTerminalTab(body, vm) {
    const store = getTermStore(vm.name);
    if (!store.initialized) {
      store.initialized = true;
      if (store.tabs.length === 0) {
        createTermTab(vm.name, 'ssh');
      }
    }

    body.innerHTML = `
      <div class="term-shell" id="term-shell">
        <div class="term-header">
          <div class="term-header-left">
            <div class="term-tabs-list" id="term-tabs-list"></div>
            <button type="button" class="btn btn-xs" id="term-add-ssh" title="Open new SSH terminal tab">+</button>
            <button type="button" class="btn btn-ghost btn-xs" id="term-add-serial" title="Fallback serial console (ttyS0) when SSH is unreachable" hidden>Serial Rescue</button>
          </div>
          <div class="term-header-right">
            <button type="button" class="btn btn-ghost btn-xs term-reconnect-btn" id="term-reconnect-btn" title="Reconnect active terminal" aria-label="Reconnect active terminal">
              <svg class="btn-svg-icon" viewBox="0 0 16 16" width="13" height="13" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <path d="M13.2 8a5.2 5.2 0 1 1-1.45-3.6L13.5 6"/>
                <path d="M13.5 2.5V6H10"/>
              </svg>
              <span class="hide-mobile">Reconnect</span>
            </button>
            <button type="button" class="btn btn-xs" id="term-snap-btn" title="Save live VM RAM + disk snapshot">Snapshot VM</button>
          </div>
        </div>

        <div class="term-viewport" id="term-viewport"></div>

        <div class="term-softkeys-wrap">
          <div class="term-softkeys" id="term-softkeys" aria-label="Terminal touch keys">
            <button type="button" class="softkey-btn softkey-kbd" id="term-softkey-kbd" title="Show virtual keyboard" aria-label="Show keyboard">⌨</button>
            <button type="button" class="softkey-btn" data-softkey="Escape">ESC</button>
            <button type="button" class="softkey-btn" data-softkey="Tab">TAB</button>
            <button type="button" class="softkey-btn" id="term-softkey-ctrl" data-softmod="ctrl" aria-pressed="false">CTRL</button>
            <button type="button" class="softkey-btn" data-softkey="ArrowUp" aria-label="Up arrow">↑</button>
            <button type="button" class="softkey-btn" data-softkey="ArrowDown" aria-label="Down arrow">↓</button>
            <button type="button" class="softkey-btn" data-softkey="ArrowLeft" aria-label="Left arrow">←</button>
            <button type="button" class="softkey-btn" data-softkey="ArrowRight" aria-label="Right arrow">→</button>
            <button type="button" class="softkey-btn" data-softkey="|">|</button>
            <button type="button" class="softkey-btn" data-softkey="/">/</button>
            <button type="button" class="softkey-btn" data-softkey="~">~</button>
            <button type="button" class="softkey-btn softkey-danger" data-softkey="Ctrl+C">^C</button>
            <button type="button" class="softkey-btn" data-softkey="Ctrl+D">^D</button>
          </div>
        </div>
      </div>
    `;

    body.querySelector('#term-add-ssh').addEventListener('click', () => {
      createTermTab(vm.name, 'ssh');
      mountActiveTermTab(vm.name);
    });
    body.querySelector('#term-add-serial').addEventListener('click', () => {
      const existingSerial = store.tabs.find((t) => t.mode === 'serial');
      if (existingSerial) {
        store.activeId = existingSerial.id;
      } else {
        createTermTab(vm.name, 'serial');
      }
      mountActiveTermTab(vm.name);
    });
    body.querySelector('#term-reconnect-btn').addEventListener('click', () => {
      const active = getActiveTermTab(vm.name);
      if (active) connectTermTab(active, { reconnect: true });
    });
    body.querySelector('#term-snap-btn').addEventListener('click', async (e) => {
      const btn = e.currentTarget;
      const snapName = defaultSnapshotName();
      const payload = { name: snapName };
      if (vm.headless) payload.disk_only = true;
      const keep = parseNonNegInt(state.defaults && state.defaults.snapshot_keep);
      if (keep > 0) payload.keep = keep;
      btn.disabled = true;
      btn.textContent = 'Saving...';
      try {
        await api('POST', `/api/v1/vms/${encodeURIComponent(vm.name)}/snapshots`, payload);
        toast(`Snapshot "${snapName}" saved`, 'success');
        fetchSnapshots(vm.name);
      } catch (err) {
        toast(`Snapshot failed: ${err.message}`, 'error');
      } finally {
        btn.disabled = false;
        btn.textContent = 'Snapshot VM';
      }
    });

    // Mobile touch soft-key bar handlers
    const softkeysBar = body.querySelector('#term-softkeys');
    if (softkeysBar) {
      const syncSoftkeysFade = () => {
        const overflow = softkeysBar.scrollWidth > softkeysBar.clientWidth + 2;
        softkeysBar.classList.toggle('fade-left', overflow && softkeysBar.scrollLeft > 4);
        softkeysBar.classList.toggle('fade-right', overflow && softkeysBar.scrollLeft + softkeysBar.clientWidth < softkeysBar.scrollWidth - 4);
      };
      softkeysBar.addEventListener('scroll', syncSoftkeysFade, { passive: true });
      if (typeof ResizeObserver !== 'undefined') {
        new ResizeObserver(syncSoftkeysFade).observe(softkeysBar);
      }
      requestAnimationFrame(syncSoftkeysFade);

      softkeysBar.addEventListener('mousedown', (e) => {
        if (!e.target.closest('#term-softkey-kbd')) e.preventDefault();
      });
      softkeysBar.querySelector('#term-softkey-kbd')?.addEventListener('click', () => {
        const active = getActiveTermTab(vm.name);
        if (active && active.term) active.term.focusKeyboard();
      });
      softkeysBar.querySelector('#term-softkey-ctrl')?.addEventListener('click', () => {
        const active = getActiveTermTab(vm.name);
        if (active && active.term) {
          active.term.toggleCtrlModifier();
          active.term.focus();
        }
      });
      softkeysBar.querySelectorAll('[data-softkey]').forEach((btn) => {
        btn.addEventListener('click', () => {
          const active = getActiveTermTab(vm.name);
          if (active && active.term) {
            active.term.sendKey(btn.dataset.softkey);
            active.term.focus();
          }
        });
      });
    }

    mountActiveTermTab(vm.name);
  }

  function renderTermTabsList(vmName) {
    const list = document.getElementById('term-tabs-list');
    if (!list || state.selectedVM !== vmName) return;
    const store = getTermStore(vmName);
    list.innerHTML = store.tabs
      .map((t) => {
        const dotClass = t.status === 'connected' ? 'running' : t.status === 'connecting' ? 'starting' : t.status === 'error' ? 'error' : 'stopped';
        return `
          <div class="term-tab ${t.id === store.activeId ? 'active' : ''}" data-select-ttab="${esc(t.id)}">
            <span class="status-dot ${dotClass}"></span>
            <span>${esc(t.dynamicTitle || t.title)}</span>
            <button type="button" class="term-tab-close" data-close-ttab="${esc(t.id)}" title="Close tab">×</button>
          </div>
        `;
      })
      .join('');

    list.querySelectorAll('[data-select-ttab]').forEach((el) => {
      el.addEventListener('click', (e) => {
        if (e.target.closest('[data-close-ttab]')) return;
        store.activeId = el.dataset.selectTtab;
        mountActiveTermTab(vmName);
      });
    });
    list.querySelectorAll('[data-close-ttab]').forEach((btn) => {
      btn.addEventListener('click', (e) => {
        e.stopPropagation();
        closeTermTab(vmName, btn.dataset.closeTtab);
      });
    });

    const reconBtn = document.getElementById('term-reconnect-btn');
    if (reconBtn) reconBtn.disabled = store.tabs.length === 0;

    const serialBtn = document.getElementById('term-add-serial');
    if (serialBtn) {
      const active = getActiveTermTab(vmName);
      const vm = getVM(vmName);
      const vmLive = vm && (vm.state === 'running' || vm.state === 'starting');
      const sshFailed = active && active.mode === 'ssh' && (active.status === 'error' || active.status === 'disconnected');
      serialBtn.hidden = !(vmLive && sshFailed);
    }
  }

  function mountActiveTermTab(vmName) {
    const viewport = document.getElementById('term-viewport');
    if (!viewport) return;
    const active = getActiveTermTab(vmName);
    viewport.innerHTML = '';
    renderTermTabsList(vmName);
    if (!active) {
      viewport.innerHTML = `
        <div class="term-empty-state">
          <div class="term-empty-icon">&gt;_</div>
          <div class="term-empty-title">No active terminal sessions</div>
          <div class="term-empty-sub">Open a managed SSH terminal for <code class="mono">${esc(vmName)}</code>.</div>
          <div class="term-empty-actions">
            <button type="button" class="btn btn-primary btn-sm" id="term-empty-ssh">+ New Terminal</button>
            <button type="button" class="btn btn-ghost btn-sm" id="term-empty-serial" title="Fallback serial console (ttyS0) when SSH is unreachable">Serial Rescue</button>
          </div>
        </div>
      `;
      viewport.querySelector('#term-empty-ssh')?.addEventListener('click', () => {
        createTermTab(vmName, 'ssh');
        mountActiveTermTab(vmName);
      });
      viewport.querySelector('#term-empty-serial')?.addEventListener('click', () => {
        createTermTab(vmName, 'serial');
        mountActiveTermTab(vmName);
      });
      return;
    }
    viewport.appendChild(active.hostEl);
    const ctrlBtn = document.getElementById('term-softkey-ctrl');
    if (ctrlBtn) {
      const ctrlOn = !!(active.term && active.term.ctrlModifier);
      ctrlBtn.classList.toggle('active', ctrlOn);
      ctrlBtn.setAttribute('aria-pressed', ctrlOn ? 'true' : 'false');
    }
    requestAnimationFrame(() => {
      active.term.fit();
      if (window.innerWidth > 768) active.term.focus();
    });
  }

  // ---- VM Tab 2: Screen (Full-bleed VNC + ONE compact toolbar) ----
  function renderScreenTab(body, vm) {
    if (vm.headless) {
      teardownVNC();
      body.innerHTML = `
        <div class="vnc-card" id="vnc-card">
          <div class="term-empty-state">
            <div class="term-empty-icon">&gt;_</div>
            <div class="term-empty-title">Headless VM — no virtual display (-vga none). Use Terminal or Serial Console.</div>
            <div class="term-empty-sub">This instance runs without a virtual GPU or VNC framebuffer to minimize overhead.</div>
            <div class="term-empty-actions">
              <button type="button" class="btn btn-primary btn-sm" id="vnc-headless-term">&gt;_ Terminal</button>
              <button type="button" class="btn btn-sm" id="vnc-headless-serial">Serial Console</button>
            </div>
          </div>
        </div>
      `;
      body.querySelector('#vnc-headless-term')?.addEventListener('click', () => {
        navigate('vm', vm.name, 'terminal');
      });
      body.querySelector('#vnc-headless-serial')?.addEventListener('click', () => {
        const store = getTermStore(vm.name);
        const existingSerial = store.tabs.find((t) => t.mode === 'serial');
        if (existingSerial) store.activeId = existingSerial.id;
        else createTermTab(vm.name, 'serial');
        navigate('vm', vm.name, 'terminal');
      });
      return;
    }

    const isRunning = vm.state === 'running';

    body.innerHTML = `
      <div class="vnc-card" id="vnc-card">
        <div class="vnc-toolbar">
          <div class="vnc-toolbar-group">
            <span class="status-dot muted" id="vnc-status-dot"></span>
            <span class="mono" style="font-size:12px;color:var(--text-secondary)" id="vnc-status-text">${isRunning ? 'Connecting...' : 'Stopped'}</span>
          </div>
          <div class="vnc-toolbar-group">
            <button type="button" class="btn btn-gliff btn-xs" id="vnc-gliff-btn" title="Stream native desktop via Gliff" ${!isRunning ? 'disabled' : ''}>Control</button>
            <button type="button" class="btn btn-ghost btn-xs mono" data-vnc-combo="super-space" title="Omarchy App Launcher">Super+Space</button>
            <button type="button" class="btn btn-ghost btn-xs mono" data-vnc-combo="super-ret" title="Open Terminal">Super+Return</button>
            <button type="button" class="btn btn-ghost btn-xs mono" data-vnc-combo="cad" title="Send Ctrl+Alt+Del">Ctrl+Alt+Del</button>
            <button type="button" class="btn btn-xs" id="vnc-fs-btn">Fullscreen</button>
            <button type="button" class="btn btn-xs" id="vnc-connect-btn" ${!isRunning ? 'disabled' : ''}>Disconnect</button>
          </div>
        </div>

        <div class="vnc-stage" id="vnc-stage">
          <canvas id="vnc-canvas"></canvas>
          <div class="vnc-overlay" id="vnc-overlay">
            <div style="font-size:14px;color:var(--text-strong)" id="vnc-overlay-title">
              ${isRunning ? 'Connecting to QEMU VNC...' : 'Instance is stopped'}
            </div>
            <div style="font-size:12.5px" id="vnc-overlay-sub">
              ${isRunning ? 'Live VNC screen for ISO install, early boot, or browser viewing.' : 'Start the instance to view its screen or launch Control.'}
            </div>
          </div>
        </div>
      </div>
    `;

    body.querySelector('#vnc-gliff-btn').addEventListener('click', () => launchGliff(vm.name, false));

    const combos = {
      'super-space': [0xffeb, 0x0020],
      'super-ret': [0xffeb, 0xff0d],
      cad: [0xffe3, 0xffe9, 0xffff]
    };
    body.querySelectorAll('[data-vnc-combo]').forEach((btn) => {
      btn.addEventListener('click', () => {
        if (state.vnc.client && state.vnc.state === 'connected') {
          state.vnc.client.sendCombo(combos[btn.dataset.vncCombo]);
          document.getElementById('vnc-canvas')?.focus();
        } else {
          toast('VNC is not connected', 'warn');
        }
      });
    });

    body.querySelector('#vnc-fs-btn').addEventListener('click', () => {
      const card = document.getElementById('vnc-card');
      if (!card) return;
      if (document.fullscreenElement) document.exitFullscreen().catch(() => {});
      else card.requestFullscreen?.().catch(() => {});
    });

    body.querySelector('#vnc-connect-btn').addEventListener('click', () => {
      if (state.vnc.state === 'connected' || state.vnc.state === 'connecting') {
        teardownVNC();
      } else {
        connectVNC(vm.name);
      }
    });

    if (isRunning) {
      connectVNC(vm.name);
    }
  }

  function patchScreenOverlay(vm) {
    if (!vm || vm.headless) return;
    const isRunning = vm.state === 'running';
    ['vnc-gliff-btn', 'vnc-connect-btn'].forEach((id) => {
      const el = document.getElementById(id);
      if (el) el.disabled = !isRunning;
    });
    if (!isRunning && state.vnc.client) {
      teardownVNC();
    }
    const ovTitle = document.getElementById('vnc-overlay-title');
    const ovSub = document.getElementById('vnc-overlay-sub');
    if (ovTitle && state.vnc.state === 'disconnected') {
      ovTitle.textContent = isRunning ? 'Disconnected' : 'Instance is stopped';
    }
    if (ovSub && state.vnc.state === 'disconnected') {
      ovSub.textContent = isRunning
        ? 'Click Connect to view the live QEMU VNC screen.'
        : 'Start the instance to view its screen or launch Control.';
    }
  }

  function connectVNC(vmName) {
    teardownVNC();
    const canvas = document.getElementById('vnc-canvas');
    if (!canvas) return;
    state.vnc.vmName = vmName;

    const syncScreenLabel = (st, msg) => {
      const txt = document.getElementById('vnc-status-text');
      if (!txt) return;
      if (st === 'connected') {
        txt.textContent = state.vnc.width && state.vnc.height
          ? `${vmName} · ${state.vnc.width}×${state.vnc.height}`
          : vmName;
      } else {
        txt.textContent = msg || st;
      }
    };

    const client = new window.OmamoxRFB(canvas, {
      onState: (st, msg) => {
        state.vnc.state = st;
        state.vnc.detail = msg;
        const dot = document.getElementById('vnc-status-dot');
        const ov = document.getElementById('vnc-overlay');
        const ovTitle = document.getElementById('vnc-overlay-title');
        const btn = document.getElementById('vnc-connect-btn');

        if (dot) dot.className = `status-dot ${st === 'connected' ? 'running' : st === 'error' ? 'error' : st === 'disconnected' ? 'stopped' : 'starting'}`;
        syncScreenLabel(st, msg);
        if (btn) btn.textContent = st === 'connected' || st === 'connecting' ? 'Disconnect' : 'Connect';
        if (ov) ov.classList.toggle('hidden', st === 'connected');
        if (ovTitle && st !== 'connected') ovTitle.textContent = msg || 'VNC Disconnected';
      },
      onResize: (w, h) => {
        state.vnc.width = w;
        state.vnc.height = h;
        if (state.vnc.state === 'connected') syncScreenLabel('connected', '');
      },
      onClipboard: () => {}
    });

    state.vnc.client = client;
    client.connect(wsURL(`/api/v1/vms/${encodeURIComponent(vmName)}/ws/vnc`));
  }

  function teardownVNC() {
    if (state.vnc.client) {
      state.vnc.client.destroy();
      state.vnc.client = null;
    }
    state.vnc.state = 'disconnected';
    state.vnc.width = 0;
    state.vnc.height = 0;
  }

  // ---- VM Tab 3: Settings (Snapshots + Configuration & Actions + Boot & QEMU Logs drawer) ----
  function renderVMSettingsTab(body, vm) {
    const m = vmMode(vm);
    const isStopped = vm.state === 'stopped' || vm.state === 'error';
    const isLive = vm.state === 'running' || vm.state === 'paused';
    const snaps = state.snapshotsCache[vm.name] || [];
    const snapshotKeep = parseNonNegInt(state.defaults && state.defaults.snapshot_keep);
    const showPrune = snapshotKeep > 0 && snaps.length > snapshotKeep;
    const defaultSnap = defaultSnapshotName();
    const sshCmd = vmSSHCommand(vm);
    const reachableAddr = vmReachableAddr(vm);
    const tsSummary = vm.tailscale_ip
      ? `${vm.tailscale_ip}${vm.tailscale_dns ? ` (${vm.tailscale_dns})` : ''}`
      : (vm.tailscale ? 'Enrolling on boot' : '');
    const networkSummary = tsSummary
      ? `Tailnet · ${tsSummary}`
      : (vm.network_mode === 'bridge' && reachableAddr ? `Bridge · ${reachableAddr}` : `User NAT${vm.ssh_port ? ` (host :${vm.ssh_port})` : ''}`);
    const hwLockAttr = !isStopped ? 'disabled title="Stop instance to change hardware"' : '';
    const openLogsNow = state.pendingOpenLogs;
    state.pendingOpenLogs = false;

    body.innerHTML = `
      <div class="settings-stack">
        <!-- 1. Snapshots -->
        <section class="panel">
          <div class="panel-head">
            <div>
              <h3 class="panel-title">Snapshots (${snaps.length})</h3>
              <p class="panel-sub">${isLive ? 'Live RAM + Disk snapshots via QMP for instant rollback.' : 'Fast offline qcow2 disk snapshots.'}</p>
            </div>
            <div class="panel-actions">
              ${showPrune ? `<button type="button" class="btn btn-warn btn-xs" id="snap-prune-btn" title="Delete oldest snapshots so at most ${snapshotKeep} remain">Prune to ${snapshotKeep}</button>` : ''}
              <span class="badge ${isLive ? 'badge-cyan' : 'badge-muted'}">${isLive ? 'Live RAM + Disk' : 'Offline Disk'}</span>
              <button type="button" class="btn btn-ghost btn-xs" id="snap-refresh-btn" title="Refresh snapshots">↻</button>
            </div>
          </div>

          <form id="snap-create-form" class="input-row snap-create-row">
            <input class="input mono" id="snap-name-input" type="text" placeholder="${esc(defaultSnap)}" value="">
            <label class="inline-check" title="Capture disk state only (quiesced via guest agent when running; skips RAM dump)">
              <input type="checkbox" id="snap-disk-only" name="disk_only"${vm.headless ? ' checked' : ''}>
              <span>Disk only</span>
            </label>
            <button type="submit" class="btn btn-primary btn-sm" id="snap-create-btn">+ Snapshot</button>
          </form>

          ${snaps.length === 0
            ? `<div style="padding:10px 0;color:var(--text-muted);font-size:12.5px">No snapshots yet.</div>`
            : `
              <div class="table-scroll">
                <table class="data-table">
                  <thead>
                    <tr>
                      <th>Name</th>
                      <th>Type</th>
                      <th>Size</th>
                      <th>Created</th>
                      <th style="text-align:right">Actions</th>
                    </tr>
                  </thead>
                  <tbody>
                    ${snaps.map((s) => `
                      <tr>
                        <td class="mono" style="font-weight:600;color:var(--text-strong)">${esc(s.name)}</td>
                        <td><span class="badge ${s.has_ram ? 'badge-cyan' : 'badge-muted'}">${s.has_ram ? 'RAM + Disk' : 'Disk'}</span></td>
                        <td class="mono">${esc(s.vm_size || '0 B')}</td>
                        <td class="mono" style="color:var(--text-secondary)">${formatTimestamp(s.created_at)}</td>
                        <td style="text-align:right">
                          <div style="display:inline-flex;gap:6px">
                            <button type="button" class="btn btn-xs" data-snap-restore="${esc(s.name)}">Restore</button>
                            <button type="button" class="btn btn-xs" data-snap-branch="${esc(s.name)}" ${isStopped ? 'title="Create a new instance branched from this snapshot"' : 'disabled title="Stop instance to branch from a snapshot"'}>Branch</button>
                            <button type="button" class="btn btn-danger btn-xs" data-snap-delete="${esc(s.name)}">Delete</button>
                          </div>
                        </td>
                      </tr>
                    `).join('')}
                  </tbody>
                </table>
              </div>
            `}
        </section>

        <!-- 2. Configuration & Actions -->
        <section class="panel">
          <div class="panel-head">
            <div>
              <h3 class="panel-title">Configuration &amp; Actions</h3>
              <p class="panel-sub">${isStopped ? 'Adjust hardware, mode, auto-start, or notes.' : 'Auto-Start and Notes can be edited live while running.'}</p>
            </div>
            ${vm.ephemeral ? '<span class="badge badge-scratch" title="Disposable scratch VM — auto-deletes when stopped">Disposable Scratch</span>' : ''}
          </div>

          <div class="kv-list">
            <span class="kv-k">Name</span>
            <span class="kv-v mono">${esc(vm.name)}</span>
            <span class="kv-k">SSH</span>
            <span class="kv-v mono" style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
              <button type="button" class="copy-inline mono" data-copy-text="${esc(sshCmd)}" data-copy-label="SSH command copied" title="Click to copy: ${esc(sshCmd)}">${esc(sshCmd)}</button>
              <button type="button" class="btn btn-ghost btn-xs" data-copy-text="${esc(sshCmd)}" data-copy-label="SSH command copied">Copy</button>
            </span>
            <span class="kv-k">Network</span>
            <span class="kv-v mono">${esc(networkSummary)}</span>
            <span class="kv-k">Source</span>
            <span class="kv-v mono">${esc(vm.image || (vm.iso ? `ISO: ${vm.iso}` : 'Blank disk'))} · ${esc(vm.username || 'omarchy')}${vm.passwordless_login ? ' (autologin)' : ''}</span>
            ${(vm.shares && vm.shares.length) ? `
              <span class="kv-k">Shares</span>
              <span class="kv-v mono">${vm.shares.map((s) => `${esc(s.tag)} → ${esc(s.host_path)}`).join(', ')}</span>
            ` : ''}
            ${(vm.port_forwards && vm.port_forwards.length) ? `
              <span class="kv-k">Ports</span>
              <span class="kv-v mono">${vm.port_forwards.map((p) => `${esc(p.protocol || 'tcp')} :${p.host_port}→:${p.guest_port}`).join(', ')}</span>
            ` : ''}
          </div>

          <div class="section-divider"></div>

          <form id="cfg-edit-form" class="form-stack">
            <div class="form-grid-4">
              <div class="field">
                <label>Mode</label>
                <select class="select" name="mode" ${hwLockAttr}>
                  <option value="tiny" ${m === 'tiny' ? 'selected' : ''}>Omarchy Tiny</option>
                  <option value="full" ${m === 'full' ? 'selected' : ''}>Full Omarchy</option>
                </select>
              </div>
              <div class="field">
                <label>vCPUs</label>
                <input class="input mono" type="number" name="vcpus" min="1" max="64" value="${vm.vcpus}" ${hwLockAttr}>
              </div>
              <div class="field">
                <label>Memory (MB)</label>
                <input class="input mono" type="number" name="memory_mb" min="512" step="256" value="${vm.memory_mb}" ${hwLockAttr}>
              </div>
              <div class="field">
                <label>Disk (GB)</label>
                <input class="input mono" type="number" name="disk_gb" min="${vm.disk_gb || 4}" max="2048" value="${vm.disk_gb}" ${hwLockAttr}>
              </div>
            </div>
            ${!isStopped ? '<div class="hint-text">Stop instance to change hardware.</div>' : ''}

            <div class="form-grid-2">
              ${toggleRow({ name: 'passwordless_login', title: 'Passwordless Auto-Login', desc: `Auto-login ${vm.username || 'omarchy'} on boot`, checked: !!vm.passwordless_login, disabled: !isStopped })}
              ${toggleRow({ name: 'auto_start', title: 'Auto-Start with Daemon', desc: 'Boot when Omamox starts', checked: !!vm.auto_start })}
            </div>
            ${toggleRow({ id: 'cfg-headless', name: 'headless', title: 'Headless (no virtual display / VNC)', desc: 'Run with -vga none (Tiny mode only)', checked: m === 'tiny' && !!vm.headless, disabled: !isStopped || m === 'full' })}

            <div class="field">
              <label>Notes</label>
              <textarea class="textarea" name="notes" rows="2" placeholder="Optional notes...">${esc(vm.notes || '')}</textarea>
            </div>

            <div style="display:flex;justify-content:flex-end">
              <button type="submit" class="btn btn-primary btn-sm" id="cfg-save-btn" disabled>Save Changes</button>
            </div>
          </form>

          <div class="section-divider"></div>

          <div class="panel-actions" style="justify-content:space-between">
            <div class="panel-actions">
              <button type="button" class="btn btn-sm" id="cfg-clone-btn" ${!isStopped ? 'disabled title="Stop instance to clone"' : 'title="Create an independent copy of this instance"'}>Clone</button>
              <button type="button" class="btn btn-sm" id="cfg-seal-btn" title="${isStopped ? 'Seal into a reusable base image' : 'Auto-prep, stop, and seal into a reusable base image'}">Seal as Base</button>
              <button type="button" class="btn btn-sm" id="cfg-export-btn" ${!isStopped ? 'disabled title="Stop instance to export"' : 'title="Download portable .tar.gz archive"'}>Export (.tar.gz)</button>
            </div>
            <button type="button" class="btn btn-danger btn-sm" id="cfg-delete-btn">Delete</button>
          </div>
          ${!isStopped ? '<div class="hint-text">Stop instance to clone or export.</div>' : ''}
        </section>

        <!-- 3. Collapsible Boot & QEMU Logs Drawer -->
        <details class="disclosure" id="vm-logs-details" ${openLogsNow ? 'open' : ''}>
          <summary>
            <span><span class="disclosure-caret">▸</span> Boot &amp; QEMU Logs</span>
            <span class="hint-text mono">qemu.log</span>
          </summary>
          <div class="disclosure-body">
            <div class="panel-actions" style="justify-content:flex-end">
              <button type="button" class="btn btn-ghost btn-xs" id="logs-copy-btn">Copy</button>
              <button type="button" class="btn btn-xs" id="logs-refresh-btn">↻ Refresh</button>
            </div>
            <pre class="log-viewer" id="logs-pre">${esc(state.logsCache[vm.name] || 'Opening logs...')}</pre>
          </div>
        </details>
      </div>
    `;

    // Snapshot handlers
    body.querySelector('#snap-create-form').addEventListener('submit', (e) => {
      e.preventDefault();
      const name = body.querySelector('#snap-name-input').value.trim() || defaultSnapshotName();
      const diskOnly = Boolean(body.querySelector('#snap-disk-only')?.checked);
      const keep = parseNonNegInt(state.defaults && state.defaults.snapshot_keep);
      const payload = { name };
      if (diskOnly) payload.disk_only = true;
      if (keep > 0) payload.keep = keep;
      withBusyButton(body.querySelector('#snap-create-btn'), 'Saving...', async () => {
        await api('POST', `/api/v1/vms/${encodeURIComponent(vm.name)}/snapshots`, payload);
        toast(`Snapshot "${name}" created`, 'success');
        await fetchSnapshots(vm.name);
        renderIfActiveTab(vm.name, 'settings');
      }, 'Snapshot failed');
    });

    body.querySelector('#snap-prune-btn')?.addEventListener('click', (e) => {
      const btn = e.currentTarget;
      const keep = parseNonNegInt(state.defaults && state.defaults.snapshot_keep);
      if (keep < 1) return;
      withBusyButton(btn, 'Pruning...', async () => {
        const res = await api('POST', `/api/v1/vms/${encodeURIComponent(vm.name)}/snapshots/prune`, { keep });
        const deleted = Array.isArray(res && res.deleted) ? res.deleted.length : 0;
        toast(deleted > 0 ? `Pruned ${deleted} snapshot${deleted === 1 ? '' : 's'}, keeping ${keep}` : `No snapshots to prune (keeping ${keep})`, 'success');
        await fetchSnapshots(vm.name);
        renderIfActiveTab(vm.name, 'settings');
      }, 'Prune failed');
    });

    body.querySelector('#snap-refresh-btn').addEventListener('click', async () => {
      await fetchSnapshots(vm.name);
      renderIfActiveTab(vm.name, 'settings');
    });

    body.querySelectorAll('[data-snap-branch]').forEach((btn) => {
      btn.addEventListener('click', () => {
        if (!btn.disabled) openCloneModal(vm.name, btn.dataset.snapBranch);
      });
    });

    body.querySelectorAll('[data-snap-restore]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const snapName = btn.dataset.snapRestore;
        openConfirmModal({
          title: `Restore snapshot "${snapName}"?`,
          message: `Current state of "${vm.name}" will revert to snapshot "${snapName}". Changes since this snapshot will be lost.`,
          confirmText: 'Restore',
          onConfirm: async () => {
            await api('POST', `/api/v1/vms/${encodeURIComponent(vm.name)}/snapshots/${encodeURIComponent(snapName)}/restore`);
            toast(`Restored snapshot "${snapName}"`, 'success');
            await fetchSnapshots(vm.name);
            renderIfActiveTab(vm.name, 'settings');
          }
        });
      });
    });

    body.querySelectorAll('[data-snap-delete]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const snapName = btn.dataset.snapDelete;
        openConfirmModal({
          title: `Delete snapshot "${snapName}"?`,
          message: `Permanently deletes snapshot "${snapName}" from "${vm.name}".`,
          confirmText: 'Delete',
          danger: true,
          onConfirm: async () => {
            await api('DELETE', `/api/v1/vms/${encodeURIComponent(vm.name)}/snapshots/${encodeURIComponent(snapName)}`);
            toast(`Deleted snapshot "${snapName}"`, 'success');
            await fetchSnapshots(vm.name);
            renderIfActiveTab(vm.name, 'settings');
          }
        });
      });
    });

    // Config & action handlers
    body.querySelector('#cfg-clone-btn').addEventListener('click', () => {
      if (isStopped) openCloneModal(vm.name);
    });
    body.querySelector('#cfg-seal-btn').addEventListener('click', () => openSealModal(vm.name));
    body.querySelector('#cfg-export-btn').addEventListener('click', () => {
      if (!isStopped) return;
      const link = document.createElement('a');
      link.href = `/api/v1/vms/${encodeURIComponent(vm.name)}/export`;
      link.download = `${vm.name}.omamox.tar.gz`;
      document.body.appendChild(link);
      link.click();
      link.remove();
      toast(`Downloading ${vm.name}.omamox.tar.gz...`, 'info');
    });
    body.querySelector('#cfg-delete-btn').addEventListener('click', () => {
      openConfirmModal({
        title: `Delete instance "${vm.name}"?`,
        message: 'Stops the VM if running and permanently deletes its disk, seed ISO, and snapshots.',
        confirmText: 'Delete Instance',
        danger: true,
        onConfirm: async () => {
          await api('DELETE', `/api/v1/vms/${encodeURIComponent(vm.name)}?force=true`);
          destroyAllTermSessions(vm.name);
          toast(`Deleted ${vm.name}`, 'success');
          await refreshVMs(false);
          navigate('instances');
        }
      });
    });

    const editForm = body.querySelector('#cfg-edit-form');
    const saveBtn = body.querySelector('#cfg-save-btn');
    const cfgModeSelect = editForm.elements.mode;
    const cfgHeadlessInput = body.querySelector('#cfg-headless');
    if (cfgModeSelect && cfgHeadlessInput && isStopped) {
      cfgModeSelect.addEventListener('change', () => {
        const isFull = cfgModeSelect.value === 'full';
        if (isFull) cfgHeadlessInput.checked = false;
        cfgHeadlessInput.disabled = isFull;
      });
    }
    const buildConfigPatch = () => {
      const fd = new FormData(editForm);
      const payload = {};
      const nextAutoStart = editForm.elements.auto_start.checked;
      if (nextAutoStart !== !!vm.auto_start) payload.auto_start = nextAutoStart;
      const nextNotes = String(fd.get('notes') || '');
      if (nextNotes !== String(vm.notes || '')) payload.notes = nextNotes;

      if (isStopped) {
        const modeVal = fd.get('mode');
        if (modeVal && modeVal !== m) {
          payload.mode = modeVal;
          payload.tiny_mode = modeVal === 'tiny';
        }
        const vcpusVal = parseInt(fd.get('vcpus'), 10);
        if (!Number.isNaN(vcpusVal) && vcpusVal !== vm.vcpus) payload.vcpus = vcpusVal;
        const memVal = parseInt(fd.get('memory_mb'), 10);
        if (!Number.isNaN(memVal) && memVal !== vm.memory_mb) payload.memory_mb = memVal;
        const diskVal = parseInt(fd.get('disk_gb'), 10);
        if (!Number.isNaN(diskVal) && diskVal !== vm.disk_gb) payload.disk_gb = diskVal;
        const nextPwless = editForm.elements.passwordless_login.checked;
        if (nextPwless !== !!vm.passwordless_login) payload.passwordless_login = nextPwless;
        if (cfgHeadlessInput) {
          const nextHeadless = modeVal !== 'full' && cfgHeadlessInput.checked;
          if (nextHeadless !== !!vm.headless) payload.headless = nextHeadless;
        }
      }
      return payload;
    };
    const syncConfigDirty = () => {
      const dirty = Object.keys(buildConfigPatch()).length > 0;
      editForm.dataset.dirty = dirty ? 'true' : 'false';
      if (saveBtn) saveBtn.disabled = !dirty;
    };
    editForm.addEventListener('input', syncConfigDirty);
    editForm.addEventListener('change', syncConfigDirty);
    editForm.addEventListener('submit', (e) => {
      e.preventDefault();
      const payload = buildConfigPatch();
      if (Object.keys(payload).length === 0) {
        syncConfigDirty();
        return;
      }
      withBusyButton(saveBtn, 'Saving...', async () => {
        const updated = await api('PATCH', `/api/v1/vms/${encodeURIComponent(vm.name)}`, payload);
        upsertVM(updated);
        editForm.dataset.dirty = 'false';
        toast('Configuration saved', 'success');
        renderSidebar();
        renderTopbar();
        renderIfActiveTab(vm.name, 'settings');
      }, 'Update failed');
    });

    // Lazy-loaded Boot & QEMU Logs drawer
    const logsDetails = body.querySelector('#vm-logs-details');
    const logsPre = body.querySelector('#logs-pre');
    const loadLogsIntoPre = async () => {
      if (logsPre) logsPre.textContent = 'Loading logs...';
      const txt = await fetchLogs(vm.name);
      if (logsPre) {
        logsPre.textContent = txt || '(no log output yet)';
        logsPre.scrollTop = logsPre.scrollHeight;
      }
    };
    if (logsDetails) {
      logsDetails.addEventListener('toggle', () => {
        if (logsDetails.open) loadLogsIntoPre();
      });
      if (logsDetails.open) loadLogsIntoPre();
    }
    body.querySelector('#logs-refresh-btn')?.addEventListener('click', loadLogsIntoPre);
    body.querySelector('#logs-copy-btn')?.addEventListener('click', () => {
      copyToClipboard(state.logsCache[vm.name] || '', 'Logs copied');
    });
  }

  // ---- View 3: One Calm Settings Page (#settings) ----
  function renderPullJobsHTML() {
    const visible = (state.pullJobs || []).filter((j) => {
      const key = j.id || j.name;
      return key && !state.dismissedPullIds.has(key);
    });
    if (visible.length === 0) return '';

    return `
      <div class="pull-jobs-list">
        ${visible.map((job) => {
          const key = job.id || job.name;
          const status = job.status || 'running';
          const pct = status === 'done'
            ? 100
            : Math.min(100, Math.max(0, typeof job.percent === 'number' ? job.percent : 0));
          const badgeCls = status === 'done' ? 'badge-green' : status === 'canceled' ? 'badge-amber' : status === 'error' ? 'badge-rose' : 'badge-cyan';
          const badgeTxt = status === 'done' ? 'Complete' : status === 'canceled' ? 'Canceled' : status === 'error' ? 'Failed' : 'Downloading';
          const fillCls = status === 'done' ? 'green' : status === 'canceled' ? 'warn' : status === 'error' ? 'danger' : 'cyan';
          const bytesText = job.bytes_total > 0
            ? `${formatBytes(job.bytes_done || 0)} / ${formatBytes(job.bytes_total)}`
            : `${formatBytes(job.bytes_done || 0)}`;
          return `
            <div class="pull-job-item">
              <div class="pull-job-head">
                <div class="pull-job-title">
                  <span>${esc(job.name || 'image')}</span>
                  <span class="badge ${badgeCls}">${badgeTxt}</span>
                </div>
                <div style="display:flex;align-items:center;gap:8px">
                  <span class="mono" style="font-size:12px;color:var(--text-strong)">${pct.toFixed(1)}%</span>
                  ${status === 'running' && job.id
                    ? `<button type="button" class="btn btn-danger btn-xs" data-cancel-pull="${esc(job.id)}">Cancel</button>`
                    : `<button type="button" class="btn btn-ghost btn-xs" data-dismiss-pull="${esc(key)}" title="Dismiss">✕</button>`}
                </div>
              </div>
              <div class="progress-track"><div class="progress-fill ${fillCls}" style="width:${pct.toFixed(1)}%"></div></div>
              <div class="pull-job-meta">
                <span>${esc(bytesText)}</span>
                ${job.url ? `<span style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap;max-width:60%" title="${esc(job.url)}">${esc(job.url)}</span>` : ''}
              </div>
              ${job.error && status !== 'canceled' ? `<div class="vm-error-banner">${esc(job.error)}</div>` : ''}
            </div>
          `;
        }).join('')}
      </div>
    `;
  }

  function bindPullJobsEvents(root) {
    if (!root) return;
    root.querySelectorAll('[data-cancel-pull]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const id = btn.dataset.cancelPull;
        if (!id) return;
        withBusyButton(btn, 'Canceling...', async () => {
          await api('DELETE', `/api/v1/images/pulls/${encodeURIComponent(id)}`);
          await refreshImages();
        }, 'Cancel failed');
      });
    });
    root.querySelectorAll('[data-dismiss-pull]').forEach((btn) => {
      btn.addEventListener('click', () => {
        state.dismissedPullIds.add(btn.dataset.dismissPull);
        patchPullJobsUI();
      });
    });
  }

  function patchPullJobsUI() {
    const wrap = document.getElementById('pull-jobs-wrap');
    if (!wrap) return;
    wrap.innerHTML = renderPullJobsHTML();
    bindPullJobsEvents(wrap);
  }

  function standbyStatusBadgeMeta() {
    const p = state.pool;
    if (!p || !p.target) return { cls: 'badge-muted', text: 'Off' };
    if ((p.ready || 0) > 0) return { cls: 'badge-green', text: `● ${p.ready} Ready` };
    return { cls: 'badge-cyan', text: 'Warming...' };
  }

  function patchStandbyUI() {
    const badge = document.getElementById('standby-status-badge');
    const toggle = document.getElementById('standby-warm-toggle');
    const errEl = document.getElementById('standby-error-box');
    const meta = standbyStatusBadgeMeta();
    if (badge) {
      badge.className = `badge ${meta.cls}`;
      badge.textContent = meta.text;
    }
    if (toggle && state.pool) {
      toggle.checked = (state.pool.target || 0) > 0;
    }
    if (errEl) {
      const msg = state.pool && state.pool.last_error ? state.pool.last_error : '';
      errEl.textContent = msg;
      errEl.classList.toggle('hidden', !msg);
    }
  }

  function sshKeyIdentity(line) {
    const parts = String(line || '').trim().split(/\s+/);
    return parts.length >= 2 ? `${parts[0]} ${parts[1]}` : String(line || '').trim();
  }

  function buildHealthSummaryLine() {
    const h = state.host || {};
    const checks = state.doctor || [];
    const parts = [];
    parts.push(h.kvm ? 'KVM Ready' : 'TCG Mode');
    if (h.qemu_version) {
      const m = h.qemu_version.match(/(\d+\.\d+(?:\.\d+)?)/);
      parts.push(m ? `QEMU ${m[1]}` : 'QEMU');
    }
    const ovmfCheck = checks.find((c) => /ovmf|uefi/i.test(c.name || ''));
    if (ovmfCheck && ovmfCheck.ok) parts.push('OVMF');
    else if (h.ovmf_code_path) parts.push('OVMF');
    const gliffCheck = checks.find((c) => /gliff/i.test(c.name || ''));
    if (gliffCheck) parts.push(gliffCheck.ok ? 'Gliff Installed' : 'Gliff Missing');
    const failingCount = checks.filter((c) => !c.ok).length;
    if (failingCount > 0) parts.push(`${failingCount} issue${failingCount === 1 ? '' : 's'}`);
    return {
      ok: failingCount === 0,
      text: parts.join(' · ')
    };
  }

  function renderSettingsView(ws) {
    const p = state.pool || { target: 0, ready: 0, warming: 0 };
    const standbyMeta = standbyStatusBadgeMeta();
    const baseImg = defaultBaseImage();
    const ts = state.tailscale || { tailscale_ssh: true };
    const hasAnyTailnetCred = Boolean(ts.oauth_configured || ts.configured);
    const showTailnetForm = !hasAnyTailnetCred || state.editingTailnetCreds;
    const prefix = (ts.hostname_prefix || '').trim();
    const k = state.sshKey || {};
    const authKeys = Array.isArray(k.authorized_keys) ? k.authorized_keys : [];
    const hostKey = (k.host_ssh_key || '').trim();
    const hostKeyId = hostKey ? sshKeyIdentity(hostKey) : '';
    const canImportHostKey = Boolean(hostKey && !authKeys.some((ak) => sshKeyIdentity(ak.public_key) === hostKeyId));
    const health = buildHealthSummaryLine();
    const checks = state.doctor || [];
    const openHealth = state.pendingSettingsTarget === 'health';

    const sortedImages = [...state.images].sort((a, b) => {
      const ak = a.kind === 'iso' ? 1 : 0;
      const bk = b.kind === 'iso' ? 1 : 0;
      if (ak !== bk) return ak - bk;
      return a.name.localeCompare(b.name);
    });

    ws.innerHTML = `
      <div class="settings-stack">
        <!-- Card 1: Images & Instant Standby -->
        <section class="panel" id="settings-card-images">
          <div class="panel-head">
            <div>
              <h3 class="panel-title">Images &amp; Instant Standby</h3>
              <p class="panel-sub">Base templates, installer ISOs, and optional pre-warmed Tiny standby.</p>
            </div>
            <div class="panel-actions">
              <button type="button" class="btn btn-quick btn-sm" data-action="pull-omarchy-cloud">⬇ Pull Omarchy Cloud</button>
              <button type="button" class="btn btn-sm" data-action="pull-image-url">Pull URL</button>
              <button type="button" class="btn btn-sm" data-action="import-image">Import Local</button>
            </div>
          </div>

          ${toggleRow({
            id: 'standby-warm-toggle',
            name: 'warm_standby',
            title: 'Keep 1 Tiny warm for instant launch',
            desc: baseImg
              ? `Keeps 1 paused Omarchy Tiny (${baseImg.name} · Small) ready for sub-second launches`
              : 'Import or seal a base image first to enable warm standby',
            badgeHTML: `<span class="badge ${standbyMeta.cls}" id="standby-status-badge">${esc(standbyMeta.text)}</span>`,
            checked: (p.target || 0) > 0,
            disabled: !baseImg && !(p.target > 0)
          })}
          <div class="vm-error-banner ${p.last_error ? '' : 'hidden'}" id="standby-error-box">${esc(p.last_error || '')}</div>

          <div id="pull-jobs-wrap">${renderPullJobsHTML()}</div>

          ${sortedImages.length === 0
            ? `<div class="ssh-keys-empty">No images imported yet. Pull Omarchy Cloud, pull a URL/shortcut (<code class="mono">omarchy-vm</code>, <code class="mono">omarchy-iso</code>), or import a local <code class="mono">.qcow2</code>/<code class="mono">.raw</code>/<code class="mono">.raw.zst</code>.</div>`
            : `
              <div class="table-scroll">
                <table class="data-table">
                  <thead>
                    <tr>
                      <th>Image</th>
                      <th>Type</th>
                      <th>Size</th>
                      <th style="text-align:right">Actions</th>
                    </tr>
                  </thead>
                  <tbody>
                    ${sortedImages.map((img) => `
                      <tr>
                        <td>
                          <div class="mono" style="font-weight:600;color:var(--text-strong)">${esc(img.name)}</div>
                          ${img.description ? `<div style="font-size:12px;color:var(--text-muted)">${esc(img.description)}</div>` : ''}
                        </td>
                        <td>
                          <div style="display:inline-flex;gap:5px;flex-wrap:wrap">
                            <span class="badge ${img.kind === 'iso' ? 'badge-muted' : 'badge-cyan'}">${img.kind === 'iso' ? 'ISO' : 'BASE'}</span>
                            ${img.kind !== 'iso' && img.tiny_ready ? '<span class="badge badge-tiny">Tiny</span>' : ''}
                            ${img.kernel_path ? '<span class="badge badge-green">⚡ Fast</span>' : ''}
                          </div>
                        </td>
                        <td class="mono">${formatBytes(img.size_bytes)}</td>
                        <td style="text-align:right">
                          <div style="display:inline-flex;gap:6px">
                            <button type="button" class="btn btn-primary btn-xs" data-launch-from-img="${esc(img.name)}" data-img-kind="${esc(img.kind)}">Launch</button>
                            <button type="button" class="btn btn-danger btn-xs" data-del-img="${esc(img.name)}">Delete</button>
                          </div>
                        </td>
                      </tr>
                    `).join('')}
                  </tbody>
                </table>
              </div>
            `}
        </section>

        <!-- Card 2: Tailnet & Phone Access -->
        <section class="panel" id="settings-card-tailnet">
          <div class="panel-head">
            <div>
              <h3 class="panel-title">Tailnet &amp; Phone Access</h3>
              <p class="panel-sub">Private HTTPS access for your phone and automatic Tailnet enrollment for new VMs.</p>
            </div>
            <div class="panel-actions">
              <span class="badge ${ts.host_connected ? 'badge-green' : 'badge-muted'}">
                ${ts.host_connected ? (ts.host_tailnet || 'Tailscale Connected') : 'Tailscale Offline'}
              </span>
              <button type="button" class="btn btn-sm" id="settings-show-qr-btn">Show Phone QR</button>
            </div>
          </div>

          ${toggleRow({
            id: 'ts-serve-toggle',
            name: 'serve_enabled',
            title: 'Tailscale Serve HTTPS',
            desc: ts.serve_enabled
              ? 'Dashboard is published over automatic Tailnet HTTPS'
              : 'Expose Omamox securely on your private Tailnet for 1-scan phone access',
            badgeHTML: `<span class="badge ${ts.serve_enabled ? 'badge-green' : 'badge-muted'}">${ts.serve_enabled ? 'Active' : 'Off'}</span>`,
            checked: !!ts.serve_enabled
          })}

          ${ts.serve_enabled && ts.serve_url ? `
            <div class="serve-url-row">
              <a class="serve-url-link" href="${esc(ts.serve_url)}" target="_blank" rel="noopener noreferrer">${esc(ts.serve_url)}</a>
              <button type="button" class="btn btn-xs" id="ts-copy-serve-url">Copy URL</button>
            </div>
          ` : ''}

          <div class="section-divider"></div>

          ${!showTailnetForm ? `
            <div class="summary-row">
              <div class="summary-row-info">
                <div class="summary-row-title">
                  <span>VM Auto-Enrollment</span>
                  ${ts.oauth_configured
                    ? `<span class="badge badge-green">OAuth${ts.oauth_client_id_hint ? ` · ${esc(ts.oauth_client_id_hint)}` : ''}</span>`
                    : `<span class="badge badge-cyan">Auth Key${ts.key_hint ? ` · ${esc(ts.key_hint)}` : ''}</span>`}
                  ${ts.env_override ? '<span class="badge badge-muted">ENV</span>' : ''}
                </div>
                <span class="summary-row-sub mono">
                  ${prefix ? `Prefix: ${esc(prefix)}-<vm>` : 'No prefix'}
                  ${ts.default_tags ? ` · Tags: ${esc(ts.default_tags)}` : ''}
                  · SSH: ${ts.tailscale_ssh !== false ? 'ON' : 'OFF'}
                </span>
              </div>
              <div class="panel-actions">
                <button type="button" class="btn btn-sm" id="ts-edit-creds-btn">Edit</button>
                <button type="button" class="btn btn-danger btn-sm" id="ts-clear-key-btn">Clear</button>
              </div>
            </div>
          ` : `
            <form id="ts-config-form" class="form-stack">
              <div class="form-grid-2">
                <div class="field">
                  <label for="ts-hostname-prefix">Hostname Prefix (optional)</label>
                  <input class="input mono" id="ts-hostname-prefix" name="hostname_prefix" value="${esc(prefix)}" placeholder="e.g. mbu-a2">
                </div>
                <div class="field">
                  <label for="ts-default-tags">ACL Tags (for OAuth)</label>
                  <input class="input mono" id="ts-default-tags" name="default_tags" value="${esc(ts.default_tags || '')}" placeholder="e.g. tag:omamox">
                </div>
              </div>

              <div class="form-grid-2">
                <div class="field">
                  <label for="ts-oauth-id">OAuth Client ID (Recommended)</label>
                  <input class="input mono" id="ts-oauth-id" name="oauth_client_id" autocomplete="off"
                    placeholder="${ts.oauth_configured ? `Keep saved (${esc(ts.oauth_client_id_hint || 'saved')})` : 'k123456CNTRL'}">
                </div>
                <div class="field">
                  <label for="ts-oauth-secret">OAuth Client Secret</label>
                  <div class="input-row">
                    <input class="input mono" id="ts-oauth-secret" name="oauth_client_secret" type="password" autocomplete="off"
                      placeholder="${ts.oauth_configured ? 'Keep current secret' : 'tskey-client-...'}">
                    <button type="button" class="btn btn-xs" id="ts-oauth-eye">Show</button>
                  </div>
                </div>
              </div>

              <div class="field">
                <label for="ts-auth-key">Or Reusable Auth Key</label>
                <div class="input-row">
                  <input class="input mono" id="ts-auth-key" name="auth_key" type="password" autocomplete="off"
                    placeholder="${ts.configured ? `Keep saved (${esc(ts.key_hint || 'saved')})` : 'tskey-auth-...'}">
                  <button type="button" class="btn btn-xs" id="ts-key-eye">Show</button>
                </div>
              </div>

              ${toggleRow({
                id: 'ts-ssh-toggle',
                name: 'tailscale_ssh',
                title: 'Enable Tailscale SSH (--ssh)',
                desc: 'Passwordless SSH and Gliff over your Tailnet',
                checked: ts.tailscale_ssh !== false
              })}

              <div class="panel-actions" style="justify-content:space-between">
                <div>
                  ${hasAnyTailnetCred ? '<button type="button" class="btn btn-danger btn-sm" id="ts-clear-key-btn">Clear</button>' : ''}
                </div>
                <div class="panel-actions">
                  ${hasAnyTailnetCred ? '<button type="button" class="btn btn-sm" id="ts-cancel-edit-btn">Cancel</button>' : ''}
                  <button type="submit" class="btn btn-primary btn-sm" id="ts-save-btn">Save Tailnet Settings</button>
                </div>
              </div>
            </form>
          `}
        </section>

        <!-- Card 3: Authorized SSH Keys -->
        <section class="panel" id="settings-card-ssh">
          <div class="panel-head">
            <div>
              <h3 class="panel-title">Authorized SSH Keys</h3>
              <p class="panel-sub">Injected automatically into every newly created VM.</p>
            </div>
            <span class="badge ${authKeys.length > 0 ? 'badge-green' : 'badge-muted'}">${authKeys.length} ${authKeys.length === 1 ? 'Key' : 'Keys'}</span>
          </div>

          <form id="ssh-key-add-form" class="form-stack">
            <div class="field">
              <label for="ssh-key-input">SSH Public Key(s)</label>
              <textarea class="textarea mono" id="ssh-key-input" name="public_key" rows="3" required
                placeholder="Paste one or more ssh-ed25519 / ssh-rsa public keys (one per line)..."></textarea>
            </div>
            <div class="input-row" style="flex-wrap:wrap">
              <input class="input" style="flex:1;min-width:180px" id="ssh-key-label" name="label" maxlength="128" autocomplete="off"
                placeholder="Label (optional — defaults to key comment)">
              <button type="submit" class="btn btn-primary btn-sm" id="ssh-key-add-btn">Add Key(s)</button>
              ${canImportHostKey ? '<button type="button" class="btn btn-sm" id="ssh-key-import-host-btn">+ Import Host Key</button>' : ''}
            </div>
          </form>

          ${authKeys.length === 0
            ? `<div class="ssh-keys-empty">No user SSH keys added yet. Paste a public key above so you can SSH from any device.</div>`
            : `
              <div class="table-scroll">
                <table class="data-table ssh-keys-table">
                  <thead>
                    <tr>
                      <th>Label</th>
                      <th>Type</th>
                      <th>Fingerprint</th>
                      <th>Added</th>
                      <th style="text-align:right">Actions</th>
                    </tr>
                  </thead>
                  <tbody>
                    ${authKeys.map((item) => `
                      <tr>
                        <td data-label="Label"><span class="ssh-key-label-text">${esc(item.label || item.id)}</span></td>
                        <td data-label="Type"><span class="badge badge-cyan">${esc(item.key_type)}</span></td>
                        <td class="mono ssh-key-fp-cell" data-label="Fingerprint" title="${esc(item.fingerprint)}">${esc(item.fingerprint)}</td>
                        <td class="mono ssh-key-date-cell" data-label="Added">${formatTimestamp(item.added_at)}</td>
                        <td class="ssh-key-actions-cell" data-label="Actions">
                          <div class="ssh-key-row-actions">
                            <button type="button" class="btn btn-ghost btn-xs" data-copy-auth-key="${esc(item.id)}">Copy</button>
                            <button type="button" class="btn btn-danger btn-xs" data-del-auth-key="${esc(item.id)}" data-del-auth-label="${esc(item.label || item.id)}">Remove</button>
                          </div>
                        </td>
                      </tr>
                    `).join('')}
                  </tbody>
                </table>
              </div>
            `}

          <details class="disclosure">
            <summary>
              <span><span class="disclosure-caret">▸</span> Built-in Omamox SSH Key</span>
              <span class="badge badge-green">Always Injected</span>
            </summary>
            <div class="disclosure-body">
              <pre class="code-block">${esc(k.public_key || 'Not loaded')}</pre>
              <div style="display:flex;justify-content:flex-end">
                <button type="button" class="btn btn-xs" id="btn-copy-pubkey">Copy Public Key</button>
              </div>
              <div class="kv-list">
                <span class="kv-k">Fingerprint</span><span class="kv-v mono">${esc(k.fingerprint || '—')}</span>
                <span class="kv-k">Private Key</span><span class="kv-v mono">${esc(k.private_key_path || '—')}</span>
                <span class="kv-k">SSH Config</span><span class="kv-v mono">${esc(k.ssh_config_path || '—')}</span>
              </div>
            </div>
          </details>
        </section>

        <!-- Card 4: Hypervisor Defaults -->
        <section class="panel" id="settings-card-defaults">
          <div class="panel-head">
            <div>
              <h3 class="panel-title">Hypervisor Defaults</h3>
              <p class="panel-sub">Host-wide defaults for new VMs, sizing, quotas, snapshot retention, and cloud-init.</p>
            </div>
          </div>

          <form id="defaults-config-form" class="form-stack">
            ${toggleRow({
              id: 'def-isolate-net',
              name: 'isolate_network',
              title: 'Isolate guest networks',
              desc: 'Block guest access to host LAN (RFC1918 and link-local ranges) by default',
              checked: Boolean(state.defaults && state.defaults.isolate_network)
            })}
            ${toggleRow({
              id: 'def-pure-ts-ssh',
              name: 'pure_tailscale_ssh',
              title: 'Pure Tailscale SSH',
              desc: 'Disable host loopback SSH port forwarding and connect via Tailscale SSH only',
              checked: Boolean(state.defaults && state.defaults.pure_tailscale_ssh)
            })}
            ${toggleRow({
              id: 'def-no-accept-routes',
              name: 'no_accept_routes',
              title: "Don't accept Tailscale routes",
              desc: 'Pass --accept-routes=false so guests cannot reach advertised subnet routes',
              checked: Boolean(state.defaults && state.defaults.tailscale_accept_routes === false)
            })}
            ${toggleRow({
              id: 'def-headless',
              name: 'headless',
              title: 'Headless by default',
              desc: 'Launch new Tiny VMs with no virtual display or VNC (-vga none)',
              checked: Boolean(state.defaults && state.defaults.headless)
            })}
            ${toggleRow({
              id: 'def-auto-start',
              name: 'default_auto_start',
              title: 'Auto-start new VMs',
              desc: 'Boot newly created VMs automatically when the daemon starts',
              checked: Boolean(state.defaults && state.defaults.default_auto_start)
            })}

            <div class="form-grid-4">
              <div class="field">
                <label for="def-vcpus">Default vCPUs</label>
                <input class="input mono" id="def-vcpus" name="default_vcpus" type="number" min="0" max="128" placeholder="preset"
                  value="${(state.defaults && state.defaults.default_vcpus > 0) ? state.defaults.default_vcpus : ''}">
              </div>
              <div class="field">
                <label for="def-memory-mb">Default RAM (MB)</label>
                <input class="input mono" id="def-memory-mb" name="default_memory_mb" type="number" min="0" step="256" placeholder="preset"
                  value="${(state.defaults && state.defaults.default_memory_mb > 0) ? state.defaults.default_memory_mb : ''}">
              </div>
              <div class="field">
                <label for="def-disk-gb">Default Disk (GB)</label>
                <input class="input mono" id="def-disk-gb" name="default_disk_gb" type="number" min="0" max="4096" placeholder="preset"
                  value="${(state.defaults && state.defaults.default_disk_gb > 0) ? state.defaults.default_disk_gb : ''}">
              </div>
              <div class="field">
                <label for="def-snapshot-keep">Snapshots to Keep</label>
                <input class="input mono" id="def-snapshot-keep" name="snapshot_keep" type="number" min="0" placeholder="off"
                  value="${(state.defaults && state.defaults.snapshot_keep > 0) ? state.defaults.snapshot_keep : ''}">
              </div>
            </div>

            <div class="form-grid-3">
              <div class="field">
                <label for="def-host-mem-reserve">Host RAM Reserve (MB)</label>
                <input class="input mono" id="def-host-mem-reserve" name="host_mem_reserve_mb" type="number" min="0" step="256" placeholder="off"
                  value="${(state.defaults && state.defaults.host_mem_reserve_mb > 0) ? state.defaults.host_mem_reserve_mb : ''}">
              </div>
              <div class="field">
                <label for="def-host-disk-reserve">Host Disk Reserve (GB)</label>
                <input class="input mono" id="def-host-disk-reserve" name="host_disk_reserve_gb" type="number" min="0" placeholder="off"
                  value="${(state.defaults && state.defaults.host_disk_reserve_gb > 0) ? state.defaults.host_disk_reserve_gb : ''}">
              </div>
              <div class="field">
                <label for="def-max-vms">Max VMs</label>
                <input class="input mono" id="def-max-vms" name="max_vms" type="number" min="0" placeholder="unlimited"
                  value="${(state.defaults && state.defaults.max_vms > 0) ? state.defaults.max_vms : ''}">
              </div>
            </div>
            <div class="hint-text">Leave sizing or quota fields blank (or 0) to fall back to presets / no limit.</div>

            <div class="field">
              <label for="def-cloud-init">Default Cloud-Init / Setup Script (optional)</label>
              <textarea class="textarea mono" id="def-cloud-init" name="default_cloud_init" rows="4"
                placeholder="#cloud-config or #!/bin/bash...">${esc((state.defaults && state.defaults.default_cloud_init) || '')}</textarea>
            </div>

            <div class="panel-actions" style="justify-content:flex-end">
              <button type="submit" class="btn btn-primary btn-sm" id="def-save-btn">Save Defaults</button>
            </div>
          </form>
        </section>

        <!-- Compact 1-Line Host Health Strip -->
        <details class="health-strip" id="settings-card-health" ${openHealth ? 'open' : ''}>
          <summary>
            <div class="health-strip-summary">
              <span class="status-dot ${health.ok ? 'ok' : 'warn'}"></span>
              <span class="mono" style="color:var(--text-strong)">${esc(health.text)}</span>
            </div>
            <span class="hint-text">Host Health ▾</span>
          </summary>
          <div class="health-strip-body">
            <div class="panel-actions" style="justify-content:space-between">
              <span class="hint-text mono">${checks.filter((c) => c.ok).length} / ${checks.length} checks passing on ${esc(state.host?.hostname || 'localhost')}</span>
              <button type="button" class="btn btn-xs" id="health-rerun-btn">↻ Re-run Checks</button>
            </div>
            <div class="doctor-list">
              ${checks.map((c) => `
                <div class="doctor-item ${c.ok ? '' : 'fail'}">
                  <div class="doctor-name">
                    <span class="status-dot ${c.ok ? 'ok' : 'warn'}"></span>
                    <span>${esc(c.name)}</span>
                    <span class="badge ${c.ok ? 'badge-green' : 'badge-amber'}">${c.ok ? 'OK' : 'ACTION NEEDED'}</span>
                  </div>
                  <div class="doctor-detail">${esc(c.detail)}</div>
                  ${!c.ok && c.fix_hint
                    ? `<div class="doctor-hint"><span>${esc(c.fix_hint)}</span><button type="button" class="btn btn-ghost btn-xs" data-copy-hint="${esc(c.fix_hint)}">Copy</button></div>`
                    : ''}
                </div>
              `).join('')}
            </div>
          </div>
        </details>
      </div>
    `;

    // Scroll to target card if redirected from a legacy route
    if (state.pendingSettingsTarget) {
      const targetId = `settings-card-${state.pendingSettingsTarget}`;
      state.pendingSettingsTarget = null;
      requestAnimationFrame(() => {
        document.getElementById(targetId)?.scrollIntoView({ behavior: 'smooth', block: 'start' });
      });
    }

    bindPullJobsEvents(ws);

    // 1. Standby toggle
    const standbyToggle = ws.querySelector('#standby-warm-toggle');
    if (standbyToggle) {
      standbyToggle.addEventListener('change', async () => {
        const enable = standbyToggle.checked;
        const img = defaultBaseImage();
        if (enable && !img) {
          standbyToggle.checked = false;
          toast('Import or seal a base image first to enable warm standby', 'warn');
          return;
        }
        standbyToggle.disabled = true;
        try {
          const payload = enable
            ? { target: 1, image: img.name, mode: 'tiny', preset: 'small' }
            : { target: 0 };
          const updated = await api('PUT', '/api/v1/pool', payload);
          state.pool = updated;
          renderSidebarHostMeter();
          patchStandbyUI();
          toast(enable ? 'Warming 1 Tiny standby instance...' : 'Warm standby turned off', 'success');
        } catch (err) {
          standbyToggle.checked = !enable;
          toast(`Standby update failed: ${err.message}`, 'error');
        } finally {
          standbyToggle.disabled = false;
        }
      });
    }

    // Images actions
    ws.querySelectorAll('[data-launch-from-img]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const name = btn.dataset.launchFromImg;
        const kind = btn.dataset.imgKind;
        openNewVMModal(kind === 'iso' ? { iso: name, image: '' } : { image: name });
      });
    });
    ws.querySelectorAll('[data-del-img]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const name = btn.dataset.delImg;
        openConfirmModal({
          title: `Delete image "${name}"?`,
          message: 'Make sure no instances depend on this backing image.',
          confirmText: 'Delete',
          danger: true,
          onConfirm: async () => {
            await api('DELETE', `/api/v1/images/${encodeURIComponent(name)}`);
            toast(`Deleted image "${name}"`, 'success');
            await refreshImages();
          }
        });
      });
    });

    // 2. Tailnet & Phone Access handlers
    ws.querySelector('#settings-show-qr-btn')?.addEventListener('click', () => openPhoneQRModal());

    const serveToggle = ws.querySelector('#ts-serve-toggle');
    if (serveToggle) {
      serveToggle.addEventListener('change', async () => {
        const enable = serveToggle.checked;
        serveToggle.disabled = true;
        try {
          const updated = await api('POST', '/api/v1/tailscale/serve', { enable });
          state.tailscale = updated;
          state.authQR = null;
          toast(enable ? 'Tailscale Serve HTTPS enabled' : 'Tailscale Serve disabled', 'success');
          renderWorkspace();
        } catch (err) {
          serveToggle.checked = !enable;
          serveToggle.disabled = false;
          toast(`Tailscale Serve failed: ${err.message}`, 'error');
        }
      });
    }

    ws.querySelector('#ts-copy-serve-url')?.addEventListener('click', () => {
      if (ts.serve_url) copyToClipboard(ts.serve_url, 'HTTPS URL copied');
    });

    ws.querySelector('#ts-edit-creds-btn')?.addEventListener('click', () => {
      state.editingTailnetCreds = true;
      renderWorkspace();
    });

    ws.querySelector('#ts-cancel-edit-btn')?.addEventListener('click', () => {
      state.editingTailnetCreds = false;
      renderWorkspace();
    });

    const tsForm = ws.querySelector('#ts-config-form');
    if (tsForm) {
      tsForm.addEventListener('input', () => { tsForm.dataset.dirty = 'true'; });
      tsForm.addEventListener('change', () => { tsForm.dataset.dirty = 'true'; });
      const oauthSecretInput = ws.querySelector('#ts-oauth-secret');
      const keyInput = ws.querySelector('#ts-auth-key');
      bindPasswordToggle(oauthSecretInput, ws.querySelector('#ts-oauth-eye'));
      bindPasswordToggle(keyInput, ws.querySelector('#ts-key-eye'));

      tsForm.addEventListener('submit', (e) => {
        e.preventDefault();
        const saveBtn = ws.querySelector('#ts-save-btn');
        withBusyButton(saveBtn, 'Saving...', async () => {
          const payload = {
            auth_key: keyInput.value.trim(),
            oauth_client_id: tsForm.elements.oauth_client_id.value.trim(),
            oauth_client_secret: oauthSecretInput.value.trim(),
            hostname_prefix: tsForm.elements.hostname_prefix.value.trim(),
            default_tags: tsForm.elements.default_tags.value.trim(),
            tailscale_ssh: tsForm.elements.tailscale_ssh.checked
          };
          const updated = await api('PUT', '/api/v1/tailscale', payload);
          state.tailscale = updated;
          state.editingTailnetCreds = false;
          toast('Tailnet settings saved', 'success');
          renderWorkspace();
        }, 'Save failed');
      });
    }

    ws.querySelector('#ts-clear-key-btn')?.addEventListener('click', () => {
      openConfirmModal({
        title: 'Clear saved Tailscale credentials?',
        message: 'Removes saved OAuth client and reusable auth key. Existing VMs remain on your Tailnet.',
        confirmText: 'Clear',
        danger: true,
        onConfirm: async () => {
          const updated = await api('DELETE', '/api/v1/tailscale');
          state.tailscale = updated;
          state.editingTailnetCreds = false;
          toast('Cleared Tailscale credentials', 'success');
          renderWorkspace();
        }
      });
    });

    // 3. SSH Keys handlers
    const defForm = ws.querySelector('#defaults-config-form');
    if (defForm) {
      defForm.addEventListener('input', () => { defForm.dataset.dirty = 'true'; });
      defForm.addEventListener('change', () => { defForm.dataset.dirty = 'true'; });
      defForm.addEventListener('submit', (e) => {
        e.preventDefault();
        const saveBtn = ws.querySelector('#def-save-btn');
        withBusyButton(saveBtn, 'Saving...', async () => {
          const payload = {
            isolate_network: ws.querySelector('#def-isolate-net').checked,
            pure_tailscale_ssh: ws.querySelector('#def-pure-ts-ssh').checked,
            tailscale_accept_routes: !ws.querySelector('#def-no-accept-routes').checked,
            headless: ws.querySelector('#def-headless').checked,
            default_auto_start: ws.querySelector('#def-auto-start').checked,
            default_vcpus: parseNonNegInt(ws.querySelector('#def-vcpus').value),
            default_memory_mb: parseNonNegInt(ws.querySelector('#def-memory-mb').value),
            default_disk_gb: parseNonNegInt(ws.querySelector('#def-disk-gb').value),
            host_mem_reserve_mb: parseNonNegInt(ws.querySelector('#def-host-mem-reserve').value),
            host_disk_reserve_gb: parseNonNegInt(ws.querySelector('#def-host-disk-reserve').value),
            max_vms: parseNonNegInt(ws.querySelector('#def-max-vms').value),
            snapshot_keep: parseNonNegInt(ws.querySelector('#def-snapshot-keep').value),
            default_cloud_init: ws.querySelector('#def-cloud-init').value
          };
          const updated = await api('PUT', '/api/v1/defaults', payload);
          state.defaults = updated;
          defForm.dataset.dirty = 'false';
          toast('Hypervisor defaults saved', 'success');
          renderWorkspace();
        }, 'Save failed');
      });
    }

    const addForm = ws.querySelector('#ssh-key-add-form');
    if (addForm) {
      addForm.addEventListener('input', () => { addForm.dataset.dirty = 'true'; });
      addForm.addEventListener('submit', (e) => {
        e.preventDefault();
        const fd = new FormData(addForm);
        const label = String(fd.get('label') || '').trim();
        const publicKey = String(fd.get('public_key') || '').trim();
        if (!publicKey) return;
        const addBtn = ws.querySelector('#ssh-key-add-btn');
        withBusyButton(addBtn, 'Adding...', async () => {
          const added = await api('POST', '/api/v1/ssh-keys', { label, public_key: publicKey });
          addForm.dataset.dirty = 'false';
          if (Array.isArray(added) && added.length > 0) {
            toast(`Added ${added.length} SSH key${added.length === 1 ? '' : 's'}`, 'success');
          } else {
            toast('Key already authorized', 'info');
          }
          await refreshSSHKeys();
        }, 'Add key failed');
      });
    }

    const importHostBtn = ws.querySelector('#ssh-key-import-host-btn');
    if (importHostBtn && hostKey) {
      importHostBtn.addEventListener('click', () => {
        withBusyButton(importHostBtn, 'Importing...', async () => {
          const defaultLabel = state.host?.hostname ? `${state.host.hostname} (Host)` : 'Host Key';
          await api('POST', '/api/v1/ssh-keys', { label: defaultLabel, public_key: hostKey });
          toast('Imported host SSH key', 'success');
          await refreshSSHKeys();
        }, 'Import failed');
      });
    }

    ws.querySelectorAll('[data-copy-auth-key]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const match = authKeys.find((ak) => ak.id === btn.dataset.copyAuthKey);
        if (match && match.public_key) copyToClipboard(match.public_key, 'SSH public key copied');
      });
    });

    ws.querySelectorAll('[data-del-auth-key]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const keyId = btn.dataset.delAuthKey;
        const keyLabel = btn.dataset.delAuthLabel || keyId;
        openConfirmModal({
          title: `Remove SSH key "${keyLabel}"?`,
          message: 'New VMs will no longer receive this key automatically.',
          confirmText: 'Remove',
          danger: true,
          onConfirm: async () => {
            await api('DELETE', `/api/v1/ssh-keys/${encodeURIComponent(keyId)}`);
            toast(`Removed "${keyLabel}"`, 'success');
            await refreshSSHKeys();
          }
        });
      });
    });

    ws.querySelector('#btn-copy-pubkey')?.addEventListener('click', () => {
      copyToClipboard(k.public_key || '', 'Built-in public key copied');
    });

    // 4. Health strip handlers
    ws.querySelector('#health-rerun-btn')?.addEventListener('click', async () => {
      state.pendingSettingsTarget = 'health';
      await refreshDoctor();
      toast('Host checks refreshed', 'info', 2000);
    });
    ws.querySelectorAll('[data-copy-hint]').forEach((btn) => {
      btn.addEventListener('click', () => copyToClipboard(btn.dataset.copyHint, 'Fix command copied'));
    });
  }

  // ---- 1-Scan Phone Access Modal ----
  async function openPhoneQRModal() {
    const card = showModal(
      `
        <div class="modal-head">
          <h2>Phone Access</h2>
          <button type="button" class="btn btn-ghost btn-xs" data-modal-close>✕</button>
        </div>
        <div class="modal-body form-stack" id="qr-modal-body" style="align-items:center;text-align:center">
          <div style="padding:24px 0;color:var(--text-secondary)">Loading QR code...</div>
        </div>
        <div class="modal-foot" style="justify-content:space-between">
          <button type="button" class="btn btn-ghost btn-sm" id="qr-modal-settings-btn">Tailnet Settings</button>
          <button type="button" class="btn btn-sm" data-modal-close>Close</button>
        </div>
      `,
      'modal-sm'
    );

    card.querySelector('#qr-modal-settings-btn')?.addEventListener('click', () => {
      closeModal();
      navigate('settings', null, null, true, { settingsTarget: 'tailnet' });
    });

    const body = card.querySelector('#qr-modal-body');

    const renderQRBody = async () => {
      try {
        const [qrRes, tsRes] = await Promise.allSettled([
          fetchAuthQR(),
          api('GET', '/api/v1/tailscale')
        ]);
        if (tsRes.status === 'fulfilled' && tsRes.value) state.tailscale = tsRes.value;
        if (qrRes.status !== 'fulfilled' || !qrRes.value) {
          throw (qrRes.reason || new Error('QR unavailable'));
        }
        const qr = qrRes.value;
        const ts = state.tailscale || {};
        const safeSVG = renderSafeQRSVG(qr.svg);
        const canEnableServe = Boolean(ts.host_connected && !qr.serve_enabled);

        body.innerHTML = `
          <div style="display:flex;gap:6px;flex-wrap:wrap;justify-content:center">
            <span class="badge ${qr.serve_enabled ? 'badge-green' : 'badge-amber'}">
              ${qr.serve_enabled ? 'Tailnet HTTPS Active' : 'Local HTTP URL'}
            </span>
          </div>

          ${canEnableServe ? `
            <div class="qr-cta-box">
              <p class="qr-sub" style="color:var(--text-strong)">Your host is on Tailnet (${esc(ts.host_tailnet || 'Tailscale')}). Enable HTTPS so your phone can scan and connect from anywhere.</p>
              <button type="button" class="btn btn-primary btn-sm" id="qr-enable-serve-btn">Enable Tailnet HTTPS</button>
            </div>
          ` : ''}

          ${qr.serve_enabled && qr.serve_url
            ? `<a class="serve-url-link" href="${esc(qr.serve_url)}" target="_blank" rel="noopener noreferrer">${esc(qr.serve_url)}</a>`
            : (!canEnableServe ? `<p class="qr-sub">Connect Tailscale on this host to enable private HTTPS access from your phone.</p>` : '')}

          <div class="qr-box">${safeSVG || '<span style="color:#0b0d14;font-size:12px">QR unavailable</span>'}</div>
          <p class="qr-caption">Scan to open &amp; unlock Omamox</p>
          <p class="qr-sub">The unlock token is stripped from the browser URL immediately.</p>
          <div class="panel-actions" style="justify-content:center">
            <button type="button" class="btn btn-primary btn-sm" id="qr-modal-copy-btn">Copy Unlock Link</button>
          </div>
        `;

        body.querySelector('#qr-modal-copy-btn')?.addEventListener('click', () => {
          if (qr && qr.url) copyToClipboard(qr.url, 'Phone unlock link copied');
        });

        const enableBtn = body.querySelector('#qr-enable-serve-btn');
        if (enableBtn) {
          enableBtn.addEventListener('click', () => {
            withBusyButton(enableBtn, 'Enabling HTTPS...', async () => {
              const updated = await api('POST', '/api/v1/tailscale/serve', { enable: true });
              state.tailscale = updated;
              state.authQR = null;
              toast('Tailnet HTTPS enabled', 'success');
              if (state.view === 'settings') renderWorkspace();
              await renderQRBody();
            }, 'Enable HTTPS failed');
          });
        }
      } catch (err) {
        body.innerHTML = `<div class="vm-error-banner" style="width:100%">Failed to load QR: ${esc(err.message)}</div>`;
      }
    };

    await renderQRBody();
  }

  // ---- Modals Infrastructure ----
  function closeModal() {
    const root = document.getElementById('modal-root');
    if (root) {
      root.classList.add('hidden');
      root.innerHTML = '';
    }
  }

  function showModal(html, sizeClass = '') {
    const root = document.getElementById('modal-root');
    if (!root) return null;
    root.innerHTML = `<div class="modal-card ${sizeClass}">${html}</div>`;
    root.classList.remove('hidden');
    root.querySelectorAll('[data-modal-close]').forEach((btn) => btn.addEventListener('click', closeModal));
    return root.querySelector('.modal-card');
  }

  function showFormModal({ title, formId, bodyHTML, submitText, busyText = 'Working...', errPrefix = '', sizeClass = '', onSubmit }) {
    const card = showModal(
      `
        <div class="modal-head">
          <h2>${esc(title)}</h2>
          <button type="button" class="btn btn-ghost btn-xs" data-modal-close>✕</button>
        </div>
        <form id="${esc(formId)}" class="modal-body form-stack">${bodyHTML}</form>
        <div class="modal-foot">
          <button type="button" class="btn btn-sm" data-modal-close>Cancel</button>
          <button type="submit" class="btn btn-primary btn-sm" form="${esc(formId)}" data-modal-submit>${esc(submitText)}</button>
        </div>
      `,
      sizeClass
    );
    const form = card.querySelector(`#${formId}`);
    const submitBtn = card.querySelector('[data-modal-submit]');
    form.addEventListener('submit', (e) => {
      e.preventDefault();
      withBusyButton(submitBtn, busyText, () => onSubmit(form, new FormData(form)), errPrefix);
    });
    return { card, form, submitBtn };
  }

  function openConfirmModal({ title, message, confirmText = 'Confirm', danger = false, onConfirm }) {
    const card = showModal(
      `
        <div class="modal-head">
          <h2>${esc(title)}</h2>
          <button type="button" class="btn btn-ghost btn-xs" data-modal-close>✕</button>
        </div>
        <div class="modal-body"><p style="margin:0;color:var(--text-secondary)">${esc(message)}</p></div>
        <div class="modal-foot">
          <button type="button" class="btn btn-sm" data-modal-close>Cancel</button>
          <button type="button" class="btn ${danger ? 'btn-danger' : 'btn-primary'} btn-sm" id="confirm-ok-btn">${esc(confirmText)}</button>
        </div>
      `,
      'modal-sm'
    );
    const okBtn = card.querySelector('#confirm-ok-btn');
    okBtn.addEventListener('click', () => withBusyButton(okBtn, 'Working...', async () => {
      await onConfirm();
      closeModal();
    }));
  }

  // ---- Calm + New Modal (Press n -> Enter launches fast!) ----
  function openNewVMModal(prefill = {}) {
    const baseImages = state.images.filter((i) => i.kind !== 'iso');
    const isos = state.images.filter((i) => i.kind === 'iso');
    const defaultBase = defaultBaseImage();
    const defs = state.defaults || { isolate_network: false, pure_tailscale_ssh: false, tailscale_accept_routes: true, default_cloud_init: '' };
    const hasHostDefault = hasHostSizingDefaults(defs);
    const hostSizing = hasHostDefault ? hostSizingDefaultInfo(defs) : null;
    const sizeOptions = hasHostDefault
      ? [{ preset: '', label: hostSizing.label, title: hostSizing.title }, ...SIZE_OPTIONS]
      : SIZE_OPTIONS;

    let selectedMode = 'tiny';
    let selectedPreset = hasHostDefault ? '' : 'small';
    let selectedRecipe = '';
    let nameTouched = false;
    const suggestedName = nextSuggestedVMName('tiny');
    const recipes = Array.isArray(state.recipes) ? state.recipes : [];

    // Determine initial unified source value: base:<name> | iso:<name> | blank
    let initialSource = 'blank';
    if (prefill.iso) {
      initialSource = `iso:${prefill.iso}`;
    } else if (Object.prototype.hasOwnProperty.call(prefill, 'image')) {
      initialSource = prefill.image ? `base:${prefill.image}` : 'blank';
    } else if (defaultBase) {
      initialSource = `base:${defaultBase.name}`;
    } else if (isos.length > 0) {
      initialSource = `iso:${isos[0].name}`;
    }

    const tsCfg = state.tailscale || { configured: false, oauth_configured: false, tailscale_ssh: true };
    const tsConfigured = Boolean(tsCfg.oauth_configured || tsCfg.configured);

    let pfList;
    const { card, submitBtn } = showFormModal({
      title: 'New Omarchy Instance',
      formId: 'new-vm-form',
      submitText: 'Launch',
      busyText: 'Launching...',
      errPrefix: 'Launch failed',
      bodyHTML: `
        <div id="nv-source-prompt" class="source-prompt-box hidden" role="status">
          <span class="source-prompt-text" id="nv-source-prompt-text"></span>
          ${baseImages.length === 0 ? '<button type="button" class="btn btn-quick btn-xs" id="nv-pull-cloud-btn">⬇ Pull Omarchy Cloud</button>' : ''}
        </div>

        ${recipes.length > 0 ? `
          <div class="field" id="nv-recipes-wrap">
            <label>Recipes</label>
            <div class="recipe-pills" id="nv-recipe-pills">
              ${recipes.map((r) => `
                <button type="button" class="recipe-pill" data-recipe-name="${esc(r.name)}" title="${esc(r.description || r.title || r.name)}">${esc(r.title || r.name)}</button>
              `).join('')}
            </div>
          </div>
        ` : ''}

        <div class="field">
          <label for="nv-name">Name</label>
          <input class="input mono" id="nv-name" name="name" required pattern="[a-zA-Z0-9][a-zA-Z0-9._\\-]*" value="${esc(suggestedName)}" autocomplete="off">
        </div>

        <div class="field">
          <label>Mode</label>
          <div class="mode-picker" id="nv-mode-picker">
            <button type="button" class="mode-option tiny selected" data-mode="tiny">
              <span class="mode-option-head"><span>Omarchy Tiny</span><span class="badge badge-tiny">DEFAULT</span></span>
              <span class="mode-option-desc">Lean headless · SSH &amp; Control</span>
            </button>
            <button type="button" class="mode-option full" data-mode="full">
              <span class="mode-option-head"><span>Full Omarchy</span><span class="badge badge-full">DESKTOP</span></span>
              <span class="mode-option-desc">Hyprland desktop + 3D</span>
            </button>
          </div>
        </div>

        ${toggleRow({
          id: 'nv-headless',
          name: 'headless',
          title: 'Headless (no virtual display / VNC)',
          desc: 'Run with -vga none for lowest overhead (Tiny mode only)',
          checked: Boolean(defs.headless)
        })}

        <div class="field">
          <label>Size</label>
          <div class="size-pills${sizeOptions.length === 4 ? ' size-pills-4' : ''}" id="nv-size-pills">
            ${sizeOptions.map((opt) => `
              <button type="button" class="size-pill mono ${opt.preset === selectedPreset ? 'selected' : ''}" data-preset="${esc(opt.preset)}"${opt.title ? ` title="${esc(opt.title)}"` : ''}>${esc(opt.label)}</button>
            `).join('')}
          </div>
        </div>

        <div class="form-stack" style="gap:8px">
          <div class="form-grid-2">
            <div class="field">
              <label for="nv-user">Username</label>
              <input class="input mono" id="nv-user" name="username" value="omarchy" required>
            </div>
            <div class="field">
              <label for="nv-pass">Password (optional)</label>
              <div class="input-row">
                <input class="input mono" id="nv-pass" name="password" type="password" placeholder="Optional" autocomplete="new-password">
                <button type="button" class="btn btn-xs" id="nv-pass-eye">Show</button>
                <button type="button" class="btn btn-xs" id="nv-pass-gen">Gen</button>
              </div>
            </div>
          </div>
          <span class="account-pill-hint" id="nv-account-pill">Passwordless auto-login ON · SSH keys injected</span>
        </div>

        <details class="disclosure" id="nv-more-details">
          <summary>
            <span><span class="disclosure-caret">▸</span> More options</span>
            <span class="hint-text">Source, Folder, Ports${tsConfigured ? ', Tailnet' : ''}</span>
          </summary>
          <div class="disclosure-body">
            <div class="field">
              <label for="nv-source">Source</label>
              <select class="select mono" id="nv-source" name="source">
                ${baseImages.length > 0 ? `
                  <optgroup label="Base Images">
                    ${baseImages.map((i) => `<option value="base:${esc(i.name)}" ${initialSource === `base:${i.name}` ? 'selected' : ''}>${esc(i.name)}${i.tiny_ready ? ' [Tiny]' : ''}${i.kernel_path ? ' ⚡' : ''}</option>`).join('')}
                  </optgroup>
                ` : ''}
                ${isos.length > 0 ? `
                  <optgroup label="Installer ISOs">
                    ${isos.map((i) => `<option value="iso:${esc(i.name)}" ${initialSource === `iso:${i.name}` ? 'selected' : ''}>${esc(i.name)}</option>`).join('')}
                  </optgroup>
                ` : ''}
                <option value="blank" ${initialSource === 'blank' ? 'selected' : ''}>Blank Disk</option>
              </select>
            </div>

            <div class="field">
              <label for="nv-share">Shared Folder (optional)</label>
              <input class="input mono" id="nv-share" name="share_path" placeholder="~/Work">
            </div>

            <div class="field">
              <div style="display:flex;justify-content:space-between;align-items:center">
                <label>Port Forwards</label>
                <button type="button" class="btn btn-xs" id="nv-add-pf">+ Add Forward</button>
              </div>
              <div id="nv-pf-list" class="form-stack" style="gap:6px"></div>
            </div>

            ${toggleRow({ id: 'nv-pwless', name: 'passwordless_login', title: 'Passwordless Auto-Login', desc: 'Log into console & desktop automatically on boot', checked: true })}

            ${tsConfigured ? toggleRow({
              id: 'nv-tailscale',
              name: 'tailscale',
              title: 'Join Tailnet',
              desc: `Auto-enroll into ${tsCfg.host_tailnet || 'your Tailnet'} on first boot`,
              checked: true
            }) : ''}

            <div class="field">
              <label for="nv-extra-ssh">Extra SSH Public Key (optional)</label>
              <textarea class="textarea mono" id="nv-extra-ssh" name="ssh_public_key" rows="2" placeholder="One-off ssh-ed25519 / ssh-rsa key for this VM..."></textarea>
            </div>

            ${toggleRow({ name: 'auto_start', title: 'Auto-Start with Daemon', desc: 'Boot automatically when Omamox starts', checked: Boolean(defs.default_auto_start) })}
          </div>
        </details>

        <details class="disclosure" id="nv-devbox-details">
          <summary>
            <span><span class="disclosure-caret">▸</span> Advanced / DevBox &amp; Setup Script</span>
            <span class="hint-text">Cloud-init, Isolation, Tailscale SSH</span>
          </summary>
          <div class="disclosure-body">
            <div class="field">
              <label for="nv-cloud-init">Cloud-init / Setup Script (optional)</label>
              <textarea class="textarea mono" id="nv-cloud-init" name="cloud_init" rows="4" placeholder="#cloud-config or #!/bin/bash...">${esc(defs.default_cloud_init || '')}</textarea>
            </div>
            ${toggleRow({
              id: 'nv-isolate-net',
              name: 'isolate_network',
              title: 'Isolate guest network',
              desc: 'Block guest access to host LAN (RFC1918 & link-local)',
              checked: Boolean(defs.isolate_network)
            })}
            ${toggleRow({
              id: 'nv-pure-ts-ssh',
              name: 'pure_tailscale_ssh',
              title: 'Pure Tailscale SSH',
              desc: 'Disable host SSH port forwarding and use Tailscale SSH only',
              checked: Boolean(defs.pure_tailscale_ssh)
            })}
            ${toggleRow({
              id: 'nv-no-accept-routes',
              name: 'no_accept_routes',
              title: "Don't accept Tailscale routes",
              desc: 'Pass --accept-routes=false inside the guest',
              checked: defs.tailscale_accept_routes === false
            })}
          </div>
        </details>
      `,
      onSubmit: async (form, fd) => {
        const name = String(fd.get('name') || '').trim();
        if (!name) return;

        const sourceVal = String(fd.get('source') || 'blank');
        let image = '';
        let iso = '';
        if (sourceVal.startsWith('base:')) image = sourceVal.slice(5);
        else if (sourceVal.startsWith('iso:')) iso = sourceVal.slice(4);
        if (!image && !iso) {
          throw new Error('Select a base image or installer ISO before launching');
        }

        const shares = [];
        const rawShare = String(fd.get('share_path') || '').trim();
        if (rawShare) {
          const colonIdx = rawShare.indexOf(':');
          if (colonIdx > 0 && !rawShare.startsWith('/') && !rawShare.startsWith('~')) {
            shares.push({ tag: rawShare.slice(0, colonIdx).trim(), host_path: rawShare.slice(colonIdx + 1).trim(), read_only: false });
          } else {
            shares.push({ tag: deriveShareTag(rawShare), host_path: rawShare, read_only: false });
          }
        }

        const portForwards = [];
        pfList.querySelectorAll('.inline-row-item').forEach((r) => {
          const hp = parseInt(r.querySelector('[data-pf-host]').value, 10);
          const gp = parseInt(r.querySelector('[data-pf-guest]').value, 10);
          if (hp > 0 && gp > 0) {
            portForwards.push({ protocol: r.querySelector('[data-pf-proto]').value || 'tcp', host_ip: '127.0.0.1', host_port: hp, guest_port: gp });
          }
        });

        const tsEl = card.querySelector('#nv-tailscale');
        const tsChecked = Boolean(tsEl && tsEl.checked);
        const cloudInitText = String(fd.get('cloud_init') || '').trim();
        const isolateNet = Boolean(card.querySelector('#nv-isolate-net')?.checked);
        const pureTSSSH = Boolean(card.querySelector('#nv-pure-ts-ssh')?.checked);
        const noAcceptRoutes = Boolean(card.querySelector('#nv-no-accept-routes')?.checked);
        const headlessChecked = selectedMode === 'tiny' && Boolean(card.querySelector('#nv-headless')?.checked);

        const payload = {
          name,
          recipe: selectedRecipe || undefined,
          mode: selectedMode,
          tiny_mode: selectedMode === 'tiny',
          headless: headlessChecked,
          image,
          iso,
          username: String(fd.get('username') || 'omarchy').trim() || 'omarchy',
          password: String(fd.get('password') || ''),
          passwordless_login: card.querySelector('#nv-pwless').checked,
          tailscale: tsChecked,
          tailscale_ssh: tsChecked ? tsCfg.tailscale_ssh !== false : false,
          isolate_network: isolateNet,
          pure_tailscale_ssh: pureTSSSH,
          tailscale_accept_routes: !noAcceptRoutes,
          cloud_init: cloudInitText,
          auto_start: form.elements.auto_start.checked,
          start_now: true,
          ssh_public_key: String(fd.get('ssh_public_key') || '').trim(),
          shares,
          port_forwards: portForwards
        };
        if (selectedPreset) {
          payload.preset = selectedPreset;
        }

        const t0 = performance.now();
        const created = await api('POST', '/api/v1/vms', payload);
        const ms = Math.max(1, Math.round(performance.now() - t0));
        closeModal();
        upsertVM(created);
        if (created.claimed_from_pool) {
          toast(`⚡ Claimed ${created.name} from warm standby in ${ms}ms`, 'success');
        } else {
          toast(`Launched ${created.name} in ${ms}ms`, 'success');
        }
        navigate('vm', created.name, iso ? 'screen' : 'terminal');
        refreshVMs(false);
      }
    });

    const nameInput = card.querySelector('#nv-name');
    nameInput.focus();
    nameInput.select();
    nameInput.addEventListener('input', () => { nameTouched = true; });

    const headlessInput = card.querySelector('#nv-headless');
    const syncHeadlessForMode = () => {
      if (!headlessInput) return;
      const isFull = selectedMode === 'full';
      if (isFull) headlessInput.checked = false;
      headlessInput.disabled = isFull;
    };
    syncHeadlessForMode();

    const sourceSelect = card.querySelector('#nv-source');
    const sourcePrompt = card.querySelector('#nv-source-prompt');
    const sourcePromptText = card.querySelector('#nv-source-prompt-text');
    const syncSourceGuard = () => {
      const val = sourceSelect ? sourceSelect.value : 'blank';
      const isBlank = !val || val === 'blank';
      if (submitBtn) {
        submitBtn.disabled = isBlank;
        submitBtn.title = isBlank ? 'Select a base image or installer ISO to launch' : '';
      }
      if (sourcePrompt && sourcePromptText) {
        sourcePrompt.classList.toggle('hidden', !isBlank);
        if (isBlank) {
          sourcePromptText.textContent = baseImages.length === 0
            ? (isos.length === 0
              ? 'No base image or installer ISO installed yet. Pull Omarchy Cloud to launch a VM.'
              : 'Blank-disk launch is disabled. Select an installer ISO in More options or pull Omarchy Cloud.')
            : 'Blank-disk launch is disabled. Select a base template or installer ISO in More options.';
        }
      }
    };
    sourceSelect?.addEventListener('change', syncSourceGuard);
    syncSourceGuard();

    card.querySelector('#nv-pull-cloud-btn')?.addEventListener('click', () => {
      closeModal();
      startOmarchyShortcutPull('omarchy-cloud', '⬇ Pull Omarchy Cloud', null);
    });

    card.querySelectorAll('#nv-mode-picker [data-mode]').forEach((btn) => {
      btn.addEventListener('click', () => {
        selectedMode = btn.dataset.mode;
        card.querySelectorAll('#nv-mode-picker [data-mode]').forEach((b) => b.classList.toggle('selected', b === btn));
        syncHeadlessForMode();
        if (!nameTouched) {
          nameInput.value = nextSuggestedVMName(selectedMode === 'full' ? 'omarchy' : 'tiny');
        }
      });
    });

    card.querySelectorAll('#nv-size-pills [data-preset]').forEach((btn) => {
      btn.addEventListener('click', () => {
        selectedPreset = btn.dataset.preset;
        card.querySelectorAll('#nv-size-pills [data-preset]').forEach((b) => b.classList.toggle('selected', b === btn));
      });
    });

    const passInput = card.querySelector('#nv-pass');
    bindPasswordToggle(passInput, card.querySelector('#nv-pass-eye'));
    card.querySelector('#nv-pass-gen').addEventListener('click', () => {
      const chars = 'abcdefghjkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789';
      const arr = new Uint8Array(14);
      crypto.getRandomValues(arr);
      passInput.value = Array.from(arr, (b) => chars[b % chars.length]).join('');
      passInput.type = 'text';
      card.querySelector('#nv-pass-eye').textContent = 'Hide';
    });

    const pwlessEl = card.querySelector('#nv-pwless');
    const accountPill = card.querySelector('#nv-account-pill');
    if (pwlessEl && accountPill) {
      pwlessEl.addEventListener('change', () => {
        accountPill.textContent = pwlessEl.checked
          ? 'Passwordless auto-login ON · SSH keys injected'
          : 'Passwordless auto-login OFF · SSH keys injected';
      });
    }

    pfList = card.querySelector('#nv-pf-list');
    const appendPortForwardRow = (pf = {}) => {
      const row = document.createElement('div');
      row.className = 'inline-row-item';
      row.innerHTML =
        `<input class="input mono" type="number" placeholder="Host (8080)" data-pf-host value="${pf.host_port ? esc(pf.host_port) : ''}">` +
        `<input class="input mono" type="number" placeholder="Guest (80)" data-pf-guest value="${pf.guest_port ? esc(pf.guest_port) : ''}">` +
        `<select class="select mono" data-pf-proto><option value="tcp"${pf.protocol !== 'udp' ? ' selected' : ''}>tcp</option><option value="udp"${pf.protocol === 'udp' ? ' selected' : ''}>udp</option></select>` +
        '<button type="button" class="btn btn-ghost btn-xs">✕</button>';
      row.querySelector('button').addEventListener('click', () => row.remove());
      pfList.appendChild(row);
    };
    card.querySelector('#nv-add-pf').addEventListener('click', () => appendPortForwardRow());

    const cloudInitInput = card.querySelector('#nv-cloud-init');
    const devboxDetails = card.querySelector('#nv-devbox-details');
    card.querySelectorAll('#nv-recipe-pills [data-recipe-name]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const recName = btn.dataset.recipeName;
        if (selectedRecipe === recName) {
          selectedRecipe = '';
          card.querySelectorAll('#nv-recipe-pills [data-recipe-name]').forEach((b) => b.classList.remove('selected'));
          selectedPreset = hasHostDefault ? '' : 'small';
          card.querySelectorAll('#nv-size-pills [data-preset]').forEach((b) => b.classList.toggle('selected', b.dataset.preset === selectedPreset));
          if (cloudInitInput) cloudInitInput.value = defs.default_cloud_init || '';
          if (!nameTouched) nameInput.value = nextSuggestedVMName(selectedMode === 'full' ? 'omarchy' : 'tiny');
          return;
        }
        const rec = recipes.find((r) => r.name === recName);
        if (!rec) return;
        selectedRecipe = rec.name;
        card.querySelectorAll('#nv-recipe-pills [data-recipe-name]').forEach((b) => b.classList.toggle('selected', b === btn));
        if (!nameTouched) {
          nameInput.value = nextSuggestedVMName(rec.name);
        }
        if (rec.mode === 'tiny' || rec.mode === 'full') {
          selectedMode = rec.mode;
          card.querySelectorAll('#nv-mode-picker [data-mode]').forEach((b) => b.classList.toggle('selected', b.dataset.mode === selectedMode));
          syncHeadlessForMode();
        }
        if (rec.preset) {
          selectedPreset = rec.preset;
          card.querySelectorAll('#nv-size-pills [data-preset]').forEach((b) => b.classList.toggle('selected', b.dataset.preset === selectedPreset));
        }
        if (rec.image && sourceSelect) {
          const optVal = `base:${rec.image}`;
          if (Array.from(sourceSelect.options).some((o) => o.value === optVal)) {
            sourceSelect.value = optVal;
            syncSourceGuard();
          }
        }
        if (Array.isArray(rec.ports) && rec.ports.length > 0 && pfList) {
          pfList.innerHTML = '';
          rec.ports.forEach((pf) => appendPortForwardRow(pf));
        }
        if (cloudInitInput) {
          cloudInitInput.value = rec.cloud_init || '';
        }
        if (devboxDetails && rec.cloud_init) {
          devboxDetails.open = true;
        }
      });
    });
  }

  // ---- Image Pull & Import Modals ----
  async function startOmarchyShortcutPull(shortcut, label, triggerBtn) {
    const run = async () => {
      const job = await api('POST', '/api/v1/images/pull', { url: shortcut });
      upsertPullJob(job);
      toast(`Downloading ${job.name || label}...`, 'success');
      if (state.view !== 'settings' && !(state.view === 'instances' && state.vms.length === 0)) {
        navigate('settings', null, null, true, { settingsTarget: 'images' });
      } else {
        patchPullJobsUI();
      }
    };
    if (triggerBtn) {
      await withBusyButton(triggerBtn, 'Starting...', run, 'Pull failed');
      triggerBtn.disabled = false;
      triggerBtn.textContent = triggerBtn.dataset.idleLabel || label;
    } else {
      try { await run(); } catch (err) { toast(`Pull failed: ${err.message}`, 'error'); }
    }
  }

  function openPullImageModal() {
    showFormModal({
      title: 'Pull Image or ISO from URL',
      formId: 'pull-img-form',
      submitText: 'Start Download',
      busyText: 'Starting...',
      errPrefix: 'Pull failed',
      bodyHTML: `
        <div class="field">
          <label for="pull-url">HTTPS URL or Shortcut</label>
          <input class="input mono" id="pull-url" name="url" required placeholder="omarchy-cloud, omarchy-vm, omarchy-iso, or https://...">
          <span class="hint-text">Built-in shortcuts: <code class="mono">omarchy-cloud</code>, <code class="mono">omarchy-cloud-edge</code>, <code class="mono">omarchy-vm</code>, <code class="mono">omarchy-iso</code>. Supports <code class="mono">.qcow2</code>, <code class="mono">.raw</code>, <code class="mono">.raw.zst</code>, <code class="mono">.gz</code>, <code class="mono">.iso</code>.</span>
        </div>
        <div class="form-grid-2">
          <div class="field">
            <label for="pull-name">Name (optional)</label>
            <input class="input mono" id="pull-name" name="name" placeholder="Auto-derived from URL">
          </div>
          <div class="field">
            <label for="pull-kind">Kind</label>
            <select class="select" id="pull-kind" name="kind">
              <option value="base">Base Disk Template</option>
              <option value="iso">Installer ISO</option>
            </select>
          </div>
        </div>
        <div class="field">
          <label for="pull-sha256">SHA256 (optional)</label>
          <input class="input mono" id="pull-sha256" name="sha256" placeholder="64-char hex digest">
        </div>
        ${toggleRow({ name: 'tiny_ready', title: 'Omarchy Tiny Ready', desc: 'Prepped for Omarchy Tiny seed provisioning', checked: true })}
      `,
      onSubmit: async (form, fd) => {
        const job = await api('POST', '/api/v1/images/pull', {
          url: String(fd.get('url') || '').trim(),
          name: String(fd.get('name') || '').trim(),
          kind: fd.get('kind') || 'base',
          sha256: String(fd.get('sha256') || '').trim(),
          tiny_ready: form.elements.tiny_ready.checked
        });
        closeModal();
        upsertPullJob(job);
        toast(`Downloading "${job.name || 'image'}"...`, 'success');
        if (state.view !== 'settings' && !(state.view === 'instances' && state.vms.length === 0)) {
          navigate('settings', null, null, true, { settingsTarget: 'images' });
        } else {
          patchPullJobsUI();
        }
      }
    });
  }

  function openImportImageModal() {
    showFormModal({
      title: 'Import Local Image or ISO',
      formId: 'import-img-form',
      submitText: 'Import',
      busyText: 'Importing...',
      errPrefix: 'Import failed',
      bodyHTML: `
        <div class="form-grid-2">
          <div class="field"><label>Image Name</label><input class="input mono" name="name" required placeholder="omarchy-base"></div>
          <div class="field">
            <label>Kind</label>
            <select class="select" name="kind">
              <option value="base">Base Disk Template</option>
              <option value="iso">Installer ISO</option>
            </select>
          </div>
        </div>
        <div class="field"><label>Local File Path on Host</label><input class="input mono" name="source_path" required placeholder="/home/user/Downloads/omarchy.qcow2"></div>
        <div class="field"><label>Description (optional)</label><input class="input" name="description" placeholder="Golden Omarchy image"></div>
        ${toggleRow({ name: 'tiny_ready', title: 'Omarchy Tiny Ready', desc: 'Supports instant Tiny/Full provisioning', checked: true })}
        ${toggleRow({ name: 'copy', title: 'Copy into Storage Pool', desc: 'Keeps VMs safe if the source file moves', checked: true })}
      `,
      onSubmit: async (form, fd) => {
        const res = await api('POST', '/api/v1/images/import', {
          name: String(fd.get('name') || '').trim(),
          source_path: String(fd.get('source_path') || '').trim(),
          kind: fd.get('kind') || 'base',
          description: String(fd.get('description') || '').trim(),
          tiny_ready: form.elements.tiny_ready.checked,
          copy: form.elements.copy.checked
        });
        closeModal();
        toast(`Imported "${res.name}"`, 'success');
        await refreshImages();
      }
    });
  }

  // ---- Clone / Branch / Import VM / Seal Modals ----
  function openCloneModal(srcName, snapshotName = '') {
    const isSnap = Boolean(snapshotName);
    const defaultTarget = isSnap
      ? `${srcName}-${snapshotName.replace(/[^a-zA-Z0-9._-]/g, '-').slice(0, 20)}`
      : `${srcName}-clone`;

    showFormModal({
      title: isSnap ? `Branch "${srcName}" @ ${snapshotName}` : `Clone "${srcName}"`,
      formId: 'clone-vm-form',
      submitText: isSnap ? 'Create Branch' : 'Clone',
      busyText: 'Cloning...',
      errPrefix: 'Clone failed',
      sizeClass: 'modal-sm',
      bodyHTML: `
        ${isSnap ? `<div class="hint-text">Creates a fresh independent VM branched from <code class="mono" style="color:var(--cyan)">${esc(snapshotName)}</code>.</div>` : ''}
        <div class="field"><label>New Instance Name</label><input class="input mono" name="target_name" required pattern="[a-zA-Z0-9][a-zA-Z0-9._\\-]*" value="${esc(defaultTarget)}"></div>
        ${toggleRow({ name: 'start_now', title: 'Start Immediately', desc: 'Boot after cloning', checked: true })}
      `,
      onSubmit: async (form, fd) => {
        const payload = {
          target_name: String(fd.get('target_name') || '').trim(),
          start_now: form.elements.start_now.checked
        };
        if (isSnap) payload.snapshot = snapshotName;
        const res = await api('POST', `/api/v1/vms/${encodeURIComponent(srcName)}/clone`, payload);
        closeModal();
        toast(isSnap ? `Branched "${res.name}"` : `Cloned to "${res.name}"`, 'success');
        await refreshVMs(false);
        navigate('vm', res.name, res.state === 'running' ? 'terminal' : 'settings');
      }
    });
  }

  function openImportVMModal() {
    showFormModal({
      title: 'Import Portable VM Archive',
      formId: 'import-vm-form',
      submitText: 'Import VM',
      busyText: 'Importing...',
      errPrefix: 'Import failed',
      sizeClass: 'modal-sm',
      bodyHTML: `
        <div class="field">
          <label for="imp-vm-path">Archive Path on Host (.tar.gz)</label>
          <input class="input mono" id="imp-vm-path" name="archive_path" required placeholder="/home/user/dev.omamox.tar.gz">
        </div>
        <div class="field">
          <label for="imp-vm-name">Instance Name (optional)</label>
          <input class="input mono" id="imp-vm-name" name="name" pattern="[a-zA-Z0-9][a-zA-Z0-9._\\-]*" placeholder="Keep original name">
        </div>
      `,
      onSubmit: async (_form, fd) => {
        const res = await api('POST', '/api/v1/vms/import', {
          archive_path: String(fd.get('archive_path') || '').trim(),
          name: String(fd.get('name') || '').trim()
        });
        closeModal();
        upsertVM(res);
        toast(`Imported "${res.name}"`, 'success');
        await refreshVMs(false);
        navigate('vm', res.name, 'settings');
      }
    });
  }

  function openSealModal(vmName) {
    const vm = getVM(vmName);
    const isRunning = vm && vm.state === 'running';
    showFormModal({
      title: `Seal "${vmName}" as Base Image`,
      formId: 'seal-vm-form',
      submitText: 'Seal Image',
      busyText: isRunning ? 'Prepping & Sealing...' : 'Sealing...',
      errPrefix: 'Seal failed',
      sizeClass: 'modal-sm',
      bodyHTML: `
        ${isRunning ? '<div class="hint-text">This running VM will be auto-prepped via guest agent, shut down cleanly, and sealed into a reusable base image.</div>' : ''}
        <div class="field"><label>Base Image Name</label><input class="input mono" name="image_name" required pattern="[a-zA-Z0-9][a-zA-Z0-9._\\-]*" value="${esc(vmName)}-base"></div>
        <div class="field"><label>Description</label><input class="input" name="description" placeholder="Sealed from ${esc(vmName)}"></div>
        ${toggleRow({ name: 'tiny_ready', title: 'Omarchy Tiny Ready', desc: 'Supports instant Tiny/Full provisioning', checked: true })}
      `,
      onSubmit: async (form, fd) => {
        const img = await api('POST', `/api/v1/vms/${encodeURIComponent(vmName)}/seal`, {
          image_name: String(fd.get('image_name') || '').trim(),
          description: String(fd.get('description') || '').trim(),
          tiny_ready: form.elements.tiny_ready.checked
        });
        closeModal();
        toast(`Sealed base image "${img.name}"`, 'success');
        await Promise.all([refreshImages(), refreshVMs(true)]);
      }
    });
  }

  // ---- Global Event Delegation & Keyboard Shortcuts ----
  async function toggleVMRecording(vmName, btn) {
    const cur = state.recordingCache[vmName];
    const isActive = Boolean(cur && cur.active);
    if (btn) btn.disabled = true;
    try {
      if (isActive) {
        const st = await api('POST', `/api/v1/vms/${encodeURIComponent(vmName)}/record/stop`);
        state.recordingCache[vmName] = st;
        renderTopbar();
        toast(`Saved recording: ${st.path || vmName + '.mp4'}`, 'success', 5500);
      } else {
        const st = await api('POST', `/api/v1/vms/${encodeURIComponent(vmName)}/record/start`, {});
        state.recordingCache[vmName] = st;
        renderTopbar();
        toast(`Recording ${vmName}...`, 'info');
      }
    } catch (err) {
      if (btn) btn.disabled = false;
      toast(`Recording failed: ${err.message}`, 'error');
    }
  }

  async function captureVMScreenshot(vmName, btn) {
    if (btn) btn.disabled = true;
    try {
      const res = await fetch(`/api/v1/vms/${encodeURIComponent(vmName)}/screenshot`, {
        method: 'GET',
        credentials: 'same-origin'
      });
      if (!res.ok) {
        let msg = `HTTP ${res.status}`;
        try {
          const data = await res.json();
          if (data && data.error) msg = data.error;
        } catch (_) {}
        throw new Error(msg);
      }
      const blob = await res.blob();
      const dlURL = URL.createObjectURL(blob);
      const a = document.createElement('a');
      const stamp = new Date().toISOString().replace(/[:.]/g, '-').slice(0, 19);
      a.href = dlURL;
      a.download = `${vmName}-${stamp}.png`;
      document.body.appendChild(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(dlURL), 1000);
      toast(`Screenshot saved for ${vmName}`, 'success');
    } catch (err) {
      toast(`Screenshot failed: ${err.message}`, 'error');
    } finally {
      if (btn) btn.disabled = false;
    }
  }

  const ACTION_HANDLERS = {
    'new-vm': () => openNewVMModal(),
    'scratch-tiny': (el) => launchScratchTiny(el),
    'import-vm': () => openImportVMModal(),
    'import-image': () => openImportImageModal(),
    'pull-omarchy-cloud': (el) => startOmarchyShortcutPull('omarchy-cloud', '⬇ Pull Omarchy Cloud', el),
    'pull-omarchy-iso': (el) => startOmarchyShortcutPull('omarchy-iso', '⬇ Pull Omarchy 4.6.3 ISO', el),
    'pull-image-url': () => openPullImageModal()
  };

  document.addEventListener('click', (e) => {
    if (state.dropdownOpen && !e.target.closest('.dropdown-menu') && !e.target.closest('[data-gliff-menu], [data-vm-more-menu]')) {
      closeDropdown();
    }

    const copyEl = e.target.closest('[data-copy-text]');
    if (copyEl) {
      e.stopPropagation();
      return copyToClipboard(copyEl.dataset.copyText, copyEl.dataset.copyLabel || 'Copied to clipboard');
    }

    if (e.target.closest('#mobile-menu-btn')) {
      e.stopPropagation();
      return toggleSidebar();
    }
    if (e.target.closest('#sidebar-backdrop, #sidebar-close-btn')) {
      return setSidebarOpen(false);
    }

    const navBtn = e.target.closest('[data-view]');
    if (navBtn) return navigate(navBtn.dataset.view);

    if (e.target.closest('#brand-home-btn, #btn-back-instances')) return navigate('instances');

    if (e.target.closest('#sidebar-qr-btn')) {
      setSidebarOpen(false);
      return openPhoneQRModal();
    }

    if (e.target.closest('#sidebar-warm-pill')) {
      return navigate('settings', null, null, true, { settingsTarget: 'images' });
    }

    const actionEl = e.target.closest('[data-action]');
    if (actionEl && Object.prototype.hasOwnProperty.call(ACTION_HANDLERS, actionEl.dataset.action)) {
      return ACTION_HANDLERS[actionEl.dataset.action](actionEl);
    }

    const gliffMenu = e.target.closest('[data-gliff-menu]');
    if (gliffMenu) {
      e.stopPropagation();
      return openGliffDropdown(gliffMenu, gliffMenu.dataset.gliffMenu);
    }

    const moreMenu = e.target.closest('[data-vm-more-menu]');
    if (moreMenu) {
      e.stopPropagation();
      return openVMMoreDropdown(moreMenu, moreMenu.dataset.vmMoreMenu);
    }

    const recBtn = e.target.closest('[data-vm-record-toggle]');
    if (recBtn) {
      e.stopPropagation();
      return toggleVMRecording(recBtn.dataset.vmRecordToggle, recBtn);
    }

    const shotBtn = e.target.closest('[data-vm-screenshot]');
    if (shotBtn) {
      e.stopPropagation();
      return captureVMScreenshot(shotBtn.dataset.vmScreenshot, shotBtn);
    }

    const openVM = e.target.closest('[data-open-vm]');
    if (openVM) return navigate('vm', openVM.dataset.openVm, openVM.dataset.openTab || null);

    const vmAct = e.target.closest('[data-vm-act]');
    if (vmAct) {
      e.stopPropagation();
      const { vmAct: act, vm: vmName } = vmAct.dataset;
      if (act === 'force-stop') confirmForceStop(vmName);
      else vmPowerAction(vmName, act);
      return;
    }

    if (e.target.id === 'modal-root') closeModal();
  });

  document.addEventListener('keydown', (e) => {
    if (state.auth.locked) return;
    const modalOpen = !document.getElementById('modal-root')?.classList.contains('hidden');

    if (e.key === 'Escape') {
      if (document.getElementById('app')?.classList.contains('sidebar-open')) {
        setSidebarOpen(false);
        return;
      }
      if (state.dropdownOpen) {
        closeDropdown();
        return;
      }
      if (modalOpen) {
        closeModal();
        return;
      }
    }

    if (modalOpen) return;

    const tag = (document.activeElement?.tagName || '').toLowerCase();
    const inEditable = tag === 'input' || tag === 'textarea' || tag === 'select' || document.activeElement?.isContentEditable;
    const inInteractiveVM = state.view === 'vm' && (state.vmTab === 'terminal' || state.vmTab === 'screen');
    const inVNC = document.activeElement?.id === 'vnc-canvas';
    if (inEditable || inInteractiveVM || inVNC) return;

    if (e.key === 'n' && !e.ctrlKey && !e.metaKey && !e.altKey) {
      e.preventDefault();
      openNewVMModal();
    } else if (e.key === '/' && !e.ctrlKey && !e.metaKey && !e.altKey) {
      if (state.view === 'instances') {
        const search = document.getElementById('vm-filter-input');
        if (search) {
          e.preventDefault();
          search.focus();
        }
      }
    }
  });

  window.addEventListener('hashchange', () => {
    teardownVNC();
    applyInitialRoute();
    if (state.auth.locked) return;
    renderSidebar();
    renderTopbar();
    renderWorkspace();
    loadViewData();
    if (state.pendingOpenNew) {
      state.pendingOpenNew = false;
      openNewVMModal();
    }
  });

  // ---- Boot ----
  async function init() {
    document.documentElement.dataset.theme = 'omarchy';
    setupDynamicViewport();
    bindAuthUI();

    const unlockData = parseHashUnlock();
    if (unlockData) {
      const targetHash = unlockData.next ? `#${unlockData.next}` : '#instances';
      history.replaceState(null, '', location.pathname + location.search + targetHash);
      applyRoute(unlockData.next || 'instances', { allowRedirectHash: true });
      try {
        await api('POST', '/api/v1/auth/login', { token: unlockData.token }, { skipAuthLock: true });
        state.auth.required = true;
        state.auth.authenticated = true;
        state.auth.locked = false;
        try {
          const st = await api('GET', '/api/v1/auth/status', undefined, { skipAuthLock: true });
          if (st && typeof st.auth_required === 'boolean') state.auth.required = st.auth_required;
        } catch (_) {}
        syncLockButton();
        hideAuthOverlay();
        startApp();
        return;
      } catch (err) {
        state.auth.required = true;
        state.auth.authenticated = false;
        syncLockButton();
        showAuthOverlay(
          err && err.status === 401
            ? 'Unlock link token is invalid or expired. Enter the host API token.'
            : (err && err.message) || 'Auto-unlock failed.'
        );
        return;
      }
    }

    applyInitialRoute();

    try {
      const status = await api('GET', '/api/v1/auth/status', undefined, { skipAuthLock: true });
      const required = Boolean(status && status.auth_required);
      const authenticated = Boolean(status && status.authenticated);
      state.auth.required = required;
      state.auth.authenticated = authenticated || !required;
      syncLockButton();
      if (required && !authenticated) {
        showAuthOverlay();
        return;
      }
    } catch (err) {
      if (err && err.status && err.status !== 404) {
        enterLockedState(err.message || 'Authentication required');
        return;
      }
      state.auth.required = false;
      state.auth.authenticated = true;
      syncLockButton();
    }

    hideAuthOverlay();
    startApp();
  }

  init();
})();
