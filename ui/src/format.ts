// How the page writes money, weight and people.
import { formatNumber } from '@prusa/connect-ui/i18n';

import type { Person, Range } from './api';

/** How many micros one unit of the currency holds. */
export const MICROS_PER_UNIT = 1_000_000;

const MS_PER_DAY = 24 * 60 * 60 * 1000;

/** Micros as an amount of the currency, such as $12.50. */
export const money = (micros: number, currency: string): string => {
  const amount = micros / MICROS_PER_UNIT;
  try {
    return formatNumber(amount, { style: 'currency', currency });
  } catch {
    // The operator wrote a code Intl does not know. Show the number and the
    // code as written.
    return `${formatNumber(amount, { minimumFractionDigits: 2, maximumFractionDigits: 2 })} ${currency}`;
  }
};

/** Grams, as grams below a kilogram and kilograms above. */
export const weight = (grams: number): string =>
  grams >= 1000
    ? formatNumber(grams / 1000, {
        style: 'unit',
        unit: 'kilogram',
        maximumFractionDigits: 2,
      })
    : formatNumber(grams, {
        style: 'unit',
        unit: 'gram',
        maximumFractionDigits: 1,
      });

/** The price a person typed per kilogram, as micros, or undefined when it is not a price. */
export const microsOf = (text: string): number | undefined => {
  const amount = Number(text.trim().replace(',', '.'));
  if (text.trim() === '' || !Number.isFinite(amount) || amount < 0) {
    return undefined;
  }

  return Math.round(amount * MICROS_PER_UNIT);
};

/** The last `days` days, ending now. */
export const lastDays = (days: number): Range => {
  const to = new Date();

  return {
    from: new Date(to.getTime() - days * MS_PER_DAY).toISOString(),
    to: to.toISOString(),
  };
};

/** A person's name, or their id when the module has only seen their subject. */
export const nameOf = (subject: string, people: readonly Person[]): string => {
  const known = people.find((person) => person.subject === subject);
  if (known && known.name !== '') return known.name;

  return subject.replace(/^user:/, '');
};

/**
 * The plain colors a #RRGGBB is named after, for a filament whose color
 * comes as a number and not as a word. Each is a key of the text catalogue.
 */
const PLAIN_COLORS: readonly (readonly [string, number, number, number])[] = [
  ['white', 255, 255, 255],
  ['black', 0, 0, 0],
  ['gray', 128, 128, 128],
  ['silver', 192, 192, 192],
  ['red', 220, 30, 30],
  ['orange', 255, 130, 0],
  ['yellow', 250, 220, 0],
  ['green', 30, 160, 60],
  ['teal', 0, 150, 150],
  ['blue', 30, 90, 220],
  ['navy', 15, 30, 100],
  ['purple', 130, 50, 180],
  ['pink', 250, 140, 180],
  ['brown', 120, 75, 40],
  ['beige', 225, 205, 170],
];

/**
 * The plain color nearest a #RRGGBB, as the key of its name, and undefined
 * for text that is no such color. The name is a guide beside the swatch and
 * the number: two near shades get the same word.
 */
export const plainColorOf = (hex: string): string | undefined => {
  const match = /^#([0-9a-f]{2})([0-9a-f]{2})([0-9a-f]{2})/i.exec(hex);
  if (!match) return undefined;
  const [r, g, b] = [match[1], match[2], match[3]].map((part) =>
    parseInt(part ?? '0', 16),
  ) as [number, number, number];
  let nearest: string | undefined;
  let least = Infinity;
  for (const [name, pr, pg, pb] of PLAIN_COLORS) {
    const distance = (r - pr) ** 2 + (g - pg) ** 2 + (b - pb) ** 2;
    if (distance < least) {
      least = distance;
      nearest = name;
    }
  }

  return nearest;
};
