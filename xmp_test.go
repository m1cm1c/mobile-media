package main

import (
	"strings"
	"testing"
)

func TestCanonicalXMPHash(t *testing.T) {
	original, err := canonicalXMPHash(strings.NewReader(`<x:r xmlns:x="urn:x" x:rating="4"><x:li>A</x:li><x:li>B</x:li></x:r>`))
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name  string
		xml   string
		match bool
	}{
		{"attribute order", `<x:r x:rating="4" xmlns:x="urn:x"><x:li>A</x:li><x:li>B</x:li></x:r>`, true},
		{"attribute value", `<x:r xmlns:x="urn:x" x:rating="5"><x:li>A</x:li><x:li>B</x:li></x:r>`, false},
		{"element order", `<x:r xmlns:x="urn:x" x:rating="4"><x:li>B</x:li><x:li>A</x:li></x:r>`, false},
		{"namespace", `<x:r xmlns:x="urn:y" x:rating="4"><x:li>A</x:li><x:li>B</x:li></x:r>`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			hash, err := canonicalXMPHash(strings.NewReader(test.xml))
			if err != nil || (hash == original) != test.match {
				t.Fatalf("expected hash match=%t, got %q with error %v", test.match, hash, err)
			}
		})
	}
	for _, invalid := range []string{"", `<x:r xmlns:x="urn:x"></x:w>`, "<a/><b/>", "<a>"} {
		if _, err := canonicalXMPHash(strings.NewReader(invalid)); err == nil {
			t.Errorf("expected a parse error for %q", invalid)
		}
	}
}
