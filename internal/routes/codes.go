// The codes this module refuses a caller with.
//
// A refusal a person or a client can see is a registered code, never a bare
// English sentence. The code is what the browser half switches on to choose a
// translation, and the English sentence travels beside it so a log line and
// an untranslated screen still read.
package routes

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/prusa3d/prusa-connect/sdk/fault"
)

// Namespace is this module's namespace, which the host derives from the Go
// module path github.com/hanzov69/pcl-usage-accounting. It is the first half of
// every code below.
const Namespace = "com.github.aux.hanzov69.pcl-usage-accounting"

//nolint:gochecknoglobals // a domain built once at start-up; a const cannot hold one.
var faultDomain = mustDomain(Namespace)

// The codes this module raises. Add a code here, and nowhere else, so the
// list a client branches on is one file.
//
//nolint:gochecknoglobals // definitions built once at start-up.
var (
	// RouteNotFound is a path this module does not serve.
	RouteNotFound = fault.Register(faultDomain, "ROUTE_NOT_FOUND", http.StatusNotFound, fault.Document(
		"This module does not serve that path",
		"Read openapi.json. Every path in it is relative to the mount the operator gave this module.",
		fault.RetryNever,
		fault.ShowDetail,
		"path",
	))
	// NotConfigured is a request that arrived before the module had a
	// database.
	NotConfigured = fault.Register(faultDomain, "NOT_CONFIGURED", http.StatusServiceUnavailable, fault.Document(
		"The module has no database yet",
		"Approve the module's database request in Settings, Extensions, then try again.",
		fault.RetryAllowed,
		fault.ShowDetail,
	))
	// InvalidRequest is a request whose query or body this module cannot
	// read.
	InvalidRequest = fault.Register(faultDomain, "INVALID_REQUEST", http.StatusBadRequest, fault.Document(
		"The request is not one this module can read",
		"Correct the field the detail names and send the request again.",
		fault.RetryNever,
		fault.ShowDetail,
		"field",
	))
	// JobNotFound is a print the ledger does not hold.
	JobNotFound = fault.Register(faultDomain, "JOB_NOT_FOUND", http.StatusNotFound, fault.Document(
		"The ledger holds no print with that id",
		"List the prints and use an id the listing answers.",
		fault.RetryNever,
		fault.ShowDetail,
		"job_id",
	))
	// LineNotFound is a usage line the print does not have.
	LineNotFound = fault.Register(faultDomain, "LINE_NOT_FOUND", http.StatusNotFound, fault.Document(
		"The print has no usage line with that id",
		"Read the print again and use the id of one of its lines.",
		fault.RetryNever,
		fault.ShowDetail,
		"line_id",
	))
	// JobNotSettled is a change asked of a print still on the bed.
	JobNotSettled = fault.Register(faultDomain, "JOB_NOT_SETTLED", http.StatusConflict, fault.Document(
		"The print has not ended yet",
		"Wait for the print to end. A print is entered in the ledger when it stops.",
		fault.RetryAllowed,
		fault.ShowDetail,
		"job_id",
	))
	// RuleNotFound is a price rule the book does not hold, or one already
	// retired.
	RuleNotFound = fault.Register(faultDomain, "RULE_NOT_FOUND", http.StatusNotFound, fault.Document(
		"The price book holds no rule in force with that id",
		"Read the price book again. The rule may already have been retired or replaced.",
		fault.RetryNever,
		fault.ShowDetail,
		"rule_id",
	))
	// PrinterNotFound is a printer the module does not follow.
	PrinterNotFound = fault.Register(faultDomain, "PRINTER_NOT_FOUND", http.StatusNotFound, fault.Document(
		"The module follows no printer with that id",
		"List the printers and use an id the listing answers.",
		fault.RetryNever,
		fault.ShowDetail,
		"device_id",
	))
	// PeopleOnly is a change asked by a caller that is not a person, such as
	// another extension. An extension may read, and it may claim a print.
	PeopleOnly = fault.Register(faultDomain, "PEOPLE_ONLY", http.StatusForbidden, fault.Document(
		"Only a person may make this change",
		"An extension may read the ledger and may say who a print it started is for with PUT /claims. Every other change is made by a person who operates the module.",
		fault.RetryNever,
		fault.ShowDetail,
	))
	// OperatorOnly is a change asked by a person who sees only their own
	// prints.
	OperatorOnly = fault.Register(faultDomain, "OPERATOR_ONLY", http.StatusForbidden, fault.Document(
		"Only a person who operates the module may make this change",
		"Ask an administrator for the operator role on extensions, or to make the change.",
		fault.RetryNever,
		fault.ShowDetail,
	))
	// CallerUnknown is a claim made by a caller the host named nobody for.
	CallerUnknown = fault.Register(faultDomain, "CALLER_UNKNOWN", http.StatusForbidden, fault.Document(
		"The server did not say who is calling",
		"Make the claim through the server, as the extension that started the print.",
		fault.RetryNever,
		fault.ShowDetail,
	))
	// NotYourPrint is a claim on a print the audit trail does not say the
	// caller started.
	NotYourPrint = fault.Register(faultDomain, "NOT_YOUR_PRINT", http.StatusForbidden, fault.Document(
		"The caller did not start that print",
		"A claim is taken only from whoever the server's audit trail says started the print. An administrator can reassign any print on the Accounting page.",
		fault.RetryNever,
		fault.ShowDetail,
	))
	// AccessUnknown is a read for which the server could not say which
	// printers the caller may see.
	AccessUnknown = fault.Register(faultDomain, "ACCESS_UNKNOWN", http.StatusServiceUnavailable, fault.Document(
		"The server could not say which printers you may see",
		"Try the same request again in a moment.",
		fault.RetryAllowed,
		fault.ShowDetail,
	))
	// PricedLine is a change to the filament of a line that already has a
	// price, asked by a person who is not an administrator.
	PricedLine = fault.Register(faultDomain, "PRICED_LINE", http.StatusForbidden, fault.Document(
		"That line already has a price",
		"What a print cost is changed only by a person who may configure the extensions. Ask an administrator to make the correction.",
		fault.RetryNever,
		fault.ShowDetail,
	))
	// TooManyClaims is a claim made while as many as the module keeps
	// already wait for their prints.
	TooManyClaims = fault.Register(faultDomain, "TOO_MANY_CLAIMS", http.StatusTooManyRequests, fault.Document(
		"Too many claims are waiting for their prints",
		"Claim a print shortly before it starts, not long ahead. A claim is dropped when its print ends, and after seven days.",
		fault.RetryAllowed,
		fault.ShowDetail,
	))
	// PageTooLarge is one page of the export that would not fit an answer.
	PageTooLarge = fault.Register(faultDomain, "PAGE_TOO_LARGE", http.StatusUnprocessableEntity, fault.Document(
		"That page of the export is too large to answer",
		"Ask for the same offset with a smaller limit.",
		fault.RetryNever,
		fault.ShowDetail,
		"limit",
	))
	// Internal is a failure of the module's own, such as its database.
	Internal = fault.Register(faultDomain, "INTERNAL", http.StatusInternalServerError, fault.Document(
		"The module could not answer",
		"Try again. If it keeps failing, read the server's log for this module.",
		fault.RetryAllowed,
		fault.RedactDetail,
	))
)

func mustDomain(name string) fault.Domain {
	domain, err := fault.NewDomain(name)
	if err != nil {
		panic(fmt.Sprintf("usage-accounting: %s is not a fault domain: %v", name, err))
	}

	return domain
}

// refuse writes one refusal as RFC 9457 frames it, which is the shape the
// generated client reads.
func refuse(w http.ResponseWriter, r *http.Request, raised *fault.Fault) {
	problem := raised.ProblemJSON(r.URL.Path)

	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(problem.Status)

	_ = json.NewEncoder(w).Encode(problem)
}

// Unconfigured answers every request before the module has a database.
//
//nolint:gochecknoglobals // a handler with no state.
var Unconfigured = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	refuse(w, r, NotConfigured.New("the module has not been given a database"))
})
