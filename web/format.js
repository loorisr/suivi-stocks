export const $ = (id) => document.getElementById(id);
export const number = new Intl.NumberFormat('fr-FR', { maximumFractionDigits: 3 });
// Des calories au gramme près n'auraient pas de sens : pas de décimales.
export const withUnit = (n, unit) => number.format(unit === 'kcal' ? Math.round(n) : n) + (unit ? `\u00a0${unit}` : '');
export const plural = (n, word) => `${number.format(n)}\u00a0${word}${Math.abs(n) >= 2 ? 's' : ''}`;
export const grade = (score) => score.toUpperCase().replace('-PLUS', '+'); // « a-plus » : A+
export const round3 = (n) => Math.round(n * 1000) / 1000;
export const byName = new Intl.Collator('fr', { numeric: true, sensitivity: 'base' });

export function el(tag, cls, ...children) {
  const node = document.createElement(tag);
  if (cls) node.className = cls;
  node.append(...children);
  return node;
}

/* ---------- Dates de péremption (AAAA-MM-JJ) ---------- */

export const SOON = 7; // jours : « à consommer vite »

const day = new Intl.DateTimeFormat('fr-FR', { day: 'numeric', month: 'short', year: 'numeric', timeZone: 'UTC' });
export const formatDay = (date) => day.format(Date.parse(date));

// Jours d'ici cette date au calendrier du téléphone ; négatif si elle est passée.
export function daysUntil(date) {
  const now = new Date();
  return Math.round((Date.parse(date) - Date.UTC(now.getFullYear(), now.getMonth(), now.getDate())) / 864e5);
}

export function relativeDay(days) {
  if (days < 0) return `périmé depuis ${plural(-days, 'jour')}`;
  if (days < 2) return days ? 'demain' : 'aujourd’hui';
  return days < 60 ? `dans ${plural(days, 'jour')}` : `dans ${Math.round(days / 30)} mois`;
}

/* ---------- Réglages propres à ce téléphone ---------- */

// Le stockage peut être interdit par le navigateur : l'application marche sans.
export const saved = {
  get(key, fallback) {
    try { return JSON.parse(localStorage.getItem(key)) ?? fallback; } catch { return fallback; }
  },
  set(key, value) {
    try { localStorage.setItem(key, JSON.stringify(value)); } catch { /* perdu à la fermeture */ }
  },
};
