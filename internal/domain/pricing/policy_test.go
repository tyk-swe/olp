package pricing

import "testing"

func TestDecimalAmountPrecision(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"0", "0001.0200", "999999999999.000000000001"} {
		if got, ok := NormalizeAmount("\t" + s + " "); !ok || got != s || ValidAmount(" "+s) {
			t.Errorf("normalizing %q gave %q, %v", s, got, ok)
		}
	}
	for _, s := range []string{"", "1.", ".1", "-1", "+1", "1e2", "1.2.3", "1 2", "１", "1000000000000", "0.0000000000001"} {
		if got, ok := NormalizeAmount(s); ok || got != "" {
			t.Errorf("accepted %q as %q", s, got)
		}
	}
}

func TestPriceIdentifiers(t *testing.T) {
	t.Parallel()
	for s, want := range map[string]bool{"ABC": true, "XYZ": true, "AB": false, "ABCD": false, "AbC": false, "AB0": false, "ÉA": false} {
		if ValidCurrency(s) != want {
			t.Errorf("currency %q expected %v", s, want)
		}
	}
	for s, want := range map[string]bool{"1g": true, "99999g": true, "100000g": false, "0g": false, "01g": false, "1G": false, "1.5g": false, "1g ": false} {
		if ValidContainerTier(s) != want {
			t.Errorf("tier %q expected %v", s, want)
		}
	}
}

func TestWindowEndIsExclusive(t *testing.T) {
	t.Parallel()
	for _, end := range []bool{false, true} {
		for s, want := range map[string]int{"00:00": 0, "09:07": 547, "23:59": 1439, "24:00": 1440, "24:01": -1, "25:00": -1, "00:60": -1, "9:07": -1, "10-00": -1, "aa:bb": -1} {
			valid := want >= 0 && (end || want < 1440)
			if got, ok := WindowMinutes(s, end); ok != valid || ok && got != want {
				t.Errorf("%s end=%v got %d, %v", s, end, got, ok)
			}
		}
	}
}
