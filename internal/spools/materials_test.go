package spools_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/prusa3d/prusa-connect/sdk/routesapi"

	"github.com/hanzov69/pcl-usage-accounting/internal/spools"
)

// shelf is Prusa's Materials: what it answers for each path, and what it was
// asked.
type shelf struct {
	answers map[string]string
	status  int
	err     error
	asked   []routesapi.CallParams
}

func (s *shelf) Call(_ context.Context, params routesapi.CallParams) (routesapi.Response, error) {
	s.asked = append(s.asked, params)

	if s.err != nil {
		return routesapi.Response{}, s.err
	}

	if s.status != 0 {
		return routesapi.Response{Status: s.status}, nil
	}

	return routesapi.Response{Status: http.StatusOK, Body: []byte(s.answers[params.Path])}, nil
}

func TestMaterialsNamesTheFilamentOnEachToolAndCountsNothing(t *testing.T) {
	t.Parallel()

	held := &shelf{answers: map[string]string{"/printers/p%201/tools": `{"id":"p 1","tools":[
		{"id":"0","assignment":{"material_uuid":"m-1","material_name":"Galaxy Black","brand_name":"Prusament",
			"type":"PLA","abbreviation":"PLA","color_rgba":"#101010ff","spool_id":42,"by":"person"}},
		{"id":"1","assignment":null},
		{"id":"2","assignment":{"type":"PETG","abbreviation":"PETG","color_rgba":""}},
		{"id":"3","assignment":{"material_uuid":"m-3","brand_name":"Polymaker","abbreviation":"PC","color_rgba":"javascript:alert(1)"}},
		{"id":"","assignment":{"material_uuid":"m-9"}}
	]}`}}

	materials := spools.NewMaterials(held, nil)

	uses, asked := materials.Usage(context.Background(), spools.Print{JobID: "j-1", DeviceID: "p 1"})
	if !asked || len(uses) != 2 {
		t.Fatalf("the tools read %+v, asked %v", uses, asked)
	}

	// The spool and the filament of tool 0, and no weight.
	if u := uses[0]; u.Tool != "0" || u.Brand != "Prusament" || u.Name != "Galaxy Black" || u.Material != "PLA" ||
		u.ColorRGBA != "#101010ff" || u.MaterialUUID != "m-1" || u.SpoolID != "42" || u.Grams != 0 ||
		u.Source != spools.MaterialsSource || u.Measure != "" {
		t.Errorf("tool 0 reads %+v", u)
	}

	// No spool, no type of its own, and a color that is not one.
	if u := uses[1]; u.Tool != "3" || u.Brand != "Polymaker" || u.Material != "PC" || u.ColorRGBA != "" || u.SpoolID != "" {
		t.Errorf("tool 3 reads %+v", u)
	}

	if len(held.asked) != 1 || held.asked[0].Module != spools.MaterialsModule || held.asked[0].Path != "/printers/p%201/tools" {
		t.Errorf("Materials was asked %+v", held.asked)
	}

	if materials.Source() != "materials" {
		t.Errorf("the source reads %q", materials.Source())
	}
}

func TestMaterialsThatCannotSayAnswersNotThere(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	for name, held := range map[string]*shelf{
		"not installed":         {err: routesapi.ErrCallUnavailable},
		"not approved":          {err: routesapi.ErrCallNotDeclared},
		"a printer it lacks":    {status: http.StatusNotFound},
		"before it was set up":  {status: http.StatusServiceUnavailable},
		"an answer of no sense": {answers: map[string]string{"/printers/p1/tools": `<html>`}},
	} {
		if uses, asked := spools.NewMaterials(held, nil).Usage(ctx, spools.Print{JobID: "j", DeviceID: "p1"}); asked || uses != nil {
			t.Errorf("%s: read %+v, asked %v", name, uses, asked)
		}
	}

	// A print of no printer is asked of nobody.
	nobody := &shelf{}
	if _, asked := spools.NewMaterials(nobody, nil).Usage(ctx, spools.Print{JobID: "j"}); asked || len(nobody.asked) != 0 {
		t.Errorf("a print of no printer was asked for: %+v", nobody.asked)
	}
}

func TestMaterialsListsTheFilamentsInStock(t *testing.T) {
	t.Parallel()

	held := &shelf{answers: map[string]string{"/materials": `{"rows":[
		{"uuid":"m-1","name":"Galaxy Black","brand_name":"Prusament","class":"FFF","type":"PLA","color_rgba":"#101010ff","spools":2},
		{"uuid":"m-2","name":"Orange","brand_name":"Prusament","type":"PETG","color_rgba":"not a color!"}
	],"total":2,"stock_g":1800,"stock_spools":3}`}}

	filaments, there := spools.NewMaterials(held, nil).Filaments(context.Background())
	if !there || len(filaments) != 2 || filaments[0].UUID != "m-1" || filaments[0].Brand != "Prusament" ||
		filaments[0].ColorRGBA != "#101010ff" || filaments[1].ColorRGBA != "" {
		t.Fatalf("the filaments read %+v, %v", filaments, there)
	}

	if len(held.asked) != 1 || held.asked[0].Query != "in_stock=true&limit=100&offset=0" {
		t.Errorf("Materials was asked %+v", held.asked)
	}
}
