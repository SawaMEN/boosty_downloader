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

function bindVideoPlayer(root) {
  const video = root.querySelector('video');
  const quality = root.querySelector('[data-video-quality]');
  const rate = root.querySelector('[data-video-rate]');
  const warning = root.querySelector('[data-video-error]');
  const chapters = [...root.querySelectorAll('.video-chapter')];
  const watchKey = root.dataset.watchKey;
  let saved = 0;
  if (watchKey) {
    try { saved = Number(localStorage.getItem(watchKey)) || 0; } catch {}
  }
  let pending = null;
  let activeChapter;
  function setChapter() {
    const current = chapters.findLast(button => Number(button.dataset.seekTime) <= video.currentTime);
    if (activeChapter === current) return;
    activeChapter?.removeAttribute('aria-current');
    current?.setAttribute('aria-current', 'true');
    activeChapter = current;
  }
  function applyTime(time) {
    video.currentTime = Number.isFinite(video.duration) ? Math.min(time, video.duration) : time;
  }
  function onMetadata() {
    if (video.readyState < 1 || video.currentSrc !== video.src) return;
    const time = pending?.time ?? (saved < video.duration - 7 ? saved : 0);
    if (pending || time > 0) applyTime(time);
    saved = 0;
    if (rate) video.playbackRate = Number(rate.value);
    const resume = pending?.resume;
    pending = null;
    setChapter();
    if (resume) video.play().catch(() => {});
  }

  video.addEventListener('loadedmetadata', onMetadata);
  video.addEventListener('timeupdate', () => {
    setChapter();
    if (watchKey && !pending && video.readyState >= 1 && !video.ended && Number.isFinite(video.currentTime)) {
      try { localStorage.setItem(watchKey, String(Math.floor(video.currentTime))); } catch {}
    }
  });
  video.addEventListener('ended', () => {
    if (watchKey) {
      try { localStorage.removeItem(watchKey); } catch {}
    }
  });
  video.addEventListener('error', () => { if (warning) warning.hidden = false; });
  if (rate) rate.onchange = () => { video.playbackRate = Number(rate.value); };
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
