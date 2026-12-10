package resource

//
// CPUBudget
//

// CPUBudget identifies the CPU resources available during a measurement window.
// AllowedCPUs preserves affinity identity even when only the CPU IDs change.
// QuotaCPUs is zero only for a verified unlimited cgroup quota.
type CPUBudget struct {
	GOMAXPROCS    int
	AllowedCPUs   string
	QuotaCPUs     float64
	EffectiveCPUs float64
}

//
// Process
//

// Process contains copied process counters and verified resource budgets.
// CPUSeconds includes all native and Go threads; RSSBytes is operating system RSS.
// MemoryUsageBytes belongs to the tightest visible hard limit.
// MemoryAvailableBytes also accounts for host pressure and usage by siblings in every visible ancestor.
type Process struct {
	CPUSeconds           float64
	RSSBytes             uint64
	OpenFDs              uint64
	MaxFDs               uint64
	MemoryLimitBytes     uint64
	MemoryUsageBytes     uint64
	MemoryAvailableBytes uint64
	Budget               CPUBudget
}
