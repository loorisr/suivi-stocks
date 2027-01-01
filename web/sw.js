// __VERSION__ est remplacé par le serveur : il change avec les fichiers du front.
const SHELL = 'shell-__VERSION__';
const DATA = 'data';
const FILES = [
  '/', '/style.css', '/app.js', '/format.js', '/scanner.js', '/shopping.js', '/stats.js', '/manifest.webmanifest',
  '/icons/icon.svg', '/icons/icon-192.png',
  '/vendor/zxing/reader.js', '/vendor/zxing/zxing_reader.wasm',
];

self.addEventListener('install', (e) => {
  e.waitUntil((async () => {
    const cache = await caches.open(SHELL);
    await cache.addAll(FILES.map((url) => new Request(url, { cache: 'reload' })));
    await self.skipWaiting();
  })());
});

self.addEventListener('activate', (e) => {
  e.waitUntil((async () => {
    for (const name of await caches.keys()) {
      if (name !== SHELL && name !== DATA) await caches.delete(name);
    }
    await self.clients.claim();
  })());
});

self.addEventListener('fetch', (e) => {
  const url = new URL(e.request.url);
  if (e.request.method !== 'GET' || url.origin !== location.origin) return;
  if (['/api/products', '/api/places'].includes(url.pathname)) e.respondWith(networkFirst(e, url.pathname));
  else if (/^\/api\/products\/\d+\/photo$/.test(url.pathname)) e.respondWith(cacheFirst(e.request, DATA));
  else if (!url.pathname.startsWith('/api/') && url.pathname !== '/healthz') e.respondWith(cacheFirst(e.request, SHELL));
});

async function cacheFirst(request, name) {
  const cache = await caches.open(name);
  const hit = await cache.match(request.mode === 'navigate' ? '/' : request);
  if (hit) return hit;
  const res = await fetch(request);
  if (res.ok && name === DATA) await cache.put(request, res.clone());
  return res;
}

// Réseau d'abord ; hors ligne, la dernière liste connue, signalée par X-Offline.
async function networkFirst(e, path) {
  const cache = await caches.open(DATA);
  try {
    const res = await fetch(e.request, { signal: AbortSignal.timeout(5000) });
    if (res.ok) {
      const [copy, list] = [res.clone(), res.clone()];
      e.waitUntil(cache.put(path, copy).then(() => path === '/api/products' && prunePhotos(cache, list)));
    }
    return res;
  } catch (err) {
    const saved = await cache.match(path);
    if (!saved) throw err;
    const headers = new Headers(saved.headers);
    headers.set('X-Offline', '1');
    return new Response(saved.body, { headers });
  }
}

// Oublie les photos remplacées et celles des produits supprimés.
async function prunePhotos(cache, res) {
  const keep = new Set((await res.json()).map((p) => p.photo));
  for (const request of await cache.keys()) {
    const { pathname, search } = new URL(request.url);
    if (pathname.endsWith('/photo') && !keep.has(pathname + search)) await cache.delete(request);
  }
}
