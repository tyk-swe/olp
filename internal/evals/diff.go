package evals

import (
	"strings"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

// ParseDiffStatus validates the optional status query parameter for run diffs.
func ParseDiffStatus(raw string) (string, error) {
	status := strings.ToLower(strings.TrimSpace(raw))
	if status == "" {
		return DiffStatusAll, nil
	}
	switch status {
	case DiffStatusAll, DiffStatusChanged, DiffStatusRegressed, DiffStatusImproved, DiffStatusUnchanged:
		return status, nil
	default:
		return "", problem.Invalid("status", "Use all, changed, regressed, improved, or unchanged.")
	}
}

// ComputeRunDiff aligns baseline and candidate run results by item_id, computes
// aggregate summary deltas across all items, and filters the returned item list
// according to statusFilter.
func ComputeRunDiff(
	baseline EvalRun,
	baselineRows []EvalRunResultWithInput,
	candidate EvalRun,
	candidateRows []EvalRunResultWithInput,
	statusFilter string,
) EvalRunDiff {
	if statusFilter == "" {
		statusFilter = DiffStatusAll
	}

	candidateByItem := make(map[string]EvalRunResultWithInput, len(candidateRows))
	for _, row := range candidateRows {
		candidateByItem[row.ItemID] = row
	}

	seen := make(map[string]struct{}, len(baselineRows)+len(candidateRows))
	allItems := make([]EvalRunDiffItem, 0, len(baselineRows)+len(candidateRows))

	for _, base := range baselineRows {
		seen[base.ItemID] = struct{}{}
		if cand, ok := candidateByItem[base.ItemID]; ok {
			allItems = append(allItems, buildSharedDiffItem(base, cand))
		} else {
			allItems = append(allItems, buildBaselineOnlyDiffItem(base))
		}
	}
	for _, cand := range candidateRows {
		if _, ok := seen[cand.ItemID]; ok {
			continue
		}
		allItems = append(allItems, buildCandidateOnlyDiffItem(cand))
	}

	summary := EvalRunDiffSummary{
		TotalItems:   len(allItems),
		CostDeltaUSD: candidate.EstimatedCostUSD - baseline.EstimatedCostUSD,
	}
	if baseline.TotalItems > 0 {
		rate := float64(baseline.PassedItems) / float64(baseline.TotalItems)
		summary.BaselinePassRate = &rate
	}
	if candidate.TotalItems > 0 {
		rate := float64(candidate.PassedItems) / float64(candidate.TotalItems)
		summary.CandidatePassRate = &rate
	}
	if summary.BaselinePassRate != nil && summary.CandidatePassRate != nil {
		delta := *summary.CandidatePassRate - *summary.BaselinePassRate
		summary.PassRateDelta = &delta
	}
	if baseline.MeanLatencyMS != nil && candidate.MeanLatencyMS != nil {
		delta := *candidate.MeanLatencyMS - *baseline.MeanLatencyMS
		summary.MeanLatencyDeltaMS = &delta
	}

	filtered := make([]EvalRunDiffItem, 0, len(allItems))
	for _, item := range allItems {
		if item.Classification != DiffClassUnchanged {
			summary.Changed++
		}
		switch item.Classification {
		case DiffClassRegressed:
			summary.SharedItems++
			summary.Regressed++
		case DiffClassImproved:
			summary.SharedItems++
			summary.Improved++
		case DiffClassChanged:
			summary.SharedItems++
		case DiffClassUnchanged:
			summary.SharedItems++
			summary.Unchanged++
		case DiffClassBaselineOnly:
			summary.BaselineOnly++
			summary.Unmatched++
		case DiffClassCandidateOnly:
			summary.CandidateOnly++
			summary.Unmatched++
		}

		if matchesDiffFilter(item.Classification, statusFilter) {
			filtered = append(filtered, item)
		}
	}

	return EvalRunDiff{
		Baseline:  baseline,
		Candidate: candidate,
		Summary:   summary,
		Items:     filtered,
	}
}

func buildSharedDiffItem(base, cand EvalRunResultWithInput) EvalRunDiffItem {
	input := cand.Input
	if input == "" {
		input = base.Input
	}

	var latencyDelta *int
	if base.LatencyMS != nil && cand.LatencyMS != nil {
		d := *cand.LatencyMS - *base.LatencyMS
		latencyDelta = &d
	}
	var costDelta *float64
	if base.EstimatedCostUSD != nil && cand.EstimatedCostUSD != nil {
		d := *cand.EstimatedCostUSD - *base.EstimatedCostUSD
		costDelta = &d
	}

	item := EvalRunDiffItem{
		ItemID:                  base.ItemID,
		StatusChanged:           base.Status != cand.Status,
		OutputChanged:           base.OutputText != cand.OutputText,
		Input:                   input,
		BaselineExpectedOutput:  base.ExpectedOutput,
		CandidateExpectedOutput: cand.ExpectedOutput,
		BaselineStatus:          base.Status,
		CandidateStatus:         cand.Status,
		BaselineOutput:          base.OutputText,
		CandidateOutput:         cand.OutputText,
		BaselineError:           base.ErrorMessage,
		CandidateError:          cand.ErrorMessage,
		BaselineLatencyMS:       base.LatencyMS,
		CandidateLatencyMS:      cand.LatencyMS,
		LatencyDeltaMS:          latencyDelta,
		BaselineCostUSD:         base.EstimatedCostUSD,
		CandidateCostUSD:        cand.EstimatedCostUSD,
		CostDeltaUSD:            costDelta,
		Graders:                 alignGraderDiffs(base.GraderResults, cand.GraderResults),
	}
	item.Classification = classifySharedItem(item)
	return item
}

func buildBaselineOnlyDiffItem(base EvalRunResultWithInput) EvalRunDiffItem {
	return EvalRunDiffItem{
		ItemID:                 base.ItemID,
		Classification:         DiffClassBaselineOnly,
		StatusChanged:          true,
		OutputChanged:          true,
		Input:                  base.Input,
		BaselineExpectedOutput: base.ExpectedOutput,
		BaselineStatus:         base.Status,
		BaselineOutput:         base.OutputText,
		BaselineError:          base.ErrorMessage,
		BaselineLatencyMS:      base.LatencyMS,
		BaselineCostUSD:        base.EstimatedCostUSD,
		Graders:                alignGraderDiffs(base.GraderResults, nil),
	}
}

func buildCandidateOnlyDiffItem(cand EvalRunResultWithInput) EvalRunDiffItem {
	return EvalRunDiffItem{
		ItemID:                  cand.ItemID,
		Classification:          DiffClassCandidateOnly,
		StatusChanged:           true,
		OutputChanged:           true,
		Input:                   cand.Input,
		CandidateExpectedOutput: cand.ExpectedOutput,
		CandidateStatus:         cand.Status,
		CandidateOutput:         cand.OutputText,
		CandidateError:          cand.ErrorMessage,
		CandidateLatencyMS:      cand.LatencyMS,
		CandidateCostUSD:        cand.EstimatedCostUSD,
		Graders:                 alignGraderDiffs(nil, cand.GraderResults),
	}
}

func classifySharedItem(item EvalRunDiffItem) string {
	basePassed := item.BaselineStatus == "passed"
	candPassed := item.CandidateStatus == "passed"
	switch {
	case basePassed && !candPassed:
		return DiffClassRegressed
	case !basePassed && candPassed:
		return DiffClassImproved
	case item.StatusChanged || item.OutputChanged || gradersChanged(item.Graders):
		return DiffClassChanged
	default:
		return DiffClassUnchanged
	}
}

func alignGraderDiffs(baseGraders, candGraders []GraderResult) []EvalRunDiffGrader {
	if len(baseGraders) == 0 && len(candGraders) == 0 {
		return []EvalRunDiffGrader{}
	}
	// Grader names need not be unique, so the nth baseline grader of a name
	// pairs with the nth candidate grader of that name.
	candByName := make(map[string][]int, len(candGraders))
	for i, g := range candGraders {
		candByName[g.Name] = append(candByName[g.Name], i)
	}
	paired := make([]bool, len(candGraders))
	out := make([]EvalRunDiffGrader, 0, len(baseGraders)+len(candGraders))

	for _, bg := range baseGraders {
		bp := bg.Passed
		bs := bg.Score
		diff := EvalRunDiffGrader{
			Name:           bg.Name,
			Type:           bg.Type,
			BaselinePassed: &bp,
			BaselineScore:  &bs,
			BaselineReason: bg.Reason,
		}
		if at := candByName[bg.Name]; len(at) > 0 {
			cg := candGraders[at[0]]
			candByName[bg.Name] = at[1:]
			paired[at[0]] = true
			cp := cg.Passed
			cs := cg.Score
			delta := cs - bs
			diff.CandidatePassed = &cp
			diff.CandidateScore = &cs
			diff.ScoreDelta = &delta
			diff.CandidateReason = cg.Reason
		}
		out = append(out, diff)
	}
	for i, cg := range candGraders {
		if paired[i] {
			continue
		}
		cp := cg.Passed
		cs := cg.Score
		out = append(out, EvalRunDiffGrader{
			Name:            cg.Name,
			Type:            cg.Type,
			CandidatePassed: &cp,
			CandidateScore:  &cs,
			CandidateReason: cg.Reason,
		})
	}
	return out
}

func gradersChanged(graders []EvalRunDiffGrader) bool {
	for _, g := range graders {
		if g.BaselinePassed == nil || g.CandidatePassed == nil {
			return true
		}
		if *g.BaselinePassed != *g.CandidatePassed {
			return true
		}
		if g.ScoreDelta != nil && *g.ScoreDelta != 0 {
			return true
		}
	}
	return false
}

func matchesDiffFilter(classification, statusFilter string) bool {
	switch statusFilter {
	case DiffStatusChanged:
		return classification != DiffClassUnchanged
	case DiffStatusRegressed:
		return classification == DiffClassRegressed
	case DiffStatusImproved:
		return classification == DiffClassImproved
	case DiffStatusUnchanged:
		return classification == DiffClassUnchanged
	default:
		return true
	}
}
