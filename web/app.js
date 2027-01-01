import { Scanner, decodePhoto, loadDecoder } from './scanner.js';
import { renderStats } from './stats.js';
import { renderShopping, shareList } from './shopping.js';
import { $, SOON, byName, daysUntil, el, formatDay, grade, number, plural, relativeDay, round3, saved, withUnit } from './format.js';

// Catégories proposées ; on peut en écrire d'autres. Celles-ci sont aussi
// attribuées automatiquement après un scan (voir categoryTags dans lookup.go).
const CATEGORIES = {
  nourriture: ['Apéritif', 'Conserves', 'Fruits & légumes', 'Gâteaux & sucré', 'Laitages & œufs', 'Pâtes, riz & céréales',
    'Petit-déjeuner', 'Plats préparés', 'Sauces & condiments', 'Surgelés', 'Viandes & poissons'],
  boisson: ['Bières', 'Café & thé', 'Eaux', 'Jus', 'Sodas', 'Spiritueux', 'Vins'],
};
const NOVA = ['', 'peu ou pas transformé', 'ingrédient culinaire', 'transformé', 'ultra-transformé'];

const dateTime = new Intl.DateTimeFormat('fr-FR', { day: '2-digit', month: '2-digit', year: '2-digit', hour: '2-digit', minute: '2-digit' });

const products = new Map();
let loaded = false;
let filter = 'all';
const places = new Map(); // emplacements : identifiant → nom
let place = 0; // emplacement affiché, 0 pour tous

/* ---------- Outils ---------- */

async function api(method, path, body) {
  const init = { method };
  if (body instanceof Blob) {
    init.body = body;
  } else if (body) {
    init.body = JSON.stringify(body);
    init.headers = { 'Content-Type': 'application/json' };
  }
  let res;
  try {
    res = await fetch(path, init);
  } catch {
    throw new Error('Serveur injoignable, vérifiez la connexion.');
  }
  const data = await res.json().catch(() => null);
  if (!res.ok || data === null) {
    const msg = data?.error ?? `erreur ${res.status}`;
    throw new Error(msg[0].toUpperCase() + msg.slice(1));
  }
  $('offline').hidden = !res.headers.has('X-Offline');
  return data;
}

const fold = (s) => s.normalize('NFD').replace(/\p{M}/gu, '').toLowerCase();

// « 1,5 » ou « 1.5 » ; NaN si ce n'est pas un nombre.
function parseNumber(text) {
  const s = text.replace(/[\s\u00a0\u202f]/g, '').replace(',', '.');
  return /^\d*\.?\d+$|^\d+\.$/.test(s) ? round3(Number(s)) : NaN;
}
const decimal = (n) => String(n).replace('.', ',');

function setImage(img, src) {
  img.hidden = !src;
  if (src) { if (img.getAttribute('src') !== src) img.src = src; }
  else img.removeAttribute('src');
}

// Une réponse mise en cache par une ancienne version n'a pas toutes ces valeurs.
const nutrition = (p) => ({ net: 0, netUnit: '', kcal: null, score: '', nova: 0, green: '', ...p.nutrition });
const lotsOf = (p) => p.lots ?? [];

/* Emplacements : 0 signifie « sans emplacement » */

const placeName = (id) => (id ? places.get(id) ?? 'emplacement supprimé' : 'sans emplacement');
const sum = (lots) => round3(lots.reduce((total, lot) => total + lot.quantity, 0));
const stockAt = (p, id) => sum(lotsOf(p).filter((lot) => lot.place === id));
// Où il y en a ; un produit épuisé garde son dernier emplacement.
const placesOf = (p) => (lotsOf(p).length ? [...new Set(p.lots.map((lot) => lot.place))] : [p.placeId ?? 0]);

// Remplit une liste déroulante d'emplacements. options reçoit les noms à jour à
// chaque fois, car la liste peut être modifiée pendant que le panneau est ouvert.
function fillPlaces(select, value, options = allPlaces) {
  select.refill = (wanted) => {
    select.replaceChildren(...options().map(([id, name]) => new Option(name, id)));
    select.value = String(wanted);
    if (select.selectedIndex < 0) select.selectedIndex = 0;
  };
  select.refill(value);
}
const sortedPlaces = () => [...places].sort((a, b) => byName.compare(a[1], b[1]));
const allPlaces = () => [[0, 'Sans emplacement'], ...sortedPlaces()];
// Avec la quantité présente à chaque endroit.
const withStock = (p, list) => list.map(([id, name]) => {
  const n = stockAt(p, id);
  return [id, n ? `${name} (${withUnit(n, p.unit)})` : name];
});
const stockedPlaces = (p) => withStock(p, allPlaces().filter(([id]) => placesOf(p).includes(id)));

// Jours restants avant la première date de péremption, là où l'on regarde ;
// Infinity sans date.
function daysLeft(p, where = 0) {
  const first = lotsOf(p).find((lot) => lot.expires && (!where || lot.place === where));
  return first ? daysUntil(first.expires) : Infinity;
}
const expiryClass = (days) => (days < 0 ? 'late' : days <= SOON ? 'soon' : '');

let toastTimer;
// onUndo ajoute un bouton « Annuler » et laisse plus de temps pour le toucher.
function toast(message, bad = false, onUndo = null) {
  const box = $('toast');
  const hide = () => box.classList.remove('on');
  // Un <dialog> modal passe devant tout le reste : le message doit être dedans.
  (openDialogs.at(-1) ?? document.body).append(box);
  box.replaceChildren(el('span', '', message));
  if (onUndo) {
    const btn = el('button', '', 'Annuler');
    btn.type = 'button';
    btn.onclick = () => { hide(); onUndo(); };
    box.append(btn);
  }
  box.classList.toggle('bad', bad);
  box.offsetWidth; // redémarre la transition après le déplacement
  box.classList.add('on');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(hide, onUndo ? 6000 : bad ? 4500 : 2500);
}

const openDialogs = [];
// Ouvre un panneau et attend sa fermeture (bouton, Échap ou geste retour).
function show(dialog) {
  dialog.showModal();
  dialog.scrollTop = 0;
  openDialogs.push(dialog);
  return new Promise((resolve) => dialog.addEventListener('close', () => {
    openDialogs.splice(openDialogs.indexOf(dialog), 1);
    if (dialog.contains($('toast'))) (openDialogs.at(-1) ?? document.body).append($('toast'));
    resolve();
  }, { once: true }));
}

for (const btn of document.querySelectorAll('[data-close]')) {
  btn.onclick = () => btn.closest('dialog').close();
}
for (const sheet of document.querySelectorAll('.sheet')) {
  sheet.addEventListener('click', (e) => { // toucher à côté du panneau le ferme
    if (e.target !== sheet) return;
    const box = sheet.getBoundingClientRect();
    if (e.clientY < box.top || e.clientY > box.bottom || e.clientX < box.left || e.clientX > box.right) sheet.close();
  });
}

/* ---------- Liste ---------- */

const rows = new Map();

function makeRow(id) {
  const row = $('row').content.firstElementChild.cloneNode(true);
  row.querySelector('.open').onclick = () => openProduct(products.get(id));
  for (const [cls, delta] of [['.minus', -1], ['.plus', 1]]) {
    row.querySelector(cls).onclick = () => {
      const p = products.get(id);
      if (mustAsk(p, delta, place)) openProduct(p, delta > 0 ? 'in' : 'out');
      else move(p, delta, place ? { place } : {}).then(announce).catch((err) => toast(err.message, true));
    };
  }
  return row;
}

// ±1 n'a pas de sens pour des grammes ou des litres : on demande combien. Et on
// ne devine pas d'où sort un produit rangé à plusieurs endroits.
const mustAsk = (p, delta, where = 0) => p.unit || (delta < 0 && !where && placesOf(p).length > 1);

// « Frigo », ou « Cave 3, Frigo 2 » s'il y en a à plusieurs endroits.
function whereabouts(p) {
  const ids = placesOf(p);
  if (ids.length === 1) return ids[0] ? placeName(ids[0]) : '';
  return ids.map((id) => `${placeName(id)}\u00a0${number.format(stockAt(p, id))}`).sort(byName.compare).join(', ');
}

function fillRow(row, p) {
  const quantity = place ? stockAt(p, place) : p.quantity;
  row.classList.toggle('none', quantity === 0);
  row.querySelector('.name').textContent = p.name;
  row.querySelector('.category').textContent = [p.category, whereabouts(p)].filter(Boolean).join(' · ');
  const { score } = nutrition(p);
  const badge = row.querySelector('.badge');
  badge.hidden = !score;
  badge.dataset.score = score;
  badge.textContent = score.toUpperCase();
  badge.role = 'img';
  badge.ariaLabel = `Nutri-Score ${score.toUpperCase()}`;
  const days = daysLeft(p, place);
  const expiry = row.querySelector('.expiry');
  expiry.hidden = days > SOON;
  expiry.className = `expiry ${expiryClass(days)}`;
  expiry.textContent = days < 0 ? 'Périmé' : days === 0 ? 'Aujourd’hui' : days === 1 ? 'Demain' : plural(days, 'jour');
  row.querySelector('use').setAttribute('href', `#i-${p.kind}`);
  setImage(row.querySelector('img'), p.photo);
  row.querySelector('.qty b').textContent = number.format(quantity);
  row.querySelector('.qty small').textContent = quantity === 0 ? 'épuisé' : p.unit;
  row.querySelector('.minus').disabled = quantity === 0;
  row.querySelector('.minus').ariaLabel = `Sortir ${p.name}`;
  row.querySelector('.plus').ariaLabel = `Entrer ${p.name}`;
}

function render() {
  const all = [...products.values()];
  renderShopping(all, loaded);
  renderPlaces(all);
  const left = (p) => daysLeft(p, place);
  const soon = all.filter((p) => daysLeft(p) <= SOON).length;
  $('soon-count').textContent = soon;
  $('soon-count').hidden = soon === 0;

  const words = fold($('search').value).split(/\s+/).filter(Boolean);
  const kept = { all: () => true, soon: (p) => left(p) <= SOON, empty: (p) => p.quantity === 0 }[filter] ?? ((p) => p.kind === filter);
  const visible = all
    .filter((p) => kept(p) && (!place || placesOf(p).includes(place)))
    .filter((p) => { const text = fold(`${p.name} ${p.category} ${whereabouts(p)} ${p.barcode}`); return words.every((w) => text.includes(w)); })
    .sort((a, b) => (filter === 'soon' && left(a) - left(b)) || byName.compare(a.name, b.name) || a.id - b.id);

  const nodes = visible.map((p) => {
    if (!rows.has(p.id)) rows.set(p.id, makeRow(p.id));
    fillRow(rows.get(p.id), p);
    return rows.get(p.id);
  });
  // Ne pas réinsérer des lignes identiques : cela ferait perdre le focus.
  const list = $('list');
  if (nodes.length !== list.children.length || nodes.some((n, i) => n !== list.children[i])) list.replaceChildren(...nodes);

  const [title, text] = $('empty').children;
  $('empty').hidden = !loaded || visible.length > 0;
  if (products.size === 0) {
    title.textContent = 'Aucun produit pour l’instant';
    text.textContent = 'Touchez Entrée pour scanner un premier article, ou + pour le saisir.';
  } else if (filter === 'empty' && words.length === 0 && !place) {
    title.textContent = 'Rien d’épuisé';
    text.textContent = 'Tous vos produits sont en stock.';
  } else if (filter === 'soon' && words.length === 0 && !place) {
    title.textContent = 'Rien à consommer vite';
    text.textContent = `Aucune date de péremption connue dans les ${SOON} jours.`;
  } else {
    title.textContent = 'Aucun produit trouvé';
    text.textContent = 'Essayez un autre mot ou un autre filtre.';
  }
}

// Les emplacements utilisés ; « Partout » les réunit.
function renderPlaces(all) {
  const used = new Set(all.flatMap(placesOf));
  const shown = sortedPlaces().filter(([id]) => used.has(id));
  if (!used.has(place) || !places.has(place)) place = 0;
  const box = $('places');
  // Ne pas recréer les mêmes boutons : cela ferait perdre le focus.
  const key = JSON.stringify(shown);
  if (box.dataset.key !== key) {
    box.dataset.key = key;
    for (const b of box.querySelectorAll('[data-place]')) b.remove();
    const buttons = (shown.length ? [[0, 'Partout'], ...shown] : []).map(([id, name]) => {
      const btn = el('button', '', name);
      btn.type = 'button';
      btn.dataset.place = id;
      btn.onclick = () => { place = id; render(); };
      return btn;
    });
    $('places-edit').before(...buttons);
  }
  for (const b of box.querySelectorAll('[data-place]')) b.ariaPressed = String(Number(b.dataset.place) === place);
}

function remember(p) {
  products.set(p.id, p);
  render();
  return p;
}

function forget(id) {
  products.delete(id);
  rows.delete(id);
  render();
}

async function load() {
  try {
    const [list, names] = await Promise.all([api('GET', '/api/products'), api('GET', '/api/places')]);
    places.clear();
    for (const { id, name } of names) places.set(id, name);
    products.clear();
    for (const p of list) products.set(p.id, p);
    loaded = true;
    render();
  } catch (err) {
    toast(err.message, true);
  }
}

// Les mouvements partent un par un, pour qu'une rafale de touches affiche
// toujours la quantité la plus récente.
let queue = Promise.resolve();
function enqueue(request) {
  const sent = queue.then(request);
  queue = sent.catch(() => {});
  return sent;
}

// options : expires (péremption d'une entrée), wasted (sortie jetée), place.
function move({ id }, delta, options) {
  return enqueue(async () => {
    const { movement, ...p } = await api('POST', `/api/products/${id}/movements`, { delta, ...options });
    return { p: remember(p), delta, movement, ...options };
  });
}

function announce({ p, delta, movement, wasted, place: where = delta > 0 ? p.placeId : undefined }) {
  const change = `${delta > 0 ? '+' : '−'}${withUnit(Math.abs(delta), p.unit)}${wasted ? ' (jeté)' : ''}${where && placesOf(p).length > 1 ? ` (${placeName(where)})` : ''}`;
  toast(`${p.name} : ${change}, ${withUnit(p.quantity, p.unit)} en stock`, false, () => undo(p.id, movement));
}

async function undo(id, movement) {
  try {
    await enqueue(async () => remember(await api('DELETE', `/api/products/${id}/movements/${movement}`)));
    toast('Mouvement annulé');
  } catch (err) {
    toast(err.message, true);
  }
  if ($('product').open && current.id === id) {
    current = products.get(id) ?? current;
    fillProduct();
    loadHistory();
  }
  if (location.hash === '#stats') loadStats();
}

$('search').oninput = render;
$('filters').onclick = (e) => {
  const btn = e.target.closest('button');
  if (btn) setFilter(btn.dataset.filter);
};
function setFilter(value) {
  filter = value;
  for (const b of $('filters').children) b.ariaPressed = String(b.dataset.filter === filter);
  render();
}
$('new').onclick = () => openEditor({ quantity: 1 });
$('scan-in').onclick = () => openScanner('in');
$('scan-out').onclick = () => openScanner('out');
document.addEventListener('visibilitychange', () => {
  if (document.visibilityState !== 'visible') return;
  load(); // modifié depuis un autre téléphone ?
  if (location.hash === '#stats') loadStats();
});

/* ---------- Statistiques ---------- */

let period = '30d';
let statsRequest = 0;

async function loadStats() {
  const request = ++statsRequest;
  $('s-out').ariaBusy = 'true';
  try {
    const tz = encodeURIComponent(Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC');
    const stats = await api('GET', `/api/stats?period=${period}&tz=${tz}`);
    if (request !== statsRequest) return; // une autre période a été choisie entre-temps
    renderStats(stats, period, { openCategory, openEmpty, openProduct: openFromStats });
  } catch (err) {
    toast(err.message, true);
  } finally {
    if (request === statsRequest) $('s-out').ariaBusy = 'false';
  }
}

function openCategory(kind, category) {
  $('search').value = category;
  place = 0;
  setFilter(kind);
  location.hash = '#stocks';
}

function openEmpty() {
  $('search').value = '';
  place = 0;
  setFilter('empty');
  location.hash = '#stocks';
}

async function openFromStats(id) {
  if (!products.has(id)) return;
  await openProduct(products.get(id));
  loadStats();
}

$('s-period').onclick = (e) => {
  const btn = e.target.closest('button');
  if (!btn) return;
  period = btn.dataset.value;
  for (const b of $('s-period').children) b.ariaPressed = String(b === btn);
  loadStats();
};

const VIEWS = { '#stocks': 'view-stocks', '#courses': 'view-shopping', '#stats': 'view-stats' };

function showView() {
  const shown = location.hash in VIEWS ? location.hash : '#stocks';
  for (const [hash, id] of Object.entries(VIEWS)) $(id).hidden = hash !== shown;
  for (const a of document.querySelectorAll('.tabs a')) a.ariaCurrent = a.hash === shown ? 'page' : null;
  scrollTo(0, 0);
  if (shown === '#stats') loadStats();
}
addEventListener('hashchange', showView);

$('shop-share').onclick = async () => {
  try {
    const message = await shareList();
    if (message) toast(message);
  } catch (err) {
    toast(err.message, true);
  }
};

/* ---------- Fiche produit ---------- */

let current; // produit affiché

function fillProduct() {
  const p = current;
  $('p-name').textContent = p.name;
  $('p-qty').textContent = withUnit(p.quantity, p.unit);
  $('p-icon').setAttribute('href', `#i-${p.kind}`);
  setImage($('p-photo'), p.photo);
  const { net, netUnit, kcal, score, nova, green } = nutrition(p);
  const perUnit = !p.unit && net > 0;
  $('p-facts').textContent = [
    p.quantity === 0 && whereabouts(p),
    perUnit && `${withUnit(net, netUnit)} l’unité`,
    kcal !== null && `${withUnit(kcal, 'kcal')} pour 100\u00a0${/^(L|cl)$/.test(p.unit || netUnit) ? 'ml' : 'g'}`,
  ].filter(Boolean).join(' · ');

  $('p-scores').replaceChildren(...[
    ['Nutri-Score', score, grade(score)],
    ['Green-Score', green, grade(green)],
    ['NOVA', nova && `nova-${nova}`, String(nova), NOVA[nova]],
  ].filter(([, value]) => value).map(([name, value, text, note = '']) => {
    const badge = el('b', 'badge', text);
    badge.dataset.score = value;
    return el('span', '', `${name} `, badge, note && ` ${note}`);
  }));
  // Mêmes codes que ceux cherchés par le serveur (voir Fetch dans lookup.go).
  if (/^\d{8,14}$/.test(p.barcode) && !/^2\d{12}$/.test(p.barcode)) {
    const link = el('a', '', 'Fiche Open Food Facts');
    link.href = `https://fr.openfoodfacts.org/produit/${p.barcode}`;
    link.target = '_blank';
    link.rel = 'noopener noreferrer';
    $('p-scores').append(link);
  }

  const lots = lotsOf(p);
  $('p-stock').hidden = lots.length === 0;
  $('p-lots').replaceChildren(...lots.map((lot) => {
    const li = el('li', '', el('b', '', withUnit(lot.quantity, p.unit)),
      el('span', '', `${placeName(lot.place)}, ${lot.expires ? formatDay(lot.expires) : 'sans date'}`));
    if (lot.expires) {
      const days = daysUntil(lot.expires);
      li.append(el('span', `when ${expiryClass(days)}`, relativeDay(days)));
    }
    return li;
  }));
  $('p-place').refill($('p-place').value);
  fillAmount();
}

function fillAmount() {
  const n = parseNumber($('p-amount').value);
  const label = n > 0 ? ` ${withUnit(n, current.unit)}` : '';
  $('p-in').textContent = `Entrer${label}`;
  $('p-out').textContent = `Sortir${label}`;
  $('p-waste').textContent = `Jeter${label} (périmé, abîmé…)`;
}

async function loadHistory() {
  const id = current.id;
  const list = $('p-history');
  try {
    const movements = await api('GET', `/api/products/${id}/movements`);
    if (current.id !== id) return;
    list.replaceChildren(...movements.map((m, i) => {
      const li = document.createElement('li');
      const add = (tag, cls, text) => {
        const el = document.createElement(tag);
        el.className = cls;
        el.textContent = text;
        li.append(el);
        return el;
      };
      const moved = m.delta === 0 && !m.correction;
      if (m.correction) add('span', 'delta', 'Corrigé');
      else if (moved) {
        const [from, to] = [-1, 1].map((sign) => m.lots.filter((lot) => lot.quantity * sign > 0));
        add('span', 'delta', `Déplacé ${withUnit(sum(to), m.unit)}`);
        add('span', 'route', `${placeName(from[0].place)} → ${placeName(to[0].place)}`);
      }
      else add('span', `delta ${m.delta > 0 ? 'plus' : 'minus'}`, `${m.delta > 0 ? '+' : '−'}${withUnit(Math.abs(m.delta), m.unit)}${m.wasted ? ' jeté' : ''}`);
      add('time', '', dateTime.format(m.at * 1000));
      // Annuler plutôt que faire le mouvement inverse, qui compterait comme consommation.
      if (i === 0 && !m.correction) add('button', 'link', 'Annuler').onclick = () => undo(id, m.id);
      if (!moved) add('span', 'after', `reste ${withUnit(m.quantity, m.unit)}`);
      return li;
    }));
    if (movements.length === 0) list.textContent = 'Aucun mouvement.';
  } catch {
    list.textContent = 'Historique indisponible.';
  }
}

// mode 'in' ou 'out' : un seul bouton, celui du geste en cours.
function openProduct(p, mode) {
  current = p;
  $('p-amount').value = '1';
  $('p-expires').value = '';
  $('p-error').textContent = '';
  $('p-history').replaceChildren();
  $('p-in').hidden = mode === 'out';
  $('p-out').hidden = mode === 'in';
  $('p-waste').hidden = mode === 'in';
  $('p-expires-field').hidden = mode === 'out';
  const { id } = p;
  const latest = () => products.get(id) ?? p;
  const usual = p.placeId ?? 0;
  const first = lotsOf(p)[0]?.place ?? usual; // là où ça périme le plus tôt
  fillPlaces($('p-place'),
    place && (mode === 'in' || stockAt(p, place)) ? place : mode === 'in' || (!mode && stockAt(p, usual)) ? usual : first,
    () => (mode === 'out' ? stockedPlaces(latest()) : withStock(latest(), allPlaces())));
  $('p-place-field').hidden = mode === 'out' && placesOf(p).length === 1;
  $('p-place-label').textContent = { in: 'Ranger dans', out: 'Prendre dans' }[mode] ?? 'Emplacement';
  fillProduct();
  loadHistory();
  const closed = show($('product'));
  // Sans cela le premier bouton (Fermer) prendrait le focus.
  (mode === 'out' ? $('p-out') : $('p-in')).focus({ preventScroll: true });
  return closed;
}

async function submitMove(sign, wasted = false) {
  const amount = parseNumber($('p-amount').value);
  if (!(amount > 0)) {
    $('p-error').textContent = 'Indiquez une quantité supérieure à zéro.';
    return;
  }
  const options = { place: Number($('p-place').value) };
  if (wasted) options.wasted = true;
  if (sign > 0) {
    if ($('p-expires').validity.badInput) {
      $('p-error').textContent = 'La date de péremption est incomplète.';
      return;
    }
    if ($('p-expires').value) options.expires = $('p-expires').value;
  }
  const buttons = [$('p-in'), $('p-out'), $('p-waste')];
  buttons.forEach((b) => { b.disabled = true; });
  $('p-error').textContent = '';
  try {
    const done = await move(current, sign * amount, options);
    $('product').close();
    announce(done);
  } catch (err) {
    $('p-error').textContent = err.message;
  } finally {
    buttons.forEach((b) => { b.disabled = false; });
  }
}

function bump(delta) {
  const n = parseNumber($('p-amount').value) || 0;
  $('p-amount').value = decimal(Math.max(delta > 0 ? 1 : 0, round3(n + delta)));
  fillAmount();
}

$('p-less').onclick = () => bump(-1);
$('p-more').onclick = () => bump(1);
$('p-amount').oninput = fillAmount;
$('p-amount').onfocus = (e) => e.target.select();
$('p-in').onclick = () => submitMove(1);
$('p-out').onclick = () => submitMove(-1);
$('p-waste').onclick = () => submitMove(-1, true);
$('p-edit').onclick = async () => {
  await openEditor(current);
  const p = products.get(current.id);
  if (!p) return $('product').close(); // supprimé
  current = p;
  fillProduct();
  loadHistory();
};

/* ---------- Déplacer ---------- */

$('p-move').onclick = () => {
  const { id } = current;
  $('m-title').textContent = `Déplacer ${current.name}`;
  $('m-error').textContent = '';
  const chosen = Number($('p-place').value);
  fillPlaces($('m-from'), stockAt(current, chosen) ? chosen : lotsOf(current)[0].place, () => stockedPlaces(products.get(id)));
  fillDestinations('');
  show($('mover'));
};

// On part de tout ce qui s'y trouve ; la destination est toujours un autre endroit.
function fillDestinations(value) {
  const { id } = current;
  const from = Number($('m-from').value);
  $('m-amount').value = decimal(stockAt(products.get(id), from));
  fillPlaces($('m-to'), value, () => [['', 'Choisir…'], ...withStock(products.get(id), sortedPlaces().filter(([to]) => to !== from))]);
}
$('m-from').onchange = () => fillDestinations($('m-to').value);
$('m-amount').onfocus = (e) => e.target.select();

$('m-form').onsubmit = async (e) => {
  e.preventDefault();
  const quantity = parseNumber($('m-amount').value);
  const from = Number($('m-from').value);
  const to = Number($('m-to').value);
  const error = !to ? 'Choisissez où le ranger.' : !(quantity > 0) ? 'Indiquez une quantité supérieure à zéro.' : '';
  $('m-error').textContent = error;
  if (error) return;
  $('m-save').disabled = true;
  try {
    const { movement, ...p } = await enqueue(() => api('POST', `/api/products/${current.id}/transfers`, { from, to, quantity }));
    current = remember(p);
    $('mover').close();
    fillProduct();
    loadHistory();
    toast(`${withUnit(quantity, p.unit)} : ${placeName(from)} → ${placeName(to)}`, false, () => undo(p.id, movement));
  } catch (err) {
    $('m-error').textContent = err.message;
  } finally {
    $('m-save').disabled = false;
  }
};

/* ---------- Réglage des emplacements ---------- */

function openPlaces() {
  $('pl-error').textContent = '';
  $('pl-form').reset();
  fillPlaceList();
  return show($('places-dialog'));
}
for (const btn of document.querySelectorAll('[data-places]')) btn.onclick = openPlaces;

function fillPlaceList() {
  $('pl-list').replaceChildren(...sortedPlaces().map(([id, name]) => {
    const input = el('input');
    input.value = name;
    input.maxLength = 60;
    input.autocomplete = 'off';
    input.ariaLabel = `Nom de l’emplacement ${name}`;
    input.onchange = () => savePlaces(() => api('PATCH', `/api/places/${id}`, { name: input.value }));
    const remove = $('remove').content.firstElementChild.cloneNode(true);
    remove.ariaLabel = `Supprimer ${name}`;
    remove.onclick = () => {
      const n = [...products.values()].filter((p) => stockAt(p, id)).length;
      const kept = n ? ` ${plural(n, 'produit')} y ${n > 1 ? 'sont rangés et resteront' : 'est rangé et restera'} en stock, sans emplacement.` : '';
      if (confirm(`Supprimer l’emplacement « ${name} » ?${kept}`)) savePlaces(() => api('DELETE', `/api/places/${id}`));
    };
    return el('li', '', input, remove);
  }));
}

// Applique un changement, puis le reporte partout où les emplacements figurent.
async function savePlaces(request) {
  $('pl-error').textContent = '';
  let ok = true;
  try {
    await enqueue(request);
  } catch (err) {
    ok = false;
    $('pl-error').textContent = err.message;
  }
  await load();
  fillPlaceList();
  for (const select of document.querySelectorAll('dialog[open] select.place')) select.refill?.(select.value);
  if ($('product').open) {
    current = products.get(current.id) ?? current;
    fillProduct();
  }
  return ok;
}

$('pl-form').onsubmit = async (e) => {
  e.preventDefault();
  const name = $('pl-name').value;
  if (name.trim() && await savePlaces(() => api('POST', '/api/places', { name }))) $('pl-form').reset();
};

/* ---------- Création / modification ---------- */

let editing; // produit modifié, ou null pour une création
let photo; // nouvelle photo (Blob), null si elle est retirée, undefined si inchangée

function setPhoto(blob, url = '') {
  if ($('e-preview').src.startsWith('blob:')) URL.revokeObjectURL($('e-preview').src);
  photo = blob;
  setImage($('e-preview'), blob ? URL.createObjectURL(blob) : url);
  $('e-photo-remove').hidden = !blob && !url;
}

function openEditor(p) {
  editing = p.id ? p : null;
  $('e-title').textContent = editing ? 'Modifier la fiche' : 'Nouveau produit';
  $('e-name').value = p.name ?? '';
  $('e-unit').value = p.unit ?? '';
  $('e-barcode').value = p.barcode ?? '';
  $('e-form').elements.kind.value = p.kind || 'nourriture';
  $('e-category').value = p.category ?? '';
  fillCategories();
  $('e-min').value = p.minQuantity ? decimal(p.minQuantity) : '';
  $('e-lots').replaceChildren();
  const lots = lotsOf(p);
  // Toujours une ligne, même pour un produit épuisé : elle porte son emplacement.
  for (const lot of lots.length ? lots : [{ quantity: p.quantity, place: p.placeId ?? place, expires: '' }]) addLot(lot);
  initialLots = lotsKey();
  showTotal();
  const { net, netUnit, kcal, score, nova, green } = nutrition(p);
  $('e-net').value = net ? decimal(net) : '';
  $('e-net-unit').value = netUnit || (p.kind === 'boisson' ? 'cl' : 'g');
  $('e-kcal').value = kcal === null ? '' : decimal(kcal);
  $('e-score').value = score;
  $('e-nova').value = String(nova);
  $('e-green').value = green;
  showNet();
  $('e-error').textContent = '';
  $('e-delete').hidden = !editing;
  setPhoto(p.photoBlob, p.photo);
  return show($('editor'));
}

/* Stock : une ligne par emplacement et par date */

let initialLots; // lignes à l'ouverture, pour n'envoyer qu'un stock corrigé

function addLot({ place: where, expires, quantity }) {
  const row = $('lot').content.firstElementChild.cloneNode(true);
  row.querySelector('.lot-quantity').value = decimal(quantity);
  row.querySelector('.lot-quantity').oninput = showTotal;
  fillPlaces(row.querySelector('.place'), where);
  row.querySelector('.lot-date').value = expires;
  row.querySelector('button').onclick = () => { row.remove(); showTotal(); };
  $('e-lots').append(row);
  return row;
}

const lotRows = () => [...$('e-lots').children].map((row) => ({
  row,
  place: Number(row.querySelector('.place').value),
  expires: row.querySelector('.lot-date').value,
  quantity: row.querySelector('.lot-quantity').value.trim() ? parseNumber(row.querySelector('.lot-quantity').value) : 0,
}));
const lotsKey = () => JSON.stringify(lotRows().map(({ place: where, expires, quantity }) => [where, expires, quantity]));

function showTotal() {
  const rows = lotRows();
  const total = sum(rows);
  $('e-total').hidden = rows.length < 2 || Number.isNaN(total);
  $('e-total').textContent = `Total : ${withUnit(total, $('e-unit').value)}`;
  // La dernière ligne reste : elle porte l'emplacement d'un produit épuisé.
  for (const { row } of rows) row.querySelector('button').hidden = rows.length < 2;
}

$('e-lot-add').onclick = () => {
  const last = lotRows().at(-1);
  addLot({ place: last?.place ?? 0, expires: '', quantity: 1 }).querySelector('.lot-quantity').select();
  showTotal();
};

// Le contenu d'une unité n'a de sens que pour un article compté à l'unité.
function showNet() { $('e-net-pair').hidden = $('e-unit').value !== ''; }
$('e-unit').onchange = () => { showNet(); showTotal(); };

function knownCategories(kind) {
  const names = new Set(CATEGORIES[kind]);
  for (const p of products.values()) if (p.kind === kind && p.category) names.add(p.category);
  return [...names].sort(byName.compare);
}

function fillCategories() {
  $('e-categories').replaceChildren(...knownCategories($('e-form').elements.kind.value).map((name) => new Option(name, name)));
}
for (const radio of $('e-form').elements.kind) radio.onchange = fillCategories;

// « epicerie » devient « Épicerie » si elle existe déjà : une seule ligne dans
// les statistiques.
function matchKnown(names, text) {
  const wanted = fold(text.trim());
  return names.find((name) => fold(name) === wanted) ?? text;
}

// Réduit la photo avant l'envoi : quelques dizaines de Ko au lieu de plusieurs Mo.
async function shrink(file) {
  const bitmap = await createImageBitmap(file);
  const scale = Math.min(1, 900 / Math.max(bitmap.width, bitmap.height));
  const canvas = document.createElement('canvas');
  canvas.width = Math.round(bitmap.width * scale);
  canvas.height = Math.round(bitmap.height * scale);
  const ctx = canvas.getContext('2d');
  ctx.fillStyle = '#fff'; // fond des PNG transparents
  ctx.fillRect(0, 0, canvas.width, canvas.height);
  ctx.drawImage(bitmap, 0, 0, canvas.width, canvas.height);
  const blob = await new Promise((resolve) => canvas.toBlob(resolve, 'image/jpeg', 0.82));
  if (!blob) throw new Error('conversion impossible');
  return blob;
}

$('e-photo').onchange = async (e) => {
  const [file] = e.target.files;
  e.target.value = ''; // pour pouvoir rechoisir le même fichier
  if (!file) return;
  try {
    setPhoto(await shrink(file));
    $('e-error').textContent = '';
  } catch {
    $('e-error').textContent = 'Cette image est illisible, essayez-en une autre.';
  }
};
$('e-photo-remove').onclick = () => setPhoto(null);

$('e-scan').onclick = async () => {
  const code = await openScanner('pick');
  if (code) $('e-barcode').value = code;
};

$('e-form').onsubmit = async (e) => {
  e.preventDefault();
  const fail = (field, message) => { $('e-error').textContent = message; $(field).focus(); };
  if (!$('e-name').value.trim()) return fail('e-name', 'Donnez un nom au produit.');
  let net = $('e-net').value.trim() ? parseNumber($('e-net').value) : 0;
  if ($('e-net-pair').hidden) net ||= 0; // champ masqué : ne pas bloquer dessus
  const kcal = $('e-kcal').value.trim() ? parseNumber($('e-kcal').value) : null;
  const minQuantity = $('e-min').value.trim() ? parseNumber($('e-min').value) : 0;
  if (Number.isNaN(minQuantity)) return fail('e-min', 'Indiquez le stock minimum, par exemple 2.');
  const rows = lotRows();
  for (const { row, expires, quantity: n } of rows) {
    const [field, message] = row.querySelector('.lot-date').validity.badInput ? ['.lot-date', 'La date de péremption est incomplète.']
      : Number.isNaN(n) ? ['.lot-quantity', 'Indiquez une quantité, par exemple 2 ou 1,5.']
        : expires && !n ? ['.lot-quantity', 'Indiquez combien d’articles périment à cette date.'] : [];
    if (!field) continue;
    $('e-error').textContent = message;
    row.querySelector(field).focus();
    return;
  }
  if (Number.isNaN(net)) return fail('e-net', 'Indiquez le contenu d’une unité, par exemple 400.');
  if (Number.isNaN(kcal)) return fail('e-kcal', 'Indiquez les calories, par exemple 250.');

  const body = {
    name: $('e-name').value,
    kind: e.target.elements.kind.value,
    category: matchKnown(knownCategories(e.target.elements.kind.value), $('e-category').value),
    minQuantity,
    unit: $('e-unit').value,
    barcode: $('e-barcode').value,
  };
  // Stock envoyé seulement s'il a été corrigé, pour ne pas écraser un mouvement
  // fait entre-temps depuis un autre téléphone.
  if (!editing || lotsKey() !== initialLots) {
    const lots = rows.filter((lot) => lot.quantity).map(({ row, ...lot }) => lot);
    body.lots = lots;
    body.quantity = sum(lots);
    // Les prochaines entrées iront au même endroit, tant qu'il reste listé.
    const used = (lots.length ? lots : rows).map((lot) => lot.place);
    body.placeId = used.includes(editing?.placeId) ? editing.placeId : used[0] ?? editing?.placeId ?? 0;
  }
  // De même pour la nutrition, que le serveur complète en arrière-plan.
  const facts = {
    net, netUnit: net ? $('e-net-unit').value : '', kcal, score: $('e-score').value, nova: Number($('e-nova').value), green: $('e-green').value,
  };
  const before = nutrition(editing ?? {});
  if (Object.keys(facts).some((key) => facts[key] !== before[key])) body.nutrition = facts;

  $('e-save').disabled = true;
  $('e-error').textContent = '';
  try {
    // editing est mis à jour tout de suite : si l'envoi de la photo échoue,
    // réessayer modifie ce produit au lieu d'en créer un second.
    editing = remember(await (editing
      ? api('PATCH', `/api/products/${editing.id}`, body)
      : api('POST', '/api/products', body)));
    initialLots = lotsKey();
    if (photo) editing = remember(await api('PUT', `/api/products/${editing.id}/photo`, photo));
    else if (photo === null) editing = remember(await api('DELETE', `/api/products/${editing.id}/photo`));
    $('editor').close();
    toast(`${editing.name} : ${withUnit(editing.quantity, editing.unit)} en stock`);
  } catch (err) {
    $('e-error').textContent = err.message;
  } finally {
    $('e-save').disabled = false;
  }
};

$('e-delete').onclick = async () => {
  if (!confirm(`Supprimer « ${editing.name} » de vos stocks ? Sa consommation passée reste dans les statistiques.`)) return;
  try {
    await api('DELETE', `/api/products/${editing.id}`);
    forget(editing.id);
    $('editor').close();
    toast(`${editing.name} supprimé`);
  } catch (err) {
    $('e-error').textContent = err.message;
  }
};

/* ---------- Scanner ---------- */

const scanner = new Scanner($('video'), onCode);
let scanMode; // 'in', 'out', ou 'pick' pour remplir le champ code-barres
let picked;
let unknown; // article inconnu proposé à l'ajout
let idleStatus = ''; // message entre deux scans : consigne, ou raison de l'absence de caméra
let burst = saved.get('rafale', false); // un mouvement par scan, sans ouvrir la fiche

function scanStatus(text) { $('scan-status').textContent = text; }

function setScanMode(mode) {
  scanMode = mode;
  $('scan-mode').hidden = mode === 'pick';
  for (const b of $('scan-mode').children) b.ariaPressed = String(b.dataset.mode === mode);
  $('scan-burst').hidden = mode === 'pick';
  $('scan-burst').ariaPressed = String(burst);
  $('scan-burst').textContent = `Rafale : ${mode === 'out' ? '−1' : '+1'} à chaque scan`;
}

function readyToScan() {
  unknown = null;
  $('scan-add').hidden = true;
  scanStatus(idleStatus);
  scanner.resume();
}

async function startCamera() {
  $('scanner').classList.remove('no-camera');
  $('scan-photo').hidden = true;
  $('torch').hidden = true;
  $('torch').ariaPressed = 'false';
  scanStatus('Ouverture de la caméra…');
  try {
    await scanner.start();
    if (!$('scanner').open) return;
    $('torch').hidden = !scanner.hasTorch;
    idleStatus = 'Placez le code-barres dans le cadre';
    readyToScan();
  } catch (err) {
    scanner.stop();
    $('scanner').classList.add('no-camera');
    $('scan-photo').hidden = false;
    scanStatus(idleStatus = err.message);
  }
}

async function openScanner(mode) {
  setScanMode(mode);
  picked = '';
  unknown = null;
  $('scan-add').hidden = true;
  $('scan-manual').reset();
  const closed = show($('scanner'));
  $('scan-close').focus();
  startCamera();
  await closed;
  scanner.stop();
  return picked;
}

async function onCode(code) {
  scanner.pause();
  navigator.vibrate?.(60);
  if (scanMode === 'pick') {
    picked = code;
    $('scanner').close();
    return;
  }
  $('scan-add').hidden = true;
  scanStatus(`Recherche de ${code}…`);
  let found;
  try {
    found = await api('GET', `/api/barcodes/${encodeURIComponent(code)}`);
  } catch (err) {
    readyToScan();
    toast(err.message, true);
    return;
  }
  if (!$('scanner').open) return;
  if (found.product) {
    const p = remember(found.product);
    const delta = scanMode === 'in' ? 1 : -1;
    if (burst && !mustAsk(p, delta)) await move(p, delta).then(announce).catch((err) => toast(`${p.name} : ${err.message.toLowerCase()}`, true));
    else await openProduct(p, scanMode);
  } else if (scanMode === 'in') {
    await addUnknown(found);
  } else {
    readyToScan();
    unknown = found;
    scanStatus(`${found.suggestion?.name ?? found.barcode} n’est pas dans vos stocks.`);
    $('scan-add').hidden = false;
    return;
  }
  readyToScan();
}

function addUnknown({ barcode, suggestion }) {
  let photoBlob;
  if (suggestion?.photo) {
    photoBlob = new Blob([Uint8Array.from(atob(suggestion.photo), (c) => c.charCodeAt(0))]);
  }
  const { name, kind, category, nutrition } = suggestion ?? {};
  return openEditor({ barcode, name, kind, category, nutrition, quantity: 1, photoBlob });
}

$('scan-close').onclick = () => $('scanner').close();
$('scan-mode').onclick = (e) => {
  const btn = e.target.closest('button');
  if (!btn) return;
  setScanMode(btn.dataset.mode);
  readyToScan();
};
$('scan-burst').onclick = () => {
  burst = !burst;
  saved.set('rafale', burst);
  setScanMode(scanMode);
};
$('scan-add').onclick = async () => {
  scanner.pause();
  await addUnknown(unknown);
  readyToScan();
};
$('scan-manual').onsubmit = (e) => {
  e.preventDefault();
  const code = e.target.elements.code.value.trim();
  if (!code) return;
  document.activeElement.blur(); // referme le clavier
  e.target.reset();
  onCode(code);
};
$('scan-photo').onchange = async (e) => {
  const [file] = e.target.files;
  e.target.value = '';
  if (!file) return;
  scanStatus('Lecture de la photo…');
  let code = '';
  try { code = await decodePhoto(file); } catch { /* traité comme une photo sans code */ }
  if (code) onCode(code);
  else scanStatus('Aucun code-barres trouvé. Reprenez la photo de plus près, bien à plat.');
};
$('torch').onclick = async () => {
  const on = $('torch').ariaPressed !== 'true';
  try {
    await scanner.setTorch(on);
    $('torch').ariaPressed = String(on);
  } catch {
    $('torch').hidden = true;
  }
};
// Le système coupe la caméra quand l'application passe en arrière-plan.
document.addEventListener('visibilitychange', () => {
  if (openDialogs.at(-1) !== $('scanner') || $('scanner').classList.contains('no-camera')) return;
  if (document.visibilityState === 'visible') startCamera();
  else scanner.stop();
});

/* ---------- Démarrage ---------- */

load();
showView();
navigator.serviceWorker?.register('/sw.js').catch((err) => console.warn('Service worker :', err));
// Précharge le décodeur pour que le premier scan soit immédiat.
addEventListener('load', () => setTimeout(() => loadDecoder().catch(() => {}), 1500));
