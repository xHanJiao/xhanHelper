// artifact-image-refs — 把已有灵阅页面的图片引用回填进 image_refs。
//
// 只处理有 source_html 的页面（早期页面没存原文，只能继续用内联副本）。
// 回填后这些页面的源图会被 pin 住，以后还能继续改；不回填也不会坏页面，只是源图过期后
// 再 patch 会提示换图。
//
// 用法:
//
//	APP_ENV=dev ./artifact-image-refs            # dry-run，只统计
//	APP_ENV=dev ./artifact-image-refs --write    # 落库
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"

	"xhan-helper/internal/app"
	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/util/htmlsanitize"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lshortfile)
	write := flag.Bool("write", false, "真正写入 image_refs（默认只统计）")
	batch := flag.Int("batch", 200, "每批扫描的页面数")
	flag.Parse()

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	db := app.InitDB(cfg)
	if *write {
		config.GuardProdWrite(cfg.DB.Database)
	}

	ctx := context.Background()
	repo := service.NewArtifactRepo(db)
	refs := service.NewImageRefRepo(db)

	var scanned, withRefs, refCount, skipped int
	cursor := ""
	for {
		rows, err := repo.ListSourceHTMLAfter(ctx, cursor, *batch)
		if err != nil {
			log.Fatalf("list artifacts after %q: %v", cursor, err)
		}
		if len(rows) == 0 {
			break
		}
		for i := range rows {
			a := &rows[i]
			cursor = a.ID
			scanned++
			ids, err := htmlsanitize.CollectImageRefs(a.SourceHTML)
			if err != nil {
				// 老页面里可能有 CSS 背景图引用（当年就会被拒），跳过并点名，不影响其它页面。
				log.Printf("[artifact-image-refs] skip %s: %v", a.ID, err)
				skipped++
				continue
			}
			if len(ids) == 0 {
				continue
			}
			withRefs++
			refCount += len(ids)
			if !*write {
				continue
			}
			if err := refs.Sync(ctx, model.ImageOwnerArtifact, a.ID, ids); err != nil {
				log.Printf("[artifact-image-refs] sync %s: %v", a.ID, err)
				skipped++
				continue
			}
		}
	}

	mode := "dry-run（未落库）"
	if *write {
		mode = "已落库"
	}
	log.Printf("[artifact-image-refs] %s 完成：扫描 %d 页，含图 %d 页 / %d 个引用，跳过 %d 页",
		mode, scanned, withRefs, refCount, skipped)
	fmt.Fprintf(os.Stderr, "done: scanned=%d pages_with_images=%d refs=%d skipped=%d\n",
		scanned, withRefs, refCount, skipped)
}
