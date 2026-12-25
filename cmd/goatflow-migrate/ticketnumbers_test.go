package main

import "testing"

func TestParseTicketNumber(t *testing.T) {
	cases := []struct {
		generator, systemID, tn string
		uid                     string
		counter                 int64
		ok                      bool
	}{
		{"AutoIncrement", "10", "10123", "10", 123, true},
		{"AutoIncrement", "10", "10999999", "10", 999999, true},
		{"AutoIncrement", "10", "11123", "", 0, false}, // different SystemID prefix
		{"AutoIncrement", "10", "10abc", "", 0, false},
		{"AutoIncrement", "10", "10", "", 0, false}, // no counter digits
		{"Date", "10", "2014030510001", "10_20140305", 1, true},
		{"Date", "10", "201403051042", "10_20140305", 42, true},
		{"DateChecksum", "10", "20140305100017", "10_20140305", 1, true}, // trailing check digit dropped
		{"DateChecksum", "10", "2014030510427", "10_20140305", 42, true},
		{"Date", "10", "2014134510001", "", 0, false}, // not a date
		{"Date", "10", "2014030511001", "", 0, false}, // SystemID not at offset 8
		{"DateChecksum", "10", "2014030510", "", 0, false},
		{"Random", "10", "anything", "", 0, false}, // unknown generator
	}
	for _, tc := range cases {
		uid, counter, ok := parseTicketNumber(tc.generator, tc.systemID, tc.tn)
		if uid != tc.uid || counter != tc.counter || ok != tc.ok {
			t.Errorf("parseTicketNumber(%q, %q, %q) = %q, %d, %v; want %q, %d, %v",
				tc.generator, tc.systemID, tc.tn, uid, counter, ok, tc.uid, tc.counter, tc.ok)
		}
	}
}

func TestOtrsYAMLScalar(t *testing.T) {
	cases := []struct{ in, want string }{
		{"--- 10", "10"},
		{"--- '10'", "10"},
		{`--- "10"`, "10"},
		{"--- 2014-03-05 10:00:00", "2014-03-05 10:00:00"},
		{"10", "10"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := otrsYAMLScalar(tc.in); got != tc.want {
			t.Errorf("otrsYAMLScalar(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
