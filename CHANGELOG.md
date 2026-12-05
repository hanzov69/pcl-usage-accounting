# Changelog

What an operator sees change when they upgrade this module, newest release
first. `version:` in `module.yaml` is the newest heading below.

Write the entry in the same change as the code. One bullet per behaviour a
person outside this repository can observe: a route, a setting, a screen, a
refusal. Name the route and the setting key, never a function or a file.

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
