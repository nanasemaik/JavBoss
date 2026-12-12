package directory

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"javboss/internal/common/logging"
	"javboss/internal/db"
	"javboss/internal/models"
	"javboss/internal/util"
	"javboss/internal/video/screenshot"
)

// FileEntry 表示扫描过程中发现的一个视频文件及其可持久化元数据。
type FileEntry struct {
	DirectoryID   int64
	DirectoryPath string
	RelativePath  string
	AbsolutePath  string
	Filename      string
	Size          int64
	ModifiedAt    time.Time
	Fingerprint   string
	PathKey       string
	DurationSec   int64
	MediaInfo     models.MediaInfo
	CloudScanMode bool
	// Strm fields are set for .strm link files.
	IsStrm        bool
	StrmTarget    string // resolved playback target (absolute path or URL)
	StrmAvailable bool
	// IsEmptyFolder marks a coded movie folder without any video/.strm file.
	IsEmptyFolder bool
	// Identity is the code+version identity for .strm/empty-folder entries,
	// and for real files the folder/filename identity used to adopt a
	// placeholder record when the actual file appears.
	Identity util.StrmIdentity
}

// Summary 汇总一次目录扫描产生的文件与目录变更数量。
type Summary struct {
	FilesSeen   int
	Inserted    int
	Updated     int
	Removed     int
	Duration    time.Duration
	Directories int
	ReadErrors  int
	// StrmFailures lists .strm entries that failed scraping or write-back
	// during this scan, for the persisted scan summary/report.
	StrmFailures []string
}

// makePathKey 生成目录内相对路径的唯一索引键。
func makePathKey(directoryID int64, relativePath string) string {
	return strconv.FormatInt(directoryID, 10) + ":" + relativePath
}

type syncState struct {
	existingByID           map[int64]*models.Video
	existingLocationByPath map[string]*models.VideoLocation
	processedLocationIDs   map[int64]struct{}
	javLinks               *javLinkBatch
}

// loadDirectorySyncState 加载单个目录已有的视频与文件位置，供本次扫描增量对账使用。
func loadDirectorySyncState(ctx context.Context, directoryID int64, javLinks *javLinkBatch) (*syncState, error) {
	existingLocations, err := db.Default().VideoLocationsByDirectory(ctx, directoryID)
	if err != nil {
		return nil, err
	}
	existingByID := make(map[int64]*models.Video, len(existingLocations))
	existingLocationByPath := make(map[string]*models.VideoLocation, len(existingLocations))
	processedLocationIDs := make(map[int64]struct{}, len(existingLocations))
	for i := range existingLocations {
		loc := &existingLocations[i]
		existingLocationByPath[makePathKey(loc.DirectoryID, loc.RelativePath)] = loc
		if loc.Video.ID == 0 {
			continue
		}
		video := &loc.Video
		existingByID[video.ID] = video
	}

	return &syncState{
		existingByID:           existingByID,
		existingLocationByPath: existingLocationByPath,
		processedLocationIDs:   processedLocationIDs,
		javLinks:               javLinks,
	}, nil
}

// ScanDirectory 同步扫描一个目录并与数据库对账，同时等待本次 JAV 关联队列处理完成。
func (m *Manager) ScanDirectory(ctx context.Context, directory models.Directory) (*Summary, error) {
	return m.scanDirectory(ctx, directory, false)
}

func (m *Manager) scanDirectory(ctx context.Context, directory models.Directory, automatic bool) (*Summary, error) {
	if directory.ID == 0 || directory.IsDelete {
		return &Summary{}, nil
	}
	scanCtx, finish, err := m.acquireScanSession(ctx, directory.ID, automatic)
	if err != nil {
		return nil, err
	}
	defer finish()

	javLinks := newJavLinkBatch(scanCtx, m.coverDir)
	summary, err := runDirectoryScanWithSession(scanCtx, directory, javLinks)
	return summary, err
}

// runDirectoryScanWithSession 在已取得目录扫描会话的前提下执行文件对账、等待 JAV 关联，最后保存扫描摘要。
func runDirectoryScanWithSession(scanCtx context.Context, directory models.Directory, javLinks *javLinkBatch) (*Summary, error) {
	start := time.Now()
	summary := &Summary{}
	javLinksFinished := false
	defer func() {
		if !javLinksFinished {
			finishJavLinkBatch(javLinks)
		}
	}()
	logging.Info("sync directory start: id=%d path=%s", directory.ID, directory.Path)

	state, err := loadDirectorySyncState(scanCtx, directory.ID, javLinks)
	if err != nil {
		return nil, err
	}
	scanned, err := reconcileDirectoryContents(scanCtx, directory, state, summary)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			logging.Info("sync directory canceled: id=%d path=%s", directory.ID, directory.Path)
		} else {
			logging.Error("sync directory failed: id=%d path=%s err=%v", directory.ID, directory.Path, err)
		}
		return nil, err
	}
	if scanned {
		if err := deleteUnprocessedVideoLocations(scanCtx, state.processedLocationIDs, summary, directory); err != nil {
			return nil, err
		}
		summary.Directories = 1
	}

	// JAV 关联属于本次目录扫描的一部分。必须等待该目录自己的批次完成后，
	// 才记录完成时间并允许外层释放扫描会话。
	finishJavLinkBatch(javLinks)
	javLinksFinished = true
	summary.StrmFailures = javLinks.failuresSnapshot()
	if err := scanCtx.Err(); err != nil {
		return nil, err
	}
	summary.Duration = time.Since(start)
	if scanned {
		lastScanSummary := models.DirectoryScanSummary{
			FilesSeen:        summary.FilesSeen,
			Inserted:         summary.Inserted,
			Updated:          summary.Updated,
			Removed:          summary.Removed,
			DurationMS:       summary.Duration.Milliseconds(),
			FinishedAtUnixMS: time.Now().UnixMilli(),
			StrmFailures:     summary.StrmFailures,
		}
		if err := db.Default().UpdateDirectoryLastScanSummary(scanCtx, directory.ID, lastScanSummary); err != nil {
			return nil, err
		}
	}
	logging.Info(
		"sync directory summary: id=%d path=%s scanned=%t files_seen=%d inserted=%d updated=%d removed=%d read_errors=%d duration=%s",
		directory.ID,
		directory.Path,
		scanned,
		summary.FilesSeen,
		summary.Inserted,
		summary.Updated,
		summary.Removed,
		summary.ReadErrors,
		summary.Duration,
	)
	return summary, nil
}

// StartManualDirectoryScan 先占用目录扫描会话，再异步执行一次手动扫描。
// 在返回前完成会话占用，可确保并发手动请求得到确定的冲突响应。
func (m *Manager) StartManualDirectoryScan(directory models.Directory) error {
	if directory.ID <= 0 || directory.IsDelete {
		return errors.New("invalid directory")
	}

	scanCtx, finish, err := m.acquireDirectoryScanSession(m.ctx, directory.ID)
	if err != nil {
		return err
	}
	go func() {
		defer finish()
		javLinks := newJavLinkBatch(scanCtx, m.coverDir)
		_, scanErr := runDirectoryScanWithSession(scanCtx, directory, javLinks)
		// 封面补漏是扫描完成后的目录级维护任务，不应继续占用扫描会话。
		finish()
		if scanErr != nil && !errors.Is(scanErr, context.Canceled) {
			logging.Error("manual directory scan failed: id=%d path=%s err=%v", directory.ID, directory.Path, scanErr)
			return
		}
		if scanErr == nil {
			if err := enqueueMissingCoversForDirectory(m.ctx, directory.ID); err != nil && !errors.Is(err, context.Canceled) {
				logging.Error("jav cover enqueue after manual scan failed: id=%d err=%v", directory.ID, err)
			}
		}
	}()
	return nil
}

// reconcileDirectoryContents 校验目录可用性，并将磁盘内容与数据库文件位置进行对账。
func reconcileDirectoryContents(ctx context.Context, dir models.Directory, state *syncState, summary *Summary) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}

	info, statErr := os.Stat(dir.Path)
	if statErr != nil {
		if util.IsPathUnavailable(statErr) {
			if err := db.Default().SetDirectoryMissing(ctx, dir.ID, true); err != nil {
				logging.Error("mark directory missing failed id=%d path=%s err=%v", dir.ID, dir.Path, err)
			}
			return false, nil
		}
		return false, fmt.Errorf("stat directory %s: %w", dir.Path, statErr)
	}
	if !info.IsDir() {
		if err := db.Default().SetDirectoryMissing(ctx, dir.ID, true); err != nil {
			logging.Error("mark directory missing failed id=%d path=%s err=%v", dir.ID, dir.Path, err)
		}
		return false, nil
	}
	if dir.Missing {
		if err := db.Default().SetDirectoryMissing(ctx, dir.ID, false); err != nil {
			logging.Error("clear directory missing failed id=%d path=%s err=%v", dir.ID, dir.Path, err)
		}
	}

	if err := walkAndReconcileVideoFiles(ctx, dir, state, summary); err != nil {
		return false, err
	}
	return true, nil
}

// walkAndReconcileVideoFiles 遍历单个目录，实时写入视频位置并记录统计、缩略图和 JAV 关联任务。
func walkAndReconcileVideoFiles(ctx context.Context, directory models.Directory, state *syncState, summary *Summary) error {
	// 边遍历文件边做指纹计算和 DB 更新，避免一次性构建全量快照
	normalizedRoot := filepath.Clean(directory.Path)
	progress, _ := ctx.Value(directoryScanProgressKey{}).(*directoryScanProgress)
	var emptyCandidates []emptyFolderCandidate
	// Relative dirs (slash form, "." for root) whose subtree contains a
	// video/.strm file; coded folders in this set are not empty entries.
	playableAncestors := map[string]struct{}{}
	walkErr := filepath.WalkDir(normalizedRoot, func(candidatePath string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			if candidatePath == normalizedRoot {
				return fmt.Errorf("walk directory entry %s: %w", candidatePath, walkErr)
			}
			summary.ReadErrors++
			logging.Error("skip unreadable directory entry: path=%s err=%v", candidatePath, walkErr)
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}

		if entry.IsDir() {
			if candidatePath != normalizedRoot {
				if rel, err := filepath.Rel(normalizedRoot, filepath.Clean(candidatePath)); err == nil && filepath.IsLocal(rel) {
					identity := util.IdentifyStrm(entry.Name(), "", "")
					if identity.Code != "" {
						info, err := entry.Info()
						if err != nil {
							summary.ReadErrors++
							logging.Error("skip unreadable directory: path=%s err=%v", candidatePath, err)
							return nil
						}
						emptyCandidates = append(emptyCandidates, emptyFolderCandidate{
							absPath:      filepath.Clean(candidatePath),
							relativePath: filepath.ToSlash(cleanRelativePath(rel)),
							name:         entry.Name(),
							modifiedAt:   info.ModTime().UTC(),
							identity:     identity,
						})
					}
				}
			}
			return nil
		}
		// Count every visited file, including non-video files, before video filtering/probing.
		progress.recordFile()
		isStrm := util.IsStrmPath(candidatePath)
		if !isStrm && !util.IsVideoCandidate(candidatePath) {
			return nil
		}

		info, err := entry.Info()
		if err != nil {
			summary.ReadErrors++
			logging.Error("skip unreadable video file: path=%s err=%v", candidatePath, err)
			return nil
		}

		// 计算相对路径，确保只处理目录内的文件（防止符号链接等越界）
		normalizedPath := filepath.Clean(candidatePath)
		relativePath, err := filepath.Rel(normalizedRoot, normalizedPath)
		if err != nil {
			return err
		}
		if !filepath.IsLocal(relativePath) {
			return nil
		}

		relativePath = filepath.ToSlash(cleanRelativePath(relativePath))
		modTime := info.ModTime().UTC()
		summary.FilesSeen++
		for dir := pathDirSlash(relativePath); ; dir = pathDirSlash(dir) {
			playableAncestors[dir] = struct{}{}
			if dir == "." {
				break
			}
		}

		// If file unchanged (size + mtime), skip probe and DB touches but mark as seen.
		pathKey := makePathKey(directory.ID, relativePath)
		if existingLoc, ok := state.existingLocationByPath[pathKey]; ok {
			existingVideo := state.existingByID[existingLoc.VideoID]
			if existingVideo != nil && existingVideo.Size == info.Size() && existingLoc.ModifiedAt.Equal(modTime) {
				if isStrm {
					refreshStrmAvailability(ctx, existingLoc, normalizedPath)
				}
				state.processedLocationIDs[existingLoc.ID] = struct{}{}
				state.javLinks.Enqueue(existingLoc.ID)
				if directory.CloudScanMode {
					screenshot.EnqueueCloudThumbnail(existingVideo, existingLoc)
				}
				return nil
			}
		}

		logging.Info("scan file: root=%s path=%s size=%d", normalizedRoot, relativePath, info.Size())

		if isStrm {
			return upsertStrmEntry(ctx, directory, normalizedRoot, normalizedPath, relativePath, info, modTime, state, summary)
		}

		meta, err := util.ProbeVideoContext(ctx, normalizedPath)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return err
			}
			logging.Error("probe video metadata error: %v", err)
			return nil
		}
		fingerprint := meta.FingerprintV2(info.Size())
		durationSec := int64(math.Round(meta.DurationSeconds))

		fileEntry := &FileEntry{
			DirectoryID:   directory.ID,
			DirectoryPath: normalizedRoot,
			RelativePath:  relativePath,
			AbsolutePath:  normalizedPath,
			Filename:      info.Name(),
			Size:          info.Size(),
			ModifiedAt:    modTime,
			Fingerprint:   fingerprint,
			DurationSec:   durationSec,
			MediaInfo:     *meta,
			CloudScanMode: directory.CloudScanMode,
			Identity:      util.IdentifyStrm(filepath.Base(filepath.Dir(normalizedPath)), info.Name(), ""),
		}

		return upsertVideo(ctx, fileEntry, state, summary)
	})
	if walkErr != nil {
		return walkErr
	}
	return reconcileEmptyFolders(ctx, directory, normalizedRoot, emptyCandidates, playableAncestors, state, summary)
}

// emptyFolderCandidate is a folder whose name carries a JAV code; it becomes
// a library entry when its subtree has no video/.strm file.
type emptyFolderCandidate struct {
	absPath      string
	relativePath string
	name         string
	modifiedAt   time.Time
	identity     util.StrmIdentity
}

func pathDirSlash(p string) string {
	dir := filepath.ToSlash(filepath.Dir(filepath.FromSlash(p)))
	if dir == "" {
		return "."
	}
	return dir
}

func sameStrmIdentity(a, b util.StrmIdentity) bool {
	return strings.EqualFold(a.Code, b.Code) && a.Version == b.Version
}

// reconcileEmptyFolders ingests coded folders without any playable file.
// Nested coded folders do not duplicate: a coded ancestor of a differently
// coded folder is treated as a category/series folder and skipped, while
// nested copies of the same code+version keep only the outermost folder.
func reconcileEmptyFolders(ctx context.Context, directory models.Directory, root string, candidates []emptyFolderCandidate, playableAncestors map[string]struct{}, state *syncState, summary *Summary) error {
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, hasPlayable := playableAncestors[candidate.relativePath]; hasPlayable {
			continue
		}
		skip := false
		for _, other := range candidates {
			if other.relativePath == candidate.relativePath {
				continue
			}
			if strings.HasPrefix(other.relativePath, candidate.relativePath+"/") && !sameStrmIdentity(other.identity, candidate.identity) {
				// Differently coded folders inside: this is a category.
				skip = true
				break
			}
			if strings.HasPrefix(candidate.relativePath, other.relativePath+"/") && sameStrmIdentity(other.identity, candidate.identity) {
				// Nested copy of the same movie: outermost folder wins.
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		summary.FilesSeen++
		fingerprint := candidate.identity.Fingerprint(directory.ID, candidate.relativePath)
		pathKey := makePathKey(directory.ID, candidate.relativePath)
		if existingLoc, ok := state.existingLocationByPath[pathKey]; ok && existingLoc.IsEmptyFolder {
			if existingVideo := state.existingByID[existingLoc.VideoID]; existingVideo != nil && existingVideo.Fingerprint == fingerprint {
				state.processedLocationIDs[existingLoc.ID] = struct{}{}
				state.javLinks.Enqueue(existingLoc.ID)
				continue
			}
		}
		logging.Info("scan empty folder: root=%s path=%s code=%s", root, candidate.relativePath, candidate.identity.Code)
		entry := &FileEntry{
			DirectoryID:   directory.ID,
			DirectoryPath: root,
			RelativePath:  candidate.relativePath,
			AbsolutePath:  candidate.absPath,
			Filename:      candidate.name,
			Size:          0,
			ModifiedAt:    candidate.modifiedAt,
			Fingerprint:   fingerprint,
			CloudScanMode: directory.CloudScanMode,
			IsEmptyFolder: true,
			Identity:      candidate.identity,
		}
		if err := upsertVideo(ctx, entry, state, summary); err != nil {
			return err
		}
	}
	return nil
}

// upsertVideo 根据文件指纹复用或创建视频，并写入当前目录中的文件位置。
func upsertVideo(ctx context.Context, entry *FileEntry, state *syncState, summary *Summary) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	// 已存在：检测元信息/文件是否变化，必要时更新
	var video *models.Video
	if entry.Fingerprint != "" {
		existingVideo, err := db.Default().GetVideoByFingerprint(ctx, entry.Fingerprint)
		if err != nil {
			logging.Error("lookup video by fingerprint failed, skip: path=%s err=%v", entry.AbsolutePath, err)
			return nil
		}
		if existingVideo != nil {
			video = existingVideo
			state.existingByID[video.ID] = video
		}
	}

	adopted := false
	if video == nil && !entry.IsStrm && !entry.IsEmptyFolder && entry.Identity.Code != "" {
		// A real file appeared for a code+version that only had an
		// empty-folder/.strm placeholder: adopt that record so tags and
		// play history carry over, then move it to the content fingerprint.
		placeholderFP := entry.Identity.Fingerprint(entry.DirectoryID, entry.RelativePath)
		placeholder, err := db.Default().GetVideoByFingerprint(ctx, placeholderFP)
		if err != nil {
			logging.Error("lookup placeholder video failed, skip adoption: path=%s err=%v", entry.AbsolutePath, err)
		} else if placeholder != nil {
			if err := db.Default().AdoptVideoFingerprint(ctx, placeholder.ID, entry.Fingerprint, entry.Size, entry.DurationSec, entry.MediaInfo); err != nil {
				logging.Error("adopt placeholder video failed, skip adoption: path=%s err=%v", entry.AbsolutePath, err)
			} else {
				video = placeholder
				video.Fingerprint = entry.Fingerprint
				video.Size = entry.Size
				video.DurationSec = entry.DurationSec
				if entry.MediaInfo.Complete() {
					video.MediaInfo = entry.MediaInfo
				}
				state.existingByID[video.ID] = video
				adopted = true
			}
		}
	}

	if video != nil {
		if err := upsertLocationForEntry(ctx, video, entry, state); err != nil {
			logging.Error("save video location failed, skip: path=%s err=%v", entry.AbsolutePath, err)
			return nil
		}
		if adopted && !entry.CloudScanMode {
			video.ModifiedAt = entry.ModifiedAt
			screenshot.EnqueueThumbnailContext(ctx, video)
		}
		return nil
	}

	video = &models.Video{
		DirectoryID: entry.DirectoryID,
		Size:        entry.Size,
		Fingerprint: entry.Fingerprint,
		DurationSec: entry.DurationSec,
		MediaInfo:   entry.MediaInfo,
	}

	if err := db.Default().CreateVideo(ctx, video); err != nil {
		// Another directory scan may have inserted the same globally unique fingerprint between
		// our lookup and create. Reuse that row so this directory's location is not skipped.
		existingVideo, lookupErr := db.Default().GetVideoByFingerprint(ctx, entry.Fingerprint)
		if lookupErr != nil || existingVideo == nil {
			logging.Error("create video failed, skip: path=%s err=%v", entry.AbsolutePath, err)
			return nil
		}
		video = existingVideo
		state.existingByID[video.ID] = video
		if err := upsertLocationForEntry(ctx, video, entry, state); err != nil {
			logging.Error("save video location after concurrent insert failed, skip: path=%s err=%v", entry.AbsolutePath, err)
		}
		return nil
	}
	summary.Inserted++
	state.existingByID[video.ID] = video
	if err := upsertLocationForEntry(ctx, video, entry, state); err != nil {
		logging.Error("save video location failed, skip: path=%s err=%v", entry.AbsolutePath, err)
		return nil
	}
	if !entry.CloudScanMode && !entry.IsStrm && !entry.IsEmptyFolder {
		video.ModifiedAt = entry.ModifiedAt
		screenshot.EnqueueThumbnailContext(ctx, video)
	}
	return nil
}

// upsertLocationForEntry 保存视频文件位置，并加入本次 JAV 关联队列。
func upsertLocationForEntry(ctx context.Context, video *models.Video, entry *FileEntry, state *syncState) error {
	if entry.MediaInfo.Complete() && !video.MediaInfo.Complete() {
		if _, err := db.Default().FillVideoMediaInfo(ctx, video.ID, entry.MediaInfo); err != nil {
			return err
		}
		video.MediaInfo = entry.MediaInfo
	}
	var loc *models.VideoLocation
	var err error
	if entry.IsEmptyFolder {
		loc, err = db.Default().UpsertEmptyFolderVideoLocation(ctx, video.ID, entry.DirectoryID, entry.RelativePath, entry.ModifiedAt)
	} else if entry.IsStrm {
		loc, err = db.Default().UpsertStrmVideoLocation(ctx, video.ID, entry.DirectoryID, entry.RelativePath, entry.ModifiedAt, entry.StrmTarget, entry.StrmAvailable)
	} else {
		loc, err = db.Default().UpsertVideoLocation(ctx, video.ID, entry.DirectoryID, entry.RelativePath, entry.ModifiedAt)
	}
	if err != nil {
		return err
	}
	if loc != nil {
		state.processedLocationIDs[loc.ID] = struct{}{}
		state.existingLocationByPath[makePathKey(loc.DirectoryID, loc.RelativePath)] = loc
		state.javLinks.Enqueue(loc.ID)
		if entry.CloudScanMode {
			screenshot.EnqueueCloudThumbnail(video, loc)
		}
	}
	state.existingByID[video.ID] = video
	return nil
}

// deleteUnprocessedVideoLocations removes locations not processed by the scan,
// without rechecking their paths on the filesystem.
func deleteUnprocessedVideoLocations(ctx context.Context, processedLocationIDs map[int64]struct{}, summary *Summary, directory models.Directory) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	locations, err := db.Default().VideoLocationsByDirectory(ctx, directory.ID)
	if err != nil {
		return err
	}
	if len(locations) == 0 {
		return nil
	}
	staleIDs := make([]int64, 0, len(locations))
	for _, loc := range locations {
		if _, ok := processedLocationIDs[loc.ID]; ok {
			continue
		}
		staleIDs = append(staleIDs, loc.ID)
	}

	if len(staleIDs) == 0 {
		return nil
	}

	logging.Info("deleting stale video locations: count=%d", len(staleIDs))
	if err := db.Default().DeleteVideoLocationsByIDs(ctx, staleIDs); err != nil {
		return err
	}
	summary.Removed += len(staleIDs)
	return nil
}

// cleanRelativePath 规范化用于数据库存储的目录内相对路径。
func cleanRelativePath(p string) string {
	if p == "" {
		return ""
	}
	cleaned := filepath.Clean(p)
	if cleaned == "." {
		return ""
	}
	return filepath.ToSlash(cleaned)
}

// upsertStrmEntry ingests one .strm file. The target is never probed as a
// video; identity is code+version so duplicates merge and moves keep history.
// Unreachable targets are still ingested and marked unavailable.
func upsertStrmEntry(ctx context.Context, directory models.Directory, root, absPath, relativePath string, info fs.FileInfo, modTime time.Time, state *syncState, summary *Summary) error {
	rawTarget, err := util.ReadStrmTarget(absPath)
	if err != nil {
		logging.Error("read strm target failed path=%s err=%v", relativePath, err)
		rawTarget = ""
	}
	target := util.ResolveStrmTarget(absPath, rawTarget)
	identity := util.IdentifyStrm(filepath.Base(filepath.Dir(absPath)), info.Name(), rawTarget)
	entry := &FileEntry{
		DirectoryID:   directory.ID,
		DirectoryPath: root,
		RelativePath:  relativePath,
		AbsolutePath:  absPath,
		Filename:      info.Name(),
		Size:          info.Size(),
		ModifiedAt:    modTime,
		Fingerprint:   identity.Fingerprint(directory.ID, relativePath),
		CloudScanMode: directory.CloudScanMode,
		IsStrm:        true,
		StrmTarget:    target,
		StrmAvailable: strmTargetAvailable(ctx, target),
		Identity:      identity,
	}
	return upsertVideo(ctx, entry, state, summary)
}

// refreshStrmAvailability rechecks a local .strm target on every scan (cheap
// stat). HTTP targets keep their stored state until the .strm file changes,
// so frequent automatic scans do not hammer remote servers.
func refreshStrmAvailability(ctx context.Context, loc *models.VideoLocation, strmAbsPath string) {
	rawTarget, err := util.ReadStrmTarget(strmAbsPath)
	if err != nil {
		return
	}
	target := util.ResolveStrmTarget(strmAbsPath, rawTarget)
	if util.IsHTTPURL(target) {
		return
	}
	available := localStrmTargetAvailable(target)
	if target == loc.StrmTarget && available == loc.StrmAvailable {
		return
	}
	if _, err := db.Default().UpsertStrmVideoLocation(ctx, loc.VideoID, loc.DirectoryID, loc.RelativePath, loc.ModifiedAt, target, available); err != nil {
		logging.Error("refresh strm availability failed location=%d err=%v", loc.ID, err)
		return
	}
	loc.StrmTarget = target
	loc.StrmAvailable = available
}

func localStrmTargetAvailable(target string) bool {
	if strings.TrimSpace(target) == "" {
		return false
	}
	info, err := os.Stat(target)
	return err == nil && info.Mode().IsRegular()
}

// strmTargetAvailable checks local existence, or probes HTTP targets with a
// short ranged request. Any failure marks the entry unavailable; it is still
// ingested and scraped.
func strmTargetAvailable(ctx context.Context, target string) bool {
	if strings.TrimSpace(target) == "" {
		return false
	}
	if !util.IsHTTPURL(target) {
		return localStrmTargetAvailable(target)
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, target, nil)
	if err != nil {
		return false
	}
	req.Header.Set("Range", "bytes=0-0")
	resp, err := util.DefaultCachedHTTPClient().Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	return resp.StatusCode >= 200 && resp.StatusCode < 400
}
