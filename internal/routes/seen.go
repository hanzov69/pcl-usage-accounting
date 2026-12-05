package routes

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/accessapi"
	"github.com/prusa3d/prusa-connect/sdk/deviceapi"

	"github.com/hanzov69/pcl-usage-accounting/internal/ledger"
)

// Which printers a caller is shown.
//
// The host decides who may call a route. It does not decide which printers
// the answer is about, and a person who operates the module may be one the
// server shows only some printers. So every read is drawn from the printers
// the server itself lists for the caller, asked with the caller as the
// principal: the host's authorization answers, and not a rule of this
// module's own.

// Fleet is the host's listing of printers, as deviceapi.Client serves it.
// With a principal it answers the printers that caller may see, and with
// none the printers the module itself follows.
type Fleet interface {
	List(ctx context.Context, params deviceapi.ListParams) (deviceapi.Page, error)
}

// The question that tells an administrator: whether the person may configure
// the extensions, which an admin of the server may.
const actionConfigure = "configure_resource"

// seenFor is how long the host's answer about one caller is used. A page
// asks several routes at once, and the line on every printer's card asks
// again each minute.
const seenFor = 30 * time.Second

// mostSeen is how many callers' answers are kept at once.
const mostSeen = 1000

// sight is what the host said about one caller.
type sight struct {
	// devices is the printers the server lists for the caller.
	devices []string
	// fleet is every printer the module follows.
	fleet []string
	// admin says the caller may configure the extensions.
	admin bool
	until time.Time
}

// sights keeps the host's answers for a while.
type sights struct {
	mu   sync.Mutex
	kept map[string]sight
}

func (s *sights) get(who string, now time.Time) (sight, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	held, ok := s.kept[who]

	return held, ok && now.Before(held.until)
}

func (s *sights) put(who string, held sight, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.kept == nil {
		s.kept = map[string]sight{}
	}

	for other, old := range s.kept {
		if !now.Before(old.until) {
			delete(s.kept, other)
		}
	}

	if len(s.kept) >= mostSeen {
		clear(s.kept)
	}

	s.kept[who] = held
}

// listed reads every printer the host lists for a principal, a page at a
// time.
func listed(ctx context.Context, fleet Fleet, principal string) ([]string, error) {
	ids := []string{}

	for offset := 0; ; {
		page, err := fleet.List(ctx, deviceapi.ListParams{
			Principal: principal, Limit: deviceapi.MaxPageLimit, Offset: offset,
		})
		if err != nil {
			return nil, err
		}

		for _, d := range page.Items {
			ids = append(ids, d.ID)
		}

		offset += len(page.Items)
		if len(page.Items) == 0 || offset >= page.Total {
			return ids, nil
		}
	}
}

// look asks the host what the caller is shown.
func (rt *Routes) look(ctx context.Context, who string) (sight, error) {
	now := time.Now()

	if held, fresh := rt.sights.get(who, now); fresh {
		return held, nil
	}

	devices, err := listed(ctx, rt.fleet, who)
	if err != nil {
		return sight{}, err
	}

	fleet, err := listed(ctx, rt.fleet, "")
	if err != nil {
		return sight{}, err
	}

	held := sight{devices: devices, fleet: fleet, until: now.Add(seenFor)}

	// Only a person can be an administrator. When the host cannot say, the
	// caller is not one.
	if rt.access != nil && strings.HasPrefix(who, personPrefix) {
		decision, checkErr := rt.access.Check(ctx, accessapi.CheckParams{
			Subject: who, Action: actionConfigure, ObjectType: objectKind, ObjectID: kindSink,
		})
		held.admin = checkErr == nil && decision.Allowed
	}

	rt.sights.put(who, held, now)

	return held, nil
}

// seen answers the printers the caller's reads are drawn from, and nil for
// routes with no host behind them, which is a test.
//
// A print on a printer the server no longer has is on no list the host can
// answer. It is shown to the person it is attributed to, whose own it is,
// and otherwise only to an administrator. own says the caller sees only
// their own prints.
func (rt *Routes) seen(r *http.Request, own bool) (*ledger.Seen, error) {
	if rt.fleet == nil {
		return nil, nil //nolint:nilnil // nil is the answer: nothing is narrowed.
	}

	who := rt.who(r)
	if who == "" {
		return &ledger.Seen{}, nil
	}

	held, err := rt.look(r.Context(), who)
	if err != nil {
		return nil, err
	}

	gone := held.admin || (own && strings.HasPrefix(who, personPrefix))

	return &ledger.Seen{Devices: held.devices, Gone: gone, Fleet: held.fleet}, nil
}

// administrator says the caller may configure the extensions, which is who
// may change what a print already cost and who is told everybody. Routes
// with no host behind them, which is a test, have no such question to ask.
func (rt *Routes) administrator(r *http.Request) bool {
	if rt.access == nil {
		return true
	}

	who := rt.who(r)
	if !strings.HasPrefix(who, personPrefix) {
		return false
	}

	if rt.fleet != nil {
		held, err := rt.look(r.Context(), who)

		return err == nil && held.admin
	}

	decision, err := rt.access.Check(r.Context(), accessapi.CheckParams{
		Subject: who, Action: actionConfigure, ObjectType: objectKind, ObjectID: kindSink,
	})

	return err == nil && decision.Allowed
}

// unseen answers a read the host could not say the printers for. Nothing is
// shown, and the caller is told to ask again.
func (rt *Routes) unseen(w http.ResponseWriter, r *http.Request, err error) {
	rt.log.WarnContext(r.Context(), "the host could not say which printers the caller may see",
		"path", r.URL.Path, "error", err)
	refuse(w, r, AccessUnknown.New("the server could not say which printers you may see"))
}
