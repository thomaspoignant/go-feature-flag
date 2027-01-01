package prove

// Work gives the work of the reasons and of the search of aimed users.
func Work(r *Report) (reasons, aim int64) { return r.work.reasons, r.work.aim }

// SetReasonWork changes the limit of the work of the reasons, and gives the one before.
func SetReasonWork(n int64) (before int64) {
	before, reasonWork = reasonWork, n
	return before
}

// RandomUser is the generator of users with a limit.
var RandomUser = randomUser //nolint:gochecknoglobals
