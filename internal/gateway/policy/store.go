package policy

import "time"

// UsageRecord is one persisted policy usage event.
type UsageRecord struct {
	At          time.Time
	PolicyID    string
	BucketKey   string
	Fingerprint string
	Requests    float64
	Tokens      float64
	CostUSD     float64
}

// Store persists policy metering state across daemon restarts.
type Store interface {
	RecordPolicyUsage(rec UsageRecord) error
	LoadPolicyUsage(policyID, fingerprint string, since time.Time) ([]UsageRecord, error)
	ReconcilePolicyUsage(keep map[string]string) error
	PrunePolicyUsage(before time.Time) error
}
