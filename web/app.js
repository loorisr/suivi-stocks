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
const PLACES = ['Cave', 'Congélateur', 'Frigo', 'Placard'];
const NOVA = ['', 'peu ou pas transformé', 'ingrédient culinaire', 'transformé', 'ultra-transformé'];

const dateTime = new Intl.DateTimeFormat('fr-FR', { day: '2-digit', month: '2-digit', year: '2-digit', hour: '2-digit', minute: '2-digit' });

const products = new Map();
let loaded = false;
let filter = 'all';
let place = ''; // emplacement choisi, vide pour tous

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

// Jours restants avant la première date de péremption ; Infinity sans date.
const daysLeft = (p) => (lotsOf(p).length ? daysUntil(p.lots[0].expires) : Infinity);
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
      // ±1 n'a pas de sens pour des grammes ou des litres : on demande combien.
      if (p.unit) openProduct(p, delta > 0 ? 'in' : 'out');
      else move(p, delta).then(announce).catch((err) => toast(err.message, true));
    };
  }
  return row;
}

function fillRow(row, p) {
  row.classList.toggle('none', p.quantity === 0);
  row.querySelector('.name').textContent = p.name;
  row.querySelector('.category').textContent = [p.category, p.location].filter(Boolean).join(' · ');
  const { score } = nutrition(p);
  const badge = row.querySelector('.badge');
  badge.hidden = !score;
  badge.dataset.score = score;
  badge.textContent = score.toUpperCase();
  badge.role = 'img';
  badge.ariaLabel = `Nutri-Score ${score.toUpperCase()}`;
  const days = daysLeft(p);
  const expiry = row.querySelector('.expiry');
  expiry.hidden = days > SOON;
  expiry.className = `expiry ${expiryClass(days)}`;
  expiry.textContent = days < 0 ? 'Périmé' : days === 0 ? 'Aujourd’hui' : days === 1 ? 'Demain' : plural(days, 'jour');
  row.querySelector('use').setAttribute('href', `#i-${p.kind}`);
  setImage(row.querySelector('img'), p.photo);
  row.querySelector('.qty b').textContent = number.format(p.quantity);
  row.querySelector('.qty small').textContent = p.quantity === 0 ? 'épuisé' : p.unit;
  row.querySelector('.minus').disabled = p.quantity === 0;
  row.querySelector('.minus').ariaLabel = `Sortir ${p.name}`;
  row.querySelector('.plus').ariaLabel = `Entrer ${p.name}`;
}

function render() {
  const all = [...products.values()];
  renderShopping(all, loaded);
  renderPlaces(all);
  const soon = all.filter((p) => daysLeft(p) <= SOON).length;
  $('soon-count').textContent = soon;
  $('soon-count').hidden = soon === 0;

  const words = fold($('search').value).split(/\s+/).filter(Boolean);
  const kept = { all: () => true, soon: (p) => daysLeft(p) <= SOON, empty: (p) => p.quantity === 0 }[filter] ?? ((p) => p.kind === filter);
  const visible = all
    .filter((p) => kept(p) && (!place || p.location === place))
    .filter((p) => { const text = fold(`${p.name} ${p.category} ${p.location ?? ''} ${p.barcode}`); return words.every((w) => text.includes(w)); })
    .sort((a, b) => (filter === 'soon' && daysLeft(a) - daysLeft(b)) || byName.compare(a.name, b.name) || a.id - b.id);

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
  const names = [...new Set(all.map((p) => p.location).filter(Boolean))].sort(byName.compare);
  if (!names.includes(place)) place = '';
  const box = $('places');
  box.hidden = names.length === 0;
  const wanted = ['', ...names];
  // Ne pas recréer les mêmes boutons : cela ferait perdre le focus.
  if (wanted.length !== box.children.length || wanted.some((name, i) => name !== box.children[i].dataset.place)) {
    box.replaceChildren(...wanted.map((name) => {
      const btn = el('button', '', name || 'Partout');
      btn.type = 'button';
      btn.dataset.place = name;
      btn.onclick = () => { place = name; render(); };
      return btn;
    }));
  }
  for (const b of box.children) b.ariaPressed = String(b.dataset.place === place);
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
    const list = await api('GET', '/api/products');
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

// options : expires (péremption d'une entrée) ou wasted (sortie jetée).
function move({ id }, delta, options) {
  return enqueue(async () => {
    const { movement, ...p } = await api('POST', `/api/products/${id}/movements`, { delta, ...options });
    return { p: remember(p), delta, movement, wasted: options?.wasted };
  });
}

function announce({ p, delta, movement, wasted }) {
  const change = `${delta > 0 ? '+' : '−'}${withUnit(Math.abs(delta), p.unit)}${wasted ? ' (jeté)' : ''}`;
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
  place = '';
  setFilter(kind);
  location.hash = '#stocks';
}

function openEmpty() {
  $('search').value = '';
  place = '';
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
    p.location,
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
  const undated = round3(p.quantity - lots.reduce((sum, lot) => sum + lot.quantity, 0));
  $('p-dates').hidden = lots.length === 0;
  $('p-lots').replaceChildren(...lots.map((lot) => {
    const days = daysUntil(lot.expires);
    return el('li', '', el('b', '', withUnit(lot.quantity, p.unit)), el('span', '', formatDay(lot.expires)),
      el('span', `when ${expiryClass(days)}`, relativeDay(days)));
  }));
  if (undated > 0) $('p-lots').append(el('li', '', el('b', '', withUnit(undated, p.unit)), el('span', '', 'sans date')));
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
      if (m.correction) add('span', 'delta', 'Corrigé');
      else add('span', `delta ${m.delta > 0 ? 'plus' : 'minus'}`, `${m.delta > 0 ? '+' : '−'}${withUnit(Math.abs(m.delta), m.unit)}${m.wasted ? ' jeté' : ''}`);
      add('time', '', dateTime.format(m.at * 1000));
      // Annuler plutôt que faire le mouvement inverse, qui compterait comme consommation.
      if (i === 0 && !m.correction) add('button', 'link', 'Annuler').onclick = () => undo(id, m.id);
      add('span', 'after', `reste ${withUnit(m.quantity, m.unit)}`);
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
  const options = {};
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
  setQuantityField(p.quantity);
  $('e-unit').value = p.unit ?? '';
  $('e-barcode').value = p.barcode ?? '';
  $('e-form').elements.kind.value = p.kind || 'nourriture';
  $('e-category').value = p.category ?? '';
  fillCategories();
  $('e-min').value = p.minQuantity ? decimal(p.minQuantity) : '';
  $('e-location').value = p.location ?? '';
  $('e-places').replaceChildren(...knownPlaces().map((name) => new Option(name, name)));
  $('e-lots').replaceChildren();
  for (const lot of lotsOf(p)) addLot(lot);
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

/* Dates de péremption : une ligne par date */

function addLot({ expires, quantity }) {
  const row = $('lot').content.firstElementChild.cloneNode(true);
  row.querySelector('.lot-quantity').value = decimal(quantity);
  row.querySelector('.lot-date').value = expires;
  row.querySelector('button').onclick = () => row.remove();
  $('e-lots').append(row);
  return row;
}

const lotRows = () => [...$('e-lots').children].map((row) => ({
  row,
  expires: row.querySelector('.lot-date').value,
  quantity: parseNumber(row.querySelector('.lot-quantity').value),
}));

$('e-lot-add').onclick = () => {
  const dated = lotRows().reduce((sum, lot) => sum + (lot.quantity || 0), 0);
  const left = round3((parseNumber($('e-quantity').value) || 0) - dated);
  addLot({ expires: '', quantity: Math.max(left, 0) }).querySelector('.lot-date').focus();
};

// Une seule date qui couvrait tout le stock continue de le couvrir.
let previousQuantity = '';
function setQuantityField(quantity) { $('e-quantity').value = previousQuantity = decimal(quantity); }
$('e-quantity').oninput = () => {
  const [only, ...others] = $('e-lots').querySelectorAll('.lot-quantity');
  if (only && !others.length && only.value === previousQuantity) only.value = $('e-quantity').value;
  previousQuantity = $('e-quantity').value;
};

// Le contenu d'une unité n'a de sens que pour un article compté à l'unité.
function showNet() { $('e-net-pair').hidden = $('e-unit').value !== ''; }
$('e-unit').onchange = showNet;

function knownCategories(kind) {
  const names = new Set(CATEGORIES[kind]);
  for (const p of products.values()) if (p.kind === kind && p.category) names.add(p.category);
  return [...names].sort(byName.compare);
}

function fillCategories() {
  $('e-categories').replaceChildren(...knownCategories($('e-form').elements.kind.value).map((name) => new Option(name, name)));
}
for (const radio of $('e-form').elements.kind) radio.onchange = fillCategories;

const knownPlaces = () => [...new Set([...PLACES, ...[...products.values()].map((p) => p.location).filter(Boolean)])].sort(byName.compare);

// « epicerie » devient « Épicerie » si elle existe déjà : une seule ligne dans
// les statistiques, un seul bouton par emplacement.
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
  const quantity = parseNumber($('e-quantity').value);
  if (!$('e-name').value.trim()) return fail('e-name', 'Donnez un nom au produit.');
  if (Number.isNaN(quantity)) return fail('e-quantity', 'Indiquez une quantité, par exemple 2 ou 1,5.');
  let net = $('e-net').value.trim() ? parseNumber($('e-net').value) : 0;
  if ($('e-net-pair').hidden) net ||= 0; // champ masqué : ne pas bloquer dessus
  const kcal = $('e-kcal').value.trim() ? parseNumber($('e-kcal').value) : null;
  const minQuantity = $('e-min').value.trim() ? parseNumber($('e-min').value) : 0;
  if (Number.isNaN(minQuantity)) return fail('e-min', 'Indiquez le stock minimum, par exemple 2.');
  const rows = lotRows();
  for (const { row, expires, quantity: n } of rows) {
    const [field, message] = row.querySelector('.lot-date').validity.badInput ? ['.lot-date', 'La date de péremption est incomplète.']
      : expires && !(n > 0) ? ['.lot-quantity', 'Indiquez combien d’articles périment à cette date.'] : [];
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
    location: matchKnown(knownPlaces(), $('e-location').value),
    minQuantity,
    unit: $('e-unit').value,
    barcode: $('e-barcode').value,
  };
  // Quantité envoyée seulement si elle a été corrigée, pour ne pas écraser un
  // mouvement fait entre-temps depuis un autre téléphone.
  if (!editing || quantity !== editing.quantity) body.quantity = quantity;
  // De même pour les dates. Une ligne sans date redevient du stock non daté.
  const lots = rows.filter((lot) => lot.expires).map(({ expires, quantity: n }) => ({ expires, quantity: n }))
    .sort((a, b) => (a.expires < b.expires ? -1 : 1));
  if (JSON.stringify(lots) !== JSON.stringify(lotsOf(editing ?? {}))) {
    if (round3(lots.reduce((sum, lot) => sum + lot.quantity, 0)) > quantity) {
      return fail('e-quantity', 'Les dates portent sur plus que la quantité en stock.');
    }
    body.lots = lots;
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
    // ±1 n'a pas de sens pour des grammes ou des litres : on demande combien.
    if (burst && !p.unit) await move(p, scanMode === 'in' ? 1 : -1).then(announce).catch((err) => toast(`${p.name} : ${err.message.toLowerCase()}`, true));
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
