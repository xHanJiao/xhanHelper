package imagegen

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestArkSize(t *testing.T) {
	cases := []struct {
		ratio, resolution, want string
	}{
		{"1:1", "1K", "1024x1024"},
		{"4:3", "1K", "1152x864"},
		{"3:4", "1K", "864x1152"},
		{"16:9", "1K", "1424x800"},
		{"9:16", "1K", "800x1424"},
		{"1:1", "2K", "2048x2048"},
		{"4:3", "2K", "2368x1776"},
		{"3:4", "2K", "1776x2368"},
		{"16:9", "2K", "2816x1584"},
		{"9:16", "2K", "1584x2816"},
	}
	for _, c := range cases {
		got, ok := arkSize(c.ratio, c.resolution)
		if !ok || got != c.want {
			t.Errorf("arkSize(%s,%s) = %q,%v want %q", c.ratio, c.resolution, got, ok, c.want)
		}
	}
	if _, ok := arkSize("2:1", "1K"); ok {
		t.Error("unsupported ratio should not map")
	}
	if _, ok := arkSize("4:5", "1K"); ok {
		t.Error("removed ratio 4:5 should not map")
	}
	if _, ok := arkSize("1:1", "4K"); ok {
		t.Error("unsupported resolution should not map")
	}
}

func tinyJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 200, G: 120, B: 40, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func TestArkProviderGenerate(t *testing.T) {
	jpg := tinyJPEG(t, 4, 5)
	var gotBody map[string]interface{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/images/generations":
			body, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(body, &gotBody); err != nil {
				t.Errorf("request body is not JSON: %v", err)
			}
			if r.Header.Get("Authorization") != "Bearer key" {
				t.Errorf("missing bearer auth: %q", r.Header.Get("Authorization"))
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"data": []map[string]string{{"url": "http://" + r.Host + "/img.jpg"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/img.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(jpg)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := NewArkProvider("key", srv.URL, "doubao-seedream-5-0-flash-260915", false, 5*time.Second, 1<<20)
	out, err := p.Generate(context.Background(), Request{Prompt: "一杯冷萃", Ratio: "4:3", Resolution: "1K"})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if !bytes.Equal(out.Data, jpg) {
		t.Error("downloaded bytes mismatch")
	}
	if out.Mime != "image/jpeg" {
		t.Errorf("mime = %q", out.Mime)
	}
	if out.Width != 4 || out.Height != 5 {
		t.Errorf("dims = %dx%d, want 4x5", out.Width, out.Height)
	}
	if gotBody["size"] != "1152x864" || gotBody["response_format"] != "url" || gotBody["model"] != "doubao-seedream-5-0-flash-260915" {
		t.Errorf("unexpected request body: %#v", gotBody)
	}
}

func TestArkProviderDownloadTooLarge(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/images/generations":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"data": []map[string]string{{"url": "http://" + r.Host + "/img.jpg"}},
			})
		default:
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(bytes.Repeat([]byte{0xff}, 128))
		}
	}))
	defer srv.Close()

	p := NewArkProvider("key", srv.URL, "m", false, 5*time.Second, 32)
	_, err := p.Generate(context.Background(), Request{Prompt: "x", Ratio: "1:1", Resolution: "1K"})
	if !errors.Is(err, ErrDownload) {
		t.Fatalf("err = %v, want ErrDownload", err)
	}
}

func TestMapArkStatus(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   error
	}{
		{401, "unauthorized", ErrAuth},
		{403, "model not activated", ErrAuth},
		{429, "too many", ErrRateLimit},
		{400, "sensitive content detected", ErrBlocked},
		{403, "blocked by content policy", ErrBlocked},
		{404, `{"error":{"code":"ModelNotOpen"}}`, ErrAuth},
		{500, "server error", nil},
	}
	for _, c := range cases {
		err := mapArkStatus(c.status, []byte(c.body))
		if c.want == nil {
			if err == nil || errors.Is(err, ErrAuth) || errors.Is(err, ErrRateLimit) || errors.Is(err, ErrBlocked) {
				t.Errorf("status %d err = %v, want generic", c.status, err)
			}
			continue
		}
		if !errors.Is(err, c.want) {
			t.Errorf("status %d err = %v, want %v", c.status, err, c.want)
		}
	}
}

func TestMapArkTransportError(t *testing.T) {
	if !errors.Is(mapArkTransportError(context.DeadlineExceeded), ErrTimeout) {
		t.Error("deadline should map to ErrTimeout")
	}
	if err := mapArkTransportError(context.Canceled); !errors.Is(err, context.Canceled) {
		t.Errorf("cancel should stay cancel, got %v", err)
	}
	if err := mapArkTransportError(errors.New("boom")); err == nil || errors.Is(err, ErrTimeout) {
		t.Errorf("generic transport error = %v", err)
	}
}

func TestLooksBlocked(t *testing.T) {
	if !looksBlocked([]byte(`{"error":"blocked by content policy"}`)) {
		t.Error("policy content should be blocked")
	}
	if looksBlocked([]byte(`{"error":"invalid size"}`)) {
		t.Error("invalid size should not be blocked")
	}
	if !strings.Contains(snippet(bytes.Repeat([]byte("a"), 400)), "…") {
		t.Error("long snippet should be truncated")
	}
}
