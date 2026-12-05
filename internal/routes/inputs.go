// What a caller may write into the ledger.
//
// Everything a route stores is shown again later: on the page, in the export
// a spreadsheet opens, and to other extensions. So each text a caller sends
// is held to a shape before it is stored, and refused when it has another.
package routes

import (
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/hanzov69/pcl-usage-accounting/internal/pricing"
)

// The longest texts a route takes, counted in characters.
const (
	// maxLabel is a host id: a DNS-1123 label.
	maxLabel = 63
	// maxKey is the id of a print, a command or a printer in a claim.
	maxKey = 128
	// maxName is a maker, a product line, a material type or a filament id.
	maxName = 100
	// maxPriceNote is what a person writes to tell one filament from another.
	maxPriceNote = 100
	// maxNote is why a print was changed.
	maxNote = 500
)

// personPrefix is how the subject of a person begins.
const personPrefix = "user:"

// isPerson says the subject is a person as the host names one: user: and
// then a DNS-1123 label, which is lower-case letters, digits and hyphens,
// beginning and ending with a letter or a digit, 63 characters at most.
func isPerson(subject string) bool {
	id, person := strings.CutPrefix(subject, personPrefix)
	if !person || id == "" || len(id) > maxLabel {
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

// isKey says the text can be the id of a print, a command or a printer:
// letters, digits and . _ : -, and no longer than such an id is.
func isKey(key string) bool {
	if key == "" || len(key) > maxKey {
		return false
	}

	for i := range len(key) {
		c := key[i]

		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.', c == '_', c == ':', c == '-':
		default:
			return false
		}
	}

	return true
}

// isText says the text is at most `most` characters and holds no control
// character, such as a line break or a tab.
func isText(text string, most int) bool {
	if !utf8.ValidString(text) || utf8.RuneCountInString(text) > most {
		return false
	}

	return !strings.ContainsFunc(text, unicode.IsControl)
}

// named reads the texts that name a filament, trimmed, and refuses the
// request when one is too long, holds a control character, or is a color
// that is neither a number nor a plain name. Each pair is a field's name and
// where its text is.
func named(w http.ResponseWriter, r *http.Request, color *string, fields map[string]*string) bool {
	for field, text := range fields {
		*text = strings.TrimSpace(*text)

		if !isText(*text, maxName) {
			invalid(w, r, field, "write at most 100 characters, with no line break or other control character")

			return false
		}
	}

	*color = strings.TrimSpace(*color)

	if !pricing.ValidColor(*color) {
		invalid(w, r, "color",
			"write a color number as # and 6 or 8 hexadecimal digits, or a plain name, 40 characters at most")

		return false
	}

	return true
}

// spreadsheetSafe is a text as a cell of the export holds it. A spreadsheet
// reads a cell that begins with =, +, - or @ as a formula, and one that
// begins with a tab or a carriage return as one after it drops that
// character. Such a cell is given an apostrophe in front, which a
// spreadsheet shows as text. A file name, a printer's name and a filament's
// name are all another party's words.
func spreadsheetSafe(cell string) string {
	if cell == "" {
		return cell
	}

	switch cell[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + cell
	}

	return cell
}
