package reaction

// IntervalCeiling is the longest minimum interval a reaction's rate brake can
// still be anchored on, in seconds, for a runs retention window of runsDays.
//
// The brake measures from the last FIRED delivery, and reaction_deliveries is
// pruned with runs (db/retention.go), so an interval longer than the window
// silently disarms itself once its anchor row is swept (RX-21). ok is false
// when runsDays is 0 or less: runs are kept forever, nothing is pruned, and
// there is no ceiling.
//
// 2.7.2 (B1): the ONE statement of the rule, read by the API's save, by sync's
// warning for a reaction in a file, and by the notice that lists the reactions
// a lowered window has disarmed. Each passes the STORED window (Settings →
// Audit & Compliance), which is what the prune reads.
func IntervalCeiling(runsDays int) (seconds int, ok bool) {
	if runsDays <= 0 {
		return 0, false
	}
	return runsDays * 24 * 60 * 60, true
}
