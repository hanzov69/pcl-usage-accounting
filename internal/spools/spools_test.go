package spools_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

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

	uses, ok := spools.New(e, nil).Usage(context.Background(), "j-1")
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

	uses, ok := spools.New(e, nil).Usage(context.Background(), "j-2")
	if !ok || len(uses) != 0 || len(e.asked) != 1 {
		t.Fatalf("got %+v, %v after asking %v", uses, ok, e.asked)
	}
}

func TestAnExtensionThatIsNotThereIsNoFailure(t *testing.T) {
	var warned []string

	c := spools.New(&extension{err: routesapi.ErrCallUnavailable}, func(_ context.Context, what, _ string) {
		warned = append(warned, what)
	})

	if uses, ok := c.Usage(context.Background(), "j-1"); ok || uses != nil {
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
