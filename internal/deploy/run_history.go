package deploy

// RunHistoryRecordV1 retains a terminal owner with exactly one of SettledAt
// or AbandonedAt. Records sort by that retention time, then run ID.
type RunHistoryRecordV1 struct {
	Run         AppInvocationV1 `json:"run"`
	SettledAt   string          `json:"settled_at,omitempty"`
	AbandonedAt string          `json:"abandoned_at,omitempty"`
}

func projectRunHistoryRecordV1(owner AppInvocationV1) RunHistoryRecordV1 {
	record := RunHistoryRecordV1{Run: owner}
	record.Run.RetentionAt = ""
	if owner.Phase == AppRunPhaseAbandonedV1 {
		record.AbandonedAt = owner.RetentionAt
	} else {
		record.SettledAt = owner.RetentionAt
	}
	return record
}
