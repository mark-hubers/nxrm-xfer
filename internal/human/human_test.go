package human

import "testing"

func TestSizePrecisionShrinksAsNumbersGrow(t *testing.T) {
	for _, c := range []struct {
		n    int64
		want string
		why  string
	}{
		{0, "0 B", "zero"},
		{48, "48 B", "small values are just the number"},
		{1023, "1023 B", "still bytes right up to the unit"},
		{1024, "1.00 KB", "the first unit boundary"},
		{5859, "5.72 KB", "under ten gets two decimals"},
		{40960, "40.0 KB", "under a hundred gets one"},
		{900000, "879 KB", "over a hundred gets none - the decimals were noise"},
		{6000000, "5.72 MB", "the 6 MB plugin jar"},
		{40000000, "38.1 MB", "the 40 MB runtime jar"},
		{46900036, "44.7 MB", "the whole demo tree"},
	} {
		if got := Size(c.n); got != c.want {
			t.Errorf("Size(%d) = %q, want %q (%s)", c.n, got, c.want, c.why)
		}
	}
}

func TestSizeExactCarriesBothForms(t *testing.T) {
	// Debug output must not make anyone choose between readable and precise.
	got := SizeExact(40000000)
	if got != "38.1 MB (40000000 bytes)" {
		t.Errorf("SizeExact = %q", got)
	}
}

func TestNegativeSizeDoesNotPanic(t *testing.T) {
	// Should never happen, but a formatter is not the place to discover it.
	if got := Size(-5); got != "-5 B" {
		t.Errorf("Size(-5) = %q", got)
	}
}

func TestVeryLargeSizesStayBounded(t *testing.T) {
	// The suffix table has six entries. Running past it would index out of
	// range and take down a transfer that was otherwise fine.
	if got := Size(1 << 62); got == "" {
		t.Error("no output for a very large size")
	}
}
