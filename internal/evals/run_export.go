package evals

import (
	"encoding/csv"
	"encoding/json"
	"io"
	"iter"
	"strconv"
	"time"

	"github.com/tyk-swe/olp/internal/platform/exportfmt"
)

// WriteRunResultsJSONL streams one compact JSON object per result row, with the
// dataset item input, directly to w without buffering the full result set.
func WriteRunResultsJSONL(w io.Writer, rows iter.Seq2[EvalRunResultWithInput, error]) error {
	for res, err := range rows {
		if err != nil {
			return err
		}
		if res.GraderResults == nil {
			res.GraderResults = []GraderResult{}
		}
		line, err := json.Marshal(res)
		if err != nil {
			return err
		}
		if _, err := w.Write(line); err != nil {
			return err
		}
		if _, err := w.Write([]byte{'\n'}); err != nil {
			return err
		}
	}
	return nil
}

// WriteRunResultsCSV streams RFC 4180 CSV rows directly to w with dynamic
// per-grader columns derived from the run's configured graders and formula
// injection sanitization applied to every cell. Graders sharing a name get one
// column set each: "name", then "name#2", in configuration order.
func WriteRunResultsCSV(w io.Writer, graders []GraderConfig, rows iter.Seq2[EvalRunResultWithInput, error]) error {
	columns := graderColumns(graders)

	header := make([]string, 0, 12+len(columns)*3)
	header = append(header,
		"id",
		"run_id",
		"item_id",
		"status",
		"input",
		"expected_output",
		"output_text",
		"latency_ms",
		"estimated_cost_usd",
		"error_message",
		"created_at",
		"grader_results",
	)
	for _, col := range columns {
		label := col.name
		if col.nth > 0 {
			label += "#" + strconv.Itoa(col.nth+1)
		}
		header = append(header,
			"grader:"+label+":passed",
			"grader:"+label+":score",
			"grader:"+label+":reason",
		)
	}
	for i, cell := range header {
		header[i] = exportfmt.SanitizeCSVCell(cell)
	}

	writer := csv.NewWriter(w)
	writer.UseCRLF = true
	if err := writer.Write(header); err != nil {
		return err
	}

	for res, err := range rows {
		if err != nil {
			return err
		}
		if res.GraderResults == nil {
			res.GraderResults = []GraderResult{}
		}
		gradersJSON, err := json.Marshal(res.GraderResults)
		if err != nil {
			return err
		}

		latency := ""
		if res.LatencyMS != nil {
			latency = strconv.Itoa(*res.LatencyMS)
		}
		cost := ""
		if res.EstimatedCostUSD != nil {
			cost = strconv.FormatFloat(*res.EstimatedCostUSD, 'f', -1, 64)
		}

		record := make([]string, 0, len(header))
		record = append(record,
			res.ID,
			res.RunID,
			res.ItemID,
			res.Status,
			res.Input,
			res.ExpectedOutput,
			res.OutputText,
			latency,
			cost,
			res.ErrorMessage,
			res.CreatedAt.UTC().Format(time.RFC3339Nano),
			string(gradersJSON),
		)

		if len(columns) > 0 {
			byName := make(map[string][]GraderResult, len(res.GraderResults))
			for _, gr := range res.GraderResults {
				byName[gr.Name] = append(byName[gr.Name], gr)
			}
			for _, col := range columns {
				if named := byName[col.name]; col.nth < len(named) {
					gr := named[col.nth]
					record = append(record,
						strconv.FormatBool(gr.Passed),
						strconv.FormatFloat(gr.Score, 'f', -1, 64),
						gr.Reason,
					)
				} else {
					record = append(record, "", "", "")
				}
			}
		}

		for i, cell := range record {
			record[i] = exportfmt.SanitizeCSVCell(cell)
		}
		if err := writer.Write(record); err != nil {
			return err
		}
		writer.Flush()
		if err := writer.Error(); err != nil {
			return err
		}
	}

	writer.Flush()
	return writer.Error()
}

// graderColumn identifies the nth (from zero) configured grader of a name.
type graderColumn struct {
	name string
	nth  int
}

func graderColumns(graders []GraderConfig) []graderColumn {
	seen := make(map[string]int, len(graders))
	columns := make([]graderColumn, 0, len(graders))
	for _, g := range graders {
		columns = append(columns, graderColumn{name: g.Name, nth: seen[g.Name]})
		seen[g.Name]++
	}
	return columns
}
