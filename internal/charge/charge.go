// Package charge decides who a print is attributed to and who pays for it.
//
// Attribution is who made the print. Charging is who its cost counts against,
// which differs for a print that failed when the installation's policy says
// the farm absorbs those.
package charge

// Source says how a print came to be attributed to its person.
type Source string

const (
	// SourceAudit is the person the host's audit trail names as having
	// started the print.
	SourceAudit Source = "audit"
	// SourceExtension is the person another extension named, such as a queue
	// that started the print for them.
	SourceExtension Source = "extension"
	// SourcePrinterDefault is the default owner set on the printer, used for
	// a print nobody is named for.
	SourcePrinterDefault Source = "printer_default"
	// SourceManual is a person an administrator assigned afterwards.
	SourceManual Source = "manual"
	// SourceNone is a print nobody is attributed to.
	SourceNone Source = "none"
)

// personPrefix is how the subject of a person begins. Any other subject is a
// program: another extension, a service account.
const personPrefix = "user:"

// IsPerson says the subject names a person and not a program.
func IsPerson(subject string) bool {
	return len(subject) > len(personPrefix) && subject[:len(personPrefix)] == personPrefix
}

// maxLabel is the longest id the host gives a person.
const maxLabel = 63

// IsNamedPerson says the subject is a person as the host names one: user:
// and then a DNS-1123 label, which is lower-case letters, digits and
// hyphens, beginning and ending with a letter or a digit, 63 characters at
// most. It is what another party's word for a person is held to before the
// ledger keeps it.
func IsNamedPerson(subject string) bool {
	if !IsPerson(subject) {
		return false
	}

	id := subject[len(personPrefix):]
	if len(id) > maxLabel {
		return false
	}

	for i := range len(id) {
		c := id[i]

		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '-' && i > 0 && i < len(id)-1:
		default:
			return false
		}
	}

	return true
}

// Attribute answers who a print belongs to. A person the audit trail names
// comes first. Then the person another extension claimed the print for, which
// is how a print a queue started reaches whoever queued it. Then whatever
// program the audit trail names, so a report at least says which extension
// started the print. Then the printer's default owner, else nobody.
func Attribute(auditSubject, claimed, printerDefault string) (string, Source) {
	switch {
	case IsPerson(auditSubject):
		return auditSubject, SourceAudit
	case claimed != "":
		return claimed, SourceExtension
	case auditSubject != "":
		return auditSubject, SourceAudit
	case printerDefault != "":
		return printerDefault, SourcePrinterDefault
	}

	return "", SourceNone
}

// Policy is what an installation does with a print that did not finish.
type Policy string

const (
	// PolicyChargeUser charges the person for what the print consumed.
	PolicyChargeUser Policy = "charge_user"
	// PolicyOverhead charges the farm's overhead and not the person.
	PolicyOverhead Policy = "overhead"
	// PolicyReview charges the person and holds the print for an
	// administrator to confirm or write off.
	PolicyReview Policy = "review"
)

// Valid says the policy is one of the three.
func (p Policy) Valid() bool {
	return p == PolicyChargeUser || p == PolicyOverhead || p == PolicyReview
}

// Target is who a print's cost counts against.
type Target string

const (
	// TargetUser is the person the print is attributed to, or Unassigned
	// when it is attributed to nobody.
	TargetUser Target = "user"
	// TargetOverhead is the farm.
	TargetOverhead Target = "overhead"
)

// Review is whether an administrator still has to look at a print.
type Review string

const (
	ReviewNone     Review = "none"
	ReviewPending  Review = "pending"
	ReviewResolved Review = "resolved"
)

// Decide answers who pays for a print and whether it waits for review. A
// print that finished is always the person's. One that failed, was cancelled
// or ended without a word follows the policy.
func Decide(policy Policy, finished bool) (Target, Review) {
	if finished {
		return TargetUser, ReviewNone
	}

	switch policy {
	case PolicyOverhead:
		return TargetOverhead, ReviewNone
	case PolicyReview:
		return TargetUser, ReviewPending
	case PolicyChargeUser:
	}

	return TargetUser, ReviewNone
}
