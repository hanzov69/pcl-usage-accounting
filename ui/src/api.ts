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
    /** The print on a printer's bed, and undefined when the ledger holds none. */
    current: async (deviceId: string): Promise<Job | undefined> => {
      const page = await routes.listJobs(
        { query: { device_id: deviceId, open: 'true', limit: 1 } },
        signal,
      );
      const newest = page.jobs[0];

      return newest && newest.ended === undefined ? newest : undefined;
    },
    adjust: (id: string, body: Schemas['JobChange']) =>
      routes.adjustJob({ path: { id }, body }, signal),
    setMaterial: (id: string, line: number, filament: FilamentChoice) =>
      routes.setLineMaterial({ path: { id, line }, body: filament }, signal),
    /** The filaments the spool extension holds, and none where it is not installed. */
    filaments: () => routes.listFilaments({}, signal),
    refreshGroups: () => routes.refreshGroups({}, signal),
    exportCsv: async (range: Range): Promise<Blob> =>
      (await routes.exportJobs({ query: range }, signal)).blob(),
    prices: () => routes.listPrices({}, signal),
    addPrice: (body: Schemas['NewRule']) => routes.addPrice({ body }, signal),
    retirePrice: (id: number) => routes.retirePrice({ path: { id } }, signal),
    applyPrices: () => routes.applyPrices({}, signal),
    printers: () => routes.listPrinters({}, signal),
    setOwner: (id: string, subject: string) =>
      routes.setPrinterOwner({ path: { id }, body: { subject } }, signal),
    people: () => routes.listPeople({}, signal),
  };
};

export type Ledger = ReturnType<typeof ledgerOn>;
