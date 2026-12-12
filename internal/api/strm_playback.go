package api

import (
	"context"
	"os"
	"path/filepath"

	dbpkg "javboss/internal/db"
	"javboss/internal/jav/scrape/cover"
	"javboss/internal/models"
	"javboss/internal/util"
)

// resolveStrmPlaybackTarget picks a usable playback address for a .strm
// entry. Duplicate copies merged into one video are tried in order
// (available first) so playback falls back to a working address. Local
// targets must exist; http(s) targets are handed to mpv as-is.
// Returns "" when every address is unreachable.
func resolveStrmPlaybackTarget(ctx context.Context, videoID int64, strmFullPath string) string {
	type candidate struct {
		target   string
		strmPath string
	}
	var candidates []candidate
	if videoID > 0 {
		if locations, err := dbpkg.Default().ListActiveVideoLocations(ctx, videoID); err == nil {
			for _, loc := range locations {
				if !util.IsStrmPath(loc.RelativePath) {
					continue
				}
				locStrmPath := filepath.Join(loc.DirectoryRef.Path, filepath.FromSlash(loc.RelativePath))
				target := loc.StrmTarget
				if target == "" {
					if raw, err := util.ReadStrmTarget(locStrmPath); err == nil {
						target = util.ResolveStrmTarget(locStrmPath, raw)
					}
				}
				if target != "" {
					candidates = append(candidates, candidate{target: target, strmPath: locStrmPath})
				}
			}
		}
	}
	if len(candidates) == 0 && strmFullPath != "" {
		if raw, err := util.ReadStrmTarget(strmFullPath); err == nil {
			if target := util.ResolveStrmTarget(strmFullPath, raw); target != "" {
				candidates = append(candidates, candidate{target: target, strmPath: strmFullPath})
			}
		}
	}
	for _, cand := range candidates {
		if util.IsHTTPURL(cand.target) {
			return cand.target
		}
		if info, err := os.Stat(cand.target); err == nil && info.Mode().IsRegular() {
			return cand.target
		}
	}
	return ""
}

// strmThumbnailPath prefers the movie folder's backdrop/poster artwork and
// falls back to the cached JAV cover. Screenshots are never captured from
// the .strm target video.
func strmThumbnailPath(coverDir string, video *models.Video) (string, bool) {
	if video == nil {
		return "", false
	}
	if video.DirectoryRef.Path != "" && video.Path != "" {
		folder := filepath.Join(video.DirectoryRef.Path, filepath.FromSlash(video.Path))
		if !video.IsEmptyFolder {
			folder = filepath.Dir(folder)
		}
		for _, name := range []string{"backdrop.jpg", "poster.jpg"} {
			path := filepath.Join(folder, name)
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
				return path, true
			}
		}
	}
	code := ""
	if video.Jav != nil {
		code = video.Jav.Code
	}
	if code == "" {
		code, _, _ = util.ParseStrmFingerprint(video.Fingerprint)
	}
	if code != "" && coverDir != "" {
		return cover.FindPath(coverDir, code)
	}
	return "", false
}

// resolvePlayableTargetForVideo finds something mpv/the system player can
// actually open for a video that may only have an empty-folder placeholder:
// a real file location first, then a .strm target. It also returns the
// location path to base external-subtitle lookup on. Both are "" when the
// entry has no playable file at all.
func resolvePlayableTargetForVideo(ctx context.Context, videoID int64) (string, string) {
	if videoID <= 0 {
		return "", ""
	}
	locations, err := dbpkg.Default().ListActiveVideoLocations(ctx, videoID)
	if err != nil {
		return "", ""
	}
	for _, loc := range locations {
		if loc.IsEmptyFolder || util.IsStrmPath(loc.RelativePath) {
			continue
		}
		fullPath := filepath.Join(loc.DirectoryRef.Path, filepath.FromSlash(loc.RelativePath))
		if info, err := os.Stat(fullPath); err == nil && info.Mode().IsRegular() {
			return fullPath, fullPath
		}
	}
	if target := resolveStrmPlaybackTarget(ctx, videoID, ""); target != "" {
		for _, loc := range locations {
			if util.IsStrmPath(loc.RelativePath) {
				return target, filepath.Join(loc.DirectoryRef.Path, filepath.FromSlash(loc.RelativePath))
			}
		}
		return target, ""
	}
	return "", ""
}

// isDirectoryPath reports whether path exists and is a folder, which for a
// playback request means an empty-folder entry.
func isDirectoryPath(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
