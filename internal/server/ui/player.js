'use strict';

const bdPlayers = new WeakMap();
const videoQualityLabels = Object.freeze({
  ultra_hd:'2160p', quad_hd:'1440p', full_hd:'1080p', high:'720p', medium:'480p',
  low:'360p', lowest:'240p', tiny:'144p'
});

function formatVideoTime(value) {
  const seconds = Math.max(0, Math.floor(value));
  const pad = number => String(number).padStart(2, '0');
  const minutes = Math.floor(seconds / 60);
  const end = pad(seconds % 60);
  return minutes < 60 ? minutes + ':' + end : Math.floor(minutes / 60) + ':' + pad(minutes % 60) + ':' + end;
}

const playerScript = document.currentScript;
const orbitaAssetVersion = playerScript?.src ? new URL(playerScript.src).search : '';
const orbitaIntegrity = playerScript?.dataset.orbitaIntegrity;
let orbitaAssets;

function loadOrbitaPlayer() {
  if (!orbitaAssets) {
    orbitaAssets = Promise.all(['js', 'css'].map(extension => new Promise((resolve, reject) => {
      const isScript = extension === 'js';
      const asset = document.createElement(isScript ? 'script' : 'link');
      const path = '/ui/orbita-player.' + extension + orbitaAssetVersion;
      if (isScript) {
        asset.src = path;
        if (orbitaIntegrity) asset.integrity = orbitaIntegrity;
      } else {
        asset.rel = 'stylesheet';
        asset.href = path;
      }
      asset.onload = resolve;
      asset.onerror = reject;
      document.head.append(asset);
    })));
  }
  return orbitaAssets;
}

function mountNativeVideoSettings(root, video, quality, rate) {
  const surface = document.createElement('div');
  surface.className = 'native-video-surface';
  video.before(surface);
  surface.append(video);
  const toolbar = root.querySelector('.video-toolbar');
  const oldBadge = toolbar?.querySelector('.video-quality-label');

  const settings = document.createElement('details');
  settings.className = 'native-video-settings';
  const trigger = document.createElement('summary');
  trigger.setAttribute('aria-label', 'Настройки видео');
  trigger.textContent = '⚙';
  const panel = document.createElement('div');
  panel.className = 'native-video-settings-panel';
  settings.append(trigger, panel);

  const savedQuality = videoQualityLabels[root.dataset.videoQuality] || oldBadge?.textContent ||
    (root.dataset.videoHls ? 'Авто' : 'Исходное');
  for (const [select, label, fallback] of [[quality, 'Качество', savedQuality], [rate, 'Скорость', 'Обычная']]) {
    const field = document.createElement('label');
    const previousLabel = select?.closest('label');
    const caption = document.createElement('span');
    caption.textContent = label;
    field.append(caption);
    if (select && select.options.length > 1) field.append(select);
    else {
      const current = document.createElement('span');
      current.textContent = select?.selectedOptions[0]?.textContent || fallback;
      field.append(current);
    }
    panel.append(field);
    previousLabel?.remove();
  }
  oldBadge?.remove();
  if (toolbar && !toolbar.childElementCount) toolbar.remove();
  surface.append(settings);
  if (orbitaAssetVersion && !document.querySelector('[data-native-video-style]')) {
    const style = document.createElement('link');
    style.rel = 'stylesheet';
    style.href = '/ui/player.css' + orbitaAssetVersion;
    style.dataset.nativeVideoStyle = '';
    document.head.append(style);
  }
  return surface;
}

function bindVideoPlayer(root) {
  const video = root.querySelector('video');
  const quality = root.querySelector('[data-video-quality]');
  const rate = root.querySelector('[data-video-rate]');
  const warning = root.querySelector('[data-video-error]');
  const chapters = [...root.querySelectorAll('.video-chapter')];
  const watchKey = root.dataset.watchKey;
  const nativeSurface = mountNativeVideoSettings(root, video, quality, rate);
  function preference(suffix, defaultValue) {
    if (watchKey) {
      try {
        const raw = localStorage.getItem(watchKey + suffix);
        if (raw !== null && Number.isFinite(Number(raw))) return Number(raw);
      } catch {}
    }
    return defaultValue;
  }
  function save(suffix, value) {
    if (watchKey) {
      try { localStorage.setItem(watchKey + suffix, String(value)); } catch {}
    }
  }
  let saved = preference('', 0);
  let lastSaved = saved;
  let pending = null;
  let activeChapter;
  function markChapter(seconds) {
    const current = chapters.findLast(button => Number(button.dataset.seekTime) <= seconds);
    if (activeChapter === current) return;
    activeChapter?.removeAttribute('aria-current');
    current?.setAttribute('aria-current', 'true');
    activeChapter = current;
  }
  function saveTime(seconds) {
    markChapter(seconds);
    const value = Math.floor(seconds);
    if (Number.isFinite(value) && value >= 0 && value !== lastSaved) {
      lastSaved = value;
      save('', value);
    }
  }
  function ended() {
    if (watchKey) {
      try { localStorage.removeItem(watchKey); } catch {}
    }
    lastSaved = 0;
  }
  function error() {
    if (warning) warning.hidden = false;
  }
  function applyTime(time) {
    video.currentTime = Number.isFinite(video.duration) ? Math.min(time, video.duration) : time;
  }
  function onMetadata() {
    if (video.readyState < 1 || video.currentSrc !== video.src) return;
    const time = pending?.time ?? (saved < video.duration - 7 ? saved : 0);
    if (pending || time > 0) applyTime(time);
    saved = 0;
    video.playbackRate = rate ? Number(rate.value) : 1;
    const resume = pending?.resume;
    pending = null;
    markChapter(video.currentTime);
    if (resume) video.play().catch(() => {});
  }

  video.addEventListener('loadedmetadata', onMetadata);
  video.addEventListener('timeupdate', () => {
    if (!pending && video.readyState >= 1 && !video.ended) saveTime(video.currentTime);
  });
  video.addEventListener('ended', ended);
  video.addEventListener('error', error);
  if (rate) {
    const savedRate = String(preference(':rate', 1));
    if (Array.from(rate.options).some(option => option.value === savedRate)) rate.value = savedRate;
    rate.onchange = () => {
      video.playbackRate = Number(rate.value);
      save(':rate', video.playbackRate);
    };
  }
  if (quality) quality.onchange = () => {
    if (!quality.value || new URL(quality.value, document.baseURI).href === video.src) return;
    pending = pending || {time:video.readyState >= 1 ? video.currentTime : saved, resume:!video.paused};
    if (warning) warning.hidden = true;
    video.src = quality.value;
    video.load();
  };
  bdPlayers.set(root, (seconds, resume) => {
    if (video.readyState >= 1 && !pending) applyTime(seconds);
    else pending = {time:seconds, resume};
    if (resume) video.play().catch(() => {});
  });
  if (video.readyState >= 1) onMetadata();

  // An extracted archive still plays with the browser's native controls.
  if (!['https:', 'http:'].includes(location.protocol) || !orbitaAssetVersion) return;
  loadOrbitaPlayer().then(async () => {
    if (!root.isConnected) return;
    const hls = root.dataset.videoHls;
    const fileOptions = quality ? Array.from(quality.options, option => ({
      src:option.value, label:option.textContent
    })) : [];
    const source = video.getAttribute('src');
    const file = source === hls ? fileOptions.find(option => option.src !== hls)?.src : source;
    const direct = file ? {src:file, type:'video/mp4'} : null;
    const target = document.createElement('div');
    target.className = 'orbita-player-view';
    const controller = await globalThis.BoostyOrbita.create(target, {
      direct, hls, fileOptions, qualityLabel:videoQualityLabels[root.dataset.videoQuality],
      poster:video.poster, title:video.getAttribute('aria-label') || 'Видео',
      chapters:chapters.map(button => ({
        startTime:Number(button.dataset.seekTime),
        text:button.lastElementChild?.textContent || ''
      })),
      currentTime:pending?.time ?? (video.currentTime || saved),
      volume:preference(':volume', video.volume),
      playbackRate:preference(':rate', video.playbackRate),
      onTime:saveTime, onRate:value => save(':rate', value), onVolume:value => save(':volume', value),
      onSourceChange:() => { if (warning) warning.hidden = true; },
      onError:error, onEnded:ended
    });
    if (!root.isConnected) {
      controller.destroy();
      return;
    }
    if (pending || !video.paused) controller.seek(pending?.time ?? (video.currentTime || saved), pending?.resume ?? !video.paused);
    if (warning) warning.hidden = true;
    bdPlayers.set(root, controller.seek);
    video.removeEventListener('error', error);
    nativeSurface.replaceWith(target);
    video.removeAttribute('src');
    video.load();
  }).catch(() => {});
}

function seekPostVideo(scope, index, seconds, resume) {
  if (!Number.isInteger(index) || index < 0 || !Number.isFinite(seconds) || seconds < 0) return null;
  const player = scope?.querySelector(`.video-player[data-video-index="${index}"]`);
  if (!player || !bdPlayers.has(player)) return null;
  bdPlayers.get(player)(seconds, resume);
  return player;
}

document.addEventListener('click', event => {
  const button = event.target.closest?.('[data-seek-index][data-seek-time]');
  if (!button) return;
  const player = seekPostVideo(button.closest('#postViewer, .post-card'), Number(button.dataset.seekIndex),
    Number(button.dataset.seekTime), true);
  if (player && !player.contains(button)) player.scrollIntoView({block:'nearest'});
});

for (const root of document.querySelectorAll('.archive-player')) bindVideoPlayer(root);
