# Usage Accounting for Prusa Connect

An extension for the local-first [Prusa Connect](https://github.com/prusa3d/prusa-connect) server
that keeps a ledger of the filament every print consumed, who printed it and what it cost, and
reports usage and cost per person, group, printer and material.

It is made for a shared farm: a school, a makerspace, a lab or an office where several people
print on the same machines and somebody wants to know where the filament went.

Status: on the Prusa Connect marketplace. Install it from the Extensions page of your server.
Built and tested against Prusa Connect `0.1.0-beta.3` and `0.1.0-beta.4`. To build it yourself,
see [Trying it](#trying-it).

New in 0.2.0: it works with Prusa's Print queue and Materials, Filament hub and Connect Power
Control, beside Spool-Sync and Access & Groups. See [What it works with](#what-it-works-with).
The [changelog](CHANGELOG.md) says what each adds and what the release was reviewed for.

![Usage Accounting: find out who keeps printing Benchys with the good filament](docs/cover.png)

![Usage and cost by group over a period](docs/summary.jpg)

## Best with Spool-Sync

Usage Accounting is built to sit beside
[Spool-Sync for Prusa Connect](https://github.com/Spool-Sync/connect-plugin), and that is the
setup we recommend. Spool-Sync is the inventory: it knows your filaments and spools and which
spool is on which tool. Usage Accounting is the ledger: who printed, what it took, what it cost.
Neither repeats the other's work.

With Spool-Sync installed:

- **A print is entered from the spool.** When a print ends, Usage Accounting asks Spool-Sync what
  the print took off each spool and records that, with the spool's brand, product line, color and
  id on the line.
- **A price is written once per filament.** The Prices view lists the filaments Spool-Sync has
  stock of. Pick one, type a price per kilogram, and every print on a spool of that filament is
  priced by it. The price follows the filament's id, so renaming it in Spool-Sync changes nothing.
- **Nothing is kept twice.** Usage Accounting holds no spools and no filament definitions. A
  filament that already has a price leaves the list to pick from.
- **Nothing falls through.** A tool Spool-Sync counted nothing for, such as one with no spool
  assigned, is entered from Usage Accounting's own measurement and priced by the material type.

![The price book, with prices linked to Spool-Sync filaments](docs/prices.jpg)

It works with the Spool-Sync extension whether that is connected to a Spool-Sync server or keeps
its own inventory. Install Spool-Sync, assign spools to tools on each printer's Tools tab, and
Usage Accounting finds it by itself. There is nothing to configure here.

## What it works with

| with | what you gain |
| --- | --- |
| [Spool-Sync](https://github.com/Spool-Sync/connect-plugin) | Usage per spool, the filament's brand, product line and color on every print, and prices linked to your inventory. See above. |
| [Access & Groups](https://github.com/hanzov69/pcl-access-groups) | Reports by group, such as a class, a team or a department: each print counts under the group its person was in when it ended. It also lists people who sign in through an identity provider, and gives ordinary users the access they need to open the page and see their own costs. |
| [Materials](https://github.com/prusa3d/prusa-connect) (Prusa's own) | The filament assigned to each tool on every print: brand, product, color and spool, and prices linked to your stock. The weight is what this extension measures. Where Spool-Sync is installed it is asked first. |
| [Filament hub](https://github.com/alfo/filament-hub) | The Spoolman spool each print was booked on: maker, filament and color on the print's line, a few seconds after it ends. The weight is what this extension measures. |
| [Print queue](https://github.com/prusa3d/prusa-connect) (Prusa's own) | A print the queue starts by itself goes to whoever put the file on the queue, and not to the queue. Nothing to set up. |
| [Connect Power Control](https://github.com/pixelplanet/connect-power-control) | The electricity each print used and what it cost, beside the filament. It needs a plug with a meter on the printer. See [Electricity](#electricity). |
| Another queue or scheduler extension | It can say who a print it started is for, so the cost goes to the person and not to the queue. See [For other extensions](#for-other-extensions). |
| [PCL-U1-Driver](https://github.com/hanzov69/PCL-U1-Driver) 0.1.9 or later | Per-head measurement on a Snapmaker U1. |

Each of these is optional and is found when installed. None needs a setting here, and none is
needed: one that is absent, stopped or whose call you did not approve is read as not installed,
and a print is entered from this extension's own measurement.

Where several are installed, each is asked for what it knows best:

- **Who printed:** the server's audit trail, then a claim another extension made for its own
  print, then Print queue's record, then the printer's default owner.
- **Which filament, and how much:** Spool-Sync's count of the spool, then this extension's own
  measurement named by what Materials has on the tool, then by the spool Filament hub booked.
  What one says of a tool is not asked of the next.
- **What it cost:** the price of the extension that named the filament, as under
  [How a price is found](#how-a-price-is-found), and the electricity Connect Power Control
  figured.

What another extension answers is not taken on trust: every name is cleaned and cut, every
color checked, every figure held to a ceiling and every listing cut short. Print queue's word
is taken only for a print it started or one nobody is named for, and Connect Power Control's
only for a print that is running or ended in the last three days.

## Electricity

Where [Connect Power Control](https://github.com/pixelplanet/connect-power-control) meters a
printer's plug, it knows what every print drew and, once you gave it a price per kWh, what that
cost. Usage Accounting copies both onto the print when it ends, so a print's cost is its filament
and its electricity, and the reports per person, group and printer add them up.

- **The price of electricity stays in Connect Power Control**, with its night price and its
  history. Nothing is set twice.
- **The two extensions must mean the same money.** Connect Power Control writes a currency label
  of its own, `EUR` until you change it. A print's electricity is added to its cost as that
  extension figured it, whatever the label, and the page tells an administrator when the label
  is not the `currency` set here. Set the same currency in both. Switch `count_electricity`
  off to see the energy and count no cost.
- **Not measured is not zero.** A printer with no plug, or a plug with no meter, has no
  electricity on its prints. They are left out of the energy figures and cost what their
  filament cost.
- The figures arrive in the event Connect Power Control publishes for each print, so allow it
  to publish. Where it may not, this extension asks it instead, a moment after the print ends.

## On its own

With no other extension installed, Usage Accounting still does the whole job for a farm that does
not track spools:

- **Measures** each print per tool from the printer's odometers. A printer that reports only one
  total for the print has it split between the tools by the slicer's figures, and a printer that
  measures nothing is entered from the slicer's estimate. Every line records how it was measured.
- **Attributes** each print to the person who started it, read from the server's audit trail. A
  print nobody is named for goes to the printer's default owner, or is left unassigned. An
  administrator can reassign a print, and each change is kept.
- **Prices** filament from its own price book: a price per kilogram for a material type (PLA), or
  for a brand, product line and color. The most specific match wins.
- **Names the filament by hand.** A printer reports only the material type. In the Prints view an
  administrator can say which filament of the price book a print used, which prices it again.
- **Reports** usage and cost by person, printer and material over a period, with a CSV export.
  In the export a cell of text that begins with `=`, `+`, `-` or `@` has an apostrophe in front,
  so a spreadsheet shows it and does not run it.
  Prints still running are listed with who started them, and the printer's own page says who it
  is printing for.
- **Decides who pays for a failed print**: the person, the farm's overhead, or the person with the
  print held for an administrator to review.

What it does not do alone: report by group, which needs Access & Groups, and know which spool or
which exact filament a print used, which needs Spool-Sync, Materials, Filament hub or a person
saying so.

![The prints of a period, with who printed each, the filament, how it was measured and the cost](docs/prints.jpg)

## How a print is measured

The best source a print has is used, and the line records which:

1. **Spool-Sync**: its count of what the print took off each spool.
2. **Printer, per tool**: the tool's own odometer, read while the print ran.
3. **Printer, print total**: the one total the printer reports, split between tools by the
   slicer's figures.
4. **Slicer estimate**: the file's own figures, scaled by progress for a print that did not finish.

Where Spool-Sync is not installed, the weight comes from the last three, and the filament's name
from Prusa's Materials, which says what is assigned to the tool, or from Filament hub, which
says a few seconds after the print which Spoolman spool it booked the print on.

## How a price is found

A print's line takes the most specific price that fits it:

1. the price for that exact filament, by its id in the extension that named it on the print:
   Spool-Sync, Materials, or for Filament hub the Spoolman spool. The same filament kept in
   two of them has a price in each, and a print takes the one of the extension that named it;
2. a price that names its brand, product line or color;
3. the price for its material type alone.

Write a price for each material type you print, as well as any for exact filaments. The type
price is what covers a print with no spool assigned, or a filament nobody has priced yet. When
recorded filament has no price at all, the page says which material types are missing one.

A print keeps the price it had when it ended. Changing a price affects prints from then on, and
the old price stays on record for the prints it priced.

A price can carry a **note**, a line of up to 100 characters, written when the price is added or
with Edit afterwards. It says which filament the price is for where the names do not: Jet Black,
Galaxy Black and Tungsten of one maker and product. The note is shown on the price, on every
print line that price priced, in the lists, and in the export. It matches nothing and changes
no cost, and a new price for the same filament keeps it.

What a print cost is not an operator's to change afterwards:

- A line that has a price keeps it. Writing, retiring or replacing a price never touches it,
  and "price the unpriced lines" only ever fills in lines that had no price.
- An operator can say which filament a line was only while the line has no price. That prices
  it once.
- Changing the filament of a line that already has a price, which changes its cost, is for an
  administrator only: a person who may configure the extensions. Anybody else is refused with
  `PRICED_LINE`.
- Every such change is kept with the print: who made it, when, the filament before and after,
  and the cost before and after. `GET /jobs/{id}` answers them, without the names and notes of
  other people to a person who sees only their own prints. The page does not show them.

## Who sees what

- **Everybody who can open the page sees their own prints and costs**, and nobody else's: the
  summary, the prints and the export are all narrowed to them. Of the rest they are told the
  printers their own prints were made on and the prices in force, without who wrote them. They
  are not told the other printers, the default owners, the retired prices or the stock of the
  extensions that keep spools.
- **A person who may operate the extension sees everybody's prints** and is the one who keeps
  the price book, reassigns prints and sets default owners. Only such a person can change
  anything.
- **Nobody is shown a printer the server does not show them.** The summary, the prints, one
  print, the export, the printers and the counts of what is left to do are all drawn from the
  printers the server lists for the caller, which this extension asks the server about with the
  caller's own name. A person who operates the extension and may see three of ten printers in
  Prusa Connect reads those three printers' prints and costs here, and can change only those.
  If the server cannot answer, nothing is shown (`ACCESS_UNKNOWN`).
- **A printer the server no longer has** is on nobody's list. Its prints are shown to the person
  each is attributed to, and otherwise only to a person who may configure the extensions: an
  admin of the server, or somebody given Manager on "Extensions".
- **Another extension can read and can claim a print it started**, and nothing more. The server
  asks no permission of an extension an operator let call this one, so this extension decides:
  every change but `PUT /claims` is refused to it, and a claim counts only for a print the
  server's audit trail says that same extension started. What it reads is narrowed as for a
  person who does not operate the extension, to the prints attributed to the extension itself
  on printers the server shows it. That holds whatever role an operator granted the extension.
  One thing is the server's and not decided here: an extension may pass on the name of the
  person whose request it is serving, and that call arrives as the person's own. Approve a
  call to this extension only for an extension you trust with what its users may do here.
- **The people.** An administrator is told everybody. A person who operates the extension is
  told the people of the printers the server shows them: whoever a print there is attributed
  to, whoever its prints default to, and themselves. Anybody else is told themselves.
- **The `recorded` event says only that a print was entered**, by its id. The server delivers an
  event to everybody who may view the extension, whichever printers they may see, so it carries
  no person, printer, weight or cost. It is off until an operator allows this extension to
  publish.
- To open the page at all a person needs the Viewer role on extensions, or on the whole server.
  The Access & Groups extension sets that per person or per group, as "Extensions".

## Setting it up

1. Install it and approve what it asks for. It needs a database of its own.
2. **Grant it the audit trail.** The install cannot grant `view_audit`. Until an administrator
   gives the module (`sink:usage-accounting`) the manager role on the printers, or on the
   organization, no print is attributed to the person who started it.
3. Open **Accounting → Prices** and add prices: one for each material type, and one for each
   filament you want priced apart. Prints recorded before a price existed can be priced
   afterwards from the banner on the page.
4. Optionally set a default owner on printers people start prints at by hand.
5. If any of the extensions under [What it works with](#what-it-works-with) is installed, restart the Prusa Connect server once after
   installing this extension. See the first of the [known limits](#known-limits).

Settings (`resources.sink.usage-accounting.config`):

| key | default | meaning |
| --- | --- | --- |
| `currency` | `USD` | the currency code of every price and cost |
| `failed_print_policy` | `charge_user` | who pays for a print that did not finish: `charge_user`, `overhead`, or `review` (charge the person and hold for an administrator) |
| `count_electricity` | on | whether a print's electricity, measured by Connect Power Control, counts towards its cost. Off still shows the energy |

## Trying it

To run a build of your own instead of the marketplace's release:

```bash
make release   # release/: module.yaml, ui/, one binary per platform
prusa-connect module add github.com/hanzov69/pcl-usage-accounting@0.2.0 -config <your config.yaml> -from release -approve
```

`make install` does the same into a throwaway server under `bin/try` and prints how to start it.

## Known limits

- Seen on Prusa Connect 0.1.0-beta.2 and 0.1.0-beta.3: after installing or upgrading this
  extension beside any extension it works with, its calls to them may be refused until the
  server itself is restarted. The log says "did not name ... under calls" or "serves no method
  routes.call". Until then prints are entered from this extension's own measurement, and there is
  no report by group.
- Spool-Sync passes a filament's color as #RRGGBB and not as a name. A line and a price taken
  from it show a swatch and no color name, so two filaments of one maker and product read the
  same but for the swatch. To tell them apart, write a note on each one's price, such as
  "Galaxy Black": see below. The CSV export carries the number in its `color` column and the
  note in its `note` column.
- Changing where spools are kept never rewrites the ledger. A print keeps the figures, the names
  and the price it was entered with.
- A print started by another extension, such as a queue, is attributed to that extension unless
  it tells this one who the print is for (see below). Prusa's own Print queue is asked instead,
  and needs to tell nothing. A print can be reassigned by hand afterwards.
- The Print queue keeps its ended prints by count, ten for each printer unless changed. This
  extension reads who queued a print as the print ends, so that is only a limit for a print
  that ended while this extension was not running.
- Materials keeps no history of a tool: a spool changed during a print names the print by the
  spool it ended on. Filament hub says which tool a spool was on only for a printer with trays,
  so on a print with several tools a line is named only where its length makes clear which
  spool it was.
- A printer that measures nothing, such as one that reports neither odometers nor a print total,
  has its prints entered from the slicer's estimate. That works only for a file the server sent
  to the printer. A file already on the printer, or put there some other way, is entered with
  unknown usage.
- On a printer that measures nothing, the slicer's figures in the file are trusted. Whoever
  wrote the file wrote the weight its print is charged for, up to 100 kg a tool.
- If this extension is not running when a print starts, the filament fed before it came back is
  not counted.
- Filament is costed, and electricity where Connect Power Control meters the plug. Machine
  time and fees are not.
- A print is entered when the server says it ended. One whose end the server never reports,
  as may happen to a printer switched off in the middle of a print, stays listed as on the bed
  and is not entered. This has not been seen on a farm yet.
- Every cost is shown in the `currency` set now. Changing that setting relabels the costs
  entered before and converts nothing. Electricity that Connect Power Control priced in
  another currency is added as the same money, and the Prints view says so to an operator.
- The server offers no place for an extension to add a column to its Jobs page, so a print's
  owner and cost are shown on the Accounting page and on the printer's own page.

## For other extensions

The id is `com.github.aux.hanzov69.pcl-usage-accounting`. List it under `calls:` and `suggest:` in
your `module.yaml`, then use `routes.call`.

- **Say who a print is for.** An extension that starts prints for people, such as a queue, is
  what the audit trail names. `PUT /claims` with `{"subject": "user:ana"}` and exactly one of
  `job_id`, `command_id` or `device_id` names the person instead. `device_id` claims your next
  print on that printer, which is the one to use before `device.print`, when no id exists yet. A
  print that ended within the last 24 hours is reassigned at once; otherwise the claim waits for
  it. A claim never overrides a person the audit trail named or one an administrator assigned,
  and never reassigns a print that ended more than 24 hours ago.
  - A claim is yours alone. It counts only for a print the server's audit trail says your
    extension started, so call `device.print` in your own name, with no principal. A claim on
    a print somebody else started, or one started at the printer, is refused with
    `NOT_YOUR_PRINT`. A claim made ahead waits, and is read when the print ends only if you
    started it. Another extension's claim on the same print or printer never replaces yours.
    This needs the audit trail: on a printer where Usage Accounting was not given the manager
    role, no print can be claimed.
  - The subject is `user:` and the person's id as the server writes it: lower-case letters,
    digits and hyphens, 63 characters at most. Anything else is refused.
  - An id is letters, digits and `. _ : -`, 128 characters at most.
  - At most 1,000 of your claims wait at once. One more is refused with `TOO_MANY_CLAIMS`. A claim is
    dropped when its print ends, and after seven days. Claim shortly before the print starts.
  - The person appears in `GET /people` once the claim is used on a print, not when it is made.
- **This is the only change an extension can make.** Every other route that is not a `GET`
  answers an extension with `PEOPLE_ONLY`.
- **Read usage and cost.** `GET /summary`, `GET /jobs` and `GET /jobs/{id}` answer the ledger,
  narrowed as described under [Who sees what](#who-sees-what). `GET /jobs?open=only` answers the
  prints on a bed. `GET /export` answers CSV a page of prints at a time: ask with `offset` and
  `limit` until a page comes back empty. `openapi.json` describes every route.
- **Follow the ledger.** One `recorded` event is published per print entered, once the operator
  has allowed the module to publish. It carries `{"job_id": "..."}` and nothing else. Read the
  print with `GET /jobs/{id}`, which answers you only what you may see.

## Building

Needs Go (the version in `go.mod`), Node 22.12+ and pnpm. Until the Prusa Connect SDK is
published, both halves build against a checkout of Prusa Connect at `CORE_REF` (Makefile), which
`make` clones into `.core/`.

```bash
make check     # Go vet and tests, the client is current, the UI's lint, types and build
make release   # release/: module.yaml, ui/, one binary per platform
make install   # installs release/ into bin/try with Prusa Connect's own `module add`
```

The store tests run on SQLite, and on Postgres as well when `USAGE_ACCOUNTING_TEST_POSTGRES_DSN`
names a server. After a change to `openapi.json`, run `make client` and commit what it writes.

## Layout

| path | purpose |
| --- | --- |
| `module.yaml` | the manifest: settings, permissions, what the bundle registers |
| `main.go` | the process: handshake, settings, database, wiring |
| `internal/usage`, `internal/pricing`, `internal/charge` | the arithmetic, with no I/O |
| `internal/ledger` | the database, one set of statements for SQLite and Postgres |
| `internal/follow` | reads the event stream and writes the ledger |
| `internal/spools` | asks Spool-Sync what a print used, Materials which filament is on a tool, and either which filaments it holds |
| `internal/hub` | asks Filament hub which Spoolman spool a print was booked on, a while after it ends |
| `internal/queue` | asks Prusa's Print queue who queued a print it started |
| `internal/groups` | asks the Access & Groups extension which group a person is in |
| `internal/energy` | reads a print's electricity from Connect Power Control, by its event or by asking |
| `internal/partner` | how another extension is asked, and how its absence is read |
| `internal/routes` | the HTTP routes and every error code |
| `migrations/` | the schema, per engine |
| `ui/` | the page; `client/` the typed client generated from `openapi.json` |

## License

OCL v1.1 + Micro v1 + NoSaaS v1 + SWAtt v1, the license of Prusa Connect. See `LICENSE`.
