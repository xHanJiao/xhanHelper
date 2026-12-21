// sandbox-normalize — 沙箱探针用的离线规范化工具：把 fixture HTML 走一遍
// htmlpolicy（与灵阅导入/存储完全同一入口），输出 canonical HTML 和 warnings JSON。
// 只读本地文件，不连库、不起服务。
//
// 用法:
//
//	go run ./cmd/sandbox-normalize -in fixtures/01.html -out .cache/canonical/H01.html
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"xhan-helper/internal/util/htmlpolicy"
)

type output struct {
	Title    string               `json:"title"`
	Summary  string               `json:"summary"`
	Warnings []htmlpolicy.Warning `json:"warnings"`
	ImageIDs []string             `json:"image_ids"`
}

func main() {
	in := flag.String("in", "", "输入 HTML 文件")
	out := flag.String("out", "", "输出 canonical HTML 文件（缺省写 stdout）")
	fallback := flag.String("fallback-title", "", "无 <title>/<h1> 时的回退标题（缺省用输入文件名）")
	maxTitle := flag.Int("max-title", htmlpolicy.MaxArtTitleRunes, "标题最大 rune 数")
	flag.Parse()
	if *in == "" {
		fmt.Fprintln(os.Stderr, "用法: sandbox-normalize -in <input.html> -out <output.html> [--fallback-title X]")
		os.Exit(2)
	}
	raw, err := os.ReadFile(*in)
	if err != nil {
		fmt.Fprintf(os.Stderr, "读输入失败: %v\n", err)
		os.Exit(1)
	}
	fb := *fallback
	if fb == "" {
		base := filepath.Base(*in)
		fb = htmlpolicy.SanitizeImportFilename(base)
	}
	res, _, err := htmlpolicy.NormalizeBytes(raw, htmlpolicy.Options{FallbackTitle: fb, TitleMaxRunes: *maxTitle})
	if err != nil {
		fmt.Fprintf(os.Stderr, "规范化失败: %v\n", err)
		os.Exit(1)
	}
	if *out != "" {
		if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "创建输出目录失败: %v\n", err)
			os.Exit(1)
		}
		if err := os.WriteFile(*out, []byte(res.HTML), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "写输出失败: %v\n", err)
			os.Exit(1)
		}
	} else {
		fmt.Print(string(res.HTML))
	}
	ws := res.Warnings
	if ws == nil {
		ws = []htmlpolicy.Warning{}
	}
	ids := res.ImageIDs
	if ids == nil {
		ids = []string{}
	}
	enc, err := json.Marshal(output{Title: res.Title, Summary: res.Summary, Warnings: ws, ImageIDs: ids})
	if err != nil {
		fmt.Fprintf(os.Stderr, "序列化 warnings 失败: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(string(enc))
}
