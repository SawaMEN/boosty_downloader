'use strict';

let activeSettings = 'overview';
const settingsChecks = new Map();
const settingsPolicySections = new Set(['automation', 'storage', 'updates', 'performance', 'video', 'access']);

function isSettingsSection(section) {
  return state.page === 'settings' && activeSettings === section;
}

function renderSettingsOverview() {
  $('settingsBoostySummary').textContent = state.boostyError ? 'Ошибка проверки подключения' :
    state.boosty ? 'Подключён' : state.boostyRevision === undefined ? 'Проверяем подключение…' : 'Можно подключить';
  $('settingsStorageSummary').textContent = $('sidebarStorageValue').textContent;
  $('settingsStorageDetail').textContent = [$('sidebarStorageValue').textContent, $('sidebarStorageNote').textContent].filter(Boolean).join(' · ');
  const syncHours = currentPolicy?.syncIntervalHours;
  $('settingsSyncSummary').textContent = syncHours === 0 ? 'Планировщик выключен' :
    syncHours ? `Проверка каждые ${syncHours} ч` : $('optionSync').checked ? 'Автосинхронизация новых копий' : 'Параметры архивации';
  if (currentPolicy?.updates) {
    const channel = currentPolicy.updates.channel === 'stable' ? 'Стабильный' : 'Dev';
    $('settingsUpdateSummary').textContent = `${channel} · ${currentPolicy.updates.autoApply ? 'автоустановка' : 'установка вручную'}`;
  }
}

function settingsButtons() {
  return [...document.querySelectorAll('.settings-nav [data-settings]')];
}

function filterSettings() {
  const words = $('settingsSearch').value.trim().toLocaleLowerCase('ru-RU').split(/\s+/).filter(Boolean);
  const admin = Boolean(state.user?.admin);
  for (const button of settingsButtons()) {
    const panel = $(button.getAttribute('aria-controls'));
    const labels = [...panel.querySelectorAll('label, h3, h4')].filter(node =>
      admin || !node.closest('#adminAutomationControls, #adminStorageControls, #adminAccessControls'));
    const content = [button.textContent, ...labels.map(node => node.textContent)].join(' ').toLocaleLowerCase('ru-RU');
    button.hidden = (button.hasAttribute('data-admin-only') && !admin) || !words.every(word => content.includes(word));
  }
  for (const group of document.querySelectorAll('.settings-group')) group.hidden = !group.querySelector('button:not([hidden])');
  $('settingsSearchEmpty').hidden = settingsButtons().some(button => !button.hidden);
}

function renderSettingsVisibility() {
  const admin = Boolean(state.user?.admin);
  const loaded = admin && Boolean(currentPolicy);
  const buttons = settingsButtons();
  for (const button of buttons) {
    if (button.dataset.settings === activeSettings) button.setAttribute('aria-current', 'true');
    else button.removeAttribute('aria-current');
    const panel = $(button.getAttribute('aria-controls'));
    panel.hidden = button.dataset.settings !== activeSettings || button.hasAttribute('data-admin-only') && !loaded;
  }
  for (const tile of document.querySelectorAll('.settings-overview [data-admin-only]')) tile.hidden = !admin;
  $('adminAutomationControls').hidden = !loaded;
  $('adminStorageControls').hidden = !loaded;
  $('adminAccessControls').hidden = !loaded;
  $('adminPolicyFeedback').hidden = !admin || loaded || !(
    settingsPolicySections.has(activeSettings) || activeSettings === 'users'
  );
  $('settingsCurrentTitle').textContent = buttons.find(button => button.dataset.settings === activeSettings)?.textContent.trim() || 'Обзор';
  filterSettings();
  renderSettingsOverview();
  renderPolicySave();
}

function refreshSettingsSection() {
  if (!isSettingsSection(activeSettings)) return;
  const section = activeSettings;
  if (section === 'events') return refreshJobEvents(true);
  if (section === 'authors') {
    loadAuthors();
    return refreshImports();
  }
  if (section === 'boosty') return refreshBoosty();
  if (section === 'storage') refreshOwnStorage();
  if (!currentPolicy || !state.user?.admin) return;
  const tasks = {
    storage: [loadAdminStorage, loadAdminSQLite, loadAdminTrash],
    video: [() => loadVideoReport(false)],
    users: [loadUserStorageAdmin],
    updates: [loadAdminUpdates]
  }[section];
  if (!tasks || Date.now() - (settingsChecks.get(section) || 0) < 20000) return;
  settingsChecks.set(section, Date.now());
  for (const task of tasks) task();
}

function toggleSettingsIndex(open) {
  toggleSidebar(open, $('settingsIndexToggle'));
}

function showSettings(section, {focus = false, refresh = true} = {}) {
  const button = settingsButtons().find(node => node.dataset.settings === section);
  if (!button || (button.hasAttribute('data-admin-only') && !state.user?.admin)) section = 'overview';
  if (activeSettings !== section && (activeSettings === 'profile' || section === 'profile')) resetProfileForm();
  activeSettings = section;
  renderSettingsVisibility();
  if (refresh) refreshSettingsSection();
  if (focus) {
    toggleSettingsIndex(false);
    const heading = $('adminSettingsLayout').querySelector('[data-settings-panel]:not([hidden]) h3') || $('adminPolicyStatus');
    heading.tabIndex = -1;
    heading.focus({preventScroll:true});
    heading.scrollIntoView({block:'nearest'});
  }
}

function openSettings(section) {
  const alreadyOpen = state.page === 'settings';
  if (!alreadyOpen && !nav('settings', {focus:false, settingsSection:section})) return;
  showSettings(section, {focus:true, refresh:alreadyOpen && activeSettings !== section});
}

function settingsEvents() {
  $('settingsBack').onclick = closeSettings;
  $('settingsBackMobile').onclick = closeSettings;
  $('settingsIndexToggle').onclick = () => {
    const open = $('settingsIndexToggle').getAttribute('aria-expanded') !== 'true';
    toggleSettingsIndex(open);
    if (open) $('settingsSearch').focus();
  };
  $('settingsSearch').oninput = filterSettings;
  $('settingsSearch').onkeydown = event => {
    if (event.key === 'Enter') settingsButtons().find(button => !button.hidden)?.click();
    if (event.key === 'Escape') {
      $('settingsSearch').value = '';
      filterSettings();
    }
  };
  for (const button of settingsButtons()) button.onclick = () => showSettings(button.dataset.settings, {focus:true});
  for (const button of document.querySelectorAll('[data-settings-jump]')) {
    button.onclick = () => openSettings(button.dataset.settingsJump);
  }
  const presets = {quiet:[1, 1], balanced:[2, 3], fast:[4, 3]};
  for (const button of document.querySelectorAll('[data-download-preset]')) {
    const [archives, segments] = presets[button.dataset.downloadPreset];
    button.onclick = () => {
      $('adminArchiveWorkers').value = String(archives);
      $('adminSegmentWorkers').value = String(segments);
      renderPolicySave();
    };
  }
  $('adminSettingsLayout').addEventListener('change', renderPolicySave);
  $('adminSettingsLayout').addEventListener('input', renderPolicySave);
  $('optionSync').addEventListener('change', renderSettingsOverview);
}
