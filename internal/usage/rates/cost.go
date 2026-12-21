package rates

import (
	"math/big"
	"math/bits"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/usage"
)

const (
	costDigits     = 12
	mediaDigits    = 6
	quotientDigits = costDigits + 6
)

var (
	bigOne           = big.NewInt(1)
	bigTwo           = big.NewInt(2)
	bigTen           = big.NewInt(10)
	big500K          = big.NewInt(500_000)
	big999999        = big.NewInt(999_999)
	costUnit         = new(big.Int).Exp(bigTen, big.NewInt(costDigits), nil)
	costUnitMinusOne = new(big.Int).Sub(costUnit, bigOne)
	halfCostUnit     = new(big.Int).Quo(costUnit, bigTwo)
	perMillion       = big.NewInt(1_000_000)
	maxCostUnits     = new(big.Int).Sub(new(big.Int).Exp(bigTen, big.NewInt(24), nil), bigOne)
	pow10Table       = func() [quotientDigits + 1]*big.Int {
		var t [quotientDigits + 1]*big.Int
		t[0] = bigOne
		for i := 1; i < len(t); i++ {
			t[i] = new(big.Int).Mul(t[i-1], bigTen)
		}
		return t
	}()
)

var (
	fieldInput            = rateField{"input_per_million", func(s *rateSet) *big.Int { return s.input }}
	fieldCached           = rateField{"cached_input_per_million", func(s *rateSet) *big.Int { return s.cached }}
	fieldCacheWrite       = rateField{"cache_write_input_per_million", func(s *rateSet) *big.Int { return s.cacheWrite }}
	fieldCacheWrite5m     = rateField{"cache_write_5m_input_per_million", func(s *rateSet) *big.Int { return s.cacheWrite5m }}
	fieldCacheWrite1h     = rateField{"cache_write_1h_input_per_million", func(s *rateSet) *big.Int { return s.cacheWrite1h }}
	fieldOutput           = rateField{"output_per_million", func(s *rateSet) *big.Int { return s.output }}
	fieldAudioInput       = rateField{"audio_input_per_million", func(s *rateSet) *big.Int { return s.audioInput }}
	fieldCachedAudioInput = rateField{"cached_audio_input_per_million", func(s *rateSet) *big.Int { return s.cachedAudioInput }}
	fieldAudioOutput      = rateField{"audio_output_per_million", func(s *rateSet) *big.Int { return s.audioOutput }}
	fieldImageInput       = rateField{"image_input_per_million", func(s *rateSet) *big.Int { return s.imageInput }}
	fieldCachedImageInput = rateField{"cached_image_input_per_million", func(s *rateSet) *big.Int { return s.cachedImageInput }}
	fieldImageOutput      = rateField{"image_output_per_million", func(s *rateSet) *big.Int { return s.imageOutput }}
)

// The fallback chains every input share bills through: the share's own rate,
// then the rates a vendor that publishes only text rates charges it at.
var (
	chainText        = []rateField{fieldInput}
	chainCached      = []rateField{fieldCached, fieldInput}
	chainCachedAudio = []rateField{fieldCachedAudioInput, fieldCached, fieldInput}
	chainCachedImage = []rateField{fieldCachedImageInput, fieldCached, fieldInput}
	chainAudio       = []rateField{fieldAudioInput, fieldInput}
	chainImage       = []rateField{fieldImageInput, fieldInput}
	chainWrite       = []rateField{fieldCacheWrite, fieldInput}
	chainWrite5m     = []rateField{fieldCacheWrite5m, fieldCacheWrite, fieldInput}
	chainWrite1h     = []rateField{fieldCacheWrite1h, fieldCacheWrite, fieldInput}
	chainOutput      = []rateField{fieldOutput}
	chainAudioOut    = []rateField{fieldAudioOutput, fieldOutput}
	chainImageOut    = []rateField{fieldImageOutput, fieldOutput}
)

func (r *priceRates) cost(u usage.AttemptUsage, startedAt time.Time, successful bool, discount *big.Int) (Cost, bool) {
	if !u.Evidence.Complete() {
		return Cost{}, false
	}
	res := r.evaluate(u, startedAt, successful, discount, false)
	if !res.Complete {
		return Cost{}, false
	}
	return res.Cost.ForStorage(), true
}

type tokenCollector func(field string, tokens int64, rate *big.Int)

type tokenShare struct {
	tokens int64
	chain  []rateField
}

func tokenCount(tokens *int64) int64 {
	if tokens == nil {
		return 0
	}
	return *tokens
}

func (r *priceRates) selectTier(input *int64) (*rateSet, *int64) {
	if input == nil {
		return &r.rateSet, nil
	}
	selected := &r.rateSet
	var matched *int64
	for index := range r.tiers {
		above := r.tiers[index].above
		if above < *input && (matched == nil || above > *matched) {
			selected = &r.tiers[index].rates
			matched = &r.tiers[index].above
		}
	}
	return selected, matched
}

func (r *priceRates) selectRates(input *int64) *rateSet {
	selected, _ := r.selectTier(input)
	return selected
}

func (r *priceRates) windowAt(at time.Time) *big.Int {
	if r.location == nil {
		return nil
	}
	local := at.In(r.location)
	day := (int(local.Weekday())+6)%7 + 1
	minutes := local.Hour()*60 + local.Minute()
	for index := range r.windows {
		window := &r.windows[index]
		if window.days[day] && minutes >= window.start && minutes < window.end {
			return window.multiplier
		}
	}
	return nil
}

func inputSharesAbsent(u usage.AttemptUsage) bool {
	return u.CachedInputTokens == nil && u.CacheWriteInputTokens == nil &&
		u.CacheWrite5MInputTokens == nil && u.CacheWrite1HInputTokens == nil &&
		u.AudioInputTokens == nil && u.CachedAudioInputTokens == nil &&
		u.ImageInputTokens == nil && u.CachedImageInputTokens == nil
}

func subtract1(total, a int64) (int64, bool) {
	if a < 0 || a > total {
		return 0, false
	}
	return total - a, true
}

func subtract2(total, a, b int64) (int64, bool) {
	if a < 0 || a > total {
		return 0, false
	}
	left := total - a
	if b < 0 || b > left {
		return 0, false
	}
	return left - b, true
}

func subtract4(total, a, b, c, d int64) (int64, bool) {
	left, ok := subtract2(total, a, b)
	if !ok {
		return 0, false
	}
	return subtract2(left, c, d)
}

func (s *rateSet) inputCharge(u usage.AttemptUsage, collect tokenCollector, charge *big.Int) bool {
	cached, write, write5m, write1h := tokenCount(u.CachedInputTokens), tokenCount(u.CacheWriteInputTokens),
		tokenCount(u.CacheWrite5MInputTokens), tokenCount(u.CacheWrite1HInputTokens)
	audio, cachedAudio := tokenCount(u.AudioInputTokens), tokenCount(u.CachedAudioInputTokens)
	image, cachedImage := tokenCount(u.ImageInputTokens), tokenCount(u.CachedImageInputTokens)
	audioUncached, audioOK := subtract1(audio, cachedAudio)
	imageUncached, imageOK := subtract1(image, cachedImage)
	cachedText, cachedOK := subtract2(cached, cachedAudio, cachedImage)
	writeText, writeOK := subtract2(write, write5m, write1h)
	text, textOK := subtract4(*u.InputTokens, cached, write, audioUncached, imageUncached)
	if !audioOK || !imageOK || !cachedOK || !writeOK || !textOK {
		return false
	}
	shares := [...]tokenShare{
		{text, chainText},
		{cachedText, chainCached},
		{cachedAudio, chainCachedAudio},
		{cachedImage, chainCachedImage},
		{audioUncached, chainAudio},
		{imageUncached, chainImage},
		{writeText, chainWrite},
		{write5m, chainWrite5m},
		{write1h, chainWrite1h},
	}
	return s.chargeShares(shares[:], collect, charge)
}

func (s *rateSet) chargeShares(shares []tokenShare, collect tokenCollector, charge *big.Int) bool {
	charge.SetInt64(0)
	var sumHi, sumLo uint64
	overflow := false
	var tok, tmp big.Int
	for _, share := range shares {
		if share.tokens < 0 {
			return false
		}
		if share.tokens == 0 {
			continue
		}
		rate, field := s.firstRate(share.chain)
		if rate == nil {
			return false
		}
		if collect != nil {
			collect(field, share.tokens, rate)
		}
		if !overflow && rate.IsUint64() {
			pHi, pLo := bits.Mul64(uint64(share.tokens), rate.Uint64())
			lo, carry := bits.Add64(sumLo, pLo, 0)
			hi, carry2 := bits.Add64(sumHi, pHi, carry)
			if carry2 == 0 {
				sumHi, sumLo = hi, lo
				continue
			}
			setUint128(charge, sumHi, sumLo)
			overflow = true
		} else if !overflow {
			setUint128(charge, sumHi, sumLo)
			overflow = true
		}
		tok.SetInt64(share.tokens)
		tmp.Mul(&tok, rate)
		charge.Add(charge, &tmp)
	}
	if !overflow && (sumHi != 0 || sumLo != 0) {
		setUint128(charge, sumHi, sumLo)
	}
	return true
}

func setUint128(dst *big.Int, hi, lo uint64) {
	if hi == 0 {
		dst.SetUint64(lo)
		return
	}
	dst.SetUint64(hi)
	dst.Lsh(dst, 64)
	var low big.Int
	low.SetUint64(lo)
	dst.Or(dst, &low)
}

func (s *rateSet) outputCharge(u usage.AttemptUsage, collect tokenCollector, charge *big.Int) bool {
	audio, image := tokenCount(u.AudioOutputTokens), tokenCount(u.ImageOutputTokens)
	text, ok := subtract2(*u.OutputTokens, audio, image)
	if !ok {
		return false
	}
	shares := [...]tokenShare{
		{text, chainOutput},
		{audio, chainAudioOut},
		{image, chainImageOut},
	}
	return s.chargeShares(shares[:], collect, charge)
}

// quotient divides a charge in units of 10^-12 by a million the way PostgreSQL's
// numeric division does, returning units of 10^-18. The result is exact when
// the quotient scale PostgreSQL selects reaches eighteen places, and rounded
// half up at that scale otherwise.
func quotient(charge *big.Int) *big.Int {
	if charge.Sign() == 0 {
		return charge
	}
	scale := quotientScale(charge)
	if scale >= quotientDigits {
		return charge
	}
	unit := pow10Table[quotientDigits-scale]
	var remainder big.Int
	charge.QuoRem(charge, unit, &remainder)
	if remainder.Lsh(&remainder, 1).Cmp(unit) >= 0 {
		charge.Add(charge, bigOne)
	}
	return charge.Mul(charge, unit)
}

// quotientScale is numeric_div's select_div_scale for a numerator holding
// charge x 10^-12 and a divisor of one million. PostgreSQL stores numerics in
// base 10000: the quotient keeps sixteen significant digits, estimated from the
// base-10000 weight and leading digit of each operand, and never fewer digits
// than the numerator's own twelve.
func quotientScale(charge *big.Int) int {
	var buf [64]byte
	digits := charge.Append(buf[:0], 10)
	var weight, leading int
	if len(digits) > costDigits {
		// The integer part has len-12 digits, grouped by four from the point.
		integer := len(digits) - costDigits
		weight = (integer - 1) / 4
		leading = atoiBytes(digits[:integer-4*weight])
	} else {
		pad := costDigits - len(digits)
		group := pad / 4
		weight = -(group + 1)
		leading = atoiBytes(digits[:(group+1)*4-pad])
	}
	// A million is the base-10000 digit 100 at weight 1.
	quotientWeight := weight - 1
	if leading <= 100 {
		quotientWeight--
	}
	return min(max(16-quotientWeight*4, costDigits), 1000)
}

func atoiBytes(digits []byte) int {
	value := 0
	for _, b := range digits {
		value = value*10 + int(b-'0')
	}
	return value
}

func (r *priceRates) maximumWindow() *big.Int {
	if !r.valid || len(r.windows) == 0 {
		return nil
	}
	window := slices.MaxFunc(r.windows, func(a, b parsedWindow) int { return a.multiplier.Cmp(b.multiplier) }).multiplier
	if window.Cmp(costUnit) <= 0 {
		return nil
	}
	return window
}

func minRate(rates ...*big.Int) *big.Int {
	var lowest *big.Int
	for _, rate := range rates {
		if rate != nil && (lowest == nil || rate.Cmp(lowest) < 0) {
			lowest = rate
		}
	}
	return lowest
}

func maxRate(rates ...*big.Int) *big.Int {
	var highest *big.Int
	for _, rate := range rates {
		if rate != nil && (highest == nil || rate.Cmp(highest) > 0) {
			highest = rate
		}
	}
	return highest
}

func ceilPerMillionUint64(tokens int64, rate *big.Int) (uint64, bool) {
	if tokens < 0 || !rate.IsUint64() {
		return 0, false
	}
	hi, lo := bits.Mul64(uint64(tokens), rate.Uint64())
	lo, carry := bits.Add64(lo, 999_999, 0)
	hi += carry
	if hi >= 1_000_000 {
		return 0, false
	}
	q, _ := bits.Div64(hi, lo, 1_000_000)
	return q, true
}

func ceilPerMillion(tokens int64, rate *big.Int) *big.Int {
	if q, ok := ceilPerMillionUint64(tokens, rate); ok {
		return new(big.Int).SetUint64(q)
	}
	var tok big.Int
	tok.SetInt64(tokens)
	charge := new(big.Int).Mul(&tok, rate)
	charge.Add(charge, big999999)
	return charge.Quo(charge, perMillion)
}

func (p *RoutingPrice) costBoundThroughTiers(input, output int64, generation bool, discount *RoutingDiscount, window *big.Int, tiers []parsedTier) (Cost, bool) {
	if len(tiers) == 0 {
		return p.costBound(input, output, generation, discount, window)
	}
	bound, ok := p.costBoundThroughTiers(input, output, generation, discount, window, tiers[1:])
	if !ok || tiers[0].above >= input {
		return bound, ok
	}
	prior, ok := p.costBound(tiers[0].above, output, generation, discount, window)
	if !ok || prior.Cmp(bound) > 0 {
		return prior, ok
	}
	return bound, true
}
