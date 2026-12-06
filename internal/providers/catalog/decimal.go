package catalog

import (
	"regexp"
	"strconv"
	"time"
)

type Decimal string

var decimal = regexp.MustCompile(`^(0|[1-9][0-9]{0,11})(\.[0-9]{0,11}[1-9])?$`)

func (d Decimal) Valid() bool { return decimal.MatchString(string(d)) }

func (d Decimal) Float64() (float64, error) { return strconv.ParseFloat(string(d), 64) }

func (d Decimal) String() string { return string(d) }

type Date string

func (d Date) Valid() bool {
	parsed, err := time.Parse(time.DateOnly, string(d))
	return err == nil && parsed.Format(time.DateOnly) == string(d)
}

func (d Date) Time() time.Time {
	parsed, _ := time.Parse(time.DateOnly, string(d))
	return parsed
}
