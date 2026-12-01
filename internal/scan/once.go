package scan

// OnePerCache leaves each physical cache in one root only, so that it is
// measured, totaled, selected, and deleted once, when two roots reach it
// by different paths, such as another case of the same name.
// It keeps the copy in the root that is least ready for cleanup:
// a busy root, else a root with unknown activity, else the root with
// the newest activity. Call it after the activity and process checks,
// and before Measure. Protect and RefuseUsed already decide about
// each cache for all of its copies.
func OnePerCache(roots []Root) {
	type pos struct{ i, j int }
	best := map[string]pos{}
	rank := func(r Root) int {
		switch {
		case r.Busy:
			return 2
		case r.LastActivity.IsZero():
			return 1
		}
		return 0
	}
	better := func(a, b int) bool {
		if ra, rb := rank(roots[a]), rank(roots[b]); ra != rb {
			return ra > rb
		}
		return roots[a].LastActivity.After(roots[b].LastActivity)
	}
	keys := make([][]string, len(roots))
	for i := range roots {
		keys[i] = make([]string, len(roots[i].Candidates))
		for j, c := range roots[i].Candidates {
			k := pathKey(c.Path)
			keys[i][j] = k
			if cur, ok := best[k]; !ok || better(i, cur.i) {
				best[k] = pos{i, j}
			}
		}
	}
	for i := range roots {
		var kept []Candidate
		for j, c := range roots[i].Candidates {
			if best[keys[i][j]] == (pos{i, j}) {
				kept = append(kept, c)
			}
		}
		roots[i].Candidates = kept
	}
}
