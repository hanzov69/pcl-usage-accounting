# Changelog

What an operator sees change when they upgrade this module, newest release
first. `version:` in `module.yaml` is the newest heading below.

Write the entry in the same change as the code. One bullet per behavior a
person outside this repository can observe: a route, a setting, a screen, a
refusal. Name the route and the setting key, never a function or a file.

## 0.2.0 - 2026-12-30

Works with four more extensions of the marketplace: Prusa's **Print queue** and **Materials**,
**Filament hub** and **Connect Power Control**, beside Spool-Sync and Access & Groups as
before. With any of them installed a print says more: whose it is, which filament it used,
what its electricity cost.

This is the stable release of what 0.1.4 put on the beta channel, after two weeks on a farm
and a second review. Everything below is new since 0.1.3. What changed since the beta is under
[Fixed since the 0.1.4 beta](#fixed-since-the-014-beta) and in the second half of
[Security](#security).

What an upgrade asks, and what it does not:

- **Every one of the six is optional.** With none installed nothing changes from 0.1.3. One
  that is absent, stopped, or whose call was not approved is read as not installed, said once
  in the log as information, and a print is always entered from this extension's own
  measurement. Tried on a running server with all of them switched off, and with one on.
- **Four new approvals, nothing else.** The manifest lists the four new extensions under
  `calls` and `suggest`, each with its reason. It asks for no new permission.
- **The database gains one table and two columns.** The three migrations only add: a print's
  electricity, which extension named its person, and which extension keeps a line's filament.
  Nothing entered before is rewritten, except that a line Spool-Sync named now also says so
  as its `filament_source`.
- **One new setting,** `count_electricity`, a switch that is on unless turned off.
- Tested against Print queue 0.1.5, Materials 0.3.6, Filament hub 0.1.1, Connect Power Control
  0.7.0 and Spool-Sync 0.2.2 on Prusa Connect 0.1.0-beta.3, and on a farm of four printers on
  0.1.0-beta.4 with Spool-Sync, Access & Groups and Connect Power Control 0.7.0 metering real
  Shelly plugs. There the electricity of each print, the summary and the export agreed with
  what Connect Power Control recorded, down to a print cancelled after two seconds.

### Added

#### Whose print it is, with Prusa's Print queue

- A print the queue starts by itself was attributed to the queue, or to the printer's default
  owner. It now goes to the person who put the file on the queue, or who pressed start on it
  there, read from the queue's own record. The printer's card says so while the print runs.
- The order is: a person the audit trail names, then a claim made with `PUT /claims`, then the
  queue, then the printer's default owner.
- It works without the manager role that reading the audit trail needs: where no person is
  named for a print, the queue is asked whether it holds it.
- `GET /jobs` and `GET /jobs/{id}` answer `named_by` for a print whose `attribution` is
  `extension`: `print-queue`, or the principal of the extension that claimed it. The Prints
  view says "Queued in Print queue" under the person. `named_by` follows the person: an
  extension that claims a print after it ended is named, and a print a person gives to
  someone else names no extension.

#### Which filament it used, with Materials and Filament hub

- **Materials.** Where a tool has a material or a spool assigned, a print's line carries that
  filament: its brand, product, color, id and spool, with `spool_source` `materials`. Materials
  keeps no history of a tool, so a spool changed during a print names the print by the spool
  it ended on.
- **Filament hub.** Where it books a print onto a spool in Spoolman, the print's line carries
  that spool: its maker, its filament's name, its color and Spoolman's id of it, with
  `spool_source` `filament-hub`. The hub knows the spool some seconds after a print ends, so a
  print is entered at once and its lines are named 15 seconds later, and asked for twice more
  over five minutes where the booking was not done yet. The filament and what it did to the
  cost are in the print's changes, under `filament-hub`.
- Filament hub says which tool a spool was on only for a printer with trays. For any other, a
  booking is matched to a print's line by the length it counted, and where that is not clear
  the line is left as it was: none is guessed at.
- **The weight is always this extension's own** for a line these two name, and `source` says
  how it was measured. Spool-Sync, which counts what a print took off a spool, is asked first
  and its count stands.
- Only a line nobody named is named by Materials or Filament hub. What Spool-Sync or a person
  said of a line stands.
- A tool that took from two spools during a print, as Spool-Sync counts one that ran out, is
  entered with a line for each.

#### Prices, where several extensions keep spools

- A farm trying or moving between Spool-Sync, Materials and Filament hub may hold the same
  filament in each. `GET /filaments` now lists what every installed one has in stock, each
  filament with its `source`, and answers the extensions that were asked as `sources`. The
  Prices view offers them all and says beside each where it is kept.
- A price linked to a filament is that extension's price for it. A price for the same id kept
  in another extension sits beside it and replaces nothing, and a print's line is priced by
  the price of the extension that named it. A line says which that is as `filament_source`,
  and `PUT /jobs/{id}/lines/{line}/material` takes it.
- A price written before this, or one that names no `filament_source`, prices its id wherever
  it is kept, and writing one replaces every price in force for that id.
- Filament hub lists Spoolman's spools and passes no id of the filament a spool is of. Its
  spools are offered on the Prices view one by one, and a price linked to one is for that
  spool, by Spoolman's id of it. A price written by maker, product and color covers every
  spool of a filament.

#### What its electricity cost, with Connect Power Control

- Where that extension meters a printer's plug, a print carries the electricity it used and
  what that cost. The price per kilowatt-hour stays in Connect Power Control.
- `GET /jobs` and `GET /jobs/{id}` answer it as `energy` (`wh`, `metered_s`, `cost_micros`,
  `currency`, `counted`, `source`) and add `total_cost_micros`, the filament and the
  electricity that counts. `GET /summary` adds `metered_prints`, `energy_wh`,
  `energy_cost_micros` and `total_cost_micros` to each row, and has no electricity in a
  summary by material. `cost_micros` is still the filament alone, everywhere.
- The page shows an Electricity figure beside Filament, an Electricity column in the summary,
  and under each print's cost what its electricity added. The Cost figures are now the total.
  A server where nothing is metered shows none of this.
- The setting `count_electricity`: on adds a print's electricity to its cost, off shows the
  energy and counts no cost. The page tells an administrator when Connect Power Control prices
  in a currency other than `currency`.
- A print the plug did not measure has no electricity, which is not the same as none used: it
  is left out, never entered as zero.

#### In the export

- `GET /export` ends each row with five new columns: `energy_wh`, `energy_cost` and
  `energy_currency`, filled on the first row of a print, then `named_by` (the extension that
  named the person, such as `print-queue`, written only for a print an extension attributed)
  and `filament_source` (the extension that keeps the line's filament). The columns before
  them are as they were.

### Security

This version reads what five other extensions answer, so it was reviewed for what one of them
could do if it were faulty or taken over, and for what a signed-in person with few rights could
reach through the new routes. No way was found for a person to read or change what they could
not before. Two things an extension could do were found and closed before release:

- **Print queue could name a person for a print it did not start.** Its record was read for
  any print the audit trail named no person for, also one another extension started. It is now
  read only for a print the audit trail says the queue started, or names nobody for, which is
  what this extension sees without the manager role. A print another extension started keeps
  that extension as who started it.
- **Connect Power Control could set the electricity of any print ever entered,** as often as
  it liked, with a cost of up to 1,000,000 a print. A reading is now taken only for a print
  that is running or ended within the last three days, so a closed month is not rewritten. A
  cost is dropped, and the energy kept, when it is more than that energy could cost at
  100,000 a kilowatt-hour. A reading metered for longer than a year is refused.

What every answer of another extension is held to:

- An answer is read only when it is a success, no larger than 4 MiB and well formed. Anything
  else is that extension not being there.
- Every name and id is stripped of control characters and cut to 120 characters, also those of
  Spool-Sync, which were kept as sent before. Every color must be a color. Every weight, energy
  and cost has a ceiling, and a figure outside it is dropped.
- Every listing is cut: 64 tools and 256 spools for a print, 500 bookings and entries of a
  queue, 5,000 filaments and spools of an extension, 5,000 prints of a day's electricity.
- A person named by Print queue must be a person's name as the server writes one. An extension
  names only a line nobody named, of a print already entered, and never changes its weight.
- `GET /filaments` answers nothing to a person who sees only their own prints. The energy in
  `GET /summary`, `GET /jobs`, `GET /jobs/{id}` and `GET /export` is narrowed to the same
  people and printers as the rest of each answer.
- The new columns of `GET /export` are written so a spreadsheet reads none of them as a formula.

Before this release the whole extension was read again, not only what 0.1.4 added: every
route for what each kind of caller can reach, the following of prints for one lost or entered
twice, and the page. Nothing was found that lets a person read or change another person's
prints or costs, and nothing that enters a print twice. What was found and closed:

- **An extension an operator had granted the operator role read the whole ledger.** The server
  can be told that an extension operates another. Such an extension was then shown everybody's
  prints by `GET /jobs`, `GET /summary` and `GET /export`. The whole ledger is now a person's
  to see, and every extension reads as a caller who does not operate this one, whatever it was
  granted. No extension of the marketplace asks for that role, and it could change nothing.
- **A print's history named other people to its owner.** `GET /jobs/{id}` answered every change
  to a print in full to a person who sees only their own: who the print was with before, who
  reassigned it, and the note they wrote. Such a person is now told that the print changed and
  when, with their own name where it is theirs, and no other name and no note.
- **A claim could write over a person assigned a moment before.** `PUT /claims` looked at
  whether a print could still be claimed, then changed it, in two steps. An assignment made by
  a person between the two was replaced by the claim. The look is now made with the change.
- **A filament id of Spool-Sync was kept as sent.** It was the one text of another extension
  not cleaned and cut. On a Postgres ledger an id with a NUL in it stopped the print from
  being entered, and with it every print after. It is cleaned and cut like every other, and a
  page of Spool-Sync's spools is held to the size asked for.
- **A slow extension held up every printer's prints.** Each question as a print is entered had
  its own limit and all of them together had none. They now share 45 seconds for one print.
  Past that the extension reads as not there and the print is entered from this extension's
  own measurement.

Known and left as it is:

- On a server where this extension may not read the audit trail, Print queue's word is taken
  for any print it lists, since nothing else says who started it.
- Connect Power Control is trusted for the electricity of a recent print, within the bounds
  above.
- The server lets an extension an operator approved to call this one pass on the name of the
  person whose request it is serving at that moment, and such a call arrives here as that
  person's own. So while a person who operates this extension uses another extension's page,
  that extension can make the changes that person could, and the print's history names the
  person. This is how the server relays calls and is not this extension's to refuse: approve
  a call to this extension only for one you trust with it.
- `PUT /claims` answers `NOT_YOUR_PRINT` for a print or command the ledger holds that the
  caller did not start, and takes a claim for one it does not hold. A caller can tell from
  that whether an id exists, and nothing else about it.

### Fixed since the 0.1.4 beta

- **A claim was lost when its print could not be entered at once.** A claim was used up before
  the print was written, so a print entered on a second attempt, after a restart or a database
  error, went to the queue or the printer's default owner. A claim is now used up once its
  print is entered.
- **A print the queue named at its start lost the person** when the queue answered its waiting
  entries and failed on its history as the print ended. What it said at the start now stands.
- **`openapi.json` listed another extension's refusal codes.** `Refusal.code` now lists this
  extension's own, such as `com.github.aux.hanzov69.pcl-usage-accounting/JOB_NOT_FOUND`, and
  the typed client follows. The codes sent have not changed.
- A file whose slicer comments give a length or weight below zero is read as giving none.

On the page:

- **The figures above the summary no longer change with the grouping.** By material a print
  with two materials was counted twice, one with no filament not at all, and the electricity
  was missing. They are the same totals now however the table is grouped.
- **Small amounts are written out.** The electricity of a short print read as $0.00 and is now
  written to four places, as the export writes it. A price per kilogram is shown as typed, and
  energy below a tenth of a watt-hour to three places.
- **Changing a print far down the list keeps the list.** After "Show more", a change to a
  print reloaded only the first 50. "Show more" no longer lists a print twice when one started
  or ended meanwhile.
- **A note cleared while changing a price stays cleared.** It came back with the new price.
- **A color typed as a number, such as #FF8800, can be typed.** The field emptied itself at
  the seventh character.
- Switching the period or the grouping quickly no longer shows the answer to an earlier choice
  under the later one, and buttons stay disabled until every read under way has finished.
- A person who sees only their own prints is no longer told to add prices under a view they do
  not have. "1 prints wait for review" and its like are reworded.

### Changed

- A server without Access & Groups got a warning in its log at the end of every print, saying
  the person's group could not be read. Like every other optional extension it is now said
  once, as information.

## 0.1.4 - 2026-12-16

The beta of 0.2.0, on the marketplace's beta channel: the work with Print queue, Materials,
Filament hub and Connect Power Control, described under 0.2.0 above without the fixes listed
there as made since.

## 0.1.3 - 2026-12-15

The first release on the marketplace's stable channel. Nothing an operator sees changes from
0.1.2: the extension now appears on the Extensions page of a server, and installs and
updates from there.

## 0.1.2 - 2026-12-05

### Security

- `PUT /claims` took any caller's word for any print. A claim is now tied to its caller: it
  counts only for a print the server's audit trail says that caller started. A call the server
  names no caller for is refused with `CALLER_UNKNOWN`. A claim on a print somebody else
  started, or one nobody is named for, is refused with `NOT_YOUR_PRINT`. A claim made ahead of
  a print is read when the print ends only if its caller started that print. Each caller's
  claims are kept apart, so one extension can no longer replace another's claim, and the limit
  of 1,000 waiting claims is each caller's own.
- A person who operates the extension was shown every printer's prints, the whole fleet and the
  export, also for printers the server does not show them. `GET /jobs`, `GET /jobs/{id}`,
  `GET /summary`, `GET /export`, `GET /printers` and the counts of `GET /status` are now drawn
  only from the printers the server lists for the caller. The same holds for a person who sees
  only their own prints and for another extension. `PATCH /jobs/{id}`,
  `PUT /jobs/{id}/lines/{line}/material` and `PUT /printers/{id}/owner` answer
  `JOB_NOT_FOUND` or `PRINTER_NOT_FOUND` for a printer the caller is not shown.
- When the server cannot say which printers a caller may see, a read is refused with
  `ACCESS_UNKNOWN` and shows nothing.
- The `recorded` event carried every print's person, printer, weight and cost to everybody who
  may view the extension, whichever printers they may see. It now carries `{"job_id": "..."}`
  only. A listener reads the print with `GET /jobs/{id}`.
- What a print cost could be changed afterwards by any operator, by naming another filament for
  a line with `PUT /jobs/{id}/lines/{line}/material`. A line that already has a price is now
  changed only by a person who may configure the extensions; anybody else is refused with
  `PRICED_LINE`. An operator can still name the filament of a line that has no price, which
  prices it once. The cost before and after each change is recorded with who made it, beside
  the filament before and after, and `GET /jobs/{id}` answers both.
- `POST /prices/apply` and `POST /groups/refresh` touched every printer's prints. They now touch
  only prints on the printers the server lists for the caller. As before, neither changes a
  line that has a price or a print that has a group.
- `GET /people` told every operator everybody the extension knows. A person who operates the
  extension and may not configure it is now told the people of the printers the server shows
  them, and themselves.

### Changed

- The extension asks for one more check at install, `configure_resource`. A print on a printer
  the server no longer has is on nobody's list of printers. It is shown to the person it is
  attributed to, and otherwise only to a person who may configure the extensions. An operator
  who is not one no longer sees other people's prints on a removed printer.
- An extension that claims prints must start them in its own name. A claim for a print started
  by a person, by another extension or at the printer is no longer taken. On a printer where
  the extension was not given the manager role it cannot read the audit trail, and no print
  there can be claimed.
- Claims that were waiting with no caller recorded are dropped by the upgrade.
- The page no longer writes a color that came as a number as a guessed name and the number,
  such as "Brown #3D3E3D" for a dark gray filament. Such a color is drawn as a swatch only, in
  the prints, the price book and both lists. A color written as a name is shown as written.
- A price can carry a note of up to 100 characters, to tell one filament from another of the
  same maker and product. Write it when adding a price, or with Edit on the Prices tab.
  `POST /prices` takes `note`, `PATCH /prices/{id}` rewrites it without a new rule, and a rule
  that replaces one keeps its note. The note is shown on the price and on every line it
  priced, `GET /jobs` answers it on each line, and `GET /export` carries it in a new last
  column, `note`. It changes no price and no cost.
- `GET /status` answers `administrator`: whether the caller may configure the extensions.
- A claim on a print still on the bed whose start the extension has not read yet waits, and is
  no longer refused.

## 0.1.1 - 2026-12-04

### Security

- Another extension that an operator let call this one could call every route, since the server
  asks no permission of an extension: it could reassign prints, write prices and set default
  owners. Every route that is not a `GET` now answers an extension with `PEOPLE_ONLY`, and a
  person who does not operate the extension with `OPERATOR_ONLY`. The one exception is
  `PUT /claims`.
- A request the server named no caller for was answered as an administrator. It is now answered
  nothing: no prints, no people, no printers.
- `PUT /claims` takes only a person's subject as the server writes one, `user:` and an id of
  lower-case letters, digits and hyphens, and an id of at most 128 characters. At most 1,000
  claims wait at once, and one more is refused with `TOO_MANY_CLAIMS`. A print that ended more
  than 24 hours ago is no longer reassigned by a claim. The person a claim names appears in
  `GET /people` once the claim is used on a print, not when it is made.
- A person who does not operate the extension was told the whole fleet by `GET /printers`, who
  wrote each price and the retired prices by `GET /prices`, and the Spool-Sync stock by
  `GET /filaments`. They are now told the printers their own prints were made on, the prices in
  force without who wrote them, and no stock.
- `PATCH /jobs/{id}` and `PUT /printers/{id}/owner` take a subject that is empty or a person's,
  so a print can no longer be assigned to a name such as `#overhead`. `PUT /printers/{id}/owner`
  refuses a printer the extension does not follow with `PRINTER_NOT_FOUND`.
- A group whose name begins with `#` could be counted as the farm's overhead in
  `GET /summary?by=group`. Such a name is now read without the `#`.
- `GET /export`: a cell of text that begins with `=`, `+`, `-`, `@`, a tab or a carriage return
  has an apostrophe put in front, so a spreadsheet does not run a file name as a formula.
- A color is a number, `#` and 6 or 8 hexadecimal digits, or a plain name of letters, digits,
  spaces and hyphens, 40 characters at most. `POST /prices` and
  `PUT /jobs/{id}/lines/{line}/material` refuse anything else, a color from Spool-Sync that is
  anything else is dropped, and the page draws a swatch only for a color number. A color was
  written into the page's styles as it came.
- `POST /prices` refuses a `micros_per_kg` between 1 and 999, which was silently kept as a price
  of nothing, and one above 1,000,000,000,000. Zero is still taken, for a free filament. A brand,
  a product line and a material type are at most 100 characters with no control character.
- No line of a print weighs more than 100,000 g, whatever the printer, the slicer or Spool-Sync
  reported. A larger figure from Spool-Sync is read as not counted. A cost past any real one no
  longer overflows, which made `GET /summary` and `GET /status` fail for good.

### Changed

- `GET /export` answers a page of prints at a time, with `offset` and `limit` (500 at most, and
  by default). The heading row is on the first page only. A ledger whose export passed one
  mebibyte could not be exported at all: the server answered a failure with no body. The Export
  CSV button reads every page and saves one file, as before.
- `GET /jobs?open=only` answers only the prints on a bed, without counting the ledger.
- The line that says who a printer is printing for asks nothing for a printer with no print on
  its bed, and all the lines on a page share one `GET /jobs?open=only`: read when a line first
  needs it, once more five seconds after any printer's job number changed, and otherwise once a
  minute. A Printers page of fifty printers costs this extension three requests when it opens,
  not two for every printer.
- The event stream is read in windows of two seconds, not a fifth of a second. A print is entered
  up to two seconds later.
- A schema migration adds indexes for the reports and for `GET /status`. The first start after
  the upgrade takes a moment longer on a large ledger.

### Fixed

- The line that says who a printer is printing for, on the Printers page and on a printer's own
  page, asked the server again every time the page redrew a printer: many `GET /jobs` and
  `GET /people` requests a second for as long as the Printers page was open. The browser ran out
  of connections, and the server's log filled with "a module listed the people this server
  holds". The line now asks twice per print and printer, and for the people once a minute.
- While a printer printed, its filament count was written to the database about once a second.
  It is now written every 30 seconds. A restart in the middle of a print still loses nothing.
- `GET /people` read the server's list of people on every request, and every request wrote the
  caller to the database. The list is now read at most once a minute and a caller is written at
  most once in ten minutes, also when a page sends several requests at once.
- When a window of the event stream could not be applied, such as while the database refused a
  write, the extension subscribed again every second for as long as it failed, listing every
  printer twice and logging a warning each time. The wait now doubles up to 30 seconds.
- The place in the event stream was written to the database five times a second while any printer
  reported, changed or not. It is now written only when it changes.
- `GET /status` read every print and every line of the ledger to count what is left to do, each
  time the page opened. It now reads three small indexes.
- `GET /summary`, `GET /jobs` and `GET /export` for a period read every print the ledger holds.
  They now read the prints of the period.
- After the extension was configured a second time, two followers could run for a moment and
  both enter the same print's event. The first is now stopped before the second starts.
- With Spool-Sync, every print that used a spool read the whole list of spools again. The list is
  now kept for a minute.

## 0.1.0 - 2026-12-04

### Added

- Every print is entered in a ledger when it ends: what each tool consumed, measured by the
  tool's odometer where the printer reports one, else by the printer's total for the print.
- A print is attributed to the person the audit trail names, else to the printer's default
  owner, else to nobody. An administrator can reassign it, and every change is recorded.
- A price book: a price per kilogram by material type, brand, product name or exact material,
  the most specific match winning. The price is copied onto the print when it ends.
- The setting `currency` names the currency of every price, and `failed_print_policy` says who
  pays for a print that did not finish: `charge_user`, `overhead` or `review`.
- Accounting: a page with usage and cost by person, printer and material, the prints behind
  them, the price book, each printer's default owner, and a CSV export.
- `PUT /claims` lets another extension, such as a queue, say who a print it started is for, by
  job, by command, or for the next print on a printer.
- A print's filament can be named afterwards as a product of the price book, in the Prints view or
  with `PUT /jobs/{id}/lines/{line}/material`, which prices it again.
- A print whose printer measured nothing is entered from the slicer's estimate for the file, when
  the server sent the file to the printer.
- Prints still running are listed, with who started them.
- With the Access & Groups extension, a print is counted under its person's group: `GET /summary?by=group`,
  and `POST /groups/refresh` gives earlier prints a group.
- With the Spool-Sync extension, a print is entered from its count of what the print took off each
  spool, and priced by the spool's filament.
- A price names a filament by brand, product line, color and material type, or by a filament picked
  from Spool-Sync (`GET /filaments`). What was the "product name" of a price is now its color.
- The page says which material types have recorded filament and no price.
- A price is changed where it is listed. The old price is retired and stays on the prints it priced.
- A filament picked from Spool-Sync is listed with a swatch, the nearest plain color name and its
  color number, and a filament that already has a price is left out of the list.
- Routes for other extensions: `GET /summary`, `GET /jobs`, `GET /jobs/{id}`, `GET /export`,
  and one `recorded` event for each print entered.
