// How the page writes money, weight and people.
import { formatNumber } from '@prusa/connect-ui/i18n';

import type { Person, Range } from './api';

/** How many micros one unit of the currency holds. */
export const MICROS_PER_UNIT = 1_000_000;

const MS_PER_DAY = 24 * 60 * 60 * 1000;

/** Below this much of the currency unit an amount is written to four places. */
const SMALL = 0.01;

/**
 * Micros as an amount of the currency, such as $12.50. An amount too small
 * to show that way is written to four places, as the export writes every
 * amount, so the electricity of a short print does not read as $0.00.
 * `exact` writes any amount so: a price per kilogram is what was typed.
 */
export const money = (
  micros: number,
  currency: string,
  exact = false,
): string => {
  const amount = micros / MICROS_PER_UNIT;
  const fine = exact || (micros !== 0 && Math.abs(amount) < SMALL);
  try {
    return formatNumber(amount, {
      style: 'currency',
      currency,
      ...(fine ? { maximumFractionDigits: 4 } : {}),
    });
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

/** The places a number of watt-hours is written to: fewer the larger it is. */
const placesOf = (wh: number): number => {
  if (wh >= 10) return 0;
  if (wh >= 0.1) return 2;

  return 3;
};

/**
 * Energy as watt-hours below a kilowatt-hour and as kilowatt-hours from there.
 * The unit is written out, because browsers format neither as a unit.
 */
export const energy = (wh: number): string =>
  wh >= 1000
    ? `${formatNumber(wh / 1000, { maximumFractionDigits: 2 })} kWh`
    : `${formatNumber(wh, { maximumFractionDigits: placesOf(wh) })} Wh`;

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
