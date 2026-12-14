'use strict';
const $ = id => document.getElementById(id);
const state = {user:null, post:null, jobs:[], boosty:false, feedAuthor:'', nextOffset:'', authMode:'login', toastTimer:0};
let jobsRequest;
let jobsETag='', jobsETagOwner='', jobsPollTimer=0, jobsPollFailures=0;
let importsUpdatedAt=0;
let postRequest = 0;
let postReturnPage = 'browse';
let postReturnFocus;
let feedRequest = 0;
let sessionCheckPending = false;
let settingsReturnPage = 'home';
let sidebarReturnFocus;
let downloadCenterPage = 0;
let downloadMetricsOK = false;
let trafficUpdatedAt=0;
let downloadJobsOK = false;
let downloadSamples = {};
let downloadMetrics = {};
let activeDownloadImports = 0;
let batchScanBusy = false;
let feedSelection = new Map();
let batchBusy = false;
let boostyConnectionBusy = false;
let boostyConnectionRevision = 0;
let boostyVerifiedOwner = '';
const optionNames=['Comments','Files','Video','Audio','Sync'];
const text = (tag,value,cls) => {const node=document.createElement(tag);node.textContent=String(value??'');if(cls)node.className=cls;return node};
function el(tag,cls,attrs={}){const node=document.createElement(tag);if(cls)node.className=cls;for(const [key,value] of Object.entries(attrs))node.setAttribute(key,value);return node}
function glyph(name) {
  return el('span', 'glyph ' + name, {'aria-hidden':'true'});
}
function safeLink(textValue,href,download=false){const a=text('a',textValue,'tiny-btn');a.href=href;if(download)a.download='';else if(href.startsWith('http')){a.target='_blank';a.rel='noopener noreferrer'}return a}
function empty(title,detail=''){const root=el('div','empty-state');root.append(glyph('archive'));root.append(text('strong',title));if(detail)root.append(text('p',detail));return root}
function toast(msg, isError = false) {
  clearTimeout(state.toastTimer);
  const node = $('toast');
  (document.querySelector('dialog[open]') || document.body).append(node);
  node.textContent = msg;
  node.classList.toggle('fail', isError);
  node.hidden = false;
  state.toastTimer = setTimeout(() => node.hidden = true, 5500);
}
function openDialog(id) {
  const dialog = $(id);
  if (!dialog.open) dialog.showModal();
}

// Browser privacy settings may disable storage even on HTTPS. It is only
// a preference store; authentication must not depend on it.
function preferenceGet(key){try{return localStorage.getItem(key)}catch{return null}}
function preferenceSet(key,value){try{localStorage.setItem(key,value)}catch{}}
function preferenceRemove(key){try{localStorage.removeItem(key)}catch{}}
async function api(path,opts={},snapshot=false){
  const options={credentials:'same-origin',cache:'no-store',...opts};
  options.headers={...opts.headers};
  if(opts.body && typeof opts.body==='object' && !(opts.body instanceof FormData)){
    options.body=JSON.stringify(opts.body);options.headers['Content-Type']='application/json';
  }
  if(options.method && !['GET','HEAD'].includes(options.method))options.headers['X-BD-Request']='1';
  let resp;
  try{resp=await fetch(path,options)}catch{throw new Error('Не удалось связаться с сервером. Проверьте адрес панели и соединение.')}
  if(snapshot&&resp.status===304)return {unchanged:true,etag:resp.headers.get('ETag')};
  let result;try{result=await resp.json()}catch{throw new Error(`Сервер вернул не JSON (HTTP ${resp.status}). Проверьте адрес панели или прокси.`)}
  if(!resp.ok){const error=new Error(result?.error||`HTTP ${resp.status}`);error.status=resp.status;throw error;}
  return snapshot?{jobs:result,etag:resp.headers.get('ETag')}:result;
}
function setPasswordVisibility(visible) {
  $('loginPass').type = visible ? 'text' : 'password';
  $('togglePassword').textContent = visible ? 'Скрыть' : 'Показать';
  $('togglePassword').setAttribute('aria-label', visible ? 'Скрыть пароль' : 'Показать пароль');
}

function switchAuth(mode) {
  state.authMode = mode;
  const register = mode === 'register';
  $('authTitle').textContent = register ? 'Создать аккаунт' : 'Войти';
  $('submitLoginLabel').textContent = register ? 'Зарегистрироваться' : 'Войти';
  $('loginPass').autocomplete = register ? 'new-password' : 'current-password';
  if (register) $('loginPass').minLength = 6;
  else $('loginPass').removeAttribute('minlength');
  setPasswordVisibility(false);
  $('switchAuth').textContent = register ? 'У меня есть аккаунт' : 'Создать аккаунт';
  $('registrationMessage').hidden = register;
  $('authError').textContent = '';
}

async function publicConfig() {
  try {
    const {registrationOpen} = await api('/api/public-config', {signal: AbortSignal.timeout(12000)});
    $('switchAuth').hidden = !registrationOpen;
    $('registrationMessage').textContent = registrationOpen ? 'Нет аккаунта?' : 'Регистрация закрыта администратором';
  } catch {
    $('registrationMessage').textContent = 'Регистрация временно недоступна';
  }
}

function showLogin() {
  $('sessionScreen').hidden = true;
  $('loginScreen').hidden = false;
  publicConfig();
}

async function init() {
  if (sessionCheckPending) return;
  sessionCheckPending = true;
  $('sessionFailure').hidden = true;
  $('sessionLoading').hidden = false;
  try {
    state.user = await api('/api/account', {signal: AbortSignal.timeout(12000)});
  } catch (error) {
    $('sessionLoading').hidden = true;
    if (error.status === 401) {
      showLogin();
    } else {
      $('sessionError').textContent = error.message;
      $('sessionFailure').hidden = false;
    }
    sessionCheckPending = false;
    return;
  }

  let page = 'home';
  try {
    page = sessionStorage.getItem('boosty-page:' + state.user.id) || page;
  } catch {
    // Storage can be blocked by browser privacy settings.
  }
  try {
    await appReady;
    enterApp({page});
  } catch {
    showStartupFailure();
  } finally {
    sessionCheckPending = false;
  }
}
async function onLogin(event){event.preventDefault();$('authError').textContent='';$('submitLogin').disabled=true;
 try{const method=state.authMode==='register'?'register':'login';await api(`/api/account/${method}`,{method:'POST',body:{username:$('loginUser').value.trim(),password:$('loginPass').value}});
  try{state.user=await api('/api/account', {signal: AbortSignal.timeout(12000)})}catch(e){if(e.status===401)throw new Error('Пароль принят, но браузер не сохранил сессию. Разрешите cookies для адреса панели и повторите вход.');throw e}
  $('loginPass').value='';setPasswordVisibility(false);await appReady;enterApp({focus: true})}
 catch(e){$('authError').textContent=e.message}finally{if(!startupFailed)$('submitLogin').disabled=false}}
function enterApp({focus = false, page = 'home'} = {}) {
  if (startupFailed) return;
  $('userName').textContent = state.user.username;
  $('userInitial').textContent = state.user.username.slice(0,1).toUpperCase();
  $('userRole').textContent = state.user.admin ? 'Администратор' : 'Участник';
  updatePermissionUI();
  if (location.hash === '#settingsProfile') page = 'profile';
  else if (location.hash === '#library') page = 'library';
  if (!nav(page, {focus:false})) nav('home', {focus:false});
  $('sessionScreen').hidden = true;
  $('loginScreen').hidden = true;
  $('appScreen').hidden = false;
  if (focus) {
    const title = $(`page-${state.page}`).querySelector('.page-heading h1');
    title.tabIndex = -1;
    title.focus({preventScroll:true});
  }
  refreshJobs();
  refreshOwnStorage(true);
  if (!isSettingsSection('boosty')) refreshBoosty();
  if (state.user.admin) loadAdminUpdates();
}
function toggleSidebar(open, returnFocus = $('mobileMenu')) {
  const sidebar = $('sidebar');
  sidebar.classList.toggle('open', open);
  $('sidebarBackdrop').hidden = !open;
  $('mobileMenu').setAttribute('aria-expanded', String(open));
  $('settingsIndexToggle').setAttribute('aria-expanded', String(open && state.page === 'settings'));
  $('mainContent').inert = open;
  document.querySelector('.topbar').inert = open;
  if (open) {
    sidebarReturnFocus = returnFocus;
    sidebar.setAttribute('role', 'dialog');
    sidebar.setAttribute('aria-modal', 'true');
    $('closeSidebar').focus();
  } else {
    sidebar.removeAttribute('role');
    sidebar.removeAttribute('aria-modal');
  }
}
function setSidebarMenu(inSettings) {
  const sidebar = $('sidebar');
  const next = $(inSettings ? 'settingsMenu' : 'mainMenu');
  const previous = $(inSettings ? 'mainMenu' : 'settingsMenu');
  previous.hidden = true;
  next.hidden = false;
  sidebar.classList.toggle('settings-mode', inSettings);
  $('sidebarDrawerTitle').textContent = inSettings ? 'Настройки' : 'Меню';
  sidebar.setAttribute('aria-label', inSettings ? 'Навигация по настройкам' : 'Навигация');
  $('mobileMenu').setAttribute('aria-label', inSettings ? 'Меню настроек' : 'Меню');
}

function closeSettings() {
  if (state.page !== 'settings') return;
  if (!nav(settingsReturnPage === 'settings' ? 'home' : settingsReturnPage)) nav('home');
}

function nav(page, {focus = true, showPost = false, settingsSection} = {}) {
  const legacySection = {profile:'profile', boosty:'boosty', authors:'authors', events:'events'}[page];
  if (legacySection) page = 'settings';
  const buttons = [...document.querySelectorAll('#navigation [data-page], #headerSettings')];
  const button = buttons.find(node => node.dataset.page === page);
  const panel = $(`page-${page}`);
  if (!panel || (page === 'browse' && !permissionValue('browsePosts')) || button?.hidden) return;
  const previous = state.page;
  if (page === 'settings' && previous !== 'settings') {
    settingsReturnPage = previous || 'home';
    if (!previous) {
      try { settingsReturnPage = sessionStorage.getItem('boosty-return-page:' + state.user.id) || 'home'; } catch {}
    }
  }
  if (!showPost) closePostView();
  if (previous === 'settings' && page !== 'settings') {
    resetProfileForm();
  }
  state.page = page;
  setSidebarMenu(page === 'settings');
  if ((location.hash === '#library' && page !== 'library') ||
      (location.hash === '#settingsProfile' && page !== 'settings')) history.replaceState(null, '', location.pathname + location.search);
  try {
    sessionStorage.setItem('boosty-page:' + state.user.id, page);
    if (page !== 'settings') sessionStorage.setItem('boosty-return-page:' + state.user.id, page);
  } catch {
    // Navigation works even without session storage.
  }
  document.querySelectorAll('.page').forEach(node => node.classList.toggle('active', node.id === `page-${page}`));
  buttons.forEach(node => {
    node.classList.toggle('active', node === button);
    if (node === button) node.setAttribute('aria-current', 'page');
    else node.removeAttribute('aria-current');
  });
  const menuWasOpen = $('sidebar').classList.contains('open');
  toggleSidebar(false);

  if (focus && (page !== previous || menuWasOpen)) {
    const title = panel.querySelector('.page-heading h1');
    title.tabIndex = -1;
    title.focus({preventScroll:true});
    if (title.getBoundingClientRect().top < document.querySelector('.topbar').getBoundingClientRect().bottom) {
      title.scrollIntoView({block:'start'});
    }
  }
  if (page === 'home') syncHomeFeed();
  if (page === 'downloads') { renderDownloadCenter(); refreshJobs(); }
  if (page !== previous) scheduleJobsPoll();
  if (page === 'library') { refreshLibraryCatalog(); loadAuthors(); refreshTrash(); }
  if (page === 'shared') refreshShared();
  if (page === 'settings' && previous !== page) resetProfileForm();
  if (page === 'settings') {
    showSettings(settingsSection || legacySection || activeSettings);
    if (state.user?.admin && !currentPolicy) loadAdminPanel();
  }
  return true;
}
function jobState(j){if(j.state==='failed'&&(j.error==='ожидающее задание приостановлено пользователем'||String(j.error||'').startsWith('ожидающее задание приостановлено пользователем; не весь прогресс сохранён: ')))return 'На паузе';const states={done:'Готово',partial:'Частично',queued:'В очереди',running:'Загружается',failed:'Ошибка'};return states[j.state]||j.state}
function renderInventory(node, jobs, emptyTitle, emptyHint, {shared = false, compact = false} = {}) {
  const openRows = new Set([...node.querySelectorAll('.job-controls[open]')].map(row => row.dataset.jobId));
  node.replaceChildren();
  if (!jobs.length) {
    node.append(empty(emptyTitle, emptyHint));
    return;
  }
  const head = el('div', 'inventory-head', {'aria-hidden':'true'});
  for (const label of ['Публикация', 'Файлы', 'Состояние', 'Опубликовано', 'Действия']) head.append(text('span', label));
  node.append(head);
  for (const job of jobs) {
    const row = buildJob(job, shared, compact);
    const details = row.querySelector('.job-controls');
    if (details && openRows.has(job.id)) details.open = true;
    node.append(row);
  }
}
function buildJob(job, shared, compact) {
  const row = el('article', 'job-item inventory-row');
  const identity = el('div', 'job-identity');
  identity.append(el('span', 'glyph post', {'aria-hidden':'true'}));
  const name = el('div', 'job-main');
  name.append(text('div', job.title || job.url, 'job-title'));
  name.append(text('div', shared ? `${job.author} · от ${job.ownerName}` : job.author, 'job-sub'));
  if (job.sharedForAll) name.append(text('div', 'Открыт всем участникам', 'job-sub public-archive'));
  if (job.error) name.append(text('div', job.error, 'job-sub error'));
  if (!shared && (job.category || job.tags?.length)) {
    const labels=el('div','archive-labels');
    if(job.category)labels.append(text('span',job.category,'archive-category'));
    for(const tag of job.tags||[])labels.append(text('span','#'+tag,'archive-tag'));
    name.append(labels);
  }
  if (!shared && state.page==='downloads' && downloadMetrics[job.id]) {
    const m=downloadMetrics[job.id];
    name.append(text('div', (m.phase||'Загрузка')+' · '+formatDownloadBytes(m.bytes)+' передано · '+formatDownloadBytes(m.rate)+'/с','job-sub'));
    const f=m.file;
    if(f?.total>0){
      const received=Math.min(f.received,f.total);
      const progress=el('progress','progress',{'aria-label':'Текущий файл'});
      progress.max=f.total;progress.value=received;
      const remaining=f.total-received;
      const eta=m.fileRate>0&&remaining>0?' · примерно '+formatDownloadDuration(Math.ceil(remaining/m.fileRate)):'';
      name.append(progress,text('div','Текущий файл: '+formatDownloadBytes(received)+' / '+formatDownloadBytes(f.total)+' · осталось '+formatDownloadBytes(remaining)+eta,'job-sub'));
    }else if(f?.received>0){
      name.append(text('div','Текущий файл: '+formatDownloadBytes(f.received)+' · общий размер неизвестен','job-sub'));
    }
    const elapsed=Math.max(0,Math.floor((Date.now()-Date.parse(m.started))/1000));
    if(Number.isFinite(elapsed))name.append(text('div','Прошло: '+formatDownloadDuration(elapsed),'job-sub'));
  }
  identity.append(name);

  const fileCount = el('div', 'job-files');
  fileCount.append(text('span', 'Файлы', 'mobile-label'), text('span', `${job.doneFiles} / ${job.totalFiles}`));
  if (['running', 'queued'].includes(job.state)) {
    const progress = el('progress', 'progress', {'aria-label':'Ход загрузки'});
    if (job.totalFiles > 0) {
      progress.max = job.totalFiles;
      progress.value = job.doneFiles;
    }
    fileCount.append(progress);
    if (job.totalFiles > 0) fileCount.append(text('small', Math.floor(100 * job.doneFiles / job.totalFiles) + '% · осталось файлов: ' + Math.max(0, job.totalFiles-job.doneFiles)));
  }
  const date = el('div', 'job-date');
  date.append(text('span', 'Опубликовано', 'mobile-label'));
  date.append(text('span', feedDate(job.publishTime) || 'Дата неизвестна', 'small'));
  const actions = el('div', 'inventory-actions');
  const archived = ['done', 'partial'].includes(job.state);
  if (!shared && ['queued','running'].includes(job.state)) actions.append(libraryAction('Остановить', () => stopDownload(job.id)));
  const path = encodeURIComponent(job.id);
  if (archived) {
    const link = safeLink('Открыть', `/library/${path}/index.html`);
    link.title = 'Открыть копию';
    actions.append(link);
  }

  if (!compact) {
    const controls = el('div', 'row-menu');
    if (archived) {
      controls.append(safeLink('Скачать ZIP', `/api/jobs/${path}/zip`, true));
      controls.append(safeLink('Текст TXT', `/api/jobs/${path}/text?format=txt`, true));
      controls.append(safeLink('Текст Markdown', `/api/jobs/${path}/text?format=md`, true));
    }
    if (!shared && permissionValue('createArchives') && (archived || job.state === 'failed')) {
      controls.append(libraryAction('Обновить копию', async () => {
        try {
          await api(`/api/jobs/${path}/retry`, {method:'POST'});
          toast('Задача добавлена в очередь');
          refreshJobs();
        } catch (error) { toast(error.message, true); }
      }));
    }
    if (!shared && !['queued','running'].includes(job.state)) {
      controls.append(libraryAction('Категория и теги',()=>openArchiveLabels(job)));
    }
    if (!shared && archived) {
      controls.append(libraryAction('Проверить файлы', () => verifyArchiveUI(job)));
      controls.append(libraryAction('История версий', () => openRevisionsDialog(job)));
      if (permissionValue('shareDirect') || permissionValue('sharePublic')) {
        controls.append(libraryAction('Поделиться', () => openShareDialog(job)));
      }
    }
    if (!shared && permissionValue('deleteArchives') && !['queued', 'running'].includes(job.state)) {
      controls.append(libraryAction('Удалить', () => deleteArchivedPost(job), 'delete'));
    }
    if (job.requiredTier || (job.subscription && !shared)) {
      const access = el('div', 'row-access');
      if (job.requiredTier) {
        const tier = job.requiredTier.tierName || 'уровень не указан';
        const purchase = job.requiredTier.singlePurchase ? ' · доступна отдельная покупка' : '';
        access.append(text('p', 'Доступ к посту: ' + tier + purchase));
      }
      if (job.subscription && !shared) {
        const sub = job.subscription;
        const level = sub.level || (sub.paid ? 'Платная · уровень не указан' : 'Бесплатная');
        const id = sub.levelId ? ' · ID ' + sub.levelId : '';
        access.append(text('p', 'Подписка при выгрузке: ' + level + id + (sub.paused ? ' · приостановлена' : '')));
      }
      controls.append(access);
    }
    if (controls.children.length) {
      const details = el('details', 'job-controls', {'data-job-id':job.id});
      const trigger = el('summary', 'icon-btn', {'aria-label':'Действия для публикации'});
      trigger.append(glyph('more'));
      details.append(trigger, controls);
      actions.append(details);
    }
  }
  const label=job.state==='failed'&&job.error==='загрузка остановлена пользователем'?'Остановлено':jobState(job);
  row.append(identity, fileCount, text('span', label, `status-badge ${job.state}`), date, actions);
  return row;
}
function jobsPollDelay(page,active,failures=0){
  if(!['library','downloads'].includes(page))return 0;
  const normal=page==='downloads'?(active?3000:15000):(active?15000:30000);
  return Math.min(60000,normal*Math.pow(2,Math.min(failures,4)));
}
function scheduleJobsPoll(){
  clearTimeout(jobsPollTimer);jobsPollTimer=0;
  if(!state.user||document.visibilityState!=='visible')return;
  const active=state.jobs.some(j=>['queued','running'].includes(j.state))||activeDownloadImports>0;
  const delay=jobsPollDelay(state.page,active,jobsPollFailures);
  if(delay)jobsPollTimer=setTimeout(()=>{jobsPollTimer=0;refreshJobs({poll:true})},delay);
}
function refreshJobs({poll = false} = {}) {
  if (!state.user || jobsRequest) return jobsRequest;
  const user = state.user;
  clearTimeout(jobsPollTimer);jobsPollTimer=0;
  const request = (async () => {
    try {
      if(jobsETagOwner!==user.id){jobsETag='';jobsETagOwner=user.id}
      const snapshot=await api('/api/jobs',{signal:AbortSignal.timeout(12000),headers:jobsETag?{'If-None-Match':jobsETag}:{}},true);
      if (state.user?.id !== user.id) return;
      const jobs=snapshot.unchanged?state.jobs:snapshot.jobs;
      if(!Array.isArray(jobs))throw new Error('Некорректный список заданий');
      const changed=!snapshot.unchanged&&(snapshot.etag?jobsETag!==snapshot.etag:JSON.stringify(jobs)!==JSON.stringify(state.jobs));
      jobsETag=snapshot.etag||'';
      state.jobs=jobs;downloadJobsOK=true;jobsPollFailures=0;
      if(changed)refreshOwnStorage();
      if (state.page === 'downloads') {
        await refreshDownloadMetrics(jobs,{force:!poll,owner:user.id});
        if(state.user?.id!==user.id)return;
        if(state.page==='downloads')renderDownloadCenter();
      }
      if(state.page==='library'&&(changed||!poll)){
        await Promise.all([refreshLibraryCatalog(),loadAuthors()]);
      }
    } catch (error) {
      if(state.user?.id!==user.id)return;
      downloadJobsOK=false;jobsPollFailures++;
      if(state.page==='downloads')$('downloadConnectionStatus').textContent='Нет связи · последние полученные данные';
      if(!poll)toast(error.message,true);
    }
  })();
  jobsRequest=request;
  return request.finally(()=>{
    if(jobsRequest===request){jobsRequest=null;scheduleJobsPoll()}
  });
}
async function refreshBoosty() {
  if (!state.user) return;
  const user = state.user;
  const revision = boostyConnectionRevision;
  try {
    const {connected} = await api('/api/auth', {signal:AbortSignal.timeout(12000)});
    if (state.user?.id !== user.id || revision !== boostyConnectionRevision) return;
    if (state.boosty !== connected || state.boostyRevision !== revision) resetHomeFeed();
    state.boosty = connected;
    state.boostyRevision = revision;
    state.boostyError = '';
    if (!connected) boostyVerifiedOwner = '';
    const verified = connected && boostyVerifiedOwner === user.id;
    $('connectionText').textContent = verified ? 'Аккаунт Boosty подключён' : connected ? 'Данные подключения сохранены' : 'Подключите аккаунт Boosty';
    $('connectionDetail').textContent = verified ? 'Доступ подтверждён. Можно открывать доступные публикации.' : connected ? 'Нажмите «Проверить подключение», чтобы подтвердить доступ к Boosty.' : 'Для закрытых публикаций нужен аккаунт с подпиской.';
    $('checkBoosty').hidden = !connected;
    $('disconnectBoosty').hidden = !connected || !permissionValue('connectBoosty');
    $('openBoostyEntry').hidden = !permissionValue('connectBoosty');
    $('openBoostyEntry').textContent = connected ? 'Обновить подключение' : 'Подключить';
    renderSettingsOverview();
    syncHomeFeed();
  } catch (error) {
    if (state.user?.id !== user.id || revision !== boostyConnectionRevision) return;
    state.boostyError = error.message;
    renderSettingsOverview();
    syncHomeFeed();
    if (isSettingsSection('boosty')) $('boostyCheckStatus').textContent = error.message;
  }
}
function urlParams(url){return encodeURIComponent(url)}
function streamUrl(url,index,inline=false,quality=''){return `/api/stream?url=${urlParams(url)}&index=${index}${inline?'&inline=1':''}${quality?'&quality='+encodeURIComponent(quality):''}`}
function previewImageURL(url, index) {
  return streamUrl(url, index, true) + '&preview=1';
}

function renderPostVideo(post, media, download) {
  const root = el('div', 'video-player', {'data-video-index':media.index});
  root.dataset.watchKey = `boosty-watch:${state.user.id}:${post.author}:${post.postId}:${media.index}`;
  const video = el('video', '', {controls:'', playsinline:'', preload:'none',
    'aria-label':media.title || 'Видео'});
  if (media.preview) video.poster = previewImageURL(post.source, media.index);
  root.append(video);
  const toolbar = el('div', 'video-toolbar');
  const qualities = Array.isArray(media.qualities) ? media.qualities : [];
  const playlist = media.hls ? streamUrl(post.source, media.index, true) + '&playlist=1' : '';
  if (playlist) root.dataset.videoHls = playlist;
  if (qualities.length) {
    const label = text('label', 'Качество', 'video-setting');
    const select = el('select', '', {'aria-label':'Качество видео', 'data-video-quality':''});
    for (const quality of qualities) {
      const option = text('option', videoQualityLabels[quality] || quality);
      option.value = streamUrl(post.source, media.index, true, quality);
      select.append(option);
    }
    if (playlist) {
      const automatic = text('option', 'Авто (HLS)');
      automatic.value = playlist;
      select.append(automatic);
    }
    label.append(select);
    toolbar.append(label);
  }
  const speedLabel = text('label', 'Скорость', 'video-setting');
  const speed = el('select', '', {'aria-label':'Скорость видео', 'data-video-rate':''});
  for (const value of [.5, .75, 1, 1.25, 1.5, 1.75, 2]) {
    const option = text('option', value === 1 ? 'Обычная' : value + '×');
    option.value = value;
    option.selected = value === 1;
    speed.append(option);
  }
  speedLabel.append(speed);
  toolbar.append(speedLabel, download);
  root.append(toolbar);
  const warning = text('p', 'Видео не воспроизводится. Попробуйте другое качество или скачайте файл.', 'error small');
  warning.dataset.videoError = '';
  warning.hidden = true;
  root.append(warning);
  if (media.chapters?.length) {
    const chapters = el('details', 'video-chapters', {open:''});
    chapters.append(text('summary', 'Таймкоды'));
    const list = el('div', 'video-chapter-list');
    for (const chapter of media.chapters) {
      const button = el('button', 'video-chapter', {type:'button',
        'data-seek-index':media.index, 'data-seek-time':chapter.seconds});
      button.append(text('span', formatVideoTime(chapter.seconds), 'video-time'));
      if (chapter.title) button.append(text('span', chapter.title));
      list.append(button);
    }
    chapters.append(list);
    root.append(chapters);
  }
  video.src = qualities.length || !playlist
    ? streamUrl(post.source, media.index, true, qualities[0]) : playlist;
  bindVideoPlayer(root);
  return root;
}

function renderMedia(post, media) {
  const wrap = el('div', 'post-media');
  const names = {ok_video:'Видео', audio_file:'Аудио', image:'Изображение', file:'Файл'};
  wrap.append(text('strong', media.title || names[media.type] || 'Медиа', 'media-title'));
  if (!permissionValue('streamMedia')) {
    if (media.type === 'ok_video') wrap.append(text('p', 'Воспроизведение отключено в настройках доступа.', 'muted small'));
    return wrap;
  }
  const download = safeLink('Скачать на компьютер', streamUrl(post.source, media.index), true);
  download.prepend(glyph('download'));
  if (media.type === 'ok_video') {
    wrap.classList.add('post-video');
    wrap.append(renderPostVideo(post, media, download));
    return wrap;
  }
  if (media.type === 'audio_file') {
    wrap.append(el('audio', '', {controls:'', preload:'none', src:streamUrl(post.source, media.index, true)}));
  } else if (media.type === 'image') {
    wrap.append(el('img', '', {loading:'lazy', src:streamUrl(post.source, media.index, true), alt:media.title || 'Изображение'}));
  }
  const actions = el('div', 'media-tools');
  actions.append(download);
  wrap.append(actions);
  return wrap;
}

function closePostView() {
  if ($('postViewer').hidden) return;
  postRequest++;
  commentsRequest++;
  state.post = null;
  $('postViewer').hidden = true;
  $('postBlocks').replaceChildren();
  $('commentsArea').replaceChildren();
  $('browseListing').hidden = false;
  postReturnFocus = null;
}

async function openPost(url) {
  if (!url) throw new Error('Укажите ссылку на публикацию');
  if (!permissionValue('browsePosts')) return;
  const request = ++postRequest;
  if ($('postViewer').hidden) {
    postReturnPage = state.page;
    postReturnFocus = document.activeElement;
  }
  state.post = null;
  nav('browse', {focus:false, showPost:true});
  $('postBackLabel').textContent = {home:'К ленте', downloads:'К загрузкам'}[postReturnPage] || 'К публикациям';
  $('browseListing').hidden = true;
  $('postViewer').hidden = false;
  $('postAvatar').replaceChildren();
  $('postTitle').textContent = 'Загрузка публикации…';
  $('postTitle').focus({preventScroll:true});
  $('postViewer').scrollIntoView({block:'start'});
  $('postAuthor').textContent = '';
  $('postMeta').textContent = '';
  $('postBlocks').replaceChildren();
  $('commentsArea').replaceChildren();
  $('loadComments').hidden = true;
  $('loadComments').disabled = false;
  $('commentsArea').removeAttribute('aria-busy');
  $('openOriginal').hidden = true;
  $('startArchive').hidden = true;
  $('postExport').hidden = true;
  $('postExport').open = false;
  let p;
  try { p = await api('/api/post?url=' + urlParams(url)); }
  catch (error) {
    if (request !== postRequest) return;
    $('postTitle').textContent = 'Публикация не открылась';
    $('postBlocks').append(text('p', error.message, 'error'));
    return;
  }
  if (request !== postRequest) return;
  state.post = p;
  $('openOriginal').hidden = false;
  $('loadComments').hidden = !p.hasAccess;
  $('startArchive').hidden = !p.hasAccess || !permissionValue('createArchives');
  $('postTitle').textContent = p.title || 'Без названия';
  $('postAuthor').textContent = p.author;
  renderAuthorAvatar($('postAvatar'), p.author, p.avatar);
  $('postMeta').textContent = [feedDate(p.publishTime), p.hasAccess ? '' : 'Доступ ограничен подпиской'].filter(Boolean).join(' · ');
  $('openOriginal').onclick = () => window.open(p.source, '_blank', 'noopener,noreferrer');
  if (!p.hasAccess) {
    $('postBlocks').append(empty('Требуется доступ Boosty', 'Подключите аккаунт с подпиской на автора, чтобы прочитать закрытый пост.'));
    return;
  }
  $('postExport').hidden = false;
  for (const block of p.blocks || []) {
    if (['text','header','list','link'].includes(block.type)) {
      if (!block.text) continue;
      const tag = block.type === 'header' ? 'h2' : block.type === 'list' ? 'li' : 'p';
      const node = text(tag, block.text, 'post-paragraph');
      renderInlineRuns(node, block);
      if (tag === 'li') {
        const list = el('ul');
        list.append(node);
        $('postBlocks').append(list);
      } else $('postBlocks').append(node);
    } else if(block.type==='unsupported') {
      $('postBlocks').append(text('p', 'Неподдерживаемый блок Boosty: исходные данные доступны только в архиве, содержимое не отображено.', 'post-paragraph muted'));
    } else {
      const m = p.media.find(item => item.index === block.index);
      if (m) $('postBlocks').append(renderMedia(p, m));
    }
  }
  if (!p.blocks?.length) $('postBlocks').append(empty('Нет содержимого', 'Публикация может быть ограничена Boosty'));
  if (p.seek) seekPostVideo($('postViewer'), p.seek.index, p.seek.seconds, false)?.scrollIntoView({block:'nearest'});
  loadComments();
}
function showComment(c,depth=0){
  const author=c.author||'Пользователь';
  const d=el('article','comment-item');
  const avatar=text('span',Array.from(author)[0].toUpperCase(),'post-avatar comment-avatar');
  avatar.setAttribute('aria-hidden','true');
  const content=el('div','comment-content');
  content.append(text('strong',author,'comment-author'));
  if(c.text){const body=text('p',c.text,'comment-text');renderInlineRuns(body,c);content.append(body)}
  if(c.createdAt){const dt=Number(c.createdAt)>1e12?Number(c.createdAt):Number(c.createdAt)*1000;content.append(text('small',new Date(dt).toLocaleString('ru-RU')))}
  d.append(avatar,content);
  if(c.replies?.length){
    const wrap=el('div','comment-nested');
    if(depth>=3)wrap.classList.add('comment-flat');
    c.replies.forEach(ch=>wrap.append(showComment(ch,depth+1)));
    d.append(wrap);
  }
  return d;
}
let commentsRequest=0;
async function loadComments(){
  const p=state.post;if(!p||!p.hasAccess)return;
  const request=++commentsRequest,area=$('commentsArea'),button=$('loadComments');
  button.disabled=true;
  area.setAttribute('aria-busy','true');
  area.replaceChildren(text('p','Загружаем комментарии…','muted'));
  try{
    const r=await api('/api/comments?url='+urlParams(p.source));
    if(state.post!==p||request!==commentsRequest)return;
    area.replaceChildren(text('h3','Комментарии · '+r.received));
    if(r.partial)area.append(text('p',r.reason||'Boosty не подтвердил полноту ответов','comment-notice muted'));
    if(!r.comments?.length)area.append(empty('Комментариев пока нет'));
    else r.comments.forEach(c=>area.append(showComment(c)));
  }catch(e){if(state.post===p&&request===commentsRequest)area.replaceChildren(text('p',e.message,'error'))}
  finally{if(state.post===p&&request===commentsRequest){button.disabled=false;area.removeAttribute('aria-busy')}}
}
async function loadFeed(reset = false, batchScan = false) {
  if (batchScanBusy && !batchScan) return false;
  const author = reset ? $('feedAuthor').value.trim() : state.feedAuthor;
  const more = $('feedMore');
  if (!author || (!reset && (!state.nextOffset || more.disabled))) return false;

  const request = ++feedRequest;
  const target = $('feedResults');
  const status = $('feedStatus');
  if (reset) {
    target.replaceChildren();
    feedSelection.clear();
    updateBatchSelection();
    state.feedAuthor = '';
    state.nextOffset = '';
    $('pinFeedAuthor').hidden = true;
    more.hidden = true;
  }
  more.disabled = true;
  const query = new URLSearchParams({author});
  if (state.nextOffset) query.set('offset', state.nextOffset);
  status.textContent = 'Загружаем публикации…';

  try {
    const result = await api('/api/feed?' + query);
    if (request !== feedRequest) return false;
    state.nextOffset = result.hasMore ? result.nextOffset || '' : '';
    more.hidden = !state.nextOffset;
    status.textContent = '';
    if (reset) {
      state.feedAuthor = author;
      loadAuthors();
    }
    if (!result.posts?.length && !target.children.length) {
      target.append(empty('Публикации не найдены', 'Проверьте имя автора Boosty.'));
    }
    const shown = new Set(Array.from(target.children, row => row.dataset.postUrl));
    for (const post of result.posts || []) {
      if (typeof post.url !== 'string' || shown.has(post.url)) continue;
      shown.add(post.url);
      const position = Array.from(target.children).find(row =>
        row.dataset.postUrl && newestFeedFirst(post, {url:row.dataset.postUrl, publishTime:Number(row.dataset.publishTime)}) < 0);
      const item = feedCard(post, {blog:author, avatar:result.avatar});
      const wrap = el('div','feed-selectable');
      wrap.dataset.postUrl = post.url;
      wrap.dataset.publishTime = post.publishTime || 0;
      if(post.hasAccess && permissionValue('createArchives')) {
        const check = el('input','',{type:'checkbox','aria-label':'Выбрать '+(post.title||'публикацию')});
        check.dataset.batchUrl = post.url;
        check.dataset.batchTime = String(post.publishTime);
        check.checked = feedSelection.has(post.url);
        check.onchange = () => {if(check.checked)feedSelection.set(post.url, true);else feedSelection.delete(post.url);updateBatchSelection()};
        wrap.append(check);
      }
      wrap.append(item);target.insertBefore(wrap, position || null);
    }
    return true;
  } catch (error) {
    if (request === feedRequest) status.textContent = error.message;
    return false;
  } finally {
    if (request === feedRequest) more.disabled = false;
  }
}
function showArchiveDialog() {if(!permissionValue('createArchives')){toast('Архивация отключена администратором',true);return}if(!state.post||!state.post.hasAccess){toast('Сначала откройте доступную публикацию',true);return}for(const key of optionNames){const source=$('option'+key),target=$('archive'+key);target.checked=source.checked}$('archiveDialogTitle').textContent='Сохранить «'+(state.post.title||'публикацию')+'»';renderArchiveMediaSelection();openDialog('archiveDialog')}
async function submitArchive(){const url=state.post?.source;if(!url)return;const button=$('confirmArchive');button.disabled=true;try{const body={url,includeComments:$('archiveComments').checked,includeFiles:$('archiveFiles').checked,includeVideos:$('archiveVideo').checked,includeAudio:$('archiveAudio').checked,autoSync:$('archiveSync').checked,excludedMedia:[...$('archiveMediaSelection').querySelectorAll('input[data-media-key]')].filter(n=>!n.checked).map(n=>n.dataset.mediaKey)};const result=await api('/api/jobs',{method:'POST',body});$('archiveDialog').close();toast(['queued','running'].includes(result.state)?'Публикация в очереди загрузки':'Публикация уже в медиатеке. Настройки существующей копии не изменены.');openLibrary('');refreshJobs()}catch(e){toast(e.message,true)}finally{button.disabled=false}}
function resetBoostyEntry() {
  $('copyBoostyAddressLabel').textContent = 'Скопировать код';
  $('copyBoostyAddressIcon').setAttribute('d', 'M8 8h12v12H8zM16 8V4H4v12h4');
  $('copyBoostyAddressStatus').hidden = true;
  $('copyBoostyAddressStatus').textContent = '';
  $('boostyLoginValue').value = '';
  $('boostyLoginValue').type = 'password';
  $('showBoostyValue').textContent = 'Показать';
  $('showBoostyValue').setAttribute('aria-pressed', 'false');
  $('boostyFeedback').textContent = '';
  $('boostyLoginStatus').textContent = '';
  $('boostySupportCopyStatus').textContent = '';
  $('boostyNoKey').open = false;
}
// Interpret only a key explicitly supplied by the user. Never access
// third-party browser storage or transfer an imported cookie collection.
function suppliedBoostyKey(input) {
  const value = input.trim();
  if (!value) throw new Error('Вставьте готовый ключ подключения.');
  if (value.length > 65536) throw new Error('Ключ слишком длинный.');
  let data;
  if (value.startsWith('{')) {
    try { data = JSON.parse(value); } catch { throw new Error('Неверный формат ключа.'); }
  } else {
    try {
      const decoded = new TextDecoder().decode(Uint8Array.from(atob(value), c => c.charCodeAt(0)));
      if (decoded.trim().startsWith('{')) data = JSON.parse(decoded);
    } catch { /* A plain supplied access key is also supported. */ }
  }
  if (data !== undefined && (!data || typeof data !== 'object' || Array.isArray(data))) throw new Error('Неверный формат ключа.');
  const raw = data ? (data.accessToken || data.authorization) : value;
  if (typeof raw !== 'string') throw new Error('В ключе отсутствуют данные доступа.');
  const accessToken = raw.trim().replace(/^Bearer\s+/i, '');
  if (!accessToken || accessToken.length > 16384 || /\s/.test(accessToken)) throw new Error('Неверный формат ключа доступа.');
  if (data?.expires_in && Number(data.expires_in) <= Date.now()) throw new Error('Срок действия ключа истёк. Нужен новый ключ.');
  const refreshToken = typeof data?.refreshToken === 'string' ? data.refreshToken.trim() : '';
  const deviceId = typeof data?.deviceId === 'string' ? data.deviceId.trim() : '';
  return {method:'verified', accessToken, refreshToken, deviceId};
}
async function copyBoostyAddress() {
  const button = $('copyBoostyAddress');
  const status = $('copyBoostyAddressStatus');
  button.disabled = true;
  status.hidden = true;
  try {
    await navigator.clipboard.writeText('function getDecodedCookie(o){const e=document.cookie.split(/";/"),t={/"%22/":/'/"/',/"%3A/":/":/",/"%2C/":/",/",/"%7B/":/"{/",/"%7D/":/"}/"};for(let n of e){const[e,i]=n.trim().split(/"=/");if(e===o&&i){let o=i;return Object.entries(t).forEach((([e,t])=>{o=o.replaceAll(e,t)})),o}}return null}if(/"boosty.to/"===window.location.hostname){const o=getDecodedCookie(/"auth/");if(o){const e=JSON.parse(o),t={authorization:e.accessToken,expires_in:e.expiresAt,full_cookie:`${document.cookie}`};console.group(/"You token here/"),console.log(`\nJust copy this text:\n\n        ${btoa(JSON.stringify(t))}\n        `),console.groupEnd(),console.log(/"Do not give this token to anyone/")}else console.warn(/"Authorization data could not be found. Are you sure you are logged in?/")}else console.warn(/"There is/",window.location.hostname,/", not boosty.to =)/");');
    if (!$('boostyEntryDialog').open) return;
    $('copyBoostyAddressLabel').textContent = 'Скопировано';
    $('copyBoostyAddressIcon').setAttribute('d', 'm5 12 4 4L19 6');
  } catch {
    $('copyBoostyAddressLabel').textContent = 'Скопировать скрипт';
    $('copyBoostyAddressIcon').setAttribute('d', 'M8 8h12v12H8zM16 8V4H4v12h4');
    status.textContent = 'Не удалось скопировать скрипт. Повторите попытку.';
    status.hidden = false;
  } finally {
    button.disabled = false;
  }
}
async function copyBoostySupportRequest() {
  const request = 'Здравствуйте! Можно ли выдать ограниченный ключ доступа или подключить стороннее приложение к моему аккаунту Boosty для работы с доступными мне публикациями? Подскажите официальный порядок подключения.';
  const status = $('boostySupportCopyStatus');
  try {
    await navigator.clipboard.writeText(request);
    status.textContent = 'Вопрос скопирован. Отправьте его поддержке Boosty.';
  } catch {
    status.textContent = request;
  }
}
async function pasteBoostyValue() {
  const field = $('boostyLoginValue');
  try {
    field.value = await navigator.clipboard.readText();
    $('boostyFeedback').textContent = '';
  } catch {
    $('boostyFeedback').textContent = 'Нажмите Ctrl+V (Cmd+V на Mac) или выберите «Вставить» в поле.';
  }
  field.focus();
}
async function connectBoostyValue() {
  if (!permissionValue('connectBoosty') || boostyConnectionBusy) return;
  const ids = ['connectBoostyValue','pasteBoostyValue','showBoostyValue','closeBoostyEntry','boostyLoginValue'];
  const controls = ids.map($);
  const error = $('boostyFeedback'), status = $('boostyLoginStatus');
  error.textContent = ''; status.textContent = '';
  boostyConnectionBusy = true;
  controls.forEach(node => node.disabled = true);
  try {
    const body = suppliedBoostyKey($('boostyLoginValue').value);
    status.textContent = 'Проверяем доступ к Boosty…';
    await api('/api/auth', {method:'POST', body, signal:AbortSignal.timeout(35000)});
    ++boostyConnectionRevision;
    boostyVerifiedOwner = state.user.id;
    $('boostyEntryDialog').close();
    await refreshBoosty();
    $('boostyCheckStatus').textContent = 'Подключение подтверждено.';
    $('connectionText').textContent = 'Аккаунт Boosty подключён';
    $('connectionDetail').textContent = 'Доступ подтверждён. Можно открывать доступные публикации.';
    toast('Аккаунт Boosty подключён');
  } catch (e) {
    error.textContent = e.message;
  } finally {
    boostyConnectionBusy = false;
    status.textContent = '';
    controls.forEach(node => node.disabled = false);
    $('connectBoostyValue').disabled = !permissionValue('connectBoosty');
  }
}
async function checkBoostyConnection() {
  const button = $('checkBoosty'), status = $('boostyCheckStatus');
  const revision = boostyConnectionRevision;
  button.disabled = true;
  status.textContent = 'Проверяем доступ к Boosty…';
  try {
    await api('/api/auth/check', {method:'POST', signal:AbortSignal.timeout(35000)});
    if (revision !== boostyConnectionRevision) return;
    boostyVerifiedOwner = state.user.id;
    status.textContent = 'Подключение подтверждено: Boosty ответил на запрос.';
    $('connectionText').textContent = 'Аккаунт Boosty подключён';
    $('connectionDetail').textContent = 'Доступ подтверждён. Можно открывать доступные публикации.';
  } catch (error) {
    if (revision !== boostyConnectionRevision) return;
    boostyVerifiedOwner = '';
    status.textContent = error.message;
    await refreshBoosty();
  } finally {
    button.disabled = false;
  }
}

function resetProfileForm() {
  $('profileForm').reset();
  if (!state.user) return;
  $('profileUsername').value = state.user.username;
  $('profileRole').textContent = state.user.admin ? 'Администратор' : 'Участник';
  $('profileError').textContent = '';
  $('profileStatus').textContent = '';
}
async function saveProfile(event) {
  event.preventDefault();
  const error = $('profileError'), status = $('profileStatus'), button = $('profileSave');
  error.textContent = ''; status.textContent = '';
  const username = $('profileUsername').value.trim();
  const currentPassword = $('profileCurrentPassword').value;
  const newPassword = $('profileNewPassword').value;
  if (newPassword !== $('profileConfirmPassword').value) {
    error.textContent = 'Новые пароли не совпадают.'; return;
  }
  if (username === state.user.username && !newPassword) {
    error.textContent = 'Измените логин или введите новый пароль.'; return;
  }
  button.disabled = true;
  try {
    const updated = await api('/api/account/profile', {method:'PUT',body:{username,currentPassword,newPassword}});
    state.user = {...state.user, ...updated};
    $('userName').textContent = state.user.username;
    $('userInitial').textContent = state.user.username.slice(0,1).toUpperCase();
    resetProfileForm();
    status.textContent = 'Изменения сохранены. Остальные сеансы завершены.';
    toast('Профиль обновлён');
  } catch (e) {
    error.textContent = e.status === 401 ? 'Сеанс завершён. Войдите снова.' : e.message;
  } finally {
    $('profileCurrentPassword').value = '';
    $('profileNewPassword').value = '';
    $('profileConfirmPassword').value = '';
    button.disabled = false;
  }
}

function events(){
 $('profileForm').addEventListener('submit', saveProfile);
 $('openMyProfile').onclick=event=>{
   if(event.ctrlKey || event.metaKey || event.shiftKey || event.altKey || event.button!==0)return;
   event.preventDefault();
   if(!nav('settings',{focus:false}))return;
   showSettings('profile');
   const title=$('profileTitle');
   title.focus({preventScroll:true});
   title.scrollIntoView({block:'nearest'});
 };
 $('logout').onclick=async()=>{
   try { await api('/api/account/logout', {method:'POST'}); }
   catch (error) { toast(error.message, true); return; }
   // Reinitialize the interface after ending the session.
   window.location.reload();
 };
 $('mobileMenu').onclick = () => toggleSidebar(true);
 function closeMobileMenu() {
   toggleSidebar(false);
   (sidebarReturnFocus || $('mobileMenu')).focus();
 }
 $('closeSidebar').onclick = closeMobileMenu;
 $('sidebarBackdrop').onclick = closeMobileMenu;
 matchMedia('(max-width: 760px)').addEventListener('change', ()=>toggleSidebar(false));
 document.addEventListener('keydown', event=>{
   if (document.querySelector('dialog[open]')) return;
   if ($('sidebar').classList.contains('open')) {
     if (event.key === 'Escape') closeMobileMenu();
     if (event.key === 'Tab') {
       const controls = [...$('sidebar').querySelectorAll('button:not([disabled]), input:not([disabled])')]
         .filter(control => control.getClientRects().length);
       const first = controls[0], last = controls.at(-1);
       const boundary = event.shiftKey ? first : last;
       if (document.activeElement === boundary) {
         event.preventDefault();
         (event.shiftKey ? last : first).focus();
       }
     }
     return;
   }
   if (event.key !== 'Escape') return;
   for (const details of document.querySelectorAll('.job-controls[open]')) {
     details.open = false;
     if (details.contains(document.activeElement)) details.querySelector('summary').focus();
   }
 });
 for(const dialog of document.querySelectorAll('dialog')){
   dialog.addEventListener('close', ()=>{
     if(!dialog.open && dialog.contains($('toast'))) document.body.append($('toast'));
   });
   dialog.addEventListener('click', event=>{
     if(event.target!==dialog)return;
     if(dialog.id==='boostyEntryDialog' && boostyConnectionBusy)return;
     const bounds=dialog.getBoundingClientRect();
     if(event.clientX<bounds.left||event.clientX>bounds.right||event.clientY<bounds.top||event.clientY>bounds.bottom)dialog.close();
   });
 }
 for(const b of document.querySelectorAll('[data-page]'))b.onclick=()=>nav(b.dataset.page);
 for(const b of document.querySelectorAll('[data-go]'))b.onclick=()=>{
   if(b.dataset.libraryFilter!==undefined)openLibrary(b.dataset.libraryFilter);
   else nav(b.dataset.go);
 };
 $('updateNotice').onclick=()=>{
   nav('settings');
   showSettings('updates');
   const heading = $('updatesTitle');
   heading.focus({preventScroll:true});
   heading.scrollIntoView({block:'nearest'});
   confirmAdminUpdate('apply');
 };
 $('closePostEntry').onclick=()=>$('postEntryDialog').close();
 $('openForm').addEventListener('submit', async event=>{
   event.preventDefault();
   $('postEntryDialog').close();
   $('downloadAddPost').focus();
   try { await openPost($('postUrl').value.trim()); }
   catch(error) { toast(error.message, true); }
 });
 document.addEventListener('click', event=>{
   for (const details of document.querySelectorAll('.job-controls[open]')) {
     if (!details.contains(event.target) && !event.target.closest?.('dialog')) details.open = false;
   }
 });

 $('feedForm').addEventListener('submit', event => {
   event.preventDefault();
   loadFeed(true);
 });
 $('feedMore').onclick = () => loadFeed();
 $('batchSelect').onclick = selectFeedRange;
 $('batchSearch').onclick = scanFeedDateRange;
 $('batchQueue').onclick = queueSelectedPosts;
 $('refreshDownloadCenter').onclick = () => refreshJobs();
 $('stopDownloadQueue').onclick = () => stopDownload('');
 $('stopLibraryDownloads').onclick = () => stopDownload('');
 $('syncLibrary').onclick = () => synchronizeArchives($('archiveAuthorFilter').value);
 $('syncAllAuthors').onclick = () => synchronizeArchives('');
 $('enableAllSync').onclick = () => changeSyncSchedule('',true);
 $('disableAllSync').onclick = () => changeSyncSchedule('',false);
 downloadCenterEvents();
 $('exportPostText').onclick = () => exportCurrentPost(false);
 $('exportPostMarkdown').onclick = () => exportCurrentPost(true);
 $('exportAuthorMedia').onclick = () => {if($('archiveAuthorFilter').value)openDialog('authorMediaDialog')};
 $('mergeClose').onclick = () => $('authorMediaDialog').close();
 $('mergeDownload').onclick = () => {
   const types=[['mergePhotos','image'],['mergeVideos','ok_video'],['mergeAudio','audio_file'],['mergeFiles','file']].filter(([id])=>$(id).checked).map(([,value])=>value);
   const author=$('archiveAuthorFilter').value;
   if(!author||!types.length){toast('Выберите автора и типы файлов',true);return}
   const link=safeLink('ZIP','/api/authors/'+encodeURIComponent(author)+'/media.zip?types='+encodeURIComponent(types.join(',')),true);link.click();$('authorMediaDialog').close();
 };
 $('loadComments').onclick=loadComments;
 $('backToFeed').onclick = () => {
   const previousControl = postReturnFocus;
   nav(postReturnPage, {focus:false});
   const target = previousControl?.getClientRects().length ? previousControl
     : $(`page-${postReturnPage}`).querySelector('.page-heading h1');
   if (target instanceof HTMLHeadingElement) target.tabIndex = -1;
   target.focus({preventScroll:true});
   target.scrollIntoView({block:'nearest'});
 };
 $('startArchive').onclick=showArchiveDialog;
 $('closeArchive').onclick=()=>$('archiveDialog').close();
 $('confirmArchive').onclick=submitArchive;
 $('archiveMediaAll').onclick=()=>selectAllArchiveMedia(true);
 $('archiveMediaNone').onclick=()=>selectAllArchiveMedia(false);
 for(const id of ['archiveFiles','archiveVideo','archiveAudio'])$(id).addEventListener('change',updateArchiveMediaSelection);
 $('refreshJobs').onclick=()=>refreshJobs();
 $('openBoostyEntry').onclick=()=>{
   resetBoostyEntry();
   $('boostyTransportWarning').hidden = location.protocol === 'https:';
   $('boostyPublicBrowse').hidden = !permissionValue('browsePosts');
   openDialog('boostyEntryDialog');
 };
 $('closeBoostyEntry').onclick=()=>$('boostyEntryDialog').close();
 $('boostyEntryDialog').addEventListener('cancel', event=>{if(boostyConnectionBusy)event.preventDefault()});
 $('boostyEntryDialog').addEventListener('close', resetBoostyEntry);
 $('boostyPublicBrowse').onclick=()=>{if(!boostyConnectionBusy){$('boostyEntryDialog').close();nav('home');openFeedSourceSearch()}};
 $('pasteBoostyValue').onclick=pasteBoostyValue;
 $('copyBoostyAddress').onclick=copyBoostyAddress;
 $('copyBoostySupportRequest').onclick=copyBoostySupportRequest;
 $('showBoostyValue').onclick=()=>{
   const field=$('boostyLoginValue'), show=field.type==='password';
   field.type=show?'text':'password';
   $('showBoostyValue').textContent=show?'Скрыть':'Показать';
   $('showBoostyValue').setAttribute('aria-pressed',String(show));
 };
 $('connectBoostyValue').onclick=connectBoostyValue;
 $('checkBoosty').onclick=checkBoostyConnection;
 $('disconnectBoosty').onclick=async()=>{if(!confirm('Отключить аккаунт Boosty? Сохранённые архивы останутся.'))return;try{await api('/api/auth',{method:'DELETE'});++boostyConnectionRevision;boostyVerifiedOwner='';$('boostyCheckStatus').textContent='';refreshBoosty();toast('Boosty отключён')}catch(e){toast(e.message,true)}};
 
 for(const key of optionNames){const control=$('option'+key);const saved=preferenceGet('option'+key);control.checked=saved==='true'||(saved===null&&key!=='Sync');control.onchange=()=>preferenceSet('option'+key,String(control.checked))}
 libraryEvents();
 homeFeedEvents();
 jobEventControls();
 subscriptionEvents();
 adminEvents();
 settingsEvents();
 document.addEventListener('visibilitychange',()=>{
   scheduleJobsPoll();
   if(state.user&&document.visibilityState==='visible'&&['library','downloads'].includes(state.page))refreshJobs({poll:true});
 });
 setInterval(()=>{if(state.user&&document.visibilityState==='visible')refreshOwnStorage()},60000);
}
let startupFailed = false;
function showStartupFailure() {
  startupFailed = true;
  $('appScreen').hidden = true;
  $('sessionScreen').hidden = false;
  $('loginScreen').hidden = true;
  $('sessionLoading').hidden = true;
  $('sessionError').textContent = 'Не удалось запустить интерфейс. Перезагрузите страницу после обновления.';
  $('sessionFailure').hidden = false;
  $('retrySession').onclick = () => location.reload();
}
const appReady = new Promise((resolve, reject) => {
  function prepare() {
    try {
      events();
      if (window.bdStartup && !window.bdStartup.ready()) throw new Error('startup failed');
      resolve();
    } catch (error) {
      showStartupFailure();
      reject(error);
    }
  }
  if (document.readyState === 'loading' || document.readyState === 'interactive') {
    document.addEventListener('DOMContentLoaded', prepare, {once:true});
  } else prepare();
});
appReady.catch(() => {});

$('loginForm').addEventListener('submit', onLogin);
$('togglePassword').onclick = () => setPasswordVisibility($('loginPass').type === 'password');
$('togglePassword').hidden = false;
$('switchAuth').onclick = () => switchAuth(state.authMode === 'login' ? 'register' : 'login');
$('retrySession').onclick = init;
$('submitLogin').disabled = false;
if ($('sessionScreen').hidden) showLogin();
else init();

// The list keeps keyed row elements so refreshes do not replace focus or checkboxes.
const downloadColumns = [
  ['name','Публикация'],['status','Статус'],['progress','Файлы'],['speed','Скорость'],
  ['eta','Осталось (файл)'],['bytes','Текущий файл'],['author','Автор'],['date','Опубликовано'],['priority','Приоритет']
];
const downloadDefaultColumns = ['name','status','progress','speed','eta','bytes','priority'];
let downloadOwner='', downloadVisibleColumns=new Set(downloadDefaultColumns);
let downloadRows=new Map(), downloadSelected=new Set(), downloadPageIDs=[];
let downloadRateHistory=[];
let downloadTrafficHistory=null,downloadTrafficRequest=null;
let downloadBulkBusy=false, downloadDetailID='', downloadDetailTab='general', downloadDetailKey='', downloadDetailSerial=0;
function downloadPrefKey(){return 'download-view:'+state.user?.id}
function loadDownloadView() {
  if(downloadOwner===state.user?.id)return;
  downloadOwner=state.user?.id||'';
  downloadSelected.clear();downloadRows.clear();$('downloadTableBody').replaceChildren();
  downloadRateHistory=[];downloadSamples={};downloadMetrics={};trafficUpdatedAt=0;drawDownloadGraph();downloadTrafficHistory=null;drawDownloadTrafficHistory();
  downloadDetailID='';downloadDetailKey='';downloadDetailSerial++;
  $('downloadDetail').hidden=true;downloadCenterPage=0;
  let pref={};try{pref=JSON.parse(preferenceGet(downloadPrefKey())||'{}')||{}}catch{}
  downloadVisibleColumns=new Set(Array.isArray(pref.columns)?pref.columns.filter(k=>downloadColumns.some(c=>c[0]===k)):downloadDefaultColumns);
  downloadVisibleColumns.add('name');
  $('downloadCompact').checked=pref.compact!==false;
  $('downloadPageSize').value=['20','50','100'].includes(String(pref.pageSize))?String(pref.pageSize):'20';
  $('downloadSearch').value='';$('downloadAuthorFilter').value='';$('downloadCenterFilter').value='active';
  $('downloadSort').value='new';
  drawDownloadHeaders();
}
function saveDownloadView(){
  preferenceSet(downloadPrefKey(),JSON.stringify({columns:[...downloadVisibleColumns],compact:$('downloadCompact').checked,pageSize:$('downloadPageSize').value}));
}
function drawDownloadHeaders(){
  const head=$('downloadTableHead');head.replaceChildren(el('th','download-check-heading',{scope:'col','aria-label':'Выбор'}));
  const options=$('downloadColumns');options.replaceChildren();
  for(const [key,label] of downloadColumns){
    const th=text('th',label);th.scope='col';th.dataset.column=key;head.append(th);
    if(key==='name')continue;
    const line=el('label','check');const input=el('input');input.type='checkbox';input.checked=downloadVisibleColumns.has(key);
    input.onchange=()=>{if(input.checked)downloadVisibleColumns.add(key);else downloadVisibleColumns.delete(key);saveDownloadView();applyDownloadView()};
    line.append(input,document.createTextNode(label));options.append(line);
  }
  applyDownloadView();
}
function applyDownloadView(){
  $('downloadCenterJobs').classList.toggle('download-compact',$('downloadCompact').checked);
  for(const cell of $('downloadCenterJobs').querySelectorAll('[data-column]'))cell.hidden=!downloadVisibleColumns.has(cell.dataset.column);
}
function downloadStatus(j){
  if(j.state==='failed'&&(j.error==='ожидающее задание приостановлено пользователем'||String(j.error||'').startsWith('ожидающее задание приостановлено пользователем; не весь прогресс сохранён: ')))return 'paused';
  return j.state==='failed'&&j.error==='загрузка остановлена пользователем'?'stopped':j.state;
}
function downloadStatusLabel(j){const status=downloadStatus(j);return status==='paused'?'На паузе':status==='stopped'?'Остановлено':jobState(j)}
function downloadPriorityLabel(j){return j.priority===1?'Высокий':j.priority===-1?'Низкий':'Обычный'}
function downloadFileCounts(j){
  const live=j.state==='running'?downloadMetrics[j.id]?.files:null;
  return {done:live?.done??j.doneFiles??0,total:live?.total??j.totalFiles??0};
}
function downloadPercent(j){const {done,total}=downloadFileCounts(j);return total>0?Math.max(0,Math.min(100,Math.floor(done/total*100))):null}
function downloadETA(m){return m?.file?.total>0&&m.fileRate>0&&m.file.received<m.file.total?formatDownloadDuration(Math.ceil((m.file.total-m.file.received)/m.fileRate)):'—'}
function setDownloadText(node,value){value=String(value??'');if(node.textContent!==value)node.textContent=value}
function makeDownloadRow(j){
  const row=el('tr','download-row',{'data-job-id':j.id});
  const checkCell=el('td','download-check-cell');
  const check=el('input');check.type='checkbox';check.setAttribute('aria-label','Выбрать публикацию');
  check.onchange=()=>{if(check.checked)downloadSelected.add(j.id);else downloadSelected.delete(j.id);updateDownloadSelection()};
  checkCell.append(check);row.append(checkCell);
  const cells={};
  for(const [key,label] of downloadColumns){
    const cell=el('td','download-cell',{'data-column':key,'data-label':label});
    cell.hidden=!downloadVisibleColumns.has(key);cells[key]=cell;row.append(cell);
  }
  const name=text('button','','download-name');name.type='button';name.onclick=()=>openDownloadDetail(j.id);
  const subtitle=text('small','','download-subtitle');
  cells.name.append(name,subtitle);
  const meter=el('progress','progress',{'aria-label':'Прогресс по файлам'});meter.max=100;
  const percent=text('small','','download-percent');cells.progress.append(meter,percent);
  const status=text('span','','status-badge');cells.status.append(status);
  row.addEventListener('contextmenu',event=>{if(event.target.closest('button,input,a'))return;event.preventDefault();openDownloadDetail(j.id);$('downloadDetail').scrollIntoView({block:'nearest'})});
  return {row,check,cells,name,subtitle,meter,percent,status};
}
function updateDownloadRow(item,j){
  const m=downloadMetrics[j.id];const pct=downloadPercent(j);const f=m?.file;const counts=downloadFileCounts(j);
  setDownloadText(item.name,j.title||j.postId||j.url);
  setDownloadText(item.subtitle,j.author+(m?.phase?' · '+m.phase:''));
  item.check.checked=downloadSelected.has(j.id);
  item.check.setAttribute('aria-label','Выбрать '+(j.title||j.postId||j.author));
  item.row.classList.toggle('selected',item.check.checked);
  item.row.classList.toggle('inspected',downloadDetailID===j.id);
  item.status.className='status-badge '+j.state;
  setDownloadText(item.status,downloadStatusLabel(j));
  if(pct===null&&j.state==='running')item.meter.removeAttribute('value');
  else item.meter.value=pct??0;
  setDownloadText(item.percent,(pct===null?'—':pct+'%')+' · '+counts.done+' / '+counts.total);
  setDownloadText(item.cells.speed,m?formatDownloadBytes(m.rate)+'/с':'—');
  setDownloadText(item.cells.eta,downloadETA(m));
  setDownloadText(item.cells.bytes,f?.total>0?formatDownloadBytes(f.received)+' / '+formatDownloadBytes(f.total):f?.received>0?formatDownloadBytes(f.received)+' / ?':'—');
  setDownloadText(item.cells.author,j.author);
  setDownloadText(item.cells.priority,downloadPriorityLabel(j));
  setDownloadText(item.cells.date,feedDate(j.publishTime)||'—');
}
function selectedDownloadJobs(){return state.jobs.filter(j=>!j.deletedAt&&downloadSelected.has(j.id))}
function downloadEligible(job,action){
  if(action==='stop')return ['queued','running'].includes(job.state)||downloadStatus(job)==='paused';
  if(action==='pause')return ['queued','running'].includes(job.state);
  if(action==='priority')return permissionValue('createArchives')&&(job.state==='queued'||downloadStatus(job)==='paused');
  if(action==='retry')return permissionValue('createArchives')&&['failed','done','partial'].includes(job.state);
  return permissionValue('deleteArchives')&&!['queued','running'].includes(job.state);
}
function updateDownloadSelection(){
  const selected=selectedDownloadJobs();
  for(const [id,item] of downloadRows){item.check.checked=downloadSelected.has(id);item.check.disabled=downloadBulkBusy;item.row.classList.toggle('selected',item.check.checked)}
  const all=$('downloadSelectPage'), count=downloadPageIDs.filter(id=>downloadSelected.has(id)).length;
  all.checked=downloadPageIDs.length>0&&count===downloadPageIDs.length;
  all.indeterminate=count>0&&count<downloadPageIDs.length;
  all.disabled=downloadBulkBusy||downloadPageIDs.length===0;
  const outside=selected.length-count;
  setDownloadText($('downloadSelectedCount'),'Выбрано: '+selected.length+(outside?' · вне страницы: '+outside:''));
  $('downloadClearSelection').disabled=downloadBulkBusy||selected.length===0;
  $('downloadBulkLabels').disabled=downloadBulkBusy||!selected.length||selected.length>100||selected.some(j=>['queued','running'].includes(j.state));
  for(const [id,action] of [['downloadBulkRetry','retry'],['downloadBulkPause','pause'],['downloadBulkStop','stop'],['downloadBulkDelete','delete']]){
    const button=$(id);button.hidden=action==='retry'?!permissionValue('createArchives'):action==='delete'?!permissionValue('deleteArchives'):false;
    button.disabled=downloadBulkBusy||!selected.some(j=>downloadEligible(j,action));
  }
  $('stopDownloadQueue').disabled=downloadBulkBusy;
  $('downloadBulkPriority').disabled=downloadBulkBusy||!selected.some(j=>downloadEligible(j,'priority'));
}
function renderDownloadCenter(){
  if(!state.user)return;
  loadDownloadView();
  const jobs=state.jobs.filter(j=>!j.deletedAt);
  const ids=new Set(jobs.map(j=>j.id));
  for(const id of downloadSelected)if(!ids.has(id))downloadSelected.delete(id);
  const active=jobs.filter(j=>['queued','running'].includes(j.state));
  const failed=jobs.filter(j=>downloadStatus(j)==='failed');
  const stopped=jobs.filter(j=>downloadStatus(j)==='stopped');
  const paused=jobs.filter(j=>downloadStatus(j)==='paused');
  const done=jobs.filter(j=>['done','partial'].includes(j.state));
  setDownloadText($('downloadCenterStatus'),'Всего: '+jobs.length+' · загружаются: '+active.filter(j=>j.state==='running').length+' · ожидают: '+active.filter(j=>j.state==='queued').length+' · завершены: '+done.length+' · на паузе: '+paused.length+' · остановлены: '+stopped.length+' · ошибки: '+failed.length+' · поиск авторов: '+activeDownloadImports);
  $('downloadAddPost').hidden=!permissionValue('browsePosts');
  const authorPicker=$('downloadAuthorFilter'), selectedAuthor=authorPicker.value;
  const authors=[...new Set(jobs.map(j=>j.author).filter(Boolean))].sort((a,b)=>a.localeCompare(b,'ru'));
  if(JSON.stringify([...authorPicker.options].slice(1).map(o=>o.value))!==JSON.stringify(authors)){
    authorPicker.replaceChildren(new Option('Все авторы',''),...authors.map(a=>new Option(a,a)));
    authorPicker.value=authors.includes(selectedAuthor)?selectedAuthor:'';
  }
  const filter=$('downloadCenterFilter').value, q=$('downloadSearch').value.trim().toLocaleLowerCase();
  const visible=jobs.filter(j=>{
    const status=downloadStatus(j);
    const matches=filter==='all'||(filter==='active'?(['queued','running'].includes(j.state)||status==='paused'):filter==='done'?['done','partial'].includes(j.state):status===filter);
    return matches&&(!authorPicker.value||j.author===authorPicker.value)&&(!q||[j.title,j.author,j.url,j.postId].join(' ').toLocaleLowerCase().includes(q));
  });
  const sort=$('downloadSort').value;
  const byTime=(a,b)=>{
    const left=publicationMillis(a.publishTime),right=publicationMillis(b.publishTime);
    if((left===0)!==(right===0))return left?-1:1;
    const order=(right-left)||(!left?(Date.parse(b.createdAt)||0)-(Date.parse(a.createdAt)||0):0);
    return (sort==='old'?-order:order)||a.id.localeCompare(b.id);
  };
  visible.sort((a,b)=>{
    if(sort==='name')return (a.title||a.postId||'').localeCompare(b.title||b.postId||'','ru')||byTime(a,b);
    if(sort==='priority')return (b.priority||0)-(a.priority||0)||(Date.parse(a.updatedAt)||0)-(Date.parse(b.updatedAt)||0)||byTime(a,b);
    if(sort==='speed')return (downloadMetrics[b.id]?.rate||0)-(downloadMetrics[a.id]?.rate||0)||byTime(a,b);
    if(sort==='progress')return (downloadPercent(b)??-1)-(downloadPercent(a)??-1)||byTime(a,b);
    return byTime(a,b);
  });
  const size=Number($('downloadPageSize').value)||20, pages=Math.max(1,Math.ceil(visible.length/size));
  downloadCenterPage=Math.max(0,Math.min(downloadCenterPage,pages-1));
  const page=visible.slice(downloadCenterPage*size,downloadCenterPage*size+size);
  downloadPageIDs=page.map(j=>j.id);
  const wanted=new Set(downloadPageIDs), body=$('downloadTableBody');
  for(const [id,item] of downloadRows)if(!wanted.has(id)){item.row.remove();downloadRows.delete(id)}
  let cursor=body.firstElementChild;
  for(const job of page){
    let item=downloadRows.get(job.id);
    if(!item){item=makeDownloadRow(job);downloadRows.set(job.id,item)}
    updateDownloadRow(item,job);
    if(item.row!==cursor)body.insertBefore(item.row,cursor);
    cursor=item.row.nextElementSibling;
  }
  $('downloadEmpty').hidden=page.length!==0;
  setDownloadText($('downloadCenterPage'),(downloadCenterPage+1)+' / '+pages+' · найдено: '+visible.length);
  $('downloadCenterPrev').disabled=downloadCenterPage===0;
  $('downloadCenterNext').disabled=downloadCenterPage>=pages-1;
  updateDownloadSelection();
  const metrics=active.map(j=>downloadMetrics[j.id]).filter(Boolean);
  setDownloadText($('downloadTotalSpeed'),'Скорость: '+(downloadMetricsOK?formatDownloadBytes(metrics.reduce((n,m)=>n+m.rate,0))+'/с':'—'));
  setDownloadText($('downloadTotalTraffic'),'Передано активными: '+(downloadMetricsOK?formatDownloadBytes(metrics.reduce((n,m)=>n+m.bytes,0)):'—'));
  setDownloadText($('downloadActiveCount'),'Активных: '+active.filter(j=>j.state==='running').length+' · в очереди: '+active.filter(j=>j.state==='queued').length);
  setDownloadText($('downloadConnectionStatus'),downloadJobsOK?(downloadMetricsOK?'Данные обновляются · '+jobsPollDelay('downloads',active.length>0||activeDownloadImports>0)/1000+' с':'Прогресс недоступен'):'Ожидание данных');
  renderDownloadDetail();
}
async function runDownloadBulk(action,priority=0){
  if(downloadBulkBusy)return;
  const jobs=selectedDownloadJobs().filter(j=>downloadEligible(j,action));
  if(!jobs.length)return;
  const verb={stop:'Остановить',pause:'Приостановить',retry:'Поставить в очередь',delete:'Переместить в корзину',priority:'Изменить приоритет'}[action];
  if(!confirm(verb+' '+jobs.length+' выбранных заданий?'+(action==='delete'?' Общий доступ будет отозван.':'')))return;
  downloadBulkBusy=true;updateDownloadSelection();
  let succeeded=0, failed=0, lastError='';
  try{
    for(const job of jobs){
      try{
        const base='/api/jobs/'+encodeURIComponent(job.id);
        const result=await api(base+(action==='delete'?'':'/'+action),{method:action==='delete'?'DELETE':action==='priority'?'PUT':'POST',...(action==='priority'?{body:{priority}}:{}),signal:AbortSignal.timeout(20000)});
        if(action==='stop'&&!result.stopped&&!result.stopping)throw new Error('Задание уже не активно');
        succeeded++;downloadSelected.delete(job.id);
      }catch(e){failed++;lastError=e.message}
      setDownloadText($('downloadSelectedCount'),'Обработано: '+(succeeded+failed)+' / '+jobs.length);
    }
    if(jobsRequest)await jobsRequest;
    await refreshJobs();
    if(action==='delete'){await Promise.all([loadAuthors(),refreshTrash()]);refreshOwnStorage(true)}
    toast('Успешно: '+succeeded+' · ошибок: '+failed+(lastError?' · '+lastError:''),failed>0);
  }finally{downloadBulkBusy=false;renderDownloadCenter()}
}
function openDownloadDetail(id){
  if(!state.jobs.some(j=>j.id===id&&!j.deletedAt))return;
  downloadDetailID=id;downloadDetailTab='general';downloadDetailKey='';downloadDetailSerial++;
  renderDownloadCenter();
}
function closeDownloadDetail(){downloadDetailID='';downloadDetailSerial++;downloadDetailKey='';$('downloadDetail').hidden=true;renderDownloadCenter()}
function downloadDetailFields(fields){
  const list=el('dl','download-detail-fields');
  for(const [label,value] of fields){list.append(text('dt',label),text('dd',value))}
  return list;
}
function renderDownloadDetail(){
  const j=state.jobs.find(j=>j.id===downloadDetailID&&!j.deletedAt);
  const panel=$('downloadDetail');
  if(!j){panel.hidden=true;downloadDetailID='';downloadDetailKey='';return}
  panel.hidden=false;setDownloadText($('downloadDetailTitle'),j.title||j.postId||'Задание');
  for(const b of $('downloadDetailTabs').querySelectorAll('[data-download-tab]'))b.setAttribute('aria-pressed',String(b.dataset.downloadTab===downloadDetailTab));
  const target=$('downloadDetailContent'), actions=$('downloadDetailActions');
  const key=[j.id,downloadDetailTab,j.state,j.archiveUpdatedAt,j.error].join('|');
  const m=downloadMetrics[j.id], f=m?.file;
  if(downloadDetailTab==='general'){
    const fields=[['Автор',j.author],['Статус',downloadStatusLabel(j)],['Приоритет',downloadPriorityLabel(j)],['Файлы',downloadFileCounts(j).done+' / '+downloadFileCounts(j).total],['Автосинхронизация',j.autoSync?'Включена':'Выключена'],['Комментарии',j.includeComments?(j.commentsPartial?'Частично':'Включены в архив'):'Не выбраны'],['Этап',m?.phase||'—'],['Скорость',m?formatDownloadBytes(m.rate)+'/с':'—'],['Передано за запуск',m?formatDownloadBytes(m.bytes):'—'],['Текущий файл',f?.total>0?formatDownloadBytes(f.received)+' / '+formatDownloadBytes(f.total):'Размер неизвестен'],['Осталось для файла',downloadETA(m)]];
    const signature=JSON.stringify(fields);
    if(downloadDetailKey!==key+'|'+signature){target.replaceChildren(downloadDetailFields(fields));downloadDetailKey=key+'|'+signature}
  }else if(downloadDetailKey!==key){
    downloadDetailKey=key;
    if(downloadDetailTab==='error'){
      target.replaceChildren(text('p',j.error||'Последняя ошибка отсутствует',j.error?'error':'muted'));
    }else if(downloadDetailTab==='files'){
      loadDownloadFiles(j,key);
    }else{
      target.replaceChildren(text('p','История сохранённых версий публикации.','muted small'),libraryAction('Открыть историю версий',()=>openRevisionsDialog(j)));
    }
  }
  const actionKey=[j.id,j.state,permissionValue('createArchives'),permissionValue('deleteArchives')].join('|');
  if(actions.dataset.key!==actionKey){
    actions.dataset.key=actionKey;actions.replaceChildren();
    const base=encodeURIComponent(j.id);
    if(['done','partial'].includes(j.state)){
      actions.append(safeLink('Открыть архив','/library/'+base+'/index.html'),safeLink('Скачать ZIP','/api/jobs/'+base+'/zip',true),libraryAction('Проверить файлы',()=>verifyArchiveUI(j)));
    }
    if(downloadEligible(j,'pause'))actions.append(libraryAction('Пауза',async()=>{try{const result=await api('/api/jobs/'+base+'/pause',{method:'POST'});toast(result.pausing?'Сохранение паузы…':'На паузе');refreshJobs()}catch(e){toast(e.message,true)}}));
    if(downloadEligible(j,'stop'))actions.append(libraryAction('Остановить',()=>stopDownload(j.id)));
    if(downloadEligible(j,'retry'))actions.append(libraryAction(downloadStatus(j)==='paused'?'Продолжить':'Повторить / обновить',async()=>{try{await api('/api/jobs/'+base+'/retry',{method:'POST'});toast('Добавлено в очередь');refreshJobs()}catch(e){toast(e.message,true)}}));
    if(downloadEligible(j,'delete'))actions.append(libraryAction('В корзину',()=>deleteArchivedPost(j),'delete'));
  }
}
const selectedArchiveMediaLimit=32;
function renderArchiveFileManager(target,j,assets,capturedAt){
  const selected=new Set();
  const valid=assets.filter(a=>typeof a.filename==='string'&&/^[a-zA-Z0-9_.-]{1,128}$/.test(a.filename)&&a.filename!=='.'&&a.filename!=='..');
  const counts=new Map();
  for(const a of valid)counts.set(a.filename,(counts.get(a.filename)||0)+1);
  const files=valid.filter(a=>counts.get(a.filename)===1);
  const reloadPanel=el('div','archive-files-toolbar');
  const reloadSourceButton=libraryAction('Повторно загрузить / вернуть файлы',async()=>{
    reloadSourceButton.disabled=true;
    try{
      const data=await api('/api/jobs/'+encodeURIComponent(j.id)+'/files/sources',{signal:AbortSignal.timeout(15000)});
      if(!target.contains(reloadPanel))return;
      renderReloadSourcePicker(reloadPanel,j,data);
    }catch(e){toast(e.message,true);reloadSourceButton.disabled=false}
  });
  reloadSourceButton.hidden=!permissionValue('createArchives');
  reloadPanel.append(reloadSourceButton);
  const search=el('input','',{'type':'search','placeholder':'Имя файла…','aria-label':'Поиск файлов'});
  const type=el('select','',{'aria-label':'Тип файлов'});
  for(const [value,label] of [['','Все типы'],['image','Изображения'],['ok_video','Видео'],['audio_file','Аудио'],['file','Вложения']]){
    const option=text('option',label);option.value=value;type.append(option);
  }
  const sort=el('select','',{'aria-label':'Сортировка файлов'});
  for(const [value,label] of [['name','По имени'],['size','По размеру']]){
    const option=text('option',label);option.value=value;sort.append(option);
  }
  const toolbar=el('div','archive-files-toolbar');
  const summary=text('p','','muted small');
  const selection=text('span','','muted small');
  const list=el('div','download-file-list');
  const bulk=el('div','archive-files-toolbar');
  const choose=libraryAction('Выбрать видимые',()=>{
    for(const a of visible().slice((page-1)*50,page*50)){
      if(selected.size>=selectedArchiveMediaLimit)break;
      if(permissionValue('deleteArchives')||/^[a-fA-F0-9]{64}$/.test(a.sha256||''))selected.add(a.filename);
    }
    render();
  });
  const clear=libraryAction('Снять выбор',()=>{selected.clear();render()});
  const zip=libraryAction('Скачать выбранные ZIP',()=>{
    if(!selected.size)return;
    const qs=new URLSearchParams();
    for(const name of selected)qs.append('file',name);
    const link=safeLink('ZIP','/api/jobs/'+encodeURIComponent(j.id)+'/selected.zip?'+qs.toString(),true);
    link.hidden=true;target.append(link);link.click();link.remove();
  });
  let removing=false;
  const exclude=el('input','',{'type':'checkbox'});
  const excludeLabel=el('label','check');excludeLabel.append(exclude,text('span','Не скачивать снова при обновлении'));
  excludeLabel.hidden=!permissionValue('deleteArchives')||!capturedAt;
  const remove=libraryAction('Удалить выбранные',async()=>{
    if(removing||!selected.size||!capturedAt)return;
    const note=exclude.checked?' Выбранные исходные медиа будут исключены из будущих обновлений.':' При обновлении публикации файлы могут скачаться снова.';
    if(!confirm('Удалить '+selected.size+' файлов из текущего архива? Предыдущая версия останется в истории в пределах срока хранения.'+note))return;
    removing=true;render();
    try{
      const result=await api('/api/jobs/'+encodeURIComponent(j.id)+'/files/remove',{method:'POST',body:{files:[...selected],capturedAt,exclude:exclude.checked},signal:AbortSignal.timeout(120000)});
      toast('Удалено файлов: '+result.removed+' · предыдущая версия сохранена'+(result.excluded?' · исключено: '+result.excluded:''));
      if(jobsRequest)await jobsRequest;
      await refreshJobs();
      if(downloadDetailID===j.id&&downloadDetailTab==='files'&&target.contains(remove)){
        downloadDetailKey='';renderDownloadDetail();
      }
    }catch(e){toast(e.message,true)}
    finally{removing=false;if(target.contains(remove))render()}
  },'delete');
  remove.hidden=!permissionValue('deleteArchives')||!capturedAt;
  let page=1;
  const prev=libraryAction('Назад',()=>{page--;render()});
  const next=libraryAction('Далее',()=>{page++;render()});
  const position=text('span','','muted small');
  const pagination=el('div','archive-files-toolbar');pagination.append(prev,position,next);
  function visible(){
    const q=search.value.trim().toLocaleLowerCase();
    return files.filter(a=>(!type.value||a.type===type.value)&&(!q||(a.filename+' '+(a.title||'')).toLocaleLowerCase().includes(q)))
      .sort((a,b)=>sort.value==='size'?(Number(b.size)||0)-(Number(a.size)||0)||a.filename.localeCompare(b.filename):a.filename.localeCompare(b.filename));
  }
  function render(){
    const filtered=visible(),pages=Math.max(1,Math.ceil(filtered.length/50));
    page=Math.max(1,Math.min(pages,page));
    summary.textContent='Файлов: '+filtered.length+' из '+files.length+' · '+formatDownloadBytes(filtered.reduce((n,a)=>n+(Number(a.size)||0),0));
    selection.textContent='Выбрано: '+selected.size+' / '+selectedArchiveMediaLimit;
    zip.disabled=removing||!selected.size||files.some(a=>selected.has(a.filename)&&!/^[a-fA-F0-9]{64}$/.test(a.sha256||''));remove.disabled=removing||!selected.size;exclude.disabled=removing;clear.disabled=removing||!selected.size;choose.disabled=removing||selected.size>=selectedArchiveMediaLimit||!filtered.length;
    prev.disabled=page<=1;next.disabled=page>=pages;position.textContent=page+' / '+pages;pagination.hidden=pages<=1;
    const fragment=document.createDocumentFragment();
    for(const asset of filtered.slice((page-1)*50,page*50)){
      const row=el('div','download-file-row archive-select-file');
      const label=el('label','archive-file-name');
      const checkbox=el('input','',{'type':'checkbox','aria-label':'Выбрать '+asset.filename});
      checkbox.checked=selected.has(asset.filename);
      const verified=/^[a-fA-F0-9]{64}$/.test(asset.sha256||'');
      checkbox.disabled=removing||(!verified&&!permissionValue('deleteArchives'))||(!checkbox.checked&&selected.size>=selectedArchiveMediaLimit);
      checkbox.onchange=()=>{if(checkbox.checked)selected.add(asset.filename);else selected.delete(asset.filename);render()};
      label.append(checkbox,text('span',asset.filename));
      const href='/library/'+encodeURIComponent(j.id)+'/media/'+encodeURIComponent(asset.filename);
      const actions=el('div','archive-files-toolbar');
      if(['image','ok_video','audio_file'].includes(asset.type)){
        const open=safeLink('Открыть',href);open.target='_blank';open.rel='noopener noreferrer';actions.append(open);
      }
      actions.append(safeLink('Скачать',href,true));
      row.append(label,text('small',asset.sourceQuality||asset.type||'—'),text('span',formatDownloadBytes(asset.size)),actions);
      fragment.append(row);
    }
    if(!filtered.length)fragment.append(text('p','Нет подходящих файлов','muted'));
    list.replaceChildren(fragment);
  }
  search.oninput=()=>{page=1;render()};type.onchange=search.oninput;sort.onchange=search.oninput;
  toolbar.append(search,type,sort);bulk.append(choose,clear,zip,remove,selection,excludeLabel);
  target.replaceChildren(toolbar,summary,bulk,list,pagination,reloadPanel);
  if(files.length!==assets.length)target.append(text('p','Некорректные или повторяющиеся имена скрыты.','muted small'));
  target.append(text('p','ZIP: до 32 файлов с SHA-256 за одну выгрузку.','muted small'));
  render();
}
function renderReloadSourcePicker(panel,j,data){
  const sources=Array.isArray(data.sources)?data.sources:[];
  const selected=new Set();
  const search=el('input','',{'type':'search','placeholder':'Найти исходный файл…','aria-label':'Поиск исходных файлов'});
  const list=el('div','download-file-list');
  const count=text('span','','muted small');
  const submit=libraryAction('Добавить выбранные в очередь',async()=>{
    if(!selected.size)return;
    submit.disabled=true;
    try{
      const result=await api('/api/jobs/'+encodeURIComponent(j.id)+'/files/reload',{method:'POST',body:{keys:[...selected],capturedAt:data.capturedAt}});
      toast('В очередь добавлено файлов: '+result.queued);
      if(jobsRequest)await jobsRequest;await refreshJobs();
    }catch(e){toast(e.message,true);submit.disabled=false}
  });
  function render(){
    count.textContent='Выбрано: '+selected.size+' / '+selectedArchiveMediaLimit;
    submit.disabled=!selected.size;
    const q=search.value.trim().toLocaleLowerCase();
    const filtered=sources.filter(x=>(x.filename+' '+(x.title||'')).toLocaleLowerCase().includes(q));
    list.replaceChildren();
    for(const source of filtered.slice(0,100)){
      const row=el('label','archive-file-name');
      const box=el('input','',{'type':'checkbox'});
      box.checked=selected.has(source.key);
      box.disabled=!box.checked&&selected.size>=selectedArchiveMediaLimit;
      box.onchange=()=>{if(box.checked)selected.add(source.key);else selected.delete(source.key);render()};
      row.append(box,text('span',source.filename+' · '+(source.disk==='missing'?'Отсутствует на диске':source.disk==='size-mismatch'?'Размер не совпадает':source.disk==='unsafe'?'Недоступен':source.excluded?'Исключён':source.present?'Сохранён':'Не сохранён')));
      list.append(row);
    }
    if(filtered.length>100)list.append(text('p','Уточните поиск: показаны первые 100 файлов.','muted small'));
    if(!filtered.length)list.append(text('p','Нет подходящих исходных файлов','muted'));
  }
  search.oninput=render;panel.replaceChildren(search,count,submit,list);render();
}
async function loadDownloadFiles(j,key){
  const serial=++downloadDetailSerial, target=$('downloadDetailContent');
  if(!['done','partial'].includes(j.state)){target.replaceChildren(text('p','Список сохранённых файлов появится после завершения архива. Текущий прогресс доступен во вкладке «Общее».','muted'));return}
  target.replaceChildren(text('p','Загрузка манифеста…','muted'));
  try{
    const man=await api('/api/jobs/'+encodeURIComponent(j.id)+'/manifest',{signal:AbortSignal.timeout(12000)});
    if(serial!==downloadDetailSerial||downloadDetailKey!==key)return;
    renderArchiveFileManager(target,j,Array.isArray(man.assets)?man.assets:[],man.capturedAt);
  }catch(e){if(serial===downloadDetailSerial&&downloadDetailKey===key){target.replaceChildren(text('p',e.message,'error'),libraryAction('Повторить',()=>loadDownloadFiles(j,key)))}}
}
const downloadRateRetentionMs=1800000;
const downloadRateSampleLimit=1201;
function recordDownloadRate(now,rate){
  if(!Number.isFinite(now))return;
  if(downloadRateHistory.length&&now<downloadRateHistory.at(-1).time)downloadRateHistory=[];
  const point={time:now,rate:Number.isFinite(rate)&&rate>=0?rate:null};
  if(downloadRateHistory.at(-1)?.time===now)downloadRateHistory[downloadRateHistory.length-1]=point;
  else downloadRateHistory.push(point);
  downloadRateHistory=downloadRateHistory.filter(p=>p.time>=now-downloadRateRetentionMs).slice(-downloadRateSampleLimit);
  if($('downloadSpeedHistory').open)drawDownloadGraph();
}
function downloadRateWindow(now=Date.now()){
  const minutes=[3,10,30].includes(Number($('downloadSpeedPeriod').value))?Number($('downloadSpeedPeriod').value):3;
  const start=now-minutes*60000;
  return {start,end:now,minutes,points:downloadRateHistory.filter(p=>p.time>=start&&p.time<=now)};
}
function downloadRateStats(points){
  const valid=points.filter(p=>Number.isFinite(p.rate)&&p.rate>=0);
  if(!valid.length)return null;
  let min=Infinity,max=0,sum=0;
  for(const p of valid){min=Math.min(min,p.rate);max=Math.max(max,p.rate);sum+=p.rate}
  return {min,max,mean:sum/valid.length,count:valid.length};
}
function drawDownloadGraph(){
  const line=$('downloadGraphLine'),summary=$('downloadGraphSummary');
  const {start,end,points}=downloadRateWindow(),stats=downloadRateStats(points);
  $('downloadSpeedExport').disabled=!points.length;
  $('downloadGraphPeak').textContent=stats?formatDownloadBytes(stats.max)+'/с':'—';
  $('downloadGraphStart').textContent=new Date(start).toLocaleTimeString();
  $('downloadGraphEnd').textContent=new Date(end).toLocaleTimeString();
  if(!stats){line.removeAttribute('d');summary.textContent='Недостаточно измерений.';return}
  let path='',pen=false,previous=0;
  for(const point of points){
    if(point.rate===null){pen=false;continue}
    const x=Math.max(0,Math.min(600,(point.time-start)/(end-start)*600));
    const y=118-point.rate/Math.max(1,stats.max)*112;
    const join=pen&&point.time-previous<=20000;
    path+=(join?' L':' M')+x.toFixed(1)+' '+y.toFixed(1);
    if(!join)path+=' l0.1 0';
    pen=true;previous=point.time;
  }
  line.setAttribute('d',path);
  summary.textContent='Мин.: '+formatDownloadBytes(stats.min)+'/с · средняя по измерениям: '+formatDownloadBytes(stats.mean)+'/с · макс.: '+formatDownloadBytes(stats.max)+'/с · измерений: '+stats.count;
}
function downloadStatsCSV(rows){
  // All columns are application-generated UTC dates, numeric values or
  // fixed labels; no post titles or external strings enter CSV cells.
  return '\uFEFF'+rows.map(row=>row.map(value=>value==null?'':String(value)).join(';')).join('\r\n')+'\r\n';
}
function saveDownloadStatsCSV(filename,rows){
  const url=URL.createObjectURL(new Blob([downloadStatsCSV(rows)],{type:'text/csv;charset=utf-8'}));
  const link=el('a');link.href=url;link.download=filename;document.body.append(link);link.click();link.remove();
  setTimeout(()=>URL.revokeObjectURL(url),1000);
}
function exportDownloadSpeed(){
  const {minutes,points}=downloadRateWindow();
  if(!points.length)return;
  saveDownloadStatsCSV('download-speed-'+minutes+'min.csv',[
    ['timestamp_utc','bytes_per_second','status'],
    ...points.map(p=>[new Date(p.time).toISOString(),p.rate===null?null:Math.round(p.rate),p.rate===null?'unknown':'measured'])
  ]);
}
function downloadCenterEvents(){
  $('downloadTrafficPeriod').onchange=drawDownloadTrafficHistory;
  $('downloadSpeedPeriod').onchange=drawDownloadGraph;
  $('downloadSpeedHistory').ontoggle=()=>{if($('downloadSpeedHistory').open)drawDownloadGraph()};
  $('downloadSpeedExport').onclick=exportDownloadSpeed;
  $('downloadTrafficExport').onclick=exportDownloadTraffic;
  $('downloadAddPost').onclick=()=>openDialog('postEntryDialog');
  for(const id of ['downloadCenterFilter','downloadAuthorFilter','downloadSort'])$(id).onchange=()=>{downloadCenterPage=0;renderDownloadCenter()};
  $('downloadSearch').oninput=()=>{downloadCenterPage=0;renderDownloadCenter()};
  $('downloadCenterPrev').onclick=()=>{downloadCenterPage--;renderDownloadCenter()};
  $('downloadCenterNext').onclick=()=>{downloadCenterPage++;renderDownloadCenter()};
  $('downloadPageSize').onchange=()=>{downloadCenterPage=0;saveDownloadView();renderDownloadCenter()};
  $('downloadCompact').onchange=()=>{saveDownloadView();applyDownloadView()};
  $('downloadResetView').onclick=()=>{downloadVisibleColumns=new Set(downloadDefaultColumns);$('downloadCompact').checked=true;$('downloadPageSize').value='20';saveDownloadView();drawDownloadHeaders();downloadCenterPage=0;renderDownloadCenter()};
  $('downloadSelectPage').onchange=()=>{for(const id of downloadPageIDs){if($('downloadSelectPage').checked)downloadSelected.add(id);else downloadSelected.delete(id)}updateDownloadSelection()};
  $('downloadClearSelection').onclick=()=>{downloadSelected.clear();updateDownloadSelection()};
  $('downloadBulkRetry').onclick=()=>runDownloadBulk('retry');
  $('downloadBulkStop').onclick=()=>runDownloadBulk('stop');
 $('downloadBulkPause').onclick=()=>runDownloadBulk('pause');
 $('downloadBulkPriority').onchange=()=>{const value=$('downloadBulkPriority').value;$('downloadBulkPriority').value='';if(value!=='')runDownloadBulk('priority',Number(value))};
  $('downloadBulkDelete').onclick=()=>runDownloadBulk('delete');
  $('downloadBulkLabels').onclick=()=>openArchiveLabelsBatch(selectedDownloadJobs());
  $('downloadCloseDetail').onclick=closeDownloadDetail;
  for(const button of $('downloadDetailTabs').querySelectorAll('[data-download-tab]'))button.onclick=()=>{downloadDetailTab=button.dataset.downloadTab;downloadDetailKey='';downloadDetailSerial++;renderDownloadDetail()};
}

async function stopDownload(id) {
  if(!confirm(id?'Остановить эту загрузку?':'Остановить все текущие загрузки и ожидающие задания вашего аккаунта?'))return;
  try {
    const result=await api(id?'/api/jobs/'+encodeURIComponent(id)+'/stop':'/api/downloads/stop',{method:'POST'});
    toast('Остановлено: '+result.stopped+' · останавливается: '+result.stopping+' · поиск авторов: '+(result.importsStopped||0));
    refreshJobs();
  } catch(error){toast(error.message,true)}
}
function updateBatchSelection() {
  $('batchQueue').disabled=batchBusy||batchScanBusy||!feedSelection.size;
  $('batchStatus').textContent='Выбрано: '+feedSelection.size;
}
function selectFeedRange() {
  const from=$('batchFrom').value,to=$('batchTo').value;
  if(from&&to&&from>to){toast('Начальная дата позже конечной',true);return}
  for(const check of document.querySelectorAll('[data-batch-url]')){
    const stamp=publicationMillis(Number(check.dataset.batchTime));
    const date=new Date(stamp);
    const valid=stamp>0;
    const day=valid?date.getFullYear()+'-'+String(date.getMonth()+1).padStart(2,'0')+'-'+String(date.getDate()).padStart(2,'0'):'';
    check.checked=(!from&&!to)||(valid&&(!from||day>=from)&&(!to||day<=to));
    if(check.checked)feedSelection.set(check.dataset.batchUrl,true);else feedSelection.delete(check.dataset.batchUrl);
  }
  updateBatchSelection();
}
async function queueSelectedPosts() {
  if(batchBusy||batchScanBusy||!permissionValue('createArchives'))return;
  const urls=[...feedSelection.keys()];
  if(!urls.length)return;
  if(!confirm('Добавить '+urls.length+' публикаций с текущими настройками архивации?'))return;
  batchBusy=true;updateBatchSelection();
  const options={includeComments:$('optionComments').checked,includeFiles:$('optionFiles').checked,includeVideos:$('optionVideo').checked,includeAudio:$('optionAudio').checked,autoSync:$('optionSync').checked};
  let done=0;
  try {
    for(const url of urls) {
      await api('/api/jobs',{method:'POST',body:{url,...options}});
      feedSelection.delete(url);done++;
      $('batchStatus').textContent='Обработано: '+done+' / '+urls.length;
    }
  } catch(error){toast('Добавлено/найдено: '+done+'. '+error.message,true)}
  finally {
    batchBusy=false;
    for(const check of document.querySelectorAll('[data-batch-url]'))check.checked=feedSelection.has(check.dataset.batchUrl);
    updateBatchSelection();refreshJobs();
    if(done===urls.length) {toast('Публикации добавлены в очередь или уже сохранены');nav('downloads')}
  }
}
function exportCurrentPost(markdown) {
  const p=state.post;if(!p?.hasAccess)return;
  const esc = value=>String(value||'').replace(/[\\`*_{}\[\]<>#]/g,'\\$&');
  const lines=[markdown?'# '+esc(p.title):p.title||'Публикация',p.author||'',''];
  for(const block of p.blocks||[]){
    if(!['text','header','list','link'].includes(block.type)||!block.text)continue;
    let value=markdown?esc(block.text):block.text;
    if(markdown&&block.type==='header')value='## '+value;
    if(markdown&&block.type==='list')value='- '+value;
    lines.push(value,'');
  }
  const objectURL=URL.createObjectURL(new Blob([lines.join('\n')],{type:'text/plain;charset=utf-8'}));
  const link=el('a');link.href=objectURL;link.download='publication.'+(markdown?'md':'txt');link.click();
  setTimeout(()=>URL.revokeObjectURL(objectURL),1000);
}

function formatDownloadDuration(seconds) {
  seconds=Math.max(0,Math.floor(seconds));
  if(seconds<60)return seconds+' с';
  if(seconds<3600)return Math.floor(seconds/60)+' мин '+seconds%60+' с';
  return Math.floor(seconds/3600)+' ч '+Math.floor(seconds%3600/60)+' мин';
}
function formatDownloadBytes(n) {
  n=Math.max(0,Number(n)||0);
  if(n<1024)return Math.round(n)+' Б';
  if(n<1048576)return (n/1024).toFixed(1)+' КиБ';
  if(n<1073741824)return (n/1048576).toFixed(1)+' МиБ';
  return (n/1073741824).toFixed(2)+' ГиБ';
}
async function refreshDownloadMetrics(jobs,{force=false,owner=state.user?.id}={}) {
  if(force||Date.now()-trafficUpdatedAt>=30000){
    trafficUpdatedAt=Date.now();
    refreshDownloadTraffic();
  }
  try {
    const active=jobs.some(j=>['queued','running'].includes(j.state));
    const pollImports=force||Date.now()-importsUpdatedAt>=15000;
    const [report,imports]=await Promise.all([
      active||force?api('/api/downloads/progress',{signal:AbortSignal.timeout(5000)}):Promise.resolve({}),
      pollImports?api('/api/imports',{signal:AbortSignal.timeout(5000)}).catch(()=>null):Promise.resolve(null)
    ]);
    if(state.user?.id!==owner)return;
    if(Array.isArray(imports)){
      activeDownloadImports=imports.filter(i=>['queued','running'].includes(i.state)).length;
      importsUpdatedAt=Date.now();
    }
    const now=Date.now(), metrics={}, samples={};
    const previousIDs=Object.keys(downloadSamples);
    for(const [id,m] of Object.entries(report)){
      const prev=downloadSamples[id];
      const same=prev?.started===m.started;
      const rate=same?Math.max(0,(m.bytes-prev.bytes)/Math.max(0.001,(now-prev.time)/1000)):0;
      const fileSame=same&&m.file&&prev.file&&m.file.sequence===prev.file.sequence;
      const fileRate=fileSame?Math.max(0,(m.file.received-prev.file.received)/Math.max(0.001,(now-prev.time)/1000)):0;
      metrics[id]={...m,rate,fileRate,rateMeasured:same&&now>prev.time&&now-prev.time<=20000&&m.bytes>=prev.bytes};
      samples[id]={started:m.started,bytes:m.bytes,time:now,file:m.file};
    }
    downloadMetrics=metrics;downloadSamples=samples;downloadMetricsOK=true;
    const values=Object.values(metrics);
    const comparable=previousIDs.length===values.length&&previousIDs.every(id=>Object.hasOwn(metrics,id));
    if(comparable&&values.every(m=>m.rateMeasured))recordDownloadRate(now,values.reduce((n,m)=>n+m.rate,0));
    else recordDownloadRate(now,null);
  }catch{if(state.user?.id===owner){downloadMetrics={};downloadSamples={};downloadMetricsOK=false;recordDownloadRate(Date.now(),null)}}
}
async function scanFeedDateRange() {
  if(batchScanBusy||batchBusy||!permissionValue('createArchives'))return;
  const from=$('batchFrom').value,to=$('batchTo').value;
  if(!$('feedAuthor').value.trim()||(!from&&!to)||(from&&to&&from>to)){
    toast('Укажите автора и корректный период публикаций',true);return;
  }
  batchScanBusy=true;
  const controls=['batchSearch','batchSelect','batchFrom','batchTo','feedAuthor'].map($);
  controls.forEach(n=>n.disabled=true);updateBatchSelection();
  const offsets=new Set();
  let pages=0,complete=false;
  try {
    if(!await loadFeed(true,true))return;
    pages++;
    while(state.nextOffset&&pages<100&&state.page==='browse'){
      if(offsets.has(state.nextOffset))break;
      offsets.add(state.nextOffset);
      $('batchStatus').textContent='Поиск публикаций: страниц '+pages;
      await new Promise(resolve=>setTimeout(resolve,300));
      if(!await loadFeed(false,true))break;
      pages++;
    }
    complete=!state.nextOffset;
    selectFeedRange();
  }finally{
    batchScanBusy=false;controls.forEach(n=>n.disabled=false);
    updateBatchSelection();
    $('batchStatus').textContent+=(complete?' · поиск завершён':' · поиск неполный')+' · страниц: '+pages;
  }
}

function renderInlineRuns(node,block) {
  if(!Array.isArray(block.runs)||!block.runs.length||block.runs.map(run=>run.text).join('')!==block.text)return;
  node.replaceChildren();
  for(const run of block.runs){
    let part=document.createTextNode(run.text||'');
    for(const [key,tag] of [['code','code'],['strike','s'],['underline','u'],['italic','em'],['bold','strong']]){
      if(run[key]){const wrapper=el(tag);wrapper.append(part);part=wrapper}
    }
    if (run.seek && permissionValue('streamMedia')) {
      const button = el('button', 'video-time-link', {type:'button',
        'data-seek-index':run.seek.index, 'data-seek-time':run.seek.seconds});
      button.append(part);
      part = button;
    }
    node.append(part);
  }
}

let ownStoragePending=false;
let ownStorageLast=0;
function quotaLabel(bytes,limitGiB) {
  return formatDownloadBytes(bytes)+' / '+(limitGiB===0?'∞':formatDownloadBytes(limitGiB*1073741824));
}
function setQuotaBar(bar,bytes,limitGiB) {
  bar.max=100;
  bar.value=limitGiB>0?Math.min(100,Math.max(0,bytes/(limitGiB*1073741824)*100)):0;
  bar.classList.toggle('unlimited',limitGiB===0);
  bar.classList.toggle('quota-full',limitGiB>0&&bytes>=limitGiB*1073741824);
}
async function refreshOwnStorage(force=false) {
  if(!state.user||ownStoragePending||(!force&&Date.now()-ownStorageLast<30000))return;
  ownStoragePending=true;
  const owner=state.user.id;
  try {
    const data=await api('/api/account/storage',{signal:AbortSignal.timeout(15000)});
    if(state.user?.id!==owner)return;
    $('sidebarStorageValue').textContent=quotaLabel(data.bytes,data.limitGiB);
    $('sidebarStorageNote').textContent=data.limitGiB===0?'Без ограничений':'Свободно: '+formatDownloadBytes(Math.max(0,data.limitGiB*1073741824-data.bytes));
    setQuotaBar($('sidebarStorageBar'),data.bytes,data.limitGiB);
    setQuotaBar($('settingsStorageMeter'),data.bytes,data.limitGiB);
    renderSettingsOverview();
    ownStorageLast=Date.now();
  }catch(e){if(state.user?.id===owner){$('sidebarStorageValue').textContent='Размер недоступен';$('sidebarStorageNote').textContent='Повторим проверку';$('sidebarStorageBar').value=0;$('settingsStorageMeter').value=0;renderSettingsOverview()}}
  finally{ownStoragePending=false}
}

async function refreshDownloadTraffic(){
  const owner=state.user?.id;
  if(!owner)return;
  if(downloadTrafficRequest?.owner===owner)return downloadTrafficRequest.promise;
  const request={owner,promise:null};
  request.promise=(async()=>{
    try{
      const t=await api('/api/downloads/traffic',{signal:AbortSignal.timeout(5000)});
      if(state.user?.id!==owner)return;
      downloadTrafficHistory=t;
      setDownloadText($('downloadTodayTraffic'),'Сегодня (UTC): '+formatDownloadBytes(t.todayBytes));
      setDownloadText($('downloadLifetimeTraffic'),'Всего учтено: '+formatDownloadBytes(t.totalBytes)+(t.warning?' · запись статистики недоступна':''));
      drawDownloadTrafficHistory();
    }catch{
      if(state.user?.id!==owner)return;
      downloadTrafficHistory=null;drawDownloadTrafficHistory();
      setDownloadText($('downloadTodayTraffic'),'Сегодня (UTC): —');
      setDownloadText($('downloadLifetimeTraffic'),'Всего учтено: —');
    }finally{if(downloadTrafficRequest===request)downloadTrafficRequest=null}
  })();
  downloadTrafficRequest=request;return request.promise;
}
function downloadTrafficPoints(t,period){
  if(!t||!/^[0-9]{4}-[0-9]{2}-[0-9]{2}$/.test(t.today||'')||!Array.isArray(t.daily))return [];
  const end=Date.parse(t.today+'T00:00:00Z');
  if(!Number.isFinite(end)||![7,30,90].includes(period))return [];
  const data=new Map(t.daily.map(day=>[day.day,Math.max(0,Number(day.bytes)||0)]));
  return Array.from({length:period},(_,i)=>{
    const day=new Date(end-(period-1-i)*86400000).toISOString().slice(0,10);
    return {day,value:t.historyStart&&day>=t.historyStart?(data.get(day)||0):null};
  });
}
function exportDownloadTraffic(){
  const period=Number($('downloadTrafficPeriod').value)||30,points=downloadTrafficPoints(downloadTrafficHistory,period);
  if(!points.length)return;
  saveDownloadStatsCSV('download-traffic-'+period+'days.csv',[
    ['date_utc','bytes','status','ledger_warning'],
    ...points.map(p=>[p.day,p.value,p.value===null?'unknown':'recorded',downloadTrafficHistory.warning?'yes':'no'])
  ]);
}
function drawDownloadTrafficHistory(){
  const root=$('downloadTrafficBars'),summary=$('downloadTrafficSummary'),t=downloadTrafficHistory;
  root.replaceChildren();
  const period=Number($('downloadTrafficPeriod').value)||30,points=downloadTrafficPoints(t,period);
  $('downloadTrafficExport').disabled=!points.length;
  if(!points.length){
    summary.textContent='История трафика недоступна.';
    $('downloadTrafficFirstDay').textContent='';$('downloadTrafficLastDay').textContent='';return;
  }
  const known=points.filter(p=>p.value!==null),total=known.reduce((sum,p)=>sum+p.value,0);
  const peak=Math.max(1,...known.map(p=>p.value));
  for(const p of points){
    const column=el('div','download-traffic-column'+(p.value===null?' unknown':''));
    const label=p.day+' (UTC): '+(p.value===null?'нет данных':formatDownloadBytes(p.value));
    column.title=label;column.setAttribute('aria-label',label);
    const bar=el('span','download-traffic-bar');
    bar.style.height=p.value===null?'100%':Math.max(p.value>0?2:0,p.value/peak*100)+'%';
    column.append(bar);root.append(column);
  }
  summary.textContent='Учтено за '+period+' дн.: '+formatDownloadBytes(total)+' · дней с данными: '+known.length+'/'+period+(known.length?' · среднее: '+formatDownloadBytes(total/known.length)+'/день':'')+(t.warning?' · статистика может быть неполной':'');
  $('downloadTrafficFirstDay').textContent=points[0].day;
  $('downloadTrafficLastDay').textContent=points.at(-1).day;
}

function archiveMediaTypeEnabled(type){
  const controls={file:'archiveFiles',ok_video:'archiveVideo',audio_file:'archiveAudio'};
  return !controls[type]||$(controls[type]).checked;
}
function renderArchiveMediaSelection(){
  const target=$('archiveMediaSelection');target.replaceChildren();
  $('archiveMediaDetails').open=false;
  for(const item of state.post?.media||[]){
    const row=el('label','check archive-media-option');
    const check=el('input');check.type='checkbox';check.checked=true;
    check.dataset.mediaType=item.type;
    if(item.selectionKey)check.dataset.mediaKey=item.selectionKey;
    check.onchange=updateArchiveMediaSelection;
    const label=el('span');label.append(text('strong',item.title||({image:'Изображение',ok_video:'Видео',audio_file:'Аудио',file:'Вложение'}[item.type]||'Медиа')+' '+(item.index+1)));
    label.append(text('small',(item.size>0?formatDownloadBytes(item.size):'Размер неизвестен')+(!item.selectionKey?' · общий выбор':' ')));
    row.append(check,label);target.append(row);
  }
  $('archiveMediaDetails').hidden=!target.children.length;updateArchiveMediaSelection();
}
function updateArchiveMediaSelection(){
  let selected=0,total=0;
  for(const n of $('archiveMediaSelection').querySelectorAll('input')){
    const enabled=archiveMediaTypeEnabled(n.dataset.mediaType);
    n.disabled=!enabled||!n.dataset.mediaKey;
    total++;
    if(enabled&&n.checked)selected++;
  }
  $('archiveMediaCount').textContent='Будет сохранено медиа: '+selected+' из '+total;
}
function selectAllArchiveMedia(value){
  for(const n of $('archiveMediaSelection').querySelectorAll('input[data-media-key]'))if(!n.disabled)n.checked=value;
  updateArchiveMediaSelection();
}

let jobEventPage=1,jobEventPages=0,jobEventSerial=0,jobEventTimer=0;
const jobEventLabels={queued:'В очереди',running:'Начало загрузки',done:'Завершено',partial:'Частично',failed:'Ошибка загрузки',paused:'Пауза',stopped:'Остановлено',trashed:'Перемещено в корзину',restored:'Восстановлено из корзины',labels:'Изменены метки',priority:'Изменён приоритет',updated:'Обновлён архив'};
const jobEventReasons={quota:'Превышена квота',disk:'Недостаточно места',access:'Нет доступа',timeout:'Истекло время ожидания',cdn:'Ошибка получения медиа',publication:'Ошибка публикации',other:'Причина не классифицирована'};
function jobEventFilters(){
  const qs=new URLSearchParams();
  if($('jobEventKind').value)qs.set('kind',$('jobEventKind').value);
  if($('jobEventID').value.trim())qs.set('job',$('jobEventID').value.trim());
  return qs;
}
function jobEventControls(){
  $('refreshJobEvents').onclick=()=>refreshJobEvents();
  $('jobEventKind').onchange=()=>refreshJobEvents(true);
  $('exportJobEvents').onclick=()=>{$('exportJobEvents').href='/api/events/export?'+jobEventFilters().toString()};
  $('jobEventID').oninput=()=>{jobEventSerial++;clearTimeout(jobEventTimer);jobEventTimer=setTimeout(()=>refreshJobEvents(true),300)};
  $('jobEventPrev').onclick=()=>{if(jobEventPage>1){jobEventPage--;refreshJobEvents()}};
  $('jobEventNext').onclick=()=>{if(jobEventPage<jobEventPages){jobEventPage++;refreshJobEvents()}};
}
async function refreshJobEvents(reset=false){
  if(!state.user)return;
  clearTimeout(jobEventTimer);
  if(reset)jobEventPage=1;
  const serial=++jobEventSerial,owner=state.user.id;
  const qs=jobEventFilters();
  qs.set('page',String(jobEventPage));qs.set('perPage','50');
  const status=$('jobEventStatus'),list=$('jobEventList');
  list.replaceChildren();status.textContent='Загрузка журнала…';
  try{
    const result=await api('/api/events?'+qs.toString(),{signal:AbortSignal.timeout(10000)});
    if(serial!==jobEventSerial||owner!==state.user?.id||!isSettingsSection('events'))return;
    jobEventPages=result.pages;
    if(result.pages&&jobEventPage>result.pages){jobEventPage=result.pages;return refreshJobEvents()}
    list.replaceChildren();
    const jobs=new Map(state.jobs.map(j=>[j.id,j]));
    for(const event of result.items||[]){
      const row=el('article','job-event-row');
      const body=el('div','job-event-main');
      const job=jobs.get(event.jobId);
      body.append(text('strong',jobEventLabels[event.kind]||'Событие'),text('p',job?.title||event.jobId,'muted small'));
      if(jobEventReasons[event.reason])body.append(text('p',jobEventReasons[event.reason],'muted small'));
      const stamp=new Date(event.at);
      row.append(body,text('time',Number.isNaN(stamp.getTime())?'—':stamp.toLocaleString('ru-RU'),'small muted'));
      if(job)row.append(libraryAction('Задание',()=>{nav('downloads');$('downloadCenterFilter').value='all';$('downloadSearch').value='';openDownloadDetail(job.id)}));
      list.append(row);
    }
    if(!result.items?.length)list.append(empty('Нет событий','История появится при изменении состояния загрузок.'));
    status.textContent='Найдено: '+result.total+(result.warning?' · журнал может быть неполным: ошибка сохранения или чтения':'');
    $('jobEventPage').textContent=result.pages?'Страница '+jobEventPage+' из '+result.pages:'Страниц нет';
    $('jobEventPrev').disabled=jobEventPage<=1;$('jobEventNext').disabled=!result.pages||jobEventPage>=result.pages;
  }catch(e){if(serial===jobEventSerial&&owner===state.user?.id){list.replaceChildren();status.textContent=e.message;$('jobEventPrev').disabled=true;$('jobEventNext').disabled=true;}}
}
