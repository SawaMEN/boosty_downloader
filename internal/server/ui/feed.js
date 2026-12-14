'use strict';

const homeFeedPageSize = 24;
const homeFeedParallel = 4;
let homeDirectory;
let homeDirectoryRequest;
let homeFeedRun;
let homeFeedMode = 'selected';
let homeFeedAuthor;
let homeFeedSelection;
let feedSearchTimer;
let feedSearchRequest;
let feedSearchMatches = [];
let feedSearchStatus = '';
const feedPinsPending = new Set();

function authorInitial(author) {
  return (Array.from(author?.trim() || '')[0] || '').toLocaleUpperCase('ru-RU');
}

function renderAuthorAvatar(node, nickname, source) {
  const initial = text('span', authorInitial(nickname));
  node.replaceChildren(initial);
  node.setAttribute('aria-hidden', 'true');
  if (typeof source !== 'string' || !source.startsWith('/api/author-avatar/')) return node;
  const image = el('img', 'author-avatar-photo', {alt:'', loading:'lazy', decoding:'async'});
  image.addEventListener('load', () => { initial.hidden = true; }, {once:true});
  image.addEventListener('error', () => image.remove(), {once:true});
  image.src = source;
  node.append(image);
  return node;
}

function publicationMillis(stamp) {
  if (!Number.isFinite(stamp) || stamp <= 0 || stamp > 253402300799999) return 0;
  return stamp >= 100_000_000_000 ? stamp : stamp * 1000;
}

function feedDate(stamp) {
  const millis = publicationMillis(stamp);
  return millis
    ? new Date(millis).toLocaleDateString('ru-RU', {day:'numeric', month:'short', year:'numeric'})
    : '';
}

function feedCard(post, author, eagerCover = false) {
  const button = el('button', 'feed-card', {type:'button'});
  const cover = el('span', 'feed-cover', {'aria-hidden':'true'});
  const kind = {ok_video:'play', audio_file:'audio', image:'image', file:'download'}[post.mediaKind] || 'post';
  cover.append(glyph(kind));
  if (post.hasAccess && Number.isInteger(post.coverIndex) && permissionValue('streamMedia')) {
    const image = el('img', '', {alt:'', loading:eagerCover ? 'eager' : 'lazy', decoding:'async'});
    image.addEventListener('error', () => image.remove(), {once:true});
    image.src = previewImageURL(post.url, post.coverIndex);
    cover.append(image);
  }
  if (post.hasAccess && post.duration > 0) {
    cover.append(text('span', formatVideoTime(post.duration), 'feed-duration'));
  }
  if (!post.hasAccess) cover.append(text('span', 'По подписке', 'feed-duration'));
  const details = el('span', 'feed-card-details');
  details.append(renderAuthorAvatar(el('span', 'feed-avatar'), author.blog, author.avatar));
  const label = el('span', 'feed-card-label');
  label.append(text('strong', post.title || 'Публикация', 'feed-title'));
  label.append(text('span', author.title || author.blog, 'feed-author'));
  const meta = [feedDate(post.publishTime), post.comments > 0 ? `Комментарии: ${post.comments}` : ''].filter(Boolean);
  if (meta.length) label.append(text('span', meta.join(' · '), 'meta'));
  details.append(label);
  button.append(cover, details);
  button.onclick = () => openPost(post.url).catch(error => toast(error.message, true));
  return button;
}

function feedFilterKey() {
  return 'boosty-feed-authors:' + state.user.id;
}

function readFeedSelection() {
  if (homeFeedSelection === undefined) {
    try {
      const value = JSON.parse(preferenceGet(feedFilterKey()));
      homeFeedSelection = Array.isArray(value) ? new Set(value.filter(validFeedBlog).map(blog => blog.toLowerCase())) : null;
    } catch {
      homeFeedSelection = null;
    }
  }
  return homeFeedSelection;
}

function validFeedBlog(value) {
  return typeof value === 'string' && /^[a-z\d_.-]{1,128}$/i.test(value) && value !== '.' && value !== '..';
}

function blogFromSearch(value) {
  const name = value.trim().replace(/^@/, '');
  if (validFeedBlog(name)) return name.toLowerCase();
  try {
    const url = new URL(name.startsWith('http') ? name : 'https://' + name);
    const blog = decodeURIComponent(url.pathname.split('/')[1] || '');
    if (['boosty.to', 'www.boosty.to'].includes(url.hostname) && validFeedBlog(blog)) return blog.toLowerCase();
  } catch {}
  return '';
}

function mergeFeedAuthor(directory, entry, flags) {
  if (!validFeedBlog(entry?.blog)) return;
  const blog = entry.blog.toLowerCase();
  const previous = directory.get(blog);
  directory.set(blog, {
    ...previous, ...flags, blog,
    title: entry.title || previous?.title || blog,
    avatar: entry.avatar || previous?.avatar
  });
}

function selectedFeedAuthors() {
  const saved = readFeedSelection();
  return [...(homeDirectory?.authors.values() || [])].filter(author =>
    saved ? saved.has(author.blog) : author.subscribed || author.saved);
}

function resetHomeFeed() {
  homeDirectoryRequest?.abort();
  homeFeedRun?.controller.abort();
  clearTimeout(feedSearchTimer);
  feedSearchRequest?.abort();
  homeDirectory = homeDirectoryRequest = homeFeedRun = null;
  feedSearchMatches = [];
  feedSearchStatus = '';
  $('homeFeedMore').hidden = true;
  $('homeFeedResults').removeAttribute('aria-busy');
  $('homeFeedResults').replaceChildren();
  renderAuthorSidebar();
}

function showHomeFeedEmpty(title, message, connect = false, browse = false) {
  $('homeFeedEmpty').hidden = false;
  $('homeFeedEmptyTitle').textContent = title;
  $('homeFeedEmptyText').textContent = message;
  $('homeFeedConnect').hidden = !connect || !permissionValue('connectBoosty');
  $('homeFeedBrowse').hidden = !browse;
}

function syncHomeFeed() {
  const canBrowse = permissionValue('browsePosts');
  $('feedSources').hidden = !canBrowse;
  $('openFeedSources').hidden = !canBrowse;
  $('homeFeedRefresh').hidden = !canBrowse;
  if (!canBrowse) {
    $('homeFeedStatus').textContent = '';
    showHomeFeedEmpty('Просмотр публикаций отключён', 'Сохранённые публикации доступны в разделе «Мои архивы».');
    return;
  }
  if (homeDirectory) {
    if (state.page === 'home') startHomeFeed();
    else renderAuthorSidebar();
  }
  else if (!homeDirectoryRequest && (state.boostyRevision !== undefined || state.boostyError)) loadHomeDirectory();
}

async function loadHomeDirectory() {
  const controller = new AbortController();
  const owner = state.user.id;
  homeDirectoryRequest = controller;
  $('homeFeedEmpty').hidden = true;
  $('homeFeedStatus').textContent = 'Загружаем авторов…';
  const options = timeout => ({signal:AbortSignal.any([controller.signal, AbortSignal.timeout(timeout)])});
  const [sources, subscriptions] = await Promise.allSettled([
    api('/api/feed/sources', options(10000)),
    state.boosty ? api('/api/feed/subscriptions', options(28000)) : Promise.resolve({authors:[]}),
  ]);
  if (controller.signal.aborted || state.user?.id !== owner || homeDirectoryRequest !== controller) return;
  homeDirectoryRequest = null;
  const authors = new Map();
  const listing = sources.value || {};
  for (const blog of listing.public || []) mergeFeedAuthor(authors, {blog}, {public:true});
  for (const blog of listing.saved || []) mergeFeedAuthor(authors, {blog}, {saved:true});
  for (const author of subscriptions.value?.authors || []) mergeFeedAuthor(authors, author, {subscribed:true});
  if (homeFeedAuthor && !authors.has(homeFeedAuthor.blog)) mergeFeedAuthor(authors, homeFeedAuthor, {temporary:true});
  homeDirectory = {
    authors,
    notices: [
      sources.status === 'rejected' ? 'Публичный список временно недоступен.' : '',
      subscriptions.status === 'rejected' || state.boostyError ? 'Не удалось получить подписки Boosty.' : '',
      subscriptions.value?.partial ? 'Boosty вернул неполный список подписок.' : '',
    ].filter(Boolean),
  };
  if (state.page === 'home') startHomeFeed();
  else renderAuthorSidebar();
}

function updateSavedFeedAuthors(list) {
  if (!homeDirectory) return;
  const saved = new Set(list.filter(item => item.pinned).map(item => item.name.toLowerCase()));
  for (const author of homeDirectory.authors.values()) {
    author.saved = saved.has(author.blog);
    if (!author.saved && !author.subscribed && !author.public && !author.temporary) homeDirectory.authors.delete(author.blog);
  }
  for (const blog of saved) mergeFeedAuthor(homeDirectory.authors, {blog}, {saved:true});
  renderAuthorSidebar();
  if (state.page === 'home') startHomeFeed();
}

function showFeedMode(mode, author = undefined) {
  homeFeedMode = mode;
  homeFeedAuthor = author;
  nav('home');
  if (homeDirectory || author) startHomeFeed();
}

function startHomeFeed() {
  const selected = selectedFeedAuthors();
  let active;
  if (homeFeedMode === 'all') active = [...(homeDirectory?.authors.values() || [])].filter(author => !author.temporary);
  else if (homeFeedMode === 'author') active = homeFeedAuthor ? [homeDirectory?.authors.get(homeFeedAuthor.blog) || homeFeedAuthor] : [];
  else active = selected;
  const key = homeFeedMode + ':' + active.map(author => author.blog).join(',');
  renderAuthorSidebar(selected);
  if (homeFeedRun?.key === key) return;
  homeFeedRun?.controller.abort();
  const run = {
    controller:new AbortController(),
    sources:active.map(author => ({author, posts:[], offset:'', pages:new Set(['']), more:true, failed:false})),
    shown:[],
    seen:new Set(),
    key,
    busy:false
  };
  homeFeedRun = run;
  $('homeFeedTitle').textContent = homeFeedMode === 'author' ? active[0]?.title || 'Лента' : homeFeedMode === 'all' ? 'Все публикации' : 'Выбранные авторы';
  $('homeFeedScope').textContent = homeFeedMode === 'author' ? '@' + (active[0]?.blog || '') : active.length ? 'Авторов в ленте: ' + active.length : '';
  $('homeFeedArchive').hidden = homeFeedMode !== 'author' || !permissionValue('createArchives');
  $('homeFeedResults').replaceChildren();
  $('homeFeedMore').hidden = true;
  $('homeFeedStatus').textContent = homeDirectory?.notices.join(' ') || '';
  if (!active.length) {
    $('homeFeedResults').removeAttribute('aria-busy');
    showHomeFeedEmpty(
      homeFeedMode === 'selected' ? 'Выберите авторов' : 'Добавьте авторов',
      state.boosty ? 'Найдите автора слева и добавьте его в выбранные.' : 'Откройте публичного автора по нику или подключите Boosty для списка подписок.',
      !state.boosty, true
    );
    return;
  }
  $('homeFeedEmpty').hidden = true;
  loadHomeFeedPage(run);
}

function newestFeedFirst(a, b) {
  return publicationMillis(b.publishTime) - publicationMillis(a.publishTime) || a.url.localeCompare(b.url);
}

async function loadHomeFeedPage(run) {
  if (run.busy) return;
  run.busy = true;
  const signal = run.controller.signal;
  const more = $('homeFeedMore');
  const status = $('homeFeedStatus');
  const result = $('homeFeedResults');
  const pending = run.sources.filter(source => !source.posts.length && source.more);
  more.disabled = true;
  result.setAttribute('aria-busy', 'true');
  $('homeFeedEmpty').hidden = true;
  const showProgress = (checked, total) => {
    status.textContent = total > 1 ? `Загружаем публикации · ${checked} из ${total} авторов` : 'Загружаем публикации…';
  };
  async function fetchPage(source) {
    try {
      const query = new URLSearchParams({author:source.author.blog});
      if (source.offset) query.set('offset', source.offset);
      const data = await api('/api/feed?' + query, {
        signal:AbortSignal.any([signal, AbortSignal.timeout(38000)])
      });
      if (signal.aborted) return;
      if (!Array.isArray(data.posts)) throw new Error('Некорректный список публикаций');
      source.failed = false;
      if (data.authorName && source.author.title === source.author.blog) source.author.title = data.authorName;
      if (data.avatar) source.author.avatar = data.avatar;
      const known = homeDirectory?.authors.get(source.author.blog);
      if (homeDirectory && (!known || known.temporary)) {
        mergeFeedAuthor(homeDirectory.authors, source.author, {public:true, temporary:false});
      }
      if (homeFeedMode === 'author' && source.author.blog === homeFeedAuthor?.blog) {
        $('homeFeedTitle').textContent = source.author.title;
      }
      source.posts = data.posts.filter(post => typeof post.url === 'string').sort(newestFeedFirst);
      source.offset = data.nextOffset || '';
      source.more = Boolean(data.hasMore && source.offset && !source.pages.has(source.offset));
      source.incomplete = Boolean(data.hasMore && !source.more);
      if (source.more) source.pages.add(source.offset);
    } catch {
      if (!signal.aborted) source.failed = true;
    }
  }

  try {
    let requested = 0;
    let checked = 0;
    showProgress(checked, pending.length);
    await Promise.all(Array.from({length:Math.min(homeFeedParallel, pending.length)}, async () => {
      while (requested < pending.length && !signal.aborted) {
        const source = pending[requested++];
        await fetchPage(source);
        if (!signal.aborted) showProgress(++checked, pending.length);
      }
    }));
    let added = 0;
    let backfills = 0;
    while (added < homeFeedPageSize && !signal.aborted) {
      const next = run.sources.reduce((latest, source) =>
        source.posts.length && (!latest || newestFeedFirst(source.posts[0], latest.posts[0]) < 0)
          ? source : latest, null);
      if (!next) break;
      const post = next.posts.shift();
      if (!run.seen.has(post.url)) {
        run.seen.add(post.url);
        const before = run.shown.findIndex(item => newestFeedFirst(post, item) < 0);
        const position = before === -1 ? run.shown.length : before;
        run.shown.splice(position, 0, post);
        result.insertBefore(feedCard(post, next.author, run.shown.length <= 4), result.children[position] || null);
        added++;
      }
      if (!next.posts.length && next.more && !next.failed && added < homeFeedPageSize) {
        if (backfills++ >= homeFeedPageSize) break;
        await fetchPage(next);
      }
    }
    if (signal.aborted) return;
    const failed = run.sources.filter(source => source.failed || source.incomplete).length;
    status.textContent = [
      ...(homeDirectory?.notices || []),
      failed ? `Публикации загружены частично · авторов с ошибкой: ${failed}.` : ''
    ].filter(Boolean).join(' ');
    more.hidden = !run.sources.some(source => source.posts.length || source.more);
    more.textContent = failed && !run.shown.length ? 'Повторить загрузку' : 'Показать ещё';
    if (!run.shown.length && more.hidden) {
      showHomeFeedEmpty('Публикаций пока нет', 'Выберите других авторов или обновите ленту.', false, true);
    }
  } finally {
    if (!signal.aborted) {
      run.busy = false;
      more.disabled = false;
      result.removeAttribute('aria-busy');
      renderAuthorSidebar();
    }
  }
}

function openFeedSourceSearch() {
  if (matchMedia('(max-width: 760px)').matches) toggleSidebar(true);
  $('homeFeedAuthorSearch').focus();
}

async function toggleFeedSelection(author, chosen) {
  if (feedPinsPending.has(author.blog)) return;
  if (!chosen && !author.saved && !author.subscribed) {
    feedPinsPending.add(author.blog);
    renderAuthorSidebar();
    try {
      await api('/api/authors', {method:'POST', body:{author:author.blog}});
    } catch (error) {
      toast(error.message, true);
      return;
    } finally {
      feedPinsPending.delete(author.blog);
      renderAuthorSidebar();
    }
    if (!homeDirectory) return;
    mergeFeedAuthor(homeDirectory.authors, author, {saved:true, temporary:false});
  }
  const selection = new Set(selectedFeedAuthors().map(item => item.blog));
  if (chosen) selection.delete(author.blog);
  else selection.add(author.blog);
  homeFeedSelection = selection;
  preferenceSet(feedFilterKey(), JSON.stringify([...selection]));
  if (state.page === 'home') startHomeFeed();
  else renderAuthorSidebar();
}

function renderAuthorSidebar(selected) {
  if (!state.user || !permissionValue('browsePosts')) return;
  selected ||= selectedFeedAuthors();
  const selection = new Set(selected.map(author => author.blog));
  const list = $('homeFeedChoices');
  const focusKey = list.contains(document.activeElement) ? document.activeElement.dataset.sourceFocus : '';
  const position = list.scrollTop;
  const query = $('homeFeedAuthorSearch').value.trim().toLocaleLowerCase('ru-RU');
  const match = blogFromSearch(query) || query;
  const known = [...(homeDirectory?.authors.values() || [])];
  const matches = author => !match || (author.title + ' ' + author.blog).toLocaleLowerCase('ru-RU').includes(match);
  const knownBlogs = new Set(known.map(author => author.blog));
  const groups = [
    ['Мои подписки', known.filter(author => author.subscribed && matches(author))],
    ['Сохранённые', known.filter(author => author.saved && !author.subscribed && matches(author))],
    ['Публичные авторы', known.filter(author => !author.saved && !author.subscribed && matches(author))],
    ['Поиск на Boosty', feedSearchMatches.filter(author => !knownBlogs.has(author.blog))]
  ];
  list.replaceChildren();
  for (const [label, authors] of groups) {
    if (!authors.length) continue;
    const group = el('div', 'feed-source-group');
    group.append(text('h2', label));
    authors.sort((left, right) => left.title.localeCompare(right.title, 'ru'));
    for (const author of authors) {
      const row = el('div', 'feed-source-row');
      const current = homeFeedMode === 'author' && author.blog === homeFeedAuthor?.blog;
      const link = el('button', 'feed-source-link', {type:'button', 'aria-pressed':String(current)});
      link.dataset.sourceFocus = 'open:' + author.blog;
      const identity = el('span', 'feed-source-identity');
      identity.append(text('strong', author.title), text('small', '@' + author.blog));
      link.append(renderAuthorAvatar(el('span', 'feed-avatar'), author.blog, author.avatar), identity);
      link.onclick = () => showFeedMode('author', author);
      const chosen = selection.has(author.blog);
      const marker = el('button', 'icon-btn feed-source-marker', {type:'button', 'aria-pressed':String(chosen),
        'aria-label':(chosen ? 'Убрать из выбранных: ' : 'Добавить в выбранные: ') + author.title});
      marker.dataset.sourceFocus = 'select:' + author.blog;
      marker.title = marker.getAttribute('aria-label');
      marker.disabled = feedPinsPending.has(author.blog);
      marker.append(glyph(chosen ? 'star-filled' : 'star'));
      marker.onclick = () => toggleFeedSelection(author, chosen);
      row.append(link, marker);
      group.append(row);
    }
    list.append(group);
  }
  const exact = blogFromSearch(query);
  if (exact && !knownBlogs.has(exact) && !feedSearchMatches.some(author => author.blog === exact)) {
    const open = text('button', 'Открыть @' + exact, 'nav-item source-exact');
    open.type = 'button';
    open.onclick = () => selectFeedAuthor(exact);
    list.append(open);
  }
  if (focusKey) [...list.querySelectorAll('button')].find(button => button.dataset.sourceFocus === focusKey)?.focus({preventScroll:true});
  list.scrollTop = position;
  $('feedSourceStatus').textContent = feedSearchStatus ||
    (!list.childElementCount && homeDirectory ? (query ? 'Авторы не найдены' : 'Здесь появятся подписки и сохранённые авторы') : '');
  $('homeFeedAll').setAttribute('aria-pressed', String(homeFeedMode === 'all'));
  $('homeFeedSelected').setAttribute('aria-pressed', String(homeFeedMode === 'selected'));
  $('feedSelectedCount').textContent = selected.length;
  $('feedSelectedCount').hidden = selected.length === 0;
  $('feedSelectionSettings').textContent = readFeedSelection() ? 'Выбрано вручную: ' + selected.length : 'Мои подписки и сохранённые авторы включаются автоматически.';
  $('resetFeedSelection').disabled = !readFeedSelection();
  $('settingsAuthorsSummary').textContent = selected.length ? 'Выбрано авторов: ' + selected.length : 'Подписки и выбранные авторы';
}

function selectFeedAuthor(blog) {
  const author = homeDirectory?.authors.get(blog) || feedSearchMatches.find(item => item.blog === blog) || {blog, title:blog};
  showFeedMode('author', author);
}

function searchFeedAuthors() {
  clearTimeout(feedSearchTimer);
  feedSearchRequest?.abort();
  const query = $('homeFeedAuthorSearch').value.trim();
  feedSearchMatches = [];
  feedSearchStatus = '';
  renderAuthorSidebar();
  if (!state.boosty || query.length < 2) return;
  const controller = new AbortController();
  feedSearchRequest = controller;
  feedSearchTimer = setTimeout(async () => {
    feedSearchStatus = 'Ищем на Boosty…';
    renderAuthorSidebar();
    try {
      const entries = await api('/api/feed/sources?' + new URLSearchParams({q:blogFromSearch(query) || query}), {
        signal:AbortSignal.any([controller.signal, AbortSignal.timeout(10000)])
      });
      if (controller.signal.aborted) return;
      const matches = new Map();
      for (const item of entries || []) mergeFeedAuthor(matches, item, {});
      feedSearchMatches = [...matches.values()];
      feedSearchStatus = '';
    } catch {
      if (controller.signal.aborted) return;
      feedSearchStatus = 'Поиск Boosty недоступен. Автора можно открыть по нику.';
    }
    renderAuthorSidebar();
  }, 350);
}

function homeFeedEvents() {
  $('feedSourceSearchForm').onsubmit = event => {
    event.preventDefault();
    const query = $('homeFeedAuthorSearch').value.trim();
    if (!query) return;
    const known = [...(homeDirectory?.authors.values() || []), ...feedSearchMatches];
    const name = query.toLocaleLowerCase('ru-RU');
    const match = known.find(author => author.title.toLocaleLowerCase('ru-RU') === name);
    const blog = match?.blog || blogFromSearch(query);
    if (blog) selectFeedAuthor(blog);
    else $('homeFeedChoices').querySelector('.feed-source-link')?.click();
  };
  $('homeFeedAuthorSearch').oninput = searchFeedAuthors;
  $('homeFeedBrowse').onclick = openFeedSourceSearch;
  $('openFeedSources').onclick = openFeedSourceSearch;
  $('homeFeedRefresh').onclick = () => {
    resetHomeFeed();
    refreshBoosty();
    if (state.boostyRevision !== undefined) syncHomeFeed();
  };
  $('homeFeedAll').onclick = () => showFeedMode('all');
  $('homeFeedSelected').onclick = () => showFeedMode('selected');
  $('homeFeedMore').onclick = () => loadHomeFeedPage(homeFeedRun);
  $('homeFeedArchive').onclick = () => homeFeedAuthor && chooseAuthor(homeFeedAuthor.blog);
  $('resetFeedSelection').onclick = () => {
    homeFeedSelection = null;
    preferenceSet(feedFilterKey(), 'null');
    renderAuthorSidebar();
    if (state.page === 'home') startHomeFeed();
  };
  $('settingsOpenFeedSources').onclick = () => {
    if (nav('home')) openFeedSourceSearch();
  };
}
