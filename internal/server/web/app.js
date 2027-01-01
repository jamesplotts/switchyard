(() => {
  'use strict';

  const state = {
    version: 'dev',
    settings: {},
    system: {},
    appInstall: {},
    mods: [],
    detected: [],
    logs: [],
    watch: null,
    selfUpdate: null,
    filter: 'all',
    sort: 'action',
    search: '',
    activeView: 'mods',
    drawerModId: null,
    progress: {}, // modId -> { phase, percent, message }
    clearTokens: { gh: false, gl: false, gt: false },
    discover: {
      loaded: false,
      loading: false,
      query: '',
      mode: 'all',
      sort: 'updated',
      page: 1,
      depLookup: '',
      results: null,
      error: '',
      spotlightSlug: '',
      spotlightMod: null,
      spotlightLoading: false,
      showSiteList: false,
    },
  };

  // --- Helpers ---
  const $ = (sel) => document.querySelector(sel);
  const $$ = (sel) => Array.from(document.querySelectorAll(sel));

  function esc(s) {
    return String(s ?? '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function formatBytes(bytes) {
    if (!bytes || bytes <= 0) return '';
    if (bytes >= 1 << 20) return (bytes / (1 << 20)).toFixed(1) + ' MB';
    if (bytes >= 1 << 10) return (bytes / (1 << 10)).toFixed(1) + ' KB';
    return bytes + ' B';
  }

  function formatDate(iso) {
    if (!iso) return '—';
    const d = new Date(iso);
    if (isNaN(d.getTime())) return iso;
    return d.toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' });
  }

  function formatTime(iso) {
    if (!iso) return '';
    const d = new Date(iso);
    if (isNaN(d.getTime())) return '';
    return d.toLocaleTimeString(undefined, { hour12: false });
  }

  function renderMarkdown(md) {
    if (!md || !md.trim()) return '<p class="muted">No release notes provided.</p>';
    const lines = esc(md).replace(/\r\n/g, '\n').split('\n');
    let html = '';
    let inList = false;
    for (const rawLine of lines) {
      const line = rawLine.trim();
      if (!line) {
        if (inList) { html += '</ul>'; inList = false; }
        continue;
      }
      const fmt = (txt) => txt
        .replace(/`([^`]+)`/g, '<code>$1</code>')
        .replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>')
        .replace(/\*([^*]+)\*/g, '<em>$1</em>')
        .replace(/\[([^\]]+)\]\((https?:\/\/[^)]+)\)/g, '<a href="$2" target="_blank" rel="noopener">$1</a>');

      if (/^#{1,4}\s+/.test(line)) {
        if (inList) { html += '</ul>'; inList = false; }
        html += `<h4>${fmt(line.replace(/^#{1,4}\s+/, ''))}</h4>`;
      } else if (/^[-*+]\s+/.test(line)) {
        if (!inList) { html += '<ul>'; inList = true; }
        html += `<li>${fmt(line.replace(/^[-*+]\s+/, ''))}</li>`;
      } else {
        if (inList) { html += '</ul>'; inList = false; }
        html += `<p>${fmt(line)}</p>`;
      }
    }
    if (inList) html += '</ul>';
    return html;
  }

  function providerBadge(p) {
    switch (p) {
      case 'github': return 'GitHub';
      case 'gitlab': return 'GitLab';
      case 'gitea': return 'Gitea';
      case 'local': return 'Local';
      default: return 'Git';
    }
  }

  async function api(path, opts = {}) {
    const res = await fetch(path, {
      ...opts,
      headers: {
        'Content-Type': 'application/json',
        'X-Switchyard-Request': '1',
        ...(opts.headers || {}),
      },
    });
    let data = {};
    try { data = await res.json(); } catch (_) {}
    if (!res.ok) {
      throw new Error(data.error || `Request failed (${res.status})`);
    }
    return data;
  }

  function toast(msg, kind = 'info') {
    const el = document.createElement('div');
    el.className = `toast ${kind}`;
    el.textContent = msg;
    $('#toast-stack').appendChild(el);
    setTimeout(() => el.remove(), 4200);
  }

  // --- Bootstrap & SSE ---
  async function bootstrap() {
    try {
      const data = await api('/api/bootstrap');
      state.version = data.version || '0.1.0';
      state.settings = data.settings || {};
      state.system = data.system || {};
      state.appInstall = data.appInstall || {};
      state.mods = data.mods || [];
      state.logs = data.logs || [];
      state.site = data.site || null;
      state.watch = data.watch || null;
      state.selfUpdate = data.selfUpdate || null;
      renderAll();
      renderSiteNews();
      renderWatchPending();
      renderSelfUpdate();
      applyInitialRoute();
      connectSSE();
      loadDetected();

      if (state.settings.checkOnStartup && state.mods.length > 0) {
        checkAllMods(true);
      }
    } catch (err) {
      toast('Failed to load Switchyard: ' + err.message, 'error');
    }
  }

  function connectSSE() {
    const es = new EventSource('/api/events');
    es.onmessage = (evt) => {
      try {
        const ev = JSON.parse(evt.data);
        if (ev.type === 'progress' && ev.modId) {
          if (ev.phase === 'done' || ev.phase === 'error') {
            delete state.progress[ev.modId];
          } else {
            state.progress[ev.modId] = {
              phase: ev.phase,
              percent: ev.percent || 0,
              message: ev.message || '',
            };
          }
          renderModTable();
        } else if (ev.type === 'log') {
          state.logs.unshift(ev);
          if (state.logs.length > 200) state.logs.length = 200;
          if (state.activeView === 'logs') renderLogs();
        } else if (ev.type === 'state_changed') {
          refreshMods();
          if (state.activeView === 'detected') loadDetected();
        }
      } catch (_) {}
    };
  }

  async function refreshMods() {
    try {
      const data = await api('/api/mods');
      state.mods = data.mods || [];
      if (data.system) state.system = data.system;
      if (data.site) { state.site = data.site; renderSiteNews(); }
      if (data.watch) { state.watch = data.watch; renderWatchPending(); renderWatchStatus(); }
      if (data.selfUpdate) { state.selfUpdate = data.selfUpdate; renderSelfUpdate(); }
      renderSidebar();
      renderStats();
      renderModTable();
      renderLinkBlurb();
      renderDiscoverSpotlight();
      if (state.drawerModId) renderDrawer(state.drawerModId);
    } catch (_) {}
  }

  async function loadDetected() {
    try {
      const data = await api('/api/detected');
      state.detected = data.mods || [];
      $('#nav-detected-count').textContent = String(state.detected.length);
      renderLinkBlurb();
      $('#detected-dir-label').textContent = data.modsDir || 'Not configured';
      renderDetected();
    } catch (_) {}
  }

  // --- Rendering ---
  function renderAll() {
    renderLinkBlurb();
    renderSidebar();
    renderStats();
    renderModTable();
    renderSettings();
    renderLogs();
  }

  function renderSidebar() {
    $('#sidebar-version').textContent = 'v' + state.version;
    const dir = state.settings.modsDir || '';
    $('#sidebar-mods-path').textContent = dir || 'Not configured';
    $('#sidebar-mods-path').title = dir;
    const dot = $('#sidebar-dir-dot');
    dot.className = 'status-dot ' + (dir ? 'ok' : 'warn');

    const rate = state.system?.githubRate;
    if (rate && rate.limit > 0) {
      $('#sidebar-rate').textContent = `GitHub API: ${rate.remaining}/${rate.limit}`;
    } else {
      $('#sidebar-rate').textContent = state.settings.hasGitHubToken ? 'GitHub: Token set' : 'GitHub: Unauth (60/hr)';
    }

    const updates = state.mods.filter((m) => m.hasUpdate).length;
    for (const badge of [$('#nav-updates-badge'), $('#mobile-updates-badge')]) {
      if (!badge) continue;
      if (updates > 0) {
        badge.textContent = String(updates);
        badge.classList.remove('hidden');
      } else {
        badge.classList.add('hidden');
      }
    }
  }

  function renderStats() {
    const total = state.mods.length;
    const enabled = state.mods.filter((m) => m.installedVersion && m.enabled).length;
    const updates = state.mods.filter((m) => m.hasUpdate).length;
    const inactive = state.mods.filter((m) => !m.installedVersion || !m.enabled).length;

    $('#stat-total').textContent = String(total);
    $('#stat-enabled').textContent = String(enabled);
    $('#stat-updates').textContent = String(updates);
    $('#stat-inactive').textContent = String(inactive);

    const btnAll = $('#btn-update-all');
    if (updates > 0) {
      $('#update-all-count').textContent = String(updates);
      btnAll.classList.remove('hidden');
    } else {
      btnAll.classList.add('hidden');
    }
  }

  function modActionRank(m) {
    const isLocal = m.resolvedProvider === 'local';
    if (!isLocal && m.installedVersion && m.hasUpdate) return 0;               // Git Updatable
    if (isLocal && m.installedVersion && m.manualUpdateAvailable) return 1;    // Newer manual/Nexus version seen
    if (!isLocal && !m.installedVersion) return 2;                             // Install
    if (!isLocal && m.installedVersion) return 3;                              // Up to date (Reinstall)
    return 4;                                                                  // Local (Link Repo)
  }

  function modStateRank(m) {
    if (m.installedVersion && m.enabled) return 0;
    if (m.installedVersion && !m.enabled) return 1;
    return 2;
  }

  function compareModNames(a, b) {
    return (a.displayName || a.name || '').localeCompare(
      b.displayName || b.name || '',
      undefined,
      { sensitivity: 'base' }
    );
  }

  function sortMods(list) {
    const mode = state.sort || 'action';
    return list.slice().sort((a, b) => {
      if (mode === 'action') {
        const d = modActionRank(a) - modActionRank(b);
        if (d !== 0) return d;
        return compareModNames(a, b);
      }
      if (mode === 'published') {
        const ta = a.latestPublishedAt ? Date.parse(a.latestPublishedAt) || 0 : 0;
        const tb = b.latestPublishedAt ? Date.parse(b.latestPublishedAt) || 0 : 0;
        if (tb !== ta) return tb - ta;
        return compareModNames(a, b);
      }
      if (mode === 'state') {
        const d = modStateRank(a) - modStateRank(b);
        if (d !== 0) return d;
        return compareModNames(a, b);
      }
      return compareModNames(a, b);
    });
  }

  function filteredMods() {
    const q = state.search.trim().toLowerCase();
    const list = state.mods.filter((m) => {
      if (state.filter === 'updates' && !m.hasUpdate && !m.manualUpdateAvailable) return false;
      if (state.filter === 'installed' && !m.installedVersion) return false;
      if (state.filter === 'local' && m.resolvedProvider !== 'local') return false;
      if (state.filter === 'not_installed' && m.installedVersion) return false;
      if (state.filter === 'disabled' && (!m.installedVersion || m.enabled)) return false;
      if (q) {
        const hay = [m.displayName, m.name, m.author, m.identifier, m.repoDisplayPath, m.installedFolder]
          .filter(Boolean).join(' ').toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
    return sortMods(list);
  }

  function renderModTable() {
    const tbody = $('#mod-tbody');
    const empty = $('#mods-empty');
    const list = filteredMods();

    if (state.mods.length === 0) {
      tbody.innerHTML = '';
      empty.classList.remove('hidden');
      return;
    }
    empty.classList.add('hidden');

    if (list.length === 0) {
      tbody.innerHTML = `<tr><td colspan="5" class="muted" style="text-align:center;padding:28px;">No mods match the current filter.</td></tr>`;
      return;
    }

    tbody.innerHTML = list.map((m) => {
      const prog = state.progress[m.id];
      const rowClasses = [];
      if (m.hasUpdate || m.manualUpdateAvailable) rowClasses.push('row-update');
      if (m.installedVersion && !m.enabled) rowClasses.push('row-disabled');

      // State pill
      let stateHtml = '';
      if (!m.installedVersion) {
        stateHtml = `<span class="state-btn state-uninstalled">Not Installed</span>`;
      } else if (m.enabled) {
        stateHtml = `<button class="state-btn state-enabled" data-act="disable" data-id="${esc(m.id)}" title="Click to disable (moves mod to staging)">● Enabled</button>`;
      } else {
        stateHtml = `<button class="state-btn state-disabled" data-act="enable" data-id="${esc(m.id)}" title="Click to enable (moves mod back to Railroader/Mods)">○ Disabled</button>`;
      }

      // Tags
      const tags = [];
      if (m.installedVersion) {
        tags.push(m.isDll ? `<span class="tag tag-dll">DLL</span>` : `<span class="tag tag-data">Data</span>`);
      }
      if (m.latestIsPrerelease) {
        tags.push(`<span class="tag tag-pre">Pre</span>`);
      }
      if (m.activeConflictsCount > 0) {
        tags.push(`<span class="tag tag-warn" title="${m.activeConflictsCount} active incompatible mod conflict(s)">⚠ Conflict</span>`);
      }
      if (m.missingDepsCount > 0) {
        tags.push(`<span class="tag tag-warn" title="Missing ${m.missingDepsCount} required dependency(s)">⚠ ${m.missingDepsCount} dep</span>`);
      }
      if (m.updateBreaksDeps) {
        tags.push(`<span class="tag tag-pre" title="Updating to ${esc(m.latestVersion)} would break another enabled mod's version pin">📌 Pinned</span>`);
      }

      const isLocal = m.resolvedProvider === 'local';

      // Version cell
      let verHtml = '';
      if (isLocal && m.installedVersion && m.manualUpdateAvailable && m.externalLatestVersion) {
        verHtml = `
          <div class="ver-stack">
            <div class="ver-line">
              <span class="muted">${esc(m.installedVersion)}</span>
              <span class="ver-arrow">→</span>
              <span class="ver-new">${esc(m.externalLatestVersion)}</span>
            </div>
            <span class="ver-badge-update">Newer Version Seen</span>
          </div>`;
      } else if (isLocal && m.installedVersion) {
        verHtml = `
          <div class="ver-stack">
            <div class="ver-line"><span>${esc(m.installedVersion)}</span></div>
            <span class="small muted">Local (unlinked)</span>
          </div>`;
      } else if (m.installedVersion && m.hasUpdate) {
        verHtml = `
          <div class="ver-stack">
            <div class="ver-line">
              <span class="muted">${esc(m.installedVersion)}</span>
              <span class="ver-arrow">→</span>
              <span class="ver-new">${esc(m.latestVersion)}</span>
            </div>
            <span class="ver-badge-update">Update Available</span>
          </div>`;
      } else if (m.installedVersion) {
        verHtml = `
          <div class="ver-stack">
            <div class="ver-line"><span class="ver-ok">✓ ${esc(m.installedVersion)}</span></div>
            <span class="small muted">Up to date</span>
          </div>`;
      } else {
        verHtml = `
          <div class="ver-stack">
            <div class="ver-line"><span class="muted">Latest: ${esc(m.latestVersion || '—')}</span></div>
            <span class="small muted">Not installed</span>
          </div>`;
      }

      // Release meta
      const sizeStr = formatBytes(m.latestAssetSize);
      const releaseMeta = isLocal
        ? (m.suggestedRepoUrl
            ? `<div class="small muted">Local install</div><div class="small text-amber">Found on railroadermods.com</div>`
            : m.noGitRepo
              ? `<div class="small muted">Manual / zip only</div><div class="small muted">No public Git repo</div>`
              : `<div class="small muted">Local install</div><div class="small muted">Link repo for updates</div>`)
        : `<div class="small">${esc(formatDate(m.latestPublishedAt))}</div>
           <div class="small muted mono">${esc(sizeStr || (m.latestIsSourceZip ? 'source zip' : '—'))}</div>`;

      // Primary action button
      const extPageUrl = m.externalPageUrl || m.nexusUrl || '';
      const extShortLabel = extPageUrl ? externalShortLabel(extPageUrl) : '';
      let primaryBtn = '';
      if (prog) {
        primaryBtn = `<button class="btn btn-secondary btn-sm" disabled>Working...</button>`;
      } else if (isLocal && !m.installedVersion) {
        primaryBtn = `<button class="btn btn-danger btn-sm" data-act="remove" data-id="${esc(m.id)}" title="Remove this uninstalled mod from Switchyard">✕ Remove</button>`;
      } else if (isLocal && m.suggestedRepoUrl) {
        primaryBtn = `<button class="btn btn-accent btn-sm" data-act="link-suggested" data-id="${esc(m.id)}" title="Link to ${esc(m.suggestedRepoUrl)} (found on railroadermods.com)">⚡ Link Repo</button>`;
      } else if (isLocal && m.manualUpdateAvailable && extPageUrl) {
        primaryBtn = `<a class="btn btn-accent btn-sm" href="${esc(extPageUrl)}" target="_blank" rel="noopener" title="Newer version ${esc(m.externalLatestVersion)} seen — open mod page to download into your Watch Folder">↗ Get ${esc(m.externalLatestVersion)}</a>`;
      } else if (isLocal && m.noGitRepo) {
        primaryBtn = extPageUrl
          ? `<a class="btn btn-subtle btn-sm" href="${esc(extPageUrl)}" target="_blank" rel="noopener" title="Open mod page in your browser">↗ ${esc(extShortLabel)}</a>`
          : '';
      } else if (isLocal) {
        primaryBtn = `<button class="btn btn-secondary btn-sm" data-act="details" data-id="${esc(m.id)}">+ Link Repo</button>`;
      } else if (!m.installedVersion) {
        primaryBtn = `<button class="btn btn-primary btn-sm" data-act="install" data-id="${esc(m.id)}">⬇ Install</button>`;
      } else if (m.hasUpdate) {
        primaryBtn = `<button class="btn btn-accent btn-sm" data-act="install" data-id="${esc(m.id)}">⬆ Update</button>`;
      } else {
        primaryBtn = `<button class="btn btn-subtle btn-sm" data-act="install" data-id="${esc(m.id)}" title="Reinstall latest version">↻ Reinstall</button>`;
      }

      const repoChipHtml = isLocal
        ? `<span class="repo-chip">Local Mod</span>`
        : `<a class="repo-chip" href="${esc(m.repoCanonicalUrl)}" target="_blank" rel="noopener">
             <span>${esc(providerBadge(m.resolvedProvider))}:</span>
             <span>${esc(m.repoDisplayPath)}</span>
           </a>`;

      const rateChipHtml = m.siteUrl
        ? `<a class="rate-chip" href="${esc(m.siteUrl)}#ratings" target="_blank" rel="noopener" title="Rate this mod on railroadermods.com">★ Rate Mod</a>`
        : '';

      const nexusChipHtml = (extPageUrl && !m.siteUrl)
        ? `<a class="nexus-chip" href="${esc(extPageUrl)}" target="_blank" rel="noopener" title="Open mod page on ${esc(externalHostLabel(extPageUrl))} in your browser">↗ ${esc(extShortLabel)}</a>`
        : '';

      const suggestChipHtml = (isLocal && m.installedVersion && m.identifier && !m.siteUrl && !m.inSiteIndex && !m.suggestedRepoUrl)
        ? `<button type="button" class="suggest-chip" data-suggest-mod="${esc(m.id)}" title="Suggest a GitHub/GitLab/Codeberg repo link for this mod on railroadermods.com">💡 Suggest Repo</button>`
        : '';

      const rightExtraBtn = isLocal
        ? `<button class="btn btn-subtle btn-sm" data-find-local="${esc(m.identifier || m.displayName)}" title="Search GitHub for this mod">⌕</button>`
        : `<button class="btn btn-subtle btn-sm" data-act="check" data-id="${esc(m.id)}" title="Check for updates now">↻</button>`;

      const progHtml = prog ? `
        <div class="progress-inline">
          <div>${esc(prog.message || prog.phase)}</div>
          <div class="progress-bar-track"><div class="progress-bar-fill" style="width:${Math.max(8, prog.percent)}%"></div></div>
        </div>` : '';

      const errHtml = m.lastError ? `<div class="mod-error-line">⚠ ${esc(m.lastError)}</div>` : '';

      return `
        <tr class="${rowClasses.join(' ')}">
          <td>${stateHtml}</td>
          <td>
            <div class="mod-title-row">
              <span class="mod-name" data-act="details" data-id="${esc(m.id)}">${esc(m.displayName)}</span>
              ${tags.join('')}
            </div>
            <div class="mod-sub-row">
              ${repoChipHtml}
              ${rateChipHtml}
              ${nexusChipHtml}
              ${suggestChipHtml}
              ${m.author ? `<span>by ${esc(m.author)}</span>` : ''}
              ${m.installedFolder ? `<span class="mono muted">Mods/${esc(m.installedFolder)}</span>` : ''}
            </div>
            ${progHtml}
            ${errHtml}
          </td>
          <td>${verHtml}</td>
          <td>${releaseMeta}</td>
          <td>
            <div class="row-actions">
              ${primaryBtn}
              <button class="btn btn-secondary btn-sm" data-act="details" data-id="${esc(m.id)}">Details</button>
              ${rightExtraBtn}
            </div>
          </td>
        </tr>`;
    }).join('');
  }

  function renderUnmanagedBanner() {
    const box = $('#unmanaged-banner');
    if (!box) return;
    const unmanaged = (state.detected || []).filter((m) => !m.managedBy);
    if (!unmanaged.length) {
      box.classList.add('hidden');
      box.innerHTML = '';
      return;
    }
    const names = unmanaged.slice(0, 5).map((m) => (m.info && m.info.name) || m.folderName);
    const extra = unmanaged.length > 5 ? ` and ${unmanaged.length - 5} more` : '';
    box.innerHTML = `
      <div class="unmanaged-banner-info">
        <strong>${unmanaged.length} unmanaged mod${unmanaged.length === 1 ? '' : 's'} found in Railroader/Mods</strong>
        <div class="unmanaged-banner-names">${esc(names.join(', '))}${esc(extra)}</div>
      </div>
      <div class="unmanaged-banner-actions">
        <button class="btn btn-secondary btn-sm" id="btn-unmanaged-open">Manage in Mods Folder</button>
        <button class="btn btn-primary btn-sm" id="btn-unmanaged-import-all">+ Import All</button>
      </div>`;
    box.classList.remove('hidden');
  }

  function renderDetected() {
    renderUnmanagedBanner();
    const tbody = $('#detected-tbody');
    const empty = $('#detected-empty');
    if (!state.detected.length) {
      tbody.innerHTML = '';
      empty.classList.remove('hidden');
      return;
    }
    empty.classList.add('hidden');
    // Put unmanaged folders first so mods copied manually into Railroader/Mods are never buried.
    const sorted = [...state.detected].sort((a, b) => {
      const aUn = !a.managedBy ? 0 : 1;
      const bUn = !b.managedBy ? 0 : 1;
      if (aUn !== bUn) return aUn - bUn;
      const aName = ((a.info && a.info.name) || a.folderName || '').toLowerCase();
      const bName = ((b.info && b.info.name) || b.folderName || '').toLowerCase();
      return aName.localeCompare(bName);
    });
    tbody.innerHTML = sorted.map((m) => {
      const info = m.info || {};
      const status = m.managedBy
        ? `<span class="tag tag-ok">Managed by Switchyard</span>`
        : `<span class="tag tag-dll">Unmanaged</span>`;

      let action = '';
      let suggestionHtml = '';
      if (m.managedBy) {
        action = `<button class="btn btn-subtle btn-sm" data-detected-open="${esc(m.managedBy)}">View in Mods</button>`;
      } else if (m.canRegisterRepo && m.detectedRepoUrl) {
        const btnLabel = m.suggestedFromSite ? '⚡ Link &amp; Track' : '+ Track Git Repo';
        const btnTitle = m.suggestedFromSite
          ? `Found on railroadermods.com — link and track ${m.detectedRepoUrl}`
          : `Track updates from ${m.detectedRepoUrl}`;
        if (m.suggestedFromSite) {
          const shortRepo = m.detectedRepoUrl.replace(/^https?:\/\//, '');
          const siteLink = m.suggestedSiteUrl
            ? `<a href="${esc(m.suggestedSiteUrl)}" target="_blank" rel="noopener">railroadermods.com</a>`
            : 'railroadermods.com';
          suggestionHtml = `<div class="small text-amber" style="margin-top:2px;">Found on ${siteLink} → <span class="mono">${esc(shortRepo)}</span></div>`;
        }
        if (m.nexusUrl) {
          suggestionHtml += `<div class="small" style="margin-top:2px;"><a href="${esc(m.nexusUrl)}" target="_blank" rel="noopener">↗ View on Nexus</a></div>`;
        }
        action = `
          <div style="display:flex;gap:6px;justify-content:flex-end;flex-wrap:wrap;">
            <button class="btn btn-primary btn-sm" data-register-url="${esc(m.detectedRepoUrl)}" data-register-filter="${esc(m.suggestedAssetFilter || '')}" title="${esc(btnTitle)}">${btnLabel}</button>
            <button class="btn btn-danger btn-sm" data-delete-detected="${esc(m.folderName)}" title="Delete this folder from Railroader/Mods">✕ Delete</button>
          </div>`;
      } else {
        if (m.suggestedSiteUrl) {
          suggestionHtml = `<div class="small text-amber" style="margin-top:2px;">Listed on <a href="${esc(m.suggestedSiteUrl)}" target="_blank" rel="noopener">railroadermods.com</a></div>`;
        } else if (m.noGitRepo) {
          suggestionHtml = `<div class="small muted" style="margin-top:2px;">Manual / zip only (no Git repo)</div>`;
        }
        if (m.nexusUrl) {
          suggestionHtml += `<div class="small" style="margin-top:2px;"><a href="${esc(m.nexusUrl)}" target="_blank" rel="noopener">↗ View on Nexus</a></div>`;
        }
        const canSuggest = !m.suggestedSiteUrl && !m.nexusUrl && (info.identifier || info.id);
        action = `
          <div style="display:flex;gap:6px;justify-content:flex-end;flex-wrap:wrap;">
            <button class="btn btn-secondary btn-sm" data-import-local="${esc(m.folderName)}">+ Import Local</button>
            ${m.noGitRepo ? '' : `<button class="btn btn-subtle btn-sm" data-manual-add="${esc(info.name || m.folderName)}">+ Link Repo...</button>`}
            ${canSuggest ? `<button class="btn btn-subtle btn-sm" data-suggest-detected="${esc(m.folderName)}" title="Suggest a GitHub/GitLab/Codeberg repo link for the community index">💡 Suggest Repo</button>` : ''}
            <button class="btn btn-danger btn-sm" data-delete-detected="${esc(m.folderName)}" title="Delete this folder from Railroader/Mods">✕ Delete</button>
          </div>`;
      }

      return `
        <tr class="${m.managedBy ? '' : 'row-update'}">
          <td>
            <div class="mod-name">${esc(info.name || m.folderName)}</div>
            <div class="small muted mono">Mods/${esc(m.folderName)}</div>
            ${suggestionHtml}
          </td>
          <td class="mono small muted">${esc(info.identifier || info.id || '—')}</td>
          <td class="mono">${esc(info.version || '—')}</td>
          <td>${m.hasDll ? '<span class="tag tag-dll">DLL</span>' : '<span class="tag tag-data">Data</span>'}</td>
          <td>${status}</td>
          <td style="text-align:right">${action}</td>
        </tr>`;
    }).join('');
  }

  function renderLogs() {
    const el = $('#log-list');
    if (!state.logs.length) {
      el.innerHTML = '<div class="muted" style="padding:18px;text-align:center;">No activity recorded yet.</div>';
      return;
    }
    el.innerHTML = state.logs.map((l) => `
      <div class="log-row">
        <span class="muted">${esc(formatTime(l.timestamp))}</span>
        <span class="log-lvl-${esc(l.level || 'info')}">${esc((l.level || 'info').toUpperCase())}</span>
        <span>${esc(l.message)}</span>
      </div>`).join('');
  }

  function renderSettings() {
    const s = state.settings || {};
    $('#set-mods-dir').value = s.modsDir || '';
    $('#set-watch-dir').value = s.watchDir || '';
    $('#set-watch-auto').checked = !!s.watchAutoInstall;
    $('#set-watch-delete').checked = !!s.watchDeleteAfterInstall;
    $('#set-watch-auto-suggest').checked = !!s.watchAutoSuggestLinks;
    $('#set-check-startup').checked = !!s.checkOnStartup;
    $('#set-max-backups').value = s.maxBackupsPerMod || 5;
    $('#set-data-dir').textContent = state.system?.dataDir || '—';
    renderWatchStatus();
    renderSelfUpdate();

    $('#status-gh-token').innerHTML = s.hasGitHubToken ? '<span class="text-green">● Saved</span>' : '<span class="muted">Not set</span>';
    $('#status-gl-token').innerHTML = s.hasGitLabToken ? '<span class="text-green">● Saved</span>' : '<span class="muted">Not set</span>';
    $('#status-gt-token').innerHTML = s.hasGiteaToken ? '<span class="text-green">● Saved</span>' : '<span class="muted">Not set</span>';

    renderAppInstallStatus();

    const paths = state.system?.detectedPaths || [];
    const list = $('#detected-paths-list');
    if (!paths.length) {
      list.innerHTML = '<div class="hint">No Railroader installations auto-detected on this system. Enter your Mods folder path above.</div>';
    } else {
      list.innerHTML = paths.map((p) => `
        <div class="path-choice">
          <div class="path-choice-meta">
            <div><strong>${esc(p.label)}</strong> ${p.exists ? '<span class="tag tag-ok">Found</span>' : '<span class="tag tag-data">Default</span>'}</div>
            <div class="path-choice-path" title="${esc(p.path)}">${esc(p.path)}</div>
          </div>
          <button type="button" class="btn btn-secondary btn-xs" data-use-path="${esc(p.path)}">Use</button>
        </div>`).join('');
    }
  }

  function renderAppInstallStatus() {
    const ai = state.appInstall || {};
    const el = $('#app-install-status');
    const rmBtn = $('#btn-uninstall-shortcuts');
    if (!el) return;
    const lines = [];
    if (ai.installedBinary) lines.push(`Binary: ${ai.installedBinary}`);
    if (ai.hasMenu) lines.push(`✓ App Menu: ${ai.menuShortcut}`);
    if (ai.hasDesktop) lines.push(`✓ Desktop: ${ai.desktopShortcut}`);
    el.innerHTML = lines.length
      ? lines.map(esc).join('<br>')
      : 'Not installed to App Menu or Desktop yet (currently running portable).';
    if (rmBtn) rmBtn.classList.toggle('hidden', !ai.hasMenu && !ai.hasDesktop);
  }

  // --- Drawer (Mod Details, Release Notes, Deps, Settings, Rollback) ---
  async function openDrawer(modId) {
    state.drawerModId = modId;
    $('#drawer-backdrop').classList.remove('hidden');
    $('#mod-drawer').classList.remove('hidden');
    await renderDrawer(modId);
  }

  function closeDrawer() {
    state.drawerModId = null;
    $('#drawer-backdrop').classList.add('hidden');
    $('#mod-drawer').classList.add('hidden');
  }

  function renderDepRow(d) {
    let statusBadge = '';
    let actionBtns = '';
    if (d.isGame) {
      statusBadge = `<span class="tag tag-data">Game Req</span>`;
    } else if (d.satisfied) {
      statusBadge = `<span class="tag tag-ok">✓ ${esc(d.installedVersion || 'Installed')}</span>`;
    } else {
      const reason = d.installedVersion ? `Wrong ver (${esc(d.installedVersion)})` : 'Missing';
      statusBadge = `<span class="tag tag-warn">${reason}</span>`;
      if (d.action === 'enable' && d.targetModId) {
        actionBtns = `<button class="btn btn-accent btn-xs" data-act="enable" data-id="${esc(d.targetModId)}">Enable</button>`;
      } else if (d.action === 'install' && d.targetModId) {
        actionBtns = `<button class="btn btn-primary btn-xs" data-act="install" data-id="${esc(d.targetModId)}">⬇ Install</button>`;
      } else if (d.action === 'update' && d.targetModId) {
        actionBtns = `<button class="btn btn-accent btn-xs" data-act="install" data-id="${esc(d.targetModId)}">⬆ Update</button>`;
      } else if (d.action === 'install_repo' && d.targetRepoUrl) {
        actionBtns = `<button class="btn btn-primary btn-xs" data-install-dep-repo="${esc(d.targetRepoUrl)}" data-install-dep-filter="${esc(d.targetAssetFilter || '')}" title="Register and install ${esc(d.targetName || d.identifier)} from ${esc(d.targetRepoUrl)}">⬇ Install</button>`;
        if (d.targetSiteUrl) {
          actionBtns += ` <a class="btn btn-subtle btn-xs" href="${esc(d.targetSiteUrl)}" target="_blank" rel="noopener" title="View on railroadermods.com">↗ Page</a>`;
        }
      } else if (d.action === 'nexus' && d.targetNexusUrl) {
        actionBtns = `<a class="btn btn-primary btn-xs" href="${esc(d.targetNexusUrl)}" target="_blank" rel="noopener" title="Open ${esc(d.targetName || d.identifier)} on Nexus Mods in your browser">↗ Get on Nexus</a>`;
      } else {
        if (d.targetNexusUrl) {
          actionBtns += `<a class="btn btn-secondary btn-xs" href="${esc(d.targetNexusUrl)}" target="_blank" rel="noopener" title="Open ${esc(d.targetName || d.identifier)} on Nexus Mods in your browser">↗ Nexus</a> `;
        }
        if (d.targetSiteUrl) {
          actionBtns += `<a class="btn btn-secondary btn-xs" href="${esc(d.targetSiteUrl)}" target="_blank" rel="noopener" title="View on railroadermods.com">↗ Site</a> `;
        }
        actionBtns += `
          <button class="btn btn-secondary btn-xs" data-find-dep="${esc(d.identifier)}" title="Search GitHub for this dependency">⌕ Find on GitHub</button>
          <button class="btn btn-subtle btn-xs" data-add-dep="${esc(d.identifier)}" title="Register a Git repo URL manually">+ Add Repo</button>`;
      }
    }
    const nameHint = d.targetName && !d.satisfied
      ? ` <span class="small muted">(${esc(d.targetName)})</span>`
      : '';
    return `
      <div class="dep-item">
        <div><span class="mono">${esc(d.raw)}</span>${nameHint}</div>
        <div class="dep-actions">${statusBadge}${actionBtns}</div>
      </div>`;
  }

  async function renderDrawer(modId) {
    const m = state.mods.find((x) => x.id === modId);
    if (!m) { closeDrawer(); return; }

    $('#drawer-title').textContent = m.displayName;
    $('#drawer-sub').textContent = `${m.identifier || m.repoDisplayPath} • ${providerBadge(m.resolvedProvider)}`;

    let backups = [];
    try {
      const bData = await api(`/api/mods/${encodeURIComponent(modId)}/backups`);
      backups = bData.backups || [];
    } catch (_) {}

    const conflictsSection = (m.conflicts && m.conflicts.length)
      ? `<div class="drawer-section">
          <h3>Incompatible Mods</h3>
          ${m.conflicts.map((c) => `
            <div class="dep-item ${c.active ? 'dep-conflict' : ''}">
              <span class="mono">${esc(c.raw)}</span>
              ${c.active
                ? `<span class="tag tag-warn">⚠ Active: ${esc(c.modName || c.folderName)} ${esc(c.installedVersion || '')}</span>`
                : `<span class="tag tag-ok">Not active</span>`}
            </div>`).join('')}
        </div>`
      : '';

    const depsHtml = (m.dependenciesStatus && m.dependenciesStatus.length)
      ? m.dependenciesStatus.map(renderDepRow).join('')
      : '<div class="muted small">No required dependencies declared in Info.json.</div>';

    const optSection = (m.optionalDepsStatus && m.optionalDepsStatus.length)
      ? `<div class="drawer-section">
          <h3>Optional Dependencies</h3>
          ${m.optionalDepsStatus.map(renderDepRow).join('')}
        </div>`
      : '';

    const revSection = (m.requiredBy && m.requiredBy.length)
      ? `<div class="drawer-section">
          <h3>Required By (${m.requiredBy.length} Active Mod${m.requiredBy.length > 1 ? 's' : ''})</h3>
          ${m.requiredBy.map((r) => `
            <div class="dep-item ${r.wouldBreakOnUpdate ? 'dep-conflict' : ''}">
              <div>
                <strong>${esc(r.modName)}</strong>
                ${r.constraint ? `<span class="mono small muted"> requires ${esc(r.constraint)}</span>` : ''}
              </div>
              ${r.wouldBreakOnUpdate
                ? `<span class="tag tag-warn">⚠ Update to ${esc(m.latestVersion)} breaks pin</span>`
                : `<span class="tag tag-ok">Compatible</span>`}
            </div>`).join('')}
        </div>`
      : '';

    const backupsHtml = backups.length
      ? backups.map((b) => `
          <div class="backup-item">
            <div>
              <strong class="mono">${esc(b.version)}</strong>
              <div class="small muted">${esc(formatDate(b.createdAt))} ${esc(formatTime(b.createdAt))} • ${b.fileCount} files (${formatBytes(b.sizeBytes)})</div>
            </div>
            <button class="btn btn-secondary btn-xs" data-rollback-mod="${esc(m.id)}" data-rollback-id="${esc(b.id)}">Restore</button>
          </div>`).join('')
      : '<div class="muted small">No backups yet. Switchyard automatically snapshots the previous version whenever you update a mod.</div>';

    const isLocal = m.resolvedProvider === 'local';
    const extPageUrl = m.externalPageUrl || m.nexusUrl || '';
    const rateBtn = m.siteUrl
      ? `<a class="btn btn-secondary btn-sm" href="${esc(m.siteUrl)}#ratings" target="_blank" rel="noopener" title="Rate this mod on railroadermods.com">★ Rate Mod</a>`
      : '';
    const nexusBtn = extPageUrl
      ? `<a class="btn btn-secondary btn-sm" href="${esc(extPageUrl)}" target="_blank" rel="noopener" title="Open mod page on ${esc(externalHostLabel(extPageUrl))} in your browser">↗ View on ${esc(externalHostLabel(extPageUrl))}</a>`
      : '';
    const suggestBtn = (isLocal && m.identifier && !m.siteUrl)
      ? `<button class="btn btn-subtle btn-sm" data-suggest-mod="${esc(m.id)}" title="Suggest a GitHub/GitLab/Codeberg repo link for the community index">💡 Suggest Repo</button>`
      : '';
    const quickRemoveBtn = !m.installedVersion
      ? `<button class="btn btn-danger btn-sm" data-remove-mod="${esc(m.id)}" data-delete-files="false">✕ Remove from Switchyard</button>`
      : '';
    const topActionRow = isLocal
      ? `<div style="display:flex;gap:8px;flex-wrap:wrap;margin-bottom:14px;">
           <button class="btn btn-secondary btn-sm" data-find-dep="${esc(m.identifier || m.displayName)}">⌕ Find on GitHub</button>
           ${rateBtn}
           ${nexusBtn}
           ${suggestBtn}
           ${m.installPath ? `<button class="btn btn-subtle btn-sm" data-open-path="${esc(m.installPath)}">📂 Open Folder</button>` : ''}
           ${quickRemoveBtn}
         </div>`
      : `<div style="display:flex;gap:8px;flex-wrap:wrap;margin-bottom:14px;">
           <button class="btn btn-primary btn-sm" data-act="install" data-id="${esc(m.id)}">${m.hasUpdate ? '⬆ Update to ' + esc(m.latestVersion) : m.installedVersion ? '↻ Reinstall Latest' : '⬇ Install ' + esc(m.latestVersion || '')}</button>
           <a class="btn btn-secondary btn-sm" href="${esc(m.repoCanonicalUrl)}" target="_blank" rel="noopener">↗ Open Repo</a>
           ${m.latestReleaseUrl ? `<a class="btn btn-secondary btn-sm" href="${esc(m.latestReleaseUrl)}" target="_blank" rel="noopener">↗ Release Page</a>` : ''}
           ${rateBtn}
           ${nexusBtn}
           ${m.installPath ? `<button class="btn btn-subtle btn-sm" data-open-path="${esc(m.installPath)}">📂 Open Folder</button>` : ''}
           ${quickRemoveBtn}
         </div>`;

    const linkRepoSection = isLocal
      ? `<div class="drawer-section">
           ${m.manualUpdateAvailable && m.externalLatestVersion
             ? `<div class="probe-box ok mb-12">
                  <strong>Newer version seen: ${esc(m.externalLatestVersion)}</strong> (you have <code>${esc(m.installedVersion)}</code>).
                  Download the latest zip from the mod page into your Watch Folder to update.
                  ${extPageUrl ? `<div style="margin-top:8px;"><a class="btn btn-primary btn-xs" href="${esc(extPageUrl)}" target="_blank" rel="noopener">↗ Open ${esc(externalHostLabel(extPageUrl))}</a></div>` : ''}
                </div>`
             : ''}
           <h3>Link a Git Repository for Automatic Updates</h3>
           ${m.suggestedRepoUrl
             ? `<p class="hint mb-12"><strong class="text-amber">Found on railroadermods.com:</strong> We matched this mod to <code>${esc(m.suggestedRepoUrl)}</code>. Click <strong>Link Repo</strong> below to enable automatic update checks and 1-click updates.</p>`
             : m.noGitRepo
               ? `<p class="hint mb-12">This mod is listed as <strong>manual / zip-only (no public Git repo)</strong> in the railroadermods.com index. Drop new zips into your Watch Folder to update it, or paste a Git URL below if the author publishes one later.</p>`
               : `<p class="hint mb-12">This mod was imported locally from <code>Mods/${esc(m.installedFolder)}</code>. Paste its GitHub, GitLab, or Codeberg URL to enable automatic update checks and 1-click updates.</p>`}
           <form id="form-link-repo" data-mod-id="${esc(m.id)}">
             <div class="input-with-btn">
               <input type="text" name="repoUrl" required value="${esc(m.suggestedRepoUrl || '')}" placeholder="https://github.com/author/mod-repo or author/repo" autocomplete="off" />
               <button type="submit" class="btn btn-primary btn-sm">Link Repo</button>
             </div>
           </form>
         </div>`
      : '';

    $('#drawer-body').innerHTML = `
      <div class="drawer-section">
        ${topActionRow}
        <div class="kv-grid">
          <span class="muted">Installed</span><span class="mono">${esc(m.installedVersion || 'Not installed')}</span>
          <span class="muted">Latest Remote</span><span class="mono">${isLocal ? 'Not linked to Git' : esc(m.latestVersion || 'Unknown') + (m.latestPublishedAt ? ' (' + esc(formatDate(m.latestPublishedAt)) + ')' : '')}</span>
          <span class="muted">Release Asset</span><span class="mono small">${isLocal ? '—' : esc(m.latestAssetName || 'Git clone') + (m.latestAssetSize ? ' (' + formatBytes(m.latestAssetSize) + ')' : '')}</span>
          <span class="muted">Install Folder</span><span class="mono small">${esc(m.installPath || '—')}</span>
          <span class="muted">Last Checked</span><span class="small">${m.lastCheckedAt ? esc(formatDate(m.lastCheckedAt) + ' ' + formatTime(m.lastCheckedAt)) : 'Never'}</span>
        </div>
        ${m.description ? `<p class="small muted mt-12">${esc(m.description)}</p>` : ''}
      </div>

      ${linkRepoSection}
      ${conflictsSection}

      <div class="drawer-section">
        <h3>Required Dependencies</h3>
        ${depsHtml}
      </div>

      ${optSection}
      ${revSection}

      ${isLocal ? '' : `
      <div class="drawer-section">
        <h3>Latest Release Notes</h3>
        <div class="notes-box">${renderMarkdown(m.latestNotes)}</div>
      </div>

      <div class="drawer-section">
        <h3>Repository Tracking Options</h3>
        <form id="form-mod-cfg" data-mod-id="${esc(m.id)}">
          <div class="advanced-grid">
            <div class="field">
              <label>Provider</label>
              <select name="provider">
                <option value="auto" ${m.provider === 'auto' ? 'selected' : ''}>Auto-detect</option>
                <option value="github" ${m.provider === 'github' ? 'selected' : ''}>GitHub</option>
                <option value="gitlab" ${m.provider === 'gitlab' ? 'selected' : ''}>GitLab</option>
                <option value="gitea" ${m.provider === 'gitea' ? 'selected' : ''}>Gitea / Codeberg</option>
                <option value="git" ${m.provider === 'git' ? 'selected' : ''}>Generic Git</option>
              </select>
            </div>
            <div class="field">
              <label>Channel</label>
              <select name="channel">
                <option value="release" ${m.channel === 'release' ? 'selected' : ''}>Stable Releases</option>
                <option value="prerelease" ${m.channel === 'prerelease' ? 'selected' : ''}>Include Pre-releases</option>
                <option value="branch" ${m.channel === 'branch' ? 'selected' : ''}>Track Branch</option>
              </select>
            </div>
            <div class="field">
              <label>Branch (for branch channel)</label>
              <input type="text" name="branch" value="${esc(m.branch || '')}" placeholder="default branch" />
            </div>
            <div class="field">
              <label>Asset Filter</label>
              <input type="text" name="assetFilter" value="${esc(m.assetFilter || '')}" placeholder="e.g. *.zip" />
            </div>
          </div>
          <div class="field">
            <label>Custom Display Name</label>
            <input type="text" name="customName" value="${esc(m.customName || '')}" placeholder="${esc(m.name)}" />
          </div>
          <label class="checkbox-label mb-12">
            <input type="checkbox" name="preserveUserFiles" ${m.preserveUserFiles ? 'checked' : ''} />
            <span>Preserve untracked user-added files in mod folder during updates</span>
          </label>
          <div>
            <button type="submit" class="btn btn-secondary btn-sm">Save &amp; Re-check</button>
          </div>
        </form>
      </div>`}

      <div class="drawer-section">
        <h3>Backups &amp; Rollback</h3>
        ${backupsHtml}
      </div>

      <div class="drawer-section">
        <h3>Uninstall / Remove</h3>
        <div style="display:flex;gap:8px;flex-wrap:wrap;">
          ${!m.installedVersion
            ? `<button class="btn btn-danger btn-sm" data-remove-mod="${esc(m.id)}" data-delete-files="false">Remove from Switchyard</button>`
            : isLocal
              ? `<button class="btn btn-danger btn-sm" data-remove-mod="${esc(m.id)}" data-delete-files="true">Remove &amp; Delete Files</button>
                 <button class="btn btn-subtle btn-sm" data-remove-mod="${esc(m.id)}" data-delete-files="false">Remove from Switchyard (Keep Files)</button>`
              : `<button class="btn btn-subtle btn-sm" data-uninstall-mod="${esc(m.id)}">Uninstall Mod Files</button>
                 <button class="btn btn-danger btn-sm" data-remove-mod="${esc(m.id)}" data-delete-files="false">Unregister Repo (Keep Files)</button>
                 <button class="btn btn-danger btn-sm" data-remove-mod="${esc(m.id)}" data-delete-files="true">Remove Repo &amp; Delete Files</button>`}
        </div>
      </div>`;
  }

  // --- Switchyard Link: the in-game companion mod ---
  const LINK_REPO = 'https://github.com/jamesplotts/switchyardlink';
  const LINK_SITE = 'https://railroadermods.com/mod/switchyardlink';
  const LINK_ID = 'jamesplotts/switchyardlink';

  function getLinkState() {
    const mod = state.mods.find((m) =>
      (m.identifier || '').toLowerCase() === LINK_ID ||
      (m.repoUrl || '').toLowerCase().replace(/\.git$/, '').replace(/\/+$/, '') === LINK_REPO
    );
    const folder = (state.detected || []).find((d) =>
      ((d.info || {}).identifier || '').toLowerCase() === LINK_ID
    );
    if (mod && mod.installedVersion) {
      return {
        installed: true,
        managed: true,
        enabled: mod.enabled !== false,
        version: mod.installedVersion,
        latestVersion: mod.latestVersion || '',
        updateAvailable: !!mod.updateAvailable,
        mod,
        folder: folder || null,
      };
    }
    if (folder) {
      return {
        installed: true,
        managed: !!folder.managedBy,
        enabled: true,
        version: (folder.info || {}).version || '',
        latestVersion: mod ? (mod.latestVersion || '') : '',
        updateAvailable: !!(mod && mod.updateAvailable),
        mod: mod || null,
        folder,
      };
    }
    return {
      installed: false,
      managed: !!mod,
      enabled: true,
      version: '',
      latestVersion: mod ? (mod.latestVersion || '') : '',
      updateAvailable: false,
      mod: mod || null,
      folder: null,
    };
  }

  const LINK_BLURB =
    `<p><strong>Switchyard Link</strong> is a small companion mod that puts Switchyard inside Railroader. ` +
    `While you play, a notice in the corner tells you when your mods have updates or when new mods have been posted ` +
    `on railroadermods.com. Tick the updates you want, carry on playing, and Switchyard installs them the moment you quit ` +
    `— it can even start the game again for you.</p>` +
    `<p class="link-fine">It talks only to Switchyard on this computer; Switchyard does all the internet checking. ` +
    `Press <kbd>Ctrl</kbd>+<kbd>Shift</kbd>+<kbd>U</kbd> in game to open it any time.</p>`;

  function linkStatusTag(link) {
    if (!link.installed) return `<span class="tag">Not installed</span>`;
    if (!link.enabled) {
      return `<span class="tag tag-warn">Disabled${link.version ? ' ' + esc(link.version) : ''}</span>`;
    }
    let html = `<span class="tag tag-ok">Installed${link.version ? ' ' + esc(link.version) : ''}</span>`;
    if (link.updateAvailable && link.latestVersion) {
      html += ` <span class="tag tag-dll">Update available: ${esc(link.latestVersion)}</span>`;
    }
    return html;
  }

  function renderLinkBlurb() {
    const link = getLinkState();
    const installBtn = `<button class="btn btn-primary btn-sm" data-install-link>Install Switchyard Link</button>`;
    const updateBtn = link.installed && link.updateAvailable
      ? `<button class="btn btn-accent btn-sm" data-install-link>Update to ${esc(link.latestVersion || 'Latest')}</button>`
      : '';
    const enableBtn = link.installed && !link.enabled
      ? `<button class="btn btn-primary btn-sm" data-enable-link>Enable in Game</button>`
      : '';
    const removeBtn = `<button class="btn btn-danger btn-sm" data-remove-link>Remove Switchyard Link</button>`;
    const pageBtn = `<a class="btn btn-subtle btn-sm" href="${LINK_SITE}" target="_blank" rel="noopener">railroadermods.com Page</a>`;
    const repoBtn = `<a class="btn btn-subtle btn-sm" href="${LINK_REPO}" target="_blank" rel="noopener">GitHub Repo</a>`;
    const status = linkStatusTag(link);

    const pageBody = $('#link-page-body');
    if (pageBody) {
      const primaryActions = link.installed
        ? `${enableBtn}${updateBtn}${removeBtn}`
        : `${installBtn}`;
      pageBody.innerHTML =
        `<div class="panel link-panel">` +
          `<h2>In-Game Companion Mod ${status}</h2>` +
          LINK_BLURB +
          `<ul class="link-highlights">` +
            `<li><strong>In-game update notices:</strong> Shows a compact lower-right notice when tracked mods have updates, lets you pick which ones to install, and queues them until Railroader exits (with an optional <em>Start Railroader again after updating</em> toggle).</li>` +
            `<li><strong>New mods from railroadermods.com:</strong> Switchyard checks railroadermods.com and tells Switchyard Link when new mods appear, with buttons to open a summary in Switchyard&apos;s Discover tab (so you can click through yourself) or queue an install for when you quit.</li>` +
            `<li><strong>Local-only privacy:</strong> Switchyard Link never connects to the internet — it reads <code>switchyard.json</code> and talks only to Switchyard on <code>127.0.0.1</code>.</li>` +
            `<li><strong>First-time game setup:</strong> Turn on <em>Preferences → Features → Experimental → Allow Unsafe DLL Mods</em> in Railroader and enable <strong>Switchyard Link</strong> once on the main menu <strong>Mods</strong> screen.</li>` +
          `</ul>` +
          `<div class="link-refs">` +
            `<div class="link-ref-row"><span class="muted">GitHub Repository</span><a href="${LINK_REPO}" target="_blank" rel="noopener">${LINK_REPO}</a></div>` +
            `<div class="link-ref-row"><span class="muted">railroadermods.com</span><a href="${LINK_SITE}" target="_blank" rel="noopener">${LINK_SITE}</a></div>` +
          `</div>` +
          `<div class="link-actions">${primaryActions}${pageBtn}${repoBtn}</div>` +
        `</div>`;
    }

    const panel = $('#link-panel');
    if (panel) {
      panel.innerHTML = `<h2>Switchyard Link (in-game mod) ${status}</h2>${LINK_BLURB}` +
        `<div class="link-actions">${link.installed ? `${enableBtn}${updateBtn}${removeBtn}` : installBtn}${pageBtn}${repoBtn}</div>`;
    }

    const card = $('#link-promo');
    if (!card) return;
    let dismissed = false;
    try { dismissed = localStorage.getItem('switchyard.linkPromoDismissed') === '1'; } catch (_) {}
    if (link.installed || dismissed) {
      card.classList.add('hidden');
      card.innerHTML = '';
      return;
    }
    card.innerHTML = `<div class="link-card-icon">🚂</div><div class="link-card-body">` +
      `<div class="link-card-title">See updates without leaving the game</div>${LINK_BLURB}` +
      `<div class="link-actions">${installBtn}${pageBtn}${repoBtn}` +
      `<button class="btn btn-subtle btn-sm" data-dismiss-link>Not now</button></div></div>`;
    card.classList.remove('hidden');
  }

  document.addEventListener('click', async (e) => {
    if (e.target.closest('[data-dismiss-link]')) {
      try { localStorage.setItem('switchyard.linkPromoDismissed', '1'); } catch (_) {}
      renderLinkBlurb();
      toast('You can install Switchyard Link any time from the Switchyard Link tab.', 'info');
      return;
    }

    const enableBtn = e.target.closest('[data-enable-link]');
    if (enableBtn) {
      const link = getLinkState();
      if (!link.mod) return;
      const label = enableBtn.textContent;
      enableBtn.disabled = true;
      enableBtn.textContent = 'Enabling...';
      try {
        await api(`/api/mods/${encodeURIComponent(link.mod.id)}/enable`, {
          method: 'POST',
        });
        await refreshMods();
        await loadDetected();
        renderLinkBlurb();
        toast('Enabled Switchyard Link. It will load the next time you launch Railroader.', 'success');
      } catch (err) {
        toast(err.message, 'error');
        enableBtn.disabled = false;
        enableBtn.textContent = label;
      }
      return;
    }

    const removeBtn = e.target.closest('[data-remove-link]');
    if (removeBtn) {
      const link = getLinkState();
      if (!link.installed) return;
      if (!confirm('Remove Switchyard Link from Railroader? Make sure Railroader is closed before removing a DLL mod.')) {
        return;
      }
      const label = removeBtn.textContent;
      removeBtn.disabled = true;
      removeBtn.textContent = 'Removing...';
      try {
        let modId = link.mod ? link.mod.id : '';
        if (!modId && link.folder) {
          const imp = await api('/api/detected/import', {
            method: 'POST',
            body: JSON.stringify({ includeLocal: true, folderName: link.folder.folderName }),
          });
          const imported = (imp.mods || []).find((m) => (m.identifier || '').toLowerCase() === LINK_ID);
          if (!imported) throw new Error('Could not locate Switchyard Link in Mods folder.');
          modId = imported.id;
        }
        if (!modId) throw new Error('Switchyard Link is not currently installed.');
        await api(`/api/mods/${encodeURIComponent(modId)}?deleteFiles=true`, { method: 'DELETE' });
        await refreshMods();
        await loadDetected();
        renderLinkBlurb();
        toast('Removed Switchyard Link from Railroader.', 'info');
      } catch (err) {
        toast(err.message, 'error');
        removeBtn.disabled = false;
        removeBtn.textContent = label;
      }
      return;
    }

    const btn = e.target.closest('[data-install-link], [data-site-install]');
    if (!btn) return;
    const isLink = btn.hasAttribute('data-install-link');
    const repoUrl = isLink ? LINK_REPO : btn.dataset.siteInstall;
    const label = btn.textContent;
    btn.disabled = true;
    btn.textContent = 'Installing...';
    try {
      let res;
      if (isLink) {
        const link = getLinkState();
        if (link.mod) {
          res = await api(`/api/mods/${encodeURIComponent(link.mod.id)}/install`, { method: 'POST', body: '{}' });
        } else {
          res = await api('/api/mods', { method: 'POST', body: JSON.stringify({ repoUrl, installNow: true }) });
        }
      } else {
        const normUrl = (repoUrl || '').toLowerCase().replace(/\.git$/, '').replace(/\/+$/, '');
        const existing = state.mods.find((x) =>
          (x.repoCanonicalUrl && x.repoCanonicalUrl.toLowerCase().replace(/\.git$/, '').replace(/\/+$/, '') === normUrl) ||
          (x.repoUrl && x.repoUrl.toLowerCase().replace(/\.git$/, '').replace(/\/+$/, '') === normUrl)
        );
        if (existing) {
          res = await api(`/api/mods/${encodeURIComponent(existing.id)}/install`, { method: 'POST', body: '{}' });
        } else {
          res = await api('/api/mods', { method: 'POST', body: JSON.stringify({ repoUrl, installNow: true }) });
        }
      }
      await refreshMods();
      await loadDetected();
      renderLinkBlurb();
      renderSiteNews();
      toast(isLink
        ? 'Installed Switchyard Link. It starts working the next time you launch Railroader.'
        : `Installed ${res.displayName || 'the mod'}. It loads the next time you start Railroader.`, 'success');
    } catch (err) {
      toast(err.message, 'error');
      btn.disabled = false;
      btn.textContent = label;
    }
  });

  // --- Switchyard Self-Update ---
  function renderSelfUpdate() {
    const su = state.selfUpdate;
    const banner = $('#self-update-banner');
    const sideBtn = $('#sidebar-update-link');
    const setStatus = $('#self-update-settings-status');
    const setActions = $('#self-update-settings-actions');

    const curVer = (su && su.currentVersion) || state.version || 'dev';
    const curLabel = curVer.startsWith('v') ? curVer : 'v' + curVer;

    if (setStatus) {
      if (!su || !su.checkedAt) {
        setStatus.innerHTML = `Current version: <strong>${esc(curLabel)}</strong> · Checking GitHub...`;
      } else if (su.updateAvailable) {
        const sizeStr = su.assetSize ? ` (${formatBytes(su.assetSize)})` : '';
        setStatus.innerHTML =
          `Current version: <strong>${esc(curLabel)}</strong> · ` +
          `<span class="text-green">Update available: <strong>${esc(su.latestVersion)}</strong>${esc(sizeStr)}</span>`;
      } else if (su.error) {
        setStatus.innerHTML =
          `Current version: <strong>${esc(curLabel)}</strong> · <span class="text-amber">Check failed: ${esc(su.error)}</span>`;
      } else {
        setStatus.innerHTML =
          `Current version: <strong>${esc(curLabel)}</strong> · <span class="text-green">✓ Up to date</span>`;
      }
    }

    if (setActions) {
      const checkBtn = `<button type="button" class="btn btn-secondary btn-sm" id="btn-check-self-update">↻ Check for Switchyard Update</button>`;
      let extra = '';
      if (su && su.updateAvailable) {
        if (su.canSelfUpdate) {
          extra += `<button type="button" class="btn btn-accent btn-sm" data-self-update-apply>⬆ Update &amp; Restart (${esc(su.latestVersion)})</button>`;
        }
        if (su.releaseUrl) {
          extra += `<a class="btn btn-subtle btn-sm" href="${esc(su.releaseUrl)}" target="_blank" rel="noopener">Release Notes ↗</a>`;
        }
      }
      setActions.innerHTML = checkBtn + extra;
    }

    if (sideBtn) {
      if (su && su.updateAvailable) {
        sideBtn.textContent = `⬆ Update to ${su.latestVersion}`;
        sideBtn.classList.remove('hidden');
      } else {
        sideBtn.classList.add('hidden');
      }
    }

    if (!banner) return;
    if (!su || !su.updateAvailable) {
      banner.classList.add('hidden');
      banner.innerHTML = '';
      return;
    }
    let dismissedVer = '';
    try { dismissedVer = sessionStorage.getItem('switchyard.dismissedSelfUpdate') || ''; } catch (_) {}
    if (dismissedVer && dismissedVer === su.latestVersion) {
      banner.classList.add('hidden');
      banner.innerHTML = '';
      return;
    }
    const sizeStr = su.assetSize ? ` · ${formatBytes(su.assetSize)}` : '';
    const applyBtn = su.canSelfUpdate
      ? `<button type="button" class="btn btn-accent btn-sm" data-self-update-apply>⬆ Update &amp; Restart</button>`
      : '';
    const notesLink = su.releaseUrl
      ? `<a class="btn btn-subtle btn-sm" href="${esc(su.releaseUrl)}" target="_blank" rel="noopener">Release Notes ↗</a>`
      : '';
    banner.innerHTML =
      `<div class="self-update-main">` +
        `<strong>Switchyard ${esc(su.latestVersion)} is available</strong> ` +
        `<span class="site-news-tag">(you have ${esc(curLabel)}${esc(sizeStr)})</span>` +
      `</div>` +
      `<div class="self-update-actions">` +
        applyBtn +
        notesLink +
        `<button type="button" class="btn btn-subtle btn-sm" data-self-update-dismiss="${esc(su.latestVersion)}">Dismiss</button>` +
      `</div>`;
    banner.classList.remove('hidden');
  }

  async function waitForRestartAndReload(expectedVersion) {
    const start = Date.now();
    await new Promise((r) => setTimeout(r, 900));
    while (Date.now() - start < 30000) {
      try {
        const res = await fetch('/api/bootstrap', { cache: 'no-store' });
        if (res.ok) {
          const data = await res.json();
          if (!expectedVersion || data.version !== state.version || Date.now() - start > 3000) {
            window.location.reload();
            return;
          }
        }
      } catch (_) {
        // Server is restarting; keep polling.
      }
      await new Promise((r) => setTimeout(r, 600));
    }
    toast('Switchyard finished updating — please reload this page.', 'info');
  }

  document.addEventListener('click', async (e) => {
    if (e.target.closest('#sidebar-update-link')) {
      try { sessionStorage.removeItem('switchyard.dismissedSelfUpdate'); } catch (_) {}
      renderSelfUpdate();
      switchView('settings');
      return;
    }

    const disSelf = e.target.closest('[data-self-update-dismiss]');
    if (disSelf) {
      try { sessionStorage.setItem('switchyard.dismissedSelfUpdate', disSelf.dataset.selfUpdateDismiss || ''); } catch (_) {}
      renderSelfUpdate();
      return;
    }

    const chkSelf = e.target.closest('#btn-check-self-update');
    if (chkSelf) {
      const orig = chkSelf.textContent;
      chkSelf.disabled = true;
      chkSelf.textContent = 'Checking...';
      try {
        state.selfUpdate = await api('/api/self-update/check', { method: 'POST', body: '{}' });
        try { sessionStorage.removeItem('switchyard.dismissedSelfUpdate'); } catch (_) {}
        renderSelfUpdate();
        if (state.selfUpdate.updateAvailable) {
          toast(`Switchyard ${state.selfUpdate.latestVersion} is available!`, 'success');
        } else if (state.selfUpdate.error) {
          toast('Update check failed: ' + state.selfUpdate.error, 'error');
        } else {
          toast('Switchyard is up to date.', 'success');
        }
      } catch (err) {
        toast('Update check failed: ' + err.message, 'error');
        chkSelf.disabled = false;
        chkSelf.textContent = orig;
      }
      return;
    }

    const applySelf = e.target.closest('[data-self-update-apply]');
    if (applySelf) {
      const targetVer = (state.selfUpdate && state.selfUpdate.latestVersion) || 'the latest version';
      if (!confirm(`Download and install Switchyard ${targetVer} and restart Switchyard now?`)) return;
      const btns = $$('[data-self-update-apply]');
      btns.forEach((b) => { b.disabled = true; b.textContent = 'Downloading & updating...'; });
      try {
        const res = await api('/api/self-update/apply', { method: 'POST', body: '{}' });
        btns.forEach((b) => { b.textContent = 'Restarting Switchyard...'; });
        toast(`Updated Switchyard to ${res.version || targetVer} — restarting...`, 'success');
        if (res.restarting) {
          waitForRestartAndReload(res.version || '');
        }
      } catch (err) {
        toast('Self-update failed: ' + err.message, 'error');
        renderSelfUpdate();
      }
    }
  });

  // --- Mod Download Watch Folder ---
  function renderWatchStatus() {
    const line = $('#watch-status-line');
    const scanBtn = $('#btn-watch-scan');
    const openBtn = $('#btn-open-watch-dir');
    if (!line) return;
    const w = state.watch;
    if (!w || !w.active) {
      line.innerHTML = 'Watch folder disabled. Enter a folder path and click <strong>Save Settings</strong> to start watching.';
      if (scanBtn) scanBtn.disabled = true;
      if (openBtn) openBtn.disabled = true;
      return;
    }
    if (scanBtn) scanBtn.disabled = !w.dirExists;
    if (openBtn) openBtn.disabled = false;
    const parts = [];
    if (w.dirExists) {
      parts.push(`<span class="text-green">● Watching ${esc(w.resolvedDir || w.watchDir)}</span>`);
    } else {
      parts.push(`<span class="text-amber">⚠ Folder does not exist yet: ${esc(w.resolvedDir || w.watchDir)}</span>`);
    }
    parts.push(w.autoInstall ? 'Auto-install: ON' : 'Auto-install: OFF (prompts in Mods)');
    parts.push(w.deleteAfterInstall ? 'Delete zip after install: ON' : 'Delete zip after install: OFF');
    parts.push(w.autoSuggestLinks ? 'Auto-suggest links: ON' : 'Auto-suggest links: OFF');
    const nPending = (w.pending || []).length;
    if (nPending > 0) parts.push(`${nPending} zip${nPending === 1 ? '' : 's'} waiting`);
    line.innerHTML = parts.join(' &nbsp;·&nbsp; ');
  }

  function renderWatchSuggestPrompt() {
    const box = $('#watch-suggest-prompt');
    if (!box) return;
    const p = state.watch && state.watch.suggestPrompt;
    if (!p) {
      box.classList.add('hidden');
      box.innerHTML = '';
      return;
    }
    const lead = p.isVersionSighting
      ? `Switchyard noticed a newer version (<code>${esc(p.observedVersion)}</code>) of <strong>${esc(p.modName || p.identifier)}</strong> from Nexus Mods (<code>#${esc(p.nexusModId)}</code>).`
      : `Switchyard detected that <strong>${esc(p.modName || p.identifier)}</strong>${p.observedVersion ? ` (<code>${esc(p.observedVersion)}</code>)` : ''} came from Nexus Mods (<code>#${esc(p.nexusModId)}</code>), which isn't in the <code>railroadermods.com</code> index yet.`;
    const primaryLabel = p.isVersionSighting
      ? `Yes — Share v${esc(p.observedVersion)} &amp; Enable`
      : `Yes — Share #${esc(p.nexusModId)} &amp; Enable`;
    box.innerHTML = `
      <div class="unmanaged-banner-info">
        <strong>💡 Help power community links &amp; update alerts?</strong>
        <div class="unmanaged-banner-names">
          ${lead}
          Would you like Switchyard to share the mod ID, Nexus link, and version number from Watch Folder zips with <code>railroadermods.com</code>?
          (Auto-confirms after 3 distinct users — Switchyard never contacts Nexus Mods and <code>railroadermods.com</code> never stores raw IPs.)
        </div>
      </div>
      <div class="unmanaged-banner-actions">
        <button type="button" class="btn btn-primary btn-sm" data-watch-suggest-choice="enable">${primaryLabel}</button>
        <button type="button" class="btn btn-secondary btn-sm" data-watch-suggest-choice="once">Just Share #${esc(p.nexusModId)} Once</button>
        <button type="button" class="btn btn-subtle btn-sm" data-watch-suggest-choice="dismiss">No Thanks</button>
      </div>`;
    box.classList.remove('hidden');
  }

  function renderWatchPending() {
    renderWatchSuggestPrompt();
    const box = $('#watch-pending');
    if (!box) return;
    const list = (state.watch && state.watch.pending) || [];
    if (list.length === 0) {
      box.classList.add('hidden');
      box.innerHTML = '';
      return;
    }
    const items = list.map((z) => {
      const modLabels = (z.mods || []).map((m) => {
        const tag = m.isDll ? '<span class="tag tag-dll">DLL</span>' : '<span class="tag tag-data">Data</span>';
        const ver = m.version ? ` <span class="mono muted">${esc(m.version)}</span>` : '';
        return `<strong>${esc(m.name)}</strong>${ver} ${tag}`;
      }).join(' · ');
      const sizeStr = formatBytes(z.sizeBytes);
      const queuedHtml = z.queued ? `<span class="tag tag-ok">Installs when the game closes</span>` : '';
      const noteHtml = z.note ? `<div class="watch-pending-note">⚠ ${esc(z.note)}</div>` : '';
      return `<li class="watch-pending-item">` +
        `<div class="watch-pending-info">` +
          `<div>${modLabels || `<strong>${esc(z.fileName)}</strong>`} ${queuedHtml}</div>` +
          `<div class="small muted mono">${esc(z.fileName)}${sizeStr ? ' · ' + esc(sizeStr) : ''}</div>` +
          noteHtml +
        `</div>` +
        `<div class="watch-pending-actions">` +
          `<button class="btn btn-primary btn-xs" data-watch-install="${esc(z.fileName)}">⬇ Install</button>` +
          `<button class="btn btn-subtle btn-xs" data-watch-dismiss="${esc(z.fileName)}">Dismiss</button>` +
        `</div>` +
      `</li>`;
    }).join('');
    const delHint = state.watch && state.watch.deleteAfterInstall ? ' (deletes zip after install)' : '';
    box.innerHTML =
      `<div class="watch-pending-head">` +
        `<strong>${list.length} mod zip${list.length === 1 ? '' : 's'} ready in Watch Folder</strong>` +
        `<span class="site-news-tag">${esc(state.watch.resolvedDir || state.watch.watchDir || '')}${delHint}</span>` +
        `<button class="btn btn-subtle btn-sm" data-watch-dismiss="">Dismiss All</button>` +
      `</div>` +
      `<ul class="watch-pending-list">${items}</ul>`;
    box.classList.remove('hidden');
  }

  document.addEventListener('click', async (e) => {
    const instBtn = e.target.closest('[data-watch-install]');
    if (instBtn) {
      const fileName = instBtn.dataset.watchInstall;
      const orig = instBtn.textContent;
      instBtn.disabled = true;
      instBtn.textContent = 'Installing...';
      try {
        const res = await api('/api/watch/install', {
          method: 'POST',
          body: JSON.stringify({ fileName }),
        });
        state.mods = res.mods || state.mods;
        state.watch = res.watch || state.watch;
        renderAll();
        renderWatchPending();
        loadDetected();
        const names = (res.installed || []).map((v) => v.displayName).join(', ');
        toast(`Installed ${names || fileName}!`, 'success');
      } catch (err) {
        toast(err.message, 'error');
        instBtn.disabled = false;
        instBtn.textContent = orig;
      }
      return;
    }
    const disBtn = e.target.closest('[data-watch-dismiss]');
    if (disBtn) {
      const fileName = disBtn.dataset.watchDismiss;
      try {
        const res = await api('/api/watch/dismiss', {
          method: 'POST',
          body: JSON.stringify({ fileName }),
        });
        state.watch = res.watch || state.watch;
        renderWatchPending();
        renderWatchStatus();
      } catch (err) {
        toast(err.message, 'error');
      }
    }
  });

  // --- New on railroadermods.com (from the last check) ---
  function renderSiteNews() {
    const box = $('#site-news');
    if (!box) return;
    const site = state.site;
    const fresh = (site && site.newMods) || [];
    if (fresh.length === 0) {
      box.classList.add('hidden');
      box.innerHTML = '';
      return;
    }
    const items = fresh.map((m) => {
      const action = m.queued
        ? '<span class="tag tag-ok">Installs when the game closes</span>'
        : (m.repo ? `<button class="btn btn-primary btn-xs" data-site-install="${esc(m.repo)}">Install</button>` : '');
      return `<li>${action} <a href="${esc(m.url)}" target="_blank" rel="noopener">${esc(m.title)}</a>` +
        (m.tagline ? ` <span class="site-news-tag">— ${esc(m.tagline)}</span>` : '') + '</li>';
    }).join('');
    box.innerHTML =
      `<div class="site-news-head"><strong>${fresh.length} new mod${fresh.length === 1 ? '' : 's'} on railroadermods.com</strong>` +
      ` <span class="site-news-tag">${site.modCount} mods on the site now</span>` +
      `<button class="btn btn-subtle btn-sm" id="site-news-dismiss">Dismiss</button></div><ul>${items}</ul>`;
    box.classList.remove('hidden');
    $('#site-news-dismiss').addEventListener('click', async () => {
      try {
        const data = await api('/api/site/dismiss', { method: 'POST' });
        state.site = data.site;
      } catch (err) {
        toast(err.message, 'error');
      }
      renderSiteNews();
    });
  }

  // --- Actions ---
  async function checkAllMods(silent = false) {
    const btn = $('#btn-check-all');
    btn.disabled = true;
    btn.textContent = 'Checking...';
    try {
      const data = await api('/api/mods/check-all', { method: 'POST' });
      state.mods = data.mods || [];
      if (data.system) state.system = data.system;
      if (data.site) state.site = data.site;
      if (data.watch) { state.watch = data.watch; renderWatchPending(); renderWatchStatus(); }
      if (data.selfUpdate) { state.selfUpdate = data.selfUpdate; renderSelfUpdate(); }
      renderSidebar();
      renderStats();
      renderModTable();
      renderSiteNews();
      const upd = state.mods.filter((m) => m.hasUpdate).length;
      if (!silent || upd > 0) {
        toast(upd > 0 ? `${upd} mod update(s) available!` : 'All registered mods are up to date.', upd > 0 ? 'warn' : 'success');
      }
      const fresh = (state.site && state.site.newMods) || [];
      if (fresh.length > 0 && !silent) {
        toast(`${fresh.length} new mod${fresh.length === 1 ? '' : 's'} on railroadermods.com.`, 'success');
      }
    } catch (err) {
      if (!silent) toast('Check failed: ' + err.message, 'error');
    } finally {
      btn.disabled = false;
      btn.textContent = '↻ Check All';
    }
  }

  async function updateAllMods() {
    const btn = $('#btn-update-all');
    btn.disabled = true;
    try {
      const data = await api('/api/mods/update-all', { method: 'POST' });
      state.mods = data.mods || [];
      renderSidebar();
      renderStats();
      renderModTable();
      loadDetected();
      if (data.failed > 0) {
        toast(`Updated ${data.updated} mod(s), ${data.failed} failed.`, 'warn');
      } else if (data.skippedPinned?.length) {
        toast(`Updated ${data.updated} mod(s). Skipped pinned: ${data.skippedPinned.join(', ')}`, 'warn');
      } else {
        toast(`Updated ${data.updated} mod(s) successfully!`, 'success');
      }
    } catch (err) {
      toast('Update all failed: ' + err.message, 'error');
    } finally {
      btn.disabled = false;
    }
  }

  async function handleModAction(act, id) {
    const mod = state.mods.find((x) => x.id === id);
    try {
      if (act === 'details') {
        await openDrawer(id);
        return;
      }
      if (act === 'check') {
        await api(`/api/mods/${encodeURIComponent(id)}/check`, { method: 'POST' });
        await refreshMods();
        toast('Checked repository for updates.', 'info');
      } else if (act === 'install') {
        if (mod && mod.hasUpdate && mod.updateBreaksDeps) {
          const blockers = (mod.requiredBy || []).filter((r) => r.wouldBreakOnUpdate)
            .map((r) => `${r.modName} (requires ${r.constraint})`).join('\n• ');
          if (!confirm(`Updating ${mod.displayName} to ${mod.latestVersion} will violate version pin(s) required by:\n\n• ${blockers}\n\nContinue anyway?`)) {
            return;
          }
        }
        const res = await api(`/api/mods/${encodeURIComponent(id)}/install`, { method: 'POST' });
        await refreshMods();
        loadDetected();
        toast(`Installed ${res.displayName} ${res.installedVersion}`, 'success');
      } else if (act === 'enable') {
        const res = await api(`/api/mods/${encodeURIComponent(id)}/enable`, { method: 'POST' });
        await refreshMods();
        loadDetected();
        toast(`Enabled ${res.displayName}`, 'success');
      } else if (act === 'disable') {
        if (mod && mod.requiredBy && mod.requiredBy.length > 0) {
          const deps = mod.requiredBy.map((r) => r.modName).join('\n• ');
          if (!confirm(`${mod.displayName} is required by the following active mod(s):\n\n• ${deps}\n\nDisable it anyway?`)) {
            return;
          }
        }
        const res = await api(`/api/mods/${encodeURIComponent(id)}/disable`, { method: 'POST' });
        await refreshMods();
        loadDetected();
        toast(`Disabled ${res.displayName}`, 'info');
      } else if (act === 'link-suggested') {
        if (!mod || !mod.suggestedRepoUrl) return;
        const res = await api(`/api/mods/${encodeURIComponent(id)}/link-repo`, {
          method: 'POST',
          body: JSON.stringify({
            repoUrl: mod.suggestedRepoUrl,
            assetFilter: mod.suggestedAssetFilter || '',
          }),
        });
        await refreshMods();
        loadDetected();
        toast(`Linked ${res.displayName} to ${res.repoDisplayPath}!`, 'success');
      } else if (act === 'remove') {
        const name = mod ? mod.displayName : 'this mod';
        if (!confirm(`Remove "${name}" from Switchyard?`)) {
          return;
        }
        await api(`/api/mods/${encodeURIComponent(id)}?deleteFiles=false`, { method: 'DELETE' });
        if (state.drawerModId === id) closeDrawer();
        await refreshMods();
        loadDetected();
        toast(`Removed ${name} from Switchyard.`, 'info');
      }
    } catch (err) {
      toast(err.message, 'error');
      await refreshMods();
    }
  }

  // --- Discover ---
  function applyInitialRoute() {
    const params = new URLSearchParams(window.location.search);
    const view = (params.get('view') || '').toLowerCase();
    const slug = (params.get('mod') || '').trim();
    const repo = (params.get('repo') || '').trim();
    const addRepo = (params.get('add') || '').trim();
    if (slug) {
      state.discover.spotlightSlug = slug;
      state.discover.showSiteList = false;
      switchView('discover');
      loadDiscoverSpotlight(slug, repo);
      return;
    }
    if (addRepo) {
      switchView('mods');
      $('#form-add-repo').reset();
      $('#add-url').value = addRepo;
      $('#add-install-now').checked = true;
      $('#probe-result').classList.add('hidden');
      $('#add-branch-wrap').classList.add('hidden');
      openModal('modal-add');
      try { window.history.replaceState(null, '', window.location.pathname); } catch (_) {}
      return;
    }
    if (view === 'discover') {
      state.discover.showSiteList = true;
      switchView('discover');
      renderDiscoverSpotlight();
      return;
    }
    if (['mods', 'detected', 'link', 'logs', 'settings'].includes(view)) {
      switchView(view);
    }
  }

  async function loadDiscoverSpotlight(slug, fallbackRepo = '') {
    state.discover.spotlightLoading = true;
    const fromNews = ((state.site && state.site.newMods) || []).find(
      (m) => (m.slug || '').toLowerCase() === slug.toLowerCase()
    );
    if (fromNews) {
      state.discover.spotlightMod = { ...fromNews, isNew: true };
    }
    renderDiscoverSpotlight();
    try {
      const detail = await api(`/api/site/mod/${encodeURIComponent(slug)}`);
      if (fallbackRepo && !detail.repo) {
        detail.repo = fallbackRepo;
      }
      state.discover.spotlightMod = detail;
    } catch (_) {
      if (!state.discover.spotlightMod) {
        state.discover.spotlightMod = {
          slug,
          title: slug,
          repo: fallbackRepo,
          url: `https://railroadermods.com/mod/${encodeURIComponent(slug)}`,
        };
      }
    } finally {
      state.discover.spotlightLoading = false;
      renderDiscoverSpotlight();
    }
  }

  function renderDiscoverSpotlight() {
    const box = $('#discover-spotlight');
    if (!box) return;

    if (state.discover.spotlightSlug) {
      const m = state.discover.spotlightMod;
      if (!m && state.discover.spotlightLoading) {
        box.innerHTML = `<div class="muted small">Loading mod details from railroadermods.com…</div>`;
        box.classList.remove('hidden');
        return;
      }
      if (!m) {
        box.classList.add('hidden');
        box.innerHTML = '';
        return;
      }
      const modUrl = m.url || `https://railroadermods.com/mod/${encodeURIComponent(m.slug || state.discover.spotlightSlug)}`;
      const reg = state.mods.find((x) =>
        (m.identifier && (x.identifier || '').toLowerCase() === m.identifier.toLowerCase()) ||
        (m.repo && x.repoCanonicalUrl && x.repoCanonicalUrl.toLowerCase().replace(/\/+$/, '') === m.repo.toLowerCase().replace(/\.git$/, '').replace(/\/+$/, ''))
      );
      const installed = (reg && reg.installedVersion) || (m.installed ? m.installedVersion : '');
      const statusBadge = installed
        ? `<span class="tag tag-ok">Installed ${esc(installed)}</span>`
        : m.queued
          ? `<span class="tag tag-ok">Installs when the game closes</span>`
          : m.isNew
            ? `<span class="tag tag-dll">New on railroadermods.com</span>`
            : `<span class="tag">railroadermods.com</span>`;
      let actionHtml = '';
      if (!installed && !m.queued && m.repo) {
        actionHtml = `<button class="btn btn-primary btn-sm" data-site-install="${esc(m.repo)}">⬇ Install in Switchyard</button>`;
      } else if (reg) {
        actionHtml = `<button class="btn btn-secondary btn-sm" data-discover-open="${esc(reg.id)}">View in Mods</button>`;
      }
      box.innerHTML =
        `<div class="discover-spotlight-head">` +
          `<div>` +
            `<div class="discover-spotlight-eyebrow">${statusBadge}</div>` +
            `<h3>${esc(m.title || m.slug)}</h3>` +
          `</div>` +
          `<button type="button" class="icon-btn" data-spotlight-close title="Dismiss">✕</button>` +
        `</div>` +
        `<p class="discover-spotlight-desc">${esc(m.tagline || 'View the mod page on railroadermods.com for full details, screenshots, and release notes.')}</p>` +
        `<div class="discover-spotlight-url"><a href="${esc(modUrl)}" target="_blank" rel="noopener">${esc(modUrl)} ↗</a></div>` +
        `<div class="discover-spotlight-actions">` +
          `<a class="btn btn-secondary btn-sm" href="${esc(modUrl)}" target="_blank" rel="noopener">Open on railroadermods.com ↗</a>` +
          actionHtml +
        `</div>`;
      box.classList.remove('hidden');
      return;
    }

    if (state.discover.showSiteList) {
      const fresh = (state.site && state.site.newMods) || [];
      const count = (state.site && state.site.modCount) || 0;
      const rows = fresh.length
        ? fresh.map((m) => {
            const url = m.url || `https://railroadermods.com/mod/${encodeURIComponent(m.slug)}`;
            const btn = m.queued
              ? '<span class="tag tag-ok">Installs when the game closes</span>'
              : (m.repo ? `<button class="btn btn-primary btn-xs" data-site-install="${esc(m.repo)}">⬇ Install</button>` : '');
            return `<li class="discover-site-item">` +
              `<div class="discover-site-item-main">` +
                `<a href="${esc(url)}" target="_blank" rel="noopener"><strong>${esc(m.title)}</strong> ↗</a>` +
                (m.tagline ? `<div class="muted small">${esc(m.tagline)}</div>` : '') +
              `</div>` +
              `<div class="discover-site-item-actions">${btn}</div>` +
            `</li>`;
          }).join('')
        : `<li class="muted small">No unread new mods right now.</li>`;
      box.innerHTML =
        `<div class="discover-spotlight-head">` +
          `<div>` +
            `<div class="discover-spotlight-eyebrow"><span class="tag tag-dll">railroadermods.com</span>${count ? ` <span class="muted small">${count} mods on the site</span>` : ''}</div>` +
            `<h3>New on railroadermods.com</h3>` +
          `</div>` +
          `<button type="button" class="icon-btn" data-spotlight-close title="Dismiss">✕</button>` +
        `</div>` +
        `<ul class="discover-site-list">${rows}</ul>` +
        `<div class="discover-spotlight-actions">` +
          `<a class="btn btn-secondary btn-sm" href="https://railroadermods.com/" target="_blank" rel="noopener">Browse railroadermods.com ↗</a>` +
        `</div>`;
      box.classList.remove('hidden');
      return;
    }

    box.classList.add('hidden');
    box.innerHTML = '';
  }

  document.addEventListener('click', (e) => {
    if (e.target.closest('[data-spotlight-close]')) {
      state.discover.spotlightSlug = '';
      state.discover.spotlightMod = null;
      state.discover.showSiteList = false;
      renderDiscoverSpotlight();
      if (window.location.search) {
        try { window.history.replaceState(null, '', window.location.pathname); } catch (_) {}
      }
      return;
    }
    const openBtn = e.target.closest('#discover-spotlight [data-discover-open]');
    if (openBtn) {
      switchView('mods');
      openDrawer(openBtn.dataset.discoverOpen);
    }
  });

  function switchView(v) {
    state.activeView = v;
    $$('.nav-item').forEach((b) => b.classList.toggle('active', b.dataset.view === v));
    $$('.view').forEach((sec) => sec.classList.toggle('active', sec.id === 'view-' + v));
    if (v === 'detected') loadDetected();
    if (v === 'link') {
      renderLinkBlurb();
      loadDetected();
    }
    if (v === 'logs') renderLogs();
    if (v === 'settings') renderSettings();
    if (v === 'discover') {
      renderDiscoverSpotlight();
      if (!state.discover.loaded && !state.discover.loading) {
        runDiscoverSearch(1);
      }
    }
  }

  async function runDiscoverSearch(page = 1) {
    state.discover.loading = true;
    state.discover.depLookup = '';
    state.discover.page = page;
    state.discover.error = '';
    renderDiscover();

    try {
      const qs = new URLSearchParams({
        q: state.discover.query,
        mode: state.discover.mode,
        sort: state.discover.sort,
        page: String(page),
      });
      const data = await api('/api/discover/github?' + qs.toString());
      state.discover.results = data.results;
      state.discover.loaded = true;
      if (data.system) {
        state.system = data.system;
        renderSidebar();
      }
    } catch (err) {
      state.discover.error = err.message;
    } finally {
      state.discover.loading = false;
      renderDiscover();
    }
  }

  async function runDiscoverDependency(identifier) {
    closeDrawer();
    switchView('discover');
    state.discover.loading = true;
    state.discover.depLookup = identifier;
    state.discover.error = '';
    $('#discover-query').value = identifier;
    renderDiscover();

    try {
      const data = await api('/api/discover/dependency?id=' + encodeURIComponent(identifier));
      state.discover.results = data.results;
      state.discover.loaded = true;
      if (data.system) {
        state.system = data.system;
        renderSidebar();
      }
    } catch (err) {
      state.discover.error = err.message;
    } finally {
      state.discover.loading = false;
      renderDiscover();
    }
  }

  function externalHostLabel(rawUrl) {
    try {
      const host = new URL(rawUrl).hostname.replace(/^www\./i, '').toLowerCase();
      if (host === 'nexusmods.com') return 'Nexus Mods';
      return host || 'External';
    } catch {
      return 'External';
    }
  }

  function externalShortLabel(rawUrl) {
    const h = externalHostLabel(rawUrl);
    return h === 'Nexus Mods' ? 'Nexus' : h;
  }

  function renderDiscover() {
    const grid = $('#discover-grid');
    const banner = $('#discover-banner');
    const meta = $('#discover-meta');
    const pager = $('#discover-pager');

    if (state.discover.loading) {
      banner.classList.add('hidden');
      pager.classList.add('hidden');
      const srcLabel =
        state.discover.mode === 'site'
          ? 'railroadermods.com'
          : state.discover.mode === 'external'
            ? 'external directory links'
            : 'railroadermods.com & GitHub';
      meta.textContent = `Searching ${srcLabel}...`;
      grid.innerHTML = `<div class="muted" style="grid-column:1/-1;text-align:center;padding:36px;">Searching ${srcLabel}...</div>`;
      return;
    }

    if (state.discover.error) {
      banner.className = 'probe-box err';
      banner.textContent = '⚠ ' + state.discover.error;
      banner.classList.remove('hidden');
      grid.innerHTML = '';
      pager.classList.add('hidden');
      meta.textContent = '';
      return;
    }

    const res = state.discover.results;
    if (!res) {
      grid.innerHTML = '';
      return;
    }

    if (state.discover.depLookup) {
      banner.className = 'probe-box ok';
      banner.innerHTML = `Searching GitHub for dependency <code>${esc(state.discover.depLookup)}</code>` +
        (res.usedCodeSearch
          ? ' (matched via <code>Info.json</code> code search)'
          : ' (via public repo search — add a GitHub Token in Settings to enable exact <code>Info.json</code> code search)');
      banner.classList.remove('hidden');
    } else {
      banner.classList.add('hidden');
    }

    meta.textContent = `${res.totalCount.toLocaleString()} match(es)`;
    const items = res.items || [];
    if (!items.length) {
      const emptyTitle = state.discover.mode === 'external'
        ? 'No matching external directory links found'
        : 'No matching repositories found';
      grid.innerHTML = `<div class="empty-state" style="grid-column:1/-1;"><div class="empty-ico">⌕</div><h3>${emptyTitle}</h3><p>Try a broader keyword or switch to <strong>All Railroader Mods</strong>.</p></div>`;
      pager.classList.add('hidden');
      return;
    }

    // Re-check registration / local install status against current state.mods so buttons flip immediately.
    const registeredMap = new Map();
    const installedByIdent = new Map();
    const installedByExternal = new Map();
    for (const m of state.mods) {
      if (m.repoCanonicalUrl) registeredMap.set(m.repoCanonicalUrl.toLowerCase().replace(/\/+$/, ''), m.id);
      if (m.identifier) installedByIdent.set(m.identifier.toLowerCase().trim(), m.id);
      if (m.nexusUrl) installedByExternal.set(m.nexusUrl.toLowerCase().replace(/\/+$/, ''), m.id);
      if (m.externalPageUrl) installedByExternal.set(m.externalPageUrl.toLowerCase().replace(/\/+$/, ''), m.id);
    }

    grid.innerHTML = items.map((it) => {
      const normUrl = (it.htmlUrl || '').toLowerCase().replace(/\/+$/, '');
      if (it.externalOnly) {
        const localId =
          (it.identifier ? installedByIdent.get(it.identifier.toLowerCase().trim()) : '') ||
          installedByExternal.get(normUrl) ||
          (it.alreadyRegistered ? it.registeredModId : '');
        const hostLabel = externalHostLabel(it.htmlUrl);
        const actionsHtml = localId
          ? `<div style="display:flex;gap:6px;align-items:center;">
               <span class="tag tag-ok">✓ Installed</span>
               <button class="btn btn-subtle btn-xs" data-discover-open="${esc(localId)}">View</button>
               <a class="btn btn-secondary btn-xs" href="${esc(it.htmlUrl)}" target="_blank" rel="noopener">↗ Open Page</a>
             </div>`
          : `<a class="btn btn-primary btn-xs" href="${esc(it.htmlUrl)}" target="_blank" rel="noopener">↗ Open Page</a>`;

        return `
          <article class="discover-card">
            <div class="discover-card-top">
              <div>
                <a class="discover-repo-name" href="${esc(it.htmlUrl)}" target="_blank" rel="noopener">${esc(it.name)}</a>
                ${it.owner ? `<div class="discover-owner">${esc(it.owner)}</div>` : ''}
              </div>
              <div style="display:flex;gap:5px;align-items:center;">
                <span class="tag">External</span>
              </div>
            </div>
            ${it.category ? `<div class="discover-topics"><span class="topic-pill">${esc(it.category)}</span></div>` : ''}
            <div class="discover-card-actions">
              <span class="small muted">${esc(hostLabel)}</span>
              ${actionsHtml}
            </div>
          </article>`;
      }

      const regId = registeredMap.get(normUrl) || (it.alreadyRegistered ? it.registeredModId : '');
      const topicsHtml = (it.topics || []).slice(0, 4).map((t) => `<span class="topic-pill">${esc(t)}</span>`).join('');
      const actionsHtml = regId
        ? `<span class="tag tag-ok">✓ Registered</span><button class="btn btn-subtle btn-xs" data-discover-open="${esc(regId)}">View</button>`
        : `<div style="display:flex;gap:6px;">
             <button class="btn btn-secondary btn-xs" data-discover-reg="${esc(it.htmlUrl)}" data-install="false">+ Register</button>
             <button class="btn btn-primary btn-xs" data-discover-reg="${esc(it.htmlUrl)}" data-install="true">⬇ Install</button>
           </div>`;

      return `
        <article class="discover-card">
          <div class="discover-card-top">
            <div>
              <a class="discover-repo-name" href="${esc(it.htmlUrl)}" target="_blank" rel="noopener">${esc(it.name)}</a>
              <div class="discover-owner">${esc(it.owner)}</div>
            </div>
            <div style="display:flex;gap:5px;align-items:center;">
              ${it.archived ? '<span class="tag tag-warn">Archived</span>' : ''}
              ${it.stargazersCount ? `<span class="small mono muted">★ ${it.stargazersCount}</span>` : ''}
            </div>
          </div>
          <div class="discover-desc">${esc(it.description || 'No description provided.')}</div>
          ${it.matchPath ? `<div class="small mono muted">Manifest: ${esc(it.matchPath)}</div>` : ''}
          ${topicsHtml ? `<div class="discover-topics">${topicsHtml}</div>` : ''}
          <div class="discover-meta-row">
            ${it.language ? `<span>${esc(it.language)}</span>` : ''}
            ${(it.pushedAt || it.updatedAt) ? `<span>Updated ${esc(formatDate(it.pushedAt || it.updatedAt))}</span>` : ''}
          </div>
          <div class="discover-card-actions">
            <a class="small" href="${esc(it.htmlUrl)}" target="_blank" rel="noopener">↗ GitHub</a>
            ${actionsHtml}
          </div>
        </article>`;
    }).join('');

    if (!state.discover.depLookup && res.totalCount > res.perPage) {
      const maxPage = Math.min(40, Math.ceil(res.totalCount / res.perPage));
      $('#discover-page-label').textContent = `Page ${res.page} of ${maxPage}`;
      $('#btn-discover-prev').disabled = res.page <= 1;
      $('#btn-discover-next').disabled = res.page >= maxPage;
      pager.classList.remove('hidden');
    } else {
      pager.classList.add('hidden');
    }
  }

  function openModal(id) {
    $(`#${id}`).classList.remove('hidden');
  }
  function closeModal(id) {
    $(`#${id}`).classList.add('hidden');
  }

  // --- Event Listeners ---
  $$('.nav-item').forEach((btn) => {
    btn.addEventListener('click', () => switchView(btn.dataset.view));
  });

  // Discover interactions
  $('#discover-form').addEventListener('submit', (e) => {
    e.preventDefault();
    state.discover.query = $('#discover-query').value.trim();
    state.discover.sort = $('#discover-sort').value;
    runDiscoverSearch(1);
  });

  $('#discover-sort').addEventListener('change', (e) => {
    state.discover.sort = e.target.value;
    state.discover.query = $('#discover-query').value.trim();
    runDiscoverSearch(1);
  });

  $('#discover-modes').addEventListener('click', (e) => {
    const pill = e.target.closest('.pill');
    if (!pill) return;
    state.discover.mode = pill.dataset.mode;
    $$('#discover-modes .pill').forEach((p) => p.classList.toggle('active', p === pill));
    state.discover.query = $('#discover-query').value.trim();
    runDiscoverSearch(1);
  });

  $('#btn-discover-prev').addEventListener('click', () => {
    if (state.discover.page > 1) runDiscoverSearch(state.discover.page - 1);
  });
  $('#btn-discover-next').addEventListener('click', () => {
    runDiscoverSearch(state.discover.page + 1);
  });

  $('#discover-grid').addEventListener('click', async (e) => {
    const openBtn = e.target.closest('[data-discover-open]');
    if (openBtn) {
      switchView('mods');
      openDrawer(openBtn.dataset.discoverOpen);
      return;
    }
    const regBtn = e.target.closest('[data-discover-reg]');
    if (!regBtn) return;
    const repoUrl = regBtn.dataset.discoverReg;
    const installNow = regBtn.dataset.install === 'true';
    const origText = regBtn.textContent;
    regBtn.disabled = true;
    regBtn.textContent = installNow ? 'Installing...' : 'Adding...';
    try {
      const res = await api('/api/mods', {
        method: 'POST',
        body: JSON.stringify({ repoUrl, installNow }),
      });
      await refreshMods();
      loadDetected();
      renderDiscover();
      toast(installNow ? `Installed ${res.displayName}!` : `Registered ${res.displayName}.`, 'success');
    } catch (err) {
      toast(err.message, 'error');
      regBtn.disabled = false;
      regBtn.textContent = origText;
    }
  });

  $('#mod-search').addEventListener('input', (e) => {
    state.search = e.target.value;
    renderModTable();
  });

  $('#filter-pills').addEventListener('click', (e) => {
    const pill = e.target.closest('.pill');
    if (!pill) return;
    state.filter = pill.dataset.filter;
    $$('#filter-pills .pill').forEach((p) => p.classList.toggle('active', p === pill));
    renderModTable();
  });

  $('#mod-sort').addEventListener('change', (e) => {
    state.sort = e.target.value;
    renderModTable();
  });

  function openSuggestLinkModal(info) {
    $('#form-suggest-link').reset();
    $('#suggest-feedback').classList.add('hidden');
    $('#suggest-mod-name').textContent = info.modName || info.identifier || '—';
    $('#suggest-mod-id').textContent = info.identifier || '—';
    $('#suggest-mod-folder').textContent = info.folderName ? `Mods/${info.folderName}` : '—';
    $('#suggest-hidden-id').value = info.identifier || '';
    $('#suggest-hidden-name').value = info.modName || '';
    $('#suggest-hidden-author').value = info.author || '';
    $('#suggest-hidden-folder').value = info.folderName || '';
    if (info.repoUrl) {
      $('#suggest-repo').value = info.repoUrl;
    }
    $('#suggest-no-repo').checked = !!info.noRepo;
    openModal('modal-suggest-link');
    setTimeout(() => $('#suggest-repo').focus(), 40);
  }

  function openSuggestForModId(modId) {
    const m = state.mods.find((x) => x.id === modId);
    if (!m) return;
    openSuggestLinkModal({
      identifier: m.identifier || '',
      modName: m.displayName || m.name || '',
      author: m.author || '',
      folderName: m.installedFolder || '',
      nexusUrl: m.nexusUrl || '',
      repoUrl: m.suggestedRepoUrl || '',
      noRepo: !!m.noGitRepo,
    });
  }

  $('#mod-tbody').addEventListener('click', (e) => {
    const sugBtn = e.target.closest('[data-suggest-mod]');
    if (sugBtn) {
      openSuggestForModId(sugBtn.dataset.suggestMod);
      return;
    }
    const findBtn = e.target.closest('[data-find-local]');
    if (findBtn) {
      runDiscoverDependency(findBtn.dataset.findLocal);
      return;
    }
    const btn = e.target.closest('[data-act]');
    if (!btn) return;
    handleModAction(btn.dataset.act, btn.dataset.id);
  });

  async function importFromModsFolder(includeLocal, folderName = '') {
    try {
      const data = await api('/api/detected/import', {
        method: 'POST',
        body: JSON.stringify({ includeLocal, folderName }),
      });
      state.mods = data.mods || state.mods;
      if (data.detected) {
        state.detected = data.detected;
        $('#nav-detected-count').textContent = String(state.detected.length);
      }
      renderAll();
      renderDetected();
      const r = data.result || {};
      const total = (r.importedGit || 0) + (r.importedLocal || 0);
      if (total === 0) {
        toast('All detected mods are already in Switchyard.', 'info');
      } else {
        toast(`Imported ${r.importedGit || 0} Git-tracked + ${r.importedLocal || 0} local mod(s)!`, 'success');
      }
    } catch (err) {
      toast('Import failed: ' + err.message, 'error');
    }
  }

  $('#btn-empty-scan').addEventListener('click', async () => {
    const btn = $('#btn-empty-scan');
    btn.disabled = true;
    btn.textContent = 'Scanning & Importing...';
    await importFromModsFolder(true);
    btn.disabled = false;
    btn.textContent = '📂 Scan & Import from Railroader/Mods';
  });

  $('#btn-add-repo').addEventListener('click', () => {
    $('#form-add-repo').reset();
    $('#probe-result').classList.add('hidden');
    $('#add-branch-wrap').classList.add('hidden');
    openModal('modal-add');
    setTimeout(() => $('#add-url').focus(), 40);
  });
  $('#btn-empty-add').addEventListener('click', () => $('#btn-add-repo').click());
  $('#btn-check-all').addEventListener('click', () => checkAllMods(false));
  $('#btn-update-all').addEventListener('click', updateAllMods);

  $('#btn-import-export').addEventListener('click', () => {
    $('#import-feedback').classList.add('hidden');
    openModal('modal-import');
  });
  $('#btn-empty-import').addEventListener('click', () => $('#btn-import-export').click());

  $$('[data-close]').forEach((btn) => {
    btn.addEventListener('click', () => closeModal(btn.dataset.close));
  });
  $('#btn-close-drawer').addEventListener('click', closeDrawer);
  $('#drawer-backdrop').addEventListener('click', closeDrawer);

  $('#add-channel').addEventListener('change', (e) => {
    $('#add-branch-wrap').classList.toggle('hidden', e.target.value !== 'branch');
  });

  // Probe Repo Preview
  $('#btn-probe-repo').addEventListener('click', async () => {
    const url = $('#add-url').value.trim();
    if (!url) { toast('Enter a repository URL first.', 'warn'); return; }
    const box = $('#probe-result');
    box.className = 'probe-box';
    box.textContent = 'Checking repository...';
    box.classList.remove('hidden');
    try {
      const rel = await api('/api/mods/probe', {
        method: 'POST',
        body: JSON.stringify({
          repoUrl: url,
          provider: $('#add-provider').value,
          channel: $('#add-channel').value,
          branch: $('#add-branch').value,
          assetFilter: $('#add-asset-filter').value,
        }),
      });
      box.className = 'probe-box ok';
      const assetLine = rel.asset
        ? `${esc(rel.asset.name)} ${rel.asset.size ? '(' + formatBytes(rel.asset.size) + ')' : ''}${rel.asset.isSourceZip ? ' [source archive]' : ''}`
        : 'Git clone fallback';
      box.innerHTML = `
        <div><strong>✓ Found ${esc(providerBadge(rel.repo.provider))} repo:</strong> <code>${esc(rel.repo.displayPath)}</code></div>
        <div class="mt-8 small">Latest version: <strong class="mono">${esc(rel.version)}</strong> ${rel.publishedAt ? '• ' + esc(formatDate(rel.publishedAt)) : ''}</div>
        <div class="small muted">Package: <span class="mono">${assetLine}</span></div>`;
    } catch (err) {
      box.className = 'probe-box err';
      box.textContent = '⚠ ' + err.message;
    }
  });

  // Submit Register Repo
  $('#form-add-repo').addEventListener('submit', async (e) => {
    e.preventDefault();
    const btn = $('#btn-submit-add');
    const installNow = $('#add-install-now').checked;
    btn.disabled = true;
    btn.textContent = installNow ? 'Registering & Installing...' : 'Registering...';
    try {
      const res = await api('/api/mods', {
        method: 'POST',
        body: JSON.stringify({
          repoUrl: $('#add-url').value.trim(),
          provider: $('#add-provider').value,
          channel: $('#add-channel').value,
          branch: $('#add-branch').value.trim(),
          assetFilter: $('#add-asset-filter').value.trim(),
          customName: $('#add-custom-name').value.trim(),
          installNow,
        }),
      });
      closeModal('modal-add');
      await refreshMods();
      loadDetected();
      toast(installNow ? `Registered and installed ${res.displayName}!` : `Registered ${res.displayName}.`, 'success');
    } catch (err) {
      const box = $('#probe-result');
      box.className = 'probe-box err';
      box.textContent = '⚠ ' + err.message;
      box.classList.remove('hidden');
    } finally {
      btn.disabled = false;
      btn.textContent = 'Register Repository';
    }
  });

  // Suggest Git Repository Link modal form
  $('#suggest-repo').addEventListener('input', () => {
    if ($('#suggest-repo').value.trim() !== '') {
      $('#suggest-no-repo').checked = false;
    }
  });
  $('#form-suggest-link').addEventListener('submit', async (e) => {
    e.preventDefault();
    const btn = $('#btn-submit-suggest');
    const box = $('#suggest-feedback');
    const orig = btn.textContent;
    btn.disabled = true;
    btn.textContent = 'Submitting...';
    box.classList.add('hidden');
    try {
      const res = await api('/api/repo-map/suggest', {
        method: 'POST',
        body: JSON.stringify({
          identifier: $('#suggest-hidden-id').value.trim(),
          modName: $('#suggest-hidden-name').value.trim(),
          author: $('#suggest-hidden-author').value.trim(),
          folderName: $('#suggest-hidden-folder').value.trim(),
          repoUrl: $('#suggest-repo').value.trim(),
          assetFilter: $('#suggest-asset-filter').value.trim(),
          noRepo: $('#suggest-no-repo').checked,
          note: $('#suggest-note').value.trim(),
        }),
      });
      closeModal('modal-suggest-link');
      toast(res.message || 'Suggestion submitted for moderator review. Thank you!', 'success');
    } catch (err) {
      box.className = 'probe-box err';
      box.textContent = '⚠ ' + err.message;
      box.classList.remove('hidden');
    } finally {
      btn.disabled = false;
      btn.textContent = orig;
    }
  });

  // Bulk Import
  $('#btn-run-import').addEventListener('click', async () => {
    const text = $('#import-text').value.trim();
    if (!text) { toast('Paste at least one repository URL or JSON pack.', 'warn'); return; }
    const btn = $('#btn-run-import');
    btn.disabled = true;
    btn.textContent = 'Importing...';
    try {
      const data = await api('/api/pack/import', {
        method: 'POST',
        body: JSON.stringify({ text }),
      });
      state.mods = data.mods || [];
      renderSidebar();
      renderStats();
      renderModTable();
      const r = data.result || {};
      const box = $('#import-feedback');
      box.className = 'probe-box ' + (r.errors?.length ? 'err' : 'ok');
      box.innerHTML = `<div>Added <strong>${r.added || 0}</strong>, skipped <strong>${r.skipped || 0}</strong> already registered${r.errors?.length ? `, <strong>${r.errors.length}</strong> failed` : ''}.</div>` +
        (r.errors?.length ? `<div class="small mt-8">${r.errors.map(esc).join('<br>')}</div>` : '');
      box.classList.remove('hidden');
      toast(`Imported ${r.added || 0} repository source(s).`, 'success');
    } catch (err) {
      toast('Import failed: ' + err.message, 'error');
    } finally {
      btn.disabled = false;
      btn.textContent = 'Import Repositories';
    }
  });

  // Drawer interactions (delegated)
  $('#drawer-body').addEventListener('click', async (e) => {
    const actBtn = e.target.closest('[data-act]');
    if (actBtn) {
      await handleModAction(actBtn.dataset.act, actBtn.dataset.id);
      return;
    }
    const openBtn = e.target.closest('[data-open-path]');
    if (openBtn) {
      try {
        await api('/api/open-folder', { method: 'POST', body: JSON.stringify({ path: openBtn.dataset.openPath }) });
      } catch (err) { toast(err.message, 'error'); }
      return;
    }
    const rbBtn = e.target.closest('[data-rollback-id]');
    if (rbBtn) {
      if (!confirm('Restore this backup version into Railroader/Mods?')) return;
      try {
        const res = await api(`/api/mods/${encodeURIComponent(rbBtn.dataset.rollbackMod)}/rollback`, {
          method: 'POST',
          body: JSON.stringify({ backupId: rbBtn.dataset.rollbackId }),
        });
        await refreshMods();
        toast(`Rolled back ${res.displayName} to ${res.installedVersion}`, 'success');
      } catch (err) { toast(err.message, 'error'); }
      return;
    }
    const sugBtn = e.target.closest('[data-suggest-mod]');
    if (sugBtn) {
      openSuggestForModId(sugBtn.dataset.suggestMod);
      return;
    }
    const instDepBtn = e.target.closest('[data-install-dep-repo]');
    if (instDepBtn) {
      const orig = instDepBtn.textContent;
      instDepBtn.disabled = true;
      instDepBtn.textContent = 'Installing...';
      try {
        const res = await api('/api/mods', {
          method: 'POST',
          body: JSON.stringify({
            repoUrl: instDepBtn.dataset.installDepRepo,
            assetFilter: instDepBtn.dataset.installDepFilter || '',
            installNow: true,
          }),
        });
        await refreshMods();
        loadDetected();
        toast(`Installed ${res.displayName}!`, 'success');
      } catch (err) {
        toast(err.message, 'error');
        instDepBtn.disabled = false;
        instDepBtn.textContent = orig;
      }
      return;
    }
    const findDepBtn = e.target.closest('[data-find-dep]');
    if (findDepBtn) {
      runDiscoverDependency(findDepBtn.dataset.findDep);
      return;
    }
    const addDepBtn = e.target.closest('[data-add-dep]');
    if (addDepBtn) {
      $('#form-add-repo').reset();
      $('#add-custom-name').value = addDepBtn.dataset.addDep;
      $('#probe-result').classList.add('hidden');
      openModal('modal-add');
      setTimeout(() => $('#add-url').focus(), 40);
      return;
    }
    const uninstBtn = e.target.closest('[data-uninstall-mod]');
    if (uninstBtn) {
      const mod = state.mods.find((x) => x.id === uninstBtn.dataset.uninstallMod);
      let msg = 'Remove installed mod files from Railroader? (The Git repo source will stay registered.)';
      if (mod && mod.requiredBy && mod.requiredBy.length > 0) {
        const deps = mod.requiredBy.map((r) => r.modName).join('\n• ');
        msg = `Warning: ${mod.displayName} is required by:\n\n• ${deps}\n\nUninstall its files anyway?`;
      }
      if (!confirm(msg)) return;
      try {
        await api(`/api/mods/${encodeURIComponent(uninstBtn.dataset.uninstallMod)}/uninstall`, { method: 'POST' });
        await refreshMods();
        loadDetected();
        toast('Uninstalled mod files.', 'info');
      } catch (err) { toast(err.message, 'error'); }
      return;
    }
    const remBtn = e.target.closest('[data-remove-mod]');
    if (remBtn) {
      const delFiles = remBtn.dataset.deleteFiles === 'true';
      const mod = state.mods.find((x) => x.id === remBtn.dataset.removeMod);
      const isLocal = mod && mod.resolvedProvider === 'local';
      const name = mod ? mod.displayName : 'this mod';
      let msg;
      if (!mod || !mod.installedVersion) {
        msg = `Remove "${name}" from Switchyard?`;
      } else if (isLocal) {
        msg = delFiles
          ? `Remove "${name}" from Switchyard AND delete its installed files from disk?`
          : `Remove "${name}" from Switchyard? (Its files in Railroader/Mods will remain.)`;
      } else {
        msg = delFiles
          ? 'Remove this Git repo source AND delete its installed mod files from disk?'
          : 'Remove this Git repo source from Switchyard? (Installed files in Railroader/Mods will remain.)';
      }
      if (delFiles && mod && mod.requiredBy && mod.requiredBy.length > 0) {
        const deps = mod.requiredBy.map((r) => r.modName).join('\n• ');
        msg = `Warning: ${mod.displayName} is required by:\n\n• ${deps}\n\nRemove and delete its installed files anyway?`;
      }
      if (!confirm(msg)) return;
      try {
        await api(`/api/mods/${encodeURIComponent(remBtn.dataset.removeMod)}?deleteFiles=${delFiles}`, { method: 'DELETE' });
        closeDrawer();
        await refreshMods();
        loadDetected();
        toast(`Removed ${name} from Switchyard.`, 'info');
      } catch (err) { toast(err.message, 'error'); }
    }
  });

  $('#drawer-body').addEventListener('submit', async (e) => {
    const linkForm = e.target.closest('#form-link-repo');
    if (linkForm) {
      e.preventDefault();
      const id = linkForm.dataset.modId;
      const repoUrl = linkForm.querySelector('[name="repoUrl"]').value.trim();
      if (!repoUrl) return;
      try {
        const res = await api(`/api/mods/${encodeURIComponent(id)}/link-repo`, {
          method: 'POST',
          body: JSON.stringify({ repoUrl }),
        });
        await refreshMods();
        toast(`Linked ${res.displayName} to ${res.repoDisplayPath}!`, 'success');
      } catch (err) {
        toast(err.message, 'error');
      }
      return;
    }

    const form = e.target.closest('#form-mod-cfg');
    if (!form) return;
    e.preventDefault();
    const id = form.dataset.modId;
    const fd = new FormData(form);
    try {
      await api(`/api/mods/${encodeURIComponent(id)}`, {
        method: 'PATCH',
        body: JSON.stringify({
          provider: fd.get('provider'),
          channel: fd.get('channel'),
          branch: fd.get('branch'),
          assetFilter: fd.get('assetFilter'),
          customName: fd.get('customName'),
          preserveUserFiles: form.querySelector('[name="preserveUserFiles"]').checked,
        }),
      });
      await refreshMods();
      toast('Updated tracking options and re-checked repository.', 'success');
    } catch (err) {
      toast(err.message, 'error');
    }
  });

  $('#watch-suggest-prompt').addEventListener('click', async (e) => {
    const btn = e.target.closest('[data-watch-suggest-choice]');
    if (!btn) return;
    const mode = btn.dataset.watchSuggestChoice;
    btn.disabled = true;
    try {
      const res = await api('/api/watch/suggest-choice', {
        method: 'POST',
        body: JSON.stringify({ mode }),
      });
      if (res.settings) state.settings = res.settings;
      if (res.watch) state.watch = res.watch;
      renderWatchPending();
      renderWatchStatus();
      renderSettings();
      toast(res.message || 'Preference saved.', mode === 'dismiss' ? 'info' : 'success');
    } catch (err) {
      toast(err.message, 'error');
      btn.disabled = false;
    }
  });

  // Unmanaged folders banner on the Mods view
  $('#unmanaged-banner').addEventListener('click', async (e) => {
    if (e.target.closest('#btn-unmanaged-open')) {
      switchView('detected');
      loadDetected();
      return;
    }
    const impBtn = e.target.closest('#btn-unmanaged-import-all');
    if (impBtn) {
      impBtn.disabled = true;
      impBtn.textContent = 'Importing...';
      await importFromModsFolder(true);
    }
  });

  // Detected Mods Folder interactions
  $('#btn-rescan-detected').addEventListener('click', loadDetected);
  $('#btn-detected-open').addEventListener('click', () => openModsFolder());
  $('#btn-open-mods-dir').addEventListener('click', () => openModsFolder());
  $('#btn-import-all-detected').addEventListener('click', async () => {
    const btn = $('#btn-import-all-detected');
    btn.disabled = true;
    btn.textContent = 'Importing...';
    await importFromModsFolder(true);
    btn.disabled = false;
    btn.textContent = '⬇ Import All to Switchyard';
  });
  $('#btn-import-git-detected').addEventListener('click', async () => {
    const btn = $('#btn-import-git-detected');
    btn.disabled = true;
    btn.textContent = 'Tracking...';
    await importFromModsFolder(false);
    btn.disabled = false;
    btn.textContent = '+ Track Git Mods Only';
  });

  $('#detected-tbody').addEventListener('click', async (e) => {
    const delBtn = e.target.closest('[data-delete-detected]');
    if (delBtn) {
      const folder = delBtn.dataset.deleteDetected;
      const item = (state.detected || []).find((x) => x.folderName === folder);
      const label = (item && item.info && item.info.name) ? `${item.info.name} (Mods/${folder})` : `Mods/${folder}`;
      if (!confirm(`Delete "${label}" from your Railroader Mods folder?\n\nThis permanently deletes the folder from disk. Make sure Railroader is closed if it is a DLL mod.`)) {
        return;
      }
      delBtn.disabled = true;
      try {
        const res = await api(`/api/detected/${encodeURIComponent(folder)}`, { method: 'DELETE' });
        state.detected = res.detected || [];
        $('#nav-detected-count').textContent = String(state.detected.length);
        renderDetected();
        renderLinkBlurb();
        toast(`Deleted Mods/${folder}.`, 'info');
      } catch (err) {
        toast(err.message, 'error');
        delBtn.disabled = false;
      }
      return;
    }
    const impLocalBtn = e.target.closest('[data-import-local]');
    if (impLocalBtn) {
      impLocalBtn.disabled = true;
      await importFromModsFolder(true, impLocalBtn.dataset.importLocal);
      return;
    }
    const regBtn = e.target.closest('[data-register-url]');
    if (regBtn) {
      regBtn.disabled = true;
      try {
        const res = await api('/api/mods', {
          method: 'POST',
          body: JSON.stringify({
            repoUrl: regBtn.dataset.registerUrl,
            assetFilter: regBtn.dataset.registerFilter || '',
            installNow: false,
          }),
        });
        await refreshMods();
        await loadDetected();
        toast(`Now tracking ${res.displayName} from Git!`, 'success');
      } catch (err) {
        toast(err.message, 'error');
        regBtn.disabled = false;
      }
      return;
    }
    const openBtn = e.target.closest('[data-detected-open]');
    if (openBtn) {
      switchView('mods');
      openDrawer(openBtn.dataset.detectedOpen);
      return;
    }
    const sugDetBtn = e.target.closest('[data-suggest-detected]');
    if (sugDetBtn) {
      const folder = sugDetBtn.dataset.suggestDetected;
      const item = (state.detected || []).find((x) => x.folderName === folder);
      if (item) {
        const info = item.info || {};
        openSuggestLinkModal({
          identifier: info.identifier || info.id || '',
          modName: info.name || item.folderName,
          author: info.author || '',
          folderName: item.folderName,
          nexusUrl: item.nexusUrl || '',
          repoUrl: item.detectedRepoUrl || '',
          noRepo: !!item.noGitRepo,
        });
      }
      return;
    }
    const manualBtn = e.target.closest('[data-manual-add]');
    if (manualBtn) {
      $('#form-add-repo').reset();
      $('#add-custom-name').value = manualBtn.dataset.manualAdd;
      $('#add-install-now').checked = false;
      $('#probe-result').classList.add('hidden');
      openModal('modal-add');
      setTimeout(() => $('#add-url').focus(), 40);
    }
  });

  async function openModsFolder() {
    try {
      await api('/api/open-folder', { method: 'POST', body: JSON.stringify({}) });
    } catch (err) {
      toast(err.message, 'error');
    }
  }

  // Settings interactions
  $('#detected-paths-list').addEventListener('click', (e) => {
    const btn = e.target.closest('[data-use-path]');
    if (btn) {
      $('#set-mods-dir').value = btn.dataset.usePath;
    }
  });
  $('#clear-gh-token').addEventListener('click', () => { state.clearTokens.gh = true; $('#set-gh-token').value = ''; $('#status-gh-token').innerHTML = '<span class="text-amber">Will clear on save</span>'; });
  $('#clear-gl-token').addEventListener('click', () => { state.clearTokens.gl = true; $('#set-gl-token').value = ''; $('#status-gl-token').innerHTML = '<span class="text-amber">Will clear on save</span>'; });
  $('#clear-gt-token').addEventListener('click', () => { state.clearTokens.gt = true; $('#set-gt-token').value = ''; $('#status-gt-token').innerHTML = '<span class="text-amber">Will clear on save</span>'; });

  async function installShortcuts(createDesktop) {
    try {
      state.appInstall = await api('/api/app-install', {
        method: 'POST',
        body: JSON.stringify({ createDesktop }),
      });
      renderAppInstallStatus();
      toast(createDesktop ? 'Installed Switchyard to App Menu & Desktop!' : 'Installed Switchyard to App Menu!', 'success');
    } catch (err) {
      toast('Shortcut install failed: ' + err.message, 'error');
    }
  }
  $('#btn-install-shortcuts').addEventListener('click', () => installShortcuts(true));
  $('#btn-install-menu-only').addEventListener('click', () => installShortcuts(false));
  $('#btn-uninstall-shortcuts').addEventListener('click', async () => {
    try {
      state.appInstall = await api('/api/app-uninstall', { method: 'POST', body: '{}' });
      renderAppInstallStatus();
      toast('Removed Switchyard shortcuts.', 'info');
    } catch (err) {
      toast('Failed to remove shortcuts: ' + err.message, 'error');
    }
  });

  $('#btn-watch-scan').addEventListener('click', async () => {
    const btn = $('#btn-watch-scan');
    const orig = btn.textContent;
    btn.disabled = true;
    btn.textContent = 'Scanning...';
    try {
      const res = await api('/api/watch/scan', { method: 'POST', body: '{}' });
      state.watch = res.watch || state.watch;
      renderWatchPending();
      renderWatchStatus();
      if (res.found > 0) {
        toast(`Found ${res.found} viable mod zip(s) in watch folder — ready to install on the Mods tab.`, 'success');
      } else {
        toast('No viable Railroader 0.6+ mod zips found in watch folder.', 'info');
      }
    } catch (err) {
      toast('Watch folder scan failed: ' + err.message, 'error');
    } finally {
      btn.disabled = false;
      btn.textContent = orig;
    }
  });

  $('#btn-open-watch-dir').addEventListener('click', async () => {
    const target = (state.watch && (state.watch.resolvedDir || state.watch.watchDir)) || $('#set-watch-dir').value.trim();
    if (!target) {
      toast('Save a watch folder path first.', 'warn');
      return;
    }
    try {
      await api('/api/open-folder', { method: 'POST', body: JSON.stringify({ path: target }) });
    } catch (err) {
      toast(err.message, 'error');
    }
  });

  $('#settings-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    try {
      const payload = {
        modsDir: $('#set-mods-dir').value.trim(),
        watchDir: $('#set-watch-dir').value.trim(),
        watchAutoInstall: $('#set-watch-auto').checked,
        watchDeleteAfterInstall: $('#set-watch-delete').checked,
        watchAutoSuggestLinks: $('#set-watch-auto-suggest').checked,
        checkOnStartup: $('#set-check-startup').checked,
        maxBackupsPerMod: parseInt($('#set-max-backups').value, 10) || 5,
        githubToken: $('#set-gh-token').value.trim(),
        gitlabToken: $('#set-gl-token').value.trim(),
        giteaToken: $('#set-gt-token').value.trim(),
        clearGitHubToken: state.clearTokens.gh,
        clearGitLabToken: state.clearTokens.gl,
        clearGiteaToken: state.clearTokens.gt,
      };
      const data = await api('/api/settings', { method: 'PUT', body: JSON.stringify(payload) });
      state.settings = data.settings;
      state.mods = data.mods || state.mods;
      state.watch = data.watch || state.watch;
      state.clearTokens = { gh: false, gl: false, gt: false };
      $('#set-gh-token').value = '';
      $('#set-gl-token').value = '';
      $('#set-gt-token').value = '';
      renderAll();
      renderWatchPending();
      loadDetected();
      toast('Settings saved.', 'success');
    } catch (err) {
      toast('Failed to save settings: ' + err.message, 'error');
    }
  });

  // Quit button
  $('#btn-quit-app').addEventListener('click', async () => {
    if (!confirm('Stop the Switchyard local server?')) return;
    try { await api('/api/shutdown', { method: 'POST' }); } catch (_) {}
    document.body.innerHTML = '<div style="display:flex;align-items:center;justify-content:center;height:100vh;color:#9aa7ba;font-family:sans-serif;">Switchyard has stopped. You can close this tab.</div>';
  });

  bootstrap();
})();
