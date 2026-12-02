package coverage

import (
	legacyjson "encoding/json"
	"testing"
)

func TestCoreJSONCoverageRangesKeepNilToEmpty(t *testing.T) {
	t.Parallel()
	for _, ranges := range [][]Range{nil, {}, {{Start: 1, End: 4, Kind: "<>&\u2028\xff"}}} {
		old := ranges
		if old == nil {
			old = []Range{}
		}
		want, err := legacyjson.Marshal(old)
		if err != nil {
			t.Fatal(err)
		}
		got, err := marshalRanges(ranges)
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Fatalf("got %q want %q", got, want)
		}
	}
}
