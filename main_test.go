package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/extension"
	"github.com/prusa3d/prusa-connect/sdk/routesapi"

	"github.com/hanzov69/pcl-usage-accounting/internal/charge"
	"github.com/hanzov69/pcl-usage-accounting/internal/ledger"
	"github.com/hanzov69/pcl-usage-accounting/internal/routes"
)

// TestTheManifestPublishesTheCodesDefaults holds module.yaml and this code to
// the same defaults. An operator reads the manifest to learn what a setting
// does when they write nothing.
func TestTheManifestPublishesTheCodesDefaults(t *testing.T) {
	manifest, err := os.ReadFile("module.yaml")
	if err != nil {
		t.Fatalf("read module.yaml: %v", err)
	}

	for _, value := range []string{defaultCurrency, defaultPolicy} {
		if declared := `default: "` + value + `"`; !strings.Contains(string(manifest), declared) {
			t.Errorf("module.yaml does not declare %s", declared)
		}
	}
}

// TestNoSettingIsReadFromTheEnvironment keeps every setting in the manifest.
func TestNoSettingIsReadFromTheEnvironment(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}

	if strings.Contains(string(source), "os.Getenv") {
		t.Fatal("main.go reads an environment variable. Declare the setting in module.yaml instead")
	}
}

// TestTheChildReportsTheManifestsNameAndVersion: the host refuses a child
// whose plugin.info differs from the manifest it installed.
func TestTheChildReportsTheManifestsNameAndVersion(t *testing.T) {
	if name != "usage-accounting" {
		t.Fatalf("the child reports name %q", name)
	}

	if release == "" {
		t.Fatal("the child reports no version")
	}
}

// TestTheNamespaceIsTheModulePaths holds the namespace the error codes carry
// to the Go module path, which is what the host derives it from.
func TestTheNamespaceIsTheModulePaths(t *testing.T) {
	mod, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatalf("read go.mod: %v", err)
	}

	path := manifestScalarOf(string(mod), "module ")
	owner, repo, _ := strings.Cut(strings.TrimPrefix(path, "github.com/"), "/")

	if want := "com.github.aux." + owner + "." + repo; routes.Namespace != want {
		t.Fatalf("the codes are under %q and the module path gives %q", routes.Namespace, want)
	}

	// The host derives the namespace by this rule and refuses a path with a
	// label that is not lower case, so the repository's name is part of the
	// contract.
	derived, err := extension.NamespaceOf(path)
	if err != nil || derived.String() != routes.Namespace {
		t.Fatalf("the host derives %q from %s (%v), and the codes are under %q", derived, path, err, routes.Namespace)
	}
}

func manifestScalarOf(document, prefix string) string {
	for line := range strings.SplitSeq(document, "\n") {
		if value, found := strings.CutPrefix(line, prefix); found {
			return strings.TrimSpace(value)
		}
	}

	return ""
}

func TestSettingsAreCheckedAndFilled(t *testing.T) {
	got, err := read(Settings{})
	if err != nil || got.Currency != "USD" || got.Policy != charge.PolicyChargeUser {
		t.Fatalf("no settings read as %+v, %v", got, err)
	}

	got, err = read(Settings{Currency: " eur ", FailedPrintPolicy: "review"})
	if err != nil || got.Currency != "EUR" || got.Policy != charge.PolicyReview {
		t.Fatalf("the settings read as %+v, %v", got, err)
	}

	if _, err = read(Settings{FailedPrintPolicy: "sometimes"}); err == nil {
		t.Fatal("an unknown policy was taken")
	}
}

// TestElectricityCountsUnlessSwitchedOff: the switch arrives as a boolean or
// as the word an operator wrote, and left out it is on.
func TestElectricityCountsUnlessSwitchedOff(t *testing.T) {
	for sent, counts := range map[string]bool{
		`{}`:                            true,
		`{"count_electricity":true}`:    true,
		`{"count_electricity":"true"}`:  true,
		`{"count_electricity":false}`:   false,
		`{"count_electricity":"false"}`: false,
	} {
		var s Settings
		if err := json.Unmarshal([]byte(sent), &s); err != nil {
			t.Fatalf("%s: %v", sent, err)
		}

		got, err := read(s)
		if err != nil || got.EnergyRule().Counts(ledger.Energy{Priced: true, CostMicros: 1, Currency: "EUR"}) != counts {
			t.Errorf("%s reads as %+v, %v", sent, got, err)
		}
	}

	if err := json.Unmarshal([]byte(`{"count_electricity":"matching"}`), &Settings{}); err == nil {
		t.Error("a word that is neither on nor off was taken")
	}
}

// TestEveryRouteIsDocumented holds openapi.json to the routes the process
// serves. The host refuses a module that serves a route its fragment does
// not describe, and the browser half's client is generated from the fragment.
func TestEveryRouteIsDocumented(t *testing.T) {
	if _, err := routesapi.ParseFragment(openAPI); err != nil {
		t.Fatalf("the host would refuse openapi.json: %v", err)
	}

	var document struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}

	if err := json.Unmarshal(openAPI, &document); err != nil {
		t.Fatalf("openapi.json is not JSON: %v", err)
	}

	served := map[string][]string{
		"/status":                          {http.MethodGet},
		"/summary":                         {http.MethodGet},
		"/jobs":                            {http.MethodGet},
		"/jobs/{id}":                       {http.MethodGet, http.MethodPatch},
		"/jobs/{id}/lines/{line}/material": {http.MethodPut},
		"/export":                          {http.MethodGet},
		"/claims":                          {http.MethodPut},
		"/groups/refresh":                  {http.MethodPost},
		"/prices":                          {http.MethodGet, http.MethodPost},
		"/filaments":                       {http.MethodGet},
		"/prices/{id}":                     {http.MethodPatch, http.MethodDelete},
		"/prices/apply":                    {http.MethodPost},
		"/printers":                        {http.MethodGet},
		"/printers/{id}/owner":             {http.MethodPut},
		"/people":                          {http.MethodGet},
	}

	for path, methods := range served {
		for _, method := range methods {
			if _, ok := document.Paths[path][strings.ToLower(method)]; !ok {
				t.Errorf("openapi.json does not describe %s %s", method, path)
			}
		}
	}

	for path, operations := range document.Paths {
		for method := range operations {
			known := false
			for _, m := range served[path] {
				known = known || strings.EqualFold(m, method)
			}

			if !known {
				t.Errorf("openapi.json describes %s %s, which the process does not serve", strings.ToUpper(method), path)
			}
		}
	}
}

// TestASecondConfigureStopsTheOldFollowerFirst: two followers on one stream
// would both enter the same print. The old one has ended before the new one
// begins.
func TestASecondConfigureStopsTheOldFollowerFirst(t *testing.T) {
	var (
		opened  database
		running atomic.Int32
		most    atomic.Int32
	)

	runner := func(ctx context.Context) {
		if now := running.Add(1); now > most.Load() {
			most.Store(now)
		}

		<-ctx.Done()
		// The old follower is still at work for a moment after it is told
		// to stop.
		time.Sleep(20 * time.Millisecond)
		running.Add(-1)
	}

	for range 3 {
		opened.swap(nil, routes.Unconfigured, runner)
		// Each runner has begun before the next configure arrives.
		for running.Load() == 0 {
			time.Sleep(time.Millisecond)
		}
	}

	opened.close()

	if most.Load() != 1 || running.Load() != 0 {
		t.Errorf("%d followers ran at once and %d are left running, want one and none", most.Load(), running.Load())
	}
}
