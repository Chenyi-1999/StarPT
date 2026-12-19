package fetch

import (
	"fmt"
	"testing"
)

func TestQBExportListOnlyIsLimitedToCheckedOfflineLayout(t *testing.T) {
	const info = "4:infod6:lengthi1024e4:name8:test.mkv12:piece lengthi1024e6:pieces20:012345678901234567897:privatei1eee"
	const tracker = "https://tracker.tjupt.org/announce"
	tier := fmt.Sprintf("l%d:%se", len(tracker), tracker)
	allowed := func(url string) bool { return url == tracker }
	sample := []byte("d13:announce-listl" + tier + "e" + info)
	files, err := QBExportTorrentFiles(sample, allowed)
	if err != nil || len(files) != 1 || files["test.mkv"] != 1024 {
		t.Fatalf("export layout: %v %v", files, err)
	}
	if _, err := TorrentNetworkURLs(sample); err == nil {
		t.Fatal("list-only export accepted by normal network validator")
	}
	if _, err := AutomationTorrentFiles(sample); err == nil {
		t.Fatal("list-only export accepted by normal file validator")
	}
	for _, header := range []string{"d", "d13:announce-listle", "d13:announce-listllee", "d13:announce-listl" + tier + "l0:ee", "d13:announce-listl" + tier + "l20:https://other.test/aee", "d8:announce0:13:announce-listl" + tier + "e", "d13:announce-listl" + tier + "e8:url-listle"} {
		if _, err := QBExportTorrentFiles([]byte(header+info), allowed); err == nil {
			t.Fatalf("unsafe metadata accepted: %q", header)
		}
	}
}
