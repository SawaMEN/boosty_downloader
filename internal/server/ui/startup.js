'use strict';
// This independent bootstrap runs before the deferred application scripts.
// It can show a recovery action even if app.js cannot be parsed or loaded.
(() => {
  const node = id => document.getElementById(id);
  let ready = false;
  let failed = false;
  const timer = setTimeout(() => {
    if (!ready) fail();
  }, 20000);
  function fail() {
    if (ready || failed) return;
    failed = true;
    clearTimeout(timer);
    const message = 'Интерфейс не загрузился полностью. Возможно, сервер обновился. Перезагрузите страницу.';
    if (!node('loginScreen').hidden) {
      node('authError').textContent = message;
      node('startupLoginRecovery').hidden = false;
      node('submitLogin').disabled = true;
    } else {
      node('appScreen').hidden = true;
      node('sessionScreen').hidden = false;
      node('sessionLoading').hidden = true;
      node('sessionError').textContent = message;
      node('sessionFailure').hidden = false;
      node('retrySession').onclick = () => location.reload();
    }
  }
  window.addEventListener('error', event => {
    if (ready) return;
    if (event.target instanceof HTMLScriptElement || event instanceof ErrorEvent) fail();
  }, true);
  window.addEventListener('unhandledrejection', () => { if (!ready) fail(); });
  window.bdStartup = Object.freeze({
    fail,
    ready() {
      if (failed) return false;
      ready = true;
      clearTimeout(timer);
      return true;
    }
  });
})();
