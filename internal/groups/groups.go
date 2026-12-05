// Package groups asks the extension that holds groups which group a person
// is in. This module keeps no groups of its own: it copies the answer onto a
// print when the print ends.
package groups

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/prusa3d/prusa-connect/sdk/routesapi"
)

// Module is the namespace of the extension asked: Access & Groups.
const Module = "com.github.aux.hanzov69.pcl-access-groups"

// Group is a person's default group. The zero value is no group.
type Group struct {
	ID   int64
	Name string
}

// Lookup answers the default group of a person, and the zero group when
// they have none or nobody can say.
type Lookup func(ctx context.Context, subject string) Group

// None is the lookup of an installation without the groups extension.
func None(context.Context, string) Group { return Group{} }

// Caller makes a call to another module, as routesapi.Client does.
type Caller interface {
	Call(ctx context.Context, params routesapi.CallParams) (routesapi.Response, error)
}

// Via answers a lookup that asks the groups extension through the host, as
// this module itself. Every failure reads as no group: the extension may not
// be installed, the operator may not have approved the call, and the person
// may be unknown to it. A print is entered in the ledger either way. A
// failure other than an unknown person is reported to warn, which may be
// nil, so an operator can see why no print is under a group.
func Via(caller Caller, warn func(ctx context.Context, subject, why string)) Lookup {
	if warn == nil {
		warn = func(context.Context, string, string) {}
	}

	return func(ctx context.Context, subject string) Group {
		if subject == "" {
			return Group{}
		}

		answered, err := caller.Call(ctx, routesapi.CallParams{
			Module: Module, Method: http.MethodGet, Path: "/people/" + url.PathEscape(subject),
		})
		if err != nil {
			warn(ctx, subject, err.Error())

			return Group{}
		}

		if answered.Status == http.StatusNotFound {
			return Group{}
		}

		if answered.Status != http.StatusOK {
			warn(ctx, subject, "the groups extension answered HTTP "+strconv.Itoa(answered.Status)+": "+clip(answered.Body))

			return Group{}
		}

		var person struct {
			Group *struct {
				ID   int64  `json:"id"`
				Name string `json:"name"`
			} `json:"group"`
		}

		if err = json.Unmarshal(answered.Body, &person); err != nil {
			warn(ctx, subject, "the groups extension's answer is not JSON: "+clip(answered.Body))

			return Group{}
		}

		if person.Group == nil {
			return Group{}
		}

		return Group{ID: person.Group.ID, Name: Named(person.Group.Name)}
	}
}

// maxName is the longest group name kept on a print, in characters.
const maxName = 100

// Named is a group's name as a print keeps it: without the control
// characters, without a leading #, and no longer than a name is. A report
// keeps keys of its own that begin with #, such as the farm's overhead, and
// a group must not be able to take one of them by its name.
func Named(name string) string {
	name = strings.Map(func(c rune) rune {
		if unicode.IsControl(c) {
			return -1
		}

		return c
	}, name)

	name = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(name), "#"))

	if runes := []rune(name); len(runes) > maxName {
		name = string(runes[:maxName])
	}

	return name
}

// clip is the start of a body, for a log line.
func clip(body []byte) string {
	const most = 200
	if len(body) > most {
		body = body[:most]
	}

	return string(body)
}
