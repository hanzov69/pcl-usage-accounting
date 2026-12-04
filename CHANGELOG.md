# Changelog

What an operator sees change when they upgrade this module, newest release
first. `version:` in `module.yaml` is the newest heading below.

Write the entry in the same change as the code. One bullet per behaviour a
person outside this repository can observe: a route, a setting, a screen, a
refusal. Name the route and the setting key, never a function or a file.

## 0.1.0 - unreleased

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
