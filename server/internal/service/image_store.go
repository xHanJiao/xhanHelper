package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/util/imgshrink"
)

// 图片魔数白名单：mime → 扩展名。只认这四种，svg/可执行/HTML 一律拒绝（防脚本注入）。
var imageExtByMime = map[string]string{
	"image/png":  "png",
	"image/jpeg": "jpg",
	"image/gif":  "gif",
	"image/webp": "webp",
}

var (
	// ErrImageTooLarge 超出单图大小上限
	ErrImageTooLarge = errors.New("图片超出大小上限")
	// ErrImageUnsupported 不是受支持的图片类型（魔数校验失败）
	ErrImageUnsupported = errors.New("不支持的图片类型（仅 png/jpeg/webp/gif）")
)

// FileUploader — 把图片字节上传到 LLM 侧，返回其文件 ID（DeepSeek Files API 的 file_id）。
// 抽象成接口是为了让 service 不依赖具体 LLM 厂商，也便于测试。
type FileUploader interface {
	Upload(ctx context.Context, filename string, data []byte) (string, error)
}

// ImageDescriber — 把 LLM 侧的 file_id 转成一句简短文字描述。
// 可选依赖（nil 时跳过描述生成）；由 agent 层实现，避免 service 依赖具体 LLM 厂商。
type ImageDescriber interface {
	Describe(ctx context.Context, fileID string) (string, error)
}

// ImageIndexer — 图片描述的向量索引（语义搜索用）。
// 可选依赖（nil 时不建索引，语义搜索会缺结果）；由 agent 层实现，避免 service 依赖具体 LLM 厂商。
type ImageIndexer interface {
	IndexImage(ctx context.Context, userID, imageID, description string) error
	RemoveImages(ctx context.Context, imageIDs []string) error
}

// imageDescribeConcurrency 同时进行的识图外呼上限（单次最长 90s，批量上传时避免打爆）。
const imageDescribeConcurrency = 3

// ImageFileIDConcurrency 解析图片 file_id 时的并发上限（发送路径与历史重放共用）。
// 与服务端识图并发、DeepSeek Files API 的承受度对齐；再高收益递减。
const ImageFileIDConcurrency = 4

// imageFileIDUploadTimeout 单次 Files API 上传的超时。
// 上传与调用方的请求生命周期解耦：用户关流不应该把同一张图的其他等待者一起打掉。
const imageFileIDUploadTimeout = 90 * time.Second

// imageFitConcurrency fit 解码的并发上限。解码的是原图（MaxPixels=50MP，RGBA 峰值可到约 200MB），
// 2 个并发是 2 vCPU 的合适上限；也保证一页 4–12 张图不会同时解码把内存顶满。
const imageFitConcurrency = 2

// imageFitWarmQueue 上传后 fit 预热队列长度。满了直接丢弃：打开页面时会重新触发，不阻塞上传。
const imageFitWarmQueue = 64

// imageFitTimeout 单张图共享解码的超时（与 leader 的请求生命周期解耦）。
const imageFitTimeout = 2 * time.Minute

// ensureCall 同一张图的在途 file_id 上传；done 关闭后 fileID/err 可读。
type ensureCall struct {
	done   chan struct{}
	fileID string
	err    error
}

// fitCall 同一张图的在途 fit 解码；done 关闭后 data/mime/err 可读。
type fitCall struct {
	done chan struct{}
	data []byte
	mime string
	err  error
}

// ImageStore — 图床：磁盘文件 + ImageAsset 记录的唯一入口。
// 文档配图与聊天图片输入共用；读取策略由 ImageAsset.Visibility 决定。
type ImageStore struct {
	dir       string
	maxBytes  int64
	repo      *ImageAssetRepo
	uploader  FileUploader   // 可为 nil：未配置时图片无法送模型，但不影响存取
	describer ImageDescriber // 可为 nil：未接线时不生成描述
	indexer   ImageIndexer   // 可为 nil：未接线时不建描述向量

	descMu     sync.Mutex
	describing map[string]bool // 在途去重：同一张图不并发识图
	descSem    chan struct{}   // 识图并发信号量

	ensureMu       sync.Mutex
	ensureInflight map[string]*ensureCall // 同一张图的 file_id 上传单飞

	fitMu       sync.Mutex
	fitInflight map[string]*fitCall // 同一张图的 fit 解码单飞
	fitSem      chan struct{}       // fit/thumb 解码并发信号量

	thumbMu       sync.Mutex
	thumbInflight map[string]*fitCall // 同一张图的 thumb 解码单飞

	warmCh chan model.ImageAsset
	// shrink 默认 imgshrink.Shrink；抽成字段只为测试注入可控实现（阻塞/计数/延迟）。
	shrink func(data []byte, maxEdge, quality int) ([]byte, string, error)
}

// NewImageStore 创建图床。repo 为 nil 时 panic（接线 bug 炸在明处）。
func NewImageStore(dir string, maxBytes int64, repo *ImageAssetRepo, uploader FileUploader) *ImageStore {
	if repo == nil {
		panic("image_store: nil repo (wiring bug)")
	}
	if dir == "" {
		panic("image_store: empty image_dir")
	}
	return &ImageStore{
		dir:            dir,
		maxBytes:       maxBytes,
		repo:           repo,
		uploader:       uploader,
		describing:     make(map[string]bool),
		descSem:        make(chan struct{}, imageDescribeConcurrency),
		ensureInflight: make(map[string]*ensureCall),
		fitInflight:    make(map[string]*fitCall),
		fitSem:         make(chan struct{}, imageFitConcurrency),
		thumbInflight:  make(map[string]*fitCall),
		warmCh:         make(chan model.ImageAsset, imageFitWarmQueue),
		shrink:         imgshrink.Shrink,
	}
}

// Dir 返回图片根目录（启动时创建 + 打日志用）
func (s *ImageStore) Dir() string { return s.dir }

// MaxBytes 返回单图大小上限（上传接口据此限制请求体大小）
func (s *ImageStore) MaxBytes() int64 { return s.maxBytes }

// Repo 暴露底层 repo，供控制器做查询/鉴权校验
func (s *ImageStore) Repo() *ImageAssetRepo { return s.repo }

// SetDescriber 注入描述生成器（启动装配调用一次）。d 为 nil 时表示不生成描述。
func (s *ImageStore) SetDescriber(d ImageDescriber) { s.describer = d }

// SetIndexer 注入描述向量索引器（启动装配调用一次）。i 为 nil 时不建索引。
func (s *ImageStore) SetIndexer(i ImageIndexer) { s.indexer = i }

// FilePath 返回记录的磁盘绝对/相对路径。id 来自 DB，不含用户输入，天然免疫目录穿越。
func (s *ImageStore) FilePath(a *model.ImageAsset) string {
	return filepath.Join(s.dir, a.ID+"."+a.Ext)
}

// HasFile — 记录在、磁盘文件还在。给 list_images 标「死图」用：导库只搬 DB、
// 换机、外部删除都会留下这种记录；不标出来，模型会挑中它再在 create 里整笔失败。
func (s *ImageStore) HasFile(a *model.ImageAsset) bool {
	_, err := os.Stat(s.FilePath(a))
	return err == nil
}

// Upload 落盘 + 建记录。同用户内容相同则直接复用已有记录（去重）。
func (s *ImageStore) Upload(ctx context.Context, userID, source, visibility string, data []byte) (*model.ImageAsset, error) {
	if int64(len(data)) > s.maxBytes {
		return nil, fmt.Errorf("%w: %d > %d", ErrImageTooLarge, len(data), s.maxBytes)
	}
	mime := http.DetectContentType(data)
	ext, ok := imageExtByMime[mime]
	if !ok {
		return nil, fmt.Errorf("%w: detected %s", ErrImageUnsupported, mime)
	}

	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	existing, err := s.repo.FindBySHA(ctx, userID, digest)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("lookup image by sha: %w", err)
	}
	if existing != nil {
		// 记录在、文件没了（导库不带 images / 换机 / 外部删除）：用这次上传的字节补回去。
		// 不补的话 DataURI 会一直报「图片文件已丢失」，而且每次重传都命中这条坏记录。
		path := s.FilePath(existing)
		if _, statErr := os.Stat(path); statErr != nil {
			if err := os.MkdirAll(s.dir, 0o755); err != nil {
				return nil, fmt.Errorf("create image dir: %w", err)
			}
			if err := os.WriteFile(path, data, 0o644); err != nil {
				return nil, fmt.Errorf("restore image file: %w", err)
			}
			logging.S().Infof("[image] restored missing file for %s", shortID(existing.ID))
		}
		// 老图（本功能上线前入库）没有描述，补齐一次
		if existing.DescriptionAt == nil {
			s.describeAsync(*existing)
		}
		s.warmFitAsync(*existing)
		return existing, nil
	}

	id := uuid.NewString()
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return nil, fmt.Errorf("create image dir: %w", err)
	}
	// 直接写即可：文件只在 DB 记录建立之后才可达，读者不会看到半截文件
	if err := os.WriteFile(filepath.Join(s.dir, id+"."+ext), data, 0o644); err != nil {
		return nil, fmt.Errorf("write image file: %w", err)
	}

	asset := &model.ImageAsset{
		ID:         id,
		UserID:     userID,
		Ext:        ext,
		Mime:       mime,
		Bytes:      int64(len(data)),
		SHA256:     digest,
		Visibility: visibility,
		Source:     source,
	}
	if err := s.repo.Create(ctx, asset); err != nil {
		_ = os.Remove(filepath.Join(s.dir, id+"."+ext)) // 记录失败则回滚文件，避免孤儿
		return nil, fmt.Errorf("create image record: %w", err)
	}
	s.describeAsync(*asset) // 传值拷贝：后台不要读/写调用方持有的同一指针
	s.warmFitAsync(*asset)
	return asset, nil
}

// UploadGenerated 落盘生成图，并把 prompt 当描述（生成图不再识图）。
// 去重命中别的来源（同一份字节先在聊天里上传过）时保留原描述，不覆盖。
// 描述写库失败只降级记日志：图已经生成，不能因为摘要失败把结果丢掉。
func (s *ImageStore) UploadGenerated(ctx context.Context, userID, visibility string, data []byte, prompt string) (*model.ImageAsset, error) {
	asset, err := s.Upload(ctx, userID, model.ImageSourceGenerated, visibility, data)
	if err != nil {
		return nil, err
	}
	if asset.Source != model.ImageSourceGenerated {
		return asset, nil
	}
	desc := truncateImageDescription(prompt)
	if err := s.repo.SetDescription(ctx, asset.ID, desc); err != nil {
		logging.L().Error(fmt.Sprintf("[image] set generated description %s failed", shortID(asset.ID)), zap.Error(err))
		return asset, nil
	}
	s.indexDescription(ctx, asset.UserID, asset.ID, desc)
	return asset, nil
}

// truncateImageDescription 截到描述列宽（按字，不是字节）。
func truncateImageDescription(s string) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= model.ImageDescriptionMaxRunes {
		return s
	}
	return string([]rune(s)[:model.ImageDescriptionMaxRunes])
}

// indexDescription 描述落库后的向量索引；失败只影响语义搜索（下次启动 warmup 会补）。
func (s *ImageStore) indexDescription(ctx context.Context, userID, imageID, desc string) {
	if s.indexer == nil {
		return
	}
	// 单独给短超时：别把调用方的预算耗在 embedding 上。
	idxCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	if err := s.indexer.IndexImage(idxCtx, userID, imageID, desc); err != nil {
		logging.L().Error(fmt.Sprintf("[image] index description %s failed", shortID(imageID)), zap.Error(err))
	}
}

// describeAsync 上传后异步生成描述。best-effort：失败只记日志，不阻塞上传。
// 同一张图在途时跳过（去重路径可能对同一 id 重复调用）；外呼并发受信号量限制。
func (s *ImageStore) describeAsync(asset model.ImageAsset) {
	// 生成图用 prompt 当描述（走 UploadGenerated），不再识图。
	if asset.Source == model.ImageSourceGenerated {
		return
	}
	if s.describer == nil {
		return
	}
	s.descMu.Lock()
	if s.describing[asset.ID] {
		s.descMu.Unlock()
		return
	}
	s.describing[asset.ID] = true
	s.descMu.Unlock()

	go func() {
		defer func() {
			s.descMu.Lock()
			delete(s.describing, asset.ID)
			s.descMu.Unlock()
		}()
		s.descSem <- struct{}{}
		defer func() { <-s.descSem }()

		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if err := s.describe(ctx, &asset); err != nil {
			logging.L().Error(fmt.Sprintf("[image] describe %s failed", asset.ID[:8]), zap.Error(err))
		}
	}()
}

// StartFitWarm 启动上传后的 fit 预热 worker（装配层调用一次）。
// 不放进构造函数：测试需要完全可控的同步语义，预热只在生产装配后开启。
func (s *ImageStore) StartFitWarm() {
	go s.warmLoop()
}

// warmFitAsync 上传成功后投递异步预热。有界队列满了就丢弃：打开页面时会重新触发，不阻塞上传。
func (s *ImageStore) warmFitAsync(a model.ImageAsset) {
	select {
	case s.warmCh <- a:
	default:
		logging.S().Warnf("[image] fit warm queue full, skip %s", shortID(a.ID))
	}
}

// warmLoop 串行消费预热队列：预热是后台补缓存，只开 1 个 worker，不和前台请求抢 CPU。
func (s *ImageStore) warmLoop() {
	for a := range s.warmCh {
		s.warmFit(a)
	}
}

// warmFit 生成一张图的 fit 缓存（幂等：已有缓存直接跳过）。失败只记日志，不重试。
func (s *ImageStore) warmFit(a model.ImageAsset) {
	if a.Mime == "image/gif" || a.Mime == "image/webp" {
		return // 这两种 FitBytes 本来就原样返回，没有可预热的产物
	}
	if _, _, ok := s.inlineCache(a.ID); ok {
		return
	}
	// follower 等待也要有上限：leader 若卡在不响应 ctx 的 IO 上，worker 不能被永久阻塞。
	ctx, cancel := context.WithTimeout(context.Background(), imageFitTimeout)
	defer cancel()
	start := time.Now()
	if _, _, err := s.fitOnce(ctx, &a); err != nil {
		logging.L().Error(fmt.Sprintf("[image] warm fit %s failed", shortID(a.ID)), zap.Error(err))
		return
	}
	logging.S().Infof("[image] warm fit %s in %s", shortID(a.ID), time.Since(start).Round(time.Millisecond))
}

// describe 生成并回写描述；失败时记录一次尝试时间，避免无限重试。
func (s *ImageStore) describe(ctx context.Context, a *model.ImageAsset) error {
	fileID, err := s.EnsureFileID(ctx, a)
	if err != nil {
		s.noteDescribed(a.ID)
		return fmt.Errorf("ensure file id: %w", err)
	}
	desc, err := s.describer.Describe(ctx, fileID)
	if err != nil {
		s.noteDescribed(a.ID)
		return fmt.Errorf("describe: %w", err)
	}
	if err := s.repo.SetDescription(ctx, a.ID, desc); err != nil {
		s.noteDescribed(a.ID) // 写库失败也标记一次，避免持久故障下反复识图
		return fmt.Errorf("save description: %w", err)
	}
	// 描述已落库；向量索引失败只影响语义搜索（下次启动 warmup 会补），不打断描述生成。
	s.indexDescription(ctx, a.UserID, a.ID, desc)
	logging.S().Infof("[image] described %s (user=%s)", a.ID[:8], a.UserID)
	return nil
}

// noteDescribed 记录一次失败尝试（写入失败不影响已完成的失败判定）。
func (s *ImageStore) noteDescribed(id string) {
	if err := s.repo.MarkDescriptionAttempted(context.Background(), id); err != nil {
		logging.L().Error(fmt.Sprintf("[image] mark description attempted %s failed", id[:8]), zap.Error(err))
	}
}

// Open 打开图片文件（供私有/公开读取）
func (s *ImageStore) Open(a *model.ImageAsset) (*os.File, error) {
	return os.Open(s.FilePath(a))
}

// 内联压缩参数 — 产物页按 760px 宽设计、右栏最宽 1200，Retina 到顶也就 ~2400 物理像素，
// 1600 够看；q85 在照片上看不出差别，体积通常只有原图的 1/8（见 docs/design/html-artifact §4.3）。
//
// 为什么要压：原图动辄 4000×3000 / 3–5MB，再乘 1.33 倍 base64 膨胀，几张就顶满整页上限。
const (
	InlineMaxEdge     = 1600
	InlineJPEGQuality = 85
)

// 缩略图参数 — 图片库网格用（格子约 150–170pt）：320px 在 Retina 上够清晰，
// q80 单张通常 15–40KB；一屏 40 张约 1MB，比 fit/1600 的 10MB+ 低一个数量级。
const (
	ThumbMaxEdge     = 320
	ThumbJPEGQuality = 80
)

// shortcut: 缓存只按 id 命名、没有版本键 —— 改 InlineMaxEdge / InlineJPEGQuality /
// ThumbMaxEdge / ThumbJPEGQuality 之后老缓存仍会吐旧尺寸旧画质，必须手删
// images/inline/ 或 images/thumbs/ 才生效；要长期调参再加参数进文件名。
func (s *ImageStore) inlineCacheDir() string { return filepath.Join(s.dir, "inline") }
func (s *ImageStore) thumbCacheDir() string  { return filepath.Join(s.dir, "thumbs") }

// cacheFile 找已压好的副本（jpg 优先，其次 png）。没有就返回 ok=false。
func (s *ImageStore) cacheFile(dir, id string) (path, mime string, ok bool) {
	for _, c := range []struct{ ext, mime string }{{"jpg", "image/jpeg"}, {"png", "image/png"}} {
		p := filepath.Join(dir, id+"."+c.ext)
		if fi, err := os.Stat(p); err == nil && fi.Size() > 0 {
			return p, c.mime, true
		}
	}
	return "", "", false
}

func (s *ImageStore) inlineCache(id string) (path, mime string, ok bool) {
	return s.cacheFile(s.inlineCacheDir(), id)
}

func (s *ImageStore) thumbCache(id string) (path, mime string, ok bool) {
	return s.cacheFile(s.thumbCacheDir(), id)
}

// removeCache — 原图删除/清理时一并删掉派生副本（否则缓存目录会越攒越多）。
func (s *ImageStore) removeCache(dir, id string) {
	for _, ext := range []string{"jpg", "png"} {
		if err := os.Remove(filepath.Join(dir, id+"."+ext)); err != nil && !os.IsNotExist(err) {
			logging.L().Error(fmt.Sprintf("[image] remove cache %s/%s failed", filepath.Base(dir), shortID(id)), zap.Error(err))
		}
	}
}

func (s *ImageStore) removeInlineCache(id string) { s.removeCache(s.inlineCacheDir(), id) }
func (s *ImageStore) removeThumbCache(id string)  { s.removeCache(s.thumbCacheDir(), id) }

// writeCache — 原子落盘（临时文件 + rename）：读者要么看不到，要么看到完整文件。
func (s *ImageStore) writeCache(dir, id, mime string, data []byte) error {
	ext := "jpg"
	if mime == "image/png" {
		ext = "png"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create cache dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, id+".*.tmp")
	if err != nil {
		return fmt.Errorf("create cache temp: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return fmt.Errorf("write cache temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("close cache temp: %w", err)
	}
	if err := os.Rename(tmpName, filepath.Join(dir, id+"."+ext)); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("rename cache: %w", err)
	}
	return nil
}

func dataURI(mime string, data []byte) string {
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

// FitBytes — 读「适合屏幕」的压缩副本（最长边 1600 / q85），给灵阅读路与导出内联共用。
//
// 必须带 owner：作品页只允许取自己的图。文件缺失（被清理）按错误返回，
// 让调用方整页失败，而不是静默少一张用户点名要的图。
//
// 压缩结果按 id 落盘缓存（images/inline/），同一张图第二次直接读。
// 同一张图并发时只解码一次（fitOnce），全局解码并发上限 2（fitAndCache）。
// GIF/WebP 原样返回：缓存只有 jpg/png 两种扩展，重编码还会丢动画。
func (s *ImageStore) FitBytes(ctx context.Context, userID, id string) ([]byte, string, error) {
	a, err := s.repo.GetByIDAndUser(ctx, id, userID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, "", errors.New("图片不存在或已被清理")
		}
		return nil, "", fmt.Errorf("查图片记录: %w", err)
	}
	return s.FitBytesForAsset(ctx, a)
}

// FitBytesForAsset — 同 FitBytes，但调用方已经拿到并校验过 owner 的记录。
// 批量取图时先用一次 IN 查询拿 assets，再逐张调这里，避免循环内逐条查库。
func (s *ImageStore) FitBytesForAsset(ctx context.Context, a *model.ImageAsset) ([]byte, string, error) {
	if a.Mime == "image/gif" || a.Mime == "image/webp" {
		data, err := os.ReadFile(s.FilePath(a))
		if err != nil {
			if os.IsNotExist(err) {
				return nil, "", errors.New("图片文件已丢失（可能被清理）")
			}
			return nil, "", fmt.Errorf("读图片文件: %w", err)
		}
		return data, a.Mime, nil
	}

	if p, mime, ok := s.inlineCache(a.ID); ok {
		data, err := os.ReadFile(p)
		if err == nil {
			return data, mime, nil
		}
		// 缓存坏了不影响正确性：往下重新压。这里不记日志，持久错误由 fitAndCache 记一次，避免同一错误打两条
	}

	return s.fitOnce(ctx, a)
}

// ThumbBytes — 图片库缩略图（最长边 320 / q80）。必须带 owner。
// 生成失败（超大图/解码失败）按错误返回，客户端回退原图；
// GIF/WebP 与 fit 一样原样返回（缓存只有 jpg/png，重编码会丢动画）。
func (s *ImageStore) ThumbBytes(ctx context.Context, userID, id string) ([]byte, string, error) {
	a, err := s.repo.GetByIDAndUser(ctx, id, userID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, "", errors.New("图片不存在或已被清理")
		}
		return nil, "", fmt.Errorf("查图片记录: %w", err)
	}
	return s.ThumbBytesForAsset(ctx, a)
}

// ThumbBytesForAsset — 同 ThumbBytes，但调用方已拿到并校验过 owner 的记录。
func (s *ImageStore) ThumbBytesForAsset(ctx context.Context, a *model.ImageAsset) ([]byte, string, error) {
	if a.Mime == "image/gif" || a.Mime == "image/webp" {
		return s.FitBytesForAsset(ctx, a)
	}
	if p, mime, ok := s.thumbCache(a.ID); ok {
		data, err := os.ReadFile(p)
		if err == nil {
			return data, mime, nil
		}
		// 缓存坏了不影响正确性：往下重新压。这里不记日志，持久错误由 thumbAndCache 记一次。
	}
	return s.thumbOnce(ctx, a)
}

// thumbOnce 同一张图的缩略图解码单飞。
func (s *ImageStore) thumbOnce(ctx context.Context, a *model.ImageAsset) (data []byte, mime string, err error) {
	s.thumbMu.Lock()
	if call, ok := s.thumbInflight[a.ID]; ok {
		s.thumbMu.Unlock()
		select {
		case <-call.done:
			return call.data, call.mime, call.err
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	call := &fitCall{done: make(chan struct{})}
	s.thumbInflight[a.ID] = call
	s.thumbMu.Unlock()

	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("thumb 解码异常: %v", r)
			logging.S().Errorf("[image] thumb %s panic: %v\n%s", shortID(a.ID), r, debug.Stack())
		}
		s.thumbMu.Lock()
		call.data, call.mime, call.err = data, mime, err
		delete(s.thumbInflight, a.ID)
		close(call.done)
		s.thumbMu.Unlock()
	}()

	// 共享解码脱离 leader 的请求 ctx：leader 被取消不该让其他等待者一起失败。
	workCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), imageFitTimeout)
	defer cancel()
	return s.thumbAndCache(workCtx, a)
}

// thumbAndCache 解码 + 缩略 + 落缓存（调用方已保证单飞，且不是 GIF/WebP）。
func (s *ImageStore) thumbAndCache(ctx context.Context, a *model.ImageAsset) ([]byte, string, error) {
	if p, mime, ok := s.thumbCache(a.ID); ok {
		if data, err := os.ReadFile(p); err == nil {
			return data, mime, nil
		} else {
			logging.L().Error(fmt.Sprintf("[image] read thumb cache %s failed", shortID(a.ID)), zap.Error(err))
		}
	}
	src, err := os.ReadFile(s.FilePath(a))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, "", errors.New("图片文件已丢失（可能被清理）")
		}
		return nil, "", fmt.Errorf("读图片文件: %w", err)
	}
	// 复用 fit 的解码信号量：缩略图也要解原图，必须和 fit 一起受限，
	// 否则一屏 40 张同时解码会把内存顶满。
	select {
	case s.fitSem <- struct{}{}:
		defer func() { <-s.fitSem }()
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
	out, mime, err := s.shrink(src, ThumbMaxEdge, ThumbJPEGQuality)
	if err != nil {
		if errors.Is(err, imgshrink.ErrTooLarge) {
			return nil, "", fmt.Errorf("%w，换一张小一点的图", err)
		}
		return nil, "", err
	}
	if err := s.writeCache(s.thumbCacheDir(), a.ID, mime, out); err != nil {
		// 写不进缓存不影响本次结果，下次再压一遍而已
		logging.L().Error(fmt.Sprintf("[image] write thumb cache %s failed", shortID(a.ID)), zap.Error(err))
	}
	return out, mime, nil
}

// fitOnce 同一张图的解码单飞：并发的页面请求与后台预热共用一次结果。
func (s *ImageStore) fitOnce(ctx context.Context, a *model.ImageAsset) (data []byte, mime string, err error) {
	s.fitMu.Lock()
	if call, ok := s.fitInflight[a.ID]; ok {
		s.fitMu.Unlock()
		select {
		case <-call.done:
			return call.data, call.mime, call.err
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	call := &fitCall{done: make(chan struct{})}
	s.fitInflight[a.ID] = call
	s.fitMu.Unlock()

	// 收尾放在 defer：解码 panic 也要唤醒等待者并删 inflight，否则这张图之后每次请求都卡到 ctx 超时。
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("fit 解码异常: %v", r)
			logging.S().Errorf("[image] fit %s panic: %v\n%s", shortID(a.ID), r, debug.Stack())
		}
		s.fitMu.Lock()
		call.data, call.mime, call.err = data, mime, err
		delete(s.fitInflight, a.ID)
		close(call.done)
		s.fitMu.Unlock()
	}()

	// 共享解码脱离 leader 的请求 ctx：leader 被取消不该让其他等待者/预热一起失败。
	workCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), imageFitTimeout)
	defer cancel()
	return s.fitAndCache(workCtx, a)
}

// fitAndCache 真正解码 + 缩放 + 落缓存（调用方已保证单飞）。
func (s *ImageStore) fitAndCache(ctx context.Context, a *model.ImageAsset) ([]byte, string, error) {
	// 拿到单飞领导权前，上一个领导可能刚写完缓存：再查一次，避免重复解码。
	if p, mime, ok := s.inlineCache(a.ID); ok {
		if data, err := os.ReadFile(p); err == nil {
			return data, mime, nil
		} else {
			logging.L().Error(fmt.Sprintf("[image] read inline cache %s failed", shortID(a.ID)), zap.Error(err))
		}
	}
	src, err := os.ReadFile(s.FilePath(a))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, "", errors.New("图片文件已丢失（可能被清理）")
		}
		return nil, "", fmt.Errorf("读图片文件: %w", err)
	}
	// 解码并发上限：超出就排队。原图上限 50MP（RGBA 峰值可到约 200MB），2 个并发是 2 vCPU 的合适上限。
	select {
	case s.fitSem <- struct{}{}:
		defer func() { <-s.fitSem }()
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
	out, mime, err := s.shrink(src, InlineMaxEdge, InlineJPEGQuality)
	if err != nil {
		if errors.Is(err, imgshrink.ErrTooLarge) {
			return nil, "", fmt.Errorf("%w，换一张小一点的图", err)
		}
		return nil, "", err
	}
	if err := s.writeCache(s.inlineCacheDir(), a.ID, mime, out); err != nil {
		// 写不进缓存不影响本次结果，下次再压一遍而已
		logging.L().Error(fmt.Sprintf("[image] write inline cache %s failed", shortID(a.ID)), zap.Error(err))
	}
	return out, mime, nil
}

// DataURI — 把用户的图片读成 data: URI，供下载/PDF 内联。
func (s *ImageStore) DataURI(ctx context.Context, userID, id string) (string, error) {
	data, mime, err := s.FitBytes(ctx, userID, id)
	if err != nil {
		return "", err
	}
	return dataURI(mime, data), nil
}

// shortID — 日志里只打 id 前缀（id 是 uuid，取 8 位够定位）。
func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// EnsureFileID 确保图片在 LLM 侧有 file_id（缺失则懒上传并回填）。
// 上传过或上传成功都返回可用的 file_id；不可用时返回 error，调用方应跳过该图而非整体失败。
// 同一张图只会真正上传一次：并发的 later caller 等同一个结果（后台识图与发送路径共用）。
func (s *ImageStore) EnsureFileID(ctx context.Context, a *model.ImageAsset) (string, error) {
	if a.DeepSeekFileID != "" {
		return a.DeepSeekFileID, nil
	}
	if s.uploader == nil {
		return "", errors.New("未配置图片上传能力（LLM provider 不支持）")
	}

	s.ensureMu.Lock()
	if call, ok := s.ensureInflight[a.ID]; ok {
		s.ensureMu.Unlock()
		select {
		case <-call.done:
			return call.fileID, call.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	call := &ensureCall{done: make(chan struct{})}
	s.ensureInflight[a.ID] = call
	s.ensureMu.Unlock()

	fileID, err := s.uploadFileID(ctx, a)

	s.ensureMu.Lock()
	call.fileID, call.err = fileID, err
	delete(s.ensureInflight, a.ID)
	close(call.done)
	s.ensureMu.Unlock()

	return fileID, err
}

// uploadFileID 真正执行一次 Files API 上传（调用方已保证单飞）。
func (s *ImageStore) uploadFileID(parent context.Context, a *model.ImageAsset) (string, error) {
	data, err := os.ReadFile(s.FilePath(a))
	if err != nil {
		return "", fmt.Errorf("read image file: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), imageFileIDUploadTimeout)
	defer cancel()
	fileID, err := s.uploader.Upload(ctx, a.ID+"."+a.Ext, data)
	if err != nil {
		return "", fmt.Errorf("upload to llm: %w", err)
	}
	if err := s.repo.SetDeepSeekFileID(ctx, a.ID, fileID); err != nil {
		// 回填失败不影响本次使用，只是下次会重复上传
		logging.L().Error(fmt.Sprintf("[image] backfill file_id for %s failed", shortID(a.ID)), zap.Error(err))
	}
	return fileID, nil
}

// Delete 删除磁盘文件 + 记录。文件不存在不算错（幂等）。
func (s *ImageStore) Delete(ctx context.Context, a *model.ImageAsset) error {
	if err := os.Remove(s.FilePath(a)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove image file: %w", err)
	}
	s.removeInlineCache(a.ID)
	s.removeThumbCache(a.ID)
	if err := s.repo.Delete(ctx, a.ID, a.UserID); err != nil {
		return fmt.Errorf("delete image record: %w", err)
	}
	s.removeVectors(ctx, []string{a.ID})
	return nil
}

// removeVectors 清理描述向量。best-effort：搜索结果最终以 DB 为准，
// 向量删不掉最多留孤儿，不会让已删除的图被搜出来。
func (s *ImageStore) removeVectors(ctx context.Context, ids []string) {
	if s.indexer == nil || len(ids) == 0 {
		return
	}
	if err := s.indexer.RemoveImages(ctx, ids); err != nil {
		logging.L().Error(fmt.Sprintf("[image] remove vectors (%d ids) failed", len(ids)), zap.Error(err))
	}
}

// ImageCleanupStats — 一次清理的结果
type ImageCleanupStats struct {
	Referenced int
	Orphans    int
	Missing    int // 记录还在但磁盘文件已丢失（迁移/外部删除遗留）
}

// Cleanup 按保留期清理过期图片：
//   - 被消息引用过的：last_used_at 早于 ttlDays 天
//   - 从未被引用的孤儿：created_at 早于 orphanDays 天
//   - 记录在、磁盘文件已丢失的：无条件删记录（脏数据自愈）
//
// source=doc 只是来源标记，不再豁免：寿命由 image_refs 的 pin 决定（灵阅页面 / 文档）。
// 未被 pin 的文档图与其他图一样按上面的 TTL 回收。见 docs/design/document-image-refs/。
// ttlDays/orphanDays < 0 表示该类过期清理关闭（自愈恒开）。分批处理，失败只记日志不中断。
func (s *ImageStore) Cleanup(ctx context.Context, ttlDays, orphanDays int) (ImageCleanupStats, error) {
	var stats ImageCleanupStats
	now := time.Now()

	// 目录整体不可用（未挂载 / 被改名 / 换机只搬 DB）时直接放弃本次清理：
	// 否则逐文件 os.Stat 一律 ENOENT，会把全部记录（含 referenced）误判为 missing 删光。
	fi, err := os.Stat(s.dir)
	if err != nil {
		return stats, fmt.Errorf("image dir unavailable, skip cleanup: %w", err)
	}
	if !fi.IsDir() {
		return stats, fmt.Errorf("image dir not a directory, skip cleanup: %s", s.dir)
	}

	if orphanDays >= 0 {
		cutoff := now.AddDate(0, 0, -orphanDays)
		n, err := s.purge(ctx, cutoff, s.repo.ListStaleOrphans)
		stats.Orphans = n
		if err != nil {
			return stats, err
		}
	}
	if ttlDays >= 0 {
		cutoff := now.AddDate(0, 0, -ttlDays)
		n, err := s.purge(ctx, cutoff, s.repo.ListStaleReferenced)
		stats.Referenced = n
		if err != nil {
			return stats, err
		}
	}
	// 脏数据自愈：记录在、文件没了（迁移/外部删除遗留）一律删记录，不分 referenced。
	// 无条件执行：这类记录留着只会让前端反复 404。
	n, err := s.purgeMissingFiles(ctx)
	stats.Missing = n
	if err != nil {
		return stats, err
	}
	return stats, nil
}

// purgeMissingFiles 分页扫描全部记录，删掉磁盘文件已不存在的那些（返回删除的记录数）。
// 键集分页（id 游标）避免边扫边删时跳行。
func (s *ImageStore) purgeMissingFiles(ctx context.Context) (int, error) {
	const batch = 500
	const sampleMax = 5
	total := 0
	cursor := ""
	var sample []string
	defer func() {
		if total > 0 {
			logging.S().Infof("[image_cleanup] purged %d broken records (file missing), sample=%v", total, sample)
		}
	}()
	for {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		rows, err := s.repo.ListBatchAfter(ctx, cursor, batch)
		if err != nil {
			return total, fmt.Errorf("list image batch: %w", err)
		}
		if len(rows) == 0 {
			return total, nil
		}
		var missing []string
		for i := range rows {
			a := &rows[i]
			cursor = a.ID
			if _, statErr := os.Stat(s.FilePath(a)); os.IsNotExist(statErr) {
				missing = append(missing, a.ID)
				if len(sample) < sampleMax {
					sample = append(sample, a.ID)
				}
			} else if statErr != nil {
				// 权限/IO/网络盘未挂等：保守跳过，绝不误删有效记录
				logging.L().Warn(fmt.Sprintf("[image_cleanup] stat %s failed, skip", a.ID[:8]), zap.Error(statErr))
			}
		}
		if len(missing) > 0 {
			n, err := s.repo.DeleteBatch(ctx, missing)
			if err != nil {
				return total, fmt.Errorf("delete broken image records: %w", err)
			}
			total += int(n)
			// 部分删除时不动向量：分不清哪几条还在，留给下次对账/重启 warmup。
			if int(n) == len(missing) {
				s.removeVectors(ctx, missing)
			}
		}
	}
}

type staleLister func(ctx context.Context, cutoff time.Time, limit int) ([]model.ImageAsset, error)

// purge 分批拉取 + 删除，避免长事务与一次性大查询
func (s *ImageStore) purge(ctx context.Context, cutoff time.Time, list staleLister) (int, error) {
	const batch = 200
	total := 0
	for {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		rows, err := list(ctx, cutoff, batch)
		if err != nil {
			return total, fmt.Errorf("list stale images: %w", err)
		}
		if len(rows) == 0 {
			return total, nil
		}
		ids := make([]string, 0, len(rows))
		for i := range rows {
			a := &rows[i]
			if err := os.Remove(s.FilePath(a)); err != nil && !os.IsNotExist(err) {
				// 文件删不掉不阻断记录清理：留着记录只会反复重试，反而更糟
				logging.L().Error(fmt.Sprintf("[image_cleanup] remove file %s failed", shortID(a.ID)), zap.Error(err))
			}
			s.removeInlineCache(a.ID)
			s.removeThumbCache(a.ID)
			ids = append(ids, a.ID)
		}
		n, err := s.repo.DeleteBatch(ctx, ids)
		if err != nil {
			return total, fmt.Errorf("delete image records: %w", err)
		}
		total += int(n)
		if int(n) == len(ids) {
			s.removeVectors(ctx, ids)
		}
		// 删除没生效时必须退出，否则下一轮会取到同一批（死循环）
		if int(n) < len(ids) {
			logging.S().Infof("[image_cleanup] delete affected %d of %d rows, stopping to avoid a loop", n, len(ids))
			return total, nil
		}
	}
}
