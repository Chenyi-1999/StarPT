package fetch

import (
	"fmt"
	"reflect"
	"testing"
)

func automationMonthlyMultiFixture(rows, extra string) []byte {
	tracker := "https://tracker.example/announce"
	return []byte(fmt.Sprintf("d8:announce%d:%s4:infod5:filesl%se4:name4:Film%s12:piece lengthi100e6:pieces20:012345678901234567897:privatei1eee",
		len(tracker), tracker, rows, extra))
}

// TestAutomationTorrentFiles 单文件与多文件布局都会保留种子根名称和原始字节数。
func TestAutomationTorrentFiles(t *testing.T) {
	valid := privateFixture("https://tracker.example/announce", "")
	files, err := AutomationTorrentFiles(valid)
	if err != nil || !reflect.DeepEqual(files, map[string]int64{"test": 1}) {
		t.Fatalf("单文件布局 %v %v", files, err)
	}
	rows := "d6:lengthi13e4:pathl9:video.mkve10:path.utf-8l9:movie.mkveed6:lengthi5e4:pathl4:subs8:main.srtee"
	files, err = AutomationTorrentFiles(automationMonthlyMultiFixture(rows, "10:name.utf-85:Movie"))
	if err != nil || !reflect.DeepEqual(files, map[string]int64{"Movie/movie.mkv": 13, "Movie/subs/main.srt": 5}) {
		t.Fatalf("多文件布局 %v %v", files, err)
	}
}

// TestAutomationTorrentFilesRejectsAmbiguousLayout 防止路径整形、Unicode/大小写重合及文件与目录混用。
func TestAutomationTorrentFilesRejectsAmbiguousLayout(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"路径跳转", automationMonthlyMultiFixture("d6:lengthi1e4:pathl2:..1:fee", "")},
		{"路径驱动器", automationMonthlyMultiFixture("d6:lengthi1e4:pathl2:C:1:fee", "")},
		{"重复路径", automationMonthlyMultiFixture("d6:lengthi1e4:pathl1:fee"+"d6:lengthi1e4:pathl1:Fee", "")},
		{"文件用于目录", automationMonthlyMultiFixture("d6:lengthi1e4:pathl1:fee"+"d6:lengthi1e4:pathl1:f1:gee", "")},
		{"错误的字节串", automationMonthlyMultiFixture("d6:lengthi1e4:pathl1:\xffee", "")},
		{"符号链接属性", automationMonthlyMultiFixture("d4:attr1:l6:lengthi1e4:pathl1:fee", "")},
		{"符号链接路径", automationMonthlyMultiFixture("d6:lengthi1e4:pathl1:fe12:symlink pathl1:gee", "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := AutomationTorrentFiles(tc.data); err == nil {
				t.Fatalf("接受了歧义布局 %v", got)
			}
		})
	}
}
