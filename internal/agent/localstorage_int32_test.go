package agent

import "testing"

func TestParseInt32BoundsInsteadOfWrapping(t *testing.T) {
	cases := []struct {
		in   string
		want int32
	}{
		{"7", 7},
		{" 12 ", 12},
		{"2147483647", 2147483647},
		{"2147483648", 0}, // would wrap to a negative count with int32(int64)
		{"4294967297", 0}, // would wrap to 1
		{"-1", -1},
		{"abc", 0},
		{"", 0},
	}
	for _, c := range cases {
		if got := parseInt32(c.in); got != c.want {
			t.Errorf("parseInt32(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestParseMdstatCountsDoNotWrap(t *testing.T) {
	out := "md0 : active raid1 sdb1[1] sda1[0]\n      1000 blocks [4294967297/2] [UU]\n"
	arrays := parseMdstat(out)
	if len(arrays) != 1 || arrays[0].RaidDisks != 0 || arrays[0].ActiveDisks != 2 {
		t.Fatalf("got %+v, want RaidDisks 0 (out of range) and ActiveDisks 2", arrays)
	}
}
