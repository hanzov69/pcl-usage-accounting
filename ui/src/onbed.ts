// What the owner line asks the ledger, asked once however many lines ask.
//
// The line is drawn on every printer card and under every printer's header,
// and the host may draw a card again, or hand it its props again, as often as
// a printer reports. A line that asked the ledger each time flooded the server
// with requests, and so did one that asked once per printer on a farm of
// fifty.
//
// So no line asks anything. Every line of one session shares one answer, the
// list of the prints on a bed, kept here outside any component. A line whose
// printer shows no print never causes a request. The list is read when the
// first line needs it, once more a moment after any printer's job number
// changed, and otherwise once a minute for as long as a line is drawn. The
// people are read with it, once a minute at most.
import type { ModuleHost } from '@prusa/connect-ui/slots';

import { type Job, type Ledger, ledgerOn, type Person } from './api';

/** How long an answer is used before the ledger is asked again. */
const FRESH_MS = 60_000;

/**
 * The ledger learns of a print a moment after the printer reports it, so the
 * list is read once more this long after a printer's job number changed.
 */
const SETTLE_MS = 5000;

/** How many printers' job numbers are remembered. A farm has far fewer. */
const MOST_PRINTERS = 1000;

/** What a line is told: the print on its printer's bed and the people to name its owner by. */
export interface Told {
  readonly job: Job | undefined;
  readonly people: readonly Person[];
}

type Listener = (told: Told) => void;
type Timer = ReturnType<typeof setTimeout>;

/** The prints on a bed, for the lines of one session. */
class OnBed {
  /** The lines being drawn, by printer. */
  readonly #lines = new Map<string, Set<Listener>>();
  /** The job number each printing printer last showed. */
  readonly #numbers = new Map<string, string>();
  #jobs: readonly Job[] = [];
  #people: readonly Person[] = [];
  /** When the prints, and the people, were last asked for. */
  #askedAt: number | undefined;
  #peopleAt: number | undefined;
  /** A read is on its way, and another is owed when it is back. */
  #asking = false;
  #owed = false;
  /** When the read after a changed job number is due. */
  #settleAt: number | undefined;
  #settle: Timer | undefined;
  #refresh: Timer | undefined;
  #closed = false;
  readonly #ledger: Ledger;

  constructor(ledger: Ledger) {
    this.#ledger = ledger;
  }

  /**
   * Draws a line for a printer that shows a print. `number` is the printer's
   * own job number. The line is told what is held at once, and again each
   * time the list is read. The answer stops the telling.
   */
  watch(deviceId: string, number: string, listener: Listener): () => void {
    if (this.#closed) return () => undefined;

    let lines = this.#lines.get(deviceId);
    if (!lines) {
      lines = new Set();
      this.#lines.set(deviceId, lines);
    }
    lines.add(listener);

    const now = Date.now();
    if (this.#numbers.get(deviceId) !== number) {
      this.#remember(deviceId, number);
      // One read for all the printers that changed together: each change
      // puts it off again.
      this.#settleAt = now + SETTLE_MS;
      clearTimeout(this.#settle);
      this.#settle = undefined;
    }

    listener(this.#toldOf(deviceId));

    if (this.#askedAt === undefined || now - this.#askedAt >= FRESH_MS) {
      void this.#read();
    } else {
      this.#arm();
    }

    return () => {
      lines.delete(listener);
      if (lines.size === 0) this.#lines.delete(deviceId);
      // With no line drawn, nothing is asked. What is held is kept for the
      // line the host draws again a moment later.
      if (this.#lines.size === 0) this.#disarm();
    };
  }

  /** A printer shows no print: nothing is asked for it, and its job number is let go. */
  idle(deviceId: string): void {
    this.#numbers.delete(deviceId);
  }

  /** Lets everything go: the person it was told to has left. */
  close(): void {
    this.#closed = true;
    this.#disarm();
    this.#lines.clear();
    this.#numbers.clear();
    this.#jobs = [];
    this.#people = [];
  }

  /** Whether the person has left, asked anew after each wait. */
  #left(): boolean {
    return this.#closed;
  }

  #remember(deviceId: string, number: string): void {
    // Set again so the printer counts as the newest, and the oldest go first.
    this.#numbers.delete(deviceId);
    this.#numbers.set(deviceId, number);
    for (const oldest of this.#numbers.keys()) {
      if (this.#numbers.size <= MOST_PRINTERS) break;
      this.#numbers.delete(oldest);
    }
  }

  #toldOf(deviceId: string): Told {
    // Newest first, so a print whose end the ledger missed does not hide the
    // one on the bed now.
    return {
      job: this.#jobs.find((job) => job.device_id === deviceId),
      people: this.#people,
    };
  }

  /** Sets the two timers, for as long as a line is drawn. */
  #arm(): void {
    if (this.#closed || this.#lines.size === 0) return;
    const now = Date.now();

    if (this.#settleAt !== undefined && this.#settle === undefined) {
      this.#settle = setTimeout(
        () => {
          this.#settle = undefined;
          this.#settleAt = undefined;
          void this.#read();
        },
        Math.max(0, this.#settleAt - now),
      );
    }

    if (this.#refresh === undefined) {
      this.#refresh = setTimeout(
        () => {
          this.#refresh = undefined;
          void this.#read();
        },
        Math.max(0, (this.#askedAt ?? now) + FRESH_MS - now),
      );
    }
  }

  #disarm(): void {
    clearTimeout(this.#settle);
    clearTimeout(this.#refresh);
    this.#settle = undefined;
    this.#refresh = undefined;
  }

  /** Reads the prints on a bed, and the people when they are old, and tells every line. */
  async #read(): Promise<void> {
    if (this.#closed) return;
    if (this.#asking) {
      this.#owed = true;

      return;
    }

    const now = Date.now();
    this.#asking = true;
    this.#askedAt = now;
    clearTimeout(this.#refresh);
    this.#refresh = undefined;

    const peopleToo =
      this.#peopleAt === undefined || now - this.#peopleAt >= FRESH_MS;

    try {
      const [page, known] = await Promise.all([
        this.#ledger.openPrints(),
        peopleToo ? this.#ledger.people() : undefined,
      ]);
      // An answer that arrives after the person left is theirs, not the
      // next person's.
      if (this.#left()) return;
      this.#jobs = page.jobs;
      if (known) {
        this.#people = known.people;
        this.#peopleAt = now;
      }
    } catch {
      if (this.#left()) return;
      // A person who may not read the ledger sees no line. The ledger is
      // asked again in a minute, not in a loop.
      this.#jobs = [];
    } finally {
      this.#asking = false;
    }

    for (const [deviceId, lines] of this.#lines) {
      const told = this.#toldOf(deviceId);
      for (const listener of lines) listener(told);
    }

    this.#arm();
    if (this.#owed) {
      this.#owed = false;
      void this.#read();
    }
  }
}

/**
 * One per host. The host is the session of the person who signed in, so what
 * one person was told is never read by the next, and a timer or an answer of
 * a session that ended has nowhere to put anything.
 */
const held = new WeakMap<ModuleHost, OnBed>();

/** The prints on a bed, as the lines of this host's session share them. */
export const onBedOf = (host: ModuleHost): OnBed => {
  let shared = held.get(host);
  if (!shared) {
    shared = new OnBed(ledgerOn(host));
    // A line drawn after the person left is told nothing and asks nothing.
    if (host.signal.aborted) shared.close();
    held.set(host, shared);
  }

  return shared;
};

/** Lets every answer of a host go: the person they were given to has left. */
export const forget = (host: ModuleHost): void => {
  held.get(host)?.close();
};
