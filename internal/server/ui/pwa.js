'use strict';
(() => {
  const node = id => document.getElementById(id);
  const buttons = [node('pwaInstallLogin'), node('pwaInstallApp')];
  const mode = matchMedia('(display-mode: standalone)');
  const supported = window.isSecureContext && 'serviceWorker' in navigator;
  let promptEvent = null, prompting = false, installed = false;
  function refresh() {
    const standalone = mode.matches || navigator.standalone === true || installed;
    buttons.forEach(button => {button.hidden = !supported || standalone;button.disabled = prompting});
    node('pwaOfflineNotice').hidden = navigator.onLine;
  }
  window.addEventListener('beforeinstallprompt', event => {
    event.preventDefault();
    promptEvent = event;
    refresh();
  });
  window.addEventListener('appinstalled', () => {installed = true;promptEvent = null;refresh()});
  window.addEventListener('online', refresh);
  window.addEventListener('offline', refresh);
  mode.addEventListener?.('change', refresh);
  node('pwaInstallClose').onclick = () => node('pwaInstallDialog').close();
  function showHelp() {
    const apple = /iPhone|iPad|iPod/.test(navigator.userAgent) ||
      (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);
    node('pwaInstallHelp').textContent = apple
      ? 'В Safari откройте меню «Поделиться» и выберите «На экран Домой».'
      : 'Откройте меню браузера и выберите «Установить приложение» или «Добавить на главный экран», если этот пункт доступен.';
    if (!node('pwaInstallDialog').open) node('pwaInstallDialog').showModal();
  }
  async function install() {
    if (prompting) return;
    if (!promptEvent) {showHelp();return}
    const current = promptEvent;
    promptEvent = null;prompting = true;refresh();
    try {
      await current.prompt();
      const choice = await current.userChoice;
      if (choice?.outcome === 'accepted') installed = true;
    } catch {showHelp()}
    finally {prompting = false;refresh()}
  }
  buttons.forEach(button => button.onclick = install);
  refresh();
  if (supported) navigator.serviceWorker.register('/sw.js',{scope:'/',updateViaCache:'none'}).catch(() => {});
})();
