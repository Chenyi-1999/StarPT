package persist

import (
	"strings"
	"testing"
)

func TestParseSeedIDSupportsUnderscoreSiteWithoutChangingLegacyIDs(t *testing.T) {
	for _, args := range [][3]string{
		{strings.Repeat("a", 40), "42", "test_pt"},
		{strings.Repeat("b", 64), "123", "site_with_underscores"},
		{"mock_hash", "42", "fixture"},
		{"mock_hash", "alpha-7", "fixture"},
	} {
		hash, torrentID, site, err := ParseSeedID(ComposeSeedID(args[0], args[1], args[2]))
		if err != nil || [3]string{hash, torrentID, site} != args {
			t.Fatalf("round trip of %v returned %q %q %q, %v", args, hash, torrentID, site, err)
		}
	}
}
