package codec

import "testing"

func TestCleanQuerySensitiveNamesAndMalformedInput(t *testing.T) {
	if got := CleanQuery("Key=a&API_KEY=b&ApiKey=c&Access_Token=d&keep=yes"); got != "keep=yes" {
		t.Fatalf("CleanQuery = %q", got)
	}
	if got := CleanQuery("keep=yes&bad=%zz"); got != "" {
		t.Fatalf("malformed query = %q", got)
	}
}
