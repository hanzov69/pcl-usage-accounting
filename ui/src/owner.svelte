<!--
  Who the print on a printer's bed belongs to, as one line: on the printer's
  card in the listing and under the header of its page. It draws nothing for
  a printer with no print on its bed, or one whose print nobody is named for.
-->
<script lang="ts">
  import { type Job, ledgerOn, type Person } from './api';
  import { nameOf } from './format';
  import { heldHost } from './host';

  interface Props {
    /** The printer this line is about. */
    deviceId: string;
  }

  let { deviceId }: Props = $props();

  const host = heldHost();
  const t = host.t;
  const ledger = ledgerOn(host);

  let job = $state.raw<Job | undefined>(undefined);
  let people = $state.raw<readonly Person[]>([]);

  // The printer's own job number, read live. It changes when a print starts
  // and goes when one ends, which is when the ledger is asked again.
  const onBed = $derived(
    JSON.stringify(host.fleet.device(deviceId)?.state['/job/id'] ?? null),
  );

  $effect(() => {
    // Reading the job number here is what makes this run again when it
    // changes.
    if (onBed === '') return undefined;
    let stale = false;

    // The ledger learns of a print a moment after the printer reports it,
    // so it is asked now and once more shortly after.
    const read = async (): Promise<void> => {
      try {
        const [current, known] = await Promise.all([
          ledger.current(deviceId),
          ledger.people(),
        ]);
        if (stale) return;
        job = current;
        people = known.people;
      } catch {
        // A person who may not read the ledger sees no line.
        if (!stale) job = undefined;
      }
    };

    void read();
    const again = setTimeout(() => void read(), 5000);

    return () => {
      stale = true;
      clearTimeout(again);
    };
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
