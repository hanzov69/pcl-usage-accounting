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
  import { lastDays, microsOf, money, nameOf, weight } from './format';
  import { heldHost } from './host';

  const host = heldHost();
  const t = host.t;
  const ledger = ledgerOn(host);

  const PERIODS = [7, 30, 90] as const;
  const VIEWS = ['summary', 'prints', 'prices', 'printers'] as const;
  const DIMENSIONS = ['person', 'group', 'printer', 'material'] as const;
  const PAGE = 50;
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
  let busy = $state(false);

  let price = $state({ type: '', brand: '', name: '', perKg: '' });

  const currency = $derived(status?.currency ?? 'USD');
  /** Whether the person sees everybody's prints and may change them. */
  const admin = $derived(status?.sees_all ?? false);
  /** The views a person who sees only their own prints is offered. */
  const views = $derived(
    admin
      ? VIEWS
      : VIEWS.filter((item) => item === 'summary' || item === 'prints'),
  );
  const totals = $derived(
    (rows ?? []).reduce(
      (sum, row) => ({
        cost: sum.cost + row.cost_micros,
        grams: sum.grams + row.grams,
        prints: sum.prints + row.prints,
        failed: sum.failed + row.failed,
      }),
      { cost: 0, grams: 0, prints: 0, failed: 0 },
    ),
  );

  /** Runs one read or write. A refusal is kept and shown above the view. */
  const run = async (work: () => Promise<void>): Promise<void> => {
    busy = true;
    fault = undefined;
    try {
      await work();
    } catch (thrown) {
      if (!host.signal.aborted) fault = thrown;
    } finally {
      busy = false;
    }
  };

  const readStatus = async (): Promise<void> => {
    status = await ledger.status();
  };

  const readView = async (): Promise<void> => {
    const range = lastDays(days);
    if (view === 'summary') {
      rows = (await ledger.summary(by, range)).rows;
    } else if (view === 'prints') {
      // The price book too: its products are what a print's filament can
      // be named as.
      const [page, book] = await Promise.all([
        ledger.jobs(range, 0, PAGE),
        ledger.prices(),
      ]);
      jobs = page.jobs;
      total = page.total;
      rules = book.rules;
    } else if (view === 'prices') {
      rules = (await ledger.prices()).rules;
    } else {
      printers = (await ledger.printers()).printers;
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
    void run(readView);
  });

  /** One write, then the view and the status again. */
  const write = (work: () => Promise<unknown>): Promise<void> =>
    run(async () => {
      await work();
      await Promise.all([readView(), readStatus()]);
    });

  const more = (): Promise<void> =>
    run(async () => {
      const page = await ledger.jobs(lastDays(days), jobs?.length ?? 0, PAGE);
      jobs = [...(jobs ?? []), ...page.jobs];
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
        type: price.type,
        brand: price.brand,
        name: price.name,
        micros_per_kg: micros,
      }),
    );
    if (fault === undefined) {
      price = { type: '', brand: '', name: '', perKg: '' };
    }
  };

  const who = (key: string): string => {
    if (key === '') return t('usage-accounting.who.nobody');
    if (key === OVERHEAD) return t('usage-accounting.who.overhead');

    return nameOf(key, people);
  };

  const groupLabel = (row: SummaryRow): string => {
    if (by === 'person') return who(row.key);
    if (by === 'group') {
      if (row.key === '') return t('usage-accounting.who.noGroup');
      if (row.key === OVERHEAD) return t('usage-accounting.who.overhead');

      return row.key;
    }
    if (by === 'printer') return row.label ?? row.key;

    return row.key || t('usage-accounting.material.unknown');
  };

  const ruleLabel = (rule: Rule): string =>
    [rule.brand, rule.name, rule.type, rule.material_uuid]
      .filter((part) => part)
      .join(' · ') || t('usage-accounting.prices.default');

  /** The select value of a line as the printer reported it, with no product named. */
  const REPORTED = '-';
  /** What separates the maker from the product in a select value. Neither holds one. */
  const BETWEEN = '\u001f';

  /**
   * The products a line's filament can be named as: the rules of the price
   * book that name a maker or a product, for the line's material type or for
   * any. The product the line already carries is always among them.
   */
  const productsFor = (line: Line): { value: string; label: string }[] => {
    const type = line.material.toUpperCase();
    const seen: Record<string, string> = {};
    for (const rule of rules ?? []) {
      const brand = rule.brand ?? '';
      const name = rule.name ?? '';
      const fits =
        rule.type === undefined ||
        rule.type === '' ||
        type.startsWith(rule.type.toUpperCase());
      if ((brand !== '' || name !== '') && fits) {
        seen[`${brand}${BETWEEN}${name}`] = `${brand} ${name}`.trim();
      }
    }
    const held = `${line.brand ?? ''}${BETWEEN}${line.name ?? ''}`;
    if (held !== BETWEEN) {
      seen[held] = `${line.brand ?? ''} ${line.name ?? ''}`.trim();
    }

    return [
      { value: REPORTED, label: t('usage-accounting.prints.asReported') },
      ...Object.entries(seen).map(([value, label]) => ({ value, label })),
    ];
  };

  const productOf = (line: Line): string =>
    (line.brand ?? '') === '' && (line.name ?? '') === ''
      ? REPORTED
      : `${line.brand ?? ''}${BETWEEN}${line.name ?? ''}`;

  const nameFilament = (job: Job, line: Line, value: string): Promise<void> => {
    const [brand = '', name = ''] =
      value === REPORTED ? [] : value.split(BETWEEN);

    return write(() => ledger.setMaterial(job.job_id, line.id, brand, name));
  };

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
    {#if status.price_rules === 0}
      <Banner tone="warning">{t('usage-accounting.setup.noPrices')}</Banner>
    {:else if status.unpriced_grams > 0}
      <Banner tone="warning">
        {t('usage-accounting.setup.unpriced', {
          weight: weight(status.unpriced_grams),
        })}
        <Button
          variant="link"
          disabled={busy}
          onclick={() => void write(() => ledger.applyPrices())}
          >{t('usage-accounting.setup.apply')}</Button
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
      <div class="grid grid-cols-2 gap-3 md:grid-cols-4">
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
                  <TableCell class="text-end"
                    >{money(row.cost_micros, currency)}</TableCell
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
                  </TableCell>
                  <TableCell>
                    {#each job.lines as line (line.id)}
                      {@const products = productsFor(line)}
                      <div class="flex items-center gap-2">
                        <span
                          >{line.material ||
                            t('usage-accounting.material.unknown')}</span
                        >
                        {#if job.ended && admin && products.length > 1}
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
                              class="w-fit"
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
                                <SelectItem value={item.value}
                                  >{item.label}</SelectItem
                                >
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
                      {money(job.cost_micros, currency)}
                      {#if job.unpriced}
                        <Badge variant="secondary" class="ms-2"
                          >{t('usage-accounting.badge.unpriced')}</Badge
                        >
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
          <Input
            name="type"
            autocomplete="off"
            class="w-56"
            aria-label={t('usage-accounting.prices.type')}
            placeholder={t('usage-accounting.prices.type')}
            value={price.type}
            oninput={(e: Event) => (price.type = typed(e))}
          />
          <Input
            name="brand"
            autocomplete="off"
            class="w-40"
            aria-label={t('usage-accounting.prices.brand')}
            placeholder={t('usage-accounting.prices.brand')}
            value={price.brand}
            oninput={(e: Event) => (price.brand = typed(e))}
          />
          <Input
            name="name"
            autocomplete="off"
            class="w-48"
            aria-label={t('usage-accounting.prices.name')}
            placeholder={t('usage-accounting.prices.name')}
            value={price.name}
            oninput={(e: Event) => (price.name = typed(e))}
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
                  <TableCell>{ruleLabel(rule)}</TableCell>
                  <TableCell class="text-end"
                    >{money(rule.micros_per_kg, currency)}</TableCell
                  >
                  <TableCell class="text-end">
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
