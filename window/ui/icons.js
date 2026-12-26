// 24 x 24. Servo does not hand the colors of the page to a drawing, so they are written into it
const ICONS = {
  dir: '<path d="M3 6.5A1.500 1.500 0 0 1 4.500 5h4.200l2 2.250h8.800A1.500 1.500 0 0 1 21 8.750v8.750A1.500 1.500 0 0 1 19.500 19h-15A1.500 1.500 0 0 1 3 17.500Z" fill="currentColor" fill-opacity=".22"/>',
  file: '<path d="M6 3.500h7.500L18.500 8.500v12H6Z"/><path d="M13.500 3.500v5h5"/>',
  link: '<path d="M13 6h5v5M18 6l-7.500 7.500"/><path d="M9.500 7H6v11h11v-3.500"/>',
  other: '<circle cx="12" cy="12" r="7.500"/><path d="M12 8.500v4.500M12 15.700v.1"/>',
  disk: '<rect x="4" y="4" width="16" height="16" rx="2.500"/><circle cx="12" cy="11" r="3.750"/><path d="M8 17.250h3"/>',
  open: '<path d="M4 11V7a1.500 1.500 0 0 1 1.500-1.500h3.700l2 2.250h6.300A1.500 1.500 0 0 1 19 9.250V11"/><path d="M3 11h18l-1.500 7.500h-15Z"/>',
  up: '<path d="M12 19V6M6.500 11 12 5.500 17.500 11"/>',
  search: '<circle cx="10.500" cy="10.500" r="5.500"/><path d="m15 15 4.500 4.500"/>',
  close: '<path d="m7 7 10 10M17 7 7 17"/>',
};
const INKS = { soft: ['#5d676c', '#9da8ab'], main: ['#1d6b66', '#4fb3a9'], ink: ['#20262a', '#e9ecea'] };
const icon = (name, size = 20, ink = 'soft') => {
  const color = INKS[ink][document.documentElement.classList.contains('dark') ? 1 : 0];
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="${size}" height="${size}" viewBox="0 0 24 24" fill="none" stroke="${color}" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">${ICONS[name].replaceAll('currentColor', color)}</svg>`;
  const e = Object.assign(document.createElement('img'), { className: 'icon', width: size, height: size, alt: '', src: 'data:image/svg+xml,' + encodeURIComponent(svg) });
  e.draggable = false;
  return e;
};
