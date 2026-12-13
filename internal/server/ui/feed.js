'use strict';

const homeFeedPageSize = 24;
const homeFeedParallel = 4;
let homeSubscriptions;
let homeSubscriptionRequest;
let homeFeedRun;
let homeAuthorDraft = new Set();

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

function feedCard(post, author) {
  const button = el('button', 'feed-card', {type:'button'});
  const cover = el('span', 'feed-cover', {'aria-hidden':'true'});
  const kind = {ok_video:'play', audio_file:'audio', image:'image', file:'download'}[post.mediaKind] || 'post';
  cover.append(glyph(kind));
  if (post.hasAccess && Number.isInteger(post.coverIndex) && permissionValue('streamMedia')) {
    const image = el('img', '', {alt:'', loading:'lazy', decoding:'async'});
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

function resetHomeFeed() {
  homeSubscriptionRequest?.abort();
  homeFeedRun?.controller.abort();
  homeSubscriptions = homeSubscriptionRequest = homeFeedRun = null;
  $('homeFeedFilters').hidden = true;
  $('homeFeedMore').hidden = true;
  $('homeFeedResults').removeAttribute('aria-busy');
  $('homeFeedResults').replaceChildren();
}

function showHomeFeedEmpty(title, message, connect = false, browse = false) {
  $('homeFeedEmpty').hidden = false;
  $('homeFeedEmptyTitle').textContent = title;
  $('homeFeedEmptyText').textContent = message;
  $('homeFeedConnect').hidden = !connect;
  $('homeFeedBrowse').hidden = !browse;
}

function syncHomeFeed() {
  if (!permissionValue('browsePosts')) {
    $('homeFeedStatus').textContent = '';
    $('homeFeedRefresh').hidden = true;
    showHomeFeedEmpty('Просмотр публикаций отключён', 'Ваши сохранённые публикации доступны в разделе «Мои архивы».');
  } else if (state.boostyError) {
    $('homeFeedStatus').textContent = '';
    $('homeFeedRefresh').hidden = false;
    showHomeFeedEmpty('Не удалось проверить подключение', state.boostyError, true, true);
  } else if (state.boostyRevision === undefined) {
    $('homeFeedStatus').textContent = 'Проверяем подключение к Boosty…';
  } else if (!state.boosty) {
    $('homeFeedStatus').textContent = '';
    $('homeFeedRefresh').hidden = true;
    showHomeFeedEmpty('Подключите Boosty', 'Здесь появятся новые публикации авторов, на которых вы подписаны.', true, true);
  } else if (!homeSubscriptions && !homeSubscriptionRequest) {
    loadHomeSubscriptions();
  }
}

async function loadHomeSubscriptions() {
  const controller = new AbortController();
  homeSubscriptionRequest = controller;
  $('homeFeedRefresh').hidden = false;
  $('homeFeedEmpty').hidden = true;
  $('homeFeedStatus').textContent = 'Получаем подписки Boosty…';
  try {
    const listing = await api('/api/feed/subscriptions', {
      signal:AbortSignal.any([controller.signal, AbortSignal.timeout(55000)])
    });
    if (controller.signal.aborted) return;
    if (!Array.isArray(listing.authors)) throw new Error('Boosty вернул некорректный список подписок.');
    homeSubscriptions = listing;
    if (listing.authors.length === 0) {
      $('homeFeedStatus').textContent = listing.partial ? 'Boosty вернул неполный список подписок.' : '';
      showHomeFeedEmpty('В подписках пока пусто', 'Откройте публикации интересующего автора через поиск.', false, true);
      return;
    }
    let saved = null;
    try {
      const value = JSON.parse(preferenceGet(feedFilterKey()));
      if (Array.isArray(value)) saved = new Set(value);
    } catch {}
    startHomeFeed(saved);
  } catch (error) {
    if (controller.signal.aborted) return;
    $('homeFeedStatus').textContent = '';
    showHomeFeedEmpty('Не удалось загрузить подписки', error.message, true, true);
  } finally {
    if (homeSubscriptionRequest === controller) homeSubscriptionRequest = null;
  }
}

function startHomeFeed(selection) {
  homeFeedRun?.controller.abort();
  const authors = homeSubscriptions.authors;
  let active = selection ? authors.filter(author => selection.has(author.blog)) : authors;
  if (!active.length) active = authors;
  const all = active.length === authors.length;
  const run = {
    controller:new AbortController(),
    sources:active.map(author => ({author, posts:[], offset:'', pages:new Set(['']), more:true, failed:false})),
    shown:[],
    seen:new Set(),
    all,
    busy:false
  };
  homeFeedRun = run;
  preferenceSet(feedFilterKey(), JSON.stringify(all ? null : active.map(author => author.blog)));
  $('homeFeedEmpty').hidden = true;
  $('homeFeedFilters').hidden = false;
  $('homeFeedAll').setAttribute('aria-pressed', String(all));
  $('homeFeedPickLabel').textContent = all ? 'Выбрать авторов' : `Авторы · ${active.length}`;
  $('homeFeedResults').replaceChildren();
  $('homeFeedMore').hidden = true;
  const chips = $('homeFeedAuthors');
  const quickAuthors = [...new Set([...(!all ? active : []), ...authors])].slice(0, 12);
  for (const author of quickAuthors) {
    let chip = [...chips.children].find(button => button.value === author.blog);
    if (!chip) chip = text('button', author.title || author.blog, 'feed-chip');
    chip.type = 'button';
    chip.value = author.blog;
    chip.textContent = author.title || author.blog;
    chip.setAttribute('aria-pressed', String(!all && active.includes(author)));
    chip.onclick = () => startHomeFeed(new Set([author.blog]));
    chips.append(chip);
  }
  for (const chip of [...chips.children]) {
    if (!quickAuthors.some(author => author.blog === chip.value)) chip.remove();
  }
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
      source.avatar = data.avatar || source.avatar || source.author.avatar;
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
        result.insertBefore(feedCard(post, {...next.author, avatar:next.avatar}), result.children[position] || null);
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
      homeSubscriptions.partial ? 'Boosty вернул неполный список подписок.' : '',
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
    }
  }
}

function renderHomeFeedChoices() {
  const query = $('homeFeedAuthorSearch').value.trim().toLocaleLowerCase('ru-RU');
  const list = $('homeFeedChoices');
  const authors = homeSubscriptions.authors.filter(author => `${author.title} ${author.blog}`.toLocaleLowerCase('ru-RU').includes(query));
  list.replaceChildren();
  for (const author of authors) {
    const label = el('label', 'subscription-row feed-choice');
    const control = el('input', '', {type:'checkbox'});
    control.checked = homeAuthorDraft.has(author.blog);
    control.onchange = () => {
      if (control.checked) homeAuthorDraft.add(author.blog);
      else homeAuthorDraft.delete(author.blog);
      updateHomeFeedApply();
    };
    const title = author.title || author.blog;
    const avatar = renderAuthorAvatar(el('span', 'feed-avatar'), author.blog, author.avatar);
    const info = el('span', 'subscription-info');
    info.append(text('strong', title), text('small', 'boosty.to/' + author.blog));
    label.append(control, avatar, info);
    list.append(label);
  }
  if (!authors.length) list.append(empty('Нет подходящих подписок'));
  updateHomeFeedApply();
}

function updateHomeFeedApply() {
  $('homeFeedClear').disabled = homeAuthorDraft.size === 0;
  $('homeFeedApply').disabled = homeAuthorDraft.size === 0;
  $('homeFeedApply').textContent = homeAuthorDraft.size ? `Показать выбранных (${homeAuthorDraft.size})` : 'Показать выбранных';
}

function homeFeedEvents() {
  $('headerAuthorSearch').onsubmit = event => {
    event.preventDefault();
    const author = $('headerAuthor').value.trim();
    if (author) chooseAuthor(author);
  };
  $('homeFeedRefresh').onclick = () => {
    resetHomeFeed();
    $('homeFeedEmpty').hidden = true;
    $('homeFeedStatus').textContent = 'Обновляем ленту…';
    refreshBoosty();
  };
  $('homeFeedAll').onclick = () => {
    if (!homeFeedRun.all) startHomeFeed(null);
  };
  $('homeFeedMore').onclick = () => loadHomeFeedPage(homeFeedRun);
  $('homeFeedPick').onclick = () => {
    homeAuthorDraft = new Set(homeFeedRun.all ? [] : homeFeedRun.sources.map(source => source.author.blog));
    $('homeFeedAuthorSearch').value = '';
    renderHomeFeedChoices();
    openDialog('homeFeedDialog');
  };
  $('homeFeedClose').onclick = () => $('homeFeedDialog').close();
  $('homeFeedAuthorSearch').oninput = renderHomeFeedChoices;
  $('homeFeedClear').onclick = () => {
    homeAuthorDraft.clear();
    renderHomeFeedChoices();
  };
  $('homeFeedApply').onclick = () => {
    $('homeFeedDialog').close();
    startHomeFeed(homeAuthorDraft);
  };
}
