// Écran Courses : les produits passés sous leur stock minimum. Tout est calculé
// sur le téléphone, pour rester utilisable sans réseau dans un magasin.
import { $, byName, el, number, plural, round3, saved, withUnit } from './format.js';

// Articles déjà dans le chariot, cochés sur ce téléphone.
let checked = new Set(saved.get('courses', []));
let list = [];

function missing(p) {
  const n = round3(p.minQuantity - p.quantity);
  return p.unit ? n : Math.ceil(n); // on n'achète pas un demi-pot
}

export function renderShopping(products, loaded) {
  list = products.filter((p) => p.minQuantity > 0 && p.quantity < p.minQuantity)
    .sort((a, b) => byName.compare(a.category, b.category) || byName.compare(a.name, b.name) || a.id - b.id);
  if (loaded) { // un article racheté quitte la liste : il reviendra décoché
    checked = new Set(list.map((p) => p.id).filter((id) => checked.has(id)));
    saved.set('courses', [...checked]);
  }
  $('shop-list').replaceChildren(...list.map(row));
  $('shop-empty').hidden = !loaded || list.length > 0;
  const [title, text] = $('shop-empty').children;
  const followed = products.some((p) => p.minQuantity > 0);
  title.textContent = followed ? 'Rien à racheter' : 'Aucun stock minimum';
  text.textContent = followed ? 'Tous les produits suivis sont au-dessus de leur stock minimum.'
    : 'Indiquez un stock minimum dans la fiche d’un produit : il apparaîtra ici dès qu’il passera en dessous.';
  update();
}

function row(p) {
  const box = el('input');
  box.type = 'checkbox';
  box.checked = checked.has(p.id);
  box.onchange = () => {
    if (box.checked) checked.add(p.id);
    else checked.delete(p.id);
    saved.set('courses', [...checked]);
    update();
  };
  const state = `${p.quantity ? `reste ${withUnit(p.quantity, p.unit)}` : 'épuisé'}, minimum ${withUnit(p.minQuantity, p.unit)}`;
  return el('li', 'row buy', el('label', '', box,
    el('span', 'label', el('span', 'name', p.name), el('span', 'meta', [p.category, state].filter(Boolean).join(' · '))),
    el('b', '', p.unit ? withUnit(missing(p), p.unit) : `×\u00a0${number.format(missing(p))}`)));
}

function update() {
  const left = list.length - checked.size;
  $('shop-count').textContent = left;
  $('shop-count').ariaLabel = plural(left, 'article');
  $('shop-count').hidden = left <= 0;
  $('shop-share').hidden = list.length === 0;
  $('shop-share').disabled = left <= 0;
  $('shop-share').textContent = navigator.share ? 'Partager la liste' : 'Copier la liste';
}

// Partage ce qui n'est pas coché. Renvoie le message à afficher, s'il y en a un.
export async function shareList() {
  const lines = list.filter((p) => !checked.has(p.id)).map((p) => `- ${p.name} : ${withUnit(missing(p), p.unit)}`);
  const text = ['Courses', ...lines].join('\n').replace(/[\u00a0\u202f]/g, ' ');
  if (navigator.share) {
    try {
      await navigator.share({ text });
    } catch (err) {
      if (err.name !== 'AbortError') throw new Error('Partage impossible.');
    }
    return '';
  }
  if (navigator.clipboard) await navigator.clipboard.writeText(text);
  else copyWithoutHttps(text);
  return 'Liste copiée';
}

// Sans HTTPS, ni partage ni presse-papiers : il reste cette ancienne méthode.
function copyWithoutHttps(text) {
  const area = el('textarea');
  area.value = text;
  document.body.append(area);
  area.select();
  const ok = document.execCommand('copy');
  area.remove();
  if (!ok) throw new Error('Copie impossible.');
}
