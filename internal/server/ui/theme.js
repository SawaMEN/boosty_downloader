'use strict';
// A synchronous, versioned bootstrap runs before the stylesheet and first
// paint. Preferences contain no account or authentication information.
(() => {
  const key = 'boosty-ui-theme';
  const media = matchMedia('(prefers-color-scheme: dark)');
  const valid = value => ['dark','light','system'].includes(value);
  let choice = 'dark';
  try {
    const saved = localStorage.getItem(key);
    if (valid(saved)) choice = saved;
  } catch {}
  function apply() {
    const resolved = choice === 'system' ? (media.matches ? 'dark' : 'light') : choice;
    document.documentElement.dataset.theme = resolved;
    const meta = document.querySelector('meta[name="theme-color"]');
    if (meta) meta.content = resolved === 'light' ? '#f3f5f9' : '#090e1c';
    const picker = document.getElementById('appTheme');
    if (picker) picker.value = choice;
  }
  apply();
  media.addEventListener?.('change', () => {if (choice === 'system') apply()});
  window.addEventListener('storage', event => {
    if (event.key !== key && event.key !== null) return;
    choice = valid(event.newValue) ? event.newValue : 'dark';
    apply();
  });
  document.addEventListener('DOMContentLoaded', () => {
    const picker = document.getElementById('appTheme');
    if (!picker) return;
    apply();
    picker.addEventListener('change', () => {
      if (!valid(picker.value)) return;
      choice = picker.value;
      try {localStorage.setItem(key, choice)} catch {}
      apply();
    });
  }, {once:true});
})();
