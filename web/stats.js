// Écran Statistiques. Les quantités arrivent cumulées par unité de base
// ('' pour des unités, 'kg', 'L', 'kcal') : on n'additionne jamais des kilos et des litres.
import { $, el, grade, number, plural, withUnit } from './format.js';

const UNITS = { '': 'Unités', kg: 'Kilos', L: 'Litres', kcal: 'Calories' };
const short = new Intl.NumberFormat('fr-FR', { maximumFractionDigits: 1 });
const whole = new Intl.NumberFormat('fr-FR', { maximumFractionDigits: 0 });
const formats = {
  '30d': { every: 7, title: 'jour', tick: { day: 'numeric', month: 'short' }, full: { weekday: 'long', day: 'numeric', month: 'long' } },
  '13w': { every: 4, title: 'semaine', tick: { day: 'numeric', month: 'short' }, full: { day: 'numeric', month: 'long' }, prefix: 'Semaine du ' },
  '12m': { every: 3, title: 'mois', tick: { month: 'short' }, full: { month: 'long', year: 'numeric' } },
};

const NUTRI = ['a', 'b', 'c', 'd', 'e'];
const GREEN = ['a-plus', ...NUTRI, 'f'];

let unit = ''; // mesure choisie
let last; // derniers paramètres reçus, pour redessiner au changement de mesure

const amount = (n, u) => (u ? withUnit(n, u) : plural(n, 'unité'));
const amounts = (q) => Object.keys(UNITS).filter((u) => q[u]).map((u) => amount(q[u], u)).join(', ');
const percent = (n) => `${n > 0 && n < 1 ? 'moins de 1' : whole.format(n)}\u00a0%`;
const sum = (items, get) => Math.round(items.reduce((total, x) => total + (get(x) ?? 0), 0) * 1000) / 1000;

export function renderStats(stats, period, actions) {
  last = [stats, period, actions];
  renderStock(stats.stock, actions);
  const products = (n) => plural(n, 'produit');
  grades($('s-stock-nutri'), NUTRI, stats.nutriScore.stock, number.format, products, 'Aucun produit en stock.');
  grades($('s-stock-green'), GREEN, stats.greenScore.stock, number.format, products, 'Aucun produit en stock.');
  renderUnits(stats);
  renderOut(stats, period, actions);
}

/* ---------- Contenu ---------- */

function renderStock(stock, actions) {
  const tile = (label, kind) => {
    const rows = stock.filter((s) => s.kind === kind);
    const total = {};
    for (const u of Object.keys(UNITS)) total[u] = sum(rows, (s) => s.quantities[u]);
    return el('div', 'tile', el('span', '', label), el('b', '', plural(sum(rows, (s) => s.products), 'produit')), el('span', '', amounts(total)));
  };
  const total = (u) => sum(stock, (s) => s.totals?.[u]);
  const missing = (key, text) => { const n = sum(stock, (s) => s[key]); return n ? `${plural(n, 'produit')} ${text}` : ''; };
  const weight = el('div', 'tile', el('span', '', 'Poids total'), el('b', '', withUnit(total('kg'), 'kg')),
    el('span', '', total('L') ? `et ${withUnit(total('L'), 'L')} de liquides` : ''), el('span', '', missing('noWeight', 'sans poids')));
  const energy = el('div', 'tile', el('span', '', 'Calories'), el('b', '', withUnit(total('kcal'), 'kcal')),
    el('span', '', missing('noKcal', 'sans kcal')));
  const empty = sum(stock, (s) => s.empty);
  const emptyTile = el(empty ? 'button' : 'div', 'tile wide', el('b', '', number.format(empty)), el('span', '', empty >= 2 ? 'produits épuisés' : 'produit épuisé'));
  if (empty) emptyTile.onclick = actions.openEmpty;
  $('s-stock-tiles').replaceChildren(tile('Nourriture', 'nourriture'), tile('Boissons', 'boisson'), weight, energy, emptyTile);

  bars($('s-stock-bars'), stock.filter((s) => s.products > 0).map((s) => ({
    name: categoryName(s),
    value: s.products,
    label: number.format(s.products),
    detail: [amounts(s.quantities), s.totals?.kcal && withUnit(s.totals.kcal, 'kcal')].filter(Boolean).join(' · '),
    onclick: s.category ? () => actions.openCategory(s.kind, s.category) : null,
  })), 'Aucun produit en stock.');
}

const categoryName = (s) => s.category || (s.kind === 'boisson' ? 'Boissons sans catégorie' : 'Nourriture sans catégorie');

/* ---------- Consommation ---------- */

// Le choix de la mesure n'apparaît que si plusieurs ont été utilisées.
function renderUnits({ buckets }) {
  const used = Object.keys(UNITS).filter((u) => buckets.some((b) => b.in[u] || b.out[u] || b.wasted[u]));
  if (!used.includes(unit)) unit = used[0] ?? '';
  $('s-unit').hidden = used.length < 2;
  $('s-unit').replaceChildren(...used.map((u) => {
    const btn = el('button', '', UNITS[u]);
    btn.type = 'button';
    btn.ariaPressed = String(u === unit);
    btn.onclick = () => { unit = u; renderStats(...last); };
    return btn;
  }));
}

function renderOut({ buckets, categories, products, wasted, nutriScore, greenScore, days }, period, actions) {
  const out = sum(buckets, (b) => b.out[unit]);
  const inn = sum(buckets, (b) => b.in[unit]);
  const thrown = sum(buckets, (b) => b.wasted[unit]);
  const tile = (label, total) => el('div', 'tile', el('span', '', label), el('b', '', amount(total, unit)),
    // Une moyenne sur moins d'une semaine ne voudrait rien dire.
    el('span', '', days >= 7 ? `${(unit === 'kcal' ? whole : short).format((total / days) * 7)}${unit && ` ${unit}`} par semaine` : ''));
  $('s-out-tiles').replaceChildren(tile('Consommé', out), tile('Entrées', inn));
  if (thrown) {
    const share = (thrown / (thrown + out)) * 100;
    $('s-out-tiles').append(el('div', 'tile wide', el('span', '', 'Jeté'), el('b', '', amount(thrown, unit)),
      el('span', '', `${percent(share)} des sorties`)));
  }

  $('s-chart-title').textContent = `Consommé par ${formats[period].title}`;
  columns(buckets, period);
  bars($('s-out-categories'), categories.filter((c) => c.out[unit]).sort((a, b) => b.out[unit] - a.out[unit]).map((c) => ({
    name: categoryName(c), value: c.out[unit], label: withUnit(c.out[unit], unit),
  })), 'Rien de consommé sur cette période.');
  for (const [id, order, { out: byScore }] of [['s-out-nutri', NUTRI, nutriScore], ['s-out-green', GREEN, greenScore]]) {
    const values = Object.fromEntries(Object.entries(byScore).map(([score, q]) => [score, q[unit] ?? 0]));
    grades($(id), order, values, (n) => withUnit(n, unit), (n) => amount(n, unit), 'Rien de consommé sur cette période.');
  }
  bars($('s-out-products'), products.filter((p) => p.unit === unit).map((p) => ({
    name: p.name,
    value: p.out,
    label: withUnit(p.out, unit),
    detail: remaining(p),
    onclick: p.stock === null ? null : () => actions.openProduct(p.id),
  })), 'Rien de consommé sur cette période.');

  const worst = wasted.filter((p) => p.unit === unit);
  $('s-wasted').hidden = worst.length === 0;
  bars($('s-wasted-products'), worst.map((p) => ({
    name: p.name, value: p.out, label: withUnit(p.out, unit),
    onclick: p.stock === null ? null : () => actions.openProduct(p.id),
  })), '');
}

function remaining({ stock, daysLeft }) {
  if (stock === null) return 'N’est plus suivi';
  if (stock === 0) return 'Épuisé';
  const left = `Reste ${amount(stock, unit)}`;
  if (daysLeft === null) return left;
  if (daysLeft < 1) return `${left}, moins d’un jour à ce rythme`;
  return `${left}, environ ${daysLeft < 60 ? plural(Math.round(daysLeft), 'jour') : `${Math.round(daysLeft / 30)} mois`} à ce rythme`;
}

/* ---------- Graphiques ---------- */

function bars(list, items, none) {
  const max = Math.max(...items.map((i) => i.value));
  list.replaceChildren(...items.map((item) => {
    const bar = el('span', 'bar');
    bar.style.width = `${(item.value / max) * 100}%`;
    const content = [el('span', 'head', el('span', '', item.name), el('b', '', item.label)), bar];
    if (item.detail) content.push(el('small', '', item.detail));
    if (!item.onclick) return el('li', '', ...content);
    const btn = el('button', '', ...content);
    btn.type = 'button';
    btn.onclick = item.onclick;
    return el('li', '', btn);
  }));
  if (items.length === 0) list.append(el('li', 'note', none));
}

// Répartition par note, de la meilleure à la moins bonne. Les parts ne portent
// que sur ce qui est noté ; le reste (clé '') est indiqué dessous.
function grades(list, order, values, label, long, none) {
  const max = Math.max(...order.map((g) => values[g] ?? 0));
  const total = order.reduce((n, g) => n + (values[g] ?? 0), 0);
  const unrated = values[''] ?? 0;
  list.replaceChildren(...(total ? order : []).map((g) => {
    const value = values[g] ?? 0;
    const badge = el('span', 'badge', grade(g));
    badge.dataset.score = g;
    const bar = el('span', 'bar');
    bar.style.width = `${(value / max) * 100}%`;
    return el('li', value ? '' : 'zero', badge, el('span', 'track', bar), el('b', '', label(value)), el('small', '', percent((value / total) * 100)));
  }));
  if (unrated) list.append(el('li', 'note', total ? `${long(unrated)} sans note, hors pourcentages` : `Aucune note connue (${long(unrated)})`));
  else if (!total) list.append(el('li', 'note', none));
}

// Pas « rond » (1, 2 ou 5 × 10ⁿ) donnant au plus quatre graduations.
function niceStep(max) {
  const raw = max / 4;
  const power = 10 ** Math.floor(Math.log10(raw));
  const step = [1, 2, 5, 10].find((m) => m * power >= raw) * power;
  return unit ? step : Math.max(1, step); // pas de demi-unité sur l'axe
}

function columns(buckets, period) {
  const { every, tick, full, prefix = '' } = formats[period];
  // Dates sans heure : lues et affichées en UTC pour ne pas glisser d'un jour.
  const date = (b, options) => new Date(`${b.start}T00:00:00Z`).toLocaleDateString('fr-FR', { ...options, timeZone: 'UTC' });
  const values = buckets.map((b) => b.out[unit] ?? 0);
  const step = niceStep(Math.max(...values) || 4);
  const top = Math.max(step, Math.ceil(Math.max(...values) / step - 1e-9) * step);
  const caption = (i) => `${withUnit(values[i], unit)} · ${prefix}${date(buckets[i], full)}`;

  const axis = el('div', 'axis');
  const plot = el('div', 'plot');
  const dates = el('div', 'dates');
  for (let v = 0; v <= top + step / 2; v += step) {
    const label = el('span', '', number.format(v));
    label.style.bottom = `${(v / top) * 100}%`;
    axis.append(label, el('i', '', number.format(v)));
    if (v === 0) continue;
    const line = el('div', 'grid');
    line.style.bottom = `${(v / top) * 100}%`;
    plot.append(line);
  }
  const slots = values.map((v) => {
    const bar = el('i');
    bar.style.height = `${(v / top) * 100}%`;
    return el('div', 'slot', bar);
  });
  plot.append(...slots);
  // Repères comptés depuis la fin, pour que la tranche en cours soit datée.
  for (let i = buckets.length - 1; i >= 0; i -= every) {
    const label = el('span', '', date(buckets[i], tick));
    if (i === buckets.length - 1) label.className = 'last'; // calée à droite, sans déborder
    else label.style.left = `${((i + 0.5) / buckets.length) * 100}%`;
    dates.append(label);
  }
  const tip = el('div', 'tip');
  tip.hidden = true;

  // Valeur au survol, au toucher ou aux flèches du clavier.
  let selected = -1;
  const select = (i) => {
    slots[selected]?.classList.remove('on');
    selected = i;
    tip.hidden = i < 0;
    if (i < 0) return;
    slots[i].classList.add('on');
    tip.textContent = caption(i);
    plot.ariaValueNow = String(i);
    plot.ariaValueText = caption(i);
    const center = plot.offsetLeft + slots[i].offsetLeft + slots[i].offsetWidth / 2;
    const room = $('s-chart').clientWidth - tip.offsetWidth;
    tip.style.left = `${Math.max(0, Math.min(room, center - tip.offsetWidth / 2))}px`;
  };
  const point = (e) => {
    const box = plot.getBoundingClientRect();
    const i = Math.floor(((e.clientX - box.left) / box.width) * slots.length);
    select(Math.max(0, Math.min(slots.length - 1, i)));
  };
  plot.onpointermove = point;
  plot.onpointerdown = point;
  plot.onpointerleave = (e) => { if (e.pointerType === 'mouse') select(-1); };
  plot.tabIndex = 0;
  plot.role = 'slider';
  plot.ariaLabel = $('s-chart-title').textContent;
  plot.ariaValueMin = '0';
  plot.ariaValueMax = String(slots.length - 1);
  plot.ariaValueNow = String(slots.length - 1);
  plot.ariaValueText = caption(slots.length - 1);
  plot.onfocus = () => { if (selected < 0 && plot.matches(':focus-visible')) select(slots.length - 1); };
  plot.onblur = () => select(-1);
  plot.onkeydown = (e) => {
    const move = { ArrowLeft: -1, ArrowRight: 1 }[e.key];
    if (!move) return;
    e.preventDefault();
    select(Math.max(0, Math.min(slots.length - 1, (selected < 0 ? slots.length : selected) + move)));
  };
  $('s-chart').replaceChildren(axis, plot, dates, tip);

  const table = $('s-table');
  const row = (tag, ...cells) => el('tr', '', ...cells.map((c, i) => el(i === 0 ? 'th' : tag, '', c)));
  table.replaceChildren(
    el('thead', '', row('th', 'Date', 'Consommé', 'Jeté', 'Entrées')),
    el('tbody', '', ...buckets.map((b, i) => row('td', prefix + date(b, full),
      ...[b.out, b.wasted, b.in].map((q) => withUnit(q[unit] ?? 0, unit)))).reverse()),
  );
}
