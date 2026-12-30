<!--
  The one page of the module: who used how much filament and what it cost,
  the prints behind those numbers, the price book, and each printer's default
  owner. The host decides who may read it and who may change it, so a write a
  person may not make comes back as a refusal and is shown as one.
-->
<script lang="ts">
  import { describeFault, formatDateTime } from '@prusa/connect-ui/i18n';
  import {
    Badge,
    Banner,
    Button,
    Card,
    CardContent,
    EmptyState,
    FaultAlert,
    Input,
    PageHeader,
    Select,
    SelectContent,
    SelectItem,
    SelectTrigger,
    SelectValue,
    Skeleton,
    StatusCard,
    Table,
    TableBody,
    TableCell,
    TableHead,
    TableHeader,
    TableRow,
    ToggleGroup,
    ToggleGroupItem,
  } from '@prusa/connect-ui/primitives';
  import { formatNumber } from '@prusa/connect-ui/i18n';

  import {
    type Dimension,
    type HeldFilament,
    type Job,
    type Line,
    ledgerOn,
    OVERHEAD,
    type Person,
    type Printer,
    type Rule,
    type Status,
    type SummaryRow,
  } from './api';
  import {
    energy,
    lastDays,
    MICROS_PER_UNIT,
    microsOf,
    money,
    nameOf,
    weight,
  } from './format';
  import { heldHost } from './host';

  const host = heldHost();
  const t = host.t;
  const ledger = ledgerOn(host);

  const PERIODS = [7, 30, 90] as const;
  const VIEWS = ['summary', 'prints', 'prices', 'printers'] as const;
  const DIMENSIONS = ['person', 'group', 'printer', 'material'] as const;
  const PAGE = 50;
  /** The most prints the routes answer at once. */
  const MOST = 500;
  /** The select value that stands for nobody. A select takes no empty value. */
  const NOBODY = '-';

  type View = (typeof VIEWS)[number];

  let view = $state<View>('summary');
  let days = $state<number>(30);
  let by = $state<Dimension>('person');

  let status = $state.raw<Status | undefined>(undefined);
  let people = $state.raw<readonly Person[]>([]);
  let rows = $state.raw<readonly SummaryRow[] | undefined>(undefined);
  let jobs = $state.raw<readonly Job[] | undefined>(undefined);
  let total = $state(0);
  let rules = $state.raw<readonly Rule[] | undefined>(undefined);
  let printers = $state.raw<readonly Printer[] | undefined>(undefined);
  let fault = $state.raw<unknown>(undefined);
  /**
   * How many reads and writes are under way. It is no state of the page: an
   * effect that starts a read would otherwise follow the count it changes.
   */
  let under = 0;
  let busy = $state(false);
  /** The turn of the newest read of the view: an older one that answers late is dropped. */
  let turn = 0;
  /**
   * The summary by person, which the figures above the table are added up
   * from whatever the table is grouped by: a print is in it exactly once.
   */
  let whole = $state.raw<readonly SummaryRow[] | undefined>(undefined);
  /** What the rows shown are grouped by, which lags the choice while a read is under way. */
  let rowsBy = $state<Dimension>('person');

  /** A price being written: for a filament picked from the spool extension, or by name. */
  const NO_PRICE = {
    filament: '',
    source: '',
    type: '',
    brand: '',
    name: '',
    color: '',
    note: '',
    perKg: '',
  };
  let price = $state({ ...NO_PRICE });
  /**
   * The filaments the extensions that keep spools hold, each with the
   * extension it is kept in. Empty where none is installed.
   */
  let held = $state.raw<readonly HeldFilament[]>([]);
  /** The extensions that answered, such as spool-sync and materials. */
  let heldIn = $state.raw<readonly string[]>([]);

  const currency = $derived(status?.currency ?? 'USD');
  /** Whether the person sees everybody's prints and may change them. */
  const admin = $derived(status?.sees_all ?? false);
  /** May change what a print already cost: a person who may configure the extensions. */
  const administrator = $derived(status?.administrator ?? false);
  /** The views a person who sees only their own prints is offered. */
  const views = $derived(
    admin
      ? VIEWS
      : VIEWS.filter((item) => item === 'summary' || item === 'prints'),
  );
  const totals = $derived(
    (whole ?? rows ?? []).reduce(
      (sum, row) => ({
        // What the filament cost and the electricity that counts.
        cost: sum.cost + row.total_cost_micros,
        grams: sum.grams + row.grams,
        prints: sum.prints + row.prints,
        failed: sum.failed + row.failed,
        metered: sum.metered + row.metered_prints,
        energyWh: sum.energyWh + row.energy_wh,
        energyCost: sum.energyCost + row.energy_cost_micros,
      }),
      {
        cost: 0,
        grams: 0,
        prints: 0,
        failed: 0,
        metered: 0,
        energyWh: 0,
        energyCost: 0,
      },
    ),
  );
  /**
   * Whether any print of the summary had its electricity measured. A server
   * without an extension that meters the plugs shows nothing of electricity.
   */
  const metered = $derived(totals.metered > 0);
  /**
   * The currency some listed print's electricity is priced in when that is
   * not ours and its cost is counted all the same, else empty.
   */
  const otherCurrency = $derived(
    (jobs ?? []).find(
      (job) =>
        job.energy?.cost_micros !== undefined &&
        job.energy.counted &&
        (job.energy.currency ?? '') !== '' &&
        (job.energy.currency ?? '').toUpperCase() !== currency.toUpperCase(),
    )?.energy?.currency ?? '',
  );

  /** Runs one read or write. A refusal is kept and shown above the view. */
  const run = async (work: () => Promise<void>): Promise<void> => {
    under += 1;
    busy = true;
    fault = undefined;
    try {
      await work();
    } catch (thrown) {
      if (!host.signal.aborted) fault = thrown;
    } finally {
      under -= 1;
      busy = under > 0;
    }
  };

  const readStatus = async (): Promise<void> => {
    status = await ledger.status();
  };

  /**
   * Reads what the view shows. `keep` reads as many prints as are listed
   * already, so a change to one far down the list leaves it in place.
   */
  const readView = async (keep = false): Promise<void> => {
    const range = lastDays(days);
    const mine = ++turn;
    if (view === 'summary') {
      const grouped = by;
      const [shown, people] = await Promise.all([
        ledger.summary(grouped, range),
        grouped === 'person' ? undefined : ledger.summary('person', range),
      ]);
      if (mine !== turn) return;
      rows = shown.rows;
      whole = (people ?? shown).rows;
      rowsBy = grouped;
    } else if (view === 'prints') {
      // The price book too: its products are what a print's filament can
      // be named as.
      const listed = keep ? (jobs?.length ?? 0) : 0;
      const [page, book] = await Promise.all([
        ledger.jobs(range, 0, Math.min(Math.max(PAGE, listed), MOST)),
        ledger.prices(),
      ]);
      if (mine !== turn) return;
      jobs = page.jobs;
      total = page.total;
      rules = book.rules;
    } else if (view === 'prices') {
      const [book, kept] = await Promise.all([
        ledger.prices(),
        ledger.filaments(),
      ]);
      if (mine !== turn) return;
      rules = book.rules;
      held = kept.filaments;
      heldIn = kept.sources;
    } else {
      const read = (await ledger.printers()).printers;
      if (mine !== turn) return;
      printers = read;
    }
  };

  // The status and the people once, when the page opens.
  $effect(() => {
    void run(async () => {
      await readStatus();
      people = (await ledger.people()).people;
    });
  });

  // The view again whenever what it shows changes: readView reads the view,
  // the period and the grouping before its first await, so the effect follows
  // all three.
  $effect(() => {
    void run(() => readView());
  });

  /** One write, then the view and the status again. */
  const write = (work: () => Promise<unknown>): Promise<void> =>
    run(async () => {
      await work();
      await Promise.all([readView(true), readStatus()]);
    });

  const more = (): Promise<void> =>
    run(async () => {
      const page = await ledger.jobs(lastDays(days), jobs?.length ?? 0, PAGE);
      // A print that started or ended since the last page moved the rest
      // along by one, so a print already listed may come again.
      const listed = new Set((jobs ?? []).map((job) => job.job_id));
      jobs = [
        ...(jobs ?? []),
        ...page.jobs.filter((job) => !listed.has(job.job_id)),
      ];
      total = page.total;
    });

  const download = (): Promise<void> =>
    run(async () => {
      const url = URL.createObjectURL(await ledger.exportCsv(lastDays(days)));
      const link = document.createElement('a');
      link.href = url;
      link.download = 'filament-usage.csv';
      link.click();
      URL.revokeObjectURL(url);
    });

  const addPrice = async (event: SubmitEvent): Promise<void> => {
    event.preventDefault();
    const micros = microsOf(price.perKg);
    if (micros === undefined) return;
    await write(() =>
      ledger.addPrice({
        // A filament picked from the spool extension is priced by its id,
        // and its names are kept only to show what it was called.
        material_uuid: price.filament,
        filament_source: price.filament === '' ? '' : price.source,
        type: price.type,
        brand: price.brand,
        name: price.name,
        color: price.color,
        note: price.note,
        micros_per_kg: micros,
      }),
    );
    if (fault === undefined) price = { ...NO_PRICE };
  };

  const who = (key: string): string => {
    if (key === '') return t('usage-accounting.who.nobody');
    if (key === OVERHEAD) return t('usage-accounting.who.overhead');

    return nameOf(key, people);
  };

  const groupLabel = (row: SummaryRow): string => {
    if (rowsBy === 'person') return who(row.key);
    if (rowsBy === 'group') {
      if (row.key === '') return t('usage-accounting.who.noGroup');
      if (row.key === OVERHEAD) return t('usage-accounting.who.overhead');

      return row.key;
    }
    if (rowsBy === 'printer') return row.label ?? row.key;

    return row.key || t('usage-accounting.material.unknown');
  };

  /**
   * A color for a person to read: a name as it was written. A color that
   * came as a number is drawn as a swatch and not written out: the number
   * tells a person nothing, and a name guessed from it would be wrong. The
   * maker's own name for a color, where there is one, is in the product
   * name.
   */
  const colorName = (color: string | undefined): string =>
    color === undefined || swatchOf(color) !== '' ? '' : color;

  /**
   * The color number of a color that is one, to draw as a swatch, and empty
   * for a name or for none. The value goes into a style, so only # and six
   * or eight hexadecimal digits pass: text that merely begins with # could
   * carry a style of its own.
   */
  const swatchOf = (color: string | undefined): string =>
    color !== undefined && /^#[0-9a-f]{6}([0-9a-f]{2})?$/i.test(color)
      ? color
      : '';

  /** A filament as one name: its maker, product line, color and material. */
  const filamentLabel = (f: {
    brand?: string | undefined;
    name?: string | undefined;
    color?: string | undefined;
    type?: string | undefined;
    note?: string | undefined;
  }): string =>
    [f.brand, f.name, colorName(f.color), f.note, f.type]
      .filter((part) => part)
      .join(' · ');

  const ruleLabel = (rule: Rule): string =>
    filamentLabel(rule) || t('usage-accounting.prices.default');

  /** The select value of a line as the printer reported it, with no filament named. */
  const REPORTED = '-';
  /** The select value for writing a price by name and not for a held filament. */
  const BY_NAME = '-';

  /** The rules that name a filament and not only a type, each a filament a line can be said to be. */
  const named = (rule: Rule): boolean =>
    (rule.material_uuid ?? '') !== '' ||
    (rule.brand ?? '') !== '' ||
    (rule.name ?? '') !== '' ||
    (rule.color ?? '') !== '';

  /**
   * The filaments a line can be said to be: the rules of the price book that
   * name one, for the line's material type or for any.
   */
  const productsFor = (
    line: Line,
  ): { value: string; label: string; color: string }[] => {
    const type = line.material.toUpperCase();

    return [
      {
        value: REPORTED,
        label: t('usage-accounting.prints.asReported'),
        color: '',
      },
      ...(rules ?? [])
        .filter(
          (rule) =>
            named(rule) &&
            (rule.type === undefined ||
              rule.type === '' ||
              type.startsWith(rule.type.toUpperCase())),
        )
        .map((rule) => ({
          value: String(rule.id),
          label: ruleLabel(rule),
          color: rule.color ?? '',
        })),
    ];
  };

  /** The rule a line already reads as, by its filament's id or by its names. */
  const productOf = (line: Line): string => {
    const same = (a: string | undefined, b: string | undefined): boolean =>
      (a ?? '').toLowerCase() === (b ?? '').toLowerCase();
    // The same id kept in two extensions is two filaments, so where both
    // the rule and the line say where theirs is kept, that has to agree.
    const kept = (rule: Rule): boolean =>
      (rule.filament_source ?? '') === '' ||
      (line.filament_source ?? '') === '' ||
      same(rule.filament_source, line.filament_source);
    const found = (rules ?? []).find((rule) =>
      (rule.material_uuid ?? '') !== ''
        ? same(rule.material_uuid, line.material_uuid) && kept(rule)
        : named(rule) &&
          same(rule.brand, line.brand) &&
          same(rule.name, line.name) &&
          same(rule.color, line.color),
    );

    return found ? String(found.id) : REPORTED;
  };

  const nameFilament = (job: Job, line: Line, value: string): Promise<void> => {
    const rule = (rules ?? []).find((each) => String(each.id) === value);

    return write(() =>
      ledger.setMaterial(job.job_id, line.id, {
        material_uuid: rule?.material_uuid ?? '',
        filament_source: rule?.filament_source ?? '',
        brand: rule?.brand ?? '',
        name: rule?.name ?? '',
        color: rule?.color ?? '',
      }),
    );
  };

  /** A held filament's value in the picker: its id is only its own within one extension. */
  const heldKey = (source: string, uuid: string): string =>
    `${source}\n${uuid}`.toLowerCase();

  /** Fills the price being written from a filament of a spool extension, or clears it for writing by name. */
  const pickFilament = (key: string): void => {
    const filament = held.find(
      (each) => heldKey(each.source, each.uuid) === key,
    );
    price = filament
      ? {
          filament: filament.uuid,
          source: filament.source,
          type: filament.type,
          brand: filament.brand,
          name: filament.name,
          color: filament.color,
          note: price.note,
          perKg: price.perKg,
        }
      : { ...NO_PRICE, note: price.note, perKg: price.perKg };
  };

  /**
   * The held filaments that have no price yet. One that has a price is
   * changed in the list below and not written a second time, which also
   * keeps this list to what is still to do.
   */
  const unpriced = $derived(
    held.filter(
      (filament) =>
        !(rules ?? []).some(
          (rule) =>
            (rule.material_uuid ?? '').toLowerCase() ===
              filament.uuid.toLowerCase() &&
            // A rule written before the source was kept prices the id
            // wherever it is kept.
            ((rule.filament_source ?? '') === '' ||
              (rule.filament_source ?? '').toLowerCase() ===
                filament.source.toLowerCase()),
        ),
    ),
  );

  /** The price being changed in the list, and what is typed for it. */
  let editing = $state<{ id: number; perKg: string; note: string } | undefined>(
    undefined,
  );

  /**
   * Gives a rule a new price. The rule itself is never rewritten: a new one
   * for the same filament takes its place and the old one is retired, so a
   * print priced by the old one still names it.
   */
  const savePrice = async (rule: Rule): Promise<void> => {
    const micros = microsOf(editing?.perKg ?? '');
    if (micros === undefined) return;
    const note = (editing?.note ?? '').trim();

    // Only the note changed: the rule stays, and its price with it.
    if (micros === rule.micros_per_kg) {
      if (note !== (rule.note ?? '')) {
        await write(() => ledger.notePrice(rule.id, note));
      }
      if (fault === undefined) editing = undefined;

      return;
    }

    await write(async () => {
      const made = await ledger.addPrice({
        note,
        material_uuid: rule.material_uuid ?? '',
        filament_source: rule.filament_source ?? '',
        type: rule.type ?? '',
        brand: rule.brand ?? '',
        name: rule.name ?? '',
        color: rule.color ?? '',
        micros_per_kg: micros,
      });
      // A new price takes the note of the one it replaces unless it is
      // given one, so a note that was cleared is cleared on its own.
      if (note === '' && (rule.note ?? '') !== '') {
        await ledger.notePrice(made.id, '');
      }
    });
    if (fault === undefined) editing = undefined;
  };

  /** The extensions that keep spools, by how a rule and a line name them. */
  const HELD: Readonly<Record<string, string>> = {
    'spool-sync': 'usage-accounting.held.spool-sync',
    materials: 'usage-accounting.held.materials',
    'filament-hub': 'usage-accounting.held.filament-hub',
  };

  /** The name of the extension a filament is kept in, as a person reads it. */
  const heldName = (source: string): string => {
    const key = HELD[source];

    return key === undefined ? source : t(key);
  };

  /** Extensions that list spools and no filaments: a price linked there is for one spool. */
  const BY_SPOOL: readonly string[] = ['filament-hub'];

  /** Where a price's filament is kept, and which spool where the price is for one. */
  const keptIn = (rule: Rule): string => {
    const source = rule.filament_source ?? '';
    const name = heldName(source);

    return BY_SPOOL.includes(source)
      ? `${name} · ${t('usage-accounting.held.spool', { id: rule.material_uuid ?? '' })}`
      : name;
  };

  /**
   * A held filament as the picker reads: its names, the spool where the
   * extension lists spools, and where it is kept once more than one
   * extension answers, since the same filament may be kept in each.
   */
  const heldLabel = (filament: HeldFilament): string => {
    const spool =
      (filament.spool_id ?? '') === ''
        ? ''
        : t('usage-accounting.held.spool', { id: filament.spool_id ?? '' });
    const label = [filamentLabel(filament), spool]
      .filter((part) => part)
      .join(' · ');

    return heldIn.length > 1
      ? `${label} (${heldName(filament.source)})`
      : label;
  };

  const heldItems = $derived([
    { value: BY_NAME, label: t('usage-accounting.prices.byName'), color: '' },
    ...unpriced.map((filament) => ({
      value: heldKey(filament.source, filament.uuid),
      label: heldLabel(filament),
      color: filament.color,
    })),
  ]);

  const sourceOf = (job: Job): string =>
    t(`usage-accounting.source.${job.lines[0]?.source ?? 'none'}`);

  const personItems = $derived([
    { value: NOBODY, label: t('usage-accounting.who.nobody') },
    ...people.map((person) => ({
      value: person.subject,
      label: nameOf(person.subject, people),
    })),
  ]);

  const typed = (event: Event): string =>
    (event.currentTarget as HTMLInputElement).value;
</script>

{#snippet personSelect(
  value: string,
  label: string,
  pick: (subject: string) => void,
)}
  <Select
    value={value === '' ? NOBODY : value}
    onValueChange={(next: string) => pick(next === NOBODY ? '' : next)}
    items={personItems}
    disabled={busy}
  >
    <SelectTrigger size="sm" aria-label={label} class="w-fit">
      <SelectValue />
    </SelectTrigger>
    <SelectContent aria-label={label}>
      {#each personItems as item (item.value)}
        <SelectItem value={item.value}>{item.label}</SelectItem>
      {/each}
    </SelectContent>
  </Select>
{/snippet}

<div class="flex flex-col gap-6">
  <PageHeader title={t('usage-accounting.page.title')}>
    {#snippet actions()}
      <div class="flex flex-wrap items-center justify-end gap-2">
        <ToggleGroup
          type="single"
          aria-label={t('usage-accounting.range.label')}
          value={String(days)}
          onValueChange={(value: string) => value && (days = Number(value))}
        >
          {#each PERIODS as period (period)}
            <ToggleGroupItem value={String(period)}
              >{t('usage-accounting.range.days', {
                days: period,
              })}</ToggleGroupItem
            >
          {/each}
        </ToggleGroup>
        <Button
          variant="secondary"
          size="sm"
          disabled={busy}
          onclick={() => void download()}>{t('usage-accounting.export')}</Button
        >
      </div>
    {/snippet}
  </PageHeader>

  <ToggleGroup
    type="single"
    aria-label={t('usage-accounting.view.label')}
    value={view}
    onValueChange={(value: string) => value && (view = value as View)}
  >
    {#each views as item (item)}
      <ToggleGroupItem value={item}
        >{t(`usage-accounting.view.${item}`)}</ToggleGroupItem
      >
    {/each}
  </ToggleGroup>

  {#if status}
    {#if status.price_rules === 0 && admin}
      <Banner tone="warning">{t('usage-accounting.setup.noPrices')}</Banner>
    {:else if status.unpriced_grams > 0}
      <Banner tone="warning">
        {t('usage-accounting.setup.unpriced', {
          weight: weight(status.unpriced_grams),
        })}
        {#if admin}
          <Button
            variant="link"
            disabled={busy}
            onclick={() => void write(() => ledger.applyPrices())}
            >{t('usage-accounting.setup.apply')}</Button
          >
        {/if}
      </Banner>
    {/if}
    {#if status.unpriced_types.length > 0}
      <Banner tone="warning">
        {t('usage-accounting.setup.missingTypes', {
          types: status.unpriced_types
            .map((type) => type || t('usage-accounting.material.unknown'))
            .join(', '),
        })}
        <Button variant="link" onclick={() => (view = 'prices')}
          >{t('usage-accounting.setup.addTypePrice')}</Button
        >
      </Banner>
    {/if}
    {#if status.pending_review > 0}
      <Banner
        >{t('usage-accounting.setup.review', {
          n: status.pending_review,
        })}</Banner
      >
    {/if}
    {#if status.unassigned_prints > 0}
      <Banner
        >{t('usage-accounting.setup.unassigned', {
          n: status.unassigned_prints,
        })}</Banner
      >
    {/if}
  {/if}

  {#if status && !admin}
    <p class="text-sm text-muted-foreground">
      {t('usage-accounting.own.note')}
    </p>
  {/if}

  {#if fault !== undefined}
    <FaultAlert fault={describeFault(fault)} />
  {/if}

  {#if view === 'summary'}
    {#if rows === undefined}
      <Skeleton class="h-24" />
      <Skeleton class="h-48" />
    {:else if rows.length === 0}
      <EmptyState
        heading={t('usage-accounting.empty.summary')}
        headingLevel="h2"
      />
    {:else}
      <div
        class={metered
          ? 'grid grid-cols-2 gap-3 md:grid-cols-5'
          : 'grid grid-cols-2 gap-3 md:grid-cols-4'}
      >
        <StatusCard
          title={t('usage-accounting.total.cost')}
          value={money(totals.cost, currency)}
        />
        <StatusCard
          title={t('usage-accounting.total.weight')}
          value={weight(totals.grams)}
        />
        <StatusCard
          title={t('usage-accounting.total.prints')}
          value={formatNumber(totals.prints)}
        />
        <StatusCard
          title={t('usage-accounting.total.failed')}
          value={formatNumber(totals.failed)}
        />
        {#if metered}
          <StatusCard
            title={t('usage-accounting.total.energy')}
            value={totals.energyCost > 0
              ? t('usage-accounting.energy.withCost', {
                  energy: energy(totals.energyWh),
                  cost: money(totals.energyCost, currency),
                })
              : energy(totals.energyWh)}
          />
        {/if}
      </div>

      <Card>
        <CardContent class="flex flex-col gap-3">
          <ToggleGroup
            type="single"
            aria-label={t('usage-accounting.by.label')}
            value={by}
            onValueChange={(value: string) =>
              value && (by = value as Dimension)}
          >
            {#each DIMENSIONS as item (item)}
              <ToggleGroupItem value={item}
                >{t(`usage-accounting.by.${item}`)}</ToggleGroupItem
              >
            {/each}
          </ToggleGroup>
          {#if by === 'material'}
            <!-- Electricity belongs to a print and not to one of its
                 filaments, so this view and its Cost leave it out. -->
            <p class="text-sm text-muted-foreground">
              {t('usage-accounting.material.note')}
            </p>
          {/if}
          {#if by === 'group' && admin}
            <div
              class="flex flex-wrap items-center gap-2 text-sm text-muted-foreground"
            >
              {t('usage-accounting.groups.note')}
              <Button
                variant="secondary"
                size="sm"
                disabled={busy}
                onclick={() => void write(() => ledger.refreshGroups())}
                >{t('usage-accounting.groups.refresh')}</Button
              >
            </div>
          {/if}
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t(`usage-accounting.by.${by}`)}</TableHead>
                <TableHead class="text-end"
                  >{t('usage-accounting.col.prints')}</TableHead
                >
                <TableHead class="text-end"
                  >{t('usage-accounting.col.failed')}</TableHead
                >
                <TableHead class="text-end"
                  >{t('usage-accounting.col.weight')}</TableHead
                >
                <TableHead class="text-end"
                  >{t('usage-accounting.col.unpriced')}</TableHead
                >
                {#if metered && by !== 'material'}
                  <TableHead class="text-end"
                    >{t('usage-accounting.col.energy')}</TableHead
                  >
                {/if}
                <TableHead class="text-end"
                  >{t('usage-accounting.col.cost')}</TableHead
                >
              </TableRow>
            </TableHeader>
            <TableBody>
              {#each rows as row (row.key)}
                <TableRow>
                  <TableCell>{groupLabel(row)}</TableCell>
                  <TableCell class="text-end"
                    >{formatNumber(row.prints)}</TableCell
                  >
                  <TableCell class="text-end"
                    >{formatNumber(row.failed)}</TableCell
                  >
                  <TableCell class="text-end">{weight(row.grams)}</TableCell>
                  <TableCell class="text-end"
                    >{row.unpriced_grams > 0
                      ? weight(row.unpriced_grams)
                      : ''}</TableCell
                  >
                  {#if metered && by !== 'material'}
                    <TableCell class="text-end"
                      >{row.metered_prints > 0
                        ? energy(row.energy_wh)
                        : ''}</TableCell
                    >
                  {/if}
                  <TableCell class="text-end"
                    >{money(row.total_cost_micros, currency)}</TableCell
                  >
                </TableRow>
              {/each}
            </TableBody>
          </Table>
        </CardContent>
      </Card>
    {/if}
  {:else if view === 'prints'}
    {#if jobs === undefined}
      <Skeleton class="h-48" />
    {:else if jobs.length === 0}
      <EmptyState
        heading={t('usage-accounting.empty.prints')}
        headingLevel="h2"
      />
    {:else}
      <Card>
        <CardContent class="flex flex-col gap-3">
          {#if otherCurrency !== '' && admin}
            <p class="text-sm text-muted-foreground">
              {t('usage-accounting.energy.otherCurrency', {
                currency: otherCurrency,
                ours: currency,
              })}
            </p>
          {/if}
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t('usage-accounting.col.ended')}</TableHead>
                <TableHead>{t('usage-accounting.col.file')}</TableHead>
                <TableHead>{t('usage-accounting.col.printer')}</TableHead>
                <TableHead>{t('usage-accounting.col.outcome')}</TableHead>
                <TableHead>{t('usage-accounting.col.person')}</TableHead>
                <TableHead>{t('usage-accounting.col.filament')}</TableHead>
                <TableHead class="text-end"
                  >{t('usage-accounting.col.weight')}</TableHead
                >
                <TableHead class="text-end"
                  >{t('usage-accounting.col.cost')}</TableHead
                >
                <TableHead></TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {#each jobs as job (job.job_id)}
                <TableRow>
                  <TableCell
                    >{job.ended
                      ? formatDateTime(new Date(job.ended))
                      : t('usage-accounting.prints.running')}</TableCell
                  >
                  <TableCell class="max-w-56 truncate"
                    >{job.display_name || job.job_id}</TableCell
                  >
                  <TableCell>{job.device_name || job.device_id}</TableCell>
                  <TableCell>
                    {t(
                      `usage-accounting.outcome.${job.outcome || (job.ended ? 'unknown' : 'printing')}`,
                    )}
                    {#if job.review === 'pending'}
                      <Badge variant="secondary" class="ms-2"
                        >{t('usage-accounting.badge.review')}</Badge
                      >
                    {/if}
                    {#if job.charge_to === 'overhead'}
                      <Badge variant="secondary" class="ms-2"
                        >{t('usage-accounting.badge.overhead')}</Badge
                      >
                    {/if}
                  </TableCell>
                  <TableCell>
                    {#if job.ended && admin}
                      {@render personSelect(
                        job.subject,
                        t('usage-accounting.prints.assignOf', {
                          file: job.display_name || job.job_id,
                        }),
                        (subject) =>
                          void write(() =>
                            ledger.adjust(job.job_id, { subject }),
                          ),
                      )}
                    {:else}
                      <!-- A print on the bed can be reassigned once it ends. -->
                      {who(job.subject)}
                    {/if}
                    {#if job.group_name}
                      <div class="text-xs text-muted-foreground">
                        {job.group_name}
                      </div>
                    {/if}
                    {#if job.named_by === 'print-queue'}
                      <div class="text-xs text-muted-foreground">
                        {t('usage-accounting.prints.queued')}
                      </div>
                    {/if}
                  </TableCell>
                  <TableCell>
                    {#each job.lines as line (line.id)}
                      {@const products = productsFor(line)}
                      <!-- A line the spool extension counted already says
                           which filament it was. Only a line this module
                           measured can be said to be another. -->
                      {@const choosable =
                        job.ended &&
                        admin &&
                        (administrator || !line.priced) &&
                        (line.spool_source ?? '') === '' &&
                        products.length > 1}
                      <div class="flex items-center gap-2">
                        {#if swatchOf(line.color) !== ''}
                          <span
                            class="size-3 shrink-0 rounded-full border border-black/10"
                            style={`background:${swatchOf(line.color)}`}
                            aria-hidden="true"
                          ></span>
                        {/if}
                        <!-- A line named as a filament of the price book
                             reads its name in the list beside it, so the
                             name is not written twice. -->
                        {#if !choosable || productOf(line) === REPORTED}
                          <span
                            >{filamentLabel({
                              brand: line.brand,
                              name: line.name,
                              color: line.color,
                              type: line.material,
                              note: line.note,
                            }) || t('usage-accounting.material.unknown')}</span
                          >
                        {/if}
                        {#if choosable}
                          <Select
                            value={productOf(line)}
                            onValueChange={(next: string) =>
                              void nameFilament(job, line, next)}
                            items={products}
                            disabled={busy}
                          >
                            <SelectTrigger
                              size="sm"
                              aria-label={t(
                                'usage-accounting.prints.filamentOf',
                                {
                                  file: job.display_name || job.job_id,
                                },
                              )}
                              class="w-fit max-w-80"
                            >
                              <SelectValue />
                            </SelectTrigger>
                            <SelectContent
                              aria-label={t(
                                'usage-accounting.prints.filamentOf',
                                {
                                  file: job.display_name || job.job_id,
                                },
                              )}
                            >
                              {#each products as item (item.value)}
                                <SelectItem value={item.value}>
                                  <span class="flex items-center gap-2">
                                    {#if swatchOf(item.color) !== ''}
                                      <span
                                        class="size-3 shrink-0 rounded-full border border-black/10"
                                        style={`background:${swatchOf(item.color)}`}
                                        aria-hidden="true"
                                      ></span>
                                    {/if}
                                    {item.label}
                                  </span>
                                </SelectItem>
                              {/each}
                            </SelectContent>
                          </Select>
                        {/if}
                      </div>
                    {/each}
                  </TableCell>
                  <TableCell class="text-end">
                    {#if job.ended}
                      {weight(job.grams)}
                      <div class="text-xs text-muted-foreground">
                        {sourceOf(job)}
                      </div>
                    {/if}
                  </TableCell>
                  <TableCell class="text-end">
                    {#if job.ended}
                      {money(job.total_cost_micros, currency)}
                      {#if job.unpriced}
                        <Badge variant="secondary" class="ms-2"
                          >{t('usage-accounting.badge.unpriced')}</Badge
                        >
                      {/if}
                      {#if job.energy}
                        <div class="text-xs text-muted-foreground">
                          {job.energy.counted
                            ? t('usage-accounting.energy.included', {
                                cost: money(
                                  job.energy.cost_micros ?? 0,
                                  currency,
                                ),
                                energy: energy(job.energy.wh),
                              })
                            : t('usage-accounting.energy.notCounted', {
                                energy: energy(job.energy.wh),
                              })}
                        </div>
                      {/if}
                    {/if}
                  </TableCell>
                  <TableCell class="text-end">
                    {#if job.ended && admin}
                      <div class="flex flex-col items-end">
                        {#if job.review === 'pending'}
                          <Button
                            variant="ghost"
                            size="sm"
                            disabled={busy}
                            onclick={() =>
                              void write(() =>
                                ledger.adjust(job.job_id, { resolve: true }),
                              )}>{t('usage-accounting.prints.resolve')}</Button
                          >
                        {/if}
                        <Button
                          variant="ghost"
                          size="sm"
                          disabled={busy}
                          onclick={() =>
                            void write(() =>
                              ledger.adjust(job.job_id, {
                                charge_to:
                                  job.charge_to === 'overhead'
                                    ? 'user'
                                    : 'overhead',
                              }),
                            )}
                          >{t(
                            job.charge_to === 'overhead'
                              ? 'usage-accounting.prints.toPerson'
                              : 'usage-accounting.prints.toOverhead',
                          )}</Button
                        >
                      </div>
                    {/if}
                  </TableCell>
                </TableRow>
              {/each}
            </TableBody>
          </Table>
          <div class="flex items-center gap-3 text-sm text-muted-foreground">
            {t('usage-accounting.prints.shown', {
              shown: jobs.length,
              total,
            })}
            {#if jobs.length < total}
              <Button
                variant="secondary"
                size="sm"
                disabled={busy}
                onclick={() => void more()}
                >{t('usage-accounting.prints.more')}</Button
              >
            {/if}
          </div>
        </CardContent>
      </Card>
    {/if}
  {:else if view === 'prices'}
    <Card>
      <CardContent class="flex flex-col gap-4">
        <p class="text-sm text-muted-foreground">
          {t('usage-accounting.prices.note')}
        </p>
        <form
          class="flex flex-wrap items-center gap-2"
          onsubmit={(event) => void addPrice(event)}
        >
          {#if unpriced.length > 0}
            <Select
              value={price.filament === ''
                ? BY_NAME
                : heldKey(price.source, price.filament)}
              onValueChange={(next: string) =>
                pickFilament(next === BY_NAME ? '' : next)}
              items={heldItems}
              disabled={busy}
            >
              <SelectTrigger
                aria-label={t('usage-accounting.prices.pick')}
                class="w-fit"
              >
                <SelectValue />
              </SelectTrigger>
              <SelectContent aria-label={t('usage-accounting.prices.pick')}>
                {#each heldItems as item (item.value)}
                  <SelectItem value={item.value}>
                    <span class="flex items-center gap-2">
                      {#if swatchOf(item.color) !== ''}
                        <span
                          class="size-3 shrink-0 rounded-full border border-black/10"
                          style={`background:${swatchOf(item.color)}`}
                          aria-hidden="true"
                        ></span>
                      {/if}
                      {item.label}
                    </span>
                  </SelectItem>
                {/each}
              </SelectContent>
            </Select>
          {/if}
          <Input
            name="type"
            autocomplete="off"
            disabled={price.filament !== ''}
            class="w-56"
            aria-label={t('usage-accounting.prices.type')}
            placeholder={t('usage-accounting.prices.type')}
            value={price.type}
            oninput={(e: Event) => (price.type = typed(e))}
          />
          <Input
            name="brand"
            autocomplete="off"
            disabled={price.filament !== ''}
            class="w-40"
            aria-label={t('usage-accounting.prices.brand')}
            placeholder={t('usage-accounting.prices.brand')}
            value={price.brand}
            oninput={(e: Event) => (price.brand = typed(e))}
          />
          <Input
            name="name"
            autocomplete="off"
            disabled={price.filament !== ''}
            class="w-48"
            aria-label={t('usage-accounting.prices.name')}
            placeholder={t('usage-accounting.prices.name')}
            value={price.name}
            oninput={(e: Event) => (price.name = typed(e))}
          />
          {#if swatchOf(price.color) !== ''}
            <span
              class="size-4 shrink-0 rounded-full border border-black/10"
              style={`background:${swatchOf(price.color)}`}
              aria-hidden="true"
            ></span>
          {/if}
          <Input
            name="color"
            autocomplete="off"
            disabled={price.filament !== ''}
            class="w-36"
            aria-label={t('usage-accounting.prices.color')}
            placeholder={t('usage-accounting.prices.color')}
            value={price.filament === '' ? price.color : colorName(price.color)}
            oninput={(e: Event) => (price.color = typed(e))}
          />
          <Input
            name="note"
            autocomplete="off"
            maxlength={100}
            class="w-56"
            aria-label={t('usage-accounting.prices.noteField')}
            placeholder={t('usage-accounting.prices.noteField')}
            value={price.note}
            oninput={(e: Event) => (price.note = typed(e))}
          />
          <Input
            name="per-kg"
            autocomplete="off"
            inputmode="decimal"
            class="w-44"
            aria-label={t('usage-accounting.prices.perKg', { currency })}
            placeholder={t('usage-accounting.prices.perKg', { currency })}
            value={price.perKg}
            oninput={(e: Event) => (price.perKg = typed(e))}
          />
          <Button
            type="submit"
            size="md"
            disabled={busy || microsOf(price.perKg) === undefined}
            >{t('usage-accounting.prices.add')}</Button
          >
        </form>

        {#if rules === undefined}
          <Skeleton class="h-24" />
        {:else if rules.length === 0}
          <p class="text-sm text-muted-foreground">
            {t('usage-accounting.empty.prices')}
          </p>
        {:else}
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t('usage-accounting.col.matches')}</TableHead>
                <TableHead class="text-end"
                  >{t('usage-accounting.col.perKg')}</TableHead
                >
                <TableHead></TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {#each rules as rule (rule.id)}
                <TableRow>
                  <TableCell>
                    <span class="flex items-center gap-2">
                      {#if swatchOf(rule.color) !== ''}
                        <span
                          class="size-3 shrink-0 rounded-full border border-black/10"
                          style={`background:${swatchOf(rule.color)}`}
                          aria-hidden="true"
                        ></span>
                      {/if}
                      {ruleLabel(rule)}
                      {#if rule.filament_source}
                        <Badge variant="secondary">{keptIn(rule)}</Badge>
                      {/if}
                      {#if editing?.id === rule.id}
                        {@const typing = editing}
                        <Input
                          name="note"
                          autocomplete="off"
                          maxlength={100}
                          class="w-56"
                          aria-label={t('usage-accounting.prices.noteOf', {
                            what: ruleLabel(rule),
                          })}
                          placeholder={t('usage-accounting.prices.noteField')}
                          value={typing.note}
                          oninput={(e: Event) =>
                            (editing = { ...typing, note: typed(e) })}
                        />
                      {/if}
                    </span>
                  </TableCell>
                  {#if editing?.id === rule.id}
                    {@const typing = editing}
                    <TableCell class="text-end">
                      <Input
                        name="new-price"
                        autocomplete="off"
                        inputmode="decimal"
                        class="ms-auto w-32"
                        aria-label={t('usage-accounting.prices.newPriceOf', {
                          what: ruleLabel(rule),
                        })}
                        value={typing.perKg}
                        oninput={(e: Event) =>
                          (editing = { ...typing, perKg: typed(e) })}
                      />
                    </TableCell>
                    <TableCell class="text-end whitespace-nowrap">
                      <Button
                        size="sm"
                        disabled={busy || microsOf(typing.perKg) === undefined}
                        onclick={() => void savePrice(rule)}
                        >{t('usage-accounting.prices.save')}</Button
                      >
                      <Button
                        variant="ghost"
                        size="sm"
                        onclick={() => (editing = undefined)}
                        >{t('usage-accounting.prices.cancel')}</Button
                      >
                    </TableCell>
                  {:else}
                    <TableCell class="text-end"
                      >{money(rule.micros_per_kg, currency, true)}</TableCell
                    >
                    <TableCell class="text-end whitespace-nowrap">
                      <Button
                        variant="ghost"
                        size="sm"
                        aria-label={t('usage-accounting.prices.editOf', {
                          what: ruleLabel(rule),
                        })}
                        disabled={busy}
                        onclick={() => {
                          fault = undefined;
                          editing = {
                            id: rule.id,
                            perKg: String(rule.micros_per_kg / MICROS_PER_UNIT),
                            note: rule.note ?? '',
                          };
                        }}>{t('usage-accounting.prices.edit')}</Button
                      >
                      <Button
                        variant="ghost"
                        size="sm"
                        aria-label={t('usage-accounting.prices.retireOf', {
                          what: ruleLabel(rule),
                        })}
                        disabled={busy}
                        onclick={() =>
                          void write(() => ledger.retirePrice(rule.id))}
                        >{t('usage-accounting.prices.retire')}</Button
                      >
                    </TableCell>
                  {/if}
                </TableRow>
              {/each}
            </TableBody>
          </Table>
        {/if}
      </CardContent>
    </Card>
  {:else}
    <Card>
      <CardContent class="flex flex-col gap-4">
        <p class="text-sm text-muted-foreground">
          {t('usage-accounting.printers.note')}
        </p>
        {#if printers === undefined}
          <Skeleton class="h-24" />
        {:else if printers.length === 0}
          <p class="text-sm text-muted-foreground">
            {t('usage-accounting.empty.printers')}
          </p>
        {:else}
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t('usage-accounting.col.printer')}</TableHead>
                <TableHead>{t('usage-accounting.col.defaultOwner')}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {#each printers as printer (printer.id)}
                <TableRow>
                  <TableCell>{printer.name || printer.id}</TableCell>
                  <TableCell>
                    {@render personSelect(
                      printer.default_owner,
                      t('usage-accounting.printers.ownerOf', {
                        name: printer.name || printer.id,
                      }),
                      (subject) =>
                        void write(() => ledger.setOwner(printer.id, subject)),
                    )}
                  </TableCell>
                </TableRow>
              {/each}
            </TableBody>
          </Table>
        {/if}
      </CardContent>
    </Card>
  {/if}
</div>
