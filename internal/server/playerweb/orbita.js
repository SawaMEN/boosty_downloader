import {VidstackPlayer, VidstackPlayerLayout} from 'vidstack/global/player';
import HLS from 'hls.js';
import 'vidstack/player/styles/default/theme.css';
import 'vidstack/player/styles/default/layouts/video.css';
import './controls.css';
import translations from './ru.js';

function fileOptionsGroup(options, initialSource, selectSource) {
  if (options.length < 2) return null;
  const group = document.createElement('media-radio-group');
  group.className = 'vds-radio-group';
  group.setAttribute('aria-label', translations.Quality);
  for (const {src, label} of options) {
    const radio = document.createElement('media-radio');
    radio.className = 'vds-radio orbita-file-option';
    radio.setAttribute('value', src);
    const check = document.createElement('span');
    check.className = 'orbita-file-option-check';
    check.setAttribute('aria-hidden', 'true');
    check.textContent = '✓';
    radio.append(check, label);
    group.append(radio);
  }
  group.setAttribute('value', initialSource);
  group.addEventListener('change', event => {
    if (event.trigger) selectSource(event.detail);
  });
  return group;
}

function menuSection(label) {
  const section = document.createElement('section');
  section.className = 'vds-menu-section';
  const title = document.createElement('div');
  title.className = 'vds-menu-section-title';
  const value = document.createElement('span');
  value.className = 'vds-menu-section-value';
  title.append(label, value);

  const body = document.createElement('div');
  body.className = 'vds-menu-section-body';
  section.append(title, body);
  return {section, body, value};
}

function menuSlider(label, tag, attributes = {}) {
  const row = document.createElement('div');
  row.className = 'vds-menu-item vds-menu-slider-item';
  const slider = document.createElement(tag);
  slider.className = 'vds-slider';
  slider.setAttribute('aria-label', label);
  for (const [name, setting] of Object.entries(attributes)) slider.setAttribute(name, setting);
  for (const className of ['vds-slider-track', 'vds-slider-track vds-slider-track-fill', 'vds-slider-thumb']) {
    const part = document.createElement('div');
    part.className = className;
    slider.append(part);
  }
  row.append(slider);
  return row;
}

function mountPlaybackMenu(player, {adaptive, choices, qualityLabel, initialSource}, selectSource) {
  const qualities = player.qualities;
  let currentSource = initialSource;
  let controls;
  function syncRate() {
    if (!controls) return;
    const rate = player.playbackRate;
    controls.speed.value.textContent = rate === 1 ? translations.Normal : rate + '×';
  }
  function syncQuality() {
    if (!controls) return;
    const {quality, hlsControls, auto} = controls;
    const selected = qualities.selected;
    if (adaptive && currentSource === adaptive.src) {
      hlsControls.hidden = qualities.readonly || qualities.length < 2;
      auto.checked = qualities.auto;
      auto.disabled = !selected;
      const height = selected?.height ? selected.height + 'p' : '';
      quality.value.textContent = [qualities.auto || !height ? translations.Auto : '', height].filter(Boolean).join(' · ');
    } else {
      if (hlsControls) hlsControls.hidden = true;
      quality.value.textContent = choices.find(option => option.src === currentSource)?.label || qualityLabel || 'Исходное';
    }
  }
  player.addEventListener('rate-change', syncRate);
  if (adaptive) {
    for (const event of ['add', 'remove', 'change', 'auto-change', 'readonly-change']) {
      qualities.addEventListener(event, syncQuality);
    }
  }
  // The default menu lazily rebuilds its own sections. Keep these controls
  // for the lifetime of the panel, and build fresh ones after a layout change.
  player.addEventListener('open', event => {
    const menu = event.composedPath()[0];
    if (!menu?.matches?.('.vds-settings-menu')) return;
    const items = menu.contentElement;
    if (!items || controls?.speed.section.parentElement === items) return;

    const speed = menuSection(translations.Speed);
    speed.body.append(menuSlider(translations.Speed, 'media-speed-slider',
      {min:0.25, max:3, step:0.25, 'key-step':0.25}));
    const quality = menuSection(translations.Quality);
    let hlsControls, auto;
    if (adaptive) {
      hlsControls = document.createElement('div');
      const label = document.createElement('label');
      label.className = 'orbita-auto-quality';
      auto = document.createElement('input');
      auto.type = 'checkbox';
      label.append(auto, translations.Auto);
      hlsControls.append(menuSlider(translations.Quality, 'media-quality-slider'), label);
      quality.body.append(hlsControls);
      auto.addEventListener('change', event => {
        if (auto.checked) qualities.autoSelect(event);
        else if (qualities.selected) qualities.selected.selected = true;
        syncQuality();
      });
    }
    const files = fileOptionsGroup(choices, currentSource, selectSource);
    if (files) quality.body.append(files);
    controls = {speed, quality, files, hlsControls, auto};
    syncRate();
    syncQuality();
    items.append(speed.section, quality.section);
  }, true);
  return src => {
    currentSource = src;
    controls?.files?.setAttribute('value', src);
    syncQuality();
  };
}

// The layout and HLS provider settings follow Orbita's initVideoPlayer.
async function create(target, options) {
  const {
    direct, hls, fileOptions, qualityLabel, poster, title, chapters, currentTime,
    volume, playbackRate, onError, onSourceChange, onTime, onRate, onVolume, onEnded
  } = options;
  const jsHLS = HLS.isSupported();
  const nativeHLS = target.ownerDocument.createElement('video').canPlayType('application/vnd.apple.mpegurl');
  const adaptive = hls && (jsHLS || nativeHLS) ? {src:hls, type:'application/x-mpegurl'} : null;
  let source = adaptive || direct;
  let fallback = direct;
  // Vidstack reapplies playback settings after can-play when a source
  // changes. Give the provider the current settings through its storage API.
  const settings = {playbackRate, volume, muted:false};
  const storage = {
    getVolume:() => settings.volume,
    getMuted:() => settings.muted,
    getPlaybackRate:() => settings.playbackRate,
    getTime:() => null,
    getAudioGain:() => null,
    getVideoQuality:() => null,
    getLang:() => null,
    getCaptions:() => false
  };
  const player = await VidstackPlayer.create({
    target,
    src:source || [],
    title,
    poster,
    playsInline:true,
    preload:'metadata',
    streamType:'on-demand',
    viewType:'video',
    controls:false,
    logLevel:'silent',
    storage,
    preferNativeHLS:!jsHLS,
    layout:new VidstackPlayerLayout({
      colorScheme:'dark',
      flatSettingsMenu:true,
      noMediaSpeed:true,
      noMediaQuality:true,
      noAudioGain:true,
      noCaptions:true,
      noKeyboardAnimations:true,
      noAnnouncements:true,
      noCaptionStyles:true,
      noMediaLoop:true,
      translations
    })
  });
  player.addEventListener('provider-change', event => {
    const provider = event.detail;
    if (provider?.type === 'hls') {
      provider.library = HLS;
      provider.config = {capLevelToPlayerSize:true, enableWorker:false};
    }
  });

  // Attach before the parent mounts the element and it starts loading.
  let pending = currentTime > 0 ? {time:currentTime, resume:false} : null;
  let chaptersAdded = false;
  const choices = fileOptions.filter(option => option.src !== hls);
  if (adaptive && choices.length) choices.unshift({src:adaptive.src, label:'Авто (HLS)'});
  const markSource = mountPlaybackMenu(player, {adaptive, choices, qualityLabel, initialSource:source?.src}, selectSource);
  function selectSource(src) {
    if (src === adaptive?.src) changeSource(adaptive);
    else {
      fallback = {src, type:'video/mp4'};
      changeSource(fallback);
    }
  }
  function changeSource(next) {
    if (source?.src === next.src) return;
    pending ??= {time:player.currentTime, resume:!player.paused};
    source = next;
    markSource(next.src);
    onSourceChange();
    player.src = next;
  }
  player.addEventListener('can-play', () => {
    if (pending) {
      player.currentTime = Math.min(pending.time, player.duration);
      if (pending.resume) player.play().catch(() => {});
      pending = null;
    }
    if (!chaptersAdded && chapters.length && player.duration > 0 && Number.isFinite(player.duration)) {
      const cues = chapters.filter(chapter => chapter.startTime < player.duration).map((chapter, i) => ({
        ...chapter,
        endTime:Math.min(chapters[i + 1]?.startTime ?? player.duration, player.duration)
      }));
      if (cues.length) player.textTracks.add({type:'json', kind:'chapters', label:'Таймкоды', default:true, content:{cues}});
      chaptersAdded = true;
    }
  });
  player.addEventListener('time-update', () => {
    if (player.state.canPlay && !pending && !player.state.ended) onTime(player.currentTime);
  });
  player.addEventListener('rate-change', () => {
    if (!player.state.canPlay) return;
    settings.playbackRate = player.playbackRate;
    onRate(settings.playbackRate);
  });
  player.addEventListener('volume-change', () => {
    if (!player.state.canPlay) return;
    settings.volume = player.volume;
    settings.muted = player.muted;
    onVolume(settings.volume);
  });
  player.addEventListener('ended', onEnded);
  player.addEventListener('error', () => {
    if (source === adaptive && fallback) {
      changeSource(fallback);
    } else {
      onError();
    }
  });
  return {
    seek(seconds, resume) {
      if (player.state.canPlay) {
        player.currentTime = Math.min(seconds, player.duration);
        if (resume) player.play().catch(() => {});
      } else {
        pending = {time:seconds, resume};
        player.startLoading();
      }
    },
    destroy() { player.destroy(); }
  };
}
globalThis.BoostyOrbita = Object.freeze({create});
