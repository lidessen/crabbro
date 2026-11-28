package scrub

import "testing"

func TestScrubURLQueryNames(t *testing.T) {
	got := ScrubURL("https://example.com/path?Key=a&API_KEY=b&ApiKey=c&Access_Token=d&keep=yes")
	if got != "https://example.com/path?keep=yes" {
		t.Fatalf("ScrubURL = %q", got)
	}
	malformed := "://bad"
	if got := ScrubURL(malformed); got != malformed {
		t.Fatalf("malformed URL = %q", got)
	}
}
