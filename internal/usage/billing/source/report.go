package source

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/tyk-swe/olp/internal/domain/pricing"
)

var errBudget = errors.New("import pass budget exceeded")

type Resume struct {
	Period    time.Time
	Remaining int
}

type Period struct {
	Days     Days
	Revision *Revision
}

type Revision struct {
	PeriodStart time.Time
	ID          string
	OrderingAt  time.Time
	Replaces    *Window
}

type Window struct {
	From time.Time
	To   time.Time
}

func (p Period) Coverage() (from, through *time.Time) {
	if p.Revision != nil && p.Revision.Replaces != nil {
		window := *p.Revision.Replaces
		if !window.From.Before(window.To) {
			return nil, nil
		}
		last := window.To.AddDate(0, 0, -1)
		return &window.From, &last
	}
	days := p.Days.Days()
	if len(days) == 0 {
		return nil, nil
	}
	return &days[0], &days[len(days)-1]
}

type Line struct {
	Item     string
	Currency string
	Amount   decimal.Decimal
}

type lineKey struct {
	item     string
	currency string
}

type Days struct {
	lines map[time.Time]map[lineKey]decimal.Decimal
}

func newDays() Days {
	return Days{lines: map[time.Time]map[lineKey]decimal.Decimal{}}
}

func day(t time.Time) time.Time {
	return t.UTC().Truncate(24 * time.Hour)
}

func (d *Days) include(t time.Time) {
	if d.lines[day(t)] == nil {
		d.lines[day(t)] = map[lineKey]decimal.Decimal{}
	}
}

func (d Days) has(t time.Time) bool {
	_, ok := d.lines[day(t)]
	return ok
}

func (d *Days) add(t time.Time, label, currency string, amount decimal.Decimal) error {
	code, ok := currencyCode(currency)
	if !ok {
		return fail(CodeResponse, errors.New("vendor reported an invalid currency"))
	}
	d.include(t)
	key := lineKey{item: lineItem(label), currency: code}
	d.lines[day(t)][key] = d.lines[day(t)][key].Add(amount)
	return nil
}

func (d Days) size(t time.Time) int {
	return len(d.lines[day(t)])
}

func (d Days) Days() []time.Time {
	return slices.SortedFunc(maps.Keys(d.lines), time.Time.Compare)
}

func (d Days) Lines(t time.Time) []Line {
	lines := d.lines[day(t)]
	if len(lines) == 0 {
		return nil
	}
	keys := slices.SortedFunc(maps.Keys(lines), func(a, b lineKey) int {
		return cmp.Or(cmp.Compare(a.item, b.item), cmp.Compare(a.currency, b.currency))
	})
	out := make([]Line, len(keys))
	for i, key := range keys {
		out[i] = Line{Item: key.item, Currency: key.currency, Amount: lines[key]}
	}
	return out
}

func currencyCode(currency string) (string, bool) {
	code := strings.ToUpper(currency)
	return code, len(currency) == 3 && pricing.ValidCurrency(code)
}

func lineItem(label string) string {
	runes := []rune(cmp.Or(label, "unspecified"))
	if len(runes) <= 256 {
		return string(runes)
	}
	digest := sha256.Sum256([]byte(label))
	return string(runes[:191]) + "-" + hex.EncodeToString(digest[:])
}

func monthStart(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func pendingMonths(req Cloud) []time.Time {
	first := monthStart(req.Earliest)
	var months []time.Time
	for month := monthStart(req.Today); !month.Before(first); month = month.AddDate(0, -1, 0) {
		if !slices.ContainsFunc(req.Completed, month.Equal) {
			months = append(months, month)
		}
	}
	return months
}

func walkMonths(req Cloud, months []time.Time, limit int, read func(month time.Time) error) (*Resume, error) {
	order := monthOrder(req, months)
	var failure error
	for index, month := range order {
		var err error
		if index >= limit {
			err = errBudget
		} else {
			err = read(month)
		}
		switch {
		case err == nil:
		case errors.Is(err, errBudget) && index > 0 && failure == nil:
			return &Resume{Period: month, Remaining: len(order) - index}, nil
		case failure == nil:
			failure = err
		}
	}
	return nil, failure
}

func monthOrder(req Cloud, months []time.Time) []time.Time {
	if len(months) == 0 {
		return nil
	}
	if req.Resume != nil {
		if index := slices.IndexFunc(months, req.Resume.Period.Equal); index >= 0 {
			return slices.Concat(months[index:], months[:index])[:min(req.Resume.Remaining, len(months))]
		}
	}
	start := req.Failures % len(months)
	return slices.Concat(months[start:], months[:start])
}

func minTime(first time.Time, rest ...time.Time) time.Time {
	best := first
	for _, t := range rest {
		if t.Before(best) {
			best = t
		}
	}
	return best
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func sortedStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}
