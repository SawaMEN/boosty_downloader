'use strict';
// The onboarding wizard is an explicit opt-in: connecting Boosty never starts downloads.
const subscriptionLimit = 20;
let subscriptionItems = [];
let subscriptionRequest = 0;
let subscriptionPending = false;
let importRefreshTimer = 0;
let importRequest = 0;

async function openSubscriptionWizard() {
  if (!permissionValue('importAuthors')) {
    toast('Импорт запрещён администратором', true);
    return;
  }
  if (!state.boosty) {
    nav('boosty');
    toast('Сначала подключите аккаунт Boosty', true);
    return;
  }
  if (subscriptionPending) return;

  const dialog = $('subscriptionDialog');
  const request = ++subscriptionRequest;
  const isCurrent = () => dialog.open && request === subscriptionRequest;
  subscriptionItems = [];
  $('subscriptionSearch').value = '';
  $('subscriptionError').textContent = '';
  $('subscriptionStatus').textContent = 'Получаем список авторов из Boosty…';
  $('subscriptionList').replaceChildren();
  updateSubscriptionSelection();
  openDialog('subscriptionDialog');

  try {
    const [data, settings] = await Promise.all([
      api('/api/subscriptions', {signal:AbortSignal.timeout(55000)}),
      api('/api/settings', {signal:AbortSignal.timeout(10000)}).catch(() => null)
    ]);
    if (!isCurrent()) return;
    if (settings) {
      const maxPosts = $('subscriptionMaxPosts');
      for (const option of maxPosts.options) {
        if (option.value === '0') option.textContent = `Все разрешённые (до ${settings.maxImportPosts})`;
        else option.disabled = Number(option.value) > settings.maxImportPosts;
      }
      if (maxPosts.selectedOptions[0]?.disabled) maxPosts.value = '0';
    }
    const authors = Array.isArray(data.authors) ? data.authors : [];
    subscriptionItems = authors.map(item => ({...item, selected:false}));
    $('subscriptionStatus').textContent = subscriptionItems.length
      ? `Найдено авторов: ${subscriptionItems.length}${data.partial ? ' · список может быть неполным' : ''}`
      : 'Активные подписки и отслеживаемые блоги не найдены.';
    renderSubscriptions();
  } catch (error) {
    if (!isCurrent()) return;
    $('subscriptionStatus').textContent = 'Не удалось прочитать подписки';
    $('subscriptionError').textContent = error.message;
  }
}

function visibleSubscriptions() {
  const query = $('subscriptionSearch').value.trim().toLowerCase();
  return subscriptionItems.filter(author => `${author.title} ${author.blog}`.toLowerCase().includes(query));
}

function renderSubscriptions() {
  const list = $('subscriptionList');
  const visible = visibleSubscriptions();
  list.replaceChildren();
  for (const author of visible) {
    const title = author.title || author.blog;
    const label = el('label', 'subscription-row');
    const checkbox = el('input', 'subscription-choice', {type:'checkbox', value:author.blog});
    checkbox.checked = author.selected;
    checkbox.onchange = () => {
      author.selected = checkbox.checked;
      updateSubscriptionSelection();
    };
    const avatar = text('span', title.slice(0, 1).toUpperCase(), 'subscription-avatar');
    avatar.setAttribute('aria-hidden', 'true');
    const body = el('span', 'subscription-info');
    const level = author.level || (author.paid ? 'Платная подписка' : 'Подписка');
    body.append(text('strong', title),
      text('small', `boosty.to/${author.blog} · ${level}${author.paused ? ' · приостановлена' : ''}`));
    label.append(checkbox, avatar, body);
    list.append(label);
  }
  if (!visible.length && subscriptionItems.length) {
    list.append(empty('Нет подходящих авторов', 'Попробуйте другой запрос.'));
  }
  updateSubscriptionSelection(visible);
}

function updateSubscriptionSelection(visible = visibleSubscriptions()) {
  const selected = subscriptionItems.filter(author => author.selected).length;
  const disabled = subscriptionPending || !subscriptionItems.length;
  const limitReached = selected >= subscriptionLimit;
  $('subscriptionSearch').disabled = disabled;
  $('subscriptionMaxPosts').disabled = disabled;
  $('subscriptionSelectAll').disabled = disabled || limitReached || visible.every(author => author.selected);
  $('subscriptionSelectNone').disabled = disabled || selected === 0;
  $('subscriptionSubmit').disabled = disabled || selected === 0;
  $('subscriptionSubmit').textContent = subscriptionPending ? 'Запускаем импорт…' : 'Создать / повторно загрузить архивы';
  $('subscriptionSelected').textContent = subscriptionItems.length
    ? `Выбрано: ${selected} из ${subscriptionLimit} за один запуск` : '';
  for (const [index, checkbox] of [...$('subscriptionList').querySelectorAll('input')].entries()) {
    checkbox.checked = visible[index].selected;
    checkbox.disabled = disabled || (limitReached && !checkbox.checked);
  }
}

async function submitSubscriptionImport() {
  const authors = subscriptionItems.filter(author => author.selected).map(author => author.blog);
  if (subscriptionPending || !authors.length || authors.length > subscriptionLimit) return;
  subscriptionPending = true;
  updateSubscriptionSelection();
  $('subscriptionError').textContent = '';
  try {
    const body = {
      authors, maxPosts:Number($('subscriptionMaxPosts').value),
      includeComments:$('optionComments').checked, includeFiles:$('optionFiles').checked,
      includeVideos:$('optionVideo').checked, includeAudio:$('optionAudio').checked,
      autoSync:$('optionSync').checked
    };
    const result = await api('/api/subscriptions/import', {method:'POST', body});
    if ($('subscriptionDialog').open) {
      $('subscriptionDialog').close();
      nav('authors');
    } else if (state.page === 'authors') {
      refreshImports();
    }
    const count = result.imports?.length || 0;
    toast(count ? `Начат поиск публикаций у ${count} авторов. Архивы появятся в медиатеке.`
      : 'Выбранные авторы уже обрабатываются.');
  } catch (error) {
    if ($('subscriptionDialog').open) $('subscriptionError').textContent = error.message;
    else toast(error.message, true);
  } finally {
    subscriptionPending = false;
    updateSubscriptionSelection();
  }
}
async function refreshImports(){
  clearTimeout(importRefreshTimer);
  if (!state.user || state.page !== 'authors') return;
  const request = ++importRequest;
  const target = $('authorImports');
  try {
    const [items,settings] = await Promise.all([api('/api/imports'),api('/api/settings')]);
    if (state.page !== 'authors' || request !== importRequest) return;
    $('syncSummary').textContent=settings.syncIntervalHours>0?'Проверка по расписанию каждые '+settings.syncIntervalHours+' ч · авторов с автосинхронизацией: '+items.filter(i=>i.autoSync).length:'Автоматический планировщик отключён администратором';
    target.replaceChildren();
    if(!items.length){target.append(empty('Импортов пока нет','Подключите Boosty и выберите авторов для создания копий.'));return;}
    for(const item of items.slice(0,50)){
      const card=el('article','import-item');const info=el('div','import-main');
      info.append(text('strong',item.title||item.author));
      let status={queued:'Ожидает',running:'Поиск постов…',done:'Поиск завершён',failed:'Ошибка поиска',canceled:'Поиск остановлен'}[item.state]||item.state;
      if(item.limited)status+=' · достигнут лимит поиска';
      info.append(text('div',`${status} · просмотрено ${item.scanned}, добавлено ${item.queued}, пропущено ${item.skipped}`,'muted small'));
      if (item.lastCheckedAt && !item.lastCheckedAt.startsWith('0001-')) {
        const checked = new Date(item.lastCheckedAt).toLocaleString('ru-RU');
        info.append(text('div', `Последняя проверка: ${checked}`, 'muted small'));
      }
      if(item.autoSync)info.append(text('div','Автопроверка новых публикаций включена','muted small'));
      if(item.error)info.append(text('div',item.error,'error'));
      card.append(info);
      const b=text('button','Открыть автора','tiny-btn');b.onclick=()=>chooseAuthor(item.author);card.append(b);
      if(!['queued','running'].includes(item.state)&&permissionValue('createArchives')){
        const sync=text('button','Синхронизировать сейчас','tiny-btn');sync.onclick=()=>synchronizeArchives(item.author);card.append(sync);
      }
      if(['done','failed','canceled'].includes(item.state)&&(permissionValue('autoArchive')||item.autoSync)){
        const toggle=text('button',item.autoSync?'Выключить автопроверку':'Включить автопроверку','tiny-btn secondary');
        toggle.onclick=async()=>{
          toggle.disabled=true;
          try{await api('/api/imports/'+encodeURIComponent(item.id)+'/schedule',{method:'PUT',body:{autoSync:!item.autoSync}});await refreshImports();toast(item.autoSync?'Автопроверка отключена':'Автопроверка включена');}
          catch(e){toast(e.message,true);toggle.disabled=false;}
        };
        card.append(toggle);
      }
      if(item.state==='running'||item.state==='queued'){const cancel=text('button','Остановить поиск','tiny-btn delete');cancel.onclick=async()=>{if(!confirm('Остановить поиск новых постов автора? Уже поставленные в очередь загрузки останутся.'))return;try{await api('/api/imports/'+encodeURIComponent(item.id)+'/cancel',{method:'POST'});refreshImports()}catch(e){toast(e.message,true)}};card.append(cancel)}
      target.append(card);
    }
    if(items.some(i=>i.state==='queued'||i.state==='running')){
      importRefreshTimer=setTimeout(refreshImports,3500);
    }
  } catch (error) {
    if (state.page === 'authors' && request === importRequest) {
      target.replaceChildren(text('p', error.message, 'error'));
    }
  }
}
function subscriptionEvents(){
  $('pickSubscriptions').addEventListener('click',openSubscriptionWizard);
  $('pickSubscriptionsFromBoosty').addEventListener('click',openSubscriptionWizard);
  $('closeSubscriptions').addEventListener('click',()=>{$('subscriptionDialog').close();});
  $('subscriptionSearch').addEventListener('input', renderSubscriptions);
  $('subscriptionSelectAll').onclick = () => {
    let remaining = subscriptionLimit - subscriptionItems.filter(author => author.selected).length;
    for (const author of visibleSubscriptions()) {
      if (!remaining) break;
      if (author.selected) continue;
      author.selected = true;
      remaining--;
    }
    updateSubscriptionSelection();
  };
  $('subscriptionSelectNone').onclick = () => {
    for (const author of subscriptionItems) author.selected = false;
    updateSubscriptionSelection();
  };
  $('subscriptionSubmit').onclick = submitSubscriptionImport;
  $('refreshImports').onclick = refreshImports;
}

async function synchronizeArchives(author) {
  if(!permissionValue('createArchives'))return;
  if(!confirm(author?'Проверить новые посты автора '+author+' и обновить его сохранённые публикации?':'Проверить новые посты импортированных авторов и обновить сохранённые публикации?'))return;
  try {
    const result=await api('/api/sync',{method:'POST',body:{author}});
    toast('Посты в очереди: '+result.posts+' · поиск авторов: '+result.authors+(result.limited?' · лимит очереди, повторите после завершения':''));
    refreshImports();refreshJobs();
  }catch(e){toast(e.message,true)}
}
async function changeSyncSchedule(author,enabled) {
  if(!confirm((enabled?'Включить':'Отключить')+' автосинхронизацию '+(author||'всех сохранённых публикаций и импортированных авторов')+'?'))return;
  try {
    const r=await api('/api/sync/schedule',{method:'PUT',body:{author,enabled}});
    toast('Настройки обновлены: '+r.posts+' постов, '+r.authors+' авторов');
    refreshImports();refreshJobs();
  }catch(e){toast(e.message,true)}
}
