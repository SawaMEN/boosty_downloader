import {VidstackPlayer, VidstackPlayerLayout} from 'vidstack/global/player';
import HLS from 'hls.js';
import 'vidstack/player/styles/default/theme.css';
import 'vidstack/player/styles/default/layouts/video.css';
import './controls.css';
import translations from './ru.js';

function addFileOptions(player, options, label, initialSource, selectSource) {
  if (options.length < 2) return () => {};
  const section = document.createElement('section');
  section.className = 'vds-menu-section';
  const heading = document.createElement('div');
  heading.className = 'vds-menu-section-title';
  heading.textContent = label;
  const group = document.createElement('media-radio-group');
  group.className = 'vds-radio-group vds-menu-section-body';
  group.setAttribute('aria-label', label);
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
  section.append(heading, group);
  player.addEventListener('open', event => {
    const menu = event.composedPath()[0];
    if (!menu?.matches?.('.vds-settings-menu')) return;
    // Vidstack can move the menu panel outside the player, including on mobile.
    const button = menu.querySelector('media-menu-button');
    const items = player.ownerDocument.getElementById(button?.getAttribute('aria-controls'));
    if (items && section.parentElement !== items) items.append(section);
  }, true);
  return src => { group.setAttribute('value', src); };
}

// The layout and HLS provider settings follow Orbita's initVideoPlayer.
async function create(target, options) {
  const {
    direct, hls, fileOptions, archive, poster, title, chapters, currentTime,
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
      playbackRates:{min:0.25, max:3, step:0.25},
      colorScheme:'dark',
      flatSettingsMenu:true,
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
  const markSource = addFileOptions(player, choices,
    archive ? 'Версия видео' : adaptive ? 'Источник видео' : translations.Quality,
    source?.src, selectSource);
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
