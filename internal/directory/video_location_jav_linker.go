package directory

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"

	"javboss/internal/common/logging"
	"javboss/internal/db"
	"javboss/internal/jav/scrape"
	"javboss/internal/jav/scrape/cover"
	"javboss/internal/models"
	"javboss/internal/util"
)

const (
	javLinkWorkerCount = 4 // 增加worker数可能会导致首次扫描目录时jav相关查询接口严重阻塞
	javLinkQueueSize   = 4096
)

type javLinkBatch struct {
	ctx      context.Context
	coverDir string
	tasks    chan int64
	seen     map[int64]struct{}
	mu       sync.Mutex
	closed   bool
	workers  sync.WaitGroup
	failures []string
}

func newJavLinkBatch(ctx context.Context, coverDir string) *javLinkBatch {
	if ctx == nil {
		ctx = context.Background()
	}
	batch := &javLinkBatch{
		ctx:      ctx,
		coverDir: coverDir,
		tasks:    make(chan int64, javLinkQueueSize),
		seen:     make(map[int64]struct{}),
	}
	for i := 0; i < javLinkWorkerCount; i++ {
		batch.workers.Add(1)
		go batch.worker()
	}
	return batch
}

func (b *javLinkBatch) Enqueue(locationID int64) {
	if b == nil || locationID <= 0 {
		return
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	if _, ok := b.seen[locationID]; ok {
		b.mu.Unlock()
		return
	}
	b.seen[locationID] = struct{}{}
	progress, _ := b.ctx.Value(directoryScanProgressKey{}).(*directoryScanProgress)
	progress.record(false)
	b.mu.Unlock()

	select {
	case b.tasks <- locationID:
	case <-b.ctx.Done():
	}
}

func (b *javLinkBatch) Wait() {
	if b == nil {
		return
	}

	b.mu.Lock()
	if !b.closed {
		b.closed = true
		close(b.tasks)
	}
	b.mu.Unlock()
	b.workers.Wait()
}

func (b *javLinkBatch) worker() {
	defer b.workers.Done()
	for locationID := range b.tasks {
		if err := b.ctx.Err(); err != nil {
			return
		}
		if err := processVideoLocationJavLink(b.ctx, b, locationID); err != nil {
			if errors.Is(err, context.Canceled) {
				return
			}
			logging.Error("video location jav link failed location=%d err=%v", locationID, err)
		}
		if progress, _ := b.ctx.Value(directoryScanProgressKey{}).(*directoryScanProgress); progress != nil {
			// Read the persisted result: skipped/unmatched work is not a successful scrape,
			// while files whose metadata was already linked still count in this scan.
			v, err := db.Default().GetVideoForJavScan(b.ctx, locationID)
			if err != nil {
				if b.ctx.Err() == nil {
					logging.Error("read directory scrape progress failed location=%d err=%v", locationID, err)
				}
			} else if v != nil && v.JavID != nil {
				progress.record(true)
			}
		}
	}
}

func finishJavLinkBatch(batch *javLinkBatch) {
	batch.Wait()
}

// recordFailure adds a .strm scrape/write-back failure to the scan report.
func (b *javLinkBatch) recordFailure(entry string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.failures = append(b.failures, entry)
	b.mu.Unlock()
}

func (b *javLinkBatch) failuresSnapshot() []string {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.failures) == 0 {
		return nil
	}
	return append([]string(nil), b.failures...)
}

func processVideoLocationJavLink(ctx context.Context, batch *javLinkBatch, locationID int64) error {
	v, err := db.Default().GetVideoForJavScan(ctx, locationID)
	if err != nil || v == nil {
		return err
	}

	if strings.EqualFold(strings.TrimSpace(v.JavScrapeOverride), models.JavScrapeOverrideSkip) {
		return nil
	}

	filename := filepath.Base(filepath.FromSlash(v.Filename))
	isEmptyFolder := v.IsEmptyFolder
	// Empty-folder entries share the .strm code+version identity, scrape
	// caching, failure marking and write-back rules; only the folder that
	// receives artwork/NFO differs (the folder itself, not its parent).
	isStrm := isEmptyFolder || util.IsStrmPath(filename) || util.IsStrmFingerprint(v.Fingerprint)
	strmAbsPath := ""
	movieFolder := ""
	if isStrm && v.DirectoryPath != "" && v.RelativePath != "" {
		strmAbsPath = filepath.Join(v.DirectoryPath, filepath.FromSlash(v.RelativePath))
		if isEmptyFolder {
			movieFolder = strmAbsPath
		} else {
			movieFolder = filepath.Dir(strmAbsPath)
		}
	}
	// writeback runs after a successful link (fresh or cached) when the
	// directory opted in. Cached metadata is reused; no re-scrape happens.
	writeback := func(javID int64, freshCoverURL string) {
		if !isStrm || !v.StrmWriteback || javID <= 0 || movieFolder == "" {
			return
		}
		jav, err := db.Default().GetJavForWriteback(ctx, javID)
		if err != nil || jav == nil {
			batch.recordFailure(filename + ": 加载元数据失败，无法写回图片/nfo")
			return
		}
		coverDir := ""
		if batch != nil {
			coverDir = batch.coverDir
		}
		if err := writeStrmSidecars(ctx, coverDir, movieFolder, jav, freshCoverURL); err != nil {
			logging.Error("strm writeback failed location=%s code=%s err=%v", filename, jav.Code, err)
			batch.recordFailure(filename + ": 写回图片/nfo 失败: " + err.Error())
		}
	}
	markScrapeFailed := func(reason string) {
		if !isStrm {
			return
		}
		if err := db.Default().SetVideoLocationStrmScrapeFailed(ctx, v.LocationID, true); err != nil {
			logging.Error("mark strm scrape failed location=%d err=%v", v.LocationID, err)
		}
		batch.recordFailure(filename + ": " + reason)
	}

	forcedCode := forcedJavScrapeCode(v.JavScrapeOverride)
	if forcedCode == "" {
		if v.JavID != nil {
			writeback(*v.JavID, "")
			return nil
		}
		if isStrm && v.StrmScrapeFailed {
			// Failed .strm scrapes are not retried automatically; a manual
			// scrape (forced code) clears the mark.
			return nil
		}
		if !isStrm && v.DurationSec > 0 && v.DurationSec < 900 {
			return nil
		}
	} else if v.JavID != nil {
		if matchesForcedJavCode(v.JavCode, forcedCode) {
			// Manual re-scrape of the same code: for .strm/empty-folder
			// entries refresh metadata below by clearing the link first,
			// so the NFO gets updated data.
			if !isStrm {
				return nil
			}
		}
		if err := db.Default().ClearVideoLocationJavIDForVideo(ctx, v.LocationID, v.VideoID, v.UpdatedAt); err != nil {
			logging.Error("clear video location jav before forced scrape failed location=%d code=%s err=%v", v.LocationID, forcedCode, err)
			return err
		}
		v.JavID = nil
		v.JavCode = ""
	}

	var candidates util.JavCodeCandidates
	if forcedCode != "" {
		candidates = javScrapeCodesForVideo(filename, forcedCode)
	} else if isStrm {
		identity := strmIdentityForLocation(v, filename, strmAbsPath)
		if isEmptyFolder {
			// The folder name itself carries the code; its parent is a
			// category/root folder and must not win identification.
			identity = util.IdentifyStrm(filename, "", "")
		}
		if identity.Code != "" {
			// Treat the identified code like a manual code so censored,
			// uncensored and FC2 providers are all tried for it.
			candidates = javScrapeCodesForVideo(identity.Code, identity.Code)
		}
	} else {
		candidates = javScrapeCodesForVideo(filename, forcedCode)
	}
	possibleCodes := candidates.All()
	if len(possibleCodes) == 0 {
		markScrapeFailed("无法识别番号")
		return nil
	}
	// Manual records retain the entered spelling even when the provider
	// uses a canonical code.
	if forcedCode != "" && forcedCode != possibleCodes[0] {
		possibleCodes = append([]string{forcedCode}, possibleCodes...)
	}

	// Link an already-known JAV from cache, except for a manual .strm
	// re-scrape, which must fetch fresh metadata to update the NFO.
	if forcedCode == "" || !isStrm {
		if linked, javID := linkExistingJav(ctx, v, possibleCodes); linked {
			if isStrm && v.StrmScrapeFailed {
				_ = db.Default().SetVideoLocationStrmScrapeFailed(ctx, v.LocationID, false)
			}
			writeback(javID, "")
			return nil
		}
	}

	info, err := scrape.ResolveJavByCodes(ctx, candidates)
	if errors.Is(err, scrape.ErrNotFound) {
		markScrapeFailed("刮削网站未找到番号 " + strings.Join(possibleCodes, ","))
		return nil
	}
	if err != nil {
		markScrapeFailed("刮削失败: " + err.Error())
		return err
	}
	saved, err := db.Default().SaveJavInfoAndLinkLocationForVideo(ctx, info, v.LocationID, v.VideoID, v.UpdatedAt)
	if err != nil {
		logging.Error("link video location->jav failed provider=%s location=%s code=%s err=%v", info.Provider.String(), filename, info.Code, err)
		markScrapeFailed("保存刮削结果失败: " + err.Error())
		return nil
	}
	logging.Info("link video location->jav success provider=%s location=%s code=%s", info.Provider.String(), filename, info.Code)
	enqueueCover(info.Code)
	if isStrm {
		_ = db.Default().SetVideoLocationStrmScrapeFailed(ctx, v.LocationID, false)
		if saved != nil && len(info.SampleImages) > 0 {
			images := make(models.JavSampleImages, 0, len(info.SampleImages))
			for _, sample := range info.SampleImages {
				images = append(images, models.JavSampleImage{ThumbnailURL: sample.ThumbnailURL, DetailURL: sample.DetailURL})
			}
			_, _ = db.Default().SetJavSampleImagesIfEmpty(ctx, saved.ID, images)
		}
		if saved != nil {
			writeback(saved.ID, info.CoverURL)
		}
	}
	return nil
}

// strmIdentityForLocation resolves code+version with folder, filename, then
// target-address priority.
func strmIdentityForLocation(v *db.JavScanVideo, filename, strmAbsPath string) util.StrmIdentity {
	folderName := ""
	relDir := filepath.Dir(filepath.FromSlash(v.RelativePath))
	if relDir != "." && relDir != "" {
		folderName = filepath.Base(relDir)
	} else if v.DirectoryPath != "" {
		folderName = filepath.Base(v.DirectoryPath)
	}
	target := ""
	if strmAbsPath != "" {
		if raw, err := util.ReadStrmTarget(strmAbsPath); err == nil {
			target = raw
		}
	}
	return util.IdentifyStrm(folderName, filename, target)
}

func linkExistingJav(ctx context.Context, v *db.JavScanVideo, possibleCodes []string) (bool, int64) {
	for _, code := range possibleCodes {
		existJav, err := db.Default().GetJavByCode(ctx, code)
		if err != nil {
			logging.Error("jav lookup existing failed location=%d code=%s err=%v", v.LocationID, code, err)
			continue
		}
		if existJav == nil {
			continue
		}
		if err := db.Default().SetVideoLocationJavIDForVideo(ctx, v.LocationID, v.VideoID, existJav.ID, v.UpdatedAt); err != nil {
			logging.Error("set video location jav failed location=%d code=%s err=%v", v.LocationID, code, err)
		} else {
			enqueueCover(existJav.Code)
		}
		return true, existJav.ID
	}
	return false, 0
}

func matchesForcedJavCode(linked, forced string) bool {
	if strings.EqualFold(strings.TrimSpace(linked), forced) {
		return true
	}
	fc2, ok := util.NormalizeFC2Code(forced)
	if !ok {
		return false
	}
	current, ok := util.NormalizeFC2Code(linked)
	return ok && current == fc2
}

func javScrapeCodesForVideo(filename, forcedCode string) util.JavCodeCandidates {
	forcedCode = strings.TrimSpace(forcedCode)
	if fc2, ok := util.NormalizeFC2Code(forcedCode); ok {
		return util.JavCodeCandidates{FC2: []string{fc2}}
	}
	if forcedCode != "" {
		return util.JavCodeCandidates{Censored: []string{forcedCode}, Uncensored: []string{forcedCode}}
	}
	return util.ExtractJavCodeCandidates(filename)
}

func forcedJavScrapeCode(override string) string {
	override = util.NormalizeJavScrapeOverride(override)
	if override == "" || override == models.JavScrapeOverrideSkip {
		return ""
	}
	return strings.TrimPrefix(override, models.JavScrapeOverrideManualPrefix)
}

func enqueueCover(code string) {
	code = strings.TrimSpace(code)
	if code == "" {
		return
	}
	cover.Enqueue(code)
}

// enqueueMissingCoversForDirectory 只补充指定目录中已关联 JAV 的缺失封面。
func enqueueMissingCoversForDirectory(ctx context.Context, directoryID int64) error {
	if !cover.Enabled() {
		return nil
	}
	codes, err := db.Default().ListJavCodesForDirectory(ctx, directoryID)
	if err != nil {
		return err
	}
	for _, c := range codes {
		code := strings.TrimSpace(c)
		if code == "" {
			continue
		}
		if cover.Exists(code) {
			continue
		}
		cover.Enqueue(code)
	}
	return nil
}
