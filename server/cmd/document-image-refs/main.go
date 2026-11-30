// document-image-refs — 把已有文档的图片引用回填进 image_refs。
//
// 扫描全部文档（含回收站），从 Markdown 正文提取 /images/<uuid>.<ext> 引用；
// 只登记属于该文档作者的图片（与保存路径共用 ImageAssetRepo.OwnedIDs），
// 避免正文里出现别人的图 id 时把对方图片 pin 死。
//
// 回填前 source=doc 仍是清理豁免，所以回填本身不动图片、不碰正文；它只是让 refs 先攒齐，
// 之后 Release B 删掉豁免时文档图不会被 TTL 误删。
//
// 用法:
//
//	APP_ENV=dev ./document-image-refs            # dry-run，只统计
//	APP_ENV=dev ./document-image-refs --write    # 落库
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
	"xhan-helper/internal/tool"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lshortfile)
	write := flag.Bool("write", false, "真正写入 image_refs（默认只统计）")
	batch := flag.Int("batch", 200, "每批扫描的文档数")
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
	repo := service.NewDocumentRepo(db)
	images := service.NewImageAssetRepo(db)
	refs := service.NewImageRefRepo(db)

	var scanned, withRefs, refCount, skipped int
	cursor := ""
	for {
		rows, err := repo.ListContentAfter(ctx, cursor, *batch)
		if err != nil {
			log.Fatalf("list documents after %q: %v", cursor, err)
		}
		if len(rows) == 0 {
			break
		}
		for i := range rows {
			d := &rows[i]
			cursor = d.ID
			scanned++
			ids, err := images.OwnedIDs(ctx, tool.DocumentImageIDs(d.Content), d.UserID)
			if err != nil {
				// 单篇查库失败不中断整轮：跳过并点名，其它文档继续回填。
				log.Printf("[document-image-refs] skip %s: %v", d.ID, err)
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
			if err := refs.Sync(ctx, model.ImageOwnerDocument, d.ID, ids); err != nil {
				log.Printf("[document-image-refs] sync %s: %v", d.ID, err)
				skipped++
				continue
			}
		}
	}

	mode := "dry-run（未落库）"
	if *write {
		mode = "已落库"
	}
	log.Printf("[document-image-refs] %s 完成：扫描 %d 篇，含图 %d 篇 / %d 个引用，跳过 %d 篇",
		mode, scanned, withRefs, refCount, skipped)
	fmt.Fprintf(os.Stderr, "done: scanned=%d docs_with_images=%d refs=%d skipped=%d\n",
		scanned, withRefs, refCount, skipped)
}
