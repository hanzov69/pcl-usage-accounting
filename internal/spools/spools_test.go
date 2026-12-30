package spools_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/routesapi"

	"github.com/hanzov69/pcl-usage-accounting/internal/spools"
)

// extension is the spool extension, answering from a table of bodies by
// path and query.
type extension struct {
	bodies map[string]string
	asked  []string
	err    error
}

func (e *extension) Call(_ context.Context, p routesapi.CallParams) (routesapi.Response, error) {
	if e.err != nil {
		return routesapi.Response{}, e.err
	}

	if p.Module != spools.Module || p.Method != http.MethodGet || p.Principal != "" {
		return routesapi.Response{Status: http.StatusBadRequest}, nil
	}

	key := p.Path
	if p.Query != "" {
		key += "?" + p.Query
	}

	e.asked = append(e.asked, key)

	for prefix, body := range e.bodies {
		if strings.HasPrefix(key, prefix) {
			return routesapi.Response{Status: http.StatusOK, Body: []byte(body)}, nil
		}
	}

	return routesapi.Response{Status: http.StatusNotFound}, nil
}

func TestWhatAPrintTookIsReadWithEachSpoolsFilament(t *testing.T) {
	e := &extension{bodies: map[string]string{
		"/jobs/j-1/usage": `{"job_id":"j-1","grams":12.5,"spools":[
			{"tool":"0","spool_id":"s-1","name":"PETG","brand":"Polymaker","material":"PETG","color_rgba":"#F8FAF8","grams":10},
			{"tool":"1","spool_id":"s-gone","name":"","brand":"","material":"PLA","color_rgba":"","grams":2.5},
			{"tool":"2","spool_id":"s-2","name":"PLA","brand":"Overture","material":"PLA","color_rgba":"#000000","grams":0}]}`,
		"/spools?limit=100&offset=0":   `{"spools":[{"id":"s-1","material_uuid":"f-1"}],"total":2,"next":100}`,
		"/spools?limit=100&offset=100": `{"spools":[{"id":"s-2","material_uuid":"f-2"}],"total":2,"next":null}`,
	}}

	uses, ok := spools.New(e, nil).Usage(context.Background(), spools.Print{JobID: "j-1"})
	if !ok || len(uses) != 2 {
		t.Fatalf("the uses read %+v, %v; want the two that took filament", uses, ok)
	}

	if u := uses[0]; u.Tool != "0" || u.SpoolID != "s-1" || u.Brand != "Polymaker" || u.Grams != 10 || u.MaterialUUID != "f-1" {
		t.Errorf("the first use reads %+v", u)
	}

	// A spool deleted since has no filament to name.
	if u := uses[1]; u.SpoolID != "s-gone" || u.MaterialUUID != "" || u.Material != "PLA" {
		t.Errorf("the use of a deleted spool reads %+v", u)
	}
}

func TestAPrintNothingWasCountedForAsksNoFurther(t *testing.T) {
	e := &extension{bodies: map[string]string{"/jobs/j-2/usage": `{"job_id":"j-2","grams":0,"spools":[]}`}}

	uses, ok := spools.New(e, nil).Usage(context.Background(), spools.Print{JobID: "j-2"})
	if !ok || len(uses) != 0 || len(e.asked) != 1 {
		t.Fatalf("got %+v, %v after asking %v", uses, ok, e.asked)
	}
}

func TestAnExtensionThatIsNotThereIsNoFailure(t *testing.T) {
	var warned []string

	c := spools.New(&extension{err: routesapi.ErrCallUnavailable}, func(_ context.Context, what, _ string) {
		warned = append(warned, what)
	})

	if uses, ok := c.Usage(context.Background(), spools.Print{JobID: "j-1"}); ok || uses != nil {
		t.Errorf("an absent extension answered %+v, %v", uses, ok)
	}

	if filaments, ok := c.Filaments(context.Background()); ok || filaments != nil {
		t.Errorf("an absent extension listed %+v, %v", filaments, ok)
	}

	if len(warned) != 2 {
		t.Errorf("the absence was said %d times, want once a question", len(warned))
	}
}

func TestTheFilamentsInStockAreListed(t *testing.T) {
	e := &extension{bodies: map[string]string{
		"/materials?in_stock=true&limit=100&offset=0": `{"rows":[
			{"uuid":"f-1","name":"PETG","brand_name":"Polymaker","type":"PETG","color_rgba":"#F8FAF8"}],"total":1,"next":null,"stock_g":800,"stock_spools":1}`,
	}}

	filaments, ok := spools.New(e, nil).Filaments(context.Background())
	if !ok || len(filaments) != 1 || filaments[0].UUID != "f-1" || filaments[0].Brand != "Polymaker" ||
		filaments[0].Name != "PETG" || filaments[0].Type != "PETG" || filaments[0].ColorRGBA != "#F8FAF8" {
		t.Fatalf("the filaments read %+v, %v", filaments, ok)
	}
}

// TestTheSpoolsAreReadOnceAMinute: a farm ends many prints in a minute, and
// each used to read every spool the extension holds.
func TestTheSpoolsAreReadOnceAMinute(t *testing.T) {
	e := &extension{bodies: map[string]string{
		"/jobs/":                     `{"spools":[{"tool":"0","spool_id":"s-1","material":"PETG","grams":10}]}`,
		"/spools?limit=100&offset=0": `{"spools":[{"id":"s-1","material_uuid":"f-1"}],"next":null}`,
	}}

	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

	c := spools.New(e, nil)
	c.SetClock(func() time.Time { return now })

	listings := func() int {
		n := 0

		for _, asked := range e.asked {
			if strings.HasPrefix(asked, "/spools") {
				n++
			}
		}

		return n
	}

	for _, job := range []string{"j-1", "j-2", "j-3"} {
		if uses, ok := c.Usage(context.Background(), spools.Print{JobID: job}); !ok || len(uses) != 1 || uses[0].MaterialUUID != "f-1" {
			t.Fatalf("the uses of %s read %+v, %v", job, uses, ok)
		}
	}

	if listings() != 1 {
		t.Fatalf("three prints read the spools %d times, want once", listings())
	}

	now = now.Add(61 * time.Second)

	if _, ok := c.Usage(context.Background(), spools.Print{JobID: "j-4"}); !ok || listings() != 2 {
		t.Errorf("a minute later the spools were read %d times in all, want twice", listings())
	}
}

// TestWhatTheSpoolExtensionSaysIsHeldToAShape: a weight no print can have is
// not counted, and a color that is neither a number nor a plain name is
// dropped, since it is drawn as a swatch and written into the export.
func TestWhatTheSpoolExtensionSaysIsHeldToAShape(t *testing.T) {
	e := &extension{bodies: map[string]string{
		"/jobs/j-1/usage": `{"spools":[
			{"tool":"0","spool_id":"s-1","material":"PETG","color_rgba":"red;background:url(//evil)","grams":10},
			{"tool":"1","spool_id":"s-2","material":"PLA","color_rgba":"#000000","grams":100000.5}]}`,
		// A filament id is kept on the print's line, so it is cleaned and
		// cut like every other text: a NUL in one would stop a Postgres
		// ledger from entering the print.
		"/spools":    `{"spools":[{"id":"s-1","material_uuid":"f\u0000-1` + strings.Repeat("x", 4000) + `"}],"next":null}`,
		"/materials": `{"rows":[{"uuid":"f-1","name":"PETG","brand_name":"X","type":"PETG","color_rgba":"=1+1"}],"next":null}`,
	}}

	c := spools.New(e, nil)

	uses, ok := c.Usage(context.Background(), spools.Print{JobID: "j-1"})
	if !ok || len(uses) != 1 || uses[0].Tool != "0" || uses[0].ColorRGBA != "" || uses[0].Grams != 10 {
		t.Errorf("the uses read %+v, %v", uses, ok)
	}

	if id := uses[0].MaterialUUID; !strings.HasPrefix(id, "f-1x") || strings.ContainsRune(id, 0) || len(id) > 512 {
		t.Errorf("the filament id is kept as %d bytes: %.20q", len(id), id)
	}

	if filaments, _ := c.Filaments(context.Background()); len(filaments) != 1 || filaments[0].ColorRGBA != "" {
		t.Errorf("the filaments read %+v", filaments)
	}
}
