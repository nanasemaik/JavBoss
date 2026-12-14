package cover

import (
	"context"
	"sync/atomic"
)

var active atomic.Pointer[queue]

// Start configures and starts cover downloads. Call once before starting consumers.
// An empty directory disables background downloads.
func Start(ctx context.Context, coverDir string, lookupMetadata metadataLookup) {
	q := newQueue(coverDir, lookupMetadata)
	active.Store(q)
	q.Start(ctx)
}

// Enqueue schedules a cover download, or does nothing when downloads are disabled.
func Enqueue(code string) { active.Load().Enqueue(code) }

// Exists reports whether a valid cover is cached in the configured directory.
// Use FindPath to look in a directory without starting background downloads.
func Exists(code string) bool {
	q := active.Load()
	return q != nil && exists(q.coverDir, code)
}

// Enabled reports whether background cover downloads are configured.
func Enabled() bool { return active.Load() != nil }

// Ensure downloads the cover for code synchronously when it is not cached
// yet, returning the cached file path. Used by .strm sidecar write-back,
// which needs the cover file during the scan rather than in the background.
func Ensure(ctx context.Context, code string) (string, bool) {
	q := active.Load()
	if q == nil {
		return "", false
	}
	if path, ok := FindPath(q.coverDir, code); ok {
		return path, true
	}
	var uncensored *bool
	var releaseUnix int64
	if q.lookupMetadata != nil {
		var err error
		uncensored, releaseUnix, err = q.lookupMetadata(ctx, code)
		if err != nil {
			return "", false
		}
	}
	if err := downloadCoverFromProviders(ctx, q.coverDir, code, uncensored, releaseUnix); err != nil {
		return "", false
	}
	return FindPath(q.coverDir, code)
}

// Dir returns the configured cover directory, or "" when disabled.
func Dir() string {
	q := active.Load()
	if q == nil {
		return ""
	}
	return q.coverDir
}
