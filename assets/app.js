(() => {
  'use strict';

  const treeEl = document.getElementById('tree');
  const resultsEl = document.getElementById('results');
  const contentEl = document.getElementById('content');
  const bannerEl = document.getElementById('banner');
  const searchEl = document.getElementById('search');
  const rootsEl = document.getElementById('roots');
  const toolbarEl = document.getElementById('toolbar');
  const fileNameEl = document.getElementById('file-name');
  const editorEl = document.getElementById('editor');
  const editEl = document.getElementById('edit');
  const saveEl = document.getElementById('save');
  const cancelEl = document.getElementById('cancel');
  const deleteEl = document.getElementById('delete');
  const draftPanel = document.getElementById('draft-panel');
  const draftTitle = document.getElementById('draft-title');
  const draftDestination = document.getElementById('draft-destination');
  const draftMessage = document.getElementById('draft-message');
  const draftView = document.getElementById('draft-view');
  const draftFontSize = document.getElementById('draft-font-size');
  const draftFontSizeValue = document.getElementById('draft-font-size-value');
  const draftFontSizeKey = 'mdloft.draftFontSize';
  const draftStatus = document.getElementById('draft-status');
  const draftCopy = document.getElementById('draft-copy');
  const draftRetry = document.getElementById('draft-retry');
  const draftConflict = document.getElementById('draft-conflict');
  const draftLatest = document.getElementById('draft-latest');

  const state = {
    root: 'work', current: '', es: null, expanded: new Set(), treeRoot: null,
    source: '', modified: '', editing: false, busy: false,
    memoryType: '', text: true, skillFolders: new Map(), draft: null, draftView: false,
  };
  let navigationVersion = 0;
  let hashVersion = 0;
  let renderVersion = 0;
  let treeVersion = 0;
  let searchVersion = 0;
  let memoryVersion = 0;
  let diagramId = 0;

  marked.use({ gfm: true });
  mermaid.initialize({ startOnLoad: false, securityLevel: 'strict', theme: 'default' });

  function el(tag, cls, text) {
    const e = document.createElement(tag);
    if (cls) { e.className = cls; }
    if (text !== undefined) { e.textContent = text; }
    return e;
  }

  function route(root, path = '') {
    if (root === 'skills' || root === 'drafting' || root === 'prompts') {
      return '#!' + root + '/' + path.split('/').map(encodeURIComponent).join('/');
    }
    if (root === 'work' && (path === 'memory' || path.startsWith('memory/'))) {
      return '#/' + (path === 'memory' ? '%6Demory' : encodeURIComponent(path));
    }
    const encoded = path.split('/').map(encodeURIComponent).join('/');
    return '#/' + (root === 'memory' ? 'memory' + (path ? '/' : '') : '') + encoded;
  }

  function api(endpoint, path = '') {
    const params = new URLSearchParams({ root: state.root });
    if (path) { params.set('path', path); }
    return endpoint + '?' + params;
  }

  async function responseError(response) {
    return new Error((await response.text()).trim() || String(response.status));
  }

  async function fetchJSON(url) {
    const response = await fetch(url, { cache: 'no-store' });
    if (!response.ok) { throw await responseError(response); }
    return response.json();
  }

  function draftDirty(d = state.draft) {
    return Boolean(d && draftMessage.value !== d.savedVisible);
  }

  function dirty() {
    return Boolean(state.draft && (draftDirty() || state.draft.saving || state.draft.conflict)) || (state.editing && editorEl.value !== state.source);
  }

  function canLeave() {
    return !dirty() || window.confirm('Discard unsaved changes to "' + state.current + '"?');
  }

  function updateToolbar() {
    toolbarEl.hidden = !state.current || state.root === 'drafting';
    fileNameEl.textContent = state.current;
    editEl.hidden = state.editing || !state.text || (state.root !== 'skills' && !/\.md$/i.test(state.current));
    editEl.disabled = !state.modified || state.busy;
    saveEl.hidden = !state.editing;
    cancelEl.hidden = !state.editing;
    deleteEl.hidden = state.root === 'skills' || state.root === 'prompts' || !state.editing || (state.root === 'memory' && state.current === 'MEMORY.md');
    saveEl.disabled = state.busy;
    cancelEl.disabled = state.busy;
    deleteEl.disabled = state.busy;
    editorEl.disabled = state.busy;
    editorEl.hidden = !state.editing;
    contentEl.hidden = state.editing || (state.root === 'drafting' && Boolean(state.current) && !state.draftView);
  }

  function showBanner(message, reload = false) {
    bannerEl.textContent = message;
    if (reload) {
      const button = el('button', '', 'Reload');
      button.addEventListener('click', async () => {
        if (!canLeave()) { return; }
        state.editing = false;
        updateToolbar();
        await loadDocument();
      });
      bannerEl.append(' ', button);
    }
    bannerEl.hidden = false;
  }

  function hideBanner() {
    bannerEl.hidden = true;
  }

  function changedOnDisk() {
    showBanner('This file changed on disk. Reload to use the latest version.', true);
  }

  // Sidebar and root switch.
  async function loadRoots() {
    try {
      const roots = await fetchJSON('/roots');
      rootsEl.textContent = '';
      roots.filter((root) => root !== 'prompts').forEach((root) => {
        const a = el('a', '', root === 'work' ? 'Docs' : root.charAt(0).toUpperCase() + root.slice(1));
        a.href = route(root);
        a.dataset.root = root;
        rootsEl.appendChild(a);
      });
      const sessions = el('button', '', 'Sessions');
      sessions.type = 'button';
      sessions.setAttribute('aria-haspopup', 'dialog');
      sessions.setAttribute('aria-controls', 'session-finder');
      sessions.addEventListener('click', () => {
        sessionFinder.showModal();
        sessionQuery.focus();
      });
      rootsEl.appendChild(sessions);
      if (roots.includes('prompts')) {
        const prompts = el('a', '', 'Prompts');
        prompts.href = route('prompts');
        prompts.dataset.root = 'prompts';
        rootsEl.appendChild(prompts);
      }
      markActive();
    } catch (error) {
      showBanner('Could not load roots: ' + error.message);
    }
  }

  function renderTree(root) {
    state.treeRoot = root;
    treeEl.textContent = '';
    if (root && root.children) { treeEl.appendChild(renderChildren(root)); }
    markActive();
  }

  function renderChildren(node) {
    const ul = el('ul');
    for (const child of node.children || []) {
      const li = el('li');
      if (child.dir) {
        const open = state.expanded.has(child.path);
        li.className = 'folder' + (open ? ' open' : '');
        const button = el('button', 'dir', child.name);
        button.setAttribute('aria-expanded', String(open));
        button.addEventListener('click', async () => {
          if (state.expanded.has(child.path)) {
            state.expanded.delete(child.path);
          } else {
            state.expanded.add(child.path);
            if (state.root === 'skills') { await loadSkillFolder(child.path); }
          }
          renderTree(state.treeRoot);
        });
        li.appendChild(button);
        if (state.root === 'skills' && open && !child.path.includes('/')) {
          const remove = el('button', 'skill-delete danger', 'Delete skill');
          remove.setAttribute('aria-label', 'Delete skill ' + child.name);
          remove.addEventListener('click', () => deleteSkill(child.name));
          li.appendChild(remove);
        }
        if (open) { li.appendChild(renderChildren(state.skillFolders.get(child.path) || child)); }
      } else if (child.blocked) {
        li.appendChild(el('span', 'placeholder', child.name + ' (outside root or unavailable)'));
      } else {
        const a = el('a', 'file', child.name);
        a.href = route(state.root, child.path);
        a.dataset.path = child.path;
        li.appendChild(a);
      }
      ul.appendChild(li);
    }
    return ul;
  }

  function markActive() {
    for (const a of treeEl.querySelectorAll('a.file')) {
      a.classList.toggle('active', a.dataset.path === state.current);
    }
    for (const a of rootsEl.querySelectorAll('a')) {
      const active = a.dataset.root === state.root;
      a.classList.toggle('active', active);
      if (active) { a.setAttribute('aria-current', 'page'); } else { a.removeAttribute('aria-current'); }
    }
  }

  async function loadSkillFolder(path) {
    const navigation = navigationVersion;
    try {
      const folder = await fetchJSON(api('/tree', path));
      if (navigation === navigationVersion && state.root === 'skills') { state.skillFolders.set(path, folder); }
    } catch (error) {
      if (navigation === navigationVersion) { showBanner('Could not open folder: ' + error.message); }
    }
  }

  async function deleteSkill(name) {
    if (!canLeave() || !window.confirm('Delete the whole skill folder "' + name + '"? All its files will be backed up first.')) { return; }
    const navigation = navigationVersion;
    try {
      const response = await fetch('/skills?name=' + encodeURIComponent(name), {
        method: 'DELETE', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ confirm: name }),
      });
      if (!response.ok) { throw await responseError(response); }
      if (navigation !== navigationVersion) { return; }
      if (state.current.startsWith(name + '/')) {
        state.editing = false;
        location.hash = route('skills');
      }
      state.expanded.delete(name);
      await refreshTree();
    } catch (error) {
      if (navigation === navigationVersion) { showBanner('Could not delete skill: ' + error.message); }
    }
  }

  async function refreshTree() {
    if (state.root === 'drafting') { await refreshDraftList(); return; }
    const version = ++treeVersion;
    const navigation = navigationVersion;
    try {
      const tree = await fetchJSON(api('/tree'));
      const folders = state.root === 'skills' ? await Promise.all([...state.expanded].map(async (path) => {
        try { return await fetchJSON(api('/tree', path)); } catch { return null; }
      })) : [];
      if (version !== treeVersion || navigation !== navigationVersion) { return; }
      state.skillFolders = new Map(folders.filter(Boolean).map((folder) => [folder.path, folder]));
      renderTree(tree);
    } catch {
      // Keep the last tree while the server is unavailable.
    }
  }

  function expandAncestors(path) {
    const parts = path.split('/');
    let acc = '';
    for (let i = 0; i < parts.length - 1; i++) {
      acc = acc ? acc + '/' + parts[i] : parts[i];
      state.expanded.add(acc);
    }
  }

  // Markdown and Mermaid.
  function joinRel(base, rel) {
    return (base ? base.split('/') : []).concat(rel.split('/')).reduce((parts, part) => {
      if (!part || part === '.') { return parts; }
      return part === '..' ? parts.slice(0, -1) : [...parts, part];
    }, []).join('/');
  }

  function fixRelativeUrls(path) {
    const base = path.includes('/') ? path.slice(0, path.lastIndexOf('/')) : '';
    const isAbsolute = (url) => /^([a-z][a-z0-9+.-]*:|\/|#)/i.test(url);
    for (const img of contentEl.querySelectorAll('img')) {
      const src = img.getAttribute('src') || '';
      if (src && !isAbsolute(src)) { img.src = api('/raw', joinRel(base, src)); }
    }
    for (const a of contentEl.querySelectorAll('a')) {
      const href = a.getAttribute('href') || '';
      if (href && !isAbsolute(href)) {
        const target = joinRel(base, href.split('#')[0]);
        a.href = /\.md$/i.test(target) ? route(state.root, target) : api('/raw', target);
      }
    }
  }

  async function renderDiagrams(version) {
    for (const code of contentEl.querySelectorAll('pre > code.language-mermaid')) {
      if (version !== renderVersion) { return; }
      const pre = code.parentElement;
      const container = el('div', 'mermaid-diagram');
      pre.replaceWith(container);
      try {
        const { svg } = await mermaid.render('mdloft-diagram-' + (++diagramId), code.textContent, container);
        if (version !== renderVersion || !container.isConnected) { return; }
        container.innerHTML = svg;
      } catch {
        if (version !== renderVersion || !container.isConnected) { return; }
        container.replaceWith(pre);
        pre.before(el('p', 'placeholder', 'Could not render this Mermaid diagram. Source shown below.'));
      }
    }
  }

  /** Render markdown into the content pane. The work tab and the draft view share this. */
  function renderMarkdown(source, path) {
    // YAML front matter (memories, skills) shows as a small key/value table, not as markdown.
    const front = /^---\r?\n([\s\S]*?)\r?\n---\r?\n?/.exec(source);
    contentEl.innerHTML = marked.parse(front ? source.slice(front[0].length) : source);
    if (front) {
      const table = el('table', 'front-matter');
      for (const line of front[1].split(/\r?\n/)) {
        const match = /^([\w-]+):\s*(.*)$/.exec(line);
        if (!match) { continue; }
        const row = el('tr');
        row.append(el('th', '', match[1]), el('td', '', match[2]));
        table.appendChild(row);
      }
      if (table.rows.length) { contentEl.prepend(table); }
    }
    if (path) { fixRelativeUrls(path); }
  }

  async function loadDocument() {
    if (!state.current || state.editing || state.root === 'drafting') { return; }
    const version = ++renderVersion;
    const navigation = navigationVersion;
    const path = state.current;
    try {
      const response = await fetch(api('/raw', path), { cache: 'no-store' });
      if (!response.ok) { throw await responseError(response); }
      const text = response.headers.get('X-Text-File') !== 'false';
      const source = text ? await response.text() : '';
      if (!text) { await response.body.cancel(); }
      if (version !== renderVersion || navigation !== navigationVersion || state.editing) { return; }
      state.source = source;
      state.text = text;
      state.modified = response.headers.get('X-Mod-Time') || '';
      contentEl.textContent = '';
      if (!text) {
        contentEl.appendChild(el('p', 'placeholder', 'Binary file. Download to open it.'));
        const download = el('a', '', 'Download file');
        download.href = api('/raw', path) + '&download=1';
        download.setAttribute('download', path.split('/').pop());
        contentEl.appendChild(download);
      } else if (state.root === 'skills' && !/\.md$/i.test(path)) {
        const pre = el('pre');
        pre.appendChild(el('code', '', source));
        contentEl.appendChild(pre);
      } else {
        renderMarkdown(source, path);
      }
      hideBanner();
      updateToolbar();
      await renderDiagrams(version);
    } catch (error) {
      if (version !== renderVersion || navigation !== navigationVersion || state.editing) { return; }
      state.modified = '';
      updateToolbar();
      contentEl.textContent = '';
      contentEl.appendChild(el('p', 'placeholder', 'Could not load ' + path + ': ' + error.message));
    }
  }

  // Memory landing page.
  async function refreshMemories() {
    if (state.root !== 'memory' || state.current) { return; }
    const version = ++memoryVersion;
    const navigation = navigationVersion;
    try {
      const data = await fetchJSON('/memories');
      if (version !== memoryVersion || navigation !== navigationVersion) { return; }
      contentEl.textContent = '';
      contentEl.appendChild(el('h1', '', 'Memories'));
      const unlinked = data.unlinked || [];
      const missing = data.missing || [];
      if (unlinked.length || missing.length) {
        const warning = el('section', 'drift-warning');
        warning.appendChild(el('h2', '', 'Index drift'));
        [[unlinked, 'Files not linked from MEMORY.md'], [missing, 'Links to missing files']].forEach(([paths, title]) => {
          if (!paths.length) { return; }
          warning.appendChild(el('p', '', title + ':'));
          const ul = el('ul');
          paths.forEach((path) => {
            const li = el('li');
            if (paths === unlinked) {
              const a = el('a', '', path);
              a.href = route('memory', path);
              li.appendChild(a);
            } else {
              li.textContent = path;
            }
            ul.appendChild(li);
          });
          warning.appendChild(ul);
        });
        contentEl.appendChild(warning);
      }
      const files = data.files || [];
      const label = el('label', 'memory-filter', 'Type ');
      const select = el('select');
      select.setAttribute('aria-label', 'Filter memories by type');
      const types = [...new Set(files.map((file) => file.type).filter(Boolean))].sort();
      const all = el('option', '', 'All types');
      all.value = '';
      select.appendChild(all);
      types.forEach((type) => {
        const option = el('option', '', type);
        option.value = type;
        select.appendChild(option);
      });
      if (!types.includes(state.memoryType)) { state.memoryType = ''; }
      select.value = state.memoryType;
      label.appendChild(select);
      contentEl.appendChild(label);
      const table = el('table', 'memories');
      const head = el('thead');
      const heading = el('tr');
      ['Name', 'Type', 'Description', 'Modified'].forEach((text) => heading.appendChild(el('th', '', text)));
      head.appendChild(heading);
      table.appendChild(head);
      const body = el('tbody');
      const drawRows = () => {
        body.textContent = '';
        files.filter((file) => !state.memoryType || file.type === state.memoryType).forEach((file) => {
          const row = el('tr');
          const name = el('td');
          const a = el('a', '', file.name || file.path);
          a.href = route('memory', file.path);
          name.appendChild(a);
          row.appendChild(name);
          row.appendChild(el('td', '', file.type || ''));
          row.appendChild(el('td', '', file.description || ''));
          const date = new Date(file.modified);
          row.appendChild(el('td', '', Number.isNaN(date.getTime()) ? '' : date.toLocaleString()));
          body.appendChild(row);
        });
        if (!body.children.length) {
          const row = el('tr');
          const cell = el('td', 'placeholder', 'No memories');
          cell.colSpan = 4;
          row.appendChild(cell);
          body.appendChild(row);
        }
      };
      select.addEventListener('change', () => { state.memoryType = select.value; drawRows(); });
      drawRows();
      table.appendChild(body);
      contentEl.appendChild(table);
      hideBanner();
    } catch (error) {
      if (version !== memoryVersion || navigation !== navigationVersion) { return; }
      showBanner('Could not load memories: ' + error.message);
    }
  }

  /** Apply the selected text size to both draft text areas. */
  function updateDraftFontSize() {
    draftPanel.style.setProperty('--draft-font-size', draftFontSize.value + 'px');
    draftFontSizeValue.textContent = draftFontSize.value + 'px';
  }

  /** Restore the text size saved by this browser. */
  function restoreDraftFontSize() {
    try {
      const saved = localStorage.getItem(draftFontSizeKey);
      if (saved !== null) { draftFontSize.value = saved; }
    } catch (error) {
      showBanner('Could not restore text size: ' + error.message);
    }
    updateDraftFontSize();
  }

  draftFontSize.addEventListener('input', () => {
    updateDraftFontSize();
    try {
      localStorage.setItem(draftFontSizeKey, draftFontSize.value);
    } catch (error) {
      showBanner('Could not save text size: ' + error.message);
    }
  });

  // Draft reads and autosaves share one revision token and one in-flight write.
  async function refreshDraftList() {
    const version = ++treeVersion;
    const navigation = navigationVersion;
    try {
      const drafts = await fetchJSON('/drafts');
      if (version !== treeVersion || navigation !== navigationVersion || state.root !== 'drafting') { return; }
      renderTree({ children: drafts.map((draft) => ({ name: draft.title, path: draft.id })) });
    } catch (error) {
      if (navigation === navigationVersion) { showBanner('Could not list drafts: ' + error.message); }
    }
  }

  function draftActive(d) {
    return state.draft === d && state.root === 'drafting';
  }

  function updateDraftStatus() {
    const d = state.draft;
    if (!d) { return; }
    draftStatus.textContent = d.conflict ? 'Conflict. Autosave paused.' : d.saving ? 'Saving...' : d.error ? 'Save failed: ' + d.error : draftDirty(d) ? 'Waiting to save...' : 'Saved';
    draftRetry.hidden = !d.error;
    draftConflict.hidden = !d.conflict;
    if (d.conflict) { draftLatest.value = d.conflict.message; }
    document.getElementById('draft-use-local').disabled = Boolean(d.conflict && !d.conflict.hash);
    document.getElementById('draft-use-saved').disabled = Boolean(d.conflict && !d.conflict.hash);
  }

  function draftError(message) {
    if (!state.draft) { showBanner(message); return; }
    state.draft.error = message;
    updateDraftStatus();
  }

  function adoptDraft(d, data) {
    d.hash = data.hash;
    draftMessage.value = data.message;
    d.savedVisible = draftMessage.value;
    d.conflict = null;
    d.error = '';
    draftTitle.textContent = data.title;
    draftDestination.textContent = data.destination;
    document.title = data.title + ' · mdloft';
    updateDraftStatus();
    updateDraftView();
  }

  /** Show the draft as rendered markdown (view) or as the editable text (edit). */
  function updateDraftView() {
    draftPanel.classList.toggle('viewing', state.draftView);
    draftMessage.hidden = state.draftView;
    draftView.textContent = state.draftView ? 'Edit' : 'View';
    updateToolbar();
    if (state.draftView) {
      renderMarkdown(draftMessage.value);
      renderDiagrams(++renderVersion);
    }
  }

  async function loadDraft() {
    const navigation = navigationVersion;
    try {
      const data = await fetchJSON('/drafts/' + encodeURIComponent(state.current));
      if (navigation !== navigationVersion) { return; }
      const d = { id: data.id, hash: data.hash, savedVisible: '', saving: null, timer: null, conflict: null, error: '', readVersion: 0 };
      state.draft = d;
      draftPanel.hidden = false;
      draftCopy.textContent = 'Copy';
      adoptDraft(d, data);
    } catch (error) {
      if (navigation === navigationVersion) { showBanner('Could not load draft: ' + error.message); }
    }
  }

  async function refreshDraft() {
    const d = state.draft;
    if (!d || d.saving) { return; }
    const version = ++d.readVersion;
    const hash = d.hash;
    try {
      const response = await fetch('/drafts/' + d.id, { cache: 'no-store', headers: { 'If-None-Match': '"' + hash + '"' } });
      if (!response.ok && response.status !== 304) { throw await responseError(response); }
      if (response.status === 304) { return; }
      const data = await response.json();
      if (!draftActive(d) || version !== d.readVersion || d.saving || hash !== d.hash) { return; }
      if (draftDirty(d) || d.conflict) {
        clearTimeout(d.timer);
        d.conflict = data;
        updateDraftStatus();
      } else {
        adoptDraft(d, data);
      }
    } catch (error) {
      if (draftActive(d) && version === d.readVersion) { draftError(error.message); }
    }
  }

  async function readConflict(d) {
    clearTimeout(d.timer);
    d.conflict = { message: 'Could not load the saved version yet. Use Retry save to read it.', hash: '' };
    updateDraftStatus();
    try {
      const data = await fetchJSON('/drafts/' + d.id);
      if (!draftActive(d)) { return; }
      d.conflict = data;
      d.error = '';
    } catch (error) {
      if (draftActive(d)) { d.error = error.message; }
    }
    if (draftActive(d)) { updateDraftStatus(); }
  }

  async function saveDraftLoop(d) {
    try {
      while (draftActive(d) && draftDirty(d) && !d.conflict) {
        const message = draftMessage.value;
        const response = await fetch('/drafts/' + d.id, {
          method: 'PUT', headers: { 'Content-Type': 'application/json', 'If-Match': '"' + d.hash + '"' },
          body: JSON.stringify({ message }),
        });
        if (response.status === 409) { await readConflict(d); return false; }
        if (!response.ok) { throw await responseError(response); }
        const result = await response.json();
        if (!draftActive(d)) { return false; }
        d.hash = result.hash;
        d.savedVisible = message;
        d.error = '';
      }
      return !d.conflict;
    } catch (error) {
      if (draftActive(d)) { d.error = error.message; }
      return false;
    }
  }

  async function flushDraft(d = state.draft) {
    if (!d || !draftActive(d)) { return true; }
    clearTimeout(d.timer);
    if (d.saving) { return d.saving; }
    if (d.conflict) { updateDraftStatus(); return false; }
    if (!draftDirty(d)) { return true; }
    d.error = '';
    d.saving = saveDraftLoop(d);
    updateDraftStatus();
    try {
      return await d.saving;
    } finally {
      d.saving = null;
      if (draftActive(d)) {
        updateDraftStatus();
        refreshDraftList();
        if (!d.error && !d.conflict) { refreshDraft(); }
      }
    }
  }

  draftMessage.addEventListener('input', () => {
    const d = state.draft;
    if (!d) { return; }
    clearTimeout(d.timer);
    draftCopy.textContent = 'Copy';
    if (!d.conflict) {
      d.error = '';
      d.timer = setTimeout(() => flushDraft(d), 400);
    }
    updateDraftStatus();
  });

  draftRetry.addEventListener('click', async () => {
    const d = state.draft;
    if (!d) { return; }
    if (d.conflict) { await readConflict(d); } else { await flushDraft(d); }
  });

  document.getElementById('draft-use-saved').addEventListener('click', () => {
    const d = state.draft;
    if (!d || !d.conflict || !d.conflict.hash || !window.confirm('Replace your local message with the saved version?')) { return; }
    adoptDraft(d, d.conflict);
    refreshDraft();
  });

  document.getElementById('draft-use-local').addEventListener('click', async () => {
    const d = state.draft;
    if (!d || !d.conflict || !d.conflict.hash || !window.confirm('Replace the saved message with your visible text? Check that you kept all edits you need.')) { return; }
    d.hash = d.conflict.hash;
    draftTitle.textContent = d.conflict.title;
    draftDestination.textContent = d.conflict.destination;
    document.title = d.conflict.title + ' · mdloft';
    d.savedVisible = d.conflict.message.replace(/\r\n?/g, '\n');
    d.conflict = null;
    await flushDraft(d);
    updateDraftStatus();
  });

  draftView.addEventListener('click', () => {
    state.draftView = !state.draftView;
    updateDraftView();
  });

  draftCopy.addEventListener('click', async () => {
    const d = state.draft;
    const message = draftMessage.value;
    draftCopy.textContent = 'Copy';
    try {
      await navigator.clipboard.writeText(message);
      if (draftActive(d) && draftMessage.value === message) { draftCopy.textContent = 'Copied'; }
    } catch (error) {
      if (draftActive(d)) { showBanner('Copy failed: ' + error.message); }
    }
  });

  // Explicit editing and writes.
  editEl.addEventListener('click', () => {
    if (!state.modified || state.busy) { return; }
    ++renderVersion;
    state.editing = true;
    editorEl.value = state.source;
    updateToolbar();
    editorEl.focus();
  });

  cancelEl.addEventListener('click', async () => {
    state.editing = false;
    updateToolbar();
    await loadDocument();
  });

  async function save() {
    if (!state.editing || state.busy) { return; }
    const navigation = navigationVersion;
    const content = editorEl.value;
    state.busy = true;
    updateToolbar();
    try {
      const response = await fetch(api('/raw', state.current), {
        method: 'PUT', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ content, modified: state.modified }),
      });
      if (response.status === 409) {
        if (navigation === navigationVersion) { changedOnDisk(); }
        return;
      }
      if (!response.ok) { throw await responseError(response); }
      const result = await response.json();
      if (navigation !== navigationVersion) { return; }
      state.source = content;
      state.modified = result.modified;
      state.editing = false;
      hideBanner();
      await loadDocument();
    } catch (error) {
      if (navigation === navigationVersion) { showBanner('Could not save: ' + error.message); }
    } finally {
      if (navigation === navigationVersion) { state.busy = false; updateToolbar(); }
    }
  }
  saveEl.addEventListener('click', save);

  deleteEl.addEventListener('click', async () => {
    if (state.root === 'skills' || state.root === 'prompts' || !state.editing || state.busy || (state.root === 'memory' && state.current === 'MEMORY.md')) { return; }
    if (!window.confirm('Delete "' + state.current + '"? A backup will be kept.')) { return; }
    const navigation = navigationVersion;
    state.busy = true;
    updateToolbar();
    try {
      const response = await fetch(api('/raw', state.current), { method: 'DELETE' });
      if (!response.ok) { throw await responseError(response); }
      if (navigation !== navigationVersion) { return; }
      state.editing = false;
      location.hash = route(state.root);
    } catch (error) {
      if (navigation === navigationVersion) { showBanner('Could not delete: ' + error.message); }
    } finally {
      if (navigation === navigationVersion) { state.busy = false; updateToolbar(); }
    }
  });

  window.addEventListener('keydown', (event) => {
    if (state.editing && (event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 's') {
      event.preventDefault();
      save();
    }
  });
  window.addEventListener('beforeunload', (event) => {
    if (dirty()) { event.preventDefault(); event.returnValue = ''; }
  });

  // Live updates never replace an editor.
  async function refreshCurrent() {
    if (state.root === 'drafting') { await refreshDraft(); return; }
    if (!state.current) { await refreshMemories(); return; }
    if (!state.editing) { await loadDocument(); return; }
    const navigation = navigationVersion;
    try {
      const response = await fetch(api('/raw', state.current), { cache: 'no-store' });
      if (navigation !== navigationVersion || !state.editing) { return; }
      if (response.status === 404) { showBanner('This file was deleted or renamed on disk.', true); return; }
      if (response.ok && response.headers.get('X-Mod-Time') !== state.modified) { changedOnDisk(); }
    } catch {
      // Keep the editor while the server is unavailable.
    }
  }

  function connectEvents() {
    if (state.es) { state.es.close(); state.es = null; }
    if (document.hidden || (state.root === 'prompts' && !state.current)) { return; }
    const navigation = navigationVersion;
    const es = new EventSource(api('/events', state.current));
    es.addEventListener('changed', () => {
      if (navigation !== navigationVersion) { return; }
      if (state.root === 'drafting') { refreshDraft(); }
      else if (state.editing) { changedOnDisk(); } else { loadDocument(); }
    });
    es.addEventListener('deleted', () => {
      if (navigation === navigationVersion) {
        if (state.root === 'drafting') { draftError('This draft was deleted on disk. Local text is kept.'); }
        else { showBanner('This file was deleted or renamed on disk.', true); }
      }
    });
    es.addEventListener('tree', () => {
      if (navigation !== navigationVersion) { return; }
      refreshTree();
      refreshMemories();
      if (state.root === 'drafting') { refreshDraft(); }
      if (searchEl.value.trim()) { runSearch(); }
    });
    state.es = es;
  }

  document.addEventListener('visibilitychange', () => {
    if (document.hidden) {
      if (state.es) { state.es.close(); state.es = null; }
    } else {
      connectEvents();
      refreshTree();
      refreshCurrent();
    }
  });

  window.addEventListener('focus', () => {
    refreshTree();
    refreshCurrent();
  });

  // Search stays within the selected root.
  const sessionFinder = document.getElementById('session-finder');
  const sessionForm = document.getElementById('session-search-form');
  const sessionQuery = document.getElementById('session-query');
  const sessionStatus = document.getElementById('session-search-status');
  const sessionResults = document.getElementById('session-results');
  let sessionRequest = null;

  /** Copy a resume command and show clipboard feedback beside its session. */
  async function copySessionCommand(button, command) {
    try {
      await navigator.clipboard.writeText(command);
      button.textContent = 'Copied';
    } catch (error) {
      button.textContent = 'Copy failed';
      sessionStatus.textContent = 'Copy failed: ' + error.message;
      sessionStatus.hidden = false;
    }
  }

  /** Render one matching session without treating transcript text as HTML. */
  function renderSessionResult(session) {
    const row = el('li', 'session-result');
    row.appendChild(el('code', '', session.id));
    const date = session.timestamp ? new Date(session.timestamp).toLocaleString() : 'Date unavailable';
    row.appendChild(el('div', 'path', date));
    if (session.cwd) { row.appendChild(el('div', 'path', session.cwd)); }
    row.appendChild(el('p', 'snippet', session.snippet));
    const copy = el('button', '', 'Copy resume command');
    copy.type = 'button';
    copy.addEventListener('click', async () => { await copySessionCommand(copy, session.command); });
    row.appendChild(copy);
    return row;
  }

  /** Search only on submit and keep the newest submitted query on screen. */
  async function findSessions(event) {
    event.preventDefault();
    if (sessionRequest) { sessionRequest.abort(); }
    const controller = new AbortController();
    sessionRequest = controller;
    sessionResults.textContent = '';
    const query = sessionQuery.value.trim();
    sessionStatus.hidden = !query;
    if (!query) { return; }
    sessionStatus.textContent = 'Searching...';
    try {
      const response = await fetch('/sessions/search?q=' + encodeURIComponent(query), {
        cache: 'no-store', signal: controller.signal,
      });
      if (!response.ok) { throw await responseError(response); }
      const result = await response.json();
      if (sessionRequest !== controller) { return; }
      result.sessions.forEach((session) => { sessionResults.appendChild(renderSessionResult(session)); });
      sessionStatus.textContent = result.sessions.length ? result.sessions.length + ' session(s)' : 'No matches';
      if (result.truncated) { sessionStatus.textContent += '. More matches exist. Narrow your search.'; }
    } catch (error) {
      if (sessionRequest === controller && !controller.signal.aborted) {
        sessionStatus.textContent = 'Search failed: ' + error.message;
      }
    }
  }

  document.getElementById('session-close').addEventListener('click', () => { sessionFinder.close(); });
  sessionForm.addEventListener('submit', findSessions);

  let searchTimer = null;
  searchEl.addEventListener('input', () => {
    ++searchVersion;
    clearTimeout(searchTimer);
    searchTimer = setTimeout(runSearch, 200);
  });

  function clearSearch() {
    ++searchVersion;
    clearTimeout(searchTimer);
    searchEl.value = '';
    resultsEl.hidden = true;
    treeEl.hidden = false;
  }

  async function runSearch() {
    const q = searchEl.value.trim();
    if (!q) { clearSearch(); return; }
    const version = ++searchVersion;
    const navigation = navigationVersion;
    let results = [];
    try {
      results = await fetchJSON(api('/search') + '&q=' + encodeURIComponent(q));
    } catch {
      results = [];
    }
    if (version !== searchVersion || navigation !== navigationVersion) { return; }
    resultsEl.textContent = '';
    if (!results.length) { resultsEl.appendChild(el('p', 'placeholder', 'No matches')); }
    const ul = el('ul');
    for (const result of results) {
      const li = el('li', 'result');
      if (result.dir) {
        const button = el('button', 'dir', result.name);
        button.addEventListener('click', () => {
          expandAncestors(result.path + '/x');
          state.expanded.add(result.path);
          clearSearch();
          refreshTree();
        });
        li.appendChild(button);
      } else {
        const a = el('a', 'file', result.name);
        a.href = route(state.root, result.path);
        li.appendChild(a);
      }
      li.appendChild(el('div', 'path', result.path));
      if (result.match === 'content') {
        li.appendChild(el('div', 'snippet', result.snippet + '  (line ' + result.line + ')'));
      }
      ul.appendChild(li);
    }
    resultsEl.appendChild(ul);
    treeEl.hidden = true;
    resultsEl.hidden = false;
  }

  // Draft navigation flushes saves. Other files reopen read-only.
  async function onHash(initial = false) {
    const version = ++hashVersion;
    const hashPath = location.hash.replace(/^#\/?/, '');
    const section = /^#!(skills|drafting|prompts)\//.exec(location.hash);
    const root = section ? section[1] : hashPath === 'memory' || hashPath.startsWith('memory/') ? 'memory' : 'work';
    const encodedPath = section ? location.hash.slice(section[0].length) : root === 'memory' ? hashPath.slice('memory'.length).replace(/^\//, '') : hashPath;
    let path;
    try { path = decodeURIComponent(encodedPath); } catch { return; }
    if (!initial && root === state.root && path === state.current) { return; }
    const leave = initial || (state.draft ? await flushDraft() : canLeave());
    if (version !== hashVersion) { return; }
    if (!leave) {
      history.replaceState(null, '', route(state.root, state.current));
      return;
    }
    ++navigationVersion;
    ++renderVersion;
    const rootChanged = root !== state.root;
    state.root = root;
    state.current = path;
    state.editing = false;
    state.busy = false;
    state.source = '';
    state.modified = '';
    state.text = true;
    if (state.draft) { clearTimeout(state.draft.timer); }
    state.draft = null;
    draftPanel.hidden = true;
    editorEl.value = '';
    searchEl.hidden = root === 'skills' || root === 'drafting' || root === 'prompts';
    if (rootChanged) {
      state.expanded = new Set();
      state.treeRoot = null;
      state.skillFolders = new Map();
      treeEl.textContent = '';
      clearSearch();
    }
    expandAncestors(path);
    if (state.treeRoot) { renderTree(state.treeRoot); }
    hideBanner();
    updateToolbar();
    contentEl.textContent = '';
    contentEl.appendChild(el('p', 'placeholder', path ? 'Loading...' : root === 'memory' ? 'Loading memories...' : 'Select a file'));
    const sectionTitle = { work: 'Docs', memory: 'Memories', skills: 'Skills', drafting: 'Drafts', prompts: 'Prompts' }[root];
    document.title = (path ? path.split('/').pop() : sectionTitle) + ' · mdloft';
    markActive();
    refreshTree();
    if (root === 'drafting') {
      if (path) { loadDraft(); } else { contentEl.textContent = ''; contentEl.appendChild(el('h1', '', 'Drafts')); }
    } else if (path) { loadDocument(); } else { refreshMemories(); }
    if (searchEl.value.trim()) { runSearch(); }
    connectEvents();
  }

  window.addEventListener('hashchange', () => onHash());
  loadRoots();
  onHash(true);
  restoreDraftFontSize();
})();
