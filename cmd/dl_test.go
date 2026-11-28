package cmd

import "testing"

func TestParseSize(t *testing.T) {
	ok := map[string]int64{
		"": 0, "1024": 1024, "500K": 512000, "500k": 512000, "1M": 1048576,
		"1.5M": 1572864, "2MB": 2097152, "1G": 1073741824, "10B": 10,
	}
	for in, want := range ok {
		got, err := parseSize(in)
		if err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"abc", "-5M", "M", "1X"} {
		if _, err := parseSize(in); err == nil {
			t.Errorf("parseSize(%q) should fail", in)
		}
	}
}
