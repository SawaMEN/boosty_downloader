'use strict';
// Deliberately network-only. Never put session pages, API responses, archive
// media or credentials in Cache Storage. Only root navigations get a static
// offline notice; every other request retains normal browser/server semantics.
self.addEventListener('install', event => event.waitUntil(self.skipWaiting()));
self.addEventListener('activate', event => event.waitUntil(self.clients.claim()));
self.addEventListener('fetch', event => {
  const request = event.request;
  const url = new URL(request.url);
  if (request.method !== 'GET' || request.mode !== 'navigate' ||
      url.origin !== self.location.origin || url.pathname !== '/') return;
  event.respondWith(fetch(request, {cache:'no-store'}).catch(() => new Response(
    '<!doctype html><html lang="ru"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Boosty Downloader — нет связи</title></head><body><main><h1>Нет связи с сервером</h1><p>Подключитесь к сети и откройте приложение снова. Приватные архивы не сохранены в офлайн-кэше.</p><p><a href="/">Повторить подключение</a></p></main></body></html>',
    {status:503,headers:{'Content-Type':'text/html; charset=utf-8','Cache-Control':'no-store','Content-Security-Policy':"default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",'X-Content-Type-Options':'nosniff'}}
  )));
});
