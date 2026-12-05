<!--
  Who the print on a printer's bed belongs to, as one line: on the printer's
  card in the listing and under the header of its page. It draws nothing for
  a printer with no print on its bed, or one whose print nobody is named for.
-->
<script lang="ts">
  import type { Job, Person } from './api';
  import { nameOf } from './format';
  import { heldHost } from './host';
  import { onBedOf } from './onbed';

  interface Props {
    /** The printer this line is about. */
    deviceId: string;
  }

  let { deviceId }: Props = $props();

  const host = heldHost();
  const t = host.t;
  // The one answer every line of this session shares. See `onbed.ts`.
  const shared = onBedOf(host);

  /** How the job number of a printer with no print on its bed reads below. */
  const NO_PRINT = 'null';

  let job = $state.raw<Job | undefined>(undefined);
  let people = $state.raw<readonly Person[]>([]);

  // The printer, as a value of its own: the host may hand the props over
  // again with nothing changed, and that alone must not run the effect.
  const printer = $derived(deviceId);

  // The printer's own job number, read live. It changes when a print starts
  // and goes when one ends. A printer's other readings change it not at all,
  // so nothing below runs for each one.
  const onBed = $derived(
    JSON.stringify(host.fleet.device(printer)?.state['/job/id'] ?? null),
  );

  $effect(() => {
    // Reading the two here is what makes this run again when either changes.
    const id = printer;
    const number = onBed;

    // A printer with no print on its bed has no owner to show, and the
    // ledger is asked nothing for it.
    if (number === NO_PRINT) {
      shared.idle(id);
      job = undefined;

      return undefined;
    }

    // This line asks the server nothing itself. It is told the print on its
    // printer out of the list all the lines share, now and each time that
    // list is read again.
    return shared.watch(id, number, (told) => {
      job = told.job;
      people = told.people;
    });
  });
</script>

{#if job && job.subject !== ''}
  <div class="truncate text-sm text-muted-foreground" data-part="print-owner">
    {t('usage-accounting.owner.line', { name: nameOf(job.subject, people) })}
    {#if job.group_name}
      <span>({job.group_name})</span>
    {/if}
  </div>
{/if}
