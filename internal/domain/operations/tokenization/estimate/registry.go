package estimate

import (
	"math"
	"strings"
	"unicode/utf8"
)

type Family string

const (
	FamilyOpenAIO200k  Family = "openai-o200k"
	FamilyOpenAICL100k Family = "openai-cl100k"
	FamilyAnthropic    Family = "anthropic"
	FamilyGemini       Family = "gemini"
	FamilyOther        Family = "other"
)

type Provenance string

const (
	ProvenanceTokenizer  Provenance = "tokenizer"
	ProvenanceCalibrated Provenance = "calibrated"
	ProvenanceHeuristic  Provenance = "heuristic"
)

const CharsPerToken = 4

func HeuristicTokens(text string) int64 {
	return int64((utf8.RuneCountInString(text) + CharsPerToken - 1) / CharsPerToken)
}

func HeuristicBytesTokens(n int) int64 {
	return int64((n + CharsPerToken - 1) / CharsPerToken)
}

type Counter struct {
	family   Family
	encoding *Encoding
	factor   float64
}

func ForModel(model string, factors map[Family]float64) Counter {
	switch family := FamilyOf(model); family {
	case FamilyOpenAIO200k:
		return Counter{family: family, encoding: O200kBase}
	case FamilyOpenAICL100k:
		return Counter{family: family, encoding: CL100kBase}
	case FamilyAnthropic, FamilyGemini:
		return Counter{family: family, factor: factors[family]}
	default:
		return Counter{family: FamilyOther, factor: factors[FamilyOther]}
	}
}

func (c Counter) scale(heuristic int64) (int64, Provenance) {
	if c.factor <= 0 || c.factor == 1 {
		return heuristic, ProvenanceHeuristic
	}
	return int64(math.Ceil(float64(heuristic) * c.factor)), ProvenanceCalibrated
}

func (c Counter) Family() Family {
	if c.family == "" {
		return FamilyOther
	}
	return c.family
}

func (c Counter) Count(text string) (int64, Provenance) {
	m := c.Meter()
	m.Add(text)
	return m.Total()
}

func FamilyOf(model string) Family {
	name := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimPrefix(name, "ft:")
	if i := strings.IndexByte(name, ':'); i >= 0 {
		name = name[:i]
	}
	if family, ok := openAIFamily(name); ok {
		return family
	}
	switch {
	case hasPart(name, "claude"):
		return FamilyAnthropic
	case hasPart(name, "gemini"):
		return FamilyGemini
	}
	return FamilyOther
}

var (
	openAIExact = map[string]Family{
		"o1": FamilyOpenAIO200k, "o3": FamilyOpenAIO200k, "o4-mini": FamilyOpenAIO200k,
		"gpt-5": FamilyOpenAIO200k, "gpt-4.1": FamilyOpenAIO200k, "gpt-4o": FamilyOpenAIO200k,
		"gpt-4": FamilyOpenAICL100k, "gpt-3.5-turbo": FamilyOpenAICL100k, "gpt-3.5": FamilyOpenAICL100k,
		"gpt-35-turbo": FamilyOpenAICL100k, "davinci-002": FamilyOpenAICL100k, "babbage-002": FamilyOpenAICL100k,
		"text-embedding-ada-002": FamilyOpenAICL100k, "text-embedding-3-small": FamilyOpenAICL100k,
		"text-embedding-3-large": FamilyOpenAICL100k,
	}
	openAIPrefixes = []struct {
		prefix string
		family Family
	}{
		{"o1-", FamilyOpenAIO200k}, {"o3-", FamilyOpenAIO200k}, {"o4-mini-", FamilyOpenAIO200k},
		{"gpt-5", FamilyOpenAIO200k}, {"gpt-4.5-", FamilyOpenAIO200k}, {"gpt-4.1-", FamilyOpenAIO200k},
		{"chatgpt-4o-", FamilyOpenAIO200k}, {"gpt-4o-", FamilyOpenAIO200k}, {"gpt-oss-", FamilyOpenAIO200k},
		{"gpt-4-", FamilyOpenAICL100k}, {"gpt-3.5-turbo-", FamilyOpenAICL100k}, {"gpt-35-turbo-", FamilyOpenAICL100k},
	}
)

func openAIFamily(name string) (Family, bool) {
	if family, ok := openAIExact[name]; ok {
		return family, true
	}
	for _, p := range openAIPrefixes {
		if strings.HasPrefix(name, p.prefix) {
			return p.family, true
		}
	}
	return "", false
}

func hasPart(name, part string) bool {
	for from := 0; from < len(name); {
		i := strings.Index(name[from:], part)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(part)
		if (start == 0 || !isAlnum(name[start-1])) && (end == len(name) || !isAlnum(name[end])) {
			return true
		}
		from = start + 1
	}
	return false
}

func isAlnum(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= '0' && b <= '9'
}
