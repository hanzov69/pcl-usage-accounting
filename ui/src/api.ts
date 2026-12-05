// The service layer: this module's own routes, reached through the client the
// host handed over.
//
// `bind` comes from `usage-accounting-client`, which `make client` generates
// from openapi.json. A call carries the person's session, and nothing here
// names a URL, a header or a token.
import type { ModuleHost } from '@prusa/connect-ui/slots';
import { bind, type components } from 'usage-accounting-client';

type Schemas = components['schemas'];

export type Status = Schemas['Status'];
export type SummaryRow = Schemas['SummaryRow'];
export type Job = Schemas['Job'];
export type Line = Schemas['Line'];
export type HeldFilament = Schemas['HeldFilament'];
/** Which filament a line consumed, as a person names it or as a price rule does. */
export type FilamentChoice = Schemas['Filament'];
export type Rule = Schemas['Rule'];
export type Printer = Schemas['Printer'];
export type Person = Schemas['Person'];
export type Dimension = Schemas['Summary']['by'];

/** The key of the farm's overhead in a summary by person. */
export const OVERHEAD = '#overhead';

/** How many prints on a bed one answer holds, which is the most the route answers. */
const OPEN_PRINTS = 500;

/**
 * How many prints one page of the export holds. A print is a few rows of a
 * few hundred bytes, so a page of this many stays far under what the host
 * relays.
 */
const EXPORT_PAGE = 250;

/** The most pages one export reads: a bound on a loop that a server ends. */
const EXPORT_PAGES = 4000;

/** A range of time, as the two RFC 3339 bounds the routes take. */
export interface Range {
  readonly from: string;
  readonly to: string;
}

/** The routes, bound onto the host's client. */
export const ledgerOn = (host: ModuleHost) => {
  const routes = bind(host.client);
  const signal = host.signal;

  return {
    status: () => routes.readStatus({}, signal),
    summary: (by: Dimension, range: Range) =>
      routes.readSummary({ query: { by, ...range } }, signal),
    jobs: (range: Range, offset: number, limit: number) =>
      // Prints still on the bed are listed too, so a person can see whose
      // each one is before it ends.
      routes.listJobs(
        { query: { ...range, open: 'true', offset, limit } },
        signal,
      ),
    /**
     * Every print on a bed that the person may see, newest first. One request
     * answers for the whole farm, and the ledger counts nothing to answer it.
     */
    openPrints: () =>
      routes.listJobs({ query: { open: 'only', limit: OPEN_PRINTS } }, signal),
    adjust: (id: string, body: Schemas['JobChange']) =>
      routes.adjustJob({ path: { id }, body }, signal),
    setMaterial: (id: string, line: number, filament: FilamentChoice) =>
      routes.setLineMaterial({ path: { id, line }, body: filament }, signal),
    /** The filaments the spool extension holds, and none where it is not installed. */
    filaments: () => routes.listFilaments({}, signal),
    refreshGroups: () => routes.refreshGroups({}, signal),
    /**
     * The prints of a range as one CSV file. The server answers a page of
     * prints at a time, since the host relays no answer over one mebibyte.
     * The pages are read one after another and put end to end: the first
     * carries the heading row, and a page with nothing in it is the end.
     */
    exportCsv: async (range: Range): Promise<Blob> => {
      const pages: Blob[] = [];
      for (let page = 0; page < EXPORT_PAGES; page += 1) {
        const response = await routes.exportJobs(
          {
            query: { ...range, offset: page * EXPORT_PAGE, limit: EXPORT_PAGE },
          },
          signal,
        );
        const rows = await response.blob();
        if (rows.size === 0) break;
        pages.push(rows);
      }

      return new Blob(pages, { type: 'text/csv' });
    },
    prices: () => routes.listPrices({}, signal),
    addPrice: (body: Schemas['NewRule']) => routes.addPrice({ body }, signal),
    retirePrice: (id: number) => routes.retirePrice({ path: { id } }, signal),
    /** Writes the note of a price, which changes no price. */
    notePrice: (id: number, note: string) =>
      routes.notePrice({ path: { id }, body: { note } }, signal),
    applyPrices: () => routes.applyPrices({}, signal),
    printers: () => routes.listPrinters({}, signal),
    setOwner: (id: string, subject: string) =>
      routes.setPrinterOwner({ path: { id }, body: { subject } }, signal),
    people: () => routes.listPeople({}, signal),
  };
};

export type Ledger = ReturnType<typeof ledgerOn>;
