package main

import (
	"testing"
)

// TestScaledSizePresets 验证四档画质在 1080p 屏幕上确实得到不同分辨率
// （旧实现固定按 2×2 缩小，四档宽度全是 960，切换画质看不出区别）。
func TestScaledSizePresets(t *testing.T) {
	w, h := 1920, 1080
	seen := map[int]string{}
	for name, p := range screenQualityPresets {
		tw, th := scaledSize(w, h, p.Width)
		if tw != p.Width {
			t.Errorf("画质 %s 目标宽度应为 %d，实际 %d", name, p.Width, tw)
		}
		if th != h*p.Width/w {
			t.Errorf("画质 %s 目标高度应为 %d，实际 %d", name, h*p.Width/w, th)
		}
		if prev, dup := seen[tw]; dup {
			t.Errorf("画质 %s 与 %s 解析出相同宽度 %d，切换无效果", name, prev, tw)
		}
		seen[tw] = name
	}
}

func TestScaledSizeNoUpscale(t *testing.T) {
	cases := []struct {
		w, h, max, tw, th int
	}{
		{1920, 1080, 1024, 1024, 576},
		{1366, 768, 1280, 1280, 719},
		{800, 600, 1024, 800, 600}, // 屏幕本身不宽于档位：保持原尺寸
		{640, 480, 640, 640, 480},
		{1920, 1080, 0, 1920, 1080},
	}
	for _, c := range cases {
		tw, th := scaledSize(c.w, c.h, c.max)
		if tw != c.tw || th != c.th {
			t.Errorf("scaledSize(%d,%d,%d) = %dx%d，期望 %dx%d", c.w, c.h, c.max, tw, th, c.tw, c.th)
		}
	}
}

// TestDownsampleBGRA 验证面积平均：4×2 源图缩到 2×1，每个目标像素取 2×2 均值。
func TestDownsampleBGRA(t *testing.T) {
	// 源图 BGRA（每像素 4 字节），两行
	src := []byte{
		// row 0: (B,G,R,A) x4
		0, 0, 0, 255, 10, 20, 30, 255, 100, 100, 100, 255, 200, 200, 200, 255,
		// row 1
		0, 0, 0, 255, 30, 40, 50, 255, 100, 100, 100, 255, 200, 200, 200, 255,
	}
	dst := make([]byte, 2*1*4)
	downsampleBGRA(dst, src, 4, 2, 2, 1)
	// 左目标像素：4 个源像素 B/G/R = (0,0,0) (10,20,30) (0,0,0) (30,40,50)
	// 均值 → R=20 G=15 B=10（目标缓冲为 RGBA 顺序）
	if dst[0] != 20 || dst[1] != 15 || dst[2] != 10 || dst[3] != 255 {
		t.Errorf("左像素 RGBA=%v，期望 [20 15 10 255]", dst[0:4])
	}
	// 右目标像素：2×2 个 (100,100,100) 与 (200,200,200)，均值 150
	if dst[4] != 150 || dst[5] != 150 || dst[6] != 150 || dst[7] != 255 {
		t.Errorf("右像素 RGBA=%v，期望 [150 150 150 255]", dst[4:8])
	}
}

// TestDownsampleBGRA_ARBITRARY 验证非整数缩放比例（1920→1024）不越界且尺寸正确。
func TestDownsampleBGRA_ARBITRARY(t *testing.T) {
	w, h := 37, 21
	src := make([]byte, w*h*4)
	for i := range src {
		src[i] = 255
	}
	tw, th := scaledSize(w, h, 16)
	dst := make([]byte, tw*th*4)
	downsampleBGRA(dst, src, w, h, tw, th)
	for i := 0; i < tw*th; i++ {
		j := i * 4
		if dst[j] != 255 || dst[j+1] != 255 || dst[j+2] != 255 || dst[j+3] != 255 {
			t.Fatalf("像素 %d 异常: %v", i, dst[j:j+4])
		}
	}
}
