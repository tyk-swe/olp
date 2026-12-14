package runner

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/runner/provider"
)

func recordUsage(ctx context.Context, tx pgx.Tx, id string, quota *provider.UsageResult) error {
	if quota == nil || quota.NotRead {
		return nil
	}
	now := time.Now().UTC()
	value := allowance(quota.Windows, now)
	if len(value.Windows) == 0 {
		return nil
	}
	if err := value.Validate(); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE olp.code_accounts SET allowance=$2,allowance_read_at=$3 WHERE runner_id=$1`, id, value, now)
	return err
}

func allowance(readings []provider.UsageWindow, at time.Time) code.Allowance {
	windows := make([]code.AllowanceWindow, 0, min(len(readings), code.MaxAllowanceWindows))
	for i, w := range readings {
		if len(windows) >= code.MaxAllowanceWindows {
			break
		}
		if w.Model != "" || len(w.Models) > 0 || len(w.NotModels) > 0 || w.Used == nil || *w.Used < 0 || *w.Used > 1<<53-1 || math.IsNaN(*w.Used) {
			continue
		}
		name, valid := code.NormalizeLimitID(w.Name)
		window := code.AllowanceWindow{LimitID: fmt.Sprintf("plugin_%d", i), Window: "primary", Unit: code.AllowanceUnitPercent, Evidence: code.AllowanceEvidenceActive, UsedPercent: *w.Used, RemainingPercent: max(0, 100-*w.Used), ObservedAt: at}
		if valid && len(name) < 70 {
			window.LimitID += "_" + name
		}
		if w.Span >= 60 && w.Span <= 365*24*3600 {
			window.WindowMinutes = new(int64(w.Span / 60))
			switch w.Span {
			case 5 * 3600:
				window.Window = "five_hour"
			case 7 * 24 * 3600:
				window.Window = "weekly"
			}
		}
		if reset, err := time.Parse(time.RFC3339, w.ResetsAt); err == nil && reset.Unix() > 0 && reset.Year() <= 9999 {
			window.ResetsAt = &reset
		} else if w.ResetSecs > 0 && w.ResetSecs <= 365*24*3600 {
			window.ResetsAt = new(at.Add(time.Duration(w.ResetSecs) * time.Second))
		}
		windows = append(windows, window)
	}
	return code.Allowance{Windows: windows, ObservedAt: at}
}
