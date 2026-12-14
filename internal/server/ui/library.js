'use strict';
// Archive organization, author bookmarks and explicit read-only sharing.
let activeShareId = '';
let shareRequestSerial = 0;
let shareReady = false;
let shareChanging = false;
let archiveFilter = '';
let authorsCache = [];
let sharedQuerySerial = 0;
let catalogTimer;
let searchTimer;

let libraryQuerySerial = 0;
let libraryCatalogPage = 1;
let sharedCatalogPage = 1;
let libraryCatalogPages = 0;
let sharedCatalogPages = 0;
const CATALOG_PAGE_SIZE = 20;

function openLibrary(status) {
  $('archiveStateFilter').value = status;
  $('archiveTextSearch').value = '';
  $('archiveAuthorFilter').value = '';
  $('archiveCategoryFilter').value='';
  $('archiveTagFilter').value='';
  archiveFilter = '';
  libraryCatalogPage = 1;
  nav('library');
}
function catalogSort(id) {
  return {sort:'published',order:$(id)?.value==='oldest'?'asc':'desc'};
}
function catalogPageControls(prefix,page,pages) {
  $(prefix+'Prev').disabled=page<=1;
  $(prefix+'Next').disabled=pages===0||page>=pages;
  $(prefix+'Prev').parentElement.hidden=pages<=1;
  $(prefix+'PageInfo').textContent=pages?'Страница '+page+' из '+pages:'Страниц нет';
}
async function refreshLibraryCatalog(reset=false) {
  if(!state.user)return;
  refreshArchiveLabelSuggestions();
  clearTimeout(catalogTimer);
  if(reset)libraryCatalogPage=1;
  const serial=++libraryQuerySerial;
  const qs=new URLSearchParams({scope:'mine',page:String(libraryCatalogPage),perPage:String(CATALOG_PAGE_SIZE),...catalogSort('archiveSort')});
  const author=$('archiveAuthorFilter').value;
  const q=$('archiveTextSearch').value.trim();
  const status=$('archiveStateFilter').value;
  if(author)qs.set('author',author);
  if(q)qs.set('q',q);
  if(status)qs.set('status',status);
  const category=$('archiveCategoryFilter').value.trim(),tag=$('archiveTagFilter').value.trim();
  if(category)qs.set('category',category);
  if(tag)qs.set('tag',tag);
  $('archiveSearchStatus').textContent='Поиск архивов…';
  try {
    const page=await api('/api/catalog?'+qs.toString());
    if(serial!==libraryQuerySerial)return;
    libraryCatalogPages=page.pages;
    libraryCatalogPage = Math.min(page.page, page.pages || 1);
    if (page.pages && page.page > page.pages) return refreshLibraryCatalog();
    renderInventory($('libraryJobs'), page.items, 'Архивы не найдены', 'Измените фильтры или сохраните публикацию.');
    $('archiveSearchStatus').textContent='Найдено: '+page.total;
    catalogPageControls('archive',libraryCatalogPage,page.pages);
    $('deleteAuthorArchives').disabled=!author;
    $('exportAuthorMedia').disabled=!author;
    $('deleteAuthorArchives').hidden=!author||!permissionValue('deleteArchives');
  }catch(e){if(serial===libraryQuerySerial){$('archiveSearchStatus').textContent='Ошибка поиска';toast(e.message,true)}}
}


function libraryAction(label, handler, cssClass = '') {
  const button = text('button', label, 'tiny-btn ' + cssClass);
  button.type = 'button';
  button.addEventListener('click', handler);
  return button;
}
async function loadAuthors() {
  if (!state.user) return;
  try {
    authorsCache = await api('/api/authors');
    updateSavedFeedAuthors(authorsCache);
    const filter = $('archiveAuthorFilter');
    if (filter) {
      const selected = archiveFilter;
      filter.replaceChildren();
      const all = el('option'); all.value = ''; all.textContent = 'Все авторы'; filter.append(all);
      authorsCache.forEach(a => {
        const opt = el('option'); opt.value = a.name; opt.textContent = `${a.name} (${a.archives})`;
        filter.append(opt);
      });
      if (authorsCache.some(a => a.name === selected)) filter.value = selected;
      else { archiveFilter = ''; filter.value = ''; }
    }
    const pins = $('savedAuthors');
    if (pins) {
      pins.replaceChildren();
      const bookmarked = authorsCache.filter(a => a.pinned || a.archives > 0);
      if (!bookmarked.length) pins.append(empty('Пока нет избранных авторов', 'Сохраните имя автора, чтобы быстро возвращаться к его постам.'));
      bookmarked.forEach(a => {
        const card = el('article', 'author-row');
        const name = el('div', 'author-name');
        name.append(text('strong', a.name));
        name.append(text('small', `${a.archives} архивных публикаций`, 'muted'));
        card.append(name);
        const publications = libraryAction('Публикации', () => chooseAuthor(a.name));
        publications.append(glyph('arrow-right'));
        card.append(publications);
        if(a.pinned)card.append(libraryAction('Убрать из избранного', () => unpin(a.name), 'secondary'));
        if(a.archives>0&&permissionValue('deleteArchives'))card.append(libraryAction('Удалить публикации',()=>deleteAuthorArchives(a.name),'delete'));
        pins.append(card);
      });
    }
    const active = state.feedAuthor;
    if ($('pinFeedAuthor')) {
      $('pinFeedAuthor').hidden = !active;
      const pinned = authorsCache.some(a => a.name === active && a.pinned);
      $('pinFeedAuthor').replaceChildren(glyph(pinned ? 'star-filled' : 'star'), pinned ? 'Автор сохранён' : 'Сохранить автора');
    }
  } catch(err) { toast(err.message, true); }
}
async function pinAuthor(name) {
  name = String(name || '').trim();
  if (!name) return toast('Укажите автора', true);
  try { await api('/api/authors', {method:'POST',body:{author:name}}); await loadAuthors(); toast('Автор добавлен в избранное'); return true; }
  catch(e) { toast(e.message,true); }
}
async function unpin(name) {
  if (!confirm(`Удалить «${name}» из избранных? Сохранённые архивы останутся.`)) return;
  try { await api('/api/authors/'+encodeURIComponent(name),{method:'DELETE'}); await loadAuthors(); }
  catch(e) { toast(e.message,true); }
}
async function chooseAuthor(name) {
  if (!nav('browse')) return;
  $('feedAuthor').value = name;
  await loadFeed(true);
}
async function verifyArchiveUI(job) {
  try {
    toast('Проверяем контрольные суммы файлов…');
    const result = await api(`/api/jobs/${encodeURIComponent(job.id)}/verify`,{method:'POST'});
    const htmlProblem = result.htmlState === 'missing' ? ' HTML отсутствует.' : result.htmlState === 'damaged' ? ' HTML повреждён или небезопасен.' : '';
    if(result.valid) toast(result.partial?`Все ${result.verified} медиафайлов проверены, HTML присутствует, но копия публикации частичная`:`Архив проверен: ${result.verified} медиафайлов, HTML присутствует`,Boolean(result.partial));
    else toast(`Проверка медиа: исправно ${result.verified}; повреждено ${result.damaged}; отсутствует ${result.missing}; без SHA-256 ${result.unchecked}.${htmlProblem} Для исправления попробуйте «Обновить».`,true);
  } catch(err) { toast(err.message,true); }
}
async function deleteArchivedPost(job) {
  if (!confirm(`Переместить «${job.title||job.postId}» (${job.author}) в корзину? Общий доступ будет отозван, архив можно восстановить.`)) return;
  try {
    const result = await api('/api/jobs/'+encodeURIComponent(job.id), {method:'DELETE'});
    toast(`Перемещено в корзину: ${result.trashed}`);
    await refreshJobs(); await loadAuthors(); await refreshShared(); await refreshTrash();
  } catch(e) { toast(e.message,true); }
}
async function deleteAuthorArchives(author = $('archiveAuthorFilter').value) {
  if(!author) return toast('Выберите автора для удаления',true);
  const expected = `Переместить ВСЕ ваши архивы автора ${author} в корзину? Общий доступ будет отозван. Введите имя автора для подтверждения:`;
  const typed = prompt(expected);
  if (typed === null) return;
  if (typed !== author) return toast('Имя автора не совпадает, удаление отменено',true);
  try {
    const r = await api(`/api/authors/${encodeURIComponent(author)}/archives`, {method:'DELETE',body:{confirm:typed}});
    toast(`Перемещено в корзину публикаций автора ${author}: ${r.trashed}`);
    archiveFilter=''; await refreshJobs(); await loadAuthors(); await refreshShared(); await refreshTrash();
  } catch(e) { toast(e.message,true); }
}

async function refreshShared(reset=false) {
  if(!state.user)return;
  clearTimeout(searchTimer);
  if(reset)sharedCatalogPage=1;
  const serial=++sharedQuerySerial;
  const author=$('sharedAuthorSearch')?.value.trim()||'';
  const q=$('sharedTextSearch')?.value.trim()||'';
  const qs=new URLSearchParams({scope:'shared',page:String(sharedCatalogPage),perPage:String(CATALOG_PAGE_SIZE),...catalogSort('sharedSort')});
  if(author)qs.set('author',author);
  if(q)qs.set('q',q);
  $('sharedSearchStatus').textContent='Поиск архивов…';
  try {
    const page=await api('/api/catalog?'+qs.toString());
    if(serial!==sharedQuerySerial)return;
    sharedCatalogPages=page.pages;
    sharedCatalogPage = Math.min(page.page, page.pages || 1);
    if (page.pages && page.page > page.pages) return refreshShared();
    renderInventory($('sharedJobs'), page.items, 'Архивы не найдены',
      'Уточните автора или название публикации.', {shared:true});
    $('sharedSearchStatus').textContent='Найдено: '+page.total;
    catalogPageControls('shared',sharedCatalogPage,page.pages);
  }catch(e){if(serial===sharedQuerySerial){$('sharedSearchStatus').textContent='Ошибка загрузки';toast(e.message,true)}}
}
function shareDialogCurrent(id, serial) {
  return $('shareDialog').open && activeShareId===id && shareRequestSerial===serial;
}
function shareControls() {
  const blocked=!shareReady||shareChanging;
  $('shareEveryone').disabled=blocked||(!permissionValue('sharePublic')&&!$('shareEveryone').checked);
  $('shareUsername').disabled=blocked;
  $('shareForm').querySelector('button[type="submit"]').disabled=blocked;
  for(const button of $('shareParticipants').querySelectorAll('button'))button.disabled=blocked;
}
async function openShareDialog(job) {
  activeShareId=job.id;
  shareRequestSerial++;
  shareReady=false;
  shareChanging=false;
  $('shareDialogTitle').textContent = 'Доступ: ' + (job.title||job.postId);
  $('shareUsername').value = '';
  $('shareEveryone').checked=false;
  $('shareForm').hidden=!permissionValue('shareDirect');
  shareControls();
  openDialog('shareDialog');
  await refreshShares();
}
async function refreshShares() {
  if (!activeShareId||!$('shareDialog').open) return;
  const id=activeShareId, serial=++shareRequestSerial;
  const list=$('shareParticipants');
  shareReady=false;
  shareControls();
  $('shareRetry').hidden=true;
  list.replaceChildren(text('p','Загружаем права доступа…','muted'));
  list.setAttribute('aria-busy','true');
  try {
    const result=await api(`/api/jobs/${encodeURIComponent(id)}/shares`,{signal:AbortSignal.timeout(12000)});
    if(!shareDialogCurrent(id,serial))return;
    $('shareEveryone').checked=Boolean(result.everyone);
    list.replaceChildren();
    if (!result.users.length) list.append(text('p',result.everyone?'Индивидуальных разрешений пока нет. Общий доступ включён.':'Других пользователей с доступом пока нет.','muted'));
    result.users.forEach(username=>{
      const row=el('div','participant-row');row.append(text('strong',username));
      row.append(libraryAction('Отозвать', async()=>{
        if (!shareDialogCurrent(id,serial)||!shareReady||shareChanging) return;
        if (!confirm(`Отозвать доступ у ${username}?`)) return;
        await changeShare(id,serial,'shares','DELETE',{username},'Доступ отозван');
      },'delete'));
      list.append(row);
    });
    shareReady=true;
  } catch(e) {
    if(!shareDialogCurrent(id,serial))return;
    list.replaceChildren(text('p',e.message,'error'));
    $('shareRetry').hidden=false;
  } finally {
    if(shareDialogCurrent(id,serial)){
      list.setAttribute('aria-busy','false');
      shareControls();
    }
  }
}
async function changeShare(id,serial,path,method,body,message) {
  if(!shareDialogCurrent(id,serial)||!shareReady||shareChanging)return;
  shareChanging=true;
  shareControls();
  try {
    await api(`/api/jobs/${encodeURIComponent(id)}/${path}`,{method,body});
    if(!shareDialogCurrent(id,serial))return;
    if(method==='POST')$('shareUsername').value='';
    toast(message);
  } catch(e) {
    if(shareDialogCurrent(id,serial))toast(e.message,true);
  } finally {
    // On failure the persisted result may be ambiguous. Re-read the
    // authoritative state rather than guessing or re-enabling stale controls.
    if(shareDialogCurrent(id,serial)){
      shareChanging=false;
      await refreshShares();
      refreshJobs();
    }
  }
}
async function addShare(event) {
  event.preventDefault();
  const username=$('shareUsername').value.trim();
  if (!username || !activeShareId) return;
  await changeShare(activeShareId,shareRequestSerial,'shares','POST',{username},'Доступ предоставлен');
}
async function refreshTrash() {
  const panel=$('trashPanel');
  if(!panel)return;
  panel.hidden=!permissionValue('deleteArchives');
  if(panel.hidden)return;
  const node=$('trashJobs');
  try {
    const jobs=await api('/api/trash');
    const picker=$('trashAuthorFilter'), selected=picker.value;
    picker.replaceChildren(new Option('Выберите автора',''));
    for(const author of [...new Set(jobs.map(j=>j.author))].sort())picker.add(new Option(author,author));
    picker.value=[...picker.options].some(o=>o.value===selected)?selected:'';
    $('purgeAuthorTrash').disabled=!picker.value||purgeAuthorBusy;
    node.replaceChildren();
    if(!jobs.length){node.append(empty('Корзина пуста','Удалённые архивы появятся здесь.'));return;}
    for(const job of jobs){
      const row=el('article','job-item trash-item');
      const body=el('div','job-main');
      body.append(text('div',job.title||job.postId,'job-title'));
      body.append(text('div',[job.author,feedDate(job.publishTime),'удалён '+new Date(job.deletedAt).toLocaleString('ru-RU')].filter(Boolean).join(' · '),'job-sub'));
      const actions=el('div','job-buttons');
      actions.append(libraryAction('Восстановить',async()=>{
        try {await api('/api/trash/'+encodeURIComponent(job.id)+'/restore',{method:'POST'});toast('Архив восстановлен; прежний общий доступ не возвращён.');await refreshTrash();await refreshJobs();await loadAuthors();}
        catch(err){toast(err.message,true);}
      }));
      actions.append(libraryAction('Удалить навсегда',async()=>{
        if(!confirm('Окончательно удалить «'+(job.title||job.postId)+'» вместе с медиафайлами? Восстановить будет нельзя.'))return;
        try {await api('/api/trash/'+encodeURIComponent(job.id),{method:'DELETE'});toast('Архив удалён окончательно');await refreshTrash();refreshOwnStorage(true);}
        catch(err){toast(err.message,true);}
      },'delete'));
      body.append(actions);row.append(body);node.append(row);
    }
  }catch(err){node.replaceChildren();node.append(text('p','Не удалось загрузить корзину','error'));toast(err.message,true);}
}
let activeRevisionJobID='';

async function openRevisionsDialog(job){
  activeRevisionJobID=job.id;
  $('revisionsDialogTitle').textContent='Версии: '+(job.title||job.postId);
  openDialog('revisionsDialog');
  await refreshRevisions();
}

async function refreshRevisions(){
  if(!activeRevisionJobID)return;
  const node=$('revisionsList');node.replaceChildren(text('p','Загрузка истории…','muted'));
  const owner=activeRevisionJobID;
  try{
    const versions=await api('/api/jobs/'+encodeURIComponent(owner)+'/revisions');
    if(owner!==activeRevisionJobID)return;
    node.replaceChildren();
    if(!versions.length){
      node.append(empty('История пока пуста','Предыдущие версии появятся после обновления сохранённого поста.'));
      return;
    }
    for(const version of versions){
      const row=el('div','participant-row');
      const info=el('div');
      info.append(text('strong',version.title||'Предыдущая версия'));
      info.append(text('p',(version.capturedAt?new Date(version.capturedAt).toLocaleString('ru-RU'):'Дата неизвестна')+' · файлов: '+version.assetCount,'muted small'));
      if(version.subscription)info.append(text('p','Подписка при сохранении: '+(version.subscription.level||'уровень не указан'),'muted small'));
      const actions=el('div','job-buttons');
      actions.append(safeLink('Просмотр','/library/'+encodeURIComponent(owner)+'/revisions/'+encodeURIComponent(version.id)+'/'));
      if(permissionValue('createArchives'))actions.append(libraryAction('Восстановить',async()=>{
        if(!confirm('Вернуть версию от '+new Date(version.capturedAt).toLocaleString('ru-RU')+'? Текущая копия сохранится в истории, прежние общие разрешения будут отозваны, автоматическая синхронизация отключится.'))return;
        try{
          await api('/api/jobs/'+encodeURIComponent(owner)+'/revisions/'+encodeURIComponent(version.id)+'/restore',{method:'POST'});
          toast('Версия восстановлена; общий доступ отозван.');
          await refreshRevisions();await refreshJobs();await refreshShared();
        }catch(e){toast(e.message,true)}
      }));
      row.append(info,actions);node.append(row);
    }
  }catch(e){if(owner===activeRevisionJobID&&$('revisionsDialog').open){node.replaceChildren(text('p','Не удалось прочитать версии','error'));toast(e.message,true)}}
}
let labelJobID='',labelBatchIDs=[];
function refreshArchiveLabelSuggestions(){
  const categories=new Map(),tags=new Map();
  for(const job of state.jobs||[]){
    if(job.deletedAt||job.ownerId!==state.user?.id)continue;
    if(job.category)categories.set(job.category.toLocaleLowerCase(),job.category);
    for(const tag of job.tags||[])tags.set(tag.toLocaleLowerCase(),tag);
  }
  for(const [id,items] of [['archiveCategoryOptions',categories],['archiveTagOptions',tags]]){
    const values=[...items.values()].sort((a,b)=>a.localeCompare(b,'ru')).slice(0,500);
    const list=$(id);
    if(JSON.stringify([...list.options].map(o=>o.value))!==JSON.stringify(values)){
      list.replaceChildren(...values.map(v=>new Option(v,v)));
    }
  }
  if(!$('archiveLabelsDialog').open)return;
  refreshArchiveTagChoices();
}
function refreshArchiveTagChoices(){
  const input=$('archiveTagSuggestion');
  const q=input.value.trim().toLocaleLowerCase();
  const options=[...$('archiveTagOptions').options].map(o=>o.value);
  const target=$('archiveTagChoices'),matches=options.filter(v=>!q||v.toLocaleLowerCase().includes(q)).slice(0,12);
  if(JSON.stringify([...target.children].map(n=>n.textContent))===JSON.stringify(matches))return;
  target.replaceChildren();
  for(const tag of matches){
    target.append(libraryAction(tag,()=>{
      const field=$('archiveTagsEdit'),existing=field.value.split(',').map(v=>v.trim()).filter(Boolean);
      if(existing.some(v=>v.toLocaleLowerCase()===tag.toLocaleLowerCase()))return;
      if(existing.length>=12){$('archiveLabelsError').textContent='До 12 тегов';return}
      field.value=[...existing,tag].join(', ');
      input.value='';refreshArchiveTagChoices();field.focus();
    }));
  }
}
function openArchiveLabelsBatch(jobs){
  if(!jobs.length||jobs.length>100||jobs.some(j=>['queued','running'].includes(j.state)))return;
  labelJobID='';labelBatchIDs=jobs.map(j=>j.id);
  $('archiveLabelsTitle').textContent='Выбрано архивов: '+jobs.length;
  $('archiveCategoryEdit').value='';$('archiveTagsEdit').value='';$('archiveDropTags').value='';
  $('archiveBatchOptions').hidden=false;$('archiveBatchSetCategory').checked=false;
  $('archiveCategoryEdit').disabled=true;
  $('archiveTagsLabel').textContent='Добавить теги через запятую';
  $('archiveLabelsError').textContent='';$('archiveTagSuggestion').value='';
  refreshArchiveLabelSuggestions();refreshArchiveTagChoices();openDialog('archiveLabelsDialog');
}
function openArchiveLabels(job){
  labelBatchIDs=[];$('archiveBatchOptions').hidden=true;$('archiveCategoryEdit').disabled=false;
  $('archiveTagsLabel').textContent='Теги через запятую';
  $('archiveTagSuggestion').value='';refreshArchiveLabelSuggestions();refreshArchiveTagChoices();
  labelJobID=job.id;
  $('archiveLabelsTitle').textContent=job.title||job.author;
  $('archiveCategoryEdit').value=job.category||'';
  $('archiveTagsEdit').value=(job.tags||[]).join(', ');
  $('archiveLabelsError').textContent='';
  openDialog('archiveLabelsDialog');
}
async function saveArchiveLabels(event){
  event.preventDefault();
  const id=labelJobID,ids=[...labelBatchIDs],button=$('archiveLabelsSubmit');
  if((!id&&!ids.length)||button.disabled)return;
  button.disabled=true;
  const error=$('archiveLabelsError');error.textContent='';
  try{
    const category=$('archiveCategoryEdit').value.trim();
    const tags=$('archiveTagsEdit').value.split(',').map(t=>t.trim()).filter(Boolean);
    if(ids.length){
      const body={ids,addTags:tags,dropTags:$('archiveDropTags').value.split(',').map(t=>t.trim()).filter(Boolean)};
      if($('archiveBatchSetCategory').checked)body.category=category;
      await api('/api/jobs/labels',{method:'PUT',body});
    }else await api('/api/jobs/'+encodeURIComponent(id)+'/labels',{method:'PUT',body:{category,tags}});
    if(labelJobID===id&&JSON.stringify(labelBatchIDs)===JSON.stringify(ids)&&$('archiveLabelsDialog').open)$('archiveLabelsDialog').close();
    toast('Категория и теги сохранены');
    if(jobsRequest)await jobsRequest;
    await refreshJobs();
    if(state.page==='library')await refreshLibraryCatalog();
  }catch(e){if(labelJobID===id&&JSON.stringify(labelBatchIDs)===JSON.stringify(ids))error.textContent=e.message}
  finally{button.disabled=false}
}
function libraryEvents() {
  $('archiveLabelsForm').onsubmit=saveArchiveLabels;
  $('archiveBatchSetCategory').onchange=()=>{$('archiveCategoryEdit').disabled=!$('archiveBatchSetCategory').checked};
  $('archiveTagSuggestion').oninput=refreshArchiveTagChoices;
  $('archiveLabelsClose').onclick=()=>$('archiveLabelsDialog').close();
  $('archiveAuthorFilter').addEventListener('change',ev=>{
    archiveFilter=ev.target.value;
    $('deleteAuthorArchives').disabled=true;
    refreshLibraryCatalog(true);
  });
  for(const id of ['archiveTextSearch','archiveCategoryFilter','archiveTagFilter'])$(id).addEventListener('input', () => {
    libraryQuerySerial++;
    clearTimeout(catalogTimer);
    catalogTimer = setTimeout(() => refreshLibraryCatalog(true), 300);
  });
  for(const id of ['archiveStateFilter','archiveSort'])$(id).addEventListener('change',()=>refreshLibraryCatalog(true));
  $('archivePrev').addEventListener('click',()=>{if(libraryCatalogPage>1){libraryCatalogPage--;refreshLibraryCatalog()}});
  $('archiveNext').addEventListener('click',()=>{if(libraryCatalogPage<libraryCatalogPages){libraryCatalogPage++;refreshLibraryCatalog()}});
  $('deleteAuthorArchives').addEventListener('click',()=>deleteAuthorArchives());
  $('trashAuthorFilter').onchange=()=>{$('purgeAuthorTrash').disabled=purgeAuthorBusy||!$('trashAuthorFilter').value};
  $('purgeAuthorTrash').addEventListener('click',purgeSelectedAuthorTrash);
  $('deleteAllArchives').addEventListener('click',deleteAllArchives);
  $('refreshTrash').addEventListener('click',refreshTrash);
  $('revisionsDialog').addEventListener('close',()=>{if(!$('revisionsDialog').open)activeRevisionJobID=''});
  $('closeRevisions').addEventListener('click',()=>$('revisionsDialog').close());
  $('openAuthorEntry').onclick=()=>openDialog('authorEntryDialog');
  $('closeAuthorEntry').onclick=()=>$('authorEntryDialog').close();
  $('saveAuthorForm').addEventListener('submit',async event=>{
    event.preventDefault();
    const button=event.currentTarget.querySelector('button[type="submit"]');
    button.disabled=true;
    try {
      if(await pinAuthor($('saveAuthorInput').value)){
        $('saveAuthorInput').value='';
        $('authorEntryDialog').close();
      }
    } finally { button.disabled=false; }
  });
  $('pinFeedAuthor').addEventListener('click',()=>pinAuthor(state.feedAuthor));
  $('refreshShared').addEventListener('click', () => refreshShared());
  $('sharedSearchForm').addEventListener('submit',e=>{e.preventDefault();refreshShared(true)});
  for (const id of ['sharedAuthorSearch', 'sharedTextSearch']) {
    $(id).addEventListener('input', () => {
      sharedQuerySerial++;
      clearTimeout(searchTimer);
      searchTimer = setTimeout(() => refreshShared(true), 320);
    });
  }
  $('resetSharedSearch').addEventListener('click',()=>{$('sharedAuthorSearch').value='';$('sharedTextSearch').value='';refreshShared(true)});
  $('sharedSort').addEventListener('change',()=>refreshShared(true));
  $('sharedPrev').addEventListener('click',()=>{if(sharedCatalogPage>1){sharedCatalogPage--;refreshShared()}});
  $('sharedNext').addEventListener('click',()=>{if(sharedCatalogPage<sharedCatalogPages){sharedCatalogPage++;refreshShared()}});
  $('shareEveryone').addEventListener('change',async e=>{
    const enabled=e.target.checked;
    await changeShare(activeShareId,shareRequestSerial,'visibility','PUT',{everyone:enabled},enabled?'Копия доступна всем пользователям':'Общий доступ отключён');
  });
  $('shareRetry').addEventListener('click',refreshShares);
  $('shareForm').addEventListener('submit',addShare);
  $('shareDialog').addEventListener('close',()=>{
    if($('shareDialog').open)return;
    activeShareId='';
    shareRequestSerial++;
    shareReady=false;
    shareChanging=false;
    shareControls();
  });
  $('closeShare').addEventListener('click',()=>$('shareDialog').close());
}

async function deleteAllArchives() {
  const typed=prompt('Переместить ВСЕ ваши публикации в корзину и отключить автосинхронизацию? Общий доступ будет отозван. Введите УДАЛИТЬ для подтверждения. Сначала остановите активные загрузки.');
  if(typed!=='УДАЛИТЬ')return;
  try{
    const r=await api('/api/jobs',{method:'DELETE',body:{confirm:typed}});
    toast('Перемещено в корзину: '+r.trashed);
    await refreshJobs();await loadAuthors();await refreshTrash();
  }catch(e){toast(e.message,true)}
}

let purgeAuthorBusy=false;
async function purgeSelectedAuthorTrash() {
  if(purgeAuthorBusy||!permissionValue('deleteArchives'))return;
  const author=$('trashAuthorFilter').value;
  if(!author)return;
  const typed=prompt('Безвозвратно удалить все публикации автора '+author+' из корзины? Введите имя автора для подтверждения.');
  if(typed!==author)return;
  purgeAuthorBusy=true;
  const button=$('purgeAuthorTrash');button.disabled=true;
  let done=0;
  try{
    const jobs=(await api('/api/trash')).filter(j=>j.author===author);
    for(const j of jobs){
      await api('/api/trash/'+encodeURIComponent(j.id),{method:'DELETE'});
      done++;button.textContent='Удалено '+done+' / '+jobs.length;
    }
    toast('Окончательно удалено: '+done);
  }catch(e){toast('Удалено: '+done+'. '+e.message,true)}
  finally{purgeAuthorBusy=false;button.textContent='Удалить автора из корзины навсегда';await refreshTrash();refreshOwnStorage(true)}
}
