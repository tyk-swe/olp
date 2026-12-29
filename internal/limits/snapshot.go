package limits

import (
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

type Windows struct {
	DailyStart   time.Time
	DailyEnd     time.Time
	DailyID      int64
	WeeklyStart  time.Time
	WeeklyEnd    time.Time
	WeeklyID     int64
	MonthlyStart time.Time
	MonthlyEnd   time.Time
	MonthlyID    int64
	TotalStart   time.Time
	TotalEnd     time.Time
	TotalID      int64
	HasTotal     bool
	// Only a full ledger rebuild can replace an overlapping total calendar.
	// Incremental usage snapshots leave this timestamp unset.
	TotalReconciledAt time.Time
}

func (w Windows) validate() error {
	for _, id := range [...]int64{w.DailyID, w.WeeklyID, w.MonthlyID} {
		if id < 0 || id > MaxCounter {
			return errors.New("cost snapshot window IDs exceed the Valkey Lua integer range")
		}
	}
	for _, period := range [...][2]time.Time{{w.DailyStart, w.DailyEnd}, {w.MonthlyStart, w.MonthlyEnd}, {w.WeeklyStart, w.WeeklyEnd}} {
		if period[0].IsZero() || !period[1].After(period[0]) || period[0].UnixMilli() < 0 || period[1].UnixMilli() > MaxCounter {
			return errors.New("invalid budget calendar bounds")
		}
	}
	if w.HasTotal {
		if w.TotalID < 0 || w.TotalID > MaxCounter {
			return errors.New("total cost snapshot window ID exceeds the Valkey Lua integer range")
		}
		if w.TotalStart.IsZero() || !w.TotalEnd.After(w.TotalStart) || w.TotalStart.UnixMilli() < 0 || w.TotalEnd.UnixMilli() > MaxCounter {
			return errors.New("invalid total budget window bounds")
		}
	}
	return nil
}

type Snapshot struct {
	OwnerID               string
	Basis                 Basis
	Windows               Windows
	DailyAccrued          string
	WeeklyAccrued         string
	MonthlyAccrued        string
	TotalAccrued          string
	DailyRolloverCredit   string
	WeeklyRolloverCredit  string
	MonthlyRolloverCredit string
	TotalRolloverCredit   string
	UnpricedAttempts      int64
	RequestID             string
	ForceReset            bool
}

func (s Snapshot) Validate() error {
	if !s.Basis.Valid() {
		return fmt.Errorf("cost snapshot basis %q is not valid", s.Basis)
	}
	if _, err := uuid.Parse(s.OwnerID); err != nil {
		return fmt.Errorf("cost snapshot owner ID %q is not a UUID", s.OwnerID)
	}
	if err := s.Windows.validate(); err != nil {
		return err
	}
	if !ValidDecimal(s.WeeklyAccrued) {
		return fmt.Errorf("weekly accrued cost %q is not a non-negative decimal with at most 12 fractional digits", s.WeeklyAccrued)
	}
	if !ValidDecimal(s.DailyAccrued) {
		return fmt.Errorf("daily accrued cost %q is not a non-negative decimal with at most 12 fractional digits", s.DailyAccrued)
	}
	if !ValidDecimal(s.MonthlyAccrued) {
		return fmt.Errorf("monthly accrued cost %q is not a non-negative decimal with at most 12 fractional digits", s.MonthlyAccrued)
	}
	if s.Windows.HasTotal && !ValidDecimal(s.TotalAccrued) {
		return fmt.Errorf("total accrued cost %q is not a non-negative decimal with at most 12 fractional digits", s.TotalAccrued)
	}
	for _, credit := range [...]struct {
		name, value string
	}{
		{"daily", s.DailyRolloverCredit},
		{"weekly", s.WeeklyRolloverCredit},
		{"monthly", s.MonthlyRolloverCredit},
		{"total", s.TotalRolloverCredit},
	} {
		if credit.value != "" && !ValidDecimal(credit.value) {
			return fmt.Errorf("%s rollover credit %q is not a non-negative decimal with at most 12 fractional digits", credit.name, credit.value)
		}
	}
	if s.UnpricedAttempts < 0 || s.UnpricedAttempts > MaxCounter {
		return fmt.Errorf("unpriced attempt count %d exceeds the Valkey Lua integer range", s.UnpricedAttempts)
	}
	if s.RequestID == "" {
		return nil
	}
	if _, err := uuid.Parse(s.RequestID); err != nil {
		return fmt.Errorf("cost snapshot request ID %q is not a UUID", s.RequestID)
	}
	return nil
}

type Installed struct{ Daily, Monthly bool }
