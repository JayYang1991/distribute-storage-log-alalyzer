package manager

import (
	"sort"

	"dist-log-analyzer/internal/model"
)

// FairQueueKey returns the tenant/team scheduling bucket key for fair queueing.
// Jobs share a bucket when created by the same owner for the same squad or task kind.
func FairQueueKey(j model.DiagnosisJob) string {
	group := j.Kind
	if group == "" {
		group = "diagnosis"
	}
	if j.Squad != nil && j.Squad.ID != "" {
		group = j.Squad.ID
	}
	return j.Owner + "|" + group
}

// OrderJobsFairly sorts jobs by descending Priority and applies least-recently-served
// round-robin interleaving across FairQueueKey groups within each priority tier.
// This prevents a single user's bulk submission or frequent Autopilot from starving peers.
func OrderJobsFairly(jobs []model.DiagnosisJob, lastServed map[string]uint64) []model.DiagnosisJob {
	if len(jobs) <= 1 {
		return jobs
	}
	tiers := make(map[int][]model.DiagnosisJob)
	var priorities []int
	for _, j := range jobs {
		if _, ok := tiers[j.Priority]; !ok {
			priorities = append(priorities, j.Priority)
		}
		tiers[j.Priority] = append(tiers[j.Priority], j)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(priorities)))

	ordered := make([]model.DiagnosisJob, 0, len(jobs))
	for _, prio := range priorities {
		tierJobs := tiers[prio]
		groups := make(map[string][]model.DiagnosisJob)
		for _, j := range tierJobs {
			key := FairQueueKey(j)
			groups[key] = append(groups[key], j)
		}
		keys := make([]string, 0, len(groups))
		for k := range groups {
			list := groups[k]
			sort.SliceStable(list, func(a, b int) bool {
				return list[a].CreatedAt.Before(list[b].CreatedAt)
			})
			groups[k] = list
			keys = append(keys, k)
		}
		sort.SliceStable(keys, func(a, b int) bool {
			sa := lastServed[keys[a]]
			sb := lastServed[keys[b]]
			if sa != sb {
				return sa < sb
			}
			ta := groups[keys[a]][0].CreatedAt
			tb := groups[keys[b]][0].CreatedAt
			if !ta.Equal(tb) {
				return ta.Before(tb)
			}
			return keys[a] < keys[b]
		})
		for round := 0; ; round++ {
			emitted := false
			for _, k := range keys {
				list := groups[k]
				if round < len(list) {
					ordered = append(ordered, list[round])
					emitted = true
				}
			}
			if !emitted {
				break
			}
		}
	}
	return ordered
}

// isJobInFlight reports whether a job has already started executing (has runs or
// has expanded beyond its initial root + leader pair).
func isJobInFlight(j model.DiagnosisJob) bool {
	return len(j.Runs) > 0 || len(j.Issues) > 2
}

// OrderJobsForClaim orders jobs by descending Priority, and within each priority
// tier puts already in-flight jobs before fresh jobs so active squads finish before
// new squads consume remaining slots (work-conserving scheduling). Each partition
// retains fair-queue interleaving via OrderJobsFairly.
func OrderJobsForClaim(jobs []model.DiagnosisJob, lastServed map[string]uint64) []model.DiagnosisJob {
	if len(jobs) <= 1 {
		return jobs
	}
	tiers := make(map[int][]model.DiagnosisJob)
	var priorities []int
	for _, j := range jobs {
		if _, ok := tiers[j.Priority]; !ok {
			priorities = append(priorities, j.Priority)
		}
		tiers[j.Priority] = append(tiers[j.Priority], j)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(priorities)))

	ordered := make([]model.DiagnosisJob, 0, len(jobs))
	for _, prio := range priorities {
		tierJobs := tiers[prio]
		var inFlight, fresh []model.DiagnosisJob
		for _, j := range tierJobs {
			if isJobInFlight(j) {
				inFlight = append(inFlight, j)
			} else {
				fresh = append(fresh, j)
			}
		}
		ordered = append(ordered, OrderJobsFairly(inFlight, lastServed)...)
		ordered = append(ordered, OrderJobsFairly(fresh, lastServed)...)
	}
	return ordered
}
