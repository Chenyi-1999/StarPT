package extract

import (
	"regexp"
	"strings"

	"github.com/pt-nexus/server/internal/config"
	"golang.org/x/net/html"
)

var exactSourceCategoryKey = regexp.MustCompile(`^category\.[a-z][a-z0-9_]*$`)

// DeclaredSourceCategory 只读取详情表格声明的分类。缺失、未映射或互相冲突时返回空字符串。
// 调用方提供不能信任的页面区域。仅使用基本信息时，独立类型行也不作为分类证据。
func DeclaredSourceCategory(doc *html.Node, siteCode string, excluded map[*html.Node]bool, basicInfoOnly bool) string {
	categoryLabels := map[string]bool{"类别": true, "類別": true, "分类": true, "分類": true}
	for _, label := range resolveBasicInfoLabels(siteCode, "type") {
		categoryLabels[normalizeDetailFieldLabel(label)] = true
	}
	sections := map[string]bool{}
	for _, label := range basicInfoSectionLabels {
		sections[normalizeDetailFieldLabel(label)] = true
	}
	// 单元格中的嵌套表格仍由结构化行处理，不能拼入外层基本信息。
	ignoreCellContent := func(node *html.Node) bool {
		return excluded[node] || (node.Type == html.ElementNode && node.Data == "table")
	}
	category, valid := "", true
	observe := func(raw string) {
		value := exactDeclaredCategory(raw, siteCode)
		if value == "" || (category != "" && value != category) {
			valid = false
		}
		category = value
	}
	var visit func(*html.Node)
	visit = func(node *html.Node) {
		if excluded[node] || !valid {
			return
		}
		if node.Type == html.ElementNode && node.Data == "tr" {
			cell := node.FirstChild
			for cell != nil && cell.Type != html.ElementNode {
				cell = cell.NextSibling
			}
			if cell != nil && (cell.Data == "td" || cell.Data == "th") {
				label := normalizeDetailFieldLabel(extractVisibleTextIgnoring(cell, ignoreCellContent))
				switch label {
				case "简介", "簡介", "种子简介", "種子簡介", "种子介绍", "種子介紹", "内容简介", "內容簡介", "description", "torrentdescription":
					return
				}
				value := nextSiblingElement(cell, "")
				if value != nil && !excluded[value] && (value.Data == "td" || value.Data == "th") {
					switch {
					case !basicInfoOnly && categoryLabels[label]:
						observe(extractVisibleTextIgnoring(value, ignoreCellContent))
						return
					case sections[label]:
						visitBasicInfoInlineValues(extractVisibleTextIgnoring(value, ignoreCellContent), siteCode, func(field, raw string) {
							if categoryLabels[field] {
								observe(raw)
							}
						}, "视频类", "視頻類", "音频类", "音頻類", "大小", "size")
					}
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
	}
	if doc != nil {
		visit(doc)
	}
	if !valid {
		return ""
	}
	return category
}

// exactDeclaredCategory 复用站点和全局映射，只接受完整分类名匹配。
func exactDeclaredCategory(raw, siteCode string) string {
	raw = strings.Join(strings.Fields(raw), " ")
	if raw == "" {
		return ""
	}
	category := normalizeDirectStandardFieldKey("type", raw)
	if category == "" {
		paths := config.ResolveRuntimePaths()
		site := loadSiteStandardFieldMappingTable(paths.BaseDir, siteCode, "type")
		var ok bool
		category, ok = site.matchExact(raw)
		if !ok {
			global := loadGlobalStandardFieldMappingTable(paths.GlobalMapYML, "type")
			category, _ = global.matchExact(raw)
		}
	}
	if !exactSourceCategoryKey.MatchString(category) {
		return ""
	}
	if category == "category.short_play" {
		return "category.playlet"
	}
	return category
}
