package main

import "testing"

func TestLastLimaMessage(t *testing.T) {
	cases := map[string]string{
		"": "",
		"time=\"x\" level=fatal msg=\"cannot edit a running instance\"\n": "cannot edit a running instance",
		"line one\nplain final line\n\n":                                  "plain final line",
		// Terminal control sequences never reach the error summary.
		"\x1b[31mtime=now level=fatal msg=\"failed to start\"\x1b[0m\n\x1b]52;c;hidden-payload\x07": "failed to start",
	}
	for in, want := range cases {
		if got := lastLimaMessage(in); got != want {
			t.Errorf("lastLimaMessage(%q) = %q, want %q", in, got, want)
		}
	}
}
