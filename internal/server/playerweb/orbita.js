import {VidstackPlayer, VidstackPlayerLayout} from 'vidstack/global/player';
import HLS from 'hls.js';
import 'vidstack/player/styles/default/theme.css';
import 'vidstack/player/styles/default/layouts/video.css';
import translations from './ru.js';

// The layout and HLS provider settings follow Orbita's initVideoPlayer.
async function create(target, options) {
  const {
    direct, hls, poster, title, chapters, currentTime,
    volume, playbackRate, onError, onFallback, onTime, onRate, onVolume, onEnded
  } = options;
  const nativeHLS = target.ownerDocument.createElement('video').canPlayType('application/vnd.apple.mpegurl');
  let adaptive = Boolean(hls && (HLS.isSupported() || nativeHLS));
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
    src: adaptive ? {src:hls, type:'application/x-mpegurl'} : direct || [],
    title,
    poster,
    playsInline:true,
    preload:'metadata',
    streamType:'on-demand',
    viewType:'video',
    controls:false,
    logLevel:'silent',
    storage,
    preferNativeHLS:!HLS.isSupported(),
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
  let pendingTime = currentTime;
  let playAfterLoad = false;
  let chaptersAdded = false;
  function changeSource(source) {
    pendingTime = player.currentTime || pendingTime;
    playAfterLoad = playAfterLoad || !player.paused;
    player.src = source;
  }
  player.addEventListener('can-play', () => {
    if (pendingTime > 0) player.currentTime = Math.min(pendingTime, player.duration);
    const play = playAfterLoad;
    pendingTime = 0;
    playAfterLoad = false;
    if (play) player.play().catch(() => {});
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
    if (player.state.canPlay && !pendingTime && !player.state.ended) onTime(player.currentTime);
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
    if (adaptive && fallback) {
      adaptive = false;
      changeSource(fallback);
      onFallback(fallback.src);
    } else {
      onError();
    }
  });
  return {
    get adaptive() { return adaptive; },
    seek(seconds, resume) {
      if (player.state.canPlay) {
        player.currentTime = Math.min(seconds, player.duration);
        if (resume) player.play().catch(() => {});
      } else {
        pendingTime = seconds;
        playAfterLoad = resume;
        player.startLoading();
      }
    },
    switchFile(src, isHLS) {
      adaptive = isHLS;
      const source = {src, type:isHLS ? 'application/x-mpegurl' : 'video/mp4'};
      if (!isHLS) fallback = source;
      changeSource(source);
    },
    destroy() { player.destroy(); }
  };
}
globalThis.BoostyOrbita = Object.freeze({create});
