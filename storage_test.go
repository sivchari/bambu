package bambu

import "testing"

func TestStorage_Decoding(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		report object
		want   Storage
	}{
		// Observed on a P2S 01.02.00.00 without a USB stick.
		{object{"sdcard": false, "aux": "2800004", "home_flag": float64(-1067101040), "stat": "248000", "cfg": "5812017DA99", "fun": "64039FD1B3FF9CB3"}, StorageNone},
		// The newer layout is told by its four fields, and aux goes first.
		{object{"cfg": "0", "fun": "0", "stat": "0", "aux": "3000", "home_flag": float64(0), "sdcard": false}, StorageReadOnly},
		{object{"home_flag": float64(-1<<31 + 1<<8), "sdcard": false}, StorageNormal},
	} {
		if got := storage(tt.report, unpackBits(tt.report)); got != tt.want {
			t.Errorf("%v: storage = %s, want %s", tt.report, got, tt.want)
		}
	}
}
