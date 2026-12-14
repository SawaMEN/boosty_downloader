'use strict';
// Administrator policy is authoritative. These controls never grant privileges
// by themselves; all changes are validated by server handlers.
const capabilityLabels = {
  connectBoosty: ['Подключение Boosty','Личный аккаунт и отключение'],
  browsePosts: ['Просмотр публикаций','Лента, текст и комментарии'],
  streamMedia: ['Видео и скачивание на ПК','Потоковое воспроизведение'],
  createArchives: ['Создание архивов','Сохранение и обновление постов'],
  saveComments: ['Архивирование комментариев','Включая ответы'],
  saveFiles: ['Архивирование файлов','Документы и вложения'],
  saveVideos: ['Архивирование видео','Видео в медиатеке'],
  saveAudio: ['Архивирование аудио','Аудиозаписи'],
  importAuthors: ['Массовый импорт авторов','Выбор из подписок Boosty'],
  autoArchive: ['Автоматическая архивация','Новые посты и обновления по расписанию'],
  shareDirect: ['Поделиться с участником','Выдать персональный доступ'],
  sharePublic: ['Публичный внутри сервиса архив','Открыть всем зарегистрированным'],
  browseShared: ['Общие архивы','Поиск, просмотр и скачивание'],
  deleteArchives: ['Удаление архивов','Удаление поста или всех копий автора']
};
let currentPolicy=null;
let policyLoading = false;
let adminUserRows=[];
let editedOverrides={};
let policyDraftDefaults = {};
let policyBaseline;
let policySaving = false;
let policySaveMessage = '';

function permissionValue(k){return state.user?.admin || Boolean(state.user?.permissions?.[k])}
function updatePermissionUI(){
  if(!state.user)return;
  const can=permissionValue;
  for(const [page,key] of [['browse','browsePosts'],['shared','browseShared']]){
    const navButton=document.querySelector(`[data-page="${page}"]`);
    if(navButton)navButton.hidden=!can(key);
  }
  $('feedSources').hidden = $('downloadAddPost').hidden = !can('browsePosts');
  const pick=can('importAuthors');
  $('pickSubscriptions').hidden=!pick;
  $('pickSubscriptionsFromBoosty').hidden=!pick;
  $('startArchive').hidden=!can('createArchives');
  $('connectBoostyValue').disabled=!can('connectBoosty')||boostyConnectionBusy;
  $('deleteAuthorArchives').hidden=!can('deleteArchives')||!$('archiveAuthorFilter').value;
  $('deleteAllArchives').hidden=!can('deleteArchives');
  $('syncLibrary').hidden=$('syncAllAuthors').hidden=!can('createArchives');
  $('enableAllSync').hidden=!can('autoArchive');
  const keys={Comments:'saveComments',Files:'saveFiles',Video:'saveVideos',Audio:'saveAudio',Sync:'autoArchive'};
  for(const [suffix,key] of Object.entries(keys)){
    for(const prefix of ['option','archive']){
      const checkbox=$(prefix+suffix);
      checkbox.disabled=!can(key);
      if(!can(key)) checkbox.checked=false;
    }
  }
  renderSettingsVisibility();
  $('myRights').replaceChildren();
  if(!state.user.admin){
    for(const [key,entry] of Object.entries(capabilityLabels)){
      const item=el('div','rights-item');
      item.append(text('strong',entry[0]));
      item.append(text('span',can(key)?'Разрешено':'Запрещено',can(key)?'rights-on':'rights-off'));
      $('myRights').append(item);
    }
  }
  $('myRightsCard').hidden=Boolean(state.user.admin);
}
function flagControl(key,value,change){
  const line=el('label','policy-flag check');
  const checkbox=el('input');checkbox.type='checkbox';checkbox.checked=value;
  checkbox.onchange=()=>change(checkbox.checked);
  const detail=el('span');detail.append(text('strong',capabilityLabels[key][0]));detail.append(text('small',capabilityLabels[key][1]));
  line.append(checkbox,detail);return line;
}
function applyAdminPolicy(p) {
  $('adminRegistration').checked=p.registrationOpen;
  $('adminSyncHours').value=String(p.syncIntervalHours);
  $('adminMaxScan').value=String(p.maxScanPosts);
  $('adminMaxImport').value=String(p.maxImportPosts);
  $('adminCompressionLevel').value=String(p.compressionLevel);
  $('adminDeduplicateMedia').checked=p.deduplicateMedia;
  $('adminMinFreeGiB').value=String(p.minFreeGiB??1);
  $('adminMaxUserGiB').value=String(p.maxUserGiB??0);
  $('adminDownloadQuality').value=p.downloadQuality||'best';
  $('adminArchiveWorkers').value=String(p.archiveWorkers??1);
  $('adminDownloadRate').value=String(p.downloadRateKiB??0);
  $('adminSegmentWorkers').value=String(p.segmentWorkers??0);
  $('adminRevisionLimit').value=String(p.revisionLimit??8);
  $('adminRevisionMaxGiB').value=String(p.revisionMaxGiB??0);
  const trash=p.trash||{};
  $('adminTrashAutoPurge').checked=Boolean(trash.autoPurge);
  $('adminTrashRetentionDays').value=String(trash.retentionDays??30);
  const updates = p.updates || {};
  $('adminUpdateChannel').value = updates.channel==='stable' ? 'stable' : 'dev';
  const interval = $('adminUpdateInterval');
  interval.querySelector('[data-saved-interval]')?.remove();
  const seconds = String(updates.checkSeconds ?? Math.min(updates.checkHours ?? 24, 24) * 3600);
  if (![...interval.options].some(option => option.value === seconds)) {
    const label = Number(seconds) % 60 === 0 ? `${Number(seconds) / 60} мин` : `${seconds} сек`;
    const option = new Option(`Раз в ${label}`, seconds);
    option.dataset.savedInterval = '';
    interval.add(option);
  }
  interval.value = seconds;
  $('updateScheduleSummary').textContent = `${interval.selectedOptions[0].text} · ${updates.autoApply ? 'Автоустановка включена' : 'Установка вручную'}`;
  $('adminAutoApplyUpdates').checked = Boolean(updates.autoApply);
  const v=p.video||{};
  $('adminVideoEnabled').checked=Boolean(v.enabled);
  $('adminVideoAutomatic').checked=Boolean(v.automatic);
  $('adminVideoBackend').value=v.backend||'auto';
  $('adminVideoCodec').value=v.codec||'h264';
  $('adminVideoQuality').value=String(v.quality||26);
  $('adminVideoHeight').value=String(v.maxHeight??1080);
  $('adminVideoFallback').checked=Boolean(v.fallbackCpu);
  $('adminVideoOnlySmaller').checked=Boolean(v.onlySmaller);

  policyDraftDefaults = {...p.defaults};
  $('adminDefaults').replaceChildren();
  for(const key of Object.keys(capabilityLabels)){
    $('adminDefaults').append(flagControl(key,p.defaults[key],checked=>{policyDraftDefaults[key]=checked}));
  }
  policyBaseline = readAdminPolicyForm();
}
async function loadAdminPanel(){
  if (!state.user?.admin || policyLoading) return;
  policyLoading = true;
  const initialLoad = !currentPolicy;
  if (initialLoad) {
    $('adminPolicyStatus').textContent = 'Загрузка настроек…';
    $('adminRetryPolicy').hidden = true;
  }
  const signal = AbortSignal.timeout(12000);
  try {
    const [p, users] = await Promise.all([
      api('/api/admin/policy', {signal}), api('/api/admin/users', {signal})
    ]);
    if (!policyChangeCount()) {
      currentPolicy = p;
      applyAdminPolicy(p);
    }
    adminUserRows = users;
    const selected=$('adminUserPicker').value;
    $('adminUserPicker').replaceChildren();
    for(const u of users){if(u.admin)continue;const opt=el('option');opt.value=u.id;opt.textContent=u.username;$('adminUserPicker').append(opt)}
    if(users.some(u=>u.id===selected&&!u.admin))$('adminUserPicker').value=selected;
    selectPolicyUser();
    renderSettingsVisibility();
    if (['video', 'storage', 'updates', 'users'].includes(activeSettings)) refreshSettingsSection();
  } catch (error) {
    if (initialLoad) {
      $('adminPolicyStatus').textContent = error.message;
      $('adminRetryPolicy').hidden = false;
    } else toast(error.message, true);
  } finally {
    policyLoading = false;
  }
}
function selectPolicyUser(){
  const id=$('adminUserPicker').value;
  const user=adminUserRows.find(item=>item.id===id);
  editedOverrides={...user?.overrides};
  const list=$('adminUserFeatures');list.replaceChildren();
  if(!user){list.append(text('p','Пользователей пока нет','muted'));$('saveUserRights').disabled=true;return}
  $('saveUserRights').disabled=false;
  for(const key of Object.keys(capabilityLabels)){
    const row=el('label','user-permission');
    row.append(text('span',capabilityLabels[key][0]));
    const select=el('select');select.dataset.feature=key;
    for(const [value,name] of [['default','По умолчанию'],['true','Разрешить'],['false','Запретить']]){
      const opt=el('option');opt.value=value;opt.textContent=name;select.append(opt);
    }
    select.value=Object.prototype.hasOwnProperty.call(editedOverrides,key)?String(editedOverrides[key]):'default';
    select.onchange=()=>{if(select.value==='default')delete editedOverrides[key];else editedOverrides[key]=select.value==='true'};
    row.append(select);list.append(row);
  }
}
function readAdminPolicyForm() {
  return {defaults:{...policyDraftDefaults},registrationOpen:$('adminRegistration').checked,
    syncIntervalHours:Number($('adminSyncHours').value),maxScanPosts:Number($('adminMaxScan').value),maxImportPosts:Number($('adminMaxImport').value),
    compressionLevel:Number($('adminCompressionLevel').value),deduplicateMedia:$('adminDeduplicateMedia').checked,
    minFreeGiB:Number($('adminMinFreeGiB').value),maxUserGiB:Number($('adminMaxUserGiB').value),revisionLimit:Number($('adminRevisionLimit').value),revisionMaxGiB:Number($('adminRevisionMaxGiB').value),
    downloadRateKiB:Number($('adminDownloadRate').value),downloadQuality:$('adminDownloadQuality').value,archiveWorkers:Number($('adminArchiveWorkers').value),segmentWorkers:Number($('adminSegmentWorkers').value),
    video:{enabled:$('adminVideoEnabled').checked,automatic:$('adminVideoAutomatic').checked,backend:$('adminVideoBackend').value,
      codec:$('adminVideoCodec').value,quality:Number($('adminVideoQuality').value),maxHeight:Number($('adminVideoHeight').value),
      fallbackCpu:$('adminVideoFallback').checked,onlySmaller:$('adminVideoOnlySmaller').checked},
    updates:{channel:$('adminUpdateChannel').value,channelVersion:1,checkSeconds:Number($('adminUpdateInterval').value),autoApply:$('adminAutoApplyUpdates').checked},
    trash:{autoPurge:$('adminTrashAutoPurge').checked,retentionDays:Number($('adminTrashRetentionDays').value)}};
}

function policyChanges(before, after) {
  return Object.keys(after).reduce((count, key) => count + (after[key] && typeof after[key] === 'object'
    ? policyChanges(before[key] || {}, after[key])
    : Number(before[key] !== after[key])), 0);
}

function policyChangeCount() {
  return policyBaseline ? policyChanges(policyBaseline, readAdminPolicyForm()) : 0;
}

function renderPolicySave() {
  const count = policyChangeCount();
  const available = Boolean(state.user?.admin && currentPolicy);
  $('settingsServerSave').hidden = !available || (!count && !settingsPolicySections.has(activeSettings));
  $('adminSavePolicy').disabled = policySaving || !count;
  $('settingsDiscardChanges').hidden = !count;
  $('settingsDiscardChanges').disabled = policySaving;
  $('settingsSaveStatus').textContent = policySaving ? 'Сохраняем…' : count ? 'Несохранённые параметры: ' + count : policySaveMessage || 'Настройки сервера сохранены';
}

async function savePolicy() {
  if (!currentPolicy || policySaving || !policyChangeCount()) return;
  const invalid = [...$('adminSettingsLayout').querySelectorAll('input[id^="admin"]')]
    .find(input => !input.validity.valid && input.type === 'number');
  if (invalid) {
    showSettings(invalid.closest('[data-settings-panel]').dataset.settingsPanel, {focus:false, refresh:false});
    invalid.reportValidity();
    return;
  }
  const data = readAdminPolicyForm();
  policySaving = true;
  renderPolicySave();
  try {
    currentPolicy = await api('/api/admin/policy', {method:'PUT', body:data});
    if (policyChanges(data, readAdminPolicyForm())) policyBaseline = data;
    else applyAdminPolicy(currentPolicy);
    policySaveMessage = 'Настройки сервера сохранены';
    toast(policySaveMessage);
    renderSettingsOverview();
    settingsChecks.delete(activeSettings);
    refreshSettingsSection();
    refreshOwnStorage(true);
  } catch (error) {
    toast(error.message, true);
  } finally {
    policySaving = false;
    renderPolicySave();
  }
}
async function saveUserRights(){
  const id=$('adminUserPicker').value;if(!id)return;
  const button=$('saveUserRights');button.disabled=true;
  try{await api(`/api/admin/users/${encodeURIComponent(id)}/permissions`,{method:'PUT',body:{overrides:editedOverrides}});toast('Индивидуальные разрешения сохранены');await loadAdminPanel();}
  catch(error){toast(error.message,true)}finally{button.disabled=false}
}
let videoArchives=[];
let videoSetupBusy = false;
function renderAdminHardware(h){
  const root=$('adminHardwareReport');root.replaceChildren();
  if(!h){root.append(text('p','Отчёт об оборудовании недоступен','muted'));return}
  const cpu=h.cpu||{};
  root.append(text('h4','Процессор и инструкции'));
  root.append(text('p',`${cpu.model||'Неизвестный CPU'} · ${cpu.architecture||'—'} · ${cpu.logicalCores||0} логических потоков`,'muted small'));
  const flags=el('div','hardware-chips');
  for(const flag of cpu.instructions||[]){flags.append(text('span',flag,'hardware-chip'))}
  if(!flags.childElementCount)flags.append(text('p','Инструкции не удалось определить','muted small'));
  root.append(flags);
  for(const note of cpu.notes||[]){root.append(text('p',note,'muted small'))}
  root.append(text('h4','Графические устройства'));
  if(!(h.gpus||[]).length){root.append(text('p','GPU не обнаружен из этого процесса. В Docker может потребоваться проброс устройства.','muted small'))}
  for(const gpu of h.gpus||[]){
    const card=el('div','hardware-item');
    card.append(text('strong',`${gpu.vendor} · ${gpu.device} ${gpu.pci?'('+gpu.pci+')':''}`));
    card.append(text('p',`${gpu.driver||'Драйвер не определён'} · ${gpu.accessible?'Доступно процессу':'Нет доступа к устройству'}`,gpu.accessible?'rights-on':'error'));
    if(gpu.issue)card.append(text('p',gpu.issue,'muted small'));
    if((gpu.profiles||[]).length)card.append(text('p','VA-API (заявлено драйвером): '+gpu.profiles.join(' · '),'muted small'));
    root.append(card);
  }
  const tools=Object.entries(h.tools||{}).map(([name,ok])=>`${name}: ${ok?'есть':'нет'}`);
  root.append(text('p',`${h.distribution||h.system} · ${h.container?'Docker/контейнер':'Обычный процесс'} · ${tools.join(' · ')}`,'muted small'));
  root.append(text('p',`Интерфейсы FFmpeg (заявлены сборкой, без проверки декодирования): ${(h.accelerators||[]).join(', ')||'не обнаружены'}`,'muted small'));
  root.append(text('h4','Поддержка видеокодеров'));
  const codecs=el('div','hardware-codecs');
  for(const c of h.codecs||[]){
    const label= c.verified?'Проверено':c.built?'Есть в FFmpeg':'Нет в FFmpeg';
    const item=el('div','hardware-codec');
    item.append(text('strong',`${c.backend.toUpperCase()} · ${c.codec.toUpperCase()}`));
    item.append(text('span',label,c.verified?'rights-on':c.built?'muted small':'error'));
    codecs.append(item);
  }
  root.append(codecs);
  const profile=h.profile||{};
  root.append(text('h4','Рекомендуемый профиль'));
  root.append(text('p',`${(profile.backend||'auto').toUpperCase()} · ${(profile.codec||'h264').toUpperCase()} · ${profile.explanation||''}`,profile.verified?'rights-on':'muted'));
  if(profile.verified){
    const apply=el('button','btn subtle');apply.type='button';apply.textContent='Подставить проверенный профиль';
    apply.onclick=()=>{
      $('adminVideoBackend').value=profile.backend;
      $('adminVideoCodec').value=profile.codec;
      $('adminVideoEnabled').checked=true;
      $('adminVideoAutomatic').checked=false;
      toast('Проверенный профиль подставлен. Для применения нажмите «Сохранить настройки сервера». Автообработка не включена.');
    };
    root.append(apply);
  }
  root.append(text('h4','Что можно установить или включить'));
  if(!(h.suggestions||[]).length)root.append(text('p','Обязательных действий не обнаружено. Для подтверждения ускорения выполните пробное кодирование.','muted small'));
  for(const suggestion of h.suggestions||[]){
    const item=el('div','hardware-item');
    item.append(text('strong',suggestion.title));
    item.append(text('p',suggestion.detail,'muted small'));
    if(suggestion.command){
      const code=el('code','hardware-command');code.textContent=suggestion.command;item.append(code);
    }
    root.append(item);
  }
}
function selectAdminVideoArchive(){
  const id=$('adminVideoArchive').value;
  const entry=videoArchives.find(a=>a.id===id);
  $('adminVideoFile').replaceChildren();
  for(const name of entry?.files||[]){const option=el('option');option.value=name;option.textContent=name;$('adminVideoFile').append(option)}
  $('adminVideoConvert').disabled=!entry || !(entry.files||[]).length;
}
async function refreshVideoSetup() {
  const button = $('adminVideoSetup'), label = $('adminVideoSetupStatus');
  try {
    const data = await api('/api/admin/video/setup');
    button.disabled = videoSetupBusy || !data.available || Boolean(data.pendingRunId);
    if (!videoSetupBusy) label.textContent = !data.available ?
      'Автонастройка доступна в Native после обновления системной службы.' :
      data.pendingRunId ? 'Системная служба занята другой операцией.' :
      data.status?.detail || 'Готово к автоматической настройке.';
  } catch (error) {
    button.disabled = true;
    if (!videoSetupBusy) label.textContent = error.message;
  }
}
async function runVideoSetup() {
  if (videoSetupBusy) return;
  if (!confirm('Установить необходимые системные пакеты и перезапустить службу? Активные загрузки могут временно прерваться.')) return;
  const button = $('adminVideoSetup'), label = $('adminVideoSetupStatus');
  videoSetupBusy = true;
  button.disabled = true;
  label.textContent = 'Передаём запрос системной службе…';
  try {
    const {runId} = await api('/api/admin/video/setup', {method:'POST'});
    let finished = false;
    for (let attempt = 0; attempt < 900; attempt++) {
      await new Promise(resolve => setTimeout(resolve, 3000));
      let data;
      try { data = await api('/api/admin/video/setup', {signal:AbortSignal.timeout(8000)}); }
      catch { label.textContent = 'Ожидаем запуска службы…'; continue; }
      const result = data.status || {};
      if (result.runId === runId) {
        label.textContent = result.detail;
        if (result.state === 'failed') throw new Error(result.detail);
        if (result.state === 'updated' && !data.pendingRunId) {
          finished = true; break;
        }
      } else if (!data.pendingRunId) {
        throw new Error('Системная служба не выполнила запрос. Проверьте, что управляющие компоненты обновлены.');
      }
    }
    if (!finished) throw new Error('Время ожидания истекло. Проверьте состояние службы.');
    label.textContent = 'Пакеты установлены. Проверяем кодирование…';
    const report = await loadVideoReport(true);
    const profile = report?.hardware?.profile;
    if (!profile?.verified) {
      label.textContent = 'Пакеты установлены, но рабочий кодер не подтверждён. Причины указаны ниже.';
    } else {
      label.textContent = 'Готово: подтверждён ' + profile.backend.toUpperCase() + ' / ' + profile.codec.toUpperCase() + '. Рекомендуемый профиль доступен ниже.';
    }
  } catch (error) {
    label.textContent = error.message;
  } finally {
    videoSetupBusy = false;
    button.disabled = false;
  }
}
async function loadVideoReport(active){
  if(!state.user?.admin)return;
  if (!videoSetupBusy) refreshVideoSetup();
  const button=$('adminVideoProbe');button.disabled=true;
  $('adminVideoDiagnostics').replaceChildren(text('p',active?'Проверка кодеков и устройств…':'Загружаем оборудование…','muted'));
  $('adminHardwareReport').replaceChildren(text('p','Анализ системы…','muted'));
  try{
    const data=await api('/api/admin/video'+(active?'?probe=1':''));
    const diag=data.diagnostics||{};
    renderAdminHardware(data.hardware);
    const root=$('adminVideoDiagnostics');root.replaceChildren();
    root.append(text('p',`FFmpeg: ${diag.ffmpeg||'не установлен'} · FFprobe: ${diag.ffprobe?'есть':'нет'} · /dev/dri: ${(diag.renderDevices||[]).join(', ')||'нет'}`,'muted small'));
    const table=el('div','video-diagnostics-list');
    for(const b of diag.backends||[]){
      const item=el('div','video-diagnostic-row');
      item.append(text('strong',`${b.name.toUpperCase()} · ${b.encoder}`));
      item.append(text('span',`${b.available?'Готов':b.reason||'Требуется проверка'}${b.device?' · '+b.device:''}`,b.available?'rights-on':'muted small'));
      table.append(item);
    }
    root.append(table);
    const previous=$('adminVideoArchive').value;
    videoArchives=data.archives||[];
    $('adminVideoArchive').replaceChildren();
    for(const entry of videoArchives){const o=el('option');o.value=entry.id;o.textContent=`${entry.title||entry.author} · ${entry.owner} · ${entry.files.length} видео`;$('adminVideoArchive').append(o)}
    if(videoArchives.some(v=>v.id===previous))$('adminVideoArchive').value=previous;
    selectAdminVideoArchive();
    const task=$('adminVideoTasks');task.replaceChildren();
    const jobs=Object.entries(data.jobs||{}).sort((a,b)=>new Date(b[1].updatedAt)-new Date(a[1].updatedAt)).slice(0,12);
    if(jobs.length)task.append(text('h4','Последние задачи кодирования'));
    for(const [id,item] of jobs){task.append(text('p',`${item.state==='done'?'Готово':item.state==='running'?'Обработка':item.state==='skipped'?'Пропущено':'Ошибка'} · ${id} · ${item.backend||''} · ${item.message||''}`,'muted small'))}
    return data;
  }catch(e){$('adminVideoDiagnostics').replaceChildren(text('p',e.message,'error'));$('adminHardwareReport').replaceChildren(text('p',e.message,'error'));return null}
  finally{button.disabled=false}
}
async function enqueueAdminVideo(){
  const id=$('adminVideoArchive').value,filename=$('adminVideoFile').value;
  if(!id||!filename)return;
  const btn=$('adminVideoConvert');btn.disabled=true;
  try{await api(`/api/admin/video/jobs/${encodeURIComponent(id)}`,{method:'POST',body:{filename}});toast('Перекодирование добавлено в очередь. Исходный файл сохранится.');await loadVideoReport(false)}
  catch(e){toast(e.message,true)}finally{btn.disabled=false}
}
async function loadAdminStorage(){
  if(!state.user?.admin)return;
  const target=$('adminStorageReport');target.replaceChildren(text('p','Проверяем место на диске…','muted'));
  try{
    const data=await api('/api/admin/storage');
    const format=bytes=>Number.isFinite(Number(bytes))?(Number(bytes)/(1024**3)).toFixed(2)+' ГиБ':'—';
    target.replaceChildren(text('strong','Всего: '+format(data.totalBytes)+' · свободно: '+format(data.freeBytes)));
    for(const u of data.users||[]){
      const history=u.revisionError||((u.revisionBytes==null)?'—':format(u.revisionBytes));
      target.append(text('p',u.username+' · библиотека: '+(u.error||quotaLabel(u.bytes,u.limitGiB??data.maxUserGiB))+' · история: '+history,'muted small'))
    }
    if(Number(data.freeBytes)<Number(data.minFreeGiB)*1024**3)target.append(text('p','Свободное место ниже заданного резерва. Новые загрузки будут приостановлены.','error'));
  }catch(e){target.replaceChildren(text('p',e.message,'error'))}
}
async function loadRevisionPreview(){
  if(!state.user?.admin)return;
  const button=$('adminRevisionPreview'),target=$('adminRevisionPreviewReport');
  const limit=Number($('adminRevisionLimit').value);
  if(!Number.isInteger(limit)||limit<1||limit>64){
    target.replaceChildren(text('p','Укажите от 1 до 64 версий.','error'));return;
  }
  const maxGiB=Number($('adminRevisionMaxGiB').value);
  if(!Number.isInteger(maxGiB)||maxGiB<0||maxGiB>16384){
    target.replaceChildren(text('p','Укажите объём от 0 до 16384 ГиБ.','error'));return;
  }
  button.disabled=true;
  target.replaceChildren(text('p','Рассчитываем объём истории без удаления файлов…','muted'));
  try{
    const result=await api('/api/admin/storage/revision-preview?limit='+encodeURIComponent(String(limit))+'&maxGiB='+encodeURIComponent(String(maxGiB)));
    const bytes=(Number(result.logicalBytes)/(1024**3)).toFixed(2)+' ГиБ';
    target.replaceChildren(text('strong','Лимит '+result.limit+' версий'+(result.maxGiB?' / '+result.maxGiB+' ГиБ':'')+': '+result.candidateCount+' версий сверх лимита · '+bytes+' логически'));
    target.append(text('p','Проверено публикаций: '+result.scanned+' из '+result.total+' · пропущено: '+result.skipped,'muted small'));
    if(!result.complete)target.append(text('p','Расчёт неполный: занятые, изменённые или недоступные архивы не учтены.','error'));
    if(result.physicalBytes!=null){
      const physical=(Number(result.physicalBytes)/(1024**3)).toFixed(2)+' ГиБ';
      target.append(text('p','Оценка выделенных блоков без оставшихся hardlinks: '+physical+' · проверено '+result.physicalScanned+' из '+result.total,'muted small'));
      if(result.physicalScanned!==result.total)target.append(text('p','Физический расчёт неполный.','error'));
    }
    target.append(text('p','Не гарантия освобождения места: межархивные ссылки, reflink, снимки ФС и открытые файлы могут изменить результат. Ничего не удалено.','muted small'));
  }catch(e){target.replaceChildren(text('p',e.message,'error'))}finally{button.disabled=false}
}
async function loadAdminSQLite(){
  if(!state.user?.admin)return;
  const root=$('adminSQLiteReport'),button=$('adminSQLiteCommit');
  button.disabled=true;
  root.replaceChildren(text('p','Проверяем SQL-индекс и отставание метаданных…','muted'));
  try{
    const stateSQL=await api('/api/admin/sqlite-shadow');
    if(!stateSQL.enabled){
      root.replaceChildren(text('strong','SQLite Shadow отключён'));
      root.append(text('p','Все списки и права доступа работают через JSON. Для SQL-синхронизации нужен заранее подготовленный metadata.db и BD_SQLITE_SHADOW=1.','muted small'));
      return;
    }
    const health={healthy:'Проекция синхронизирована',pending:'Есть необработанные изменения',degraded:'Ошибка SQL-проекции'}[stateSQL.status]||'Состояние не определено';
    root.replaceChildren(text('strong',health));
    root.append(text('p','Основная база: JSON · SQL-каталог: '+(stateSQL.catalogReadsEnabled?'включён':'выключен'),'muted small'));
    if(stateSQL.lastSuccess)root.append(text('p','Последняя синхронизация: '+new Date(stateSQL.lastSuccess).toLocaleString('ru-RU'),'muted small'));
    if(stateSQL.lastError)root.append(text('p',stateSQL.lastError,'error'));
    if(stateSQL.mediaPending||stateSQL.mediaError){
      root.append(text('p','Медиаиндекс: '+(stateSQL.mediaError||'ожидает обновления'),'muted small'));
    }
    button.disabled=false;
  }catch(error){root.replaceChildren(text('p',error.message,'error'))}
}
async function commitAdminSQLite(){
  if(!state.user?.admin)return;
  const button=$('adminSQLiteCommit');button.disabled=true;
  try{
    const result=await api('/api/admin/sqlite-shadow/commit',{method:'POST'});
    if(result.sqlitePrimary!==false)throw Error('Ответ сервера не подтвердил режим JSON');
    toast('Метаданные SQLite проверены. Основной базой остаётся JSON.');
  }catch(error){toast(error.message,true)}
  finally{await loadAdminSQLite()}
}
const updateButtons = {check:'adminUpdateCheck', apply:'adminUpdateApply', rollback:'adminUpdateRollback'};
let updatePollTimer;
let updateStatusRequest;
let updateCommandPending = false;
let updatePollUntil = 0;

const updateStates = {
  not_checked: ['Проверка ещё не выполнялась', ''],
  checking: ['Проверяем обновления', ''],
  up_to_date: ['Установлена последняя версия', 'done'],
  available: ['Доступно обновление', 'queued'],
  held: ['Автоустановка пропущена после отката', 'queued'],
  applying: ['Устанавливаем обновление', 'queued'],
  updated: ['Обновление установлено', 'done'],
  rolling_back: ['Возвращаем предыдущую версию', 'queued'],
  rolled_back: ['Предыдущая версия восстановлена', 'done'],
  failed: ['Ошибка обновления', 'failed'],
  unavailable: ['Служба обновлений недоступна', 'failed'],
};
const updateConfirmation = {
  apply: ['Установить обновление?', 'Будет установлена только подтверждённая сборка. При смене канала возможна установка более ранней версии. Сделайте резервную копию; откат бинарника не откатывает данные.', 'Установить'],
  rollback: ['Вернуть предыдущую версию?', 'Панель перезапустится. Архивы и настройки останутся на месте.', 'Откатить'],
};
let updateActionToConfirm;
let updateCandidate = null;
let confirmedUpdateCandidate = null;

function renderUpdateStatus(label, tone, detail, busy = false) {
  const badge = $('updateState');
  if (badge.textContent !== label) badge.textContent = label;
  badge.className = tone ? 'status-badge ' + tone : 'status-badge';
  const message = $('updateDetail');
  if (message.textContent !== detail) message.textContent = detail;
  message.hidden = !detail;
  $('updateProgress').hidden = !busy;
}

function shortUpdateVersion(version) {
  return version?.replace(/^(dev-[a-f0-9]{12})[a-f0-9]{28}$/, '$1') || '—';
}

function showUpdateVersion(id, version) {
  const value = $(id);
  value.textContent = shortUpdateVersion(version);
  value.title = version || '';
}

function loadAdminUpdates() {
  if (!state.user?.admin) return;
  if (updateStatusRequest) return updateStatusRequest;
  clearTimeout(updatePollTimer);
  updateStatusRequest = (async () => {
    try {
      const {status: current, policy: updatePolicy, webActions, pendingRunId} = await api('/api/admin/updates', {signal: AbortSignal.timeout(10000)});
      const running = ['checking', 'applying', 'rolling_back'].includes(current.state);
      const queued = pendingRunId && pendingRunId !== current.runId;
      const active = Boolean(pendingRunId) || running;
      if (active && !updatePollUntil) updatePollUntil = Date.now() + 46 * 60 * 1000;
      if (!active) updatePollUntil = 0;
      const expired = active && Date.now() >= updatePollUntil;
      const sameChannel = !updatePolicy?.channel || current.channel===updatePolicy.channel;
      const available = Boolean(sameChannel && current.latest && current.latest !== current.installed &&
        ['available', 'held'].includes(current.state) &&
        /^[a-f0-9]{40}$/.test(current.latestSha || '') && /^[a-f0-9]{64}$/.test(current.manifestSha || ''));
      updateCandidate = available ? {channel:current.channel, version:current.latest, sha:current.latestSha, manifestSha:current.manifestSha} : null;
      const canAct = webActions && !active && !updateCommandPending;

      const notice = $('updateNotice');
      notice.hidden = !available || current.autoApplyHeld || current.state === 'rolled_back';
      notice.disabled = !canAct;
      $('adminUpdateApply').hidden = !available;
      $('adminUpdateRollback').hidden = !current.rollbackAvailable;
      $('adminUpdateCheck').classList.toggle('primary', !available);
      $('adminUpdateCheck').classList.toggle('subtle', available);
      for (const id of Object.values(updateButtons)) $(id).disabled = !canAct;

      showUpdateVersion('updateInstalled', current.installed);
      showUpdateVersion('updateLatest', sameChannel ? current.latest : '');
      $('updateChannelLink').href = updatePolicy?.channel==='stable' ? 'https://github.com/SawaMEN/boosty_downloader/releases/latest' : 'https://github.com/SawaMEN/boosty_downloader/releases/tag/dev';
      $('updateChannelLink').firstChild.textContent = updatePolicy?.channel==='stable' ? 'Выпуски Stable ' : 'Выпуски Dev ';
      const checked = $('updateChecked');
      checked.dateTime = current.checkedAt || '';
      const checkedAt = new Date(checked.dateTime);
      checked.textContent = Number.isNaN(checkedAt.getTime()) ? '—' : checkedAt.toLocaleString('ru-RU', {dateStyle:'short', timeStyle:'short'});
      if (expired) {
        renderUpdateStatus('Служба не сообщила результат', 'failed', 'Проверьте журнал службы обновлений на сервере.');
      } else if (queued) {
        renderUpdateStatus('Запрос передан службе', 'queued', '', true);
      } else {
        const [label, tone] = updateStates[current.state] || ['Неизвестный статус', ''];
        let detail = current.detail || '';
        if (!webActions) detail = 'Кнопки станут доступны после запуска обновлённой службы на сервере.';
        else if (!sameChannel) {
          detail = 'Канал изменён. Выполните новую проверку.';
          if (!active) {
            renderUpdateStatus('Требуется проверка', '', detail);
            return;
          }
        }
        else if (['not_checked', 'up_to_date'].includes(current.state)) detail = '';
        renderUpdateStatus(label, tone, detail, active);
      }
    } catch (error) {
      updateCandidate = null;
      $('updateNotice').disabled = true;
      for (const id of Object.values(updateButtons)) $(id).disabled = true;
      if (Date.now() < updatePollUntil) {
        renderUpdateStatus('Ожидаем ответа панели', 'queued', 'Проверяем соединение после перезапуска.', true);
      } else {
        renderUpdateStatus('Не удалось прочитать статус', 'failed', error.message);
      }
    } finally {
      updateStatusRequest = null;
      const delay = Date.now() < updatePollUntil ? 2500 : 15000;
      updatePollTimer = setTimeout(loadAdminUpdates, delay);
    }
  })();
  return updateStatusRequest;
}

function confirmAdminUpdate(action) {
  const [title, detail, label] = updateConfirmation[action];
  if (action === 'apply' && !updateCandidate) return;
  updateActionToConfirm = action;
  confirmedUpdateCandidate = action === 'apply' ? {...updateCandidate} : null;
  $('updateConfirmTitle').textContent = title;
  $('updateConfirmDetail').textContent = confirmedUpdateCandidate
    ? `Канал: ${confirmedUpdateCandidate.channel}. Версия: ${confirmedUpdateCandidate.version}. SHA: ${confirmedUpdateCandidate.sha}. ${detail}`
    : detail;
  $('confirmUpdateAction').textContent = label;
  openDialog('updateConfirmDialog');
}

async function requestAdminUpdate(action) {
  const trigger = $(updateButtons[action]);
  if (updateCommandPending || trigger.disabled || trigger.hidden) return;
  const candidate = action === 'apply' ? confirmedUpdateCandidate : null;
  if (action === 'apply' && !candidate) return;
  confirmedUpdateCandidate = null;
  updateCommandPending = true;
  $('updateNotice').disabled = true;
  for (const id of Object.values(updateButtons)) $(id).disabled = true;
  renderUpdateStatus('Передаём запрос службе', 'queued', '', true);
  try {
    await api(`/api/admin/updates/${action}`, {method:'POST', ...(candidate ? {body:candidate} : {}), signal: AbortSignal.timeout(10000)});
    updatePollUntil = Date.now() + 46 * 60 * 1000;
  } catch (error) {
    toast(error.message, true);
  } finally {
    updateCommandPending = false;
    await updateStatusRequest;
    loadAdminUpdates();
  }
}
async function loadAdminTrash(){
  if(!state.user?.admin)return;
  const root=$('adminTrashReport');root.replaceChildren(text('p','Проверяем срок хранения и журнал очистки…','muted'));
  try{
    const data=await api('/api/admin/trash');
    root.replaceChildren(text('strong','Просрочено архивов: '+data.expired));
    root.append(text('p',data.running?'Очистка выполняется':data.queued?'Очистка поставлена в очередь':data.policy?.autoPurge?'Автоочистка включена':'Автоочистка отключена','muted small'));
    const history=(data.history||[]).slice(0,20);
    if(!history.length){root.append(text('p','Журнал очистки пока пуст.','muted small'));return;}
    root.append(text('h4','Последние операции'));
    for(const event of history){
      const source={automatic:'Автоматическая',automatic_summary:'Итог автоочистки',manual:'Ручная',manual_summary:'Итог ручной очистки',owner:'Владелец',owner_request:'Запрос владельца',owner_failed:'Ошибка удаления'}[event.trigger]||event.trigger;
      const when=event.at?new Date(event.at).toLocaleString('ru-RU'):'—';
      const detail=[when,source,'удалено '+(event.removed||0),event.jobId?'ID '+event.jobId:'',event.failed?'ошибок '+event.failed:'',event.error||''].filter(Boolean).join(' · ');
      root.append(text('p',detail,event.failed?'error':'muted small'));
    }
  }catch(error){root.replaceChildren(text('p',error.message,'error'))}
}
async function runAdminTrashCleanup(){
  if(!state.user?.admin)return;
  const report=await api('/api/admin/trash').catch(()=>null);
  const days=report?.policy?.retentionDays??30;
  if(!confirm('Безвозвратно удалить архивы из корзины, находящиеся там дольше '+days+' дней? Просрочено: '+(report?.expired??'неизвестно')+'. За один проход удаляется не более 20 копий.'))return;
  const button=$('adminTrashCleanupNow');button.disabled=true;
  try{
    await api('/api/admin/trash/cleanup',{method:'POST'});
    toast('Очистка поставлена в очередь. Для просмотра результата обновите журнал.');
    await loadAdminTrash();
  }catch(error){toast(error.message,true)}
  finally{button.disabled=false}
}
function adminEvents(){
  $('adminUpdateCheck').onclick = () => requestAdminUpdate('check');
  $('adminUpdateApply').onclick = () => confirmAdminUpdate('apply');
  $('adminUpdateRollback').onclick = () => confirmAdminUpdate('rollback');
  $('cancelUpdateAction').onclick = () => $('updateConfirmDialog').close();
  $('confirmUpdateAction').onclick = () => {
    $('updateConfirmDialog').close();
    requestAdminUpdate(updateActionToConfirm);
  };
  $('adminTrashStatusRefresh').onclick=loadAdminTrash;
  $('adminTrashCleanupNow').onclick=runAdminTrashCleanup;
  $('adminStorageRefresh').onclick=loadAdminStorage;
  $('refreshUsersStorage').onclick=loadUserStorageAdmin;
  $('manageUserPermissions').onclick=()=>showSettings('access');
  $('adminRevisionPreview').onclick=loadRevisionPreview;
  $('adminSQLiteRefresh').onclick=loadAdminSQLite;
  $('adminSQLiteCommit').onclick=commitAdminSQLite;
  $('adminVideoProbe').onclick=()=>loadVideoReport(true);
  $('adminVideoSetup').onclick=runVideoSetup;
  $('adminVideoArchive').onchange=selectAdminVideoArchive;
  $('adminVideoConvert').onclick=enqueueAdminVideo;
  $('adminSavePolicy').onclick = savePolicy;
  $('settingsDiscardChanges').onclick = () => {
    if (!currentPolicy || policySaving) return;
    applyAdminPolicy(currentPolicy);
    policySaveMessage = 'Изменения отменены';
    renderPolicySave();
  };
  $('adminRetryPolicy').onclick = loadAdminPanel;
  $('adminUserPicker').onchange=selectPolicyUser;
  $('saveUserRights').onclick=saveUserRights;
}

let usersStorageBusy=false;
async function loadUserStorageAdmin() {
  if(!state.user?.admin||usersStorageBusy)return;
  usersStorageBusy=true;
  const target=$('usersStorageReport'), button=$('refreshUsersStorage');
  button.disabled=true;
  target.replaceChildren(text('p','Подсчёт места пользователей…','muted'));
  try {
    const data=await api('/api/admin/storage',{signal:AbortSignal.timeout(30000)});
    if(!state.user?.admin)return;
    target.replaceChildren(text('p','Диск сервера: свободно '+formatDownloadBytes(data.freeBytes)+' из '+formatDownloadBytes(data.totalBytes),'muted small'));
    for(const user of data.users||[]){
      const row=el('div','user-storage-row');
      row.append(text('strong',user.username));
      const info=el('div','user-storage-info');
      info.append(text('span',user.error||quotaLabel(user.bytes,user.limitGiB),'muted small'));
      const bar=el('progress','quota-meter');bar.setAttribute('aria-label','Квота '+user.username);
      setQuotaBar(bar,user.bytes,user.limitGiB);if(!user.error)info.append(bar);
      info.append(text('small','История версий: '+(user.revisionError||formatDownloadBytes(user.revisionBytes)),'muted'));
      if(user.traffic)info.append(text('small','Трафик сегодня (UTC): '+formatDownloadBytes(user.traffic.todayBytes)+' · всего: '+formatDownloadBytes(user.traffic.totalBytes)+(user.traffic.warning?' · статистика не сохранена':''),'muted'));
      row.append(info);
      const controls=el('div','user-quota-controls');
      const label=el('label');label.append(text('span','Лимит, ГиБ'));
      const input=el('input');input.type='number';input.min='0';input.max='16384';input.step='1';
      input.placeholder='По умолчанию: '+data.maxUserGiB;
      input.value=user.overrideGiB==null?'':String(user.overrideGiB);
      label.append(input);
      const save=text('button','Сохранить','btn subtle');save.type='button';
      save.onclick=async()=>{
        const value=input.value.trim()===''?null:Number(input.value);
        if(input.validity.badInput||(value!==null&&(!Number.isInteger(value)||value<0||value>16384))){toast('Укажите лимит от 0 до 16384 ГиБ или оставьте поле пустым',true);return}
        save.disabled=true;
        try{
          await api('/api/admin/users/'+encodeURIComponent(user.id)+'/quota',{method:'PUT',body:{limitGiB:value}});
          toast('Квота сохранена');refreshOwnStorage(true);await loadUserStorageAdmin();
        }catch(e){toast(e.message,true)}finally{save.disabled=false}
      };
      controls.append(label,save);row.append(controls);target.append(row);
    }
  }catch(e){target.replaceChildren(text('p',e.message,'error'))}
  finally{usersStorageBusy=false;button.disabled=false}
}
