package automation

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	policy "github.com/pt-nexus/server/internal/service/processing/automation"
	"golang.org/x/net/html"
)

// TestDeclaredSourceCategory 验证站点类型字段、精确映射与不受信来源的边界。
func TestDeclaredSourceCategory(t *testing.T) {
	serverRoot, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PTNEXUS_BASE_DIR", serverRoot)
	t.Setenv("PTNEXUS_GLOBAL_MAPPINGS", filepath.Join(serverRoot, "configs", "global_mappings.yaml"))
	t.Setenv("PTNEXUS_DATA_DIR", t.TempDir())
	source := testProfile("https://source.example.com")
	source.ID = "zmpt"
	movie := `<table><tr><td class="rowhead">类型：</td><td class="rowfollow">电影 / Movies</td></tr></table>`
	tests := []struct {
		name, detail, want string
	}{
		{"电影分类", movie, "category.movie"},
		{"织梦电影基本信息", `<table><tr><td class="rowhead">基本信息</td><td class="rowfollow">大小： 7.00 GB 类型: 电影 / Movies 视频类: WEB-DL 分辨率: 4K/2160p 制作组: ZmWeb</td></tr></table>`, "category.movie"},
		{"织梦基本信息", `<table><tr><td class="rowhead">基本信息</td><td class="rowfollow"><b>类型：</b> 电视剧 / TV Series &nbsp; <b>媒介：</b> WebDL</td></tr></table>`, "category.tv_series"},
		{"音乐分类", `<table><tr><th>Category</th><td>音乐 / Music</td></tr></table>`, "category.music"},
		{"织梦有声书", `<table><tr><td class="rowhead">基本信息</td><td class="rowfollow"><b>大小：</b> 6.07 GB <b>类型:</b> 有声书 / Audiobook <b>视频类:</b> WEB-DL <b>音频类:</b> AAC <b>制作组:</b> ZmPT</td></tr></table>`, "category.audiobook"},
		{"演唱会不能算影视", `<table><tr><th>Category</th><td>category.mv</td></tr></table>`, "category.mv"},
		{"短剧映射", `<table><tr><th>类型</th><td>短剧 / Short Play</td></tr></table>`, "category.playlet"},
		{"标题和简介不能作为分类证据", `<h1>电影 / Movies</h1><div id="kdescr">` + movie + `</div>`, ""},
		{"简介行中的仿造分类", `<table><tr><th>种子介绍</th><td>` + movie + `</td></tr></table>`, ""},
		{"基本信息单元格不能包含简介类型", `<table><tr><td>基本信息</td><td><div id="kdescr">类型：电影 / Movies</div></td></tr></table>`, ""},
		{"基本信息单元格中隐藏的类型", `<table><tr><td>基本信息</td><td><div hidden>类型：电影 / Movies</div></td></tr></table>`, ""},
		{"分类单元格中隐藏的类型", `<table><tr><td>类型</td><td><span aria-hidden="true">电影 / Movies</span></td></tr></table>`, ""},
		{"基本信息单元格不读取嵌套简介行", `<table><tr><td>基本信息</td><td><table><tr><td>种子简介</td><td>类型：电影 / Movies</td></tr></table></td></tr></table>`, ""},
		{"保留真实类型，忽略后代的仿造类型", `<table><tr><td>基本信息</td><td>类型：音乐 / Music <div id="kdescr">类型：电影 / Movies</div></td></tr></table>`, "category.music"},
		{"导航和筛选表单中的仿造分类", `<nav>` + movie + `</nav><form>` + movie + `</form>`, ""},
		{"不能使用部分匹配", `<table><tr><th>类型</th><td>电影 / Movies soundtrack</td></tr></table>`, ""},
		{"相互冲突的分类", movie + `<table><tr><th>类型</th><td>音乐 / Music</td></tr></table>`, ""},
		{"基本信息中存在冲突分类", `<table><tr><th>基本信息</th><td>类型：电影 / Movies 类型：音乐 / Music</td></tr></table>`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc, err := html.Parse(strings.NewReader(tt.detail))
			if err != nil {
				t.Fatal(err)
			}
			if got := declaredSourceCategory(doc, source); got != tt.want {
				t.Fatalf("category = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestZmpt9853BasicInfoCategory 复现织梦 #9853 的基本信息和其它版本表头，验证分类只取详情声明。
func TestZmpt9853BasicInfoCategory(t *testing.T) {
	serverRoot, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PTNEXUS_BASE_DIR", serverRoot)
	t.Setenv("PTNEXUS_GLOBAL_MAPPINGS", filepath.Join(serverRoot, "configs", "global_mappings.yaml"))
	t.Setenv("PTNEXUS_DATA_DIR", t.TempDir())
	source := testProfile("https://zmpt.cc")
	source.ID = "zmpt"
	source.Selectors.Description = "#kdescr, #description, .description"

	const basicInfo = `<tr><td class="rowhead nowrap">基本信息</td><td class="rowfollow">大小：6.05 GB 类型: 电影 / Movies 视频类: WEB-DL 分辨率: 4K/2160p 制作组: ZmWeb</td></tr>`
	const otherVersions = `<tr><td class="rowhead">其它版本</td><td class="rowfollow"><div id="kothercopy"><table><tr><td class="colhead">类型</td><td class="colhead">标题</td><td class="colhead">质量</td></tr></table></div></td></tr>`
	const standaloneType = `<tr><td>类型</td><td>电影 / Movies</td></tr>`
	const otherVersionBasics = `<tr><td>其它版本</td><td><div id="kothercopy"><table>` + basicInfo + `</table></div></td></tr>`

	tests := []struct {
		name, rows, want string
	}{
		{"9853_详情和其它版本", basicInfo + otherVersions, "category.movie"},
		{"忽略基本信息之外的类型行", standaloneType + otherVersions, ""},
		{"忽略其它版本区域内的基本信息", otherVersionBasics, ""},
		{"详情分类优先于无关类型行", strings.Replace(basicInfo, "电影 / Movies", "有声书 / Audiobook", 1) + standaloneType, "category.audiobook"},
		{"基本信息存在冲突类型", strings.Replace(basicInfo, "视频类:", "类型: 音乐 / Music 视频类:", 1) + otherVersions, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page := `<h1 id="top">All These Years 2023 WEB-DL 2160p DV HEVC AAC-ZmWeb</h1><table>` + tt.rows + `</table>`
			doc, err := html.Parse(strings.NewReader(page))
			if err != nil {
				t.Fatal(err)
			}
			got := declaredSourceCategory(doc, source)
			if got != tt.want {
				t.Fatalf("category = %q, want %q", got, tt.want)
			}
			t.Logf("Read-only source category = %q", got)
		})
	}
}

// TestNonFilmTVNeverFetchesMetadataOrTarget 验证预览、下载前和发布前均不处理非影视或未知类型。
func TestNonFilmTVNeverFetchesMetadataOrTarget(t *testing.T) {
	ctx, settings := context.Background(), policy.Defaults()
	for _, category := range []string{"category.music", "category.audiobook", "category.mv", "category.software", ""} {
		t.Run(category, func(t *testing.T) {
			source, target := testProfile("https://source.example.com"), testProfile("https://target.example.com")
			source.OfficialGroups = []string{"GROUP"}
			categoryCell := ""
			if category != "" {
				categoryCell = `<table><tr><th>类型</th><td>` + category + `</td></tr></table>`
			}
			scanner := NewScanner()
			scanner.Client.Transport = transportFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method != http.MethodGet || req.URL.Host != "source.example.com" {
					t.Fatalf("unexpected request: %s %s", req.Method, req.URL)
				}
				switch req.URL.Path {
				case "/torrents.php":
					return zmptTestResponse(`<a href="/details.php?id=1">种子详情</a>`), nil
				case "/details.php":
					return zmptTestResponse(`<h1>Movie-GROUP</h1><div id="kdescr">影片介绍</div><table><tr><td>基本信息 做种者: 5 下载者: 2</td></tr></table>` + categoryCell), nil
				default:
					t.Fatalf("excluded source reached %s", req.URL.Path)
					return nil, nil
				}
			})
			rows, err := scanner.Scan(ctx, source, target, "source", "target", "", settings)
			if err != nil || len(rows) != 1 || rows[0].Eligible || rows[0].SourceCategory != category ||
				!strings.Contains(strings.Join(rows[0].Reasons, " | "), policy.FilmTVRejection(category)) {
				t.Fatalf("unexpected preview: %+v, %v", rows, err)
			}
			candidate, err := scanner.Inspect(ctx, source, target, "source", "target", "1")
			if err != nil || len(candidate.Torrent) != 0 || policy.Evaluate(candidate, settings).Eligible {
				t.Fatalf("unexpected pre-download result: %+v, %v", candidate, err)
			}
			candidate, err = scanner.InspectForPublish(ctx, source, target, "source", "target", "1")
			if err != nil || len(candidate.Torrent) != 0 || policy.EvaluateForPublishReceipt(candidate, settings).Eligible {
				t.Fatalf("unexpected pre-publish result: %+v, %v", candidate, err)
			}
		})
	}
}
