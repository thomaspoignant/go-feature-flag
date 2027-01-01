package prove

import (
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
)

// Work gives the work of the reasons and of the search of aimed users.
func Work(r *Report) (reasons, aim int64) { return r.work.reasons, r.work.aim }

// SetReasonWork changes the limit of the work of the reasons, and gives the one before.
func SetReasonWork(n int64) (before int64) {
	before, reasonWork = reasonWork, n
	return before
}

// RandomUser is the generator of users with a limit.
var RandomUser = randomUser //nolint:gochecknoglobals

// Limited tells what the limit of the nested work does to users who all look like this one: the part of the answers of
// each flag that is compared, and how much the evaluator of the vendor reads for all of them.
func Limited(en *engine.Engine, user map[string]any, users int) (compared map[string]float64, reads float64) {
	r := &run{
		en: en, flags: sortedKeys(en.File.Flags), opts: Options{Random: users}, needs: needsOf(en.File),
		random: func(int) map[string]any { return user },
	}
	r.limitNested(users)
	compared = map[string]float64{}
	evaluate := r.forUser(user, time.Now())
	for _, key := range r.flags {
		_, nested := evaluate(key)
		n := 0
		for number := range users {
			if !r.tooLong(key, number, nested) {
				n++
			}
		}
		compared[key] = float64(n) / float64(users)
		reads += float64(n) * nested
	}
	return compared, reads
}
