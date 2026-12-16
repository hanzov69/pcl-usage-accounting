package hub_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/routesapi"

	"github.com/hanzov69/pcl-usage-accounting/internal/hub"
	"github.com/hanzov69/pcl-usage-accounting/internal/spools"
)

// extension is Filament hub: what it answers for each path, and the paths
// it was asked.
type extension struct {
	answers map[string]string
	status  map[string]int
	err     error
	asked   []string
}

func (e *extension) Call(_ context.Context, params routesapi.CallParams) (routesapi.Response, error) {
	e.asked = append(e.asked, params.Path+"?"+params.Query)

	if e.err != nil {
		return routesapi.Response{}, e.err
	}

	if status, ok := e.status[params.Path]; ok {
		return routesapi.Response{Status: status}, nil
	}

	return routesapi.Response{Status: http.StatusOK, Body: []byte(e.answers[params.Path])}, nil
}

const stock = `{"spools":[
	{"id":7,"label":"Prusament PLA Galaxy Black","material":"PLA","colour":"101014","vendor":"Prusament","filament":"Galaxy Black","remaining_g":412.5},
	{"id":9,"label":"Polymaker PETG","material":"PETG","colour":"#F8FAF8FF","vendor":"Polymaker","filament":"PolyLite PETG"},
	{"id":11,"material":"PLA","colour":"ff0000,00ff00","vendor":"Rainbow","filament":"Dual"}
]}`

func TestTheSpoolsOfAPrintAreReadFromItsBookings(t *testing.T) {
	t.Parallel()

	held := &extension{answers: map[string]string{
		"/bookings": `{"bookings":[
			{"id":"j-2-0","job_id":"j-2","device":"p1","state":"sent","spool_id":9,"length_mm":10},
			{"id":"j-1-0","job_id":"j-1","device":"p1","state":"sent","spool_id":7,"length_mm":3000.4,"key":"opentag:abc"},
			{"id":"j-1-1","job_id":"j-1","device":"p1","state":"shadow","spool_id":11,"length_mm":250,"tool":"2"},
			{"id":"j-1-2","job_id":"j-1","device":"p1","state":"unmatched","length_mm":40},
			{"id":"j-1-3","job_id":"j-1","device":"p1","state":"sent","spool_id":404,"length_mm":5},
			{"id":"j-1-9","job_id":"j-1","device":"other","state":"sent","spool_id":9,"length_mm":1}
		]}`,
		"/spools": stock,
	}}

	client := hub.New(held, nil)

	uses, final, asked := client.Named(context.Background(), spools.Print{JobID: "j-1", DeviceID: "p1"})
	if !asked || !final || len(uses) != 3 {
		t.Fatalf("the print reads %+v, final %v, asked %v", uses, final, asked)
	}

	// A length booking of a tagged spool: no tool, no weight, the spool's
	// filament, and Spoolman's color written as this module keeps one.
	if u := uses[0]; u.Tool != "" || u.SpoolID != "7" || u.Brand != "Prusament" || u.Name != "Galaxy Black" ||
		u.Material != "PLA" || u.ColorRGBA != "#101014" || u.LengthMM != 3000.4 || u.Grams != 0 || u.Source != hub.Source {
		t.Errorf("the first booking reads %+v", u)
	}

	// A tray's booking names its tool. A color that is two is none.
	if u := uses[1]; u.Tool != "2" || u.SpoolID != "11" || u.Brand != "Rainbow" || u.ColorRGBA != "" {
		t.Errorf("the tray's booking reads %+v", u)
	}

	// A spool Spoolman no longer lists is still named by its id.
	if u := uses[2]; u.SpoolID != "404" || u.Brand != "" || u.Name != "" {
		t.Errorf("the booking of a spool that is gone reads %+v", u)
	}

	if len(held.asked) != 2 || held.asked[0] != "/bookings?limit=500" {
		t.Errorf("the extension was asked %v", held.asked)
	}

	// The spools are kept for a minute, and read again after it.
	now := time.Now()
	client.SetClock(func() time.Time { return now })

	client.Named(context.Background(), spools.Print{JobID: "j-2"})

	if len(held.asked) != 3 {
		t.Errorf("the spools were read again within the minute: %v", held.asked)
	}

	client.SetClock(func() time.Time { return now.Add(2 * time.Minute) })
	client.Named(context.Background(), spools.Print{JobID: "j-2"})

	if len(held.asked) != 5 {
		t.Errorf("the spools were not read again after the minute: %v", held.asked)
	}
}

func TestWhetherThereIsMoreToWaitFor(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		bookings string
		uses     int
		final    bool
	}{
		{name: "not counted yet", bookings: `{"job_id":"other","state":"sent","spool_id":7}`},
		{name: "no bookings at all", bookings: ``},
		{name: "still being matched", bookings: `{"job_id":"j","state":"pending"}`},
		{name: "being sent", bookings: `{"job_id":"j","state":"sending"}`},
		{name: "one sent, one still pending", bookings: `{"job_id":"j","state":"sent","spool_id":7},{"job_id":"j","state":"pending"}`, uses: 1},
		{name: "untagged filament only", bookings: `{"job_id":"j","state":"unmatched"}`, final: true},
		{name: "all done", bookings: `{"job_id":"j","state":"sent","spool_id":7},{"job_id":"j","state":"unmatched"}`, uses: 1, final: true},
		{name: "a state this module does not know", bookings: `{"job_id":"j","state":"queued"}`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			held := &extension{answers: map[string]string{"/bookings": `{"bookings":[` + test.bookings + `]}`, "/spools": stock}}

			uses, final, asked := hub.New(held, nil).Named(context.Background(), spools.Print{JobID: "j"})
			if !asked || len(uses) != test.uses || final != test.final {
				t.Errorf("Named = %d uses, final %v, asked %v, want %d, %v", len(uses), final, asked, test.uses, test.final)
			}
		})
	}
}

func TestAHubThatCannotSay(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	// Not installed: not asked, and nothing to wait for.
	gone := &extension{err: routesapi.ErrCallUnavailable}
	if uses, final, asked := hub.New(gone, nil).Named(ctx, spools.Print{JobID: "j"}); uses != nil || !final || asked {
		t.Errorf("an absent hub answered %v, final %v, asked %v", uses, final, asked)
	}

	// Spoolman is down, so the spools cannot be listed: the spool's id is
	// kept, and its names are not.
	half := &extension{
		answers: map[string]string{"/bookings": `{"bookings":[{"job_id":"j","state":"sent","spool_id":7}]}`},
		status:  map[string]int{"/spools": http.StatusBadGateway},
	}

	uses, final, asked := hub.New(half, nil).Named(ctx, spools.Print{JobID: "j"})
	if !asked || !final || len(uses) != 1 || uses[0].SpoolID != "7" || uses[0].Brand != "" {
		t.Errorf("with Spoolman down the print reads %+v, final %v, asked %v", uses, final, asked)
	}

	// A print with no id is asked of nobody.
	nobody := &extension{}
	if _, _, asked = hub.New(nobody, nil).Named(ctx, spools.Print{}); asked || len(nobody.asked) != 0 {
		t.Errorf("a print with no id was asked for: %v", nobody.asked)
	}
}

// TestTheSpoolsAreListedAsFilamentsToPrice: each spool is a filament a price
// is linked to by the spool's id, in the order of the ids.
func TestTheSpoolsAreListedAsFilamentsToPrice(t *testing.T) {
	ext := &extension{answers: map[string]string{"/spools": stock}}
	client := hub.New(ext, nil)

	if client.Source() != "filament-hub" {
		t.Errorf("the source reads %q", client.Source())
	}

	got, there := client.Filaments(context.Background())
	if !there || len(got) != 3 {
		t.Fatalf("the filaments read %+v, %v", got, there)
	}

	want := spools.Filament{UUID: "7", SpoolID: "7", Brand: "Prusament", Name: "Galaxy Black", Type: "PLA", ColorRGBA: "#101014"}
	if got[0] != want {
		t.Errorf("the first reads %+v, want %+v", got[0], want)
	}

	// A color that is no color is none, and the spool is still listed.
	if got[1].UUID != "9" || got[1].ColorRGBA != "#F8FAF8FF" || got[2].UUID != "11" || got[2].ColorRGBA != "" {
		t.Errorf("the rest read %+v", got[1:])
	}

	// A spool of a print carries the same id, so its line finds the price.
	ext.answers["/bookings"] = `{"bookings":[{"job_id":"j1","device":"p1","tool":"0","length_mm":100,"state":"sent","spool_id":7}]}`

	uses, _, asked := client.Named(context.Background(), spools.Print{JobID: "j1", DeviceID: "p1"})
	if !asked || len(uses) != 1 || uses[0].MaterialUUID != got[0].UUID || uses[0].Source != client.Source() {
		t.Errorf("the print's spool reads %+v", uses)
	}

	// Where the extension is not there, there is nothing to list.
	if _, there = hub.New(&extension{status: map[string]int{"/spools": http.StatusNotFound}}, nil).Filaments(context.Background()); there {
		t.Error("an extension that is not installed listed filaments")
	}
}
