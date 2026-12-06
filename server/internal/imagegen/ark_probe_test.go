package imagegen

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"os"
	"testing"
	"time"
)

// TestArkRealProbe 是手动探针：确认方舟账号已开通 Seedream 5.0 Flash。
// 默认跳过（会真实计费，约 ¥0.12/张）；需要时：
//
//	IMAGE_GEN_PROBE=1 go test ./internal/imagegen -run TestArkRealProbe -v
//
// key 优先取 IMAGE_GEN_API_KEY，空则回退 EMBEDDING_API_KEY（同一个方舟账号）。
func TestArkRealProbe(t *testing.T) {
	if os.Getenv("IMAGE_GEN_PROBE") != "1" {
		t.Skip("set IMAGE_GEN_PROBE=1 to run the real Ark probe (costs money)")
	}
	key := os.Getenv("IMAGE_GEN_API_KEY")
	if key == "" {
		key = os.Getenv("EMBEDDING_API_KEY")
	}
	if key == "" {
		t.Skip("IMAGE_GEN_API_KEY / EMBEDDING_API_KEY not set")
	}
	p := NewArkProvider(key, "https://ark.cn-beijing.volces.com/api/v3",
		"doubao-seedream-5-0-flash-260915", false, 180*time.Second, 32<<20)
	start := time.Now()
	out, err := p.Generate(context.Background(), Request{
		Prompt:     "一杯冰镇冷萃咖啡放在木质桌面上，夏日午后暖光，广告示意图，简洁构图",
		Ratio:      "4:3",
		Resolution: "1K",
	})
	if err != nil {
		t.Fatalf("probe failed: %v", err)
	}
	if len(out.Data) == 0 || out.Width == 0 || out.Height == 0 {
		t.Fatalf("bad output: %d bytes, %dx%d", len(out.Data), out.Width, out.Height)
	}
	t.Logf("probe ok: %s, %d bytes, %dx%d, took %s", out.Mime, len(out.Data), out.Width, out.Height, time.Since(start).Round(time.Millisecond))
}

// TestArkRealProbeEditImage 是手动探针：确认方舟图生图可用，以及不传 ratio 时
// 1K 档位是否保持参考图比例。默认跳过（会真实计费，约 ¥0.12/张）；需要时：
//
//	IMAGE_GEN_PROBE=1 go test ./internal/imagegen -run TestArkRealProbeEditImage -v
//
// 参考图在测试内生成（512×384，纯色 + 一个方块），不涉及用户数据。
func TestArkRealProbeEditImage(t *testing.T) {
	if os.Getenv("IMAGE_GEN_PROBE") != "1" {
		t.Skip("set IMAGE_GEN_PROBE=1 to run the real Ark edit probe (costs money)")
	}
	key := os.Getenv("IMAGE_GEN_API_KEY")
	if key == "" {
		key = os.Getenv("EMBEDDING_API_KEY")
	}
	if key == "" {
		t.Skip("IMAGE_GEN_API_KEY / EMBEDDING_API_KEY not set")
	}

	img := image.NewRGBA(image.Rect(0, 0, 512, 384))
	for y := 0; y < 384; y++ {
		for x := 0; x < 512; x++ {
			img.Set(x, y, color.RGBA{R: 245, G: 238, B: 221, A: 255})
		}
	}
	for y := 120; y < 260; y++ {
		for x := 180; x < 330; x++ {
			img.Set(x, y, color.RGBA{R: 47, G: 125, B: 99, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	ref := "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())

	p := NewArkProvider(key, "https://ark.cn-beijing.volces.com/api/v3",
		"doubao-seedream-5-0-flash-260915", false, 180*time.Second, 32<<20)
	start := time.Now()
	out, err := p.Generate(context.Background(), Request{
		Prompt:     "把这张图改成水彩画风格，保持构图和主体位置不变",
		Resolution: "1K",
		Images:     []string{ref},
	})
	if err != nil {
		t.Fatalf("probe failed: %v", err)
	}
	if len(out.Data) == 0 || out.Width == 0 || out.Height == 0 {
		t.Fatalf("bad output: %d bytes, %dx%d", len(out.Data), out.Width, out.Height)
	}
	t.Logf("edit probe ok: %s, %d bytes, %dx%d, took %s（参考图 512x384，比例是否保持看这里）",
		out.Mime, len(out.Data), out.Width, out.Height, time.Since(start).Round(time.Millisecond))
}
