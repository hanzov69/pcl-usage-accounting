package follow

import (
	"context"
	"math"
	"time"

	"github.com/hanzov69/pcl-usage-accounting/internal/ledger"
	"github.com/hanzov69/pcl-usage-accounting/internal/spools"
)

// Late asks an extension that learns which spool a print used only a while
// after the print ends, as hub.Client does. final says it has nothing more
// to add for the print, and asked is false when it could not be asked.
type Late interface {
	Named(ctx context.Context, print spools.Print) (uses []spools.Use, final, asked bool)
}

// lateWaits are how long after a print ends such an extension is asked, each
// counted from the one before. It matches a tag and writes to its own server
// first, which takes some ten seconds when all is well and minutes when that
// server is slow. After the last one the lines stay as they were entered.
//
//nolint:gochecknoglobals // a fixed schedule, read-only.
var lateWaits = []time.Duration{15 * time.Second, 45 * time.Second, 4 * time.Minute}

// sameLength is how far apart, as a part of the longer one, the length an
// extension counted and the length this module measured may be and still be
// taken for the same tool's.
const sameLength = 0.1

// AlsoLate adds extensions that say later which spool a print used. A nil
// one is left out. It is called before Run.
func (f *Follower) AlsoLate(more ...Late) *Follower {
	for _, l := range more {
		if l != nil {
			f.late = append(f.late, l)
		}
	}

	return f
}

// nameLater names the lines of a settled print from the extensions that
// know its spools late, once each wait has passed, until they have nothing
// more to add. It holds up nothing: the print is in the ledger already.
func (f *Follower) nameLater(ctx context.Context, print spools.Print, waits ...time.Duration) {
	if len(f.late) == 0 || len(waits) == 0 {
		return
	}

	f.After(ctx, waits[0], func(ctx context.Context) {
		if !f.nameNow(ctx, print) {
			f.nameLater(ctx, print, waits[1:]...)
		}
	})
}

// nameNow names what it can of a print's lines and answers true when there
// is nothing more to wait for: every line names its filament, or no
// extension has more to add.
func (f *Follower) nameNow(ctx context.Context, print spools.Print) bool {
	job, err := f.store.Job(ctx, print.JobID)
	if err != nil {
		return true
	}

	done := true

	for _, asked := range f.late {
		open := unnamed(job.Lines)
		if len(open) == 0 {
			return true
		}

		uses, final, answered := asked.Named(ctx, print)
		if !answered {
			continue
		}

		done = done && final

		for id, u := range match(open, unused(job.Lines, uses)) {
			named, nameErr := f.store.NameLine(ctx, print.JobID, id, ledger.Named{
				Filament: ledger.Filament{MaterialUUID: u.MaterialUUID, Brand: u.Brand, Name: u.Name, Color: u.ColorRGBA},
				Material: u.Material, SpoolID: u.SpoolID, Source: u.Source,
			}, f.settings().Currency)
			if nameErr != nil {
				f.log.WarnContext(ctx, "the spool of a print could not be kept", "job", print.JobID, "error", nameErr)

				continue
			}

			if named {
				for i := range job.Lines {
					if job.Lines[i].ID == id {
						job.Lines[i].SpoolSource, job.Lines[i].SpoolID = u.Source, u.SpoolID
					}
				}
			}
		}
	}

	return done
}

// unused answers the uses whose spool is on no line of the print yet. A
// spool that named one line is asked about again while another is waited
// for, and must not be given to the line that is left.
func unused(lines []ledger.PricedLine, uses []spools.Use) []spools.Use {
	out := make([]spools.Use, 0, len(uses))

	for _, u := range uses {
		taken := false

		for _, l := range lines {
			taken = taken || (u.SpoolID != "" && l.SpoolID == u.SpoolID && l.SpoolSource == u.Source)
		}

		if !taken {
			out = append(out, u)
		}
	}

	return out
}

// unnamed answers the lines that name no filament and no spool: the ones
// this module measured and nobody has said anything of since.
func unnamed(lines []ledger.PricedLine) []ledger.PricedLine {
	var out []ledger.PricedLine

	for _, l := range lines {
		if l.MaterialUUID == "" && l.Brand == "" && l.Name == "" && l.SpoolID == "" && l.SpoolSource == "" {
			out = append(out, l)
		}
	}

	return out
}

// match pairs each use with the line it speaks for, by the line's id. A use
// that names its tool speaks for that tool's line. One that does not speaks
// for the only line left when it is the only such use, and otherwise for the
// line whose measured length is nearest the length it counted, if that is
// near enough to be the same filament. A use that fits no line is left out:
// a line named wrongly is worse than one not named.
func match(lines []ledger.PricedLine, uses []spools.Use) map[int64]spools.Use {
	out := map[int64]spools.Use{}
	taken := map[int64]bool{}

	var loose []spools.Use

	for _, u := range uses {
		if u.Tool == "" {
			loose = append(loose, u)

			continue
		}

		for _, l := range lines {
			if l.Tool == u.Tool && !taken[l.ID] {
				out[l.ID], taken[l.ID] = u, true

				break
			}
		}
	}

	left := make([]ledger.PricedLine, 0, len(lines))

	for _, l := range lines {
		if !taken[l.ID] {
			left = append(left, l)
		}
	}

	if len(loose) == 1 && len(left) == 1 {
		out[left[0].ID] = loose[0]

		return out
	}

	for _, u := range loose {
		if u.LengthMM <= 0 {
			continue
		}

		best, nearest := int64(0), math.Inf(1)

		for _, l := range left {
			if taken[l.ID] || l.MM <= 0 {
				continue
			}

			apart := math.Abs(l.MM-u.LengthMM) / math.Max(l.MM, u.LengthMM)
			if apart <= sameLength && apart < nearest {
				best, nearest = l.ID, apart
			}
		}

		if best != 0 {
			out[best], taken[best] = u, true
		}
	}

	return out
}
