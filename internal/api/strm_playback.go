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
		folder := filepath.Dir(filepath.Join(video.DirectoryRef.Path, filepath.FromSlash(video.Path)))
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
