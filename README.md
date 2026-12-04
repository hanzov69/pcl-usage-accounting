# Usage Accounting for Prusa Connect

An extension for the local-first [Prusa Connect](https://github.com/prusa3d/prusa-connect) server
that keeps a ledger of the filament every print consumed, who printed it and what it cost, and
reports usage and cost per person, printer and material.

Status: pre-release, built and tested against Prusa Connect `0.1.0-beta.3`. Not yet on the
marketplace.

## What it does

- **Measures** each print per tool from the printer's odometers. A printer that reports only one
  total for the print has it split between the tools by the slicer's figures, and a printer that
  measures nothing is entered from the slicer's estimate. Every line records how it was measured.
- **Attributes** each print to the person who started it, read from the server's audit trail. A
  print nobody is named for goes to the printer's default owner, or is left unassigned. An
  administrator can reassign a print, and each change is kept.
- **Works with Spool-Sync.** Where the Spool-Sync extension is installed, a print's lines come from
  its count of what the print took off each spool, with the spool's brand, product line and color
  copied onto the line. This extension keeps no spools and no filaments of its own. A tool
  Spool-Sync counted nothing for, and a server without it, are entered from this extension's own
  measurement.
- **Prices** filament from a price book. A price is written for a filament picked from Spool-Sync
  and matched by that filament's id, or by brand, product line, color and material type where
  there is no Spool-Sync. A price for a material type alone covers everything else of that type.
  The most specific match wins, and a print keeps the price it had when it ended.
- **Names the filament.** A printer reports only the material type. In the Prints view a print's
  filament can be set afterwards to a product of the price book, which prices it again and records
  the change.
- **Groups.** With the Access & Groups extension installed, each print is counted under the group
  its person was in when it ended.
- **Reports** usage and cost by person, group, printer and material over a period, with a CSV
  export. Prints still running are listed with who started them.

## Who sees what

- **Everybody who can open the page sees their own prints and costs**, and nobody else's: the
  summary, the prints and the export are all narrowed to them.
- **A person who may operate the extension sees everything** and is the one who keeps the price
  book, reassigns prints and sets default owners.
- To open the page at all a person needs the Viewer role on extensions, or on the whole server.
  The Access & Groups extension sets that per person or per group, as "Extensions".

## Setting it up

1. Install it and approve what it asks for. It needs a database of its own.
2. **Grant it the audit trail.** The install cannot grant `view_audit`. Until an administrator
   gives the module (`sink:usage-accounting`) the manager role on the printers, or on the
   organization, no print is attributed to the person who started it.
3. Open **Accounting → Prices** and add at least one price. Prints recorded before a price
   existed can be priced afterwards from the banner on the page.
4. Optionally set a default owner on printers people start prints at by hand.

Settings (`resources.sink.usage-accounting.config`):

| key | default | meaning |
| --- | --- | --- |
| `currency` | `USD` | the currency code of every price and cost |
| `failed_print_policy` | `charge_user` | who pays for a print that did not finish: `charge_user`, `overhead`, or `review` (charge the person and hold for an administrator) |

## Known limits

- A price for a filament applies only to prints whose line names that filament. Write a price for
  each material type alone as well. The page says which types have recorded filament and no price.
- Spool-Sync passes a filament's color as #RRGGBB and not as a name, so a line and a price taken
  from it show a swatch.
- Seen on Prusa Connect 0.1.0-beta.2 and 0.1.0-beta.3: after installing or upgrading this extension
  beside Access & Groups or Spool-Sync, its calls to them may be refused until the server itself
  is restarted. The log says "did not name ... under calls" or "serves no method routes.call".
- A print started by another extension, such as a queue, is attributed to that extension unless
  it tells this one who the print is for (see below). It can be reassigned by hand afterwards.
- A printer that measures nothing, such as one that reports neither odometers nor a print total,
  has its prints entered from the slicer's estimate, scaled by progress for a print that did not
  finish. That works only for a file the server sent to the printer. A file already on the printer,
  or put there some other way, is entered with unknown usage.
- If this extension is not running when a print starts, the filament fed before it came back is
  not counted.
- Groups are held by the Access & Groups extension (`pcl-access-groups`). Without it there is no
  report by group.

## For other extensions

The id is `com.github.aux.hanzov69.pcl-usage-accounting`. List it under `calls:` and `suggest:` in
your `module.yaml`, then use `routes.call`.

- **Say who a print is for.** An extension that starts prints for people, such as a queue, is
  what the audit trail names. `PUT /claims` with `{"subject": "user:ana"}` and exactly one of
  `job_id`, `command_id` or `device_id` names the person instead. `device_id` claims the next
  print on that printer, which is the one to use before `device.print`, when no id exists yet. A
  print that already ended is reassigned at once; otherwise the claim waits for it. A claim never
  overrides a person the audit trail named or one an administrator assigned.
- **Read usage and cost.** `GET /summary`, `GET /jobs` and `GET /jobs/{id}` answer the ledger.
  `openapi.json` describes every route.
- **Follow the ledger.** One `recorded` event is published per print entered, with the person,
  the grams and the cost, once the operator has allowed the module to publish.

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
| `internal/routes` | the HTTP routes and every error code |
| `migrations/` | the schema, per engine |
| `ui/` | the page; `client/` the typed client generated from `openapi.json` |

## License

OCL v1.1 + Micro v1 + NoSaaS v1 + SWAtt v1, the license of Prusa Connect. See `LICENSE`.
