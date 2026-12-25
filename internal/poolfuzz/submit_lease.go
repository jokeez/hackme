package poolfuzz

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

type workLeaseState struct {
	Status     string
	Owner      string
	LeaseUntil int64
	Miner      string
	InputN     uint64
}

func (s *Service) loadWorkLeaseState(ctx context.Context, campaignID string, itemID int64) (workLeaseState, error) {
	var st workLeaseState
	if s == nil || s.DB == nil {
		return st, fmt.Errorf("poolfuzz: no database")
	}
	err := s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(status,''), COALESCE(lease_owner,''), COALESCE(lease_until,0),
		        COALESCE(miner_address,''), COALESCE(input_n,0)
		   FROM fuzz_work_items WHERE id=? AND campaign_id=?`,
		itemID, campaignID).Scan(&st.Status, &st.Owner, &st.LeaseUntil, &st.Miner, &st.InputN)
	if err == sql.ErrNoRows {
		return st, fmt.Errorf("poolfuzz: work item not found")
	}
	if err != nil {
		return st, err
	}
	st.Status = strings.TrimSpace(st.Status)
	st.Owner = strings.TrimSpace(st.Owner)
	st.Miner = strings.TrimSpace(st.Miner)
	return st, nil
}

// requireActiveSubmitLease fails closed unless this worker still holds an unexpired lease.
func requireActiveSubmitLease(st workLeaseState, workerID string, now int64) error {
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return fmt.Errorf("poolfuzz: worker_id required")
	}
	if st.Status != "leased" {
		if st.Status == "pending" {
			return fmt.Errorf("poolfuzz: work item not leased (claim first)")
		}
		if st.Status == "" {
			return fmt.Errorf("poolfuzz: work item not found")
		}
		return fmt.Errorf("poolfuzz: work item not leased by worker")
	}
	if st.Owner != "" && st.Owner != workerID {
		return fmt.Errorf("poolfuzz: work item leased by another worker")
	}
	if st.Owner != workerID {
		return fmt.Errorf("poolfuzz: work item not leased by worker")
	}
	if now <= 0 {
		now = time.Now().Unix()
	}
	if st.LeaseUntil < now {
		return fmt.Errorf("poolfuzz: work item lease expired")
	}
	return nil
}

func submitRetryAllowed(st workLeaseState) bool {
	switch st.Status {
	case "done", "cancelled", workStatusReplayPending:
		return true
	default:
		return false
	}
}

func retryMinerMatches(st workLeaseState, miner string) bool {
	return strings.TrimSpace(miner) == strings.TrimSpace(st.Miner)
}

// submitEvalHook runs after the start-of-submit lease check and before eval.
// Tests use it to expire a lease while submit is in flight. Production leaves it nil.
var submitEvalHook func()
