package groups_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/prusa3d/prusa-connect/sdk/routesapi"

	"github.com/hanzov69/pcl-usage-accounting/internal/groups"
)

type caller struct {
	asked routesapi.CallParams
	reply routesapi.Response
	err   error
}

func (c *caller) Call(_ context.Context, p routesapi.CallParams) (routesapi.Response, error) {
	c.asked = p

	return c.reply, c.err
}

func TestTheGroupsExtensionIsAsked(t *testing.T) {
	c := &caller{reply: routesapi.Response{Status: http.StatusOK, Body: []byte(`{"subject":"user:ana","group":{"id":4,"name":"Lab"}}`)}}

	got := groups.Via(c, nil)(context.Background(), "user:ana")
	if got.ID != 4 || got.Name != "Lab" {
		t.Fatalf("the group reads %+v", got)
	}

	if c.asked.Module != groups.Module || c.asked.Method != http.MethodGet || c.asked.Path != "/people/user:ana" ||
		c.asked.Principal != "" {
		t.Errorf("the extension was asked %+v", c.asked)
	}
}

func TestEveryFailureReadsAsNoGroup(t *testing.T) {
	for what, c := range map[string]*caller{
		"an extension that is not installed": {err: routesapi.ErrCallUnavailable},
		"a call nobody approved":             {err: errors.New("not declared")},
		"an unknown person":                  {reply: routesapi.Response{Status: http.StatusNotFound, Body: []byte(`{}`)}},
		"a person in no group":               {reply: routesapi.Response{Status: http.StatusOK, Body: []byte(`{"subject":"user:ana","groups":[]}`)}},
		"an answer that is not JSON":         {reply: routesapi.Response{Status: http.StatusOK, Body: []byte(`<html>`)}},
	} {
		if got := groups.Via(c, nil)(context.Background(), "user:ana"); got != (groups.Group{}) {
			t.Errorf("%s answered %+v", what, got)
		}
	}

	c := &caller{}
	if got := groups.Via(c, nil)(context.Background(), ""); got != (groups.Group{}) || c.asked.Module != "" {
		t.Errorf("nobody was asked about, and it answered %+v after asking %+v", got, c.asked)
	}

	if got := groups.None(context.Background(), "user:ana"); got != (groups.Group{}) {
		t.Errorf("no lookup answered %+v", got)
	}
}

// TestAGroupCannotTakeAReportsOwnKey: a report by group keeps the farm's
// overhead under #overhead. A group named that is read without the #.
func TestAGroupCannotTakeAReportsOwnKey(t *testing.T) {
	c := &caller{reply: routesapi.Response{Status: http.StatusOK,
		Body: []byte(`{"subject":"user:ana","group":{"id":4,"name":" ##overhead\n"}}`)}}

	if got := groups.Via(c, nil)(context.Background(), "user:ana"); got.ID != 4 || got.Name != "overhead" {
		t.Errorf("the group reads %+v", got)
	}

	long := strings.Repeat("é", 300)
	if got := groups.Named(long); len([]rune(got)) != 100 {
		t.Errorf("a name of 300 characters is kept as %d", len([]rune(got)))
	}
}
