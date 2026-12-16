// Command usage-accounting is a module with both halves: this process, which
// keeps a ledger of what every print consumed and serves reports on it, and
// a browser bundle under ui/, which draws them.
//
// # What it does on its own
//
// Once configured, the process reads every printer and the host's event
// stream as itself, under the observe and view_audit permissions module.yaml
// asks for. internal/follow meters each tool of a printing machine, and when
// a print ends enters it in the ledger: what it consumed, at what price, who
// started it and who pays.
//
// # The routes
//
//	GET    /status                what the module runs on, and what is left to set up
//	GET    /summary               usage and cost grouped by person, printer or material
//	GET    /jobs                  one page of prints, newest first
//	GET    /jobs/{id}             one print, with the changes made to it
//	PATCH  /jobs/{id}             reassign a print, move its cost, resolve a review
//	PUT    /jobs/{id}/lines/{line}/material   say which filament a line consumed, and price it again
//	PUT    /claims                another extension says who a print belongs to
//	POST   /groups/refresh        give earlier prints the group their person is in now
//	GET    /export                the prints as CSV
//	GET    /filaments             the filaments the spool extension holds, to write a price for
//	GET    /prices                the price book
//	POST   /prices                add a price rule
//	PATCH  /prices/{id}           write the note of a price rule
//	DELETE /prices/{id}           retire a price rule
//	POST   /prices/apply          price the lines recorded before a price existed
//	GET    /printers              the printers, with each one's default owner
//	PUT    /printers/{id}/owner   set or clear a printer's default owner
//	GET    /people                the people the module knows
//
// Each path is relative to the mount. The host decides which person may call
// it and then makes the call: view_resource on the instance for a read,
// operate_resource for a write. Another extension's call arrives with no such
// check, so the routes decide that one themselves: it may read and it may
// PUT /claims, and nothing else. The handlers are in internal/routes.
//
// # Settings
//
// module.yaml declares every setting this module reads. The host merges the
// operator's config block over those defaults and sends the result on
// plugin.configure before the first request arrives. Nothing here reads an
// environment variable.
package main

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	// The two drivers the database may need. sdk/moduledb imports none.
	_ "github.com/lib/pq"
	_ "modernc.org/sqlite"

	"github.com/prusa3d/prusa-connect/sdk/accessapi"
	"github.com/prusa3d/prusa-connect/sdk/busapi"
	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
	"github.com/prusa3d/prusa-connect/sdk/extension"
	"github.com/prusa3d/prusa-connect/sdk/moduledb"
	"github.com/prusa3d/prusa-connect/sdk/routesapi"
	"github.com/prusa3d/prusa-connect/sdk/storageapi"
	"github.com/prusa3d/prusa-connect/sdk/wire"
	"github.com/prusa3d/prusa-connect/sdk/wirerpc"

	"github.com/hanzov69/pcl-usage-accounting/internal/charge"
	"github.com/hanzov69/pcl-usage-accounting/internal/energy"
	"github.com/hanzov69/pcl-usage-accounting/internal/follow"
	"github.com/hanzov69/pcl-usage-accounting/internal/groups"
	"github.com/hanzov69/pcl-usage-accounting/internal/hub"
	"github.com/hanzov69/pcl-usage-accounting/internal/ledger"
	"github.com/hanzov69/pcl-usage-accounting/internal/queue"
	"github.com/hanzov69/pcl-usage-accounting/internal/routes"
	"github.com/hanzov69/pcl-usage-accounting/internal/spools"
)

// manifestYAML is module.yaml, built into the binary. The host refuses a
// child whose name or version differs from the manifest it installed, so
// both are read from the manifest itself: raising `version` in module.yaml
// is the whole of a release.
//
//go:embed module.yaml
var manifestYAML []byte

//nolint:gochecknoglobals // read once from the embedded manifest.
var (
	name    = manifestScalar(manifestYAML, "name")
	release = extension.Version(manifestScalar(manifestYAML, "version"))
)

// manifestScalar is the value of a top-level `key: value` line of the
// manifest, without a trailing comment or quotes.
func manifestScalar(document []byte, key string) string {
	for line := range strings.SplitSeq(string(document), "\n") {
		value, found := strings.CutPrefix(line, key+":")
		if !found {
			continue
		}

		if comment := strings.Index(value, " #"); comment >= 0 {
			value = value[:comment]
		}

		return strings.Trim(strings.TrimSpace(value), `"'`)
	}

	return ""
}

// The defaults of the settings, the same words module.yaml publishes.
// TestTheManifestPublishesTheCodesDefaults holds them together.
const (
	defaultCurrency = "USD"
	defaultPolicy   = string(charge.PolicyChargeUser)
)

// recordedEndpoint is the event endpoint module.yaml declares for a print
// entered in the ledger.
const recordedEndpoint = "recorded"

// Settings is what an operator writes under this instance's config block.
type Settings struct {
	// Currency is the code every price is in, shown beside every cost.
	Currency string `json:"currency"`
	// FailedPrintPolicy is what happens to a print that did not finish.
	FailedPrintPolicy string `json:"failed_print_policy"`
	// CountElectricity is when the cost of a print's electricity, as the
	// power extension measured it, counts towards what the print cost.
	CountElectricity string `json:"count_electricity"`
}

var errPolicy = errors.New("failed_print_policy must be charge_user, overhead or review")

var errElectricity = errors.New("count_electricity must be matching, always or never")

// errNoDatabase refuses a start without a database grant: the module has
// nowhere to keep the ledger.
var errNoDatabase = errors.New("the operator granted this module no database. Approve its needs.database request")

// held is the settings this module is running on.
//
//nolint:gochecknoglobals // set on plugin.configure, read by the follower and the routes.
var held atomic.Pointer[follow.Settings]

func settings() follow.Settings {
	if current := held.Load(); current != nil {
		return *current
	}

	return follow.Settings{Currency: defaultCurrency, Policy: charge.Policy(defaultPolicy), Electricity: ledger.EnergyMatching}
}

//go:embed openapi.json
var openAPI []byte

//go:embed migrations/sqlite/* migrations/postgres/*
var migrations embed.FS

//nolint:gochecknoglobals // a fixed description of the embedded files.
var schema = moduledb.Schema{Migrations: migrations}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
		os.Exit(1)
	}
}

// run writes the handshake line and then serves frames until the host closes
// the channel.
func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	line, err := wire.Handshake{
		Protocol: wire.ProtocolMajor,
		MinMinor: wire.MinMinor,
		MaxMinor: wire.MaxMinor,
		Address:  wire.StdioAddress,
	}.Line()
	if err != nil {
		return fmt.Errorf("render the handshake: %w", err)
	}

	if _, err = os.Stdout.WriteString(line); err != nil {
		return fmt.Errorf("write the handshake: %w", err)
	}

	opened := &database{}
	defer opened.close()

	// The method set is filled after the session exists, because the
	// follower calls the host's device and bus doors on it.
	serves := wirerpc.Methods{}

	conn, err := wirerpc.NewConn(stdio{}, wirerpc.Options{Role: wirerpc.RoleChild, Methods: serves})
	if err != nil {
		return fmt.Errorf("build the session: %w", err)
	}

	maps.Copy(serves, methods(opened, conn))

	fmt.Fprintf(os.Stderr, "%s %s is serving on stdio as pid %d\n", name, release, os.Getpid())

	if err = conn.Serve(ctx); err != nil {
		return fmt.Errorf("serve: %w", err)
	}

	return nil
}

// methods is the lifecycle set every child answers, plus the one call that
// carries this module's own HTTP surface.
func methods(opened *database, conn *wirerpc.Conn) wirerpc.Methods {
	return wirerpc.Methods{
		wirerpc.MethodInfo: func(context.Context, wirerpc.Call) (any, error) {
			return routesapi.Describe(
				wirerpc.Info{
					Name:     name,
					Version:  release,
					Contract: wirerpc.Contract,
					Serves:   []wirerpc.Method{wirerpc.MethodConfigure},
				}, openAPI)
		},
		// The settings the host merged from module.yaml's defaults and this
		// instance's config block, and the database the operator granted. The
		// database is opened and migrated here, so the module reports ready
		// only on a schema it has applied.
		wirerpc.MethodConfigure: wirerpc.ConfigureReporting(
			func(ctx context.Context, sent Settings, grants wirerpc.Grants) (wirerpc.Configured, error) {
				running, err := read(sent)
				if err != nil {
					return wirerpc.Configured{}, err
				}

				if grants.Database == nil {
					return wirerpc.Configured{}, errNoDatabase
				}

				db, report, err := moduledb.Open(ctx, *grants.Database, schema)
				if err != nil {
					// The cause first: the host shows this line where it may
					// be cut short. The grant's String leaves the password out.
					return wirerpc.Configured{}, fmt.Errorf("%w (the database is %s)", err, grants.Database)
				}

				held.Store(&running)

				log := slog.New(slog.NewTextHandler(os.Stderr, nil))
				store := ledger.New(db, time.Now)
				bus := busapi.NewClient(conn)
				// The groups extension is asked through the host. Without it,
				// or without the operator's approval of the call, every person
				// reads as in no group.
				groupOf := groups.Via(routesapi.NewClient(conn), func(ctx context.Context, subject, why string) {
					log.WarnContext(ctx, "the group of a person could not be read", "subject", subject, "why", why)
				})

				// The spool extension, asked through the host. Where it is
				// not installed every question answers "not there" and prints
				// are entered from this module's own count.
				// Each reason is said once: a server without the extension
				// would otherwise say so at the end of every print.
				var said sync.Map

				spoolsOf := spools.New(routesapi.NewClient(conn), func(ctx context.Context, what, why string) {
					if _, already := said.LoadOrStore(why, true); !already {
						log.WarnContext(ctx, "the spool extension did not answer, so prints are entered from this module's own count",
							"route", what, "why", why)
					}
				})

				// The other extensions this module works with, each asked the
				// same way and each as optional. A reason one gives for not
				// answering is said once.
				quiet := func(who, without string) func(ctx context.Context, what, why string) {
					return func(ctx context.Context, what, why string) {
						if _, already := said.LoadOrStore(who+": "+why, true); !already {
							log.InfoContext(ctx, "the "+who+" did not answer, so "+without, "route", what, "why", why)
						}
					}
				}

				// Prusa's Materials names the filament on each tool and counts
				// nothing, so it is asked after the spool extension and only
				// about the tools that one did not speak for.
				materialsOf := spools.NewMaterials(routesapi.NewClient(conn),
					quiet("materials extension", "prints are entered without the filament it has on the tool"))

				// Filament hub knows a print's spool a while after the print
				// ended, so it is asked then, and only names the lines nobody
				// named.
				hubOf := hub.New(routesapi.NewClient(conn),
					quiet("filament hub", "prints are entered without the spool it books them on"))

				// Prusa's Print queue says who queued a print that the audit
				// trail names no person for.
				queueOf := queue.New(routesapi.NewClient(conn),
					quiet("queue extension", "a print it started is attributed without it"))

				// The power extension says what a print drew at the plug.
				powerOf := energy.New(routesapi.NewClient(conn), func(ctx context.Context, what, why string) {
					if _, already := said.LoadOrStore("power: "+why, true); !already {
						log.InfoContext(ctx, "the power extension did not answer, so prints are entered without their electricity",
							"route", what, "why", why)
					}
				})

				follower := follow.NewWithSpools(deviceapi.NewClient(conn),
					func(ctx context.Context, p busapi.SubscribeParams, onWindow func(busapi.Window) error) error {
						return busapi.Subscribe(ctx, conn, p, onWindow)
					},
					store, settings, groupOf, storageapi.NewClient(conn), spoolsOf,
					// A module is silent until an operator says what it may
					// publish, so a refused emission is not a failure: the
					// print is in the ledger either way.
					func(ctx context.Context, r follow.Recorded) {
						if emitErr := bus.Emit(ctx, recordedEndpoint, r.JobID, r); emitErr != nil {
							log.DebugContext(ctx, "the print was not announced", "job", r.JobID, "error", emitErr)
						}
					}, log).WithPower(powerOf).WithQueue(queueOf).AlsoSpools(materialsOf).AlsoLate(hubOf)

				opened.swap(db,
					routes.New(store, follower, accessapi.NewClient(conn), settings, groupOf, accessapi.NewClient(conn), log).
						WithFilaments(spoolsOf, materialsOf).WithFleet(deviceapi.NewClient(conn)),
					follower.Run)

				fmt.Fprintf(os.Stderr, "%s keeps its ledger in %s at schema version %d\n",
					name, grants.Database, report.Version)

				return wirerpc.Configured{Database: report.State()}, nil
			}),
		wirerpc.MethodShutdown: func(context.Context, wirerpc.Call) (any, error) {
			fmt.Fprintf(os.Stderr, "%s was asked to stop\n", name)

			opened.close()

			return nil, nil
		},
		routesapi.MethodServe: routesapi.Serve(opened),
	}
}

// read checks what the operator sent and fills what they left out.
func read(sent Settings) (follow.Settings, error) {
	out := follow.Settings{
		Currency: strings.ToUpper(strings.TrimSpace(sent.Currency)),
		Policy:   charge.Policy(strings.TrimSpace(sent.FailedPrintPolicy)),
	}

	if out.Currency == "" {
		out.Currency = defaultCurrency
	}

	if out.Policy == "" {
		out.Policy = charge.Policy(defaultPolicy)
	}

	out.Electricity = ledger.EnergyMode(strings.ToLower(strings.TrimSpace(sent.CountElectricity)))
	if out.Electricity == "" {
		out.Electricity = ledger.EnergyMatching
	}

	if !out.Electricity.Valid() {
		return follow.Settings{}, fmt.Errorf("%w, and it is %q", errElectricity, sent.CountElectricity)
	}

	if !out.Policy.Valid() {
		return follow.Settings{}, fmt.Errorf("%w, and it is %q", errPolicy, sent.FailedPrintPolicy)
	}

	return out, nil
}

// database is the handle plugin.configure opened, the routes it serves, and
// the follower that runs beside them. A second configure replaces them all:
// the follower still at work on the old handle is stopped before the new one
// starts, so two never write the ledger at once, and before its handle is
// closed.
type database struct {
	// swapping holds one swap at a time, from the old runners' stop to the
	// new ones' start.
	swapping sync.Mutex

	mu     sync.Mutex
	db     *sql.DB
	served http.Handler
	// stopRunning stops the runners and waits for them to end.
	stopRunning func()
}

func (d *database) swap(next *sql.DB, served http.Handler, runners ...func(context.Context)) {
	d.swapping.Lock()
	defer d.swapping.Unlock()

	// Requests are answered from the new handle from here on. The old
	// runners are stopped and waited for before the new ones begin.
	d.mu.Lock()
	old, oldRunning := d.db, d.stopRunning
	d.db, d.served, d.stopRunning = next, served, nil
	d.mu.Unlock()

	if oldRunning != nil {
		oldRunning()
	}

	if old != nil {
		_ = old.Close()
	}

	if len(runners) == 0 {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())

	var running sync.WaitGroup

	for _, run := range runners {
		running.Go(func() { run(ctx) })
	}

	d.mu.Lock()
	d.stopRunning = func() { cancel(); running.Wait() }
	d.mu.Unlock()
}

func (d *database) close() { d.swap(nil, nil) }

// ServeHTTP hands the request to the routes on the open database.
func (d *database) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	served := d.served
	d.mu.Unlock()

	if served == nil {
		served = routes.Unconfigured
	}

	served.ServeHTTP(w, r)
}

// stdio is the pair the host handed over. Close shuts the reading half, which
// is what ends a session whose host has gone quiet.
type stdio struct{}

func (stdio) Read(p []byte) (int, error)  { return os.Stdin.Read(p) }
func (stdio) Write(p []byte) (int, error) { return os.Stdout.Write(p) }
func (stdio) Close() error                { return os.Stdin.Close() }
