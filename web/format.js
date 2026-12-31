export const $ = (id) => document.getElementById(id);
export const number = new Intl.NumberFormat('fr-FR', { maximumFractionDigits: 3 });
// Des calories au gramme près n'auraient pas de sens : pas de décimales.
export const withUnit = (n, unit) => number.format(unit === 'kcal' ? Math.round(n) : n) + (unit ? `\u00a0${unit}` : '');
export const plural = (n, word) => `${number.format(n)}\u00a0${word}${Math.abs(n) >= 2 ? 's' : ''}`;
